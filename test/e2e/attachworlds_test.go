//go:build e2e

/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/instance"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/worldsync"
)

// TestAMatchServerAttachesAMembersWorld saves a member's world, attaches it on
// a server of a group with spec.matches.attachWorldsOf, changes it there,
// detaches it, and reads the change on the member's next start.
//
// No plugin runs in the image, so the test writes the files the agent's
// attachWorld writes; AttachedWorldsTest covers the agent's side of them.
func TestAMatchServerAttachesAMembersWorld(t *testing.T) {
	if os.Getenv(worldSyncGate) != "1" {
		t.Skipf("set %s=1 to run the object-store path; hack/e2e-worldsync.sh does", worldSyncGate)
	}

	applyManifest(t, worldSyncManifest)

	const key, group = "a77ac4ed", "rounds"
	member, err := instance.Name(worldSyncGroup, key)
	if err != nil {
		t.Fatalf("compose the member name: %v", err)
	}
	proxy := aProxyPodOf(t, worldSyncNamespace, worldSyncProxyGroup)

	startServer(t, proxy, worldSyncGroup, key)
	waitReady(t, worldSyncNamespace, member, "the first start")
	saved := fmt.Sprintf("member %d", time.Now().UnixNano())
	writeWorldFile(t, member, "attach-e2e", saved)

	var source spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: worldSyncNamespace, Name: worldSyncGroup}, &source); err != nil {
		t.Fatalf("get ServerGroup %s: %v", worldSyncGroup, err)
	}
	hosts := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Namespace: worldSyncNamespace, Name: group},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: source.Spec.NetworkRef,
			Type:       spawneryv1alpha1.ServerGroupEphemeral,
			Image:      source.Spec.Image,
			MaxPlayers: 10,
			Scaling:    &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 1},
			Matches: &spawneryv1alpha1.MatchesSpec{
				PerServer:      1,
				Games:          []spawneryv1alpha1.GameSpec{{Name: "round", MaxPlayers: 4}},
				AttachWorldsOf: worldSyncGroup,
			},
		},
	}
	if err := k8s.Create(ctx, hosts); err != nil {
		t.Fatalf("create ServerGroup %s: %v", group, err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, &spawneryv1alpha1.ServerGroup{ObjectMeta: hosts.ObjectMeta}) })

	var host string
	eventually(t, 2*time.Minute, "a server of "+group, func() (bool, string) {
		var servers spawneryv1alpha1.ServerList
		if err := k8s.List(ctx, &servers, client.InNamespace(worldSyncNamespace)); err != nil {
			return false, err.Error()
		}
		for _, srv := range servers.Items {
			if srv.Spec.GroupRef.Name == group {
				host = srv.Name
				return true, ""
			}
		}
		return false, "none yet"
	})
	waitReady(t, worldSyncNamespace, host, "its first start")

	run := func(script string) string {
		t.Helper()
		out, err := kubectlExec(t, worldSyncNamespace, host, "cd "+podspec.AttachMountPath+" && "+script)
		if err != nil {
			t.Fatalf("%s in %s: %v\n%s", script, host, err, out)
		}
		return strings.TrimSpace(out)
	}
	want := worldsync.WantDir + "/" + key
	world := worldsync.WorldsDir + "/" + key

	run("printf held > " + want)
	eventually(t, time.Minute, "the attach of a running member's world to be refused", func() (bool, string) {
		got := run("cat " + worldsync.RefusedDir + "/" + key + " 2>/dev/null || true")
		return strings.HasPrefix(got, "held UNAVAILABLE: "), got
	})
	run("rm " + want)

	stopAndWaitGone(t, proxy, member)
	attempt := 0
	eventually(t, 5*time.Minute, "the stopped member's world to be attached", func() (bool, string) {
		if got := run("cat " + world + "/" + worldsync.ReadyFile + " 2>/dev/null || true"); got != "" {
			return true, ""
		}
		refusal := run("cat " + worldsync.RefusedDir + "/" + key + " 2>/dev/null || true")
		if attempt == 0 || strings.HasPrefix(refusal, fmt.Sprintf("try-%d ", attempt)) {
			attempt++
			run(fmt.Sprintf("printf try-%d > %s", attempt, want))
		}
		return false, refusal
	})
	if got := run("cat " + world + "/world/attach-e2e"); got != saved {
		t.Fatalf("the attached world holds %q, want the member's %q", got, saved)
	}

	changed := fmt.Sprintf("round %d", time.Now().UnixNano())
	run(fmt.Sprintf("printf %%s %q > %s/world/attach-e2e && printf 1 > %s/%s", changed, world, world, worldsync.RequestFile))
	eventually(t, time.Minute, "the snapshot to be taken", func() (bool, string) {
		got := run("cat " + world + "/" + worldsync.DoneFile + " 2>/dev/null || true")
		return got == "1", got
	})
	run("printf unsaved > " + world + "/world/attach-e2e && rm " + want)
	eventually(t, 2*time.Minute, "the detached world to leave the server", func() (bool, string) {
		got := run("ls " + worldsync.WorldsDir)
		return got == "", got
	})

	startServer(t, proxy, worldSyncGroup, key)
	waitReady(t, worldSyncNamespace, member, "the start after the round")
	if got := readWorldFile(t, member, "attach-e2e"); got != changed {
		t.Fatalf("the member started on %q, want what the round saved, %q", got, changed)
	}
	deleteServer(t, proxy, worldSyncGroup, key)
}
