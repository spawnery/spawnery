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

package podspec_test

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

func testNetwork() *spawneryv1alpha1.Network {
	return &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "production",
			Namespace: "minecraft",
			UID:       "5f3a9c1e-0000-4000-8000-000000000001",
		},
	}
}

// Without the role term the policy would select proxies too, whose readiness
// is a kubelet dial.
func TestBuildNetworkPolicySelectsServersOfOneNetwork(t *testing.T) {
	p := podspec.BuildNetworkPolicy(testNetwork(), "spawnery-system")

	want := map[string]string{
		podspec.LabelManagedBy: podspec.ManagedByValue,
		podspec.LabelNetwork:   "production",
		podspec.LabelRole:      podspec.RoleServer,
	}
	got := p.Spec.PodSelector.MatchLabels
	if len(got) != len(want) {
		t.Fatalf("podSelector = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("podSelector[%q] = %q, want %q", k, got[k], v)
		}
	}
	if p.Namespace != "minecraft" {
		t.Errorf("namespace = %q, want minecraft", p.Namespace)
	}
	if p.Labels[podspec.LabelManagedBy] != podspec.ManagedByValue {
		t.Errorf("the policy does not carry %s=%s; it is how a human reading "+
			"kubectl output in a namespace Spawnery does not own tells this "+
			"object apart from one somebody else wrote",
			podspec.LabelManagedBy, podspec.ManagedByValue)
	}
}

// No namespaceSelector restricts the peer to the policy's own namespace; an
// empty one would admit a same-named proxy from anywhere.
func TestBuildNetworkPolicyAdmitsOnlyItsOwnProxies(t *testing.T) {
	p := podspec.BuildNetworkPolicy(testNetwork(), "spawnery-system")

	if len(p.Spec.Ingress) != 1 {
		t.Fatalf("got %d ingress rules, want exactly one", len(p.Spec.Ingress))
	}
	rule := p.Spec.Ingress[0]
	if len(rule.From) != 1 {
		t.Fatalf("got %d peers, want exactly one", len(rule.From))
	}
	peer := rule.From[0]
	if peer.NamespaceSelector != nil {
		t.Errorf("the ingress peer carries a namespaceSelector (%v); without one "+
			"it means the policy's own namespace, which is what a Network owns",
			peer.NamespaceSelector)
	}
	if peer.PodSelector == nil {
		t.Fatal("the ingress peer has no podSelector, so it admits every pod")
	}
	// Compared by length as well as key: a dropped label widens the peer, an
	// extra one makes it match nothing.
	wantPeer := map[string]string{
		podspec.LabelManagedBy: podspec.ManagedByValue,
		podspec.LabelNetwork:   "production",
		podspec.LabelRole:      podspec.RoleProxy,
	}
	gotPeer := peer.PodSelector.MatchLabels
	if len(gotPeer) != len(wantPeer) {
		t.Errorf("ingress peer podSelector = %v, want %v", gotPeer, wantPeer)
	}
	for k, v := range wantPeer {
		if gotPeer[k] != v {
			t.Errorf("ingress peer podSelector[%q] = %q, want %q", k, gotPeer[k], v)
		}
	}
	if len(rule.Ports) != 1 || rule.Ports[0].Port.IntValue() != int(podspec.MinecraftPort) {
		t.Errorf("ingress ports = %v, want only %d", rule.Ports, podspec.MinecraftPort)
	}
}

