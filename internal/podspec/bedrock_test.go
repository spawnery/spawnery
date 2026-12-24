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

package podspec

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

func bedrockGroup(expose spawneryv1alpha1.ExposeSpec, env ...corev1.EnvVar) *spawneryv1alpha1.ProxyGroup {
	g := testProxyGroup()
	g.Spec.Bedrock = &spawneryv1alpha1.ProxyBedrockSpec{Port: 19132, Expose: expose}
	g.Spec.Env = env
	return g
}

func buildBedrock(t *testing.T, net *spawneryv1alpha1.Network, g *spawneryv1alpha1.ProxyGroup) *corev1.Pod {
	t.Helper()
	pod, err := BuildProxyPod(net, g, "gateway-abcd", testEndpoint, nil)
	if err != nil {
		t.Fatalf("BuildProxyPod: %v", err)
	}
	return pod
}

func countEnv(pod *corev1.Pod, name string) int {
	n := 0
	for _, got := range envNames(pod) {
		if got == name {
			n++
		}
	}
	return n
}

var (
	bedrockNodePort = spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30132}}
	bedrockHostPort = spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeHostPort,
		HostPort: &spawneryv1alpha1.HostPortSpec{Port: 19133}}
)

func TestAProxyWithoutBedrockCarriesNothingOfIt(t *testing.T) {
	pod := buildProxy(t)
	for _, p := range pod.Spec.Containers[0].Ports {
		if p.Name == BedrockTCPPortName || p.Name == BedrockUDPPortName {
			t.Errorf("port %+v without spec.bedrock", p)
		}
	}
	for _, name := range []string{EnvGeyserPort, EnvGeyserAdvertise, EnvHostIP} {
		if countEnv(pod, name) != 0 {
			t.Errorf("%s is set without spec.bedrock", name)
		}
	}
}

func TestABedrockProxyListensOverBothProtocols(t *testing.T) {
	for _, c := range []struct {
		name     string
		expose   spawneryv1alpha1.ExposeSpec
		hostPort int32
	}{
		{"NodePort binds nothing on the node", bedrockNodePort, 0},
		{"HostPort binds both", bedrockHostPort, 19133},
	} {
		t.Run(c.name, func(t *testing.T) {
			pod := buildBedrock(t, testNetwork(), bedrockGroup(c.expose))
			want := map[string]corev1.Protocol{
				BedrockTCPPortName: corev1.ProtocolTCP,
				BedrockUDPPortName: corev1.ProtocolUDP,
			}
			for _, p := range pod.Spec.Containers[0].Ports {
				protocol, ok := want[p.Name]
				if !ok {
					if p.HostPort != 0 {
						t.Errorf("port %+v gained a host port", p)
					}
					continue
				}
				if p.ContainerPort != 19132 || p.Protocol != protocol || p.HostPort != c.hostPort {
					t.Errorf("port = %+v, want 19132/%s on host port %d", p, protocol, c.hostPort)
				}
				delete(want, p.Name)
			}
			if len(want) != 0 {
				t.Errorf("ports missing from the container: %v", want)
			}
			if got := proxyEnv(pod, EnvGeyserPort); got != "19132" {
				t.Errorf("%s = %q, want 19132", EnvGeyserPort, got)
			}
		})
	}
}

func TestGeyserIsToldTheAddressItsPlayersReach(t *testing.T) {
	clusterIP := func(address string) spawneryv1alpha1.ExposeSpec {
		return spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeClusterIP,
			ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: address}}
	}
	for _, c := range []struct {
		name   string
		expose spawneryv1alpha1.ExposeSpec
		want   string
	}{
		{"NodePort", bedrockNodePort, "$(SPAWNERY_HOST_IP):30132"},
		{"HostPort", bedrockHostPort, "$(SPAWNERY_HOST_IP):19133"},
		{"ClusterIP with a port", clusterIP("bedrock.example.net:19140"), "bedrock.example.net:19140"},
		{"ClusterIP without one", clusterIP("bedrock.example.net"), "bedrock.example.net:19132"},
		{"ClusterIP with a bare IPv6 address", clusterIP("2001:db8::1"), "[2001:db8::1]:19132"},
		{"LoadBalancer", spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			pod := buildBedrock(t, testNetwork(), bedrockGroup(c.expose))
			if got := proxyEnv(pod, EnvGeyserAdvertise); got != c.want {
				t.Errorf("%s = %q, want %q", EnvGeyserAdvertise, got, c.want)
			}
			if c.want == "" && countEnv(pod, EnvGeyserAdvertise) != 0 {
				t.Errorf("%s is set to nothing, which would read as an override", EnvGeyserAdvertise)
			}
		})
	}
}

// Kubernetes expands $(NAME) only from entries earlier in the list, and leaves
// the text as it is otherwise.
func TestTheNodeAddressStandsAboveWhatRefersToIt(t *testing.T) {
	net := testNetwork()
	net.Spec.Voice = &spawneryv1alpha1.NetworkVoiceSpec{}
	pod := buildBedrock(t, net, bedrockGroup(bedrockNodePort))
	if n := countEnv(pod, EnvHostIP); n != 1 {
		t.Fatalf("%s is set %d times beside voice, want once", EnvHostIP, n)
	}
	for _, name := range envNames(pod) {
		switch name {
		case EnvHostIP:
			return
		case EnvGeyserAdvertise:
			t.Fatalf("%s stands above %s", EnvGeyserAdvertise, EnvHostIP)
		}
	}
}

func TestSpecEnvWinsOverWhatTheOperatorTellsGeyser(t *testing.T) {
	pod := buildBedrock(t, testNetwork(), bedrockGroup(bedrockNodePort,
		corev1.EnvVar{Name: EnvGeyserAdvertise, Value: "bedrock.example.net:30132"}))
	if n := countEnv(pod, EnvGeyserAdvertise); n != 1 {
		t.Errorf("%s is set %d times, want only the user's", EnvGeyserAdvertise, n)
	}
	if got := proxyEnv(pod, EnvGeyserAdvertise); got != "bedrock.example.net:30132" {
		t.Errorf("%s = %q, want the user's", EnvGeyserAdvertise, got)
	}
	if got := proxyEnv(pod, EnvGeyserPort); got != "19132" {
		t.Errorf("%s = %q, want the operator's, which the user left alone", EnvGeyserPort, got)
	}
}
