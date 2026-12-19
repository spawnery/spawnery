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
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/mcjoin"
)

const (
	// SEND_MAX_NAMES in agent/common's CloudCommand.kt.
	sendMaxNames = 8
	// The gateway's fallback list names it between duels and lobby; it exists
	// only while TestMatchesProxyPassesClosedDoorsAtARuleAndADrain runs.
	annexGroup = "annex"
)

// TestMatchesSendTakesEightNamesAtATime has the manager type /cloud match
// send with nine distinct names, seven of them offline and one of those typed
// twice in two cases: each offline name is answered once, the online player
// among the first eight is seated and moved, and the ninth name is left with
// the answer that eight go per command, its player staying where it is.
func TestMatchesSendTakesEightNamesAtATime(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	admin := joinClient(t, matchesManager)
	first := joinClient(t, "send_first")
	ninth := joinClient(t, "send_ninth")
	for _, c := range []*mcjoin.Client{admin, first, ninth} {
		inTheLobby(t, caller, c)
	}
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)

	var absent []string
	for i := 1; i < sendMaxNames; i++ {
		absent = append(absent, fmt.Sprintf("absent_%d", i))
	}
	again := strings.ToUpper(absent[0])
	names := append([]string{first.Username(), absent[0], again}, absent[1:]...)
	names = append(names, ninth.Username())
	line := "cloud match send " + m.GetName() + " " + strings.Join(names, " ")
	left := fmt.Sprintf("1 name not sent: at most %d per command. Send the rest with another /cloud match send.",
		sendMaxNames)
	notOnline := first.Username() + " is not online"
	ninthOn := rosterEntry(networkPicture(t, caller), ninth.Username()).GetServer()
	ninthLogins := ninth.Logins()

	// The lobby's agent names matches and players from its own picture, which
	// follows the operator by a moment; an answer naming neither sent nobody.
	var mark int
	var typed time.Time
	eventually(t, 30*time.Second, "an answer to "+matchesManager+"'s send that knows "+m.GetName()+" and "+
		first.Username(), func() (bool, string) {
		connected(t, admin)
		since := admin.LinesSince(mark)
		lag := !typed.IsZero() && (countLines(since, "no match named") > 0 || countLines(since, notOnline) > 0)
		if typed.IsZero() || lag && time.Since(typed) > 2*time.Second {
			mark = admin.Mark()
			command(t, admin, line)
			typed = time.Now()
			return false, "typed /" + line
		}
		return !lag && countLines(since, left) > 0, "lines since the send: " + linesText(since)
	})
	told := first.Username() + " is seated in " + m.GetName() + ", on the way to " + m.GetServer()
	eventually(t, heardWithin, "the answer for "+first.Username(), func() (bool, string) {
		connected(t, admin)
		return admin.HeardSince(mark, told), "lines since the send: " + linesText(admin.LinesSince(mark))
	})
	inTheArena(t, caller, m, gateway, first.Username(), first.UUID(), 1)
	waitDimension(t, first, arenaDimension(m), first.Username()+" in "+m.GetName()+"'s arena")

	caughtUp(t, admin)
	lines := admin.LinesSince(mark)
	var wrong []string
	for _, name := range absent {
		if n := countLines(lines, name+" is not online"); n != 1 {
			wrong = append(wrong, fmt.Sprintf("%q %d time(s)", name+" is not online", n))
		}
	}
	for _, name := range []string{again, ninth.Username()} {
		if n := countLines(lines, name); n != 0 {
			wrong = append(wrong, fmt.Sprintf("%d line(s) naming %s", n, name))
		}
	}
	if n := countLines(lines, left); n != 1 {
		wrong = append(wrong, fmt.Sprintf("%q %d time(s)", left, n))
	}
	if n := countLines(lines, " is seated in "); n != 1 {
		wrong = append(wrong, fmt.Sprintf("%d seated line(s)", n))
	}
	if len(wrong) > 0 {
		t.Fatalf("/%s was answered with %s; want each of the %d offline names told once, %s folded into %s, "+
			"one seated line for %s and one line that the ninth name was not sent: %s", line,
			strings.Join(wrong, ", "), len(absent), again, absent[0], first.Username(), linesText(lines))
	}
	staysOn(t, caller, ninth, ninthOn, ninthLogins)
	if listed := matchByID(networkPicture(t, caller), m.GetId()); slices.Contains(listed.GetPlayers(), ninth.UUID()) {
		t.Fatalf("%s seats %v after a send that named %s ninth, past the %d a send takes", m.GetName(),
			listed.GetPlayers(), ninth.Username(), sendMaxNames)
	}
}