// A backend never authenticates players, so it never needs Mojang; Paper's
// update check fails harmlessly.
func TestBuildNetworkPolicyEgressIsDNSTheOperatorAndTheDepotOnly(t *testing.T) {
	p := podspec.BuildNetworkPolicy(testNetwork(), "spawnery-system")

	if len(p.Spec.Egress) != 3 {
		t.Fatalf("got %d egress rules, want exactly three (DNS, operator, depot)", len(p.Spec.Egress))
	}

	dns := p.Spec.Egress[0]
	if len(dns.To) != 1 || dns.To[0].NamespaceSelector == nil {
		t.Fatalf("the DNS rule must select a namespace; got %v", dns.To)
	}
	if got := dns.To[0].NamespaceSelector.MatchLabels[podspec.NamespaceNameLabel]; got != podspec.KubeSystemNamespace {
		t.Errorf("DNS namespace = %q, want %q", got, podspec.KubeSystemNamespace)
	}
	if dns.To[0].PodSelector != nil {
		t.Errorf("the DNS rule carries a podSelector (%v); CoreDNS's labels are "+
			"conventional rather than guaranteed and narrowing to them buys nothing",
			dns.To[0].PodSelector)
	}
	protocols := map[corev1.Protocol]bool{}
	for _, port := range dns.Ports {
		if port.Port.IntValue() != int(podspec.DNSPort) {
			t.Errorf("DNS port = %v, want %d", port.Port, podspec.DNSPort)
		}
		if port.Protocol != nil {
			protocols[*port.Protocol] = true
		}
	}
	if !protocols[corev1.ProtocolUDP] || !protocols[corev1.ProtocolTCP] {
		t.Errorf("DNS must be allowed over both UDP and TCP; got %v", protocols)
	}

	op := p.Spec.Egress[1]
	if len(op.To) != 1 {
		t.Fatalf("got %d operator peers, want exactly one", len(op.To))
	}
	// One peer with both selectors is AND; two peers would be OR.
	if op.To[0].NamespaceSelector == nil || op.To[0].PodSelector == nil {
		t.Fatalf("the operator peer needs both selectors in one peer; got %+v", op.To[0])
	}
	if got := op.To[0].NamespaceSelector.MatchLabels[podspec.NamespaceNameLabel]; got != "spawnery-system" {
		t.Errorf("operator namespace = %q, want spawnery-system", got)
	}
	// The operator pod carries neither LabelManagedBy nor LabelNetwork.
	wantOperator := podspec.OperatorPodLabels()
	gotOperator := op.To[0].PodSelector.MatchLabels
	if len(gotOperator) != len(wantOperator) {
		t.Errorf("operator podSelector = %v, want %v", gotOperator, wantOperator)
	}
	for k, v := range wantOperator {
		if gotOperator[k] != v {
			t.Errorf("operator podSelector[%q] = %q, want %q", k, gotOperator[k], v)
		}
	}
	if len(op.Ports) != 1 || op.Ports[0].Port.IntValue() != int(podspec.AgentPort) {
		t.Errorf("operator ports = %v, want only %d", op.Ports, podspec.AgentPort)
	}
}

func TestBuildNetworkPolicyIsOwnedByItsNetwork(t *testing.T) {
	network := testNetwork()
	p := podspec.BuildNetworkPolicy(network, "spawnery-system")

	if len(p.OwnerReferences) != 1 {
		t.Fatalf("got %d owner references, want exactly one", len(p.OwnerReferences))
	}
	ref := p.OwnerReferences[0]
	if ref.Kind != "Network" || ref.Name != network.Name || ref.UID != network.UID {
		t.Errorf("owner = %s/%s uid %s, want Network/%s uid %s",
			ref.Kind, ref.Name, ref.UID, network.Name, network.UID)
	}
	// The garbage collector resolves the owner by GroupVersionKind.
	if ref.APIVersion != spawneryv1alpha1.GroupVersion.String() {
		t.Errorf("owner apiVersion = %q, want %q", ref.APIVersion, spawneryv1alpha1.GroupVersion.String())
	}
	if ref.Controller == nil || !*ref.Controller {
		t.Error("the owner reference must be a controller reference")
	}
	if ref.BlockOwnerDeletion == nil || !*ref.BlockOwnerDeletion {
		t.Error("the owner reference must block owner deletion")
	}
}

// A policy with egress rules but no PolicyTypeEgress applies none of them.
func TestBuildNetworkPolicyDeclaresBothPolicyTypes(t *testing.T) {
	p := podspec.BuildNetworkPolicy(testNetwork(), "spawnery-system")

	var ingress, egress bool
	for _, t := range p.Spec.PolicyTypes {
		switch t {
		case networkingv1.PolicyTypeIngress:
			ingress = true
		case networkingv1.PolicyTypeEgress:
			egress = true
		}
	}
	if !ingress || !egress {
		t.Errorf("policyTypes = %v, want both Ingress and Egress", p.Spec.PolicyTypes)
	}
}

func proxyGroupNamed(name string) *spawneryv1alpha1.ProxyGroup {
	return &spawneryv1alpha1.ProxyGroup{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "minecraft"}}
}

