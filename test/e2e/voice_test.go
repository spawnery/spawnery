//go:build e2e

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

package e2e

import (
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

const (
	// voiceGate keeps this out of hack/e2e.sh's run; hack/e2e-voice.sh loads
	// real game images and maps the voice port to the host.
	voiceGate      = "SPAWNERY_E2E_VOICE"
	voiceNamespace = "minecraft"
	voiceGateway   = "gateway"
	voiceNodePort  = 30565
	// voiceNodeLabel is set by voice-kind.yaml; worker "one" has the mapped ports.
	voiceNodeLabel = "spawnery.cloud/e2e"

	// voiceFlows is how many UDP flows are held through the roll. A new flow
	// picks one of two endpoints at random, so eight that all stayed on the old
	// proxy were not deleted and opened again (1 in 256).
	voiceFlows = 8
)

// svcPing is a frame Simple Voice Chat's own ping tool sends: the magic byte and
// a fixed UUID in place of a player's. The relay counts it and does not answer.
var svcPing = func() []byte {
	id, err := hex.DecodeString("58bc9ae9c7a845e4a11cefbb67199425")
	if err != nil {
		panic(err)
	}
	return append([]byte{0xFF}, id...)
}()

func TestVoiceOnARetiredProxy(t *testing.T) {
	if os.Getenv(voiceGate) != "1" {
		t.Skipf("set %s=1 to run this; hack/e2e-voice.sh does", voiceGate)
	}
	applyManifest(t, "test/e2e/manifests/voice.yaml")
	eventually(t, 5*time.Minute, "a gateway that relays voice and a Ready lobby", func() (bool, string) {
		var lobby spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: voiceNamespace, Name: "lobby"}, &lobby); err != nil {
			return false, err.Error()
		}
		g := voiceGatewayGroup(t)
		cond := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionVoice)
		return lobby.Status.ReadyReplicas == 1 && g.Status.Address != "" && cond != nil &&
				cond.Reason == spawneryv1alpha1.ReasonVoiceRelaying,
			fmt.Sprintf("lobby ready %d, gateway address %q, Voice %+v", lobby.Status.ReadyReplicas, g.Status.Address, cond)
	})
	first := onlyReadyProxy(t, "one")
	player := joinClient(t, "voiceplayer")

	if !t.Run("on a ready proxy", pingsArrive) {
		t.Fatal("the voice port does not answer even on a ready proxy, so nothing below would mean anything")
	}

	t.Run("beside its replacement", func(t *testing.T) {
		stop := holdVoiceFlows(t)
		defer stop()
		// The unanswered flow of the pings above lives for 30 s.
		eventually(t, time.Minute, "the flows on the first proxy", func() (bool, string) {
			flows := voiceFlowTargets(t, first.Spec.NodeName)
			return maps.Equal(flows, map[string]int{first.Status.PodIP: voiceFlows}), fmt.Sprint(flows)
		})

		patchGateway(t, func(g *spawneryv1alpha1.ProxyGroup) {
			g.Spec.Env = append(g.Spec.Env, corev1.EnvVar{Name: "E2E_ROLL", Value: "1"})
		})
		second := waitForReplacement(t, first.Name, "one")
		connected(t, player)

		// kube-proxy cleans up conntrack within its sync period of a second;
		// Simple Voice Chat gives up on a flow after ten.
		time.Sleep(15 * time.Second)
		if flows := voiceFlowTargets(t, first.Spec.NodeName); !maps.Equal(flows, map[string]int{first.Status.PodIP: voiceFlows}) {
			t.Errorf("voice flows by proxy = %v, want all %d still on the retired %s; the replacement is %s",
				flows, voiceFlows, first.Status.PodIP, second.Status.PodIP)
		}
	})

	t.Run("alone on its node", func(t *testing.T) {
		patchGateway(t, func(g *spawneryv1alpha1.ProxyGroup) {
			g.Spec.Scheduling.NodeSelector = map[string]string{voiceNodeLabel: "two"}
		})
		waitForReplacement(t, first.Name, "two")
		eventually(t, 3*time.Minute, "the retired proxy to be alone on its node", func() (bool, string) {
			var names []string
			for _, p := range voiceProxies(t) {
				if p.Spec.NodeName == first.Spec.NodeName {
					names = append(names, p.Name)
				}
			}
			return slices.Equal(names, []string{first.Name}), fmt.Sprintf("proxies on %s: %v", first.Spec.NodeName, names)
		})
		connected(t, player)
		pingsArrive(t)
	})

	t.Run("after the player left", func(t *testing.T) {
		connected(t, player)
		player.Close()
		eventually(t, 3*time.Minute, "the voice endpoints to name only the proxy that is left", func() (bool, string) {
			pods := voiceProxies(t)
			endpoints := voiceEndpointPods(t)
			return len(pods) == 1 && pods[0].Name != first.Name && slices.Equal(endpoints, []string{pods[0].Name}),
				fmt.Sprintf("proxies %d, endpoints %v", len(pods), endpoints)
		})
	})
}

func voiceGatewayGroup(t *testing.T) *spawneryv1alpha1.ProxyGroup {
	t.Helper()
	g := &spawneryv1alpha1.ProxyGroup{}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: voiceNamespace, Name: voiceGateway}, g); err != nil {
		t.Fatalf("get ProxyGroup %s: %v", voiceGateway, err)
	}
	return g
}

func patchGateway(t *testing.T, edit func(*spawneryv1alpha1.ProxyGroup)) {
	t.Helper()
	g := voiceGatewayGroup(t)
	patch := client.MergeFrom(g.DeepCopy())
	edit(g)
	if err := k8s.Patch(ctx, g, patch); err != nil {
		t.Fatalf("patch ProxyGroup %s: %v", voiceGateway, err)
	}
}

