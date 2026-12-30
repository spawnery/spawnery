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
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/testenv"
	"github.com/spawnery/spawnery/internal/voice"
)

func (f *fixture) voiceGroup(t *testing.T, nodePort int32) *ProxyGroupReconciler {
	t.Helper()
	f.enableVoice(t)
	r := proxyGroupReconciler(f)
	f.createProxyGroup("gateway", exposeLoadBalancer, voiceOverride(exposeNodePort(nodePort)))
	f.reconcileProxyGroup(r, "gateway")
	return r
}

// runProxy does what scheduler and kubelet would: the pod is on a Ready node,
// has an address, and passed its probe 30 s after its container started.
func (f *fixture) runProxy(t *testing.T, pod *corev1.Pod, ip string) {
	t.Helper()
	node := f.ensureNode(t, "voice-"+pod.Name, false)
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := f.c.Status().Update(f.ctx, node); err != nil {
		t.Fatalf("mark node %s ready: %v", node.Name, err)
	}
	f.bindPodToNode(t, pod, node.Name)
	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(pod), pod); err != nil {
		t.Fatalf("get bound pod: %v", err)
	}
	pod.Status.PodIP = ip
	pod.Status.PodIPs = []corev1.PodIP{{IP: ip}}
	pod.Status.ContainerStatuses = nil
	for _, c := range pod.Spec.Containers {
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name: c.Name,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{
				StartedAt: metav1.NewTime(f.clock.Now().Add(-30 * time.Second)),
			}},
		})
	}
	f.markProxyPodReady(t, pod)
}

func (f *fixture) voiceSlice(t *testing.T) *discoveryv1.EndpointSlice {
	t.Helper()
	s := &discoveryv1.EndpointSlice{}
	key := client.ObjectKey{Namespace: f.ns, Name: podspec.VoiceServiceName("gateway") + "-ipv4"}
	if err := f.c.Get(f.ctx, key, s); err != nil {
		t.Fatalf("get voice EndpointSlice: %v", err)
	}
	return s
}

func (f *fixture) voiceEndpointPods(t *testing.T) []string {
	t.Helper()
	names := []string{}
	for _, ep := range f.voiceSlice(t).Endpoints {
		if !ptr.Deref(ep.Conditions.Ready, false) {
			t.Errorf("endpoint %s is not ready", ep.TargetRef.Name)
		}
		names = append(names, ep.TargetRef.Name)
	}
	return names
}

func wantVoiceEndpoints(t *testing.T, f *fixture, pods ...corev1.Pod) {
	t.Helper()
	want := make([]string, 0, len(pods))
	for i := range pods {
		want = append(want, pods[i].Name)
	}
	slices.Sort(want)
	if got := f.voiceEndpointPods(t); !slices.Equal(got, want) {
		t.Errorf("voice endpoints = %v, want %v", got, want)
	}
}

func TestTheVoiceServiceHasNoSelectorAndNamesTheReadyProxies(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30821)
	wantVoiceEndpoints(t, f)

	pods := f.proxyPods("gateway")
	f.runProxy(t, &pods[0], "10.1.0.1")
	f.reconcileProxyGroup(r, "gateway")

	wantVoiceEndpoints(t, f, pods[0])
	if svc := f.service(t, podspec.VoiceServiceName("gateway")); len(svc.Spec.Selector) != 0 {
		t.Errorf("the voice Service selects %v; the EndpointSlice controller would write its endpoints too", svc.Spec.Selector)
	}

	f.runProxy(t, &pods[1], "10.1.0.2")
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods...)
}

