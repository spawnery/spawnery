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
	"k8s.io/apimachinery/pkg/api/meta"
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
	standInPlugin     = "MatchStandIn"
	probeNode         = "standin.probe"
	// hack/match-standin gives every player this node through an attachment.
	standInJoinNode = "spawnery.cloud.match.join"

	grantedWithin = 30 * time.Second
	// One new duels server, two old ones retired one after the other, one more
	// new one: two Purpur starts and two drains.
	rolledWithin = 12 * time.Minute

	switchKept = "kept"
	switchLost = "lost"

	// Read from LuckPerms 5.5.96: its PlayerQuitEvent listener swaps the
	// player's permissible for DummyPermissibleBase, whose hasPermission is
	// false and whose addAttachment returns null, and only PlayerLoginEvent
	// injects its own again.
	attachmentRefused = "addAttachment answered null: LuckPerms' quit listener heard the replayed quit and left " +
		"the player its dummy permissible, which LuckPerms replaces only at a login"
)

// TestMatchesSwitchWithLuckPerms gives a client a permission through the real
// LuckPerms' console command and switches it between two matches of one
// server. Without switchSkipPlugins the permission and the stand-in's own
// node have to be lost, or the run cannot show what the list changes; with
// LuckPerms on the list both have to survive. Each server's line at load
// names LuckPerms among the plugins that hear the replay only without the
// list, and a misspelt name on the list draws the agent's warning.
func TestMatchesSwitchWithLuckPerms(t *testing.T) {
	if os.Getenv(luckPermsGate) != "1" {
		t.Skipf("set %s=1 to run the LuckPerms switch; hack/e2e-matches-luckperms.sh does", luckPermsGate)
	}
	if matchesManifest != luckPermsManifest {
		t.Fatalf("%s=1 with %s=%q; the LuckPerms switch needs %s, as hack/e2e-matches-luckperms.sh sets it",
			luckPermsGate, matchesManifestEnv, os.Getenv(matchesManifestEnv), luckPermsManifest)
	}
	applyMatches(t)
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
	patched := false
	t.Cleanup(func() {
		endEveryMatch(t, caller)
		if !patched {
			return
		}
		patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) { spec.Matches.SwitchSkipPlugins = saved })
		if t.Failed() {
			t.Logf("switchSkipPlugins put back to %v; not waiting for the roll, the test has failed", saved)
			return
		}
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
	if v := without.verdict(); v != switchLost {
		t.Fatalf("INCONCLUSIVE: without switchSkipPlugins the switch came out %s, not %s, so a switch with %s "+
			"on the list cannot show what the list changes: %s", v, switchLost, luckPermsPlugin, without)
	}

	endEveryMatch(t, caller)
	skip := []string{luckPermsPlugin, luckPermsMisspelt}
	patched = true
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
	if v := with.verdict(); v != switchKept || len(with.standInThrew) > 0 || len(with.luckPermsThrew) > 0 {
		t.Fatalf("with %s on switchSkipPlugins the switch came out %s, want %s with no replayed listener failing: %s",
			luckPermsPlugin, v, switchKept, with)
	}
}

// switchOutcome is what /standin has answered for one switched player, and
// what the server logged about the replay.
type switchOutcome struct {
	server                       string
	probeAfter, probeLater       bool
	joinNodeAfter                bool
	standInThrew, luckPermsThrew []string
	permissionsLines             int
}

// verdict is kept or lost when the LuckPerms node at both asks and the
// stand-in's own node agree; anything else is a finding of its own.
func (o switchOutcome) verdict() string {
	switch {
	case o.probeAfter && o.probeLater && o.joinNodeAfter:
		return switchKept
	case !o.probeAfter && !o.probeLater && !o.joinNodeAfter:
		return switchLost
	case o.probeAfter != o.probeLater:
		return "mixed: " + probeNode + " changed between the two asks"
	default:
		return "mixed: " + probeNode + " and " + standInJoinNode + " disagree"
	}
}

func (o switchOutcome) String() string {
	s := fmt.Sprintf("%s on %s: %s %t right after the switch and %t 5 s later; %s %t; "+
		"%d replayed-listener warning(s) naming %s, %d naming %s; %d permissions line(s) of the stand-in after the switch",
		o.verdict(), o.server, probeNode, o.probeAfter, o.probeLater, standInJoinNode, o.joinNodeAfter,
		len(o.standInThrew), standInPlugin, len(o.luckPermsThrew), luckPermsPlugin, o.permissionsLines)
	refused := false
	for _, thrown := range o.standInThrew {
		s += "; " + standInPlugin + " threw " + thrown
		refused = refused || (strings.Contains(thrown, "NullPointerException") && strings.Contains(thrown, "PermissionAttachment"))
	}
	for _, thrown := range o.luckPermsThrew {
		s += "; " + luckPermsPlugin + " threw " + thrown
	}
	if refused {
		s += "; " + attachmentRefused
	}
	return s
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
	out.standInThrew = replayFailures(since, standInPlugin)
	out.luckPermsThrew = replayFailures(since, luckPermsPlugin)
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

// replayFailures returns, for each warning in log that a listener of plugin
// failed on a replayed event, the three lines after it: the agent logs the
// throwable there, its message first and then its frames.
func replayFailures(log, plugin string) []string {
	lines := strings.Split(log, "\n")
	var out []string
	for i, line := range lines {
		if !strings.Contains(line, "a listener of "+plugin+" failed on the ") {
			continue
		}
		var thrown []string
		for _, next := range lines[i+1 : min(len(lines), i+4)] {
			if next = strings.TrimSpace(next); next != "" {
				thrown = append(thrown, next)
			}
		}
		out = append(out, strings.Join(thrown, " / "))
	}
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

// serversOnSkipList waits until every server of the group is Ready on the pod
// spec for skip, at least minReplicas of them and none on another, and
// returns their names.
func serversOnSkipList(t *testing.T, skip []string) []string {
	t.Helper()
	want := strings.Join(skip, ",")
	var names []string
	eventually(t, rolledWithin, fmt.Sprintf("the servers of %s Ready with %s=%q and no other",
		matchesGroup, podspec.EnvSwitchSkipPlugins, want), func() (bool, string) {
		var g spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
			return false, err.Error()
		}
		servers := nonFailedServersInGroup(t, matchesGroup)
		seen := []string{fmt.Sprintf("observedGeneration %d of %d", g.Status.ObservedGeneration, g.Generation)}
		for _, kind := range []string{spawneryv1alpha1.ConditionProgressing, spawneryv1alpha1.ConditionScalingLimited} {
			if c := meta.FindStatusCondition(g.Status.Conditions, kind); c != nil {
				seen = append(seen, fmt.Sprintf("%s %s %s: %s", kind, c.Status, c.Reason, c.Message))
			}
		}
		names = nil
		for _, srv := range servers {
			got, known := skipEnvOf(srv)
			seen = append(seen, fmt.Sprintf("%s %s, retire %t, %s=%q (pod read: %t)", srv.Name, srv.Status.Phase,
				srv.Spec.Retire, podspec.EnvSwitchSkipPlugins, got, known))
			if srv.Status.Phase == string(phase.Ready) && !srv.Spec.Retire && known && got == want {
				names = append(names, srv.Name)
			}
		}
		done := g.Status.ObservedGeneration == g.Generation && len(names) == len(servers) &&
			g.Spec.Scaling != nil && int32(len(names)) >= g.Spec.Scaling.MinReplicas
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
	if !slices.Contains(heard, standInPlugin) {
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
