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
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/software"
)

const (
	softwareGate      = "SPAWNERY_E2E_SOFTWARE"
	softwareNamespace = "minecraft-software"
	softwareManifest  = "test/e2e/manifests/software.yaml"
	softwareServers   = "lobby"
	softwareProxies   = "gateway"
)

// TestASoftwareGroupComesUpFromTheDepot runs only in hack/e2e.sh's second phase, after the startup deadline is raised.
func TestASoftwareGroupComesUpFromTheDepot(t *testing.T) {
	if os.Getenv(softwareGate) != "1" {
		t.Skip("set " + softwareGate + "=1 to run the software phase; hack/e2e.sh does this " +
			"after the main suite, once the startup deadline is one a real server can meet")
	}

	applyManifest(t, softwareManifest)
	applied := time.Now()

	var server spawneryv1alpha1.ServerGroup
	var proxy spawneryv1alpha1.ProxyGroup
	getGroups := func() error {
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: softwareNamespace, Name: softwareServers}, &server); err != nil {
			return err
		}
		return k8s.Get(ctx, client.ObjectKey{Namespace: softwareNamespace, Name: softwareProxies}, &proxy)
	}
	if err := getGroups(); err != nil {
		t.Fatalf("read the groups back: %v", err)
	}
	serverRef := testedRef(t, softwareServers, server.Spec.Software)
	proxyRef := testedRef(t, softwareProxies, proxy.Spec.Software)

	jobs := waitForPreparation(t, serverRef, proxyRef)
	for _, j := range jobs {
		if j.Status.StartTime != nil && j.Status.CompletionTime != nil {
			t.Logf("measured: Job %s ran %s", j.Name,
				j.Status.CompletionTime.Sub(j.Status.StartTime.Time).Round(time.Second))
		}
	}
	eventually(t, 2*time.Minute, "the finished preparation Jobs deleted", func() (bool, string) {
		var list batchv1.JobList
		if err := k8s.List(ctx, &list, client.InNamespace(operatorNamespace),
			client.MatchingLabels(podspec.PrepareJobLabels())); err != nil {
			return false, err.Error()
		}
		var left []string
		for _, j := range list.Items {
			left = append(left, j.Name)
		}
		return len(left) == 0, strings.Join(left, ", ")
	})

	type group struct {
		name   string
		conds  *[]metav1.Condition
		status **spawneryv1alpha1.SoftwareStatus
		ref    software.Ref
	}
	groups := []group{
		{softwareServers, &server.Status.Conditions, &server.Status.Software, serverRef},
		{softwareProxies, &proxy.Status.Conditions, &proxy.Status.Software, proxyRef},
	}
	eventually(t, 3*time.Minute, "both groups SoftwareReady=True with a tree digest", func() (bool, string) {
		if err := getGroups(); err != nil {
			return false, err.Error()
		}
		var waiting []string
		for _, g := range groups {
			ready := meta.FindStatusCondition(*g.conds, spawneryv1alpha1.ConditionSoftwareReady)
			switch {
			case ready == nil:
				waiting = append(waiting, g.name+": no SoftwareReady yet")
			case ready.Status != metav1.ConditionTrue:
				waiting = append(waiting, fmt.Sprintf("%s: SoftwareReady=%s %s: %s", g.name, ready.Status, ready.Reason, ready.Message))
			case *g.status == nil || (*g.status).TreeDigest == "":
				waiting = append(waiting, g.name+": SoftwareReady=True, status.software.treeDigest empty")
			}
		}
		return len(waiting) == 0, strings.Join(waiting, "; ")
	})
	for _, g := range groups {
		st := *g.status
		if st.Build != g.ref.Build || st.Version != g.ref.Version || !st.Tested {
			t.Errorf("%s: status.software is %+v, want %s and tested", g.name, *st, g.ref.Key())
		}
		if tested := meta.FindStatusCondition(*g.conds, spawneryv1alpha1.ConditionSoftwareTested); tested == nil ||
			tested.Status != metav1.ConditionTrue {
			t.Errorf("%s: SoftwareTested is %+v, want True for a version tested.json lists", g.name, tested)
		}
	}

	var ready spawneryv1alpha1.Server
	eventually(t, 8*time.Minute, "a lobby server Ready and registered with the proxy", func() (bool, string) {
		var list spawneryv1alpha1.ServerList
		if err := k8s.List(ctx, &list, client.InNamespace(softwareNamespace),
			client.MatchingLabels{podspec.LabelGroup: softwareServers}); err != nil {
			return false, err.Error()
		}
		var states []string
		for _, s := range list.Items {
			if s.Status.Phase == string(phase.Ready) && s.Status.Registered {
				ready = s
				return true, ""
			}
			states = append(states, fmt.Sprintf("%s %s registered=%t; %s",
				s.Name, s.Status.Phase, s.Status.Registered, podTrouble(t, softwareNamespace, s.Status.PodName)))
		}
		return false, strings.Join(states, " | ")
	})
	if ready.Status.ReadySince != nil && ready.CreationTimestamp.After(applied.Add(-time.Second)) {
		t.Logf("measured: %s Ready %s after its Server was created, %s after the manifest was applied",
			ready.Name, ready.Status.ReadySince.Sub(ready.CreationTimestamp.Time).Round(time.Second),
			ready.Status.ReadySince.Sub(applied).Round(time.Second))
	}

	var pod corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: softwareNamespace, Name: ready.Status.PodName}, &pod); err != nil {
		t.Fatalf("read the pod of %s: %v", ready.Name, err)
	}
	fetchedFromTheDepot(t, &pod)

	eventually(t, 3*time.Minute, "the proxy pod Ready", func() (bool, string) {
		var pods corev1.PodList
		if err := k8s.List(ctx, &pods, client.InNamespace(softwareNamespace),
			client.MatchingLabels{podspec.LabelRole: podspec.RoleProxy, podspec.LabelGroup: softwareProxies}); err != nil {
			return false, err.Error()
		}
		if len(pods.Items) != 1 {
			return false, fmt.Sprintf("%d proxy pods", len(pods.Items))
		}
		return podReady(&pods.Items[0]), podTrouble(t, softwareNamespace, pods.Items[0].Name)
	})
	proxyPods := groupPodsIn(t, softwareNamespace, podspec.RoleProxy, softwareProxies)
	fetchedFromTheDepot(t, &proxyPods[0])

	t.Run("an untested version warns on apply", anUntestedVersionWarnsOnApply)
	t.Run("the operator was never denied", theOperatorWasNeverDenied)
}

