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
	"testing"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

func exposeGame(spec spawneryv1alpha1.ExposeSpec) func(*spawneryv1alpha1.ProxyGroup) {
	return func(g *spawneryv1alpha1.ProxyGroup) { g.Spec.Expose = spec }
}

func withoutBedrock(g *spawneryv1alpha1.ProxyGroup) { g.Spec.Bedrock = nil }

func withoutVoice(g *spawneryv1alpha1.ProxyGroup) { g.Spec.Voice = nil }

func TestANodePortMovesBetweenTheServicesOfAGroup(t *testing.T) {
	const a, b, c = 30801, 30802, 30803
	type edits []func(*spawneryv1alpha1.ProxyGroup)
	game := func(port int32) func(*spawneryv1alpha1.ProxyGroup) { return exposeGame(exposeNodePort(port)) }
	voice := func(port int32) func(*spawneryv1alpha1.ProxyGroup) { return voiceOverride(exposeNodePort(port)) }
	bedrock := func(port int32) func(*spawneryv1alpha1.ProxyGroup) { return withBedrock(0, exposeNodePort(port)) }

	// A want of 0 means no Service.
	for _, tc := range []struct {
		name                             string
		before, after                    edits
		wantGame, wantVoice, wantBedrock int32
	}{
		{"the game takes the port of a removed bedrock block",
			edits{game(a), bedrock(b)}, edits{game(b), withoutBedrock}, b, 0, 0},
		{"the game takes the port bedrock moves away from",
			edits{game(a), bedrock(b)}, edits{game(b), bedrock(c)}, b, 0, c},
		{"the game and bedrock swap",
			edits{game(a), bedrock(b)}, edits{game(b), bedrock(a)}, b, 0, a},
		{"the game takes the port of a removed voice override",
			edits{game(a), voice(b)}, edits{game(b), withoutVoice}, b, 0, 0},
		{"the game takes the port voice moves away from",
			edits{game(a), voice(b)}, edits{game(b), voice(c)}, b, c, 0},
		{"the game and voice swap",
			edits{game(a), voice(b)}, edits{game(b), voice(a)}, b, a, 0},
		{"voice and bedrock swap",
			edits{game(a), voice(b), bedrock(c)}, edits{voice(c), bedrock(b)}, a, c, b},
		{"all three rotate",
			edits{game(a), voice(b), bedrock(c)}, edits{game(b), voice(c), bedrock(a)}, b, c, a},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.enableVoice(t)
			r := proxyGroupReconciler(f)
			f.createProxyGroup("gateway", tc.before...)
			f.reconcileProxyGroup(r, "gateway")

			group := f.proxyGroup("gateway")
			for _, edit := range tc.after {
				edit(group)
			}
			if err := f.c.Update(f.ctx, group); err != nil {
				t.Fatalf("update the ports: %v", err)
			}
			f.reconcileProxyGroup(r, "gateway")

			for name, want := range map[string]int32{
				"gateway":                             tc.wantGame,
				podspec.VoiceServiceName("gateway"):   tc.wantVoice,
				podspec.BedrockServiceName("gateway"): tc.wantBedrock,
			} {
				svc := f.service(t, name)
				if want == 0 {
					if svc != nil {
						t.Errorf("Service %s still exists", name)
					}
					continue
				}
				if svc == nil {
					t.Errorf("Service %s is missing, want node port %d", name, want)
					continue
				}
				for _, p := range svc.Spec.Ports {
					if p.NodePort != want {
						t.Errorf("Service %s port %s has node port %d, want %d", name, p.Name, p.NodePort, want)
					}
				}
			}
		})
	}
}

func TestAForeignServiceKeepsThePortTheGameWants(t *testing.T) {
	f := newFixture(t)
	r := proxyGroupReconciler(f)
	f.createProxyGroup("gateway", exposeLoadBalancer, withBedrock(0, exposeNodePort(30804)))
	f.reconcileProxyGroup(r, "gateway")

	svc := f.service(t, podspec.BedrockServiceName("gateway"))
	svc.OwnerReferences = nil
	if err := f.c.Update(f.ctx, svc); err != nil {
		t.Fatalf("orphan the Service: %v", err)
	}
	group := f.proxyGroup("gateway")
	group.Spec.Expose = exposeNodePort(30804)
	if err := r.releaseNodePorts(f.ctx, &spawneryv1alpha1.Network{}, group); err != nil {
		t.Fatalf("release: %v", err)
	}
	if f.service(t, podspec.BedrockServiceName("gateway")) == nil {
		t.Error("a Service the group does not control was deleted")
	}
}
