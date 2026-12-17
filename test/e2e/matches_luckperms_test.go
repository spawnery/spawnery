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
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/mcjoin"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
)

const (
	// hack/e2e-matches-luckperms.sh sets it and loads the real LuckPerms; no
	// other run has the plugin.
	luckPermsGate     = "SPAWNERY_E2E_MATCHES_LUCKPERMS"
	luckPermsManifest = "test/e2e/manifests/matches-luckperms.yaml"
	luckPermsPlugin   = "LuckPerms"
	// Plugin names are compared case-sensitively, so this matches no plugin.
	luckPermsMisspelt = "luckperms"
	probeNode         = "standin.probe"
	// hack/match-standin gives every player this node through an attachment.
	standInJoinNode = "spawnery.cloud.match.join"

	grantedWithin = 30 * time.Second
	// Two duels servers replaced one after the other, each a Purpur start.
	rolledWithin = 12 * time.Minute
)

// TestMatchesSwitchWithLuckPerms gives a client a permission through the real
// LuckPerms' console command and switches it between two matches of one
// server. Without switchSkipPlugins it records whether the permission
// survives the replayed quit and join; with LuckPerms on the list it requires
// that it does. Each server's line at load names LuckPerms among the plugins
// that hear the replay only without the list, and a misspelt name on the list
// draws the agent's warning.
func TestMatchesSwitchWithLuckPerms(t *testing.T) {
	if os.Getenv(luckPermsGate) != "1" {
		t.Skipf("set %s=1 to run the LuckPerms switch; hack/e2e-matches-luckperms.sh does", luckPermsGate)
	}
	applyManifest(t, luckPermsManifest)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	waitForTheWayIn(t)
	gateway := readyGatewayPod(t)

	var group spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &group); err != nil {
		t.Fatalf("get ServerGroup %s: %v", matchesGroup, err)
	}
	if group.Spec.Matches == nil {
		t.Fatalf("ServerGroup %s has no matches block", matchesGroup)
	}
	saved := group.Spec.Matches.SwitchSkipPlugins
	if len(saved) != 0 {
		t.Fatalf("ServerGroup %s starts with switchSkipPlugins %v; %s has none", matchesGroup, saved, luckPermsManifest)
	}
	t.Cleanup(func() {
		endEveryMatch(t, caller)
		patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) { spec.Matches.SwitchSkipPlugins = saved })
		serversOnSkipList(t, saved)
	})

	for _, srv := range serversOnSkipList(t, nil) {
		log := serverLogOrFail(t, srv)
		t.Logf("%s runs LuckPerms %s", srv, luckPermsStarted(t, srv, log))
		if heard := heardAtLoad(t, srv, log); !slices.Contains(heard, luckPermsPlugin) {
			t.Fatalf("%s, with no switchSkipPlugins, names %v as hearing the replay, want %s among them",
				srv, heard, luckPermsPlugin)
		}
	}
	endEveryMatch(t, caller)
	without := switchWithLuckPerms(t, caller, gateway, "lp_without")
	t.Logf("MEASURED without switchSkipPlugins: %s", without)

	endEveryMatch(t, caller)
	skip := []string{luckPermsPlugin, luckPermsMisspelt}
	patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) { spec.Matches.SwitchSkipPlugins = skip })
	for _, srv := range serversOnSkipList(t, skip) {
		log := serverLogOrFail(t, srv)
		t.Logf("%s runs LuckPerms %s", srv, luckPermsStarted(t, srv, log))
		if heard := heardAtLoad(t, srv, log); slices.Contains(heard, luckPermsPlugin) {
			t.Fatalf("%s, with switchSkipPlugins %v, names %v as hearing the replay, want %s left out",
				srv, skip, heard, luckPermsPlugin)
		}
		for _, want := range []string{
			"spawnery: a match switch replays quit and join to every plugin but this agent and " +
				luckPermsPlugin + ", " + luckPermsMisspelt,
			"spawnery: switchSkipPlugins names " + luckPermsMisspelt + ", which no loaded plugin is called",
		} {
			if !strings.Contains(log, want) {
				t.Fatalf("%s, with switchSkipPlugins %v, never logged %q; its lines naming spawnery:\n%s",
					srv, skip, want, strings.Join(linesContaining(log, "spawnery:"), "\n"))
			}
		}
	}
	with := switchWithLuckPerms(t, caller, gateway, "lp_with")
	t.Logf("MEASURED with switchSkipPlugins %v: %s", skip, with)
	if !with.probeAfter || !with.probeLater {
		t.Fatalf("with %s on switchSkipPlugins the permission given through it did not survive the switch: %s",
			luckPermsPlugin, with)
	}
}

