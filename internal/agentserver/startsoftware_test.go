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

package agentserver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/admission"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
)

// softwareGroup asks for purpur 1.21.11 while its status still holds 26.3.
func softwareGroup(pin string, ready metav1.ConditionStatus, reason string) *spawneryv1alpha1.ServerGroup {
	g := ceilingGroup(5)
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: "1.21.11", Build: "latest", SHA256: pin,
	}
	g.Status.Software = &spawneryv1alpha1.SoftwareStatus{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: "2661",
		SHA256: strings.Repeat("a", 64), TreeDigest: strings.Repeat("b", 64), Image: "ghcr.io/spawnery/server:0.38.1",
	}
	meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{
		Type: spawneryv1alpha1.ConditionSoftwareReady, Status: ready, Reason: reason,
	})
	return g
}

func TestAStartWaitsForTheGroupsSoftware(t *testing.T) {
	ctx := context.Background()
	caller := grpcauth.Identity{Namespace: "minecraft", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy}
	for _, tc := range []struct {
		name   string
		group  *spawneryv1alpha1.ServerGroup
		answer agentpb.RequestError_Reason
	}{
		{"a version change being prepared",
			softwareGroup("", metav1.ConditionFalse, spawneryv1alpha1.ReasonSoftwarePreparing),
			agentpb.RequestError_UNAVAILABLE},
		{"a failed preparation, retried by the operator",
			softwareGroup("", metav1.ConditionFalse, spawneryv1alpha1.ReasonPreparationFailed),
			agentpb.RequestError_UNAVAILABLE},
		{"a pin the build does not match",
			softwareGroup(strings.Repeat("c", 64), metav1.ConditionFalse, spawneryv1alpha1.ReasonDigestMismatch),
			agentpb.RequestError_REFUSED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := fakeClient(t, tc.group)
			w := KubeWriter{Client: api, Reader: api, Clock: time.Now}

			_, err := w.StartServer(ctx, "minecraft", "private-servers", "one", nil)
			var refusal *admission.Refusal
			if !errors.As(err, &refusal) || !refusal.Software {
				t.Fatalf("err = %v, want a refusal on the group's software", err)
			}
			if got := membersOf(t, api, "private-servers"); len(got) != 0 {
				t.Fatalf("members = %v, want none", got)
			}
			s := &Server{opts: Options{Writer: w}, requestRate: newRequestLimiter(time.Now)}
			resp := s.answerStartServer(ctx, logr.Discard(), caller, 7,
				&agentpb.StartServerRequest{Group: "private-servers", Key: "one"})
			if got := resp.GetError().GetReason(); got != tc.answer {
				t.Errorf("reason = %v (%s), want %v", got, resp.GetError().GetMessage(), tc.answer)
			}
		})
	}

	t.Run("the new build in the depot", func(t *testing.T) {
		g := softwareGroup("", metav1.ConditionTrue, spawneryv1alpha1.ReasonSoftwareInDepot)
		g.Status.Software.Version, g.Status.Software.Build = "1.21.11", "2568"
		api := fakeClient(t, g)
		w := KubeWriter{Client: api, Reader: api, Clock: time.Now}
		if _, err := w.StartServer(ctx, "minecraft", "private-servers", "one", nil); err != nil {
			t.Fatalf("err = %v, want the member started", err)
		}
	})
}
