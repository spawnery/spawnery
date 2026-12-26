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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

func withBedrock(port int32, spec spawneryv1alpha1.ExposeSpec) func(*spawneryv1alpha1.ProxyGroup) {
	return func(g *spawneryv1alpha1.ProxyGroup) {
		g.Spec.Bedrock = &spawneryv1alpha1.ProxyBedrockSpec{Port: port, Expose: spec}
	}
}

func exposeNodePort(port int32) spawneryv1alpha1.ExposeSpec {
	return spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: port}}
}

func TestABedrockGroupGetsAServiceForBothProtocols(t *testing.T) {
	f := newFixture(t)
	r := proxyGroupReconciler(f)
	group := f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, exposeNodePort(30790)))

	f.reconcileProxyGroup(r, "gateway")

	assertOnlyTCP(t, f.service(t, "gateway"))
	svc := f.service(t, podspec.BedrockServiceName("gateway"))
	if svc == nil {
		t.Fatal("the group got no Bedrock Service")
	}
	if svc.Spec.Type != corev1.ServiceTypeNodePort ||
		svc.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyLocal {
		t.Errorf("Service is %s with policy %q, want NodePort with Local", svc.Spec.Type, svc.Spec.ExternalTrafficPolicy)
	}
	if owner := metav1.GetControllerOf(svc); owner == nil || owner.UID != group.UID {
		t.Errorf("controller = %+v, want the group", owner)
	}
	want := map[string]corev1.Protocol{
		podspec.BedrockTCPPortName: corev1.ProtocolTCP,
		podspec.BedrockUDPPortName: corev1.ProtocolUDP,
	}
	if len(svc.Spec.Ports) != len(want) {
		t.Fatalf("ports = %+v, want one per protocol", svc.Spec.Ports)
	}
	for _, p := range svc.Spec.Ports {
		if p.Protocol != want[p.Name] || p.Port != spawneryv1alpha1.DefaultBedrockPort || p.NodePort != 30790 ||
			p.TargetPort != intstr.FromString(p.Name) {
			t.Errorf("port = %+v, want %s on %d and node port 30790, targeting its own name",
				p, want[p.Name], spawneryv1alpha1.DefaultBedrockPort)
		}
	}

	after := f.proxyGroup("gateway")
	if !hasCondition(after.Status.Conditions, spawneryv1alpha1.ConditionBedrock,
		metav1.ConditionTrue, spawneryv1alpha1.ReasonBedrockExposed) {
		t.Errorf("conditions = %+v, want Bedrock=True/Exposed", after.Status.Conditions)
	}
	if after.Status.BedrockAddress != "" {
		t.Errorf("status.bedrockAddress = %q before a proxy is ready", after.Status.BedrockAddress)
	}

	for _, pod := range f.proxyPods("gateway") {
		f.markProxyPodReady(t, &pod)
	}
	f.reconcileProxyGroup(r, "gateway")
	if got, want := f.proxyGroup("gateway").Status.BedrockAddress, proxyPodHostIP+":30790"; got != want {
		t.Errorf("status.bedrockAddress = %q, want %q", got, want)
	}
}

func TestDroppingBedrockLeavesNothingOfIt(t *testing.T) {
	f := newFixture(t)
	r := proxyGroupReconciler(f)
	f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, exposeNodePort(30791)))
	f.reconcileProxyGroup(r, "gateway")
	if f.service(t, podspec.BedrockServiceName("gateway")) == nil {
		t.Fatal("the group got no Bedrock Service")
	}

	group := f.proxyGroup("gateway")
	group.Spec.Bedrock = nil
	if err := f.c.Update(f.ctx, group); err != nil {
		t.Fatalf("drop spec.bedrock: %v", err)
	}
	f.reconcileProxyGroup(r, "gateway")

	if svc := f.service(t, podspec.BedrockServiceName("gateway")); svc != nil {
		t.Errorf("the Bedrock Service survived: %+v", svc.Spec)
	}
	after := f.proxyGroup("gateway")
	if c := meta.FindStatusCondition(after.Status.Conditions, spawneryv1alpha1.ConditionBedrock); c != nil {
		t.Errorf("Bedrock condition %+v on a group without spec.bedrock", *c)
	}
	if after.Status.BedrockAddress != "" {
		t.Errorf("status.bedrockAddress = %q, want empty", after.Status.BedrockAddress)
	}
}

