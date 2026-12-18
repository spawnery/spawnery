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

package rbacaudit_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/software"
	"github.com/spawnery/spawnery/internal/testenv"
)

type collectedWarnings struct {
	mu    sync.Mutex
	texts []string
}

func (w *collectedWarnings) HandleWarningHeader(_ int, _ string, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.texts = append(w.texts, text)
}

func (w *collectedWarnings) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	got := w.texts
	w.texts = nil
	return got
}

func TestTheChartWarnsAboutUntestedSoftwareAndNeverRefuses(t *testing.T) {
	var policy admissionregistrationv1.ValidatingAdmissionPolicy
	var policyBinding admissionregistrationv1.ValidatingAdmissionPolicyBinding
	renderedManifest(t, "ValidatingAdmissionPolicy/spawnery-untested-software", &policy)
	renderedManifest(t, "ValidatingAdmissionPolicyBinding/spawnery-untested-software", &policyBinding)
	apply(t, &policy, &policyBinding)

	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	warnings := &collectedWarnings{}
	cfg := rest.CopyConfig(testenv.Config(t))
	cfg.WarningHandler = warnings
	warned, err := client.New(cfg, client.Options{Scheme: c.Scheme()})
	if err != nil {
		t.Fatalf("client with a warning handler: %v", err)
	}

	serverGroup := func(typ spawneryv1alpha1.SoftwareType, version string) *spawneryv1alpha1.ServerGroup {
		return &spawneryv1alpha1.ServerGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: ns},
			Spec: spawneryv1alpha1.ServerGroupSpec{
				NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
				Type:       spawneryv1alpha1.ServerGroupEphemeral,
				MaxPlayers: 100,
				Scaling:    &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 2, SpareSlots: 10},
				Software:   &spawneryv1alpha1.SoftwareSpec{Type: typ, Version: version},
			},
		}
	}
	proxyGroup := func(version string) *spawneryv1alpha1.ProxyGroup {
		return &spawneryv1alpha1.ProxyGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "edge", Namespace: ns},
			Spec: spawneryv1alpha1.ProxyGroupSpec{
				NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
				Replicas:   1,
				Expose:     spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer},
				Routing:    spawneryv1alpha1.RoutingSpec{FallbackGroups: []string{"lobby"}},
				Software:   &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwareVelocity, Version: version},
			},
		}
	}
	message := func(typ software.Type) string {
		if software.TestedSummary(typ) == "" {
			return "spawnery tests no version of " + string(typ) + "; this version is untested and nothing is guaranteed"
		}
		return "spawnery tests " + string(typ) + " on " + software.TestedSummary(typ) +
			"; this version is untested and nothing is guaranteed"
	}
	create := func(obj client.Object) []string {
		t.Helper()
		warnings.take()
		if err := warned.Create(ctx, obj, client.DryRunAll); err != nil {
			t.Fatalf("create %T with untested or tested software was refused: %v", obj, err)
		}
		return warnings.take()
	}
	contains := func(texts []string, want string) bool {
		for _, text := range texts {
			if strings.Contains(text, want) {
				return true
			}
		}
		return false
	}

	// The policy is compiled and picked up asynchronously after its creation.
	deadline := time.Now().Add(30 * time.Second)
	for !contains(create(serverGroup(spawneryv1alpha1.SoftwarePaper, "9.9")), "untested") {
		if time.Now().After(deadline) {
			t.Fatal("an untested paper version drew no warning: the policy never took effect")
		}
		time.Sleep(200 * time.Millisecond)
	}

	if got := create(serverGroup(spawneryv1alpha1.SoftwarePaper, "9.9")); !contains(got, message(software.Paper)) {
		t.Errorf("warnings for paper 9.9 = %q, want one containing %q", got, message(software.Paper))
	}
	if got := create(serverGroup(spawneryv1alpha1.SoftwarePurpur, "9.9")); !contains(got, message(software.Purpur)) {
		t.Errorf("warnings for purpur 9.9 = %q, want one containing %q", got, message(software.Purpur))
	}
	if got := create(serverGroup(spawneryv1alpha1.SoftwareFolia, "9.9")); !contains(got, message(software.Folia)) {
		t.Errorf("warnings for folia 9.9 = %q, want one containing %q", got, message(software.Folia))
	}
	if got := create(proxyGroup("9.9.9")); !contains(got, message(software.Velocity)) {
		t.Errorf("warnings for velocity 9.9.9 = %q, want one containing %q", got, message(software.Velocity))
	}

	for _, p := range software.Pins() {
		var obj client.Object = serverGroup(spawneryv1alpha1.SoftwareType(p.Type), p.Version)
		if p.Type == software.Velocity {
			obj = proxyGroup(p.Version)
		}
		if got := create(obj); contains(got, "untested") {
			t.Errorf("%s %s is tested and drew a warning: %q", p.Type, p.Version, got)
		}
	}

	tested := serverGroup(spawneryv1alpha1.SoftwarePaper, "26.3")
	if err := c.Create(ctx, tested); err != nil {
		t.Fatalf("create the tested group: %v", err)
	}
	tested.Spec.Software.Version = "9.9"
	warnings.take()
	if err := warned.Update(ctx, tested, client.DryRunAll); err != nil {
		t.Fatalf("moving a group to an untested version was refused: %v", err)
	}
	if got := warnings.take(); !contains(got, message(software.Paper)) {
		t.Errorf("warnings for an update to paper 9.9 = %q, want one containing %q", got, message(software.Paper))
	}

	if err := c.Get(ctx, client.ObjectKeyFromObject(tested), tested); err != nil {
		t.Fatalf("get the tested group: %v", err)
	}
	tested.Spec.Software.Version = "9.9"
	if err := c.Update(ctx, tested); err != nil {
		t.Fatalf("move the group to an untested version: %v", err)
	}
	tested.Labels = map[string]string{"example.com/team": "lobby"}
	warnings.take()
	if err := warned.Update(ctx, tested, client.DryRunAll); err != nil {
		t.Fatalf("a label-only update was refused: %v", err)
	}
	if got := warnings.take(); contains(got, "untested") {
		t.Errorf("a label-only update of an untested group drew a warning: %q", got)
	}

	edge := proxyGroup("4.3.2-SNAPSHOT")
	if err := c.Create(ctx, edge); err != nil {
		t.Fatalf("create the tested proxy group: %v", err)
	}
	edge.Spec.Software.Version = "9.9.9"
	warnings.take()
	if err := warned.Update(ctx, edge, client.DryRunAll); err != nil {
		t.Fatalf("moving a proxy group to an untested version was refused: %v", err)
	}
	if got := warnings.take(); !contains(got, message(software.Velocity)) {
		t.Errorf("warnings for a proxy group update to velocity 9.9.9 = %q, want one containing %q", got, message(software.Velocity))
	}

	image := serverGroup(spawneryv1alpha1.SoftwarePaper, "26.3")
	image.Name = "image-only"
	image.Spec.Software = nil
	image.Spec.Image = "ghcr.io/spawnery/paper:1.21.4-0.1.0"
	if got := create(image); contains(got, "untested") {
		t.Errorf("a group that names an image and no software drew a warning: %q", got)
	}
}
