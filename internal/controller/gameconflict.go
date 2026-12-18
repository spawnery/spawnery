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

package controller

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/match"
)

// gameConflict is nil while the group owns every game it lists. siblings are the
// namespace's groups; the group itself may be among them.
func gameConflict(
	group *spawneryv1alpha1.ServerGroup,
	siblings []spawneryv1alpha1.ServerGroup,
) *metav1.Condition {
	lost := lostGames(group, siblings)
	if len(lost) == 0 {
		return nil
	}
	verb, object := "belong", "them"
	if len(lost) == 1 {
		verb, object = "belongs", "it"
	}
	return &metav1.Condition{
		Type:   spawneryv1alpha1.ConditionGameConflict,
		Status: metav1.ConditionTrue,
		Reason: spawneryv1alpha1.ReasonGameListedTwice,
		Message: fmt.Sprintf("%s %s to an older group of this network; this group hosts no match of %s",
			strings.Join(lost, ", "), verb, object),
	}
}

// lostGames are the games the group lists and an older group of the namespace
// owns. siblings may include the group itself.
func lostGames(group *spawneryv1alpha1.ServerGroup, siblings []spawneryv1alpha1.ServerGroup) []string {
	groups := []spawneryv1alpha1.ServerGroup{*group}
	for i := range siblings {
		if siblings[i].Name != group.Name {
			groups = append(groups, siblings[i])
		}
	}
	return match.Conflicts(groups, group.Name)
}

// reportGameConflict leaves the condition as it was when the groups cannot be
// listed, and then returns no lost game. Otherwise it returns the lost games.
func (r *ServerGroupReconciler) reportGameConflict(ctx context.Context, group *spawneryv1alpha1.ServerGroup) []string {
	var siblings spawneryv1alpha1.ServerGroupList
	if group.HostsMatches() {
		if err := r.List(ctx, &siblings, client.InNamespace(group.Namespace)); err != nil {
			log.FromContext(ctx).Error(err, "listing the namespace's groups for the game conflict report",
				"group", group.Name, "namespace", group.Namespace)
			return nil
		}
	}
	if condition := gameConflict(group, siblings.Items); condition != nil {
		meta.SetStatusCondition(&group.Status.Conditions, *condition)
		return lostGames(group, siblings.Items)
	}
	meta.RemoveStatusCondition(&group.Status.Conditions, spawneryv1alpha1.ConditionGameConflict)
	return nil
}

// matchSiblings maps an event of a group that sets spec.matches onto the other
// such groups of its namespace, whose games it may take or give back. An update
// is mapped from the old object too, so dropping spec.matches wakes them as well.
func (r *ServerGroupReconciler) matchSiblings(ctx context.Context, obj client.Object) []reconcile.Request {
	changed, ok := obj.(*spawneryv1alpha1.ServerGroup)
	if !ok || changed.Spec.Matches == nil {
		return nil
	}
	list := &spawneryv1alpha1.ServerGroupList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		// The resync is the fallback.
		return nil
	}
	var out []reconcile.Request
	for i := range list.Items {
		g := &list.Items[i]
		if g.Name == changed.Name || g.Spec.Matches == nil {
			continue
		}
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: g.Namespace,
			Name:      g.Name,
		}})
	}
	return out
}
