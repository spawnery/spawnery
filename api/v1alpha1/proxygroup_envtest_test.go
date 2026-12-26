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

package v1alpha1_test

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/testenv"
)

func proxyGroup(ns string, expose spawneryv1alpha1.ExposeSpec) *spawneryv1alpha1.ProxyGroup {
	return &spawneryv1alpha1.ProxyGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "edge", Namespace: ns},
		Spec: spawneryv1alpha1.ProxyGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
			Replicas:   2,
			Image:      "ghcr.io/spawnery/velocity:3.4.0-0.1.0",
			Expose:     expose,
			Routing: spawneryv1alpha1.RoutingSpec{
				FallbackGroups: []string{"lobby"},
			},
		},
	}
}

func TestProxyGroupExposeValidation(t *testing.T) {
	c, ctx := testenv.Client(t)

	cases := []struct {
		name    string
		expose  spawneryv1alpha1.ExposeSpec
		wantErr bool
		// wantMsg is a substring of the refusal; empty checks only that it
		// was refused.
		wantMsg string
	}{
		{
			name:   "loadbalancer without sub-block",
			expose: spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer},
		},
		{
			name: "nodeport with matching sub-block",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:     spawneryv1alpha1.ExposeNodePort,
				NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
			},
		},
		{
			name: "hostport with matching sub-block",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:     spawneryv1alpha1.ExposeHostPort,
				HostPort: &spawneryv1alpha1.HostPortSpec{Port: 25565},
			},
		},
		{
			name:    "nodeport without sub-block",
			expose:  spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort},
			wantErr: true,
		},
		{
			name:    "hostport without sub-block",
			expose:  spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeHostPort},
			wantErr: true,
		},
		{
			name: "loadbalancer with nodePort block",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:     spawneryv1alpha1.ExposeLoadBalancer,
				NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
			},
			wantErr: true,
		},
		{
			name: "nodeport with hostPort block",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:     spawneryv1alpha1.ExposeNodePort,
				NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
				HostPort: &spawneryv1alpha1.HostPortSpec{Port: 25565},
			},
			wantErr: true,
		},
		{
			name: "clusterip with matching sub-block",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:      spawneryv1alpha1.ExposeClusterIP,
				ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: "mc.example.test"},
			},
		},
		{
			name:    "clusterip without sub-block",
			expose:  spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeClusterIP},
			wantErr: true,
			wantMsg: "expose.clusterIP is required for type ClusterIP",
		},
		{
			name: "clusterip sub-block under another type",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:      spawneryv1alpha1.ExposeNodePort,
				NodePort:  &spawneryv1alpha1.NodePortSpec{Port: 30565},
				ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: "mc.example.test"},
			},
			wantErr: true,
			wantMsg: "expose.clusterIP is only allowed for type ClusterIP",
		},
		{
			name: "an address is not a URL",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:      spawneryv1alpha1.ExposeClusterIP,
				ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: "tcp://mc.example.test"},
			},
			wantErr: true,
			wantMsg: "not a URL",
		},
		{
			name: "an address carries no spaces",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:      spawneryv1alpha1.ExposeClusterIP,
				ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: "mc.example.test "},
			},
			wantErr: true,
			wantMsg: "no spaces",
		},
		{
			name: "an empty address is refused",
			expose: spawneryv1alpha1.ExposeSpec{
				Type:      spawneryv1alpha1.ExposeClusterIP,
				ClusterIP: &spawneryv1alpha1.ClusterIPSpec{Address: ""},
			},
			wantErr: true,
			wantMsg: "should be at least 1 chars long",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns := testenv.Namespace(t, ctx, c)
			err := c.Create(ctx, proxyGroup(ns, tc.expose))
			if tc.wantErr && err == nil {
				t.Fatal("create succeeded, want CEL rejection")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("create rejected: %v", err)
			}
			if tc.wantErr && tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("error = %v, want it to mention %q", err, tc.wantMsg)
			}
		})
	}
}

func TestProxyGroupTransferForceAfterSecondsMinimum(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := proxyGroup(ns, spawneryv1alpha1.ExposeSpec{
		Type:     spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
	})
	g.Spec.Update = &spawneryv1alpha1.ProxyUpdateSpec{
		Transfer: &spawneryv1alpha1.ProxyTransferSpec{ForceAfterSeconds: ptr.To[int32](-1)},
	}
	if err := c.Create(ctx, g); err == nil {
		t.Fatal("create succeeded with forceAfterSeconds: -1, want refusal")
	}
}

// A networkRef edit would orphan the running pods under the old network's
// labels, where nothing sweeps them.
func TestProxyGroupNetworkRefIsImmutable(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := proxyGroup(ns, spawneryv1alpha1.ExposeSpec{
		Type:     spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
	})
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}

	g.Spec.NetworkRef = spawneryv1alpha1.ObjectRef{Name: "another-network"}
	err := c.Update(ctx, g)
	if err == nil {
		t.Fatal("update changed spec.networkRef, want rejection")
	}
	if want := "spec.networkRef is immutable"; !strings.Contains(err.Error(), want) {
		t.Fatalf("update rejected as %q, want it to mention %q", err, want)
	}
}

func TestProxyGroupVoiceExposeReusesTheExposeRules(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := proxyGroup(ns, spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer})
	g.Spec.Voice = &spawneryv1alpha1.ProxyVoiceSpec{
		Expose: &spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort},
	}
	err := c.Create(ctx, g)
	if err == nil {
		t.Fatal("create succeeded with voice.expose NodePort and no nodePort, want CEL rejection")
	}
	if want := "expose.nodePort is required for type NodePort"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want it to mention %q", err, want)
	}
}

