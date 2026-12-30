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
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/voice"
)

var relayStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// relayPod is a Ready proxy whose container has run since relayStart.
func relayPod(name string, mutate ...func(*corev1.Pod)) corev1.Pod {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID("uid-" + name)},
		Spec: corev1.PodSpec{
			NodeName: "node-" + name,
			Containers: []corev1.Container{{
				Name:  "velocity",
				Ports: []corev1.ContainerPort{{Name: podspec.VoicePortName, ContainerPort: voice.RelayPort, Protocol: corev1.ProtocolUDP}},
			}},
		},
		Status: corev1.PodStatus{
			PodIPs: []corev1.PodIP{{IP: "10.0.0.1"}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "velocity",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(relayStart)}},
			}},
		},
	}
	readiness(corev1.ConditionTrue, relayStart.Add(30*time.Second))(&pod)
	for _, m := range mutate {
		m(&pod)
	}
	return pod
}

func readiness(status corev1.ConditionStatus, change time.Time) func(*corev1.Pod) {
	return func(pod *corev1.Pod) {
		pod.Status.Conditions = []corev1.PodCondition{{
			Type: corev1.PodReady, Status: status, LastTransitionTime: metav1.NewTime(change),
		}}
	}
}

func TestRelayRuns(t *testing.T) {
	notReadyAt := func(offset time.Duration) func(*corev1.Pod) {
		return readiness(corev1.ConditionFalse, relayStart.Add(offset))
	}
	for _, tc := range []struct {
		name     string
		mutate   []func(*corev1.Pod)
		nodeLost bool
		want     bool
	}{
		{name: "ready", want: true},
		{name: "ready on a node that is not", nodeLost: true, want: true},
		{name: "readiness withdrawn", mutate: []func(*corev1.Pod){notReadyAt(time.Minute)}, want: true},
		{name: "node lost", mutate: []func(*corev1.Pod){notReadyAt(time.Minute)}, nodeLost: true},
		{name: "starting, or restarted after a crash", mutate: []func(*corev1.Pod){notReadyAt(-time.Second)}},
		{name: "crashed and restarted within a second", mutate: []func(*corev1.Pod){notReadyAt(0)}},
		{name: "waiting to restart", mutate: []func(*corev1.Pod){notReadyAt(time.Minute), func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
		}}},
		{name: "no container status", mutate: []func(*corev1.Pod){notReadyAt(time.Minute), func(p *corev1.Pod) {
			p.Status.ContainerStatuses = nil
		}}},
		{name: "being deleted", mutate: []func(*corev1.Pod){func(p *corev1.Pod) {
			p.DeletionTimestamp = ptr.To(metav1.NewTime(relayStart.Add(time.Minute)))
		}}},
		{name: "started before voice was switched on", mutate: []func(*corev1.Pod){func(p *corev1.Pod) {
			p.Spec.Containers[0].Ports = nil
		}}},
		{name: "no address", mutate: []func(*corev1.Pod){func(p *corev1.Pod) { p.Status.PodIPs = nil }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := relayPod("a", tc.mutate...)
			if got := relayRuns(&pod, !tc.nodeLost); got != tc.want {
				t.Errorf("relayRuns = %v, want %v", got, tc.want)
			}
		})
	}
}

func voiceTestService(families ...corev1.IPFamily) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway-voice", Namespace: "ns", UID: "uid-svc"},
		Spec:       corev1.ServiceSpec{IPFamilies: families},
	}
}

func podIPs(ips ...string) func(*corev1.Pod) {
	return func(pod *corev1.Pod) {
		pod.Status.PodIPs = nil
		for _, ip := range ips {
			pod.Status.PodIPs = append(pod.Status.PodIPs, corev1.PodIP{IP: ip})
		}
	}
}

func everyNodeReady(string) bool { return true }