// retireOccupiedProxy leaves pods[0] retired, with players and not Ready, next
// to a replacement that is not running yet.
func retireOccupiedProxy(t *testing.T, f *fixture, r *ProxyGroupReconciler) []corev1.Pod {
	t.Helper()
	pods := f.proxyPods("gateway")
	for i := range pods {
		f.runProxy(t, &pods[i], fmt.Sprintf("10.1.0.%d", i+1))
		f.reportProxyPlayers(t, pods[i], 2)
	}
	patch := client.MergeFrom(pods[0].DeepCopy())
	metav1.SetMetaDataAnnotation(&pods[0].ObjectMeta, podspec.AnnotationRetireRequested, "2026-12-30T12:00:00Z")
	if err := f.c.Patch(f.ctx, &pods[0], patch); err != nil {
		t.Fatalf("request the retirement: %v", err)
	}
	f.reconcileProxyGroup(r, "gateway")

	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(&pods[0]), &pods[0]); err != nil {
		t.Fatalf("get the retired proxy: %v", err)
	}
	f.clock.Advance(time.Second)
	f.setProxyPodReadyCondition(t, &pods[0], false)
	for i := range pods {
		f.reportProxyPlayers(t, pods[i], 2)
	}
	return pods
}

func TestARetiredProxyStaysAVoiceEndpoint(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30822)
	pods := retireOccupiedProxy(t, f, r)

	f.reconcileProxyGroup(r, "gateway")

	wantVoiceEndpoints(t, f, pods...)
}

func TestARetiredProxySurvivesAnOperatorRestart(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30823)
	pods := retireOccupiedProxy(t, f, r)

	f.agents = agent.New(f.clock.Now, 5*time.Second)
	f.reconcileProxyGroup(proxyGroupReconciler(f), "gateway")

	wantVoiceEndpoints(t, f, pods...)
}

func TestADeletedProxyLeavesTheVoiceEndpoints(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30824)
	pods := f.proxyPods("gateway")
	for i := range pods {
		f.runProxy(t, &pods[i], fmt.Sprintf("10.1.0.%d", i+1))
	}
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods...)

	if err := f.c.Delete(f.ctx, &pods[0]); err != nil {
		t.Fatalf("delete proxy: %v", err)
	}
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods[1])
}

// selectorVoiceService is what an operator before this change left behind, with
// what the cluster's controllers made of it.
func (f *fixture) selectorVoiceService(t *testing.T, nodePort int32) (*corev1.Service, *discoveryv1.EndpointSlice, *unstructured.Unstructured) {
	t.Helper()
	f.enableVoice(t)
	group := f.createProxyGroup("gateway", exposeLoadBalancer, voiceOverride(exposeNodePort(nodePort)))
	name := podspec.VoiceServiceName("gateway")
	port := voiceServicePort(nodePort)
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: f.ns, Labels: map[string]string{
			podspec.LabelManagedBy: podspec.ManagedByValue,
		}},
		Spec: corev1.ServiceSpec{
			Type:                  corev1.ServiceTypeNodePort,
			ExternalTrafficPolicy: corev1.ServiceExternalTrafficPolicyLocal,
			Selector:              podspec.ProxyLabels(f.network.Name, "gateway"),
			Ports:                 []corev1.ServicePort{port},
		},
	}
	if err := controllerutil.SetControllerReference(group, svc, testenv.Scheme(t)); err != nil {
		t.Fatalf("own the Service: %v", err)
	}
	if err := f.c.Create(f.ctx, svc); err != nil {
		t.Fatalf("create the old Service: %v", err)
	}
	slice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{GenerateName: name + "-", Namespace: f.ns, Labels: map[string]string{
			discoveryv1.LabelServiceName: name,
			discoveryv1.LabelManagedBy:   "endpointslice-controller.k8s.io",
		}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.1.0.9"}}},
		Ports: []discoveryv1.EndpointPort{{
			Name: ptr.To(port.Name), Port: ptr.To[int32](voice.RelayPort), Protocol: ptr.To(corev1.ProtocolUDP),
		}},
	}
	if err := f.c.Create(f.ctx, slice); err != nil {
		t.Fatalf("create the controller's slice: %v", err)
	}
	endpoints := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Endpoints",
		"metadata": map[string]any{"name": name, "namespace": f.ns},
	}}
	if err := f.c.Create(f.ctx, endpoints); err != nil {
		t.Fatalf("create Endpoints: %v", err)
	}
	return svc, slice, endpoints
}

