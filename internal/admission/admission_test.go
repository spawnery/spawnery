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
	"strings"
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

var shaA, shaB = strings.Repeat("a", 64), strings.Repeat("b", 64)

func softwareReady(status metav1.ConditionStatus, reason string) metav1.Condition {
	return metav1.Condition{Type: spawneryv1alpha1.ConditionSoftwareReady, Status: status, Reason: reason}
}

func served(version, build, sha string) *spawneryv1alpha1.SoftwareStatus {
	return &spawneryv1alpha1.SoftwareStatus{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: version, Build: build, SHA256: sha,
		TreeDigest: shaB, Image: "ghcr.io/spawnery/server:0.38.1",
	}
}

// withSoftware asks for purpur 26.3 latest, pinned to pin when it is set.
func withSoftware(g *spawneryv1alpha1.ServerGroup, pin string, status *spawneryv1alpha1.SoftwareStatus) *spawneryv1alpha1.ServerGroup {
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: "latest", SHA256: pin,
	}
	g.Status.Software = status
	return g
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name       string
		g          *spawneryv1alpha1.ServerGroup
		notJudged  bool
		refusedFor string
		network    bool
		software   bool
		pending    bool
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
		{name: "software in the depot",
			g: withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				softwareReady(metav1.ConditionTrue, spawneryv1alpha1.ReasonSoftwareInDepot)), "", served("26.3", "2661", shaA))},
		{name: "software never resolved",
			g:          withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted)), "", nil),
			refusedFor: spawneryv1alpha1.ReasonSoftwarePreparing, software: true, pending: true},
		{name: "a version change whose build is being prepared",
			g: withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				softwareReady(metav1.ConditionFalse, spawneryv1alpha1.ReasonSoftwarePreparing)), "", served("1.21.11", "2568", shaA)),
			refusedFor: spawneryv1alpha1.ReasonSoftwarePreparing, software: true, pending: true},
		{name: "the API server refused the preparation job",
			g: withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				softwareReady(metav1.ConditionFalse, spawneryv1alpha1.ReasonPreparationRefused)), "", nil),
			refusedFor: spawneryv1alpha1.ReasonPreparationRefused, software: true, pending: true},
		{name: "a failed preparation is retried with no edit to the group",
			g: withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				softwareReady(metav1.ConditionFalse, spawneryv1alpha1.ReasonPreparationFailed)), "", nil),
			refusedFor: spawneryv1alpha1.ReasonPreparationFailed, software: true, pending: true},
		{name: "a pin the build does not match",
			g: withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				softwareReady(metav1.ConditionFalse, spawneryv1alpha1.ReasonDigestMismatch)), shaB, served("26.3", "2661", shaA)),
			refusedFor: spawneryv1alpha1.ReasonDigestMismatch, software: true},
		{name: "a ready condition beside a status that does not serve the spec",
			g: withSoftware(group(2, 2, accepted(metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted),
				softwareReady(metav1.ConditionTrue, spawneryv1alpha1.ReasonSoftwareInDepot)), shaB, served("26.3", "2661", shaA)),
			refusedFor: spawneryv1alpha1.ReasonSoftwarePreparing, software: true, pending: true},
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
				if refusal.Software != tc.software || refusal.SoftwarePending() != tc.pending {
					t.Errorf("Software, SoftwarePending = %v, %v; want %v, %v",
						refusal.Software, refusal.SoftwarePending(), tc.software, tc.pending)
				}
			default:
				if err != nil {
					t.Fatalf("Check = %v, want nil", err)
				}
			}
		})
	}
}
