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

package podspec

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

// Any change to the render path moves these digests, and with them every pod
// in every installation rolls on the next operator upgrade. A failure here is
// not necessarily a defect: update the constant deliberately and say so in
// the commit message and the release. The fixtures are frozen literals rather
// than shared helpers, so an unrelated fixture edit cannot move them.

const goldenProxyDigest = "25460cf6ba7e7c0d"

const goldenServerDigest = "85fe4733710a4013"

// goldenEphemeralServerDigest covers the other render path: emptyDir instead
// of a claim, restartPolicy Never instead of Always.
const goldenEphemeralServerDigest = "1918d30a757abb1d"

// goldenSoftwareServerDigest covers a group whose build comes from the depot
// (software purpur 26.3 2661): the fetch init container, the requests it
// copies from the main container, and its volume.
const goldenSoftwareServerDigest = "8a175688b2feb9bc"

const goldenAgentEndpoint = "spawnery-operator.spawnery-system.svc:9443"

// goldenConfigValues is a literal, so these tests measure the pod render alone.
var goldenConfigValues = []byte("playerLimit: 100\nmotd: golden\n")

func goldenNetwork() *spawneryv1alpha1.Network {
	return &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "golden-network",
			Namespace: "golden-namespace",
			UID:       "00000000-0000-4000-8000-000000000001",
		},
		Spec: spawneryv1alpha1.NetworkSpec{
			ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "golden-forwarding-secret"},
		},
	}
}

func goldenProxyGroup() *spawneryv1alpha1.ProxyGroup {
	return &spawneryv1alpha1.ProxyGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "golden-proxy-group",
			Namespace: "golden-namespace",
			UID:       "00000000-0000-4000-8000-000000000002",
		},
		Spec: spawneryv1alpha1.ProxyGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "golden-network"},
			Replicas:   2,
			Image:      "ghcr.io/spawnery/velocity:golden",
			Expose: spawneryv1alpha1.ExposeSpec{
				Type:     spawneryv1alpha1.ExposeNodePort,
				NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30000},
			},
			Routing: spawneryv1alpha1.RoutingSpec{FallbackGroups: []string{"golden-lobby"}},
		},
	}
}

func goldenServerGroup() *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "golden-server-group",
			Namespace: "golden-namespace",
			UID:       "00000000-0000-4000-8000-000000000003",
		},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "golden-network"},
			Type:       spawneryv1alpha1.ServerGroupPersistent,
			Image:      "ghcr.io/spawnery/paper:golden",
			MaxPlayers: 20,
			Replicas:   ptr.To(int32(1)),
			Storage:    &spawneryv1alpha1.StorageSpec{Size: resource.MustParse("1Gi")},
		},
	}
}

func goldenEphemeralServerGroup() *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "golden-ephemeral-server-group",
			Namespace: "golden-namespace",
			UID:       "00000000-0000-4000-8000-000000000004",
		},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "golden-network"},
			Type:       spawneryv1alpha1.ServerGroupEphemeral,
			Image:      "ghcr.io/spawnery/paper:golden",
			MaxPlayers: 20,
			Replicas:   ptr.To(int32(1)),
		},
	}
}

func goldenSoftwareServerGroup() *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "golden-software-server-group",
			Namespace: "golden-namespace",
			UID:       "00000000-0000-4000-8000-000000000005",
		},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "golden-network"},
			Type:       spawneryv1alpha1.ServerGroupPersistent,
			Software: &spawneryv1alpha1.SoftwareSpec{
				Type:    spawneryv1alpha1.SoftwarePurpur,
				Version: "26.3",
				Build:   "2661",
			},
			MaxPlayers: 20,
			Replicas:   ptr.To(int32(1)),
			Storage:    &spawneryv1alpha1.StorageSpec{Size: resource.MustParse("1Gi")},
			Resources: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
			},
		},
		Status: spawneryv1alpha1.ServerGroupStatus{
			Software: &spawneryv1alpha1.SoftwareStatus{
				Type:       spawneryv1alpha1.SoftwarePurpur,
				Version:    "26.3",
				Build:      "2661",
				SHA256:     "2222222222222222222222222222222222222222222222222222222222222222",
				TreeDigest: "3333333333333333333333333333333333333333333333333333333333333333",
				Image:      "ghcr.io/spawnery/server:golden",
			},
		},
	}
}

func TestTheProxyPodDigestHasNotMoved(t *testing.T) {
	got, err := DesiredProxyHash(goldenNetwork(), goldenProxyGroup(), goldenAgentEndpoint, goldenConfigValues)
	if err != nil {
		t.Fatalf("DesiredProxyHash: %v", err)
	}
	if got != goldenProxyDigest {
		t.Errorf(`DesiredProxyHash = %q, want the pinned %q.

Something in the proxy pod render moved. That is not necessarily wrong, but it
is never small: the operator rolls a ProxyGroup when this digest stops matching
the one stamped on its running pods, so the next operator upgrade will perform a
rolling changeover of EVERY ProxyGroup in EVERY installation, moving the players
on them.

If that is what the change is for, update goldenProxyDigest to %[1]q and say so
in the commit message -- the release that carries it has to say it too. If it is
not, this is the accident it exists to catch, and the render change belongs
behind something a group opts into rather than in the shape every group renders.`,
			got, goldenProxyDigest)
	}
}