func TestABedrockHostPortNeedsNoService(t *testing.T) {
	f := newFixture(t)
	f.allowScheduling(t, &spawneryv1alpha1.SchedulingPolicy{
		HostPortRange: &spawneryv1alpha1.PortRange{Min: 19000, Max: 19200},
	})
	r := proxyGroupReconciler(f)
	f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, spawneryv1alpha1.ExposeSpec{
		Type: spawneryv1alpha1.ExposeHostPort, HostPort: &spawneryv1alpha1.HostPortSpec{Port: 19132}}))

	f.reconcileProxyGroup(r, "gateway")

	if svc := f.service(t, podspec.BedrockServiceName("gateway")); svc != nil {
		t.Errorf("a HostPort group got a Bedrock Service: %+v", svc.Spec)
	}
	if n := len(f.proxyPods("gateway")); n != 2 {
		t.Fatalf("%d proxy pods, want 2", n)
	}
}

func TestABedrockHostPortOutsideTheRangeIsRefused(t *testing.T) {
	f := newFixture(t)
	f.allowScheduling(t, &spawneryv1alpha1.SchedulingPolicy{
		HostPortRange: &spawneryv1alpha1.PortRange{Min: 25000, Max: 25100},
	})
	r := proxyGroupReconciler(f)
	f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, spawneryv1alpha1.ExposeSpec{
		Type: spawneryv1alpha1.ExposeHostPort, HostPort: &spawneryv1alpha1.HostPortSpec{Port: 19132}}))

	f.reconcileProxyGroup(r, "gateway")

	c := meta.FindStatusCondition(f.proxyGroup("gateway").Status.Conditions, spawneryv1alpha1.ConditionAccepted)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonHostPortNotAllowed {
		t.Fatalf("Accepted = %+v, want False/%s", c, spawneryv1alpha1.ReasonHostPortNotAllowed)
	}
	if !strings.HasPrefix(c.Message, "spec.bedrock.expose: ") {
		t.Errorf("message = %q, want it to name spec.bedrock.expose", c.Message)
	}
}

func TestABedrockServiceProblemCostsBedrockOnly(t *testing.T) {
	cases := []struct {
		name   string
		before func(*testing.T, *fixture)
		spec   spawneryv1alpha1.ExposeSpec
		reason string
	}{
		{"the name is taken", func(t *testing.T, f *fixture) {
			foreign := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: podspec.BedrockServiceName("gateway"), Namespace: f.ns},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8080}}},
			}
			if err := f.c.Create(f.ctx, foreign); err != nil {
				t.Fatalf("create the foreign Service: %v", err)
			}
		}, spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer},
			spawneryv1alpha1.ReasonBedrockServiceNotOurs},
		{"the API server refuses the node port", func(*testing.T, *fixture) {}, exposeNodePort(1),
			spawneryv1alpha1.ReasonBedrockServiceRejected},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			c.before(t, f)
			r := proxyGroupReconciler(f)
			f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, c.spec))

			f.reconcileProxyGroup(r, "gateway")

			group := f.proxyGroup("gateway")
			if !hasCondition(group.Status.Conditions, spawneryv1alpha1.ConditionBedrock, metav1.ConditionFalse, c.reason) {
				t.Errorf("conditions = %+v, want Bedrock=False/%s", group.Status.Conditions, c.reason)
			}
			if group.Status.Phase != "Degraded" {
				t.Errorf("phase = %q, want Degraded", group.Status.Phase)
			}
			assertOnlyTCP(t, f.service(t, "gateway"))
			if n := len(f.proxyPods("gateway")); n != 2 {
				t.Errorf("%d proxy pods, want the group's 2", n)
			}
		})
	}
}