func voiceProxies(t *testing.T) []corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	if err := k8s.List(ctx, &pods, client.InNamespace(voiceNamespace),
		client.MatchingLabels{podspec.LabelGroup: voiceGateway, podspec.LabelRole: podspec.RoleProxy}); err != nil {
		t.Fatalf("list the gateway's pods: %v", err)
	}
	return pods.Items
}

func onlyReadyProxy(t *testing.T, node string) corev1.Pod {
	t.Helper()
	pods := voiceProxies(t)
	if len(pods) != 1 || !podReady(&pods[0]) || pods[0].Spec.NodeSelector[voiceNodeLabel] != node {
		t.Fatalf("the gateway has %d proxies, want one Ready proxy on node %q", len(pods), node)
	}
	return pods[0]
}

// waitForReplacement waits until retired is no longer Ready while another proxy
// is, on the node with that label.
func waitForReplacement(t *testing.T, retired, node string) corev1.Pod {
	t.Helper()
	var replacement corev1.Pod
	eventually(t, 4*time.Minute, "a Ready replacement and a retired proxy that is not", func() (bool, string) {
		found, stillThere := false, false
		var seen []string
		for _, p := range voiceProxies(t) {
			ready := podReady(&p)
			seen = append(seen, fmt.Sprintf("%s ready=%v on %s", p.Name, ready, p.Spec.NodeName))
			switch {
			case p.Name == retired:
				stillThere = !ready && p.DeletionTimestamp.IsZero()
			case ready && p.Spec.NodeSelector[voiceNodeLabel] == node:
				replacement, found = p, true
			}
		}
		return found && stillThere, strings.Join(seen, ", ")
	})
	return replacement
}

func voiceSocket(t *testing.T) net.Conn {
	t.Helper()
	conn, err := net.Dial("udp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(voiceNodePort)))
	if err != nil {
		t.Fatalf("open a UDP socket: %v", err)
	}
	return conn
}

// holdVoiceFlows sends a ping per second on each of voiceFlows sockets until the
// returned function is called.
func holdVoiceFlows(t *testing.T) (stop func()) {
	t.Helper()
	conns := make([]net.Conn, voiceFlows)
	for i := range conns {
		conns[i] = voiceSocket(t)
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			for _, c := range conns {
				// An ICMP refusal of an earlier datagram surfaces here; the
				// conntrack table is what this test judges.
				_, _ = c.Write(svcPing)
			}
			select {
			case <-quit:
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		close(quit)
		<-done
		for _, c := range conns {
			_ = c.Close()
		}
	}
}

// pingsArrive sends pings from a fresh socket and wants a relay to count them.
func pingsArrive(t *testing.T) {
	const pings = 10
	before := settledRelayPings(t)
	conn := voiceSocket(t)
	defer func() { _ = conn.Close() }()
	for range pings {
		_, _ = conn.Write(svcPing)
		time.Sleep(100 * time.Millisecond)
	}
	eventually(t, time.Minute, "the relays to count the pings", func() (bool, string) {
		now := relayPings(t)
		return now >= before+pings, fmt.Sprintf("counted %v of %d", now-before, pings)
	})
}

// settledRelayPings waits out the reports still on their way from the agents.
func settledRelayPings(t *testing.T) float64 {
	t.Helper()
	last := relayPings(t)
	eventuallyStable(t, 2*time.Minute, 12*time.Second, "the ping counter to settle", func() (bool, string) {
		now := relayPings(t)
		same := now == last
		last = now
		return same, fmt.Sprintf("%v pings", now)
	})
	return last
}

var relayPingLine = regexp.MustCompile(`(?m)^spawnery_voice_packets_total\{[^}]*reason="ping"[^}]*\} (\S+)$`)

func relayPings(t *testing.T) float64 {
	t.Helper()
	pod := operatorPod(t, operatorNamespace)
	body, err := clientset.CoreV1().RESTClient().Get().Namespace(pod.Namespace).
		Resource("pods").Name(pod.Name + ":8080").SubResource("proxy").Suffix("metrics").DoRaw(ctx)
	if err != nil {
		t.Fatalf("read the operator's metrics: %v", err)
	}
	var sum float64
	for _, m := range relayPingLine.FindAllStringSubmatch(string(body), -1) {
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatalf("parse %q: %v", m[0], err)
		}
		sum += v
	}
	return sum
}

var conntrackSource = regexp.MustCompile(`\bsrc=(\S+)`)

// voiceFlowTargets counts a node's conntrack entries for the voice port by the
// proxy each leads to, which is the source of the reply direction.
func voiceFlowTargets(t *testing.T, node string) map[string]int {
	t.Helper()
	out, err := exec.Command(containerRuntime(), "exec", node,
		"conntrack", "-L", "-p", "udp", "--orig-port-dst", strconv.Itoa(voiceNodePort)).CombinedOutput()
	if err != nil {
		t.Fatalf("conntrack on %s: %v\n%s", node, err, out)
	}
	targets := map[string]int{}
	for line := range strings.Lines(string(out)) {
		if src := conntrackSource.FindAllStringSubmatch(line, -1); len(src) == 2 {
			targets[src[1][1]]++
		}
	}
	return targets
}

func voiceEndpointPods(t *testing.T) []string {
	t.Helper()
	var list discoveryv1.EndpointSliceList
	if err := k8s.List(ctx, &list, client.InNamespace(voiceNamespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: podspec.VoiceServiceName(voiceGateway)}); err != nil {
		t.Fatalf("list the voice EndpointSlices: %v", err)
	}
	var names []string
	for _, s := range list.Items {
		for _, ep := range s.Endpoints {
			if ep.TargetRef != nil {
				names = append(names, ep.TargetRef.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}