// testedRef fails the test when the manifest has drifted from tested.json,
// whose builds and digests it is meant to name.
func testedRef(t *testing.T, group string, spec *spawneryv1alpha1.SoftwareSpec) software.Ref {
	t.Helper()
	if spec == nil {
		t.Fatalf("%s in %s has no spec.software", group, softwareManifest)
	}
	for _, p := range software.Pins() {
		if string(p.Type) == string(spec.Type) && p.Version == spec.Version {
			if p.Build != spec.Build || p.SHA256 != spec.SHA256 {
				t.Fatalf("%s in %s names %s %s build %s sha256 %s; internal/software/tested.json pins build %s sha256 %s",
					group, softwareManifest, spec.Type, spec.Version, spec.Build, spec.SHA256, p.Build, p.SHA256)
			}
			return software.Ref{Type: p.Type, Version: p.Version, Build: p.Build}
		}
	}
	t.Fatalf("%s in %s names %s %s, which internal/software/tested.json does not list", group, softwareManifest, spec.Type, spec.Version)
	return software.Ref{}
}

// waitForPreparation waits for one succeeded Job per build and fails at once
// on a second Job for a build or a failed one. A Job seen and then gone
// succeeded: the operator deletes it once the depot holds its build, which
// can be before a poll sees it Complete.
func waitForPreparation(t *testing.T, refs ...software.Ref) []batchv1.Job {
	t.Helper()
	var done []batchv1.Job
	seen := map[string]batchv1.Job{}
	eventually(t, 10*time.Minute, "one preparation Job per build to succeed", func() (bool, string) {
		var list batchv1.JobList
		if err := k8s.List(ctx, &list, client.InNamespace(operatorNamespace),
			client.MatchingLabels(podspec.PrepareJobLabels())); err != nil {
			return false, err.Error()
		}
		done = done[:0]
		var waiting []string
		for _, ref := range refs {
			var mine []batchv1.Job
			for _, j := range list.Items {
				if j.Annotations[podspec.AnnotationSoftwareKey] == ref.Key() {
					mine = append(mine, j)
				}
			}
			if len(mine) == 1 {
				seen[ref.Key()] = mine[0]
			}
			switch {
			case len(mine) > 1:
				t.Fatalf("%d Jobs prepare %s; the operator creates at most one per build", len(mine), ref.Key())
			case len(mine) == 0:
				if j, ok := seen[ref.Key()]; ok {
					done = append(done, j)
				} else {
					waiting = append(waiting, ref.Key()+": no Job yet")
				}
			case mine[0].Name != ref.JobName():
				t.Fatalf("the Job preparing %s is %s, want %s", ref.Key(), mine[0].Name, ref.JobName())
			case jobCondition(&mine[0], batchv1.JobFailed):
				t.Fatalf("the Job preparing %s failed:\n%s", ref.Key(), jobLog(&mine[0]))
			case jobCondition(&mine[0], batchv1.JobComplete):
				done = append(done, mine[0])
			default:
				waiting = append(waiting, fmt.Sprintf("%s: %s active=%d failed=%d",
					ref.Key(), mine[0].Name, mine[0].Status.Active, mine[0].Status.Failed))
			}
		}
		return len(waiting) == 0, strings.Join(waiting, "; ")
	})
	return done
}