// TestMatchesJoinTypedIntoTheProxyConsole types /cloud match join into the
// gateway's console, which no proxy can move: the console is told that only a
// player joins and pointed at /cloud match send, and nobody is seated.
func TestMatchesJoinTypedIntoTheProxyConsole(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)

	from := gatewayLogLen(t, gateway)
	velocityConsoleIn(t, testNamespace, gateway, "cloud match join "+m.GetName())
	gatewaySaid(t, gateway, from, "the console's answer to cloud match join "+m.GetName(),
		"only a player can join a match", "To move players in, use", "/cloud match send")
	if since := gatewayLogSince(t, gateway, from); strings.Contains(since, "is seated in") ||
		strings.Contains(since, "could not join") {
		t.Fatalf("the console's cloud match join was answered as a join, want only the refusal:\n%s",
			tailLines(since, 20))
	}
	if listed := matchByID(networkPicture(t, caller), m.GetId()); listed == nil || len(listed.GetPlayers()) != 0 {
		t.Fatalf("after the console's cloud match join the picture lists %v, want %s with no seat", listed,
			m.GetName())
	}
}

// TestMatchesTabCompletesMatchAndGameNames asks the lobby, as the chat box
// does while a command is typed, for the completions of /cloud match join and
// /cloud match end: a player is offered the live match and every game, the
// manager the live match only.
func TestMatchesTabCompletesMatchAndGameNames(t *testing.T) {
	caller, _ := matchesWithClients(t)
	player := joinClient(t, "completer")
	admin := joinClient(t, matchesManager)
	for _, c := range []*mcjoin.Client{player, admin} {
		inTheLobby(t, caller, c)
	}
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	games := []string{matchesGame, sprintGame}

	join := suggestedOnceKnown(t, player, "cloud match join ", m.GetName())
	if missing := slices.DeleteFunc(slices.Clone(games), func(g string) bool {
		return slices.Contains(join.Texts(), g)
	}); len(missing) > 0 {
		t.Fatalf("/cloud match join was completed with %v, want %s and the games %v; %v missing", join.Texts(),
			m.GetName(), games, missing)
	}
	if want := len("/cloud match join "); join.Start != want || join.Length != 0 {
		t.Fatalf("/cloud match join's completions replace %d character(s) from %d, want none from %d, after "+
			"the space", join.Length, join.Start, want)
	}

	end := suggestedOnceKnown(t, admin, "cloud match end ", m.GetName())
	if offered := slices.DeleteFunc(slices.Clone(end.Texts()), func(s string) bool {
		return !slices.Contains(games, s)
	}); len(offered) > 0 {
		t.Fatalf("/cloud match end was completed with %v, want the match names only; it offers the games %v",
			end.Texts(), offered)
	}
}

// suggestedOnceKnown asks c for the completions of command until they offer
// name: the lobby's agent names matches from its own picture, which follows
// the operator by a moment.
func suggestedOnceKnown(t *testing.T, c *mcjoin.Client, command, name string) mcjoin.Suggestions {
	t.Helper()
	var got mcjoin.Suggestions
	eventually(t, 30*time.Second, c.Username()+"'s completions of /"+command+" offering "+name, func() (bool, string) {
		connected(t, c)
		askCtx, cancel := context.WithTimeout(ctx, heardWithin)
		defer cancel()
		s, err := c.Suggest(askCtx, command)
		if err != nil {
			t.Fatalf("%s asks for the completions of /%s: %v; %s", c.Username(), command, err, sightOf(c))
		}
		got = s
		return slices.Contains(s.Texts(), name), fmt.Sprintf("offered %v from %d", s.Texts(), s.Start)
	})
	return got
}

