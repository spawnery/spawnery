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
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

var errForeignService = errors.New("the Service name is taken by an object this group does not control")

// reconcileSideService keeps a Service beside the game's in step with an
// expose strategy of its own. A nil spec, or HostPort, which binds on the node
// instead, removes it. For NodePort every port takes the same number, which
// the node-port allocator grants only within one Service. With a nil selector
// the caller writes the endpoints.
func (r *ProxyGroupReconciler) reconcileSideService(
	ctx context.Context,
	group *spawneryv1alpha1.ProxyGroup,
	name string,
	spec *spawneryv1alpha1.ExposeSpec,
	selector map[string]string,
	ports ...corev1.ServicePort,
) (*corev1.Service, error) {
	if spec == nil || spec.Type == spawneryv1alpha1.ExposeHostPort {
		return nil, r.deleteServiceIfOurs(ctx, group, name)
	}

	existing := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: group.Namespace}, existing)
	switch {
	case err == nil && !serviceIsOurs(existing, group):
		return nil, errForeignService
	case err != nil && !apierrors.IsNotFound(err):
		return nil, err
	}

	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: group.Namespace}}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		if svc.Labels == nil {
			svc.Labels = map[string]string{}
		}
		svc.Labels[podspec.LabelManagedBy] = podspec.ManagedByValue
		var lbAnnotations map[string]string
		if spec.Type == spawneryv1alpha1.ExposeLoadBalancer && spec.LoadBalancer != nil {
			lbAnnotations = spec.LoadBalancer.Annotations
		}
		applyExposeAnnotations(svc, lbAnnotations)
		svc.Spec.Selector = selector
		svc.Spec.ExternalTrafficPolicy = ""
		switch spec.Type {
		case spawneryv1alpha1.ExposeLoadBalancer:
			svc.Spec.Type = corev1.ServiceTypeLoadBalancer
			svc.Spec.ExternalTrafficPolicy = loadBalancerTrafficPolicy(*spec)
		case spawneryv1alpha1.ExposeNodePort:
			svc.Spec.Type = corev1.ServiceTypeNodePort
			svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyLocal
			if spec.NodePort != nil {
				for i := range ports {
					ports[i].NodePort = spec.NodePort.Port
				}
			}
		case spawneryv1alpha1.ExposeClusterIP:
			svc.Spec.Type = corev1.ServiceTypeClusterIP
		default:
			return fmt.Errorf("expose.type %s of Service %s has no branch", spec.Type, name)
		}
		svc.Spec.Ports = ports
		return controllerutil.SetControllerReference(group, svc, r.Scheme)
	})
	if err != nil {
		return nil, err
	}
	return svc, nil
}

// releaseNodePorts removes a Service of the group that still holds a node port
// the spec now gives to another one. The API server refuses the new holder
// until then, and for a side Service in the game's way the pass would never
// reach the old one.
func (r *ProxyGroupReconciler) releaseNodePorts(
	ctx context.Context,
	network *spawneryv1alpha1.Network,
	group *spawneryv1alpha1.ProxyGroup,
) error {
	voice, bedrock := nodePortOf(voiceOwnExpose(network, group)), nodePortOf(bedrockExpose(group))
	if err := r.releaseCarriedNodePort(ctx, group, group.Name, &group.Spec.Expose, voice, bedrock); err != nil {
		return err
	}
	if err := r.releaseCarriedNodePort(ctx, group, podspec.VoiceServiceName(group.Name),
		voiceOwnExpose(network, group), bedrock); err != nil {
		return err
	}
	game := nodePortOf(&group.Spec.Expose)
	if err := r.releaseNodePort(ctx, group, podspec.VoiceServiceName(group.Name), game); err != nil {
		return err
	}
	return r.releaseNodePort(ctx, group, podspec.BedrockServiceName(group.Name),
		game, voice)
}

// releaseCarriedNodePort: the API server carries a node port over from NodePort to
// LoadBalancer. A Service that already is a load balancer keeps its port, since
// a new one may get another public address.
func (r *ProxyGroupReconciler) releaseCarriedNodePort(
	ctx context.Context,
	group *spawneryv1alpha1.ProxyGroup,
	name string,
	spec *spawneryv1alpha1.ExposeSpec,
	wanted ...int32,
) error {
	if spec == nil || spec.Type != spawneryv1alpha1.ExposeLoadBalancer {
		return nil
	}
	svc := &corev1.Service{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: group.Namespace}, svc); err != nil {
		return client.IgnoreNotFound(err)
	}
	if svc.Spec.Type != corev1.ServiceTypeNodePort {
		return nil
	}
	return r.releaseNodePort(ctx, group, name, wanted...)
}

func (r *ProxyGroupReconciler) releaseNodePort(
	ctx context.Context,
	group *spawneryv1alpha1.ProxyGroup,
	name string,
	wanted ...int32,
) error {
	svc := &corev1.Service{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: group.Namespace}, svc); err != nil {
		return client.IgnoreNotFound(err)
	}
	for _, port := range svc.Spec.Ports {
		if port.NodePort != 0 && slices.Contains(wanted, port.NodePort) {
			return r.deleteServiceIfOurs(ctx, group, name)
		}
	}
	return nil
}

// nodePortOf is 0 where the spec names no node port.
func nodePortOf(spec *spawneryv1alpha1.ExposeSpec) int32 {
	if spec == nil || spec.Type != spawneryv1alpha1.ExposeNodePort || spec.NodePort == nil {
		return 0
	}
	return spec.NodePort.Port
}