func jobCondition(j *batchv1.Job, typ batchv1.JobConditionType) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == typ && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func jobLog(j *batchv1.Job) string {
	execCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(execCtx, "kubectl", "-n", j.Namespace, "logs", "job/"+j.Name, "--tail=50").CombinedOutput()
	if err != nil {
		return fmt.Sprintf("(kubectl logs job/%s: %v) %s", j.Name, err, out)
	}
	return string(out)
}

func fetchedFromTheDepot(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	for _, c := range pod.Status.InitContainerStatuses {
		if c.Name != podspec.FetchContainerName {
			continue
		}
		if c.State.Terminated == nil || c.State.Terminated.ExitCode != 0 {
			t.Errorf("init container %s of %s: %+v, want terminated with exit code 0", c.Name, pod.Name, c.State)
		}
		return
	}
	t.Errorf("pod %s has no init container %s, so it did not take its build from the depot", pod.Name, podspec.FetchContainerName)
}

func groupPodsIn(t *testing.T, namespace, role, group string) []corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	if err := k8s.List(ctx, &pods, client.InNamespace(namespace),
		client.MatchingLabels{podspec.LabelRole: role, podspec.LabelGroup: group}); err != nil {
		t.Fatalf("list %s pods of %s: %v", role, group, err)
	}
	if len(pods.Items) == 0 {
		t.Fatalf("no %s pod of %s", role, group)
	}
	return pods.Items
}

const untestedGroup = `apiVersion: spawnery.cloud/v1alpha1
kind: ServerGroup
metadata:
  name: folia
  namespace: minecraft-software
spec:
  networkRef:
    name: software
  type: Ephemeral
  software:
    type: folia
    version: "26.3"
  maxPlayers: 20
  scaling:
    minReplicas: 0
    maxReplicas: 1
    spareSlots: 0
`

// anUntestedVersionWarnsOnApply goes through kubectl, because the warning is
// for the person applying: the chart's ValidatingAdmissionPolicy answers with
// it and kubectl prints it on stderr.
func anUntestedVersionWarnsOnApply(t *testing.T) {
	execCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(execCtx, "kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(untestedGroup)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kubectl apply the folia group: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}
	t.Cleanup(func() {
		_ = k8s.Delete(ctx, &spawneryv1alpha1.ServerGroup{
			ObjectMeta: metav1.ObjectMeta{Namespace: softwareNamespace, Name: "folia"},
		})
	})
	if !strings.Contains(stderr.String(), "Warning: ") || !strings.Contains(stderr.String(), "untested") {
		t.Fatalf("kubectl apply of folia 26.3 printed no untested warning on stderr:\nstdout: %s\nstderr: %s",
			stdout.String(), stderr.String())
	}
	t.Logf("kubectl apply: %s", strings.TrimSpace(stderr.String()))
}