// TestMatchesProxyPassesClosedDoorsAtARuleAndADrain runs the lobby group with
// two servers, closes the door of the emptier one, and adds the group annex,
// listed before lobby in the gateway's fallback list. A login that annex's
// join permission turns away lands on the open lobby server and not on the
// emptier one. With the permission relaxed, a login lands on annex; that
// server is deleted, and the drain moves the player to the open lobby server,
// again past the emptier closed one.
func TestMatchesProxyPassesClosedDoorsAtARuleAndADrain(t *testing.T) {
	caller, _ := matchesWithClients(t)
	oneMatchHost(t, caller)
	x, y := twoLobbies(t, caller)
	annexWith(t, spawneryv1alpha1.JoinPermissionRequired)
	annex := annexReady(t, caller, false)

	stay := joinClient(t, "rule_stay")
	inTheLobby(t, caller, stay)
	onServer(t, caller, stay, y)
	t.Cleanup(func() { setDoor(t, caller, x, true) })
	setDoor(t, caller, x, false)
	eventually(t, consoleWithin, x+" emptier than "+y+" in the picture", func() (bool, string) {
		picture := networkPicture(t, caller)
		onX, onY := serverState(picture, x).GetPlayers(), serverState(picture, y).GetPlayers()
		return onX == 0 && onY >= 1, fmt.Sprintf("%s holds %d, %s holds %d", x, onX, y, onY)
	})

	turned := joinClient(t, "rule_turned")
	switch on := landedOn(t, caller, turned); on {
	case y:
	case annex:
		t.Fatalf("%s logged in and landed on %s, whose group %s requires spawnery.join.%s, which no player "+
			"holds: the proxy passes over a group its join permission closes to the player", turned.Username(),
			annex, annexGroup, annexGroup)
	default:
		t.Fatalf("%s, turned away from %s by its join permission, landed on %s, want %s: the next group's pick "+
			"passes over %s, the emptier server, because its door is closed", turned.Username(), annexGroup, on, y, x)
	}

	relaxAnnex(t, caller)
	var guest *mcjoin.Client
	attempt := 0
	// A group's edit reaches the gateway and annex's server only with their
	// next resync, each every 30 s on its own clock.
	eventually(t, 75*time.Second, "a login landing on "+annex+" once "+annexGroup+"'s permission is DenyOnly",
		func() (bool, string) {
			attempt++
			c := joinClient(t, fmt.Sprintf("rule_guest%d", attempt))
			if on := landedOn(t, caller, c); on != annex {
				// The gateway's picture follows the operator's by a moment.
				c.Close()
				return false, fmt.Sprintf("%s landed on %s", c.Username(), on)
			}
			guest = c
			return true, ""
		})

	logins := guest.Logins()
	// A retired server drains only once its replacement is Ready; a deleted one drains at once.
	if err := k8s.Delete(ctx, &spawneryv1alpha1.Server{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: annex}}); err != nil {
		t.Fatalf("delete Server %s: %v", annex, err)
	}
	eventually(t, seatedWithin, guest.Username()+" drained off "+annex, func() (bool, string) {
		connected(t, guest)
		p := rosterEntry(networkPicture(t, caller), guest.Username())
		if p == nil || p.GetServer() == annex || guest.Logins() == logins || !guest.InPlay() {
			return false, fmt.Sprintf("roster: %v; %s", p, sightOf(guest))
		}
		if on := p.GetServer(); on != y {
			t.Fatalf("the drain of %s moved %s to %s, want %s: a drain's pick passes over %s, the emptier "+
				"server, because its door is closed", annex, guest.Username(), on, y, x)
		}
		return true, ""
	})
}

