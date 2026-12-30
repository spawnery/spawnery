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
	"maps"
	"net/netip"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/voice"
)

// relayRuns reports whether the voice relay in a proxy pod still forwards. It
// outlives readiness, which the operator withdraws from a proxy it retires
// while players are still on it.
func relayRuns(pod *corev1.Pod, nodeReady bool) bool {
	if !pod.DeletionTimestamp.IsZero() || len(pod.Status.PodIPs) == 0 || !declaresPort(pod, podspec.VoicePortName) {
		return false
	}
	if isPodReady(pod) {
		return true
	}
	started := voiceContainerStart(pod)
	if !nodeReady || started == nil {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			// A change to not ready after the start means that this container, not a
			// crashed one before it, was ready. The kubelet writes both times; the
			// node controller changes the condition too, but only on a lost node.
			return c.LastTransitionTime.After(started.Time)
		}
	}
	return false
}

func voiceContainerStart(pod *corev1.Pod) *metav1.Time {
	for _, c := range pod.Spec.Containers {
		if !slices.ContainsFunc(c.Ports, func(p corev1.ContainerPort) bool { return p.Name == podspec.VoicePortName }) {
			continue
		}
		for _, s := range pod.Status.ContainerStatuses {
			if s.Name == c.Name && s.State.Running != nil {
				return &s.State.Running.StartedAt
			}
		}
	}
	return nil
}

func voiceSlices(svc *corev1.Service, pods []corev1.Pod, nodeReady func(node string) bool) []*discoveryv1.EndpointSlice {
	var running []*corev1.Pod
	for i := range pods {
		if relayRuns(&pods[i], nodeReady(pods[i].Spec.NodeName)) {
			running = append(running, &pods[i])
		}
	}
	slices.SortFunc(running, func(a, b *corev1.Pod) int { return strings.Compare(a.Name, b.Name) })

	out := make([]*discoveryv1.EndpointSlice, 0, len(svc.Spec.IPFamilies))
	for _, ipFamily := range svc.Spec.IPFamilies {
		family := discoveryv1.AddressType(ipFamily)
		s := &discoveryv1.EndpointSlice{
			ObjectMeta: metav1.ObjectMeta{
				Name:      voiceSliceName(svc, family),
				Namespace: svc.Namespace,
				Labels: map[string]string{
					discoveryv1.LabelServiceName: svc.Name,
					discoveryv1.LabelManagedBy:   agentendpoint.ManagedBy,
				},
				// No blockOwnerDeletion: setting it needs update on services/finalizers.
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "v1", Kind: "Service", Name: svc.Name, UID: svc.UID,
				}},
			},
			AddressType: family,
			Ports: []discoveryv1.EndpointPort{{
				Name:     ptr.To(podspec.VoicePortName),
				Port:     ptr.To[int32](voice.RelayPort),
				Protocol: ptr.To(corev1.ProtocolUDP),
			}},
		}
		for _, pod := range running {
			if ip := podIPOf(pod, family); ip != "" {
				s.Endpoints = append(s.Endpoints, voiceEndpoint(pod, ip))
			}
		}
		out = append(out, s)
	}
	return out
}

// syncVoiceEndpoints writes only what differs, so a pass that finds everything
// in place wakes no kube-proxy.
func (r *ProxyGroupReconciler) syncVoiceEndpoints(ctx context.Context, svc *corev1.Service, pods []corev1.Pod) error {
	seen := map[string]bool{}
	nodeReady := func(name string) bool {
		ready, ok := seen[name]
		if !ok {
			ready = r.isNodeReady(ctx, name)
			seen[name] = ready
		}
		return ready
	}

	wanted := map[discoveryv1.AddressType]*discoveryv1.EndpointSlice{}
	for _, s := range voiceSlices(svc, pods, nodeReady) {
		wanted[s.AddressType] = s
	}
	var errs []error
	for _, family := range []discoveryv1.AddressType{discoveryv1.AddressTypeIPv4, discoveryv1.AddressTypeIPv6} {
		errs = append(errs, r.syncVoiceSlice(ctx, svc, family, wanted[family]))
	}
	return errors.Join(errs...)
}

func (r *ProxyGroupReconciler) syncVoiceSlice(
	ctx context.Context,
	svc *corev1.Service,
	family discoveryv1.AddressType,
	want *discoveryv1.EndpointSlice,
) error {
	key := types.NamespacedName{Namespace: svc.Namespace, Name: voiceSliceName(svc, family)}
	have := &discoveryv1.EndpointSlice{}
	err := r.EndpointReader.Get(ctx, key, have)
	switch {
	case apierrors.IsNotFound(err) && want == nil:
		return nil
	case apierrors.IsNotFound(err):
		if err := r.Create(ctx, want); err != nil {
			return fmt.Errorf("create EndpointSlice %s: %w", key.Name, err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("get EndpointSlice %s: %w", key.Name, err)
	case want == nil:
		if err := r.Delete(ctx, have); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete EndpointSlice %s: %w", key.Name, err)
		}
		return nil
	}

	next := have.DeepCopy()
	if next.Labels == nil {
		next.Labels = map[string]string{}
	}
	maps.Copy(next.Labels, want.Labels)
	next.OwnerReferences, next.Endpoints, next.Ports = want.OwnerReferences, want.Endpoints, want.Ports
	if equality.Semantic.DeepEqual(have, next) {
		return nil
	}
	if err := r.Update(ctx, next); err != nil {
		return fmt.Errorf("update EndpointSlice %s: %w", key.Name, err)
	}
	return nil
}

// isNodeReady: a node that cannot be read counts as not ready.
func (r *ProxyGroupReconciler) isNodeReady(ctx context.Context, name string) bool {
	node := &corev1.Node{}
	if name == "" || r.Get(ctx, types.NamespacedName{Name: name}, node) != nil {
		return false
	}
	return slices.ContainsFunc(node.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
}

func voiceSliceName(svc *corev1.Service, family discoveryv1.AddressType) string {
	return svc.Name + "-" + strings.ToLower(string(family))
}

func voiceEndpoint(pod *corev1.Pod, ip string) discoveryv1.Endpoint {
	return discoveryv1.Endpoint{
		Addresses: []string{ip},
		// Ready for a leaving proxy too: kube-proxy deletes the UDP flows of an
		// endpoint that is not serving, and routes to none that is not ready.
		Conditions: discoveryv1.EndpointConditions{
			Ready: ptr.To(true), Serving: ptr.To(true), Terminating: ptr.To(false),
		},
		NodeName: ptr.To(pod.Spec.NodeName),
		TargetRef: &corev1.ObjectReference{
			Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID,
		},
	}
}

func podIPOf(pod *corev1.Pod, family discoveryv1.AddressType) string {
	for _, ip := range pod.Status.PodIPs {
		addr, err := netip.ParseAddr(ip.IP)
		if err == nil && addr.Is4() == (family == discoveryv1.AddressTypeIPv4) {
			return ip.IP
		}
	}
	return ""
}