func TestProxyGroupBedrockValidation(t *testing.T) {
	c, ctx := testenv.Client(t)

	loadBalancer := spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeLoadBalancer}
	nodePort := func(port int32) spawneryv1alpha1.ExposeSpec {
		return spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort,
			NodePort: &spawneryv1alpha1.NodePortSpec{Port: port}}
	}
	hostPort := func(port int32) spawneryv1alpha1.ExposeSpec {
		return spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeHostPort,
			HostPort: &spawneryv1alpha1.HostPortSpec{Port: port}}
	}

	cases := []struct {
		name    string
		game    spawneryv1alpha1.ExposeSpec
		voice   *spawneryv1alpha1.ExposeSpec
		bedrock spawneryv1alpha1.ProxyBedrockSpec
		// wantMsg is a substring of the refusal; empty means accepted.
		wantMsg string
	}{
		{"node port beside the game's", nodePort(30565), nil,
			spawneryv1alpha1.ProxyBedrockSpec{Expose: nodePort(30132)}, ""},
		{"host port beside the game's and voice's", hostPort(25565), ptr.To(hostPort(24454)),
			spawneryv1alpha1.ProxyBedrockSpec{Expose: hostPort(19132)}, ""},
		{"a port of its own in the pod", loadBalancer, nil,
			spawneryv1alpha1.ProxyBedrockSpec{Port: 19200, Expose: loadBalancer}, ""},
		{"the game's port in the pod", loadBalancer, nil,
			spawneryv1alpha1.ProxyBedrockSpec{Port: 25565, Expose: loadBalancer}, "bedrock.port is taken inside the pod"},
		{"the ready port in the pod", loadBalancer, nil,
			spawneryv1alpha1.ProxyBedrockSpec{Port: 8081, Expose: loadBalancer}, "bedrock.port is taken inside the pod"},
		{"the game's node port", nodePort(30565), nil,
			spawneryv1alpha1.ProxyBedrockSpec{Expose: nodePort(30565)}, "spec.bedrock.expose.nodePort.port is already"},
		{"voice's node port", loadBalancer, ptr.To(nodePort(30454)),
			spawneryv1alpha1.ProxyBedrockSpec{Expose: nodePort(30454)}, "spec.bedrock.expose.nodePort.port is already"},
		{"the game's host port", hostPort(25565), nil,
			spawneryv1alpha1.ProxyBedrockSpec{Expose: hostPort(25565)}, "spec.bedrock.expose.hostPort.port is already"},
		{"voice's host port", loadBalancer, ptr.To(hostPort(24454)),
			spawneryv1alpha1.ProxyBedrockSpec{Expose: hostPort(24454)}, "spec.bedrock.expose.hostPort.port is already"},
		{"the expose rules hold", loadBalancer, nil,
			spawneryv1alpha1.ProxyBedrockSpec{Expose: spawneryv1alpha1.ExposeSpec{Type: spawneryv1alpha1.ExposeNodePort}},
			"expose.nodePort is required for type NodePort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := proxyGroup(testenv.Namespace(t, ctx, c), tc.game)
			if tc.voice != nil {
				g.Spec.Voice = &spawneryv1alpha1.ProxyVoiceSpec{Expose: tc.voice}
			}
			g.Spec.Bedrock = &tc.bedrock
			err := c.Create(ctx, g)
			if tc.wantMsg == "" {
				if err != nil {
					t.Fatalf("create: %v", err)
				}
				if want, _ := (&spawneryv1alpha1.ProxyGroup{Spec: spawneryv1alpha1.ProxyGroupSpec{
					Bedrock: &tc.bedrock}}).BedrockPort(); g.Spec.Bedrock.Port != want {
					t.Errorf("bedrock.port = %d after create, want %d", g.Spec.Bedrock.Port, want)
				}
				return
			}
			if err == nil {
				t.Fatal("create succeeded, want CEL rejection")
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("error = %v, want it to mention %q", err, tc.wantMsg)
			}
		})
	}
}

func TestAProxyGroupTakesOnlyVelocity(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	nodePort := spawneryv1alpha1.ExposeSpec{
		Type:     spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
	}

	g := proxyGroup(ns, nodePort)
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePaper, Version: "1.21.11"}
	err := c.Create(ctx, g)
	if err == nil {
		t.Fatal("created a ProxyGroup running paper")
	}
	if want := "velocity"; !strings.Contains(err.Error(), want) {
		t.Fatalf("refused as %q, want it to mention %q", err, want)
	}

	g = proxyGroup(ns, nodePort)
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwareVelocity, Version: "3.4.0"}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create with velocity: %v", err)
	}
}

func TestAProxyGroupNeedsSoftwareOrAnImage(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := proxyGroup(ns, spawneryv1alpha1.ExposeSpec{
		Type:     spawneryv1alpha1.ExposeNodePort,
		NodePort: &spawneryv1alpha1.NodePortSpec{Port: 30565},
	})
	g.Spec.Image = ""
	err := c.Create(ctx, g)
	if err == nil {
		t.Fatal("created a group with neither spec.software nor spec.image")
	}
	if want := "one of spec.software and spec.image must be set"; !strings.Contains(err.Error(), want) {
		t.Fatalf("refused as %q, want it to mention %q", err, want)
	}
}