// oneMatchHost holds the match group at one server until the test ends, then
// waits for both again. Two lobby servers and annex beside two match hosts do
// not fit on a 12 GB kind node.
func oneMatchHost(t *testing.T, caller *corev1.Pod) {
	t.Helper()
	stabilization := scaleGroup(t, matchesGroup, 1, 1)
	t.Cleanup(func() {
		scaleGroup(t, matchesGroup, 2, stabilization)
		eventually(t, serverReplacedWithin, "the "+matchesGroup+" group back to two Ready, registered servers",
			func() (bool, string) {
				hosts := readyServersOf(t, matchesGroup)
				if len(hosts) != 2 {
					return false, fmt.Sprintf("Ready: %v", hosts)
				}
				picture := networkPicture(t, caller)
				for _, name := range hosts {
					if listed := serverState(picture, name); listed == nil || !listed.GetRegistered() {
						return false, fmt.Sprintf("%s listed as %v", name, listed)
					}
				}
				return true, ""
			})
	})
	eventually(t, serverReplacedWithin, "the "+matchesGroup+" group down to one server", func() (bool, string) {
		var seen []string
		for _, srv := range nonFailedServersInGroup(t, matchesGroup) {
			seen = append(seen, srv.Name+" "+srv.Status.Phase)
		}
		return len(seen) == 1, strings.Join(seen, " | ")
	})
}

// annexWith creates the group annex, one server like the lobby's without the
// stand-in, whose join permission is spawnery.join.annex in mode, and deletes
// it when the test ends.
func annexWith(t *testing.T, mode spawneryv1alpha1.JoinPermissionMode) {
	t.Helper()
	var lobby spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesLobbyGroup}, &lobby); err != nil {
		t.Fatalf("get ServerGroup %s: %v", matchesLobbyGroup, err)
	}
	g := &spawneryv1alpha1.ServerGroup{}
	g.Namespace, g.Name = testNamespace, annexGroup
	g.Spec = *lobby.Spec.DeepCopy()
	g.Spec.ExtraPlugins = nil
	g.Spec.Scaling = &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 1}
	g.Spec.JoinPermission = &spawneryv1alpha1.JoinPermission{Mode: mode}
	if err := k8s.Create(ctx, g); err != nil {
		t.Fatalf("create ServerGroup %s: %v", annexGroup, err)
	}
	t.Cleanup(func() {
		if err := k8s.Delete(ctx, g); err != nil {
			t.Errorf("delete ServerGroup %s: %v", annexGroup, err)
			return
		}
		eventually(t, serverReplacedWithin, "the servers of "+annexGroup+" gone", func() (bool, string) {
			var seen []string
			for _, srv := range serversInGroup(t, annexGroup) {
				seen = append(seen, srv.Name+" "+srv.Status.Phase)
			}
			return len(seen) == 0, strings.Join(seen, " | ")
		})
	})
}

// annexReady waits for a Ready, registered and open server of annex, and for
// the picture to show its join permission with denyOnly, and returns it.
func annexReady(t *testing.T, caller *corev1.Pod, denyOnly bool) string {
	t.Helper()
	var server string
	eventually(t, serverReplacedWithin, "a Ready, registered and open server of "+annexGroup+" and its rule",
		func() (bool, string) {
			ready := readyServersOf(t, annexGroup)
			if len(ready) != 1 {
				return false, fmt.Sprintf("Ready: %v", ready)
			}
			picture := networkPicture(t, caller)
			listed := serverState(picture, ready[0])
			if listed == nil || !listed.GetRegistered() || listed.GetJoinsClosed() {
				return false, fmt.Sprintf("%s listed as %v", ready[0], listed)
			}
			g := groupState(picture, annexGroup)
			if g.GetJoinPermission() != "spawnery.join."+annexGroup || g.GetJoinPermissionDenyOnly() != denyOnly {
				return false, fmt.Sprintf("%s listed as %v, want its rule with denyOnly %t", annexGroup, g, denyOnly)
			}
			server = ready[0]
			return true, ""
		})
	return server
}