func TestTheProxyPolicyIsEgressOnlyAndSelectsOneGroupsProxies(t *testing.T) {
	p := podspec.BuildProxyNetworkPolicy("production", proxyGroupNamed("gateway"), "spawnery-system", false, 0)

	if p.Name != "gateway-proxies" || p.Namespace != "minecraft" {
		t.Errorf("name/namespace = %s/%s, want gateway-proxies/minecraft", p.Name, p.Namespace)
	}
	if len(p.Spec.PolicyTypes) != 1 || p.Spec.PolicyTypes[0] != networkingv1.PolicyTypeEgress {
		t.Errorf("policyTypes = %v, want exactly [Egress]", p.Spec.PolicyTypes)
	}
	if len(p.Spec.Ingress) != 0 {
		t.Errorf("ingress rules = %v, want none", p.Spec.Ingress)
	}
	want := podspec.ProxyLabels("production", "gateway")
	if got := p.Spec.PodSelector.MatchLabels; len(got) != len(want) {
		t.Errorf("podSelector = %v, want %v", got, want)
	} else {
		for k, v := range want {
			if got[k] != v {
				t.Errorf("podSelector[%q] = %q, want %q", k, got[k], v)
			}
		}
	}
}

func TestAnOfflineProxyReachesDNSTheOperatorItsBackendsAndTheDepotOnly(t *testing.T) {
	p := podspec.BuildProxyNetworkPolicy("production", proxyGroupNamed("gateway"), "spawnery-system", false, 0)
	if len(p.Spec.Egress) != 4 {
		t.Fatalf("got %d egress rules, want four (DNS, operator, backends, depot)", len(p.Spec.Egress))
	}
	backends := p.Spec.Egress[2]
	if len(backends.To) != 1 || backends.To[0].PodSelector == nil || backends.To[0].NamespaceSelector != nil {
		t.Fatalf("the backend peer must be a podSelector in the policy's own namespace; got %+v", backends.To)
	}
	sel := backends.To[0].PodSelector.MatchLabels
	if sel[podspec.LabelRole] != podspec.RoleServer || sel[podspec.LabelNetwork] != "production" {
		t.Errorf("backend selector = %v, want this network's servers", sel)
	}
	if len(backends.Ports) != 1 || backends.Ports[0].Port.IntValue() != int(podspec.MinecraftPort) {
		t.Errorf("backend ports = %v, want only %d", backends.Ports, podspec.MinecraftPort)
	}
	for _, rule := range p.Spec.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock != nil {
				t.Errorf("an offline-mode proxy got an ipBlock rule: %+v", peer.IPBlock)
			}
		}
	}
}

func TestAnOnlineProxyGetsTheInternetOn443MinusThePrivateRanges(t *testing.T) {
	p := podspec.BuildProxyNetworkPolicy("production", proxyGroupNamed("gateway"), "spawnery-system", true, 0)
	if len(p.Spec.Egress) != 5 {
		t.Fatalf("got %d egress rules, want five (DNS, operator, backends, depot, internet)", len(p.Spec.Egress))
	}
	internet := p.Spec.Egress[4]
	if len(internet.To) != 1 || internet.To[0].IPBlock == nil || internet.To[0].IPBlock.CIDR != "0.0.0.0/0" {
		t.Fatalf("the internet peer must be an ipBlock over 0.0.0.0/0; got %+v", internet.To)
	}
	except := internet.To[0].IPBlock.Except
	for _, want := range []string{"169.254.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"} {
		found := false
		for _, e := range except {
			found = found || e == want
		}
		if !found {
			t.Errorf("except = %v, want it to leave out %s", except, want)
		}
	}
	if len(internet.Ports) != 1 || internet.Ports[0].Port.IntValue() != int(podspec.HTTPSPort) {
		t.Errorf("internet ports = %v, want only %d", internet.Ports, podspec.HTTPSPort)
	}
}

func udpPorts(ports []networkingv1.NetworkPolicyPort) []int32 {
	var out []int32
	for _, p := range ports {
		if p.Protocol != nil && *p.Protocol == corev1.ProtocolUDP && p.Port != nil {
			out = append(out, p.Port.IntVal)
		}
	}
	return out
}

func TestBackendsAdmitNoUDPWithoutVoice(t *testing.T) {
	pol := podspec.BuildNetworkPolicy(testNetwork(), "spawnery-system")
	for _, rule := range pol.Spec.Ingress {
		if got := udpPorts(rule.Ports); len(got) > 0 {
			t.Fatalf("ingress admits UDP %v without voice", got)
		}
	}
}