func TestTakingOverAVoiceServiceWithASelector(t *testing.T) {
	f := newFixture(t)
	old, slice, endpoints := f.selectorVoiceService(t, 30825)

	f.reconcileProxyGroup(proxyGroupReconciler(f), "gateway")

	svc := f.service(t, old.Name)
	if len(svc.Spec.Selector) != 0 {
		t.Errorf("selector = %v, want none", svc.Spec.Selector)
	}
	if svc.UID != old.UID || svc.Spec.Ports[0].NodePort != 30825 {
		t.Errorf("Service %s on node port %d, want the same object %s on 30825", svc.UID, svc.Spec.Ports[0].NodePort, old.UID)
	}
	f.voiceSlice(t)
	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(slice), slice); !apierrors.IsNotFound(err) {
		t.Errorf("the EndpointSlice controller's slice: err %v, want NotFound", err)
	}
	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(endpoints), endpoints); !apierrors.IsNotFound(err) {
		t.Errorf("the Endpoints object: err %v, want NotFound", err)
	}
}

// refusingSlices is an operator whose ClusterRole is older than it.
type refusingSlices struct{ client.Client }

func refuseSlice(obj client.Object) error {
	if _, ok := obj.(*discoveryv1.EndpointSlice); ok {
		return apierrors.NewForbidden(schema.GroupResource{Group: "discovery.k8s.io", Resource: "endpointslices"},
			obj.GetName(), errors.New("no such rule"))
	}
	return nil
}

func (r refusingSlices) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := refuseSlice(obj); err != nil {
		return err
	}
	return r.Client.Get(ctx, key, obj, opts...)
}

func (r refusingSlices) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if err := refuseSlice(obj); err != nil {
		return err
	}
	return r.Client.Create(ctx, obj, opts...)
}

func TestAVoiceServiceKeepsItsSelectorWhenTheSlicesAreRefused(t *testing.T) {
	f := newFixture(t)
	old, slice, _ := f.selectorVoiceService(t, 30826)
	r := proxyGroupReconciler(f)
	r.Client = refusingSlices{f.rc}
	r.EndpointReader = refusingSlices{f.rc}

	f.reconcileProxyGroup(r, "gateway")

	if svc := f.service(t, old.Name); !maps.Equal(svc.Spec.Selector, old.Spec.Selector) {
		t.Errorf("selector = %v, want %v: without slices of its own the Service needs it", svc.Spec.Selector, old.Spec.Selector)
	}
	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(slice), slice); err != nil {
		t.Errorf("the EndpointSlice controller's slice: %v, want it left alone", err)
	}
	cond := meta.FindStatusCondition(f.proxyGroup("gateway").Status.Conditions, spawneryv1alpha1.ConditionVoice)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != spawneryv1alpha1.ReasonVoiceServiceRejected ||
		!strings.Contains(cond.Message, "endpointslices") {
		t.Errorf("Voice = %+v, want False/%s naming endpointslices", cond, spawneryv1alpha1.ReasonVoiceServiceRejected)
	}
	if got := len(f.proxyPods("gateway")); got != 2 {
		t.Errorf("proxy pods = %d, want 2: a voice failure costs voice only", got)
	}
}

func TestARefusedGroupKeepsItsVoiceEndpointsCurrent(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30830)
	pods := f.proxyPods("gateway")
	f.runProxy(t, &pods[0], "10.1.0.1")
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods[0])
	rejectNetwork(t, f, f.network.Name)

	f.runProxy(t, &pods[1], "10.1.0.2")
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods...)

	if err := f.c.Delete(f.ctx, &pods[0]); err != nil {
		t.Fatalf("delete proxy: %v", err)
	}
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods[1])
}