func TestTheServerPodDigestHasNotMoved(t *testing.T) {
	got, err := DesiredServerHash(goldenNetwork(), goldenServerGroup(), goldenConfigValues)
	if err != nil {
		t.Fatalf("DesiredServerHash: %v", err)
	}
	if got != goldenServerDigest {
		t.Errorf(`DesiredServerHash = %q, want the pinned %q.

Something in the server pod render moved. The stakes are higher than the proxy
side's: the operator rolls a ServerGroup when this digest stops matching, and a
rolled server is a world stopped and started again, one ordinal at a time, for
every ServerGroup in every installation on the next operator upgrade.

If that is what the change is for, update goldenServerDigest to %[1]q and say so
in the commit message -- the release that carries it has to say it too.`,
			got, goldenServerDigest)
	}
}

func TestTheMatchSizingFieldsDoNotMoveThePodHash(t *testing.T) {
	group := func(perServer, spare int32) *spawneryv1alpha1.ServerGroup {
		g := goldenEphemeralServerGroup()
		g.Spec.Matches = &spawneryv1alpha1.MatchesSpec{
			PerServer:    perServer,
			SpareMatches: ptr.To(spare),
			Games:        []spawneryv1alpha1.GameSpec{{Name: "skyduel", MaxPlayers: 10}},
		}
		return g
	}
	hash := func(g *spawneryv1alpha1.ServerGroup) string {
		t.Helper()
		h, err := DesiredServerHash(goldenNetwork(), g, goldenConfigValues)
		if err != nil {
			t.Fatalf("DesiredServerHash: %v", err)
		}
		return h
	}
	before := hash(group(2, 1))
	if after := hash(group(3, 4)); after != before {
		t.Fatalf("DesiredServerHash = %q after perServer 2 to 3 and spareMatches 1 to 4, want %q: sizing a group must not roll it", after, before)
	}
}

func TestTheGameFieldsDoNotMoveThePodHash(t *testing.T) {
	hash := func(game spawneryv1alpha1.GameSpec) string {
		t.Helper()
		g := goldenEphemeralServerGroup()
		g.Spec.Matches = &spawneryv1alpha1.MatchesSpec{
			PerServer: 2,
			Games:     []spawneryv1alpha1.GameSpec{game},
		}
		h, err := DesiredServerHash(goldenNetwork(), g, goldenConfigValues)
		if err != nil {
			t.Fatalf("DesiredServerHash: %v", err)
		}
		return h
	}
	base := spawneryv1alpha1.GameSpec{Name: "skyduel", MaxPlayers: 10}
	want := hash(base)

	for name, edit := range map[string]func(*spawneryv1alpha1.GameSpec){
		"openMatches-zero": func(g *spawneryv1alpha1.GameSpec) { g.OpenMatches = ptr.To[int32](0) },
		"openMatches-four": func(g *spawneryv1alpha1.GameSpec) { g.OpenMatches = ptr.To[int32](4) },
		"maxPlayers":       func(g *spawneryv1alpha1.GameSpec) { g.MaxPlayers = 20 },
		"maxMatches":       func(g *spawneryv1alpha1.GameSpec) { g.MaxMatches = ptr.To[int32](3) },
		"maxSeconds":       func(g *spawneryv1alpha1.GameSpec) { g.MaxSeconds = ptr.To[int32](600) },
		"rejoinSeconds":    func(g *spawneryv1alpha1.GameSpec) { g.RejoinSeconds = ptr.To[int32](0) },
	} {
		t.Run(name, func(t *testing.T) {
			game := base
			edit(&game)
			if got := hash(game); got != want {
				t.Fatalf("DesiredServerHash = %q after changing %s, want %q: editing a game's fields must not roll the group", got, name, want)
			}
		})
	}
}

func TestTheEphemeralServerPodDigestHasNotMoved(t *testing.T) {
	got, err := DesiredServerHash(goldenNetwork(), goldenEphemeralServerGroup(), goldenConfigValues)
	if err != nil {
		t.Fatalf("DesiredServerHash: %v", err)
	}
	if got != goldenEphemeralServerDigest {
		t.Errorf(`DesiredServerHash = %q, want the pinned %q.

Something in the *ephemeral* server pod render moved -- the half the persistent
fixture above cannot see. The stakes are the sibling's: every ephemeral
ServerGroup in every installation is rolled on the next operator upgrade, as
many at a time as spec.update.maxUnavailable allows -- an ephemeral group has
no ordinals to count through -- and for a group running rounds that means every
round in progress ends as its server drains.

If that is what the change is for, update goldenEphemeralServerDigest to %[1]q
and say so in the commit message -- the release that carries it has to say it
too.`,
			got, goldenEphemeralServerDigest)
	}
}

func TestTheSoftwareServerPodDigestHasNotMoved(t *testing.T) {
	got, err := DesiredServerHash(goldenNetwork(), goldenSoftwareServerGroup(), goldenConfigValues)
	if err != nil {
		t.Fatalf("DesiredServerHash: %v", err)
	}
	if got != goldenSoftwareServerDigest {
		t.Errorf(`DesiredServerHash = %q, want the pinned %q.

Something in the render of a pod whose build comes from the depot moved: the
fetch init container, the software volume, or anything the other fixtures
share. Every ServerGroup with spec.software rolls on the next operator upgrade.

If that is what the change is for, update goldenSoftwareServerDigest to %[1]q
and say so in the commit message -- the release that carries it has to say it
too.`,
			got, goldenSoftwareServerDigest)
	}
}