// switchOutcome is what /standin has answered for one switched player.
type switchOutcome struct {
	server                             string
	probeAfter, probeLater             bool
	joinNodeAfter                      bool
	listenerFailures, permissionsLines int
}

func (o switchOutcome) verdict() string {
	if o.probeAfter && o.probeLater {
		return "kept"
	}
	if !o.probeAfter && !o.probeLater {
		return "lost"
	}
	return "changed between the two asks"
}

func (o switchOutcome) String() string {
	return fmt.Sprintf("%s on %s: %s %t right after the switch and %t 5 s later; %s %t; "+
		"%d replayed-listener warning(s) naming MatchStandIn, %d permissions line(s) of the stand-in after the switch",
		o.verdict(), o.server, probeNode, o.probeAfter, o.probeLater, standInJoinNode, o.joinNodeAfter,
		o.listenerFailures, o.permissionsLines)
}

// switchWithLuckPerms seats a new client in one of two matches on one server,
// has LuckPerms give it probeNode there, switches it to the other match and
// asks again. It fails only when something other than the permission broke:
// a switch that does not complete, or a question the stand-in never answers.
func switchWithLuckPerms(t *testing.T, caller *corev1.Pod, gateway, username string) switchOutcome {
	t.Helper()
	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()
	c := joinClient(t, username)
	inTheLobby(t, caller, c)
	seatFromTheLobby(t, caller, gateway, c, a)

	if standInHas(t, host, c, probeNode) {
		t.Fatalf("%s has %s on %s before LuckPerms gave it", c.Username(), probeNode, host)
	}
	from := serverLogLen(t, host)
	serverConsoleIn(t, host, "lp user "+c.UUID()+" permission set "+probeNode+" true")
	eventually(t, grantedWithin, c.Username()+" to hold "+probeNode+" given through LuckPerms on "+host,
		func() (bool, string) {
			if standInHas(t, host, c, probeNode) {
				return true, ""
			}
			return false, "not yet; LuckPerms' lines since the command:\n" +
				strings.Join(linesContaining(serverLogSince(t, host, from), "[LP]"), "\n")
		})

	from = serverLogLen(t, host)
	switchTo(t, caller, c, b)
	waitLogInOrder(t, host, from, seatedWithin, c.Username()+"'s switch from "+a.GetName()+" to "+b.GetName(),
		append(switchLines(c.UUID(), a, b),
			literal(fmt.Sprintf("teleported player=%s to=%s ok=true", c.UUID(), arenaWorld(b)))))
	waitDimension(t, c, arenaDimension(b), c.Username()+" in "+b.GetName()+"'s arena after the switch")
	caughtUp(t, c)

	out := switchOutcome{server: host}
	out.probeAfter = standInHas(t, host, c, probeNode)
	out.joinNodeAfter = standInHas(t, host, c, standInJoinNode)
	time.Sleep(5 * time.Second)
	out.probeLater = standInHas(t, host, c, probeNode)

	since := serverLogSince(t, host, from)
	out.listenerFailures = len(linesContaining(since, "a listener of MatchStandIn failed"))
	out.permissionsLines = len(linesContaining(since, "permissions player="+c.Username()+" "))
	var about []string
	for _, line := range strings.Split(since, "\n") {
		if strings.Contains(line, c.UUID()) || strings.Contains(line, c.Username()) ||
			strings.Contains(line, "LuckPerms") || strings.Contains(line, "[LP]") ||
			strings.Contains(line, "replayed for a match switch") {
			about = append(about, line)
		}
	}
	t.Logf("%s's lines since the switch of %s naming it, LuckPerms or the replay:\n%s", host, c.Username(),
		strings.Join(about, "\n"))
	c.Close()
	return out
}