func TestARefusedGroupLeavesAnOldVoiceServiceAlone(t *testing.T) {
	f := newFixture(t)
	old, slice, _ := f.selectorVoiceService(t, 30831)
	rejectNetwork(t, f, f.network.Name)

	f.reconcileProxyGroup(proxyGroupReconciler(f), "gateway")

	if svc := f.service(t, old.Name); !maps.Equal(svc.Spec.Selector, old.Spec.Selector) {
		t.Errorf("selector = %v, want %v", svc.Spec.Selector, old.Spec.Selector)
	}
	var list discoveryv1.EndpointSliceList
	if err := f.c.List(f.ctx, &list, client.InNamespace(f.ns)); err != nil {
		t.Fatalf("list EndpointSlices: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != slice.Name {
		t.Errorf("%d EndpointSlices, want only the controller's %s", len(list.Items), slice.Name)
	}
}

func TestARejectedGameServiceKeepsTheVoiceEndpointsCurrent(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30832)
	taken := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "taken", Namespace: f.ns},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort,
			Ports: []corev1.ServicePort{{Port: 25565, NodePort: 30833}}},
	}
	if err := f.c.Create(f.ctx, taken); err != nil {
		t.Fatalf("take the node port: %v", err)
	}
	t.Cleanup(func() { _ = f.c.Delete(f.ctx, taken) })
	group := f.proxyGroup("gateway")
	group.Spec.Expose = exposeNodePort(30833)
	if err := f.c.Update(f.ctx, group); err != nil {
		t.Fatalf("move the game to the taken port: %v", err)
	}
	pods := f.proxyPods("gateway")
	f.runProxy(t, &pods[0], "10.1.0.1")

	_, err := r.Reconcile(f.ctx, ctrlreconcile.Request{NamespacedName: client.ObjectKeyFromObject(group)})
	if err == nil || !strings.Contains(err.Error(), "already allocated") {
		t.Fatalf("reconcile: err %v, want the node port refused", err)
	}
	wantVoiceEndpoints(t, f, pods[0])
}

func TestARetiredProxyOnALostNodeIsNoVoiceEndpoint(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30834)
	pods := retireOccupiedProxy(t, f, r)
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods...)

	node := &corev1.Node{}
	if err := f.c.Get(f.ctx, client.ObjectKey{Name: "voice-" + pods[0].Name}, node); err != nil {
		t.Fatalf("get node: %v", err)
	}
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}
	if err := f.c.Status().Update(f.ctx, node); err != nil {
		t.Fatalf("lose node %s: %v", node.Name, err)
	}
	f.reconcileProxyGroup(r, "gateway")
	wantVoiceEndpoints(t, f, pods[1])
}

func TestTheVoiceSliceOfADroppedFamilyGoes(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30835)
	stale := f.voiceSlice(t).DeepCopy()
	stale.ObjectMeta = metav1.ObjectMeta{
		Name: podspec.VoiceServiceName("gateway") + "-ipv6", Namespace: f.ns, Labels: stale.Labels,
	}
	stale.AddressType = discoveryv1.AddressTypeIPv6
	if err := f.c.Create(f.ctx, stale); err != nil {
		t.Fatalf("create the IPv6 slice: %v", err)
	}

	f.reconcileProxyGroup(r, "gateway")

	if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(stale), stale); !apierrors.IsNotFound(err) {
		t.Errorf("the slice of a family the Service does not have: err %v, want NotFound", err)
	}
}

func TestAnUnchangedPassWritesNoVoiceSlice(t *testing.T) {
	f := newFixture(t)
	r := f.voiceGroup(t, 30827)
	pods := f.proxyPods("gateway")
	for i := range pods {
		f.runProxy(t, &pods[i], fmt.Sprintf("10.1.0.%d", i+1))
	}
	f.reconcileProxyGroup(r, "gateway")
	before := f.voiceSlice(t).ResourceVersion

	f.reconcileProxyGroup(r, "gateway")

	if after := f.voiceSlice(t).ResourceVersion; after != before {
		t.Errorf("resourceVersion %s became %s without a change", before, after)
	}
}

func TestTheBedrockServiceKeepsItsSelector(t *testing.T) {
	f := newFixture(t)
	f.enableVoice(t)
	r := proxyGroupReconciler(f)
	f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, exposeNodePort(30828)),
		voiceOverride(exposeNodePort(30829)))

	f.reconcileProxyGroup(r, "gateway")

	svc := f.service(t, podspec.BedrockServiceName("gateway"))
	if want := podspec.ProxyLabels(f.network.Name, "gateway"); !maps.Equal(svc.Spec.Selector, want) {
		t.Errorf("selector = %v, want %v", svc.Spec.Selector, want)
	}
}
