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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

// attachSource reads the group spec.matches.attachWorldsOf names, nil when the
// field is unset. A non-empty reason and message say why the group's servers
// get no pod.
func attachSource(
	ctx context.Context,
	reader client.Reader,
	group *spawneryv1alpha1.ServerGroup,
	worldSync bool,
) (source *spawneryv1alpha1.ServerGroup, reason, message string, err error) {
	name := group.AttachesWorldsOf()
	if name == "" {
		return nil, "", "", nil
	}
	if !worldSync {
		return nil, ReasonWorldSyncOff, "the group's servers attach worlds from an object store " +
			"(spec.matches.attachWorldsOf), and this operator runs without --world-sync; " +
			"no pod is created until it does", nil
	}
	source = &spawneryv1alpha1.ServerGroup{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: group.Namespace, Name: name}, source); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, "", "", err
		}
		source = nil
	}
	if err := podspec.CheckAttachWorlds(group, source); err != nil {
		return nil, spawneryv1alpha1.ReasonAttachWorldsInvalid, err.Error(), nil
	}
	return source, "", "", nil
}

// attachersOf maps a group onto those whose servers attach its worlds.
func (r *ServerGroupReconciler) attachersOf(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &spawneryv1alpha1.ServerGroupList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		// The resync is the fallback.
		return nil
	}
	var out []reconcile.Request
	for i := range list.Items {
		if list.Items[i].AttachesWorldsOf() == obj.GetName() {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
	}
	return out
}
