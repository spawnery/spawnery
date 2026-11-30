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
)

// ErrNotJudged is a group whose current generation the ServerGroup controller
// has not published a verdict on yet. It clears by itself.
var ErrNotJudged = errors.New("the operator has not judged that group's current spec yet")

// Refusal is the ServerGroup controller's published reason for creating
// nothing in a group.
type Refusal struct {
	Reason  string
	Message string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("that group is not accepted (%s): %s", r.Reason, r.Message)
}

// NetworkUnusable is a refusal for the group's Network rather than its spec:
// it clears when the Network appears or is accepted, with no edit to the
// group.
func (r *Refusal) NetworkUnusable() bool {
	return r.Reason == spawneryv1alpha1.ReasonNetworkNotFound ||
		r.Reason == spawneryv1alpha1.ReasonNetworkNotAccepted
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
	return nil
}