// relaxAnnex sets annex's join permission to DenyOnly, which admits a player
// for whom nothing sets the node, and waits for the picture to show it.
func relaxAnnex(t *testing.T, caller *corev1.Pod) {
	t.Helper()
	var g spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: annexGroup}, &g); err != nil {
		t.Fatalf("get ServerGroup %s: %v", annexGroup, err)
	}
	patch := client.MergeFrom(g.DeepCopy())
	g.Spec.JoinPermission.Mode = spawneryv1alpha1.JoinPermissionDenyOnly
	if err := k8s.Patch(ctx, &g, patch); err != nil {
		t.Fatalf("patch ServerGroup %s's join permission to DenyOnly: %v", annexGroup, err)
	}
	eventually(t, consoleWithin, "the picture to show "+annexGroup+"'s permission as DenyOnly", func() (bool, string) {
		listed := groupState(networkPicture(t, caller), annexGroup)
		return listed.GetJoinPermissionDenyOnly(), fmt.Sprintf("listed as %v", listed)
	})
}

func groupState(picture *agentpb.NetworkState, name string) *agentpb.GroupState {
	for _, g := range picture.GetGroups() {
		if g.GetName() == name {
			return g
		}
	}
	return nil
}

// landedOn waits for the roster to list c on a server and returns it.
func landedOn(t *testing.T, caller *corev1.Pod, c *mcjoin.Client) string {
	t.Helper()
	var on string
	eventually(t, 30*time.Second, c.Username()+" on a server in the roster", func() (bool, string) {
		connected(t, c)
		p := rosterEntry(networkPicture(t, caller), c.Username())
		on = p.GetServer()
		return on != "", "not listed"
	})
	return on
}

// TestMatchesTypedJoinBesideAProxyThatDoesNotConfirm keeps a proxy session
// open whose Hello does not say it confirms moves, as an agent older than the
// field, while a player types /cloud match join: the operator leaves the line
// to the lobby, which tells the player it is seated and on the way, the
// gateway tells it nothing, and the operator logs that it left the line.
func TestMatchesTypedJoinBesideAProxyThatDoesNotConfirm(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	// A session as caller's pod would be displaced by every networkPicture.
	standbyProxyGroup(t, caller, []string{matchesLobbyGroup})
	old := openProxySessionConfirming(t, aProxyPodOf(t, testNamespace, standbyGroup), false)
	t.Cleanup(old.close)
	old.discard()

	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	j := joinClient(t, "unconfirmed")
	inTheLobby(t, caller, j)
	logins := j.Logins()

	seated := "you are seated in " + m.GetName()
	fromTheLobby := seated + ", on the way to " + m.GetServer()
	mark := typedUntilKnown(t, j, "cloud match join "+m.GetName(), "the lobby's line that it is seated",
		func(l mcjoin.Line) bool { return strings.Contains(l.Text, seated) })
	inTheArena(t, caller, m, gateway, j.Username(), j.UUID(), 1)
	waitDimension(t, j, arenaDimension(m), j.Username()+" in "+m.GetName()+"'s arena")
	caughtUp(t, j)
	lines := j.LinesSince(mark)
	if n, lobby := countLines(lines, seated), countLines(lines, fromTheLobby); n != 1 || lobby != 1 {
		t.Fatalf("with a proxy that does not confirm moves, a typed join was answered with %d seated line(s), "+
			"%d of them %q: want only the lobby's, the gateway's line %q being for confirmed moves: %s", n, lobby,
			fromTheLobby, seated, linesText(lines))
	}
	if j.Logins() != logins+1 {
		t.Fatalf("%s logged in %d time(s) since its join, want 1: %s", j.Username(), j.Logins()-logins,
			linesText(lines))
	}

	left := "left a typed join's line to the asking server"
	eventually(t, consoleWithin, "the operator's line that it "+left+" for "+m.GetName(), func() (bool, string) {
		log, _ := operatorLog(t, operatorNamespace)
		for _, l := range strings.Split(log, "\n") {
			if strings.Contains(l, left) && strings.Contains(l, m.GetId()) {
				return true, ""
			}
		}
		return false, fmt.Sprintf("no line holding %q and %s; its lines naming it:\n%s", left, m.GetId(),
			strings.Join(linesContaining(log, m.GetId()), "\n"))
	})
}
