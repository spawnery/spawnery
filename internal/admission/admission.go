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

// Package admission reads the ServerGroup controller's verdict on whether a
// group may have servers. The group's own sizing pass decides that itself;
// this is for the two places that create for an OnDemand group outside it,
// internal/agentserver (the member) and internal/controller (its pod), which
// may not import each other.
package admission

import (
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/software"
)

// ErrNotJudged is a group whose current generation the ServerGroup controller
// has not published a verdict on yet. It clears by itself.
var ErrNotJudged = errors.New("the operator has not judged that group's current spec yet")

// Refusal is the ServerGroup controller's published reason for creating
// nothing in a group.
type Refusal struct {
	Reason  string
	Message string
	// Software is a refusal on SoftwareReady rather than Accepted.
	Software bool
}

func (r *Refusal) Error() string {
	if r.Software {
		return fmt.Sprintf("that group's software is not ready (%s): %s", r.Reason, r.Message)
	}
	return fmt.Sprintf("that group is not accepted (%s): %s", r.Reason, r.Message)
}

// NetworkUnusable is a refusal for the group's Network rather than its spec:
// it clears when the Network appears or is accepted, with no edit to the
// group.
func (r *Refusal) NetworkUnusable() bool {
	return !r.Software && (r.Reason == spawneryv1alpha1.ReasonNetworkNotFound ||
		r.Reason == spawneryv1alpha1.ReasonNetworkNotAccepted)
}

// SoftwarePending is a refusal that clears once the build is in the depot,
// with no edit to the group.
func (r *Refusal) SoftwarePending() bool {
	return r.Software && (r.Reason == spawneryv1alpha1.ReasonSoftwarePreparing ||
		r.Reason == spawneryv1alpha1.ReasonUpstreamUnreachable ||
		r.Reason == spawneryv1alpha1.ReasonDepotUnreachable ||
		r.Reason == spawneryv1alpha1.ReasonPreparationRefused ||
		r.Reason == spawneryv1alpha1.ReasonPreparationFailed)
}

// Check returns nil when servers may be created for g, ErrNotJudged, or a
// *Refusal.
//
// The conditions carry no observedGeneration of their own; the controller
// writes them in the same status update as status.observedGeneration, so that
// field dates them.
func Check(g *spawneryv1alpha1.ServerGroup) error {
	accepted := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionAccepted)
	if accepted == nil || g.Status.ObservedGeneration != g.Generation {
		return ErrNotJudged
	}
	if accepted.Status != metav1.ConditionTrue {
		return &Refusal{Reason: accepted.Reason, Message: accepted.Message}
	}
	// The controller reports a foreign ConfigMap on Degraded, since the group
	// still keeps its budget and condemns; it only creates nothing.
	if degraded := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionDegraded); degraded != nil &&
		degraded.Status == metav1.ConditionTrue && degraded.Reason == spawneryv1alpha1.ReasonConfigMapNotOurs {
		return &Refusal{Reason: degraded.Reason, Message: degraded.Message}
	}
	if g.Spec.Software == nil {
		return nil
	}
	ready := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionSoftwareReady)
	switch {
	case ready == nil:
		return &Refusal{Software: true, Reason: spawneryv1alpha1.ReasonSoftwarePreparing,
			Message: "the operator has not resolved spec.software yet"}
	case ready.Status != metav1.ConditionTrue:
		return &Refusal{Software: true, Reason: ready.Reason, Message: ready.Message}
	case !SoftwareServes(g.Spec.Software, g.Status.Software):
		return &Refusal{Software: true, Reason: spawneryv1alpha1.ReasonSoftwarePreparing,
			Message: "status.software does not run what spec.software names yet"}
	}
	return nil
}

// SoftwareServes is whether pods built from status run what spec asks for.
func SoftwareServes(spec *spawneryv1alpha1.SoftwareSpec, status *spawneryv1alpha1.SoftwareStatus) bool {
	if status == nil || status.TreeDigest == "" || status.Image == "" ||
		status.Type != spec.Type || status.Version != spec.Version {
		return false
	}
	if spec.Build != "" && spec.Build != software.Latest && status.Build != spec.Build {
		return false
	}
	return spec.SHA256 == "" || status.SHA256 == spec.SHA256
}