// standInHas asks the stand-in, as c, whether c holds node, and returns its answer.
func standInHas(t *testing.T, server string, c *mcjoin.Client, node string) bool {
	t.Helper()
	from := serverLogLen(t, server)
	command(t, c, "standin has "+node)
	got := waitLogInOrder(t, server, from, heardWithin, c.Username()+"'s /standin has "+node, []*regexp.Regexp{
		regexp.MustCompile(`has player=` + regexp.QuoteMeta(c.UUID()) + ` node=` + regexp.QuoteMeta(node) +
			` value=(true|false)`),
	})
	return got[0][1] == "true"
}

// serversOnSkipList waits for the group's two servers to be Ready on the pod
// spec for skip, with no other server left, and returns their names.
func serversOnSkipList(t *testing.T, skip []string) []string {
	t.Helper()
	want := strings.Join(skip, ",")
	var names []string
	eventually(t, rolledWithin, fmt.Sprintf("two Ready servers of %s with %s=%q and no other",
		matchesGroup, podspec.EnvSwitchSkipPlugins, want), func() (bool, string) {
		var g spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
			return false, err.Error()
		}
		servers := nonFailedServersInGroup(t, matchesGroup)
		seen := []string{fmt.Sprintf("observedGeneration %d of %d", g.Status.ObservedGeneration, g.Generation)}
		names = nil
		for _, srv := range servers {
			got, known := skipEnvOf(srv)
			seen = append(seen, fmt.Sprintf("%s %s, retire %t, %s=%q (pod read: %t)", srv.Name, srv.Status.Phase,
				srv.Spec.Retire, podspec.EnvSwitchSkipPlugins, got, known))
			if srv.Status.Phase == string(phase.Ready) && !srv.Spec.Retire && known && got == want {
				names = append(names, srv.Name)
			}
		}
		done := g.Status.ObservedGeneration == g.Generation && len(servers) == 2 && len(names) == 2
		return done, strings.Join(seen, " | ")
	})
	return names
}

// skipEnvOf reads the skip list from the game container of srv's pod.
func skipEnvOf(srv spawneryv1alpha1.Server) (string, bool) {
	if srv.Status.PodName == "" {
		return "", false
	}
	var pod corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: srv.Status.PodName}, &pod); err != nil {
		return "", false
	}
	for _, container := range pod.Spec.Containers {
		if container.Name != podspec.ContainerName {
			continue
		}
		for _, env := range container.Env {
			if env.Name == podspec.EnvSwitchSkipPlugins {
				return env.Value, true
			}
		}
		return "", true
	}
	return "", false
}

var heardLine = regexp.MustCompile(`spawnery: (.+) listen to quits or joins and hear them replayed at a match switch`)

// heardAtLoad returns the plugins the agent named at load as hearing the replay.
func heardAtLoad(t *testing.T, server, log string) []string {
	t.Helper()
	found := heardLine.FindStringSubmatch(log)
	if found == nil {
		t.Fatalf("%s never logged which plugins hear the replay; its lines naming spawnery:\n%s", server,
			strings.Join(linesContaining(log, "spawnery:"), "\n"))
	}
	heard := strings.Split(found[1], ", ")
	if !slices.Contains(heard, "MatchStandIn") {
		t.Fatalf("%s names %v as hearing the replay, without the stand-in, which listens to both", server, heard)
	}
	return heard
}

var luckPermsEnabling = regexp.MustCompile(`\[LuckPerms\] Enabling LuckPerms v(\S+)`)

// luckPermsStarted fails the test unless LuckPerms loaded and enabled on
// server, and returns its version. Paper logs "Enabling" also for a start
// that then fails.
func luckPermsStarted(t *testing.T, server, log string) string {
	t.Helper()
	var broke, about []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "Error initializing plugin 'LuckPerms") ||
			strings.Contains(line, "Error occurred while enabling LuckPerms") {
			broke = append(broke, line)
		}
		if strings.Contains(strings.ToLower(line), "luckperms") || strings.Contains(line, "Error") {
			about = append(about, line)
		}
	}
	found := luckPermsEnabling.FindStringSubmatch(log)
	if len(broke) == 0 && !strings.Contains(log, "[LuckPerms] Successfully enabled") {
		broke = append(broke, `no "[LuckPerms] Successfully enabled"`)
	}
	if len(broke) > 0 || found == nil {
		t.Fatalf("LuckPerms did not start on %s (%s), so this run cannot say what it does at a switch; "+
			"its lines naming LuckPerms or an error:\n%s", server, strings.Join(broke, " | "),
			strings.Join(about[:min(len(about), 60)], "\n"))
	}
	return found[1]
}
