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

package admission

import (
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

func group(generation, observed int64, conds ...metav1.Condition) *spawneryv1alpha1.ServerGroup {
	g := &spawneryv1alpha1.ServerGroup{}
	g.Generation = generation
	g.Status.ObservedGeneration = observed
	g.Status.Conditions = conds
	return g
}

func accepted(status metav1.ConditionStatus, reason string) metav1.Condition {
	return metav1.Condition{Type: spawneryv1alpha1.ConditionAccepted, Status: status, Reason: reason}
}

func degraded(status metav1.ConditionStatus, reason string) metav1.Condition {
	return metav1.Condition{Type: spawneryv1alpha1.ConditionDegraded, Status: status, Reason: reason}
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name       string
		g          *spawneryv1alpha1.ServerGroup
		notJudged  bool
		refusedFor string
		network    bool
	}{
		{name: "accepted at the current generation",
			g: group(3, 3, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted))},
		{name: "never judged", g: group(1, 0), notJudged: true},
		{name: "accepted at an earlier generation",
			g: group(4, 3, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted)), notJudged: true},
		{name: "refused at an earlier generation is not a refusal of this one",
			g: group(4, 3, accepted(metav1.ConditionFalse, spawneryv1alpha1.ReasonSchedulingNotAllowed)), notJudged: true},
		{name: "refused its scheduling",
			g:          group(2, 2, accepted(metav1.ConditionFalse, spawneryv1alpha1.ReasonSchedulingNotAllowed)),
			refusedFor: spawneryv1alpha1.ReasonSchedulingNotAllowed},
		{name: "refused a volume",
			g:          group(2, 2, accepted(metav1.ConditionFalse, spawneryv1alpha1.ReasonPluginVolumesDisabled)),
			refusedFor: spawneryv1alpha1.ReasonPluginVolumesDisabled},
		{name: "no network",
			g:          group(2, 2, accepted(metav1.ConditionFalse, spawneryv1alpha1.ReasonNetworkNotFound)),
			refusedFor: spawneryv1alpha1.ReasonNetworkNotFound, network: true},
		{name: "network not accepted",
			g:          group(2, 2, accepted(metav1.ConditionFalse, spawneryv1alpha1.ReasonNetworkNotAccepted)),
			refusedFor: spawneryv1alpha1.ReasonNetworkNotAccepted, network: true},
		{name: "accepted but its ConfigMap is someone else's",
			g: group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				degraded(metav1.ConditionTrue, spawneryv1alpha1.ReasonConfigMapNotOurs)),
			refusedFor: spawneryv1alpha1.ReasonConfigMapNotOurs},
		{name: "degraded by failing starts still creates",
			g: group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				degraded(metav1.ConditionTrue, spawneryv1alpha1.ReasonCrashLoopBackoff))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.g)
			var refusal *Refusal
			switch {
			case tc.notJudged:
				if !errors.Is(err, ErrNotJudged) {
					t.Fatalf("Check = %v, want ErrNotJudged", err)
				}
			case tc.refusedFor != "":
				if !errors.As(err, &refusal) || refusal.Reason != tc.refusedFor {
					t.Fatalf("Check = %v, want a refusal for %s", err, tc.refusedFor)
				}
				if refusal.NetworkUnusable() != tc.network {
					t.Errorf("NetworkUnusable = %v, want %v", refusal.NetworkUnusable(), tc.network)
				}
			default:
				if err != nil {
					t.Fatalf("Check = %v, want nil", err)
				}
			}
		})
	}
}