func TestVoiceSlicesNameEveryRunningRelay(t *testing.T) {
	pods := []corev1.Pod{
		relayPod("b", podIPs("10.0.0.2"), readiness(corev1.ConditionFalse, relayStart.Add(time.Minute))),
		relayPod("a", podIPs("10.0.0.1")),
		relayPod("c", podIPs("10.0.0.3"), readiness(corev1.ConditionFalse, relayStart.Add(-time.Second))),
		relayPod("d", podIPs("10.0.0.4"), readiness(corev1.ConditionFalse, relayStart.Add(time.Minute))),
	}
	got := voiceSlices(voiceTestService(corev1.IPv4Protocol), pods, func(node string) bool { return node != "node-d" })

	if len(got) != 1 {
		t.Fatalf("%d slices, want 1", len(got))
	}
	s := got[0]
	if s.Name != "gateway-voice-ipv4" || s.Namespace != "ns" || s.AddressType != discoveryv1.AddressTypeIPv4 {
		t.Errorf("slice %s/%s of type %s, want ns/gateway-voice-ipv4 of type IPv4", s.Namespace, s.Name, s.AddressType)
	}
	if s.Labels[discoveryv1.LabelServiceName] != "gateway-voice" || s.Labels[discoveryv1.LabelManagedBy] != agentendpoint.ManagedBy {
		t.Errorf("labels = %v", s.Labels)
	}
	if len(s.OwnerReferences) != 1 || s.OwnerReferences[0].Kind != "Service" ||
		s.OwnerReferences[0].UID != "uid-svc" || s.OwnerReferences[0].BlockOwnerDeletion != nil {
		t.Errorf("owner references = %+v, want the Service without blockOwnerDeletion", s.OwnerReferences)
	}
	if len(s.Ports) != 1 || ptr.Deref(s.Ports[0].Name, "") != podspec.VoicePortName ||
		ptr.Deref(s.Ports[0].Port, 0) != voice.RelayPort || ptr.Deref(s.Ports[0].Protocol, "") != corev1.ProtocolUDP {
		t.Errorf("ports = %+v, want voice/UDP %d", s.Ports, voice.RelayPort)
	}
	if len(s.Endpoints) != 2 {
		t.Fatalf("endpoints = %+v, want a and b", s.Endpoints)
	}
	for i, name := range []string{"a", "b"} {
		ep := s.Endpoints[i]
		if ep.TargetRef == nil || ep.TargetRef.Kind != "Pod" || ep.TargetRef.Namespace != "ns" ||
			ep.TargetRef.Name != name || ep.TargetRef.UID != types.UID("uid-"+name) {
			t.Errorf("endpoint %d targets %+v, want pod %s", i, ep.TargetRef, name)
		}
		if want := []string{pods[1-i].Status.PodIPs[0].IP}; !slices.Equal(ep.Addresses, want) {
			t.Errorf("endpoint %s has addresses %v, want %v", name, ep.Addresses, want)
		}
		if ptr.Deref(ep.NodeName, "") != "node-"+name {
			t.Errorf("endpoint %s has node %v, want node-%s", name, ep.NodeName, name)
		}
		c := ep.Conditions
		if !ptr.Deref(c.Ready, false) || !ptr.Deref(c.Serving, false) || ptr.Deref(c.Terminating, true) {
			t.Errorf("endpoint %s has conditions %+v, want ready, serving, not terminating, all written", name, c)
		}
	}
}

func TestVoiceSlicesFollowTheServicesFamilies(t *testing.T) {
	pods := []corev1.Pod{
		relayPod("dual", podIPs("10.0.0.1", "fd00::1")),
		relayPod("four", podIPs("10.0.0.2")),
	}
	addresses := func(families ...corev1.IPFamily) map[discoveryv1.AddressType][]string {
		out := map[discoveryv1.AddressType][]string{}
		for _, s := range voiceSlices(voiceTestService(families...), pods, everyNodeReady) {
			out[s.AddressType] = []string{}
			for _, ep := range s.Endpoints {
				out[s.AddressType] = append(out[s.AddressType], ep.Addresses...)
			}
		}
		return out
	}

	six := addresses(corev1.IPv6Protocol)
	if len(six) != 1 || !slices.Equal(six[discoveryv1.AddressTypeIPv6], []string{"fd00::1"}) {
		t.Errorf("an IPv6 Service got %v, want one IPv6 slice with fd00::1", six)
	}
	both := addresses(corev1.IPv4Protocol, corev1.IPv6Protocol)
	if len(both) != 2 || !slices.Equal(both[discoveryv1.AddressTypeIPv4], []string{"10.0.0.1", "10.0.0.2"}) ||
		!slices.Equal(both[discoveryv1.AddressTypeIPv6], []string{"fd00::1"}) {
		t.Errorf("a dual-stack Service got %v", both)
	}
}

func TestVoiceSlicesOfNoProxies(t *testing.T) {
	got := voiceSlices(voiceTestService(corev1.IPv4Protocol), nil, everyNodeReady)
	if len(got) != 1 || len(got[0].Endpoints) != 0 {
		t.Errorf("slices = %+v, want one without endpoints", got)
	}
}