func TestBackendsAdmitTheVoicePortFromTheirProxies(t *testing.T) {
	net := testNetwork()
	net.Spec.Voice = &spawneryv1alpha1.NetworkVoiceSpec{BackendPort: 24454}
	pol := podspec.BuildNetworkPolicy(net, "spawnery-system")
	if len(pol.Spec.Ingress) != 1 {
		t.Fatalf("want one ingress rule (from this network's proxies), got %d", len(pol.Spec.Ingress))
	}
	if got := udpPorts(pol.Spec.Ingress[0].Ports); len(got) != 1 || got[0] != 24454 {
		t.Fatalf("ingress UDP ports = %v; want [24454] in the proxies' rule", got)
	}
}

func TestAProxyReachesTheBackendVoicePortOnlyWithVoice(t *testing.T) {
	g := proxyGroupNamed("gateway")
	off := podspec.BuildProxyNetworkPolicy("production", g, "spawnery-system", false, 0)
	on := podspec.BuildProxyNetworkPolicy("production", g, "spawnery-system", false, 24454)
	count := func(p *networkingv1.NetworkPolicy) int {
		n := 0
		for _, r := range p.Spec.Egress {
			for _, port := range udpPorts(r.Ports) {
				if port == 24454 {
					n++
				}
			}
		}
		return n
	}
	if count(off) != 0 || count(on) != 1 {
		t.Fatalf("UDP 24454 egress rules: off=%d on=%d; want 0 and 1", count(off), count(on))
	}
}

func TestBackendsAndProxiesMayReachTheDepot(t *testing.T) {
	policies := map[string]*networkingv1.NetworkPolicy{
		"backends":       podspec.BuildNetworkPolicy(testNetwork(), "spawnery-system"),
		"offline proxy":  podspec.BuildProxyNetworkPolicy("production", proxyGroupNamed("gateway"), "spawnery-system", false, 0),
		"online proxy":   podspec.BuildProxyNetworkPolicy("production", proxyGroupNamed("gateway"), "spawnery-system", true, 0),
		"proxy w/ voice": podspec.BuildProxyNetworkPolicy("production", proxyGroupNamed("gateway"), "spawnery-system", false, 24454),
	}
	want := podspec.DepotPodLabels()
	if len(want) != 2 || want["app.kubernetes.io/name"] != "spawnery" || want["app.kubernetes.io/component"] != "depot" {
		t.Fatalf("DepotPodLabels() = %v, want the chart's depot selector labels", want)
	}
	for name, p := range policies {
		var rules []networkingv1.NetworkPolicyEgressRule
		for _, r := range p.Spec.Egress {
			for _, peer := range r.To {
				if peer.PodSelector != nil && peer.PodSelector.MatchLabels["app.kubernetes.io/component"] == "depot" {
					rules = append(rules, r)
				}
			}
		}
		if len(rules) != 1 {
			t.Errorf("%s: %d egress rules name the depot, want exactly one", name, len(rules))
			continue
		}
		rule := rules[0]
		if len(rule.To) != 1 {
			t.Fatalf("%s: got %d depot peers, want exactly one", name, len(rule.To))
		}
		// One peer with both selectors is AND; two peers would be OR.
		peer := rule.To[0]
		if peer.NamespaceSelector == nil {
			t.Fatalf("%s: the depot peer has no namespaceSelector; it would match only the policy's own namespace", name)
		}
		if got := peer.NamespaceSelector.MatchLabels; len(got) != 1 || got[podspec.NamespaceNameLabel] != "spawnery-system" {
			t.Errorf("%s: depot namespaceSelector = %v, want only %s=spawnery-system", name, got, podspec.NamespaceNameLabel)
		}
		if got := peer.PodSelector.MatchLabels; len(got) != len(want) {
			t.Errorf("%s: depot podSelector = %v, want %v", name, got, want)
		} else {
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: depot podSelector[%q] = %q, want %q", name, k, got[k], v)
				}
			}
		}
		if len(rule.Ports) != 1 || rule.Ports[0].Protocol == nil || *rule.Ports[0].Protocol != corev1.ProtocolTCP ||
			rule.Ports[0].Port == nil || rule.Ports[0].Port.IntValue() != 8080 {
			t.Errorf("%s: depot ports = %v, want only TCP 8080", name, rule.Ports)
		}
	}
}
