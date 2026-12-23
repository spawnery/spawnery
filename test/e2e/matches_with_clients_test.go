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
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/mcjoin"
	"github.com/spawnery/spawnery/internal/podspec"
)

// These tests run after the six in matches_test.go, which sorts before this
// file: Go runs a package's tests file by file in name order.

const (
	// hack/match-standin gives this name spawnery.cloud.match.manage.
	matchesManager = "matchadmin"
	// And this one spawnery.join.full.duels, set on the player: the full bypass for matchesGroup.
	fullBypasser = "full_bypass"

	holdingDimension = "minecraft:overworld"

	clientJoinWithin = time.Minute
	sightWithin      = 20 * time.Second
	heardWithin      = 15 * time.Second
	// The stand-in steps the player in 3 s after it built the portal, and a
	// nether portal takes 80 ticks for a player in survival.
	portalWithin = 45 * time.Second
	// WayOut.WAIT_MILLIS in agent/paper.
	wayOutBound = 30 * time.Second
	// sprint's maxSeconds in test/e2e/manifests/matches.yaml; it allows one live match.
	sprintGame    = "sprint"
	sprintMaxTime = 30 * time.Second
	// MatchSeats.UNSEEN_MILLIS in agent/paper.
	firstSeatBound = 30 * time.Second
	// The host reports its seats when they change; this covers that report and the picture's push.
	seatReportWithin = 20 * time.Second
	deadFor          = 10 * time.Second
	// Three of the agent's visibility checks: HoldingWorldListener.everySecond
	// hands each player to VisibilityListener.check every 20 ticks.
	apartFor = 3 * time.Second
	// A show the server answers APART waits for the next of those checks.
	togetherWithin = 5 * time.Second
)

// TestMatchesKeepPlayersApart puts two clients in one match and a third in
// another match on the same server and reads what each is shown: tab lists
// and player entities in the arenas and in the holding world, chat, /me, a
// team message to a team that spans both matches, a death message, and where
// the respawn lands.
func TestMatchesKeepPlayersApart(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()

	a1 := joinClient(t, "apart_a1")
	a2 := joinClient(t, "apart_a2")
	b1 := joinClient(t, "apart_b1")
	all := []*mcjoin.Client{a1, a2, b1}
	for _, c := range all {
		inTheLobby(t, caller, c)
	}

	seatFromTheLobby(t, caller, gateway, a1, a)
	seatFromTheLobby(t, caller, gateway, b1, b)
	wantSight(t, "a1 alone in "+a.GetName()+"'s arena", a1, nil, []*mcjoin.Client{b1})
	wantSight(t, "b1 alone in "+b.GetName()+"'s arena", b1, nil, []*mcjoin.Client{a1})
	seatFromTheLobby(t, caller, gateway, a2, a)
	wantSight(t, "a2 placed beside a1", a1, []*mcjoin.Client{a2}, []*mcjoin.Client{b1})
	wantSight(t, "a2 placed beside a1", a2, []*mcjoin.Client{a1}, []*mcjoin.Client{b1})
	wantSight(t, "a2 placed beside a1", b1, nil, []*mcjoin.Client{a1, a2})

	holding := holdingWorldOf(t, host, a1.UUID())
	from := serverLogLen(t, host)
	for _, c := range all {
		command(t, c, "standin to holding")
	}
	for _, c := range all {
		waitDimension(t, c, holdingDimension, c.Username()+" in the holding world")
		placedIn(t, host, from, c, holding)
	}
	for _, c := range all {
		wantSight(t, "all three at the holding world's spawn", c, nil, others(c, all))
	}
	say(t, "a1's chat in the holding world", a1, []*mcjoin.Client{a1, a2}, []*mcjoin.Client{b1})

	from = serverLogLen(t, host)
	command(t, a1, "standin to "+arenaWorld(a))
	command(t, a2, "standin to "+arenaWorld(a))
	command(t, b1, "standin to "+arenaWorld(b))
	waitDimension(t, a1, arenaDimension(a), "a1 back in "+a.GetName()+"'s arena")
	waitDimension(t, a2, arenaDimension(a), "a2 back in "+a.GetName()+"'s arena")
	waitDimension(t, b1, arenaDimension(b), "b1 back in "+b.GetName()+"'s arena")
	placedIn(t, host, from, a1, arenaWorld(a))
	placedIn(t, host, from, a2, arenaWorld(a))
	placedIn(t, host, from, b1, arenaWorld(b))
	wantSight(t, "back in the arenas", a1, []*mcjoin.Client{a2}, []*mcjoin.Client{b1})
	wantSight(t, "back in the arenas", a2, []*mcjoin.Client{a1}, []*mcjoin.Client{b1})
	wantSight(t, "back in the arenas", b1, nil, []*mcjoin.Client{a1, a2})

	say(t, "a1's chat in the arena", a1, []*mcjoin.Client{a1, a2}, []*mcjoin.Client{b1})
	say(t, "b1's chat in the arena", b1, []*mcjoin.Client{b1}, []*mcjoin.Client{a1, a2})

	emote := token("waves")
	marks := markAll(all)
	command(t, a1, "me "+emote)
	wantHeard(t, "a1's /me", containing(emote), marks, []*mcjoin.Client{a1, a2}, []*mcjoin.Client{b1})

	marks = markAll(all)
	command(t, a1, "standin advance")
	wantHeard(t, "a1's advancement", advancementOf(a1), marks, []*mcjoin.Client{a1, a2}, []*mcjoin.Client{b1})

	from = serverLogLen(t, host)
	for _, c := range all {
		command(t, c, "standin team apart")
	}
	t.Cleanup(func() {
		from := serverLogLen(t, host)
		var left []*regexp.Regexp
		for _, c := range all {
			if c.InPlay() && c.Command("standin team") == nil {
				left = append(left, literal("team player="+c.Username()+" team=none"))
			}
		}
		for _, want := range left {
			waitLogInOrder(t, host, from, heardWithin, "the stand-in to take the clients out of team apart",
				[]*regexp.Regexp{want})
		}
	})
	var joined []*regexp.Regexp
	for _, c := range all {
		joined = append(joined, literal("team player="+c.Username()+" team=apart"))
	}
	for _, want := range joined {
		waitLogInOrder(t, host, from, seatedWithin, "the stand-in to put every client in team apart",
			[]*regexp.Regexp{want})
	}
	teamLine := token("team")
	marks = markAll(all)
	command(t, a1, "teammsg "+teamLine)
	wantHeard(t, "a1's team message, with b1 in the same team", containing(teamLine), marks,
		[]*mcjoin.Client{a1, a2}, []*mcjoin.Client{b1})

	from = serverLogLen(t, host)
	marks = markAll(all)
	command(t, a1, "standin die")
	eventually(t, heardWithin, "a1 dead", func() (bool, string) {
		connected(t, a1)
		return a1.Dead(), sightOf(a1)
	})
	wantHeard(t, "a1's death message", deathOf(a1), marks, []*mcjoin.Client{a2}, []*mcjoin.Client{b1})
	if err := a1.Respawn(); err != nil {
		t.Fatalf("a1 asks to respawn: %v", err)
	}
	respawned := waitLogInOrder(t, host, from, seatedWithin, "a1's respawn in "+host+"'s log", []*regexp.Regexp{
		regexp.MustCompile(`respawn player=` + regexp.QuoteMeta(a1.UUID()) + ` reason=DEATH world=(\S+)`),
	})
	if world := respawned[0][1]; world != arenaWorld(a) {
		t.Fatalf("a1 died in %s's arena %s and respawned in %s: a death in a match's world respawns "+
			"there when the respawn would leave the match", a.GetName(), arenaWorld(a), world)
	}
	eventually(t, heardWithin, "a1 alive again", func() (bool, string) {
		connected(t, a1)
		health, known := a1.Health()
		return known && health > 0, sightOf(a1)
	})
	caughtUp(t, a1)
	if a1.Dimension() != arenaDimension(a) {
		t.Fatalf("after its respawn a1 is shown %s, want %s: %s", a1.Dimension(), arenaDimension(a), sightOf(a1))
	}
	wantSight(t, "a1 respawned", a2, []*mcjoin.Client{a1}, []*mcjoin.Client{b1})
}

// TestMatchesSwitchAsPlayersSeeIt switches a client between two matches of one
// server and reads what the clients are shown, first with the switched client
// left in the holding world by the stand-in and then in its new arena; then
// switches a dead client, who must not move before it respawns; then switches
// a client that disconnects at once and is sent back while its seat waits;
// then seats a dead client in a match that ends before it respawns, which
// leaves it without a seat and sends it on.
func TestMatchesSwitchAsPlayersSeeIt(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()

	stay := joinClient(t, "switch_stay")
	mover := joinClient(t, "switch_mover")
	other := joinClient(t, "switch_other")
	for _, c := range []*mcjoin.Client{stay, mover, other} {
		inTheLobby(t, caller, c)
	}
	seatFromTheLobby(t, caller, gateway, stay, a)
	seatFromTheLobby(t, caller, gateway, mover, a)
	seatFromTheLobby(t, caller, gateway, other, b)
	wantSight(t, "before the switch", stay, []*mcjoin.Client{mover}, []*mcjoin.Client{other})
	wantSight(t, "before the switch", mover, []*mcjoin.Client{stay}, []*mcjoin.Client{other})

	logins := mover.Logins()
	from := serverLogLen(t, host)
	command(t, mover, "standin linger")
	waitLogInOrder(t, host, from, heardWithin, "the stand-in to mark mover as lingering", []*regexp.Regexp{
		literal("linger player=" + mover.UUID()),
	})
	switchTo(t, caller, mover, b)
	waitLogInOrder(t, host, from, seatedWithin, "mover's switch from "+a.GetName()+" to "+b.GetName(),
		append(switchLines(mover.UUID(), a, b), literal(fmt.Sprintf("lingering match=%s player=%s",
			b.GetId(), mover.UUID()))))
	waitDimension(t, mover, holdingDimension, "mover in the holding world, switched and not yet placed")
	placedIn(t, host, from, mover, holdingWorldOf(t, host, mover.UUID()))
	if mover.Logins() != logins {
		t.Fatalf("mover logged in %d time(s) during the switch: a switch between two matches of one server "+
			"keeps the connection", mover.Logins()-logins)
	}
	wantSight(t, "mover seated in "+b.GetName()+" and still in the holding world", mover, nil,
		[]*mcjoin.Client{stay, other})
	wantSight(t, "mover seated in "+b.GetName()+" and still in the holding world", stay, nil,
		[]*mcjoin.Client{mover, other})
	wantSight(t, "mover seated in "+b.GetName()+" and still in the holding world", other, nil,
		[]*mcjoin.Client{stay, mover})
	standInTo(t, host, mover, arenaWorld(b), true)
	waitDimension(t, mover, arenaDimension(b), "mover in "+b.GetName()+"'s arena after the switch")
	wantSight(t, "after mover's switch", stay, nil, []*mcjoin.Client{mover, other})
	wantSight(t, "after mover's switch", mover, []*mcjoin.Client{other}, []*mcjoin.Client{stay})
	wantSight(t, "after mover's switch", other, []*mcjoin.Client{mover}, []*mcjoin.Client{stay})

	command(t, mover, "standin die")
	eventually(t, heardWithin, "mover dead", func() (bool, string) {
		connected(t, mover)
		return mover.Dead(), sightOf(mover)
	})
	from = serverLogLen(t, host)
	switchTo(t, caller, mover, a)
	waitSeated(t, caller, a, mover.UUID(), "the picture to seat the dead mover in "+a.GetName())
	early := []string{
		fmt.Sprintf("heard quit player=%s", mover.UUID()),
		fmt.Sprintf("onLeave match=%s player=%s", b.GetId(), mover.UUID()),
		fmt.Sprintf("onJoin match=%s player=%s", a.GetId(), mover.UUID()),
	}
	for until := time.Now().Add(deadFor); time.Now().Before(until); time.Sleep(time.Second) {
		connected(t, mover)
		if !mover.Dead() {
			t.Fatalf("mover left the death screen without asking: %s", sightOf(mover))
		}
		since := serverLogSince(t, host, from)
		for _, line := range early {
			if strings.Contains(since, line) {
				t.Fatalf("%s logged %q while mover was dead: a dead player is switched after the respawn; "+
					"its lines naming mover since the seat:\n%s", host, line, linesNaming(since, mover))
			}
		}
	}
	if err := mover.Respawn(); err != nil {
		t.Fatalf("mover asks to respawn: %v", err)
	}
	afterDeath := []*regexp.Regexp{regexp.MustCompile(`respawn player=` + regexp.QuoteMeta(mover.UUID()) +
		` reason=DEATH world=\S+`)}
	afterDeath = append(afterDeath, switchLines(mover.UUID(), b, a)...)
	afterDeath = append(afterDeath, literal(fmt.Sprintf("teleported player=%s to=%s ok=true", mover.UUID(),
		arenaWorld(a))))
	waitLogInOrder(t, host, from, seatedWithin, "mover's respawn and then its switch back to "+a.GetName(),
		afterDeath)
	waitDimension(t, mover, arenaDimension(a), "mover in "+a.GetName()+"'s arena after the respawn")
	wantSight(t, "after the switch at the respawn", stay, []*mcjoin.Client{mover}, []*mcjoin.Client{other})
	wantSight(t, "after the switch at the respawn", mover, []*mcjoin.Client{stay}, []*mcjoin.Client{other})

	from = serverLogLen(t, host)
	uuid := other.UUID()
	switchTo(t, caller, other, a)
	other.Close()
	quit := time.Now()
	waitLogInOrder(t, host, from, seatedWithin, "other's quit after the connect to "+a.GetName(),
		[]*regexp.Regexp{literal("heard quit player=" + uuid)})
	eventually(t, seatedWithin, "the roster to drop "+other.Username()+" after its disconnect", func() (bool, string) {
		if p := rosterEntry(networkPicture(t, caller), other.Username()); p != nil {
			return false, "still on " + p.GetServer()
		}
		return true, ""
	})
	again := joinClient(t, other.Username())
	inTheLobby(t, caller, again)
	if again.UUID() != uuid {
		t.Fatalf("%s came back as %s, not %s: an offline-mode name keeps its UUID", other.Username(), again.UUID(), uuid)
	}
	// A connect by match for a player whose seat waits renews the seat, so this
	// is the last moment at which the seat can lapse.
	if listed := matchByID(networkPicture(t, caller), a.GetId()); listed == nil ||
		!slices.Contains(listed.GetPlayers(), uuid) {
		t.Fatalf("%s's seat in %s is gone %s after the quit, before the connect that sends it back (listed: "+
			"%v); skyduel's rejoinSeconds is %s", other.Username(), a.GetName(),
			time.Since(quit).Round(100*time.Millisecond), listed, matchesRejoin)
	}
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Match{Match: a.GetId()},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != a.GetId() || got.GetTarget() != host {
		t.Fatalf("connect(%s, match %s) from the lobby was answered %v, want ordered into it on %s",
			other.Username(), a.GetId(), resp, host)
	}
	waitLogInOrder(t, host, from, seatedWithin, "other's real join into "+a.GetName()+" after it came back",
		[]*regexp.Regexp{
			literal("heard quit player=" + uuid),
			literal(fmt.Sprintf("onJoin match=%s player=%s", a.GetId(), uuid)),
			literal(fmt.Sprintf("heard join player=%s match=%s", uuid, a.GetId())),
			regexp.MustCompile(regexp.QuoteMeta(other.Username()) + `\[[^\]]*\] logged in with entity id`),
			literal(fmt.Sprintf("teleported player=%s to=%s ok=true", uuid, arenaWorld(a))),
		})
	quits := strings.Count(serverLogSince(t, host, from), "heard quit player="+uuid)
	t.Logf("%s heard %d quit(s) of %s: 2 when the switch reached the quit replay before the disconnect, "+
		"1 when the disconnect came first", host, quits, other.Username())
	waitDimension(t, again, arenaDimension(a), other.Username()+" in "+a.GetName()+"'s arena after its return")
	wantSight(t, "after the return", again, []*mcjoin.Client{stay, mover}, nil)

	command(t, mover, "standin die")
	eventually(t, heardWithin, "mover dead again", func() (bool, string) {
		connected(t, mover)
		return mover.Dead(), sightOf(mover)
	})
	from = serverLogLen(t, host)
	logins = mover.Logins()
	switchTo(t, caller, mover, b)
	waitSeated(t, caller, b, mover.UUID(), "the picture to seat the dead mover in "+b.GetName())
	endMatch(t, caller, b.GetId())
	waitLogInOrder(t, host, from, seatedWithin, b.GetName()+"'s end while mover is dead",
		[]*regexp.Regexp{literal("onEnd match=" + b.GetId())})
	if !mover.Dead() {
		t.Fatalf("mover left the death screen without asking: %s", sightOf(mover))
	}
	if err := mover.Respawn(); err != nil {
		t.Fatalf("mover asks to respawn: %v", err)
	}
	leave := fmt.Sprintf("onLeave match=%s player=%s", a.GetId(), mover.UUID())
	out := waitLogInOrder(t, host, from, seatedWithin, "mover's respawn, its onLeave and its kick",
		[]*regexp.Regexp{
			regexp.MustCompile(`respawn player=` + regexp.QuoteMeta(mover.UUID()) + ` reason=DEATH world=(\S+)`),
			literal(leave),
			literal("kicked '" + mover.Username() + "' for the proxy to move on"),
		})
	since := serverLogSince(t, host, from)
	holding := holdingWorldOf(t, host, mover.UUID())
	afterRespawn := since[strings.Index(since, out[0][0]):]
	toHolding := regexp.MustCompile(`changed world player=` + regexp.QuoteMeta(mover.UUID()) + ` from=\S+ to=` +
		regexp.QuoteMeta(holding) + `\b`)
	if out[0][1] != holding && !toHolding.MatchString(afterRespawn) {
		t.Fatalf("mover respawned in %s and never reached the holding world %s before its kick; its lines:\n%s",
			out[0][1], holding, linesNaming(since, mover))
	}
	t.Logf("with %s ended, the dead mover respawned in %s and then reached %s", b.GetName(), out[0][1], holding)
	for _, replay := range []string{"heard quit player=" + mover.UUID(), "heard join player=" + mover.UUID()} {
		if strings.Contains(since[:strings.Index(since, leave)], replay) {
			t.Fatalf("%s logged %q before %s's onLeave, with %s already ended: a switch into a match torn "+
				"down before it begins replays nothing; its lines naming mover:\n%s", host, replay,
				a.GetName(), b.GetName(), linesNaming(since, mover))
		}
	}
	if joined := fmt.Sprintf("onJoin match=%s player=%s", b.GetId(), mover.UUID()); strings.Contains(since, joined) {
		t.Fatalf("%s logged %q after %s had ended", host, joined, b.GetName())
	}
	eventually(t, seatedWithin, "mover sent on to a "+matchesLobbyGroup+" server", func() (bool, string) {
		connected(t, mover)
		p := rosterEntry(networkPicture(t, caller), mover.Username())
		if p == nil || p.GetServer() == "" || mover.Logins() == logins {
			return false, sightOf(mover)
		}
		return groupOfServer(t, p.GetServer()) == matchesLobbyGroup, "on " + p.GetServer()
	})
}

// holdingWorldOf reads the holding world's name from the stand-in's line for
// the player's arrival.
func holdingWorldOf(t *testing.T, server, uuid string) string {
	t.Helper()
	found := regexp.MustCompile(`landed match=\S+ player=` + regexp.QuoteMeta(uuid) + ` world=\S+ block=\S+ holding=(\S+)`).
		FindStringSubmatch(serverLogOrFail(t, server))
	if found == nil {
		t.Fatalf("%s's log has no landed line for %s", server, uuid)
	}
	return found[1]
}

// TestMatchesJoinAndSendFromAClient types /cloud match join and send as
// players in the lobby: a join seats and moves its sender, whom the proxy then
// tells once where they are seated, one typed again at once seats and moves
// nobody a second time, a send without the manage node moves nobody, and the
// manager's send moves another player.
func TestMatchesJoinAndSendFromAClient(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)

	joiner := joinClient(t, "cloud_joiner")
	sent := joinClient(t, "cloud_sent")
	admin := joinClient(t, matchesManager)
	for _, c := range []*mcjoin.Client{joiner, sent, admin} {
		inTheLobby(t, caller, c)
	}

	mark := joiner.Mark()
	logins := joiner.Logins()
	command(t, joiner, "cloud match join "+matchesGame)
	command(t, joiner, "cloud match join "+matchesGame)
	seated := "you are seated in " + m.GetName()
	inTheArena(t, caller, m, gateway, joiner.Username(), joiner.UUID(), 1)
	waitDimension(t, joiner, arenaDimension(m), "joiner in "+m.GetName()+"'s arena")
	if joiner.Logins() != logins+1 {
		t.Fatalf("joiner logged in %d time(s) since its joins, want 1: %s", joiner.Logins()-logins,
			linesText(joiner.LinesSince(mark)))
	}
	eventually(t, heardWithin, "the proxy's line once the joiner has arrived", func() (bool, string) {
		connected(t, joiner)
		return joiner.HeardSince(mark, seated), "lines since the first join: " + linesText(joiner.LinesSince(mark))
	})
	if n := countLines(joiner.LinesSince(mark), seated); n != 1 {
		t.Fatalf("joiner was told %d times that it is seated, want once, by the proxy: the lobby leaves the line "+
			"to it and the second join sends nothing; %s", n, linesText(joiner.LinesSince(mark)))
	}
	// Not required: Velocity forwards a command within its command-rate-limit
	// ahead of the one before, and the refusal can lose to the other's move.
	t.Logf("the lobby's wait line for the second join was heard: %v",
		joiner.HeardSince(mark, "wait a moment before joining again"))

	mark = sent.Mark()
	logins = sent.Logins()
	command(t, sent, "cloud match send "+m.GetName()+" "+sent.Username())
	// Brigadier's answer to a branch whose requires fails, as the server words it.
	refused := linePredicate{"the server's unknown-command answer", func(l mcjoin.Line) bool {
		return strings.Contains(l.Text, "command.unknown") || strings.Contains(l.Text, "Unknown or incomplete command")
	}}
	eventually(t, heardWithin, "the lobby's refusal of a send typed by "+sent.Username(), func() (bool, string) {
		connected(t, sent)
		return slices.ContainsFunc(sent.LinesSince(mark), refused.match),
			"lines since the send: " + linesText(sent.LinesSince(mark))
	})
	if sent.Logins() != logins || sent.HeardSince(mark, "is seated in") {
		t.Fatalf("a send typed by %s, who holds only the join node, seated or moved it: %s",
			sent.Username(), linesText(sent.LinesSince(mark)))
	}
	picture := networkPicture(t, caller)
	if listed := matchByID(picture, m.GetId()); listed == nil || slices.Contains(listed.GetPlayers(), sent.UUID()) {
		t.Fatalf("after the refused send %s lists %v, want it listed without %s", m.GetName(), listed, sent.Username())
	}
	if p := rosterEntry(picture, sent.Username()); p == nil || groupOfServer(t, p.GetServer()) != matchesLobbyGroup {
		t.Fatalf("after the refused send the roster lists %s as %v, want it on a %s server", sent.Username(), p,
			matchesLobbyGroup)
	}

	mark = admin.Mark()
	line := "cloud match send " + m.GetName() + " " + sent.Username()
	command(t, admin, line)
	typed := time.Now()
	told := sent.Username() + " is seated in " + m.GetName() + ", on the way to " + m.GetServer()
	eventually(t, 30*time.Second, "the answer to "+matchesManager+"'s "+line, func() (bool, string) {
		connected(t, admin)
		if admin.HeardSince(mark, told) {
			return true, ""
		}
		if admin.HeardSince(mark, ", already on ") {
			t.Fatalf("%s's send was answered that %s is already on %s, which it was not: %s", matchesManager,
				sent.Username(), m.GetServer(), linesText(admin.LinesSince(mark)))
		}
		// The lobby's agent names matches from its own picture, which follows the operator by a moment.
		if admin.HeardSince(mark, "no match named") && time.Since(typed) > 2*time.Second {
			mark = admin.Mark()
			command(t, admin, line)
			typed = time.Now()
		}
		return false, "lines since the send: " + linesText(admin.LinesSince(mark))
	})
	inTheArena(t, caller, m, gateway, sent.Username(), sent.UUID(), 1)
	waitDimension(t, sent, arenaDimension(m), "the sent client in "+m.GetName()+"'s arena")
}

// TestMatchesFullMatchLetsInTheBypass fills a match to its maxPlayers, then
// has two more players type /cloud match join for it in the lobby, whose
// agent sends the connect: the one without spawnery.join.full.<group> is
// refused, and the one the stand-in gives it lands in the match's arena while
// the match still lists only its seats.
func TestMatchesFullMatchLetsInTheBypass(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	maxPlayers := int(matchByID(networkPicture(t, caller), m.GetId()).GetMaxPlayers())
	if maxPlayers < 1 {
		t.Fatalf("the picture lists %s with maxPlayers %d", m.GetName(), maxPlayers)
	}

	var fillers []*mcjoin.Client
	for i := range maxPlayers {
		fillers = append(fillers, joinClient(t, fmt.Sprintf("full_seat%d", i+1)))
	}
	refused := joinClient(t, "full_refused")
	bypass := joinClient(t, fullBypasser)
	for _, c := range append(slices.Clone(fillers), refused, bypass) {
		inTheLobby(t, caller, c)
	}
	var seats []string
	for _, c := range fillers {
		seatFromTheLobby(t, caller, gateway, c, m)
		seats = append(seats, c.UUID())
	}
	slices.Sort(seats)
	if listed := matchByID(networkPicture(t, caller), m.GetId()); !slices.Equal(listed.GetPlayers(), seats) {
		t.Fatalf("with %d clients seated %s lists %v, want %v", maxPlayers, m.GetName(), listed.GetPlayers(), seats)
	}

	mark := refused.Mark()
	logins := refused.Logins()
	command(t, refused, "cloud match join "+m.GetName())
	eventually(t, heardWithin, "the lobby's refusal of "+refused.Username()+"'s join into the full "+m.GetName(),
		func() (bool, string) {
			connected(t, refused)
			return refused.HeardSince(mark, "that match has no free seat"),
				"lines since the join: " + linesText(refused.LinesSince(mark))
		})
	if refused.Logins() != logins {
		t.Fatalf("%s, refused, logged in %d time(s) since its join: %s", refused.Username(),
			refused.Logins()-logins, linesText(refused.LinesSince(mark)))
	}
	if p := rosterEntry(networkPicture(t, caller), refused.Username()); p == nil ||
		groupOfServer(t, p.GetServer()) != matchesLobbyGroup {
		t.Fatalf("after the refused join the roster lists %s as %v, want it on a %s server", refused.Username(), p,
			matchesLobbyGroup)
	}

	mark = bypass.Mark()
	logins = bypass.Logins()
	command(t, bypass, "cloud match join "+m.GetName())
	beyondTheSeats(t, caller, m, gateway, bypass, seats)
	waitDimension(t, bypass, arenaDimension(m), bypass.Username()+" in "+m.GetName()+"'s arena")
	if bypass.Logins() != logins+1 {
		t.Fatalf("%s logged in %d time(s) since its join, want 1: %s", bypass.Username(), bypass.Logins()-logins,
			linesText(bypass.LinesSince(mark)))
	}
	seated := "you are seated in " + m.GetName()
	eventually(t, heardWithin, "the proxy's line once "+bypass.Username()+" has arrived", func() (bool, string) {
		connected(t, bypass)
		return bypass.HeardSince(mark, seated), "lines since the join: " + linesText(bypass.LinesSince(mark))
	})
	if listed := matchByID(networkPicture(t, caller), m.GetId()); !slices.Equal(listed.GetPlayers(), seats) {
		t.Fatalf("with %s in its arena %s lists %v, want only its %d seats %v", bypass.Username(), m.GetName(),
			listed.GetPlayers(), maxPlayers, seats)
	}
}

// beyondTheSeats waits for c on m's server, connected there by the proxy and
// moved into m's arena by the stand-in, while m lists exactly seats.
func beyondTheSeats(t *testing.T, caller *corev1.Pod, m *agentpb.MatchState, gateway string, c *mcjoin.Client,
	seats []string) {
	t.Helper()
	moved := fmt.Sprintf("teleported player=%s to=%s ok=true", c.UUID(), arenaWorld(m))
	eventually(t, seatedWithin, c.Username()+" in "+m.GetName()+"'s arena beyond its seats", func() (bool, string) {
		connected(t, c)
		picture := networkPicture(t, caller)
		listed := matchByID(picture, m.GetId())
		if listed == nil {
			t.Fatalf("%s left the picture", m.GetName())
		}
		if !slices.Equal(listed.GetPlayers(), seats) {
			t.Fatalf("%s lists the seats %v, want %v: a player let in by the full bypass takes none",
				m.GetName(), listed.GetPlayers(), seats)
		}
		var on string
		if p := rosterEntry(picture, c.Username()); p != nil {
			on = p.GetServer()
		}
		via := lastServerConnection(testNamespace, gateway, c.Username())
		teleports := 0
		if log, err := serverLog(t, m.GetServer()); err == nil {
			teleports = strings.Count(log, moved)
		}
		return on == m.GetServer() && via == m.GetServer() && teleports >= 1,
			fmt.Sprintf("roster: on %q; the proxy last connected them to %q; moved into the arena %d time(s)",
				on, via, teleports)
	})
}

// TestMatchesWayOutWithNowhereToGo closes the lobby's door, the one place the
// proxies fall back to, and ends a match with a player in its arena: the
// player is taken to the holding world, the arena is unloaded, and the player
// is disconnected at the 30-second bound and not before.
func TestMatchesWayOutWithNowhereToGo(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	lobbies := readyServersOf(t, matchesLobbyGroup)
	if len(lobbies) != 1 {
		t.Fatalf("group %s has the Ready servers %v, want exactly one, whose door this test closes",
			matchesLobbyGroup, lobbies)
	}
	lobby := lobbies[0]

	w := joinClient(t, "wayout")
	inTheLobby(t, caller, w)

	t.Cleanup(func() { setDoor(t, caller, lobby, true) })
	setDoor(t, caller, lobby, false)

	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	host := m.GetServer()
	seatFromTheLobby(t, caller, gateway, w, m)

	logins := w.Logins()
	from := serverLogLen(t, host)
	ended := time.Now()
	endMatch(t, caller, m.GetId())
	waitLogInOrder(t, host, from, seatedWithin, "the stand-in's onEnd with wayout still in the arena",
		[]*regexp.Regexp{literal(fmt.Sprintf("onEnd where match=%s player=%s world=%s",
			m.GetId(), w.UUID(), arenaWorld(m)))})
	waitDimension(t, w, holdingDimension, "wayout taken out of the ended match's arena")
	unloaded := literal("unloaded world=" + arenaWorld(m) + " loaded=false")
	eventually(t, tornDownWithin, arenaWorld(m)+" unloaded and its folder gone while wayout is on "+host,
		func() (bool, string) {
			if w.Logins() != logins {
				t.Fatalf("wayout went to another server after the end, with %s's door closed: %s", lobby, sightOf(w))
			}
			folders := listDirs(t, host, matchWorldsDir)[0]
			seen := unloaded.MatchString(serverLogSince(t, host, from))
			return seen && !slices.Contains(folders, arenaWorld(m)),
				fmt.Sprintf("the stand-in saw the unload: %t; %s holds %v", seen, matchWorldsDir, folders)
		})

	limit := time.NewTimer(time.Until(ended.Add(wayOutBound + 15*time.Second)))
	defer limit.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
wait:
	for {
		select {
		case <-w.Done():
			break wait
		case <-limit.C:
			t.Fatalf("wayout is still connected %s after the end of %s: a player without a seat is kicked at "+
				"%s at the latest; %s", time.Since(ended).Round(time.Second), m.GetName(), wayOutBound, sightOf(w))
		case <-tick.C:
			if w.Logins() != logins {
				t.Fatalf("wayout went to another server after the end, with %s's door closed: %s", lobby, sightOf(w))
			}
		}
	}
	gone := time.Since(ended)
	if gone < wayOutBound-time.Second {
		t.Fatalf("wayout was disconnected %s after the end of %s (%v), before the 30-second bound, with "+
			"nowhere to go; %s's log since the end:\n%s", gone.Round(100*time.Millisecond), m.GetName(), w.Err(),
			host, linesNaming(serverLogSince(t, host, from), w))
	}
	err := w.Err()
	if reason := fmt.Sprint(err); err == nil ||
		!strings.Contains(reason, "match has ended") && !strings.Contains(reason, "spawnery.match.ended") {
		t.Fatalf("wayout was disconnected with %v, want the reason \"Your match has ended.\"", err)
	}
	if kicked := "kicked '" + w.Username() + "' for the proxy to move on"; !strings.Contains(
		serverLogSince(t, host, from), kicked) {
		t.Fatalf("%s never logged %q; its lines since the end naming wayout:\n%s", host, kicked,
			linesNaming(serverLogSince(t, host, from), w))
	}
	t.Logf("wayout was disconnected %s after the end of %s", gone.Round(100*time.Millisecond), m.GetName())
}

// TestMatchesTeleportGuard sends a player of one match into another match's
// arena while that match runs, which goes through, and again once it has
// ended while the stand-in keeps its world loaded by refusing the unload,
// which the agent cancels. Once the stand-in lets go, the world is unloaded.
func TestMatchesTeleportGuard(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()

	p := joinClient(t, "guarded")
	inTheLobby(t, caller, p)
	seatFromTheLobby(t, caller, gateway, p, b)

	standInTo(t, host, p, arenaWorld(a), true)
	waitDimension(t, p, arenaDimension(a), "guarded in "+a.GetName()+"'s arena while it runs")
	standInTo(t, host, p, arenaWorld(b), true)
	waitDimension(t, p, arenaDimension(b), "guarded back in "+b.GetName()+"'s arena")

	from := serverLogLen(t, host)
	t.Cleanup(func() { serverConsoleIn(t, host, "standin release "+a.GetId()) })
	serverConsoleIn(t, host, "standin hold "+a.GetId())
	waitLogInOrder(t, host, from, consoleWithin, "the stand-in holding the unloads of "+a.GetName(),
		[]*regexp.Regexp{literal("holding unloads match=" + a.GetId())})
	endMatch(t, caller, a.GetId())
	waitLogInOrder(t, host, from, seatedWithin, "an unload of "+arenaWorld(a)+" asked and refused", []*regexp.Regexp{
		literal("onEnd match=" + a.GetId()),
		literal("refused unload world=" + arenaWorld(a)),
	})

	standInTo(t, host, p, arenaWorld(a), false)
	caughtUp(t, p)
	if p.Dimension() != arenaDimension(b) {
		t.Fatalf("after the refused teleport guarded is shown %s, want %s: %s", p.Dimension(), arenaDimension(b),
			sightOf(p))
	}

	from = serverLogLen(t, host)
	serverConsoleIn(t, host, "standin release "+a.GetId())
	unloaded := literal("unloaded world=" + arenaWorld(a) + " loaded=false")
	// Past 30 s of refusals the agent asks again every 30 s only.
	eventually(t, 2*tornDownWithin, arenaWorld(a)+" unloaded and its folder gone once the stand-in let go",
		func() (bool, string) {
			folders := listDirs(t, host, matchWorldsDir)[0]
			seen := unloaded.MatchString(serverLogSince(t, host, from))
			return seen && !slices.Contains(folders, arenaWorld(a)),
				fmt.Sprintf("the stand-in saw the unload: %t; %s holds %v", seen, matchWorldsDir, folders)
		})
}

// TestMatchesPortalsStayInTheMatch starts a match whose attributes ask the
// stand-in for a nether and an end beside the arena, and walks a client
// through portals the stand-in builds at its feet: into the match's nether
// and back, into the match's end, and out through the end's exit.
func TestMatchesPortalsStayInTheMatch(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	m := startMatchWith(t, caller, map[string]string{"worlds": "nether,end"})
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	host := m.GetServer()
	nether := m.GetId() + "_" + standInArena + "_nether"
	end := m.GetId() + "_" + standInArena + "_the_end"
	standInLine(t, host, literal("sibling world="+nether+" environment=NETHER owner="+m.GetId()))
	standInLine(t, host, literal("sibling world="+end+" environment=THE_END owner="+m.GetId()))

	p := joinClient(t, "portals")
	inTheLobby(t, caller, p)
	seatFromTheLobby(t, caller, gateway, p, m)

	throughPortal(t, host, p, "nether", nether, "a nether portal in the arena")
	throughPortal(t, host, p, "nether", arenaWorld(m), "a nether portal in the match's nether")
	throughPortal(t, host, p, "end", end, "an end portal in the arena")
	from := serverLogLen(t, host)
	throughPortal(t, host, p, "end", arenaWorld(m), "an end portal in the match's end")
	waitLogInOrder(t, host, from, consoleWithin, "the respawn that leaving the end is", []*regexp.Regexp{
		literal(fmt.Sprintf("respawn player=%s reason=END_PORTAL world=%s", p.UUID(), arenaWorld(m))),
	})
}

// TestMatchesHideAcrossRegionsOnCanvas stands two clients of one match at the
// same x and z, one in the arena and one in the match's nether, which Canvas
// ticks on two regions, and has the one in the arena leave for the holding
// world and come back. On Canvas the agent shows two players to each other
// only while they stand in one world, so neither may be shown the other, as a
// player entity or in the tab list, while they stand apart, and each must be
// shown the other within togetherWithin once they share a world again. Then
// the two swap roles. What each was shown is logged either way.
func TestMatchesHideAcrossRegionsOnCanvas(t *testing.T) {
	if !onCanvas() {
		t.Skipf("%s is %q: only Canvas hides two players of one match from each other while they stand in "+
			"different worlds; Paper and Purpur keep a match-mate in another world in the tab list",
			matchesServerEnv, matchesServer)
	}
	caller, gateway := matchesWithClients(t)
	m := startMatchWith(t, caller, map[string]string{"worlds": "nether"})
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	host := m.GetServer()
	nether := m.GetId() + "_" + standInArena + "_nether"
	standInLine(t, host, literal("sibling world="+nether+" environment=NETHER owner="+m.GetId()))

	a := joinClient(t, "regions_a")
	b := joinClient(t, "regions_b")
	for _, c := range []*mcjoin.Client{a, b} {
		inTheLobby(t, caller, c)
		seatFromTheLobby(t, caller, gateway, c, m)
	}
	wantSight(t, "both in "+m.GetName()+"'s arena", a, []*mcjoin.Client{b}, nil)
	wantSight(t, "both in "+m.GetName()+"'s arena", b, []*mcjoin.Client{a}, nil)

	acrossRegions(t, host, m, nether, a, b)
	acrossRegions(t, host, m, nether, b, a)
}

// acrossRegions sends stayer into the nether and waits for each to drop the
// other from the tab list. It then sends mover out to the holding world and
// back into the arena at stayer's x and z, sampling both clients until
// apartFor after mover's return: in any sample, either shown the other as a
// player entity or listing them is a failure. Then it brings stayer back into
// the arena and wants each shown the other within togetherWithin.
func acrossRegions(t *testing.T, host string, m *agentpb.MatchState, nether string, mover, stayer *mcjoin.Client) {
	t.Helper()
	round := mover.Username() + " out and back while " + stayer.Username() + " waits in the nether"
	stayerAt := standInTo(t, host, stayer, nether, true)
	waitDimension(t, stayer, "minecraft:"+nether, stayer.Username()+" in "+nether)
	caughtUp(t, mover)
	caughtUp(t, stayer)
	t.Logf("%s: %s left the arena: %s | %s", round, stayer.Username(), sightOf(mover), sightOf(stayer))
	for _, pair := range [][2]*mcjoin.Client{{mover, stayer}, {stayer, mover}} {
		if slices.Contains(pair[0].PlayersShown(), pair[1].UUID()) {
			t.Errorf("%s: %s is still shown %s as a player after %s left the arena",
				round, pair[0].Username(), pair[1].Username(), stayer.Username())
		}
	}
	tabUntil(t, round+": each dropped from the other's tab list, the two in different worlds", mover, stayer, false)

	// From here until stayer leaves the nether, which mover never enters, the two never share a world.
	stop := watchApart(t, mover, stayer)
	from := serverLogLen(t, host)
	command(t, mover, "standin to holding")
	waitDimension(t, mover, holdingDimension, mover.Username()+" in the holding world")
	placedIn(t, host, from, mover, holdingWorldOf(t, host, mover.UUID()))
	moverAt := standInTo(t, host, mover, arenaWorld(m), true)
	waitDimension(t, mover, arenaDimension(m), mover.Username()+" back in the arena")
	time.Sleep(apartFor)
	caughtUp(t, mover)
	caughtUp(t, stayer)
	sightings, samples := stop()
	t.Logf("%s: %s stood at %s, %s at %s; %s after mover's return: %s | %s", round, stayer.Username(), stayerAt,
		mover.Username(), moverAt, apartFor, sightOf(mover), sightOf(stayer))
	if !sameColumn(stayerAt, moverAt) {
		t.Fatalf("%s: %s stood at %s and %s at %s, want one x and z, where each would be in the other's range "+
			"in a world they shared", round, stayer.Username(), stayerAt, mover.Username(), moverAt)
	}
	if len(sightings) > 0 {
		t.Errorf("%s: in %d samples, a client was shown a player of its match standing in another world: %s",
			round, samples, strings.Join(sightings, "; "))
	} else {
		t.Logf("%s: neither shown nor listed the other in %d samples", round, samples)
	}

	standInTo(t, host, stayer, arenaWorld(m), true)
	waitDimension(t, stayer, arenaDimension(m), stayer.Username()+" back in the arena")
	together(t, round+": both back in the arena", mover, stayer)
}

// watchApart samples every 20 ms whether either client is shown the other as
// a player entity or lists them in the tab list, for a stretch in which the
// two never share a world. The function it returns stops the sampling and
// gives, per viewer and kind, the first and the last sighting and their
// count, with the number of samples taken; the sampling also stops when the
// test ends.
func watchApart(t *testing.T, a, b *mcjoin.Client) func() ([]string, int) {
	type sighting struct {
		first, last string
		count       int
	}
	stop := make(chan struct{})
	halt := sync.OnceFunc(func() { close(stop) })
	t.Cleanup(halt)
	done := make(chan struct{})
	seen := map[string]*sighting{}
	samples := 0
	go func() {
		defer close(done)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			samples++
			for _, pair := range [][2]*mcjoin.Client{{a, b}, {b, a}} {
				viewer, other := pair[0], pair[1]
				_, listed := viewer.TabList()[other.UUID()]
				for key, saw := range map[string]bool{
					viewer.Username() + " shown " + other.Username() + " as a player": slices.Contains(
						viewer.PlayersShown(), other.UUID()),
					viewer.Username() + " lists " + other.Username() + " in the tab list": listed,
				} {
					if !saw {
						continue
					}
					at := fmt.Sprintf("%s (%s in %s, %s in %s)", time.Now().Format("15:04:05.000"),
						viewer.Username(), viewer.Dimension(), other.Username(), other.Dimension())
					if s := seen[key]; s != nil {
						s.last, s.count = at, s.count+1
					} else {
						seen[key] = &sighting{first: at, last: at, count: 1}
					}
				}
			}
		}
	}()
	return func() ([]string, int) {
		halt()
		<-done
		var out []string
		for key, s := range seen {
			out = append(out, fmt.Sprintf("%s in %d sample(s), first at %s, last at %s", key, s.count, s.first, s.last))
		}
		slices.Sort(out)
		return out, samples
	}
}

// tabUntil waits until a and b each list the other in their tab lists, or
// each does not.
func tabUntil(t *testing.T, what string, a, b *mcjoin.Client, listed bool) {
	t.Helper()
	eventually(t, sightWithin, what, func() (bool, string) {
		connected(t, a)
		connected(t, b)
		_, aLists := a.TabList()[b.UUID()]
		_, bLists := b.TabList()[a.UUID()]
		return aLists == listed && bLists == listed, sightOf(a) + " | " + sightOf(b)
	})
}

// together waits up to togetherWithin for a and b, standing in one world, to
// be shown each other in the tab list and as an entity, and fails the test
// without stopping it when one stays unseen.
func together(t *testing.T, what string, a, b *mcjoin.Client) {
	t.Helper()
	shows := func(viewer, other *mcjoin.Client) bool {
		_, listed := viewer.TabList()[other.UUID()]
		return listed && slices.Contains(viewer.PlayersShown(), other.UUID())
	}
	start := time.Now()
	for until := start.Add(togetherWithin); ; time.Sleep(100 * time.Millisecond) {
		connected(t, a)
		connected(t, b)
		if shows(a, b) && shows(b, a) {
			t.Logf("%s: each is shown the other after %s: %s | %s", what,
				time.Since(start).Round(100*time.Millisecond), sightOf(a), sightOf(b))
			return
		}
		if time.Now().After(until) {
			t.Errorf("%s: after %s %s shows %s: %t, %s shows %s: %t; %s | %s", what, togetherWithin, a.Username(),
				b.Username(), shows(a, b), b.Username(), a.Username(), shows(b, a), sightOf(a), sightOf(b))
			return
		}
	}
}

// sameColumn compares the x and z of two world,x,y,z positions.
func sameColumn(p, q string) bool {
	pp, qq := strings.Split(p, ","), strings.Split(q, ",")
	return len(pp) == 4 && len(qq) == 4 && pp[1] == qq[1] && pp[3] == qq[3]
}

// matchesWithClients is the start of every test here: the cluster up, no
// match left over, duels whole. It returns the caller pod and the gateway pod
// the clients log in through.
func matchesWithClients(t *testing.T) (*corev1.Pod, string) {
	t.Helper()
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}
	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)
	waitForTheWayIn(t)
	endEveryMatch(t, caller)
	matchGroupSettled(t)
	picture := networkPicture(t, caller)
	for _, lobby := range readyServersOf(t, matchesLobbyGroup) {
		if listed := serverState(picture, lobby); listed != nil && listed.GetJoinsClosed() {
			t.Logf("%s's door is closed, left so by an earlier run; opening it", lobby)
			setDoor(t, caller, lobby, true)
		}
	}
	return caller, readyGatewayPod(t)
}

// joinClient logs a client in through the gateway; it is closed when the
// test ends.
func joinClient(t *testing.T, username string) *mcjoin.Client {
	t.Helper()
	joinCtx, cancel := context.WithTimeout(ctx, clientJoinWithin)
	defer cancel()
	c, err := mcjoin.Connect(joinCtx, "127.0.0.1", tutorialJoinPort, username)
	if err != nil {
		t.Fatalf("log %s in through %s on port %d: %v", username, matchesGatewayGroup, tutorialJoinPort, err)
	}
	t.Cleanup(c.Close)
	return c
}

// inTheLobby waits for the roster to show c on a lobby server.
func inTheLobby(t *testing.T, caller *corev1.Pod, c *mcjoin.Client) {
	t.Helper()
	eventually(t, 30*time.Second, c.Username()+" in the roster on a "+matchesLobbyGroup+" server", func() (bool, string) {
		connected(t, c)
		p := rosterEntry(networkPicture(t, caller), c.Username())
		if p == nil || p.GetServer() == "" {
			return false, "not listed"
		}
		if group := groupOfServer(t, p.GetServer()); group != matchesLobbyGroup {
			t.Fatalf("%s's login landed on %s of group %s, want group %s", c.Username(), p.GetServer(), group,
				matchesLobbyGroup)
		}
		if p.GetUuid() != c.UUID() {
			t.Fatalf("the roster lists %s as %s, the login answered %s", c.Username(), p.GetUuid(), c.UUID())
		}
		return true, ""
	})
}

// seatFromTheLobby connects c by match id from a lobby server and waits for it
// in m's arena, placed there by the stand-in's teleport of this login.
func seatFromTheLobby(t *testing.T, caller *corev1.Pod, gateway string, c *mcjoin.Client, m *agentpb.MatchState) {
	t.Helper()
	logins := c.Logins()
	from := serverLogLen(t, m.GetServer())
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: c.UUID(),
		Target:     &agentpb.ConnectRequest_Match{Match: m.GetId()},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != m.GetId() || got.GetTarget() != m.GetServer() {
		t.Fatalf("connect(%s, match %s) was answered %v, want ordered into %s on %s",
			c.Username(), m.GetId(), resp, m.GetName(), m.GetServer())
	}
	inTheArena(t, caller, m, gateway, c.Username(), c.UUID(), 1)
	waitDimension(t, c, arenaDimension(m), c.Username()+" shown "+m.GetName()+"'s arena")
	if c.Logins() <= logins {
		t.Fatalf("%s reached %s's arena without a login on %s: %s", c.Username(), m.GetName(), m.GetServer(),
			sightOf(c))
	}
	waitLogInOrder(t, m.GetServer(), from, heardWithin, c.Username()+" placed in "+arenaWorld(m), []*regexp.Regexp{
		literal(fmt.Sprintf("teleported player=%s to=%s ok=true", c.UUID(), arenaWorld(m))),
	})
}

// switchTo connects c, already on m's server, to m: the move it orders there is
// one the proxy leaves undone.
func switchTo(t *testing.T, caller *corev1.Pod, c *mcjoin.Client, m *agentpb.MatchState) {
	t.Helper()
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: c.UUID(),
		Target:     &agentpb.ConnectRequest_Match{Match: m.GetId()},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != m.GetId() || got.GetTarget() != m.GetServer() {
		t.Fatalf("connect(%s, match %s) was answered %v, want a move to %s ordered",
			c.Username(), m.GetName(), resp, m.GetServer())
	}
}

// switchLines are the stand-in's lines of a switch from one match to another,
// in their order.
func switchLines(uuid string, from, to *agentpb.MatchState) []*regexp.Regexp {
	return []*regexp.Regexp{
		literal(fmt.Sprintf("heard quit player=%s match=%s", uuid, from.GetId())),
		literal(fmt.Sprintf("onLeave match=%s player=%s", from.GetId(), uuid)),
		literal(fmt.Sprintf("heard join player=%s match=%s", uuid, to.GetId())),
		literal(fmt.Sprintf("onJoin match=%s player=%s", to.GetId(), uuid)),
	}
}

func waitSeated(t *testing.T, caller *corev1.Pod, m *agentpb.MatchState, uuid, what string) {
	t.Helper()
	eventually(t, seatedWithin, what, func() (bool, string) {
		listed := matchByID(networkPicture(t, caller), m.GetId())
		if listed == nil {
			t.Fatalf("%s left the picture", m.GetName())
		}
		return slices.Contains(listed.GetPlayers(), uuid), fmt.Sprintf("seats: %v", listed.GetPlayers())
	})
}

func arenaWorld(m *agentpb.MatchState) string { return m.GetId() + "_" + standInArena }

func arenaDimension(m *agentpb.MatchState) string { return "minecraft:" + arenaWorld(m) }

func waitDimension(t *testing.T, c *mcjoin.Client, want, what string) {
	t.Helper()
	eventually(t, sightWithin, what, func() (bool, string) {
		connected(t, c)
		return c.InPlay() && c.Dimension() == want, sightOf(c)
	})
}

// connected fails the test once c's connection has ended.
func connected(t *testing.T, c *mcjoin.Client) {
	t.Helper()
	select {
	case <-c.Done():
		t.Fatalf("%s was disconnected (%v); %s", c.Username(), c.Err(), sightOf(c))
	default:
	}
}

// command types line as c, waiting first for c to be on a server.
func command(t *testing.T, c *mcjoin.Client, line string) {
	t.Helper()
	eventually(t, sightWithin, c.Username()+" on a server to type /"+line, func() (bool, string) {
		connected(t, c)
		return c.InPlay(), sightOf(c)
	})
	if err := c.Command(line); err != nil {
		t.Fatalf("%s types /%s: %v; %s", c.Username(), line, err, sightOf(c))
	}
}

var tokens atomic.Int64

// token is a word no earlier line holds; it ends in a dot so that no token
// is a prefix of another.
func token(word string) string {
	return fmt.Sprintf("%s%d.", word, tokens.Add(1))
}

// caughtUp has the stand-in answer c half a second after c asks. Every
// packet the server sent c before it read the question has then arrived, so
// an absence read afterwards is one.
func caughtUp(t *testing.T, c *mcjoin.Client) {
	t.Helper()
	ping := token("ping")
	mark := c.Mark()
	command(t, c, "standin ping "+ping)
	eventually(t, heardWithin, c.Username()+"'s ping answered", func() (bool, string) {
		connected(t, c)
		return c.HeardSince(mark, "pong "+ping), "lines since the ping: " + linesText(c.LinesSince(mark))
	})
}

// wantSight waits until viewer shows each of see in its tab list and as an
// entity and none of hidden in either, then checks again once viewer has
// caught up. A player of hidden in another world is never shown as an
// entity, so only the tab list is checked for them.
func wantSight(t *testing.T, where string, viewer *mcjoin.Client, see, hidden []*mcjoin.Client) {
	t.Helper()
	check := func() string {
		tab := viewer.TabList()
		shown := viewer.PlayersShown()
		var wrong []string
		for _, o := range see {
			if _, ok := tab[o.UUID()]; !ok {
				wrong = append(wrong, o.Username()+" missing from the tab list")
			}
			if !slices.Contains(shown, o.UUID()) {
				wrong = append(wrong, o.Username()+" not shown as a player")
			}
		}
		for _, o := range hidden {
			apart := viewer.Dimension() != o.Dimension()
			if _, ok := tab[o.UUID()]; ok {
				if apart {
					wrong = append(wrong, o.Username()+" in the tab list, the one proof of the hide between "+
						"players in two worlds")
				} else {
					wrong = append(wrong, o.Username()+" in the tab list")
				}
			}
			if !apart && slices.Contains(shown, o.UUID()) {
				wrong = append(wrong, o.Username()+" shown as a player in the same world")
			}
		}
		return strings.Join(wrong, "; ")
	}
	eventually(t, sightWithin, where+": what "+viewer.Username()+" is shown", func() (bool, string) {
		connected(t, viewer)
		if wrong := check(); wrong != "" {
			return false, wrong + "; " + sightOf(viewer)
		}
		return true, ""
	})
	caughtUp(t, viewer)
	if wrong := check(); wrong != "" {
		t.Fatalf("%s: once %s had caught up: %s; %s", where, viewer.Username(), wrong, sightOf(viewer))
	}
}

func markAll(clients []*mcjoin.Client) map[*mcjoin.Client]int {
	marks := map[*mcjoin.Client]int{}
	for _, c := range clients {
		marks[c] = c.Mark()
	}
	return marks
}

// say sends a chat line as from and wants it heard by hear only.
func say(t *testing.T, what string, from *mcjoin.Client, hear, deaf []*mcjoin.Client) {
	t.Helper()
	text := token("chat")
	marks := markAll(append(slices.Clone(hear), deaf...))
	if err := from.Chat(text); err != nil {
		t.Fatalf("%s chats %q: %v", from.Username(), text, err)
	}
	wantHeard(t, what, containing(text), marks, hear, deaf)
}

// wantHeard waits until each of hear has received a line since its mark that
// is matches, then has each of deaf catch up and checks that it has none.
func wantHeard(t *testing.T, what string, is linePredicate, marks map[*mcjoin.Client]int, hear, deaf []*mcjoin.Client) {
	t.Helper()
	for _, c := range hear {
		eventually(t, heardWithin, c.Username()+" to read "+what+" ("+is.name+")", func() (bool, string) {
			connected(t, c)
			return slices.ContainsFunc(c.LinesSince(marks[c]), is.match),
				"lines since: " + linesText(c.LinesSince(marks[c]))
		})
	}
	for _, c := range deaf {
		caughtUp(t, c)
		if lines := c.LinesSince(marks[c]); slices.ContainsFunc(lines, is.match) {
			t.Fatalf("%s read %s (%s), which belongs to another match: %s", c.Username(), what, is.name,
				linesText(lines))
		}
	}
}

type linePredicate struct {
	name  string
	match func(mcjoin.Line) bool
}

func containing(text string) linePredicate {
	return linePredicate{"a line holding " + text, func(l mcjoin.Line) bool { return strings.Contains(l.Text, text) }}
}

func deathOf(c *mcjoin.Client) linePredicate {
	return linePredicate{"a death message naming " + c.Username(), func(l mcjoin.Line) bool {
		return strings.Contains(l.Text, "death.") && strings.Contains(l.Text, c.Username())
	}}
}

func advancementOf(c *mcjoin.Client) linePredicate {
	return linePredicate{"an advancement message naming " + c.Username(), func(l mcjoin.Line) bool {
		return strings.Contains(l.Text, "chat.type.advancement") && strings.Contains(l.Text, c.Username())
	}}
}

func countLines(lines []mcjoin.Line, text string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l.Text, text) {
			n++
		}
	}
	return n
}

func linesText(lines []mcjoin.Line) string {
	if len(lines) == 0 {
		return "none"
	}
	var out []string
	for _, l := range lines {
		out = append(out, fmt.Sprintf("%s %q", l.Kind, l.Text))
	}
	return strings.Join(out, " | ")
}

// sightOf is what c is shown now, for a failure to name.
func sightOf(c *mcjoin.Client) string {
	tab := c.TabList()
	var listed []string
	for _, name := range tab {
		listed = append(listed, name)
	}
	slices.Sort(listed)
	var shown []string
	for _, uuid := range c.PlayersShown() {
		if name, ok := tab[uuid]; ok {
			shown = append(shown, name)
		} else {
			shown = append(shown, uuid)
		}
	}
	lines := c.Lines()
	lines = lines[max(0, len(lines)-8):]
	return fmt.Sprintf("%s is in %s (in play %t, %d login(s)); tab list %v; players shown %v; last lines: %s",
		c.Username(), c.Dimension(), c.InPlay(), c.Logins(), listed, shown, linesText(lines))
}

func others(c *mcjoin.Client, all []*mcjoin.Client) []*mcjoin.Client {
	var out []*mcjoin.Client
	for _, o := range all {
		if o != c {
			out = append(out, o)
		}
	}
	return out
}

func literal(s string) *regexp.Regexp { return regexp.MustCompile(regexp.QuoteMeta(s)) }

func serverLogLen(t *testing.T, server string) int {
	t.Helper()
	return len(serverLogOrFail(t, server))
}

func serverLogSince(t *testing.T, server string, from int) string {
	t.Helper()
	log := serverLogOrFail(t, server)
	if len(log) < from {
		t.Fatalf("%s's log is shorter than at the start of this step: its container restarted", server)
	}
	return log[from:]
}

// waitLogInOrder waits for lines matching want, in this order, in server's
// log after from, and returns each one's submatches.
func waitLogInOrder(t *testing.T, server string, from int, within time.Duration, what string, want []*regexp.Regexp) [][]string {
	t.Helper()
	var found [][]string
	eventually(t, within, what+" in "+server+"'s log", func() (bool, string) {
		since := serverLogSince(t, server, from)
		found = nil
		rest := since
		for _, re := range want {
			loc := re.FindStringSubmatchIndex(rest)
			if loc == nil {
				return false, fmt.Sprintf("no %q after the lines before it (in this order: %v); the log since "+
					"this step:\n%s", re.String(), want, tailLines(since, 30))
			}
			var groups []string
			for i := 0; i < len(loc); i += 2 {
				if loc[i] < 0 {
					groups = append(groups, "")
				} else {
					groups = append(groups, rest[loc[i]:loc[i+1]])
				}
			}
			found = append(found, groups)
			rest = rest[loc[1]:]
		}
		return true, ""
	})
	return found
}

func linesNaming(log string, c *mcjoin.Client) string {
	var about []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, c.UUID()) || strings.Contains(line, c.Username()) {
			about = append(about, line)
		}
	}
	return strings.Join(about, "\n")
}

// serverConsoleIn types one line into a game server's console, the way
// velocityConsoleIn does for a proxy: java is PID 1 and the container keeps
// stdin open.
func serverConsoleIn(t *testing.T, server, line string) {
	t.Helper()
	var srv spawneryv1alpha1.Server
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: server}, &srv); err != nil {
		t.Fatalf("get server %s: %v", server, err)
	}
	execCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(execCtx, "kubectl", "-n", testNamespace, "exec", srv.Status.PodName,
		"-c", podspec.ContainerName, "--", "sh", "-c", `printf '%s\n' "$1" > /proc/1/fd/0`, "console", line)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("type %q into %s's console: %v\n%s", line, server, err, out)
	}
}

// setDoor opens or closes server's door through the stand-in there and waits
// for the operator's picture to say so.
func setDoor(t *testing.T, caller *corev1.Pod, server string, open bool) {
	t.Helper()
	verb := map[bool]string{true: "open", false: "close"}[open]
	from := serverLogLen(t, server)
	serverConsoleIn(t, server, "standin door "+verb)
	waitLogInOrder(t, server, from, consoleWithin, "the stand-in's answer to door "+verb, []*regexp.Regexp{
		literal(fmt.Sprintf("door accept=%t failure=null", open)),
	})
	eventually(t, consoleWithin, "the picture to show "+server+"'s door "+map[bool]string{true: "open", false: "closed"}[open],
		func() (bool, string) {
			listed := serverState(networkPicture(t, caller), server)
			if listed == nil {
				return false, "not listed"
			}
			return listed.GetJoinsClosed() == !open, fmt.Sprintf("joinsClosed %t", listed.GetJoinsClosed())
		})
}

// standInTo has the stand-in teleport c to world's spawn and waits for its
// line saying whether the teleport went through. It returns where the
// stand-in found c once the teleport had completed, as world,x,y,z.
func standInTo(t *testing.T, server string, c *mcjoin.Client, world string, ok bool) string {
	t.Helper()
	from := serverLogLen(t, server)
	command(t, c, "standin to "+world)
	got := waitLogInOrder(t, server, from, heardWithin, c.Username()+"'s teleport to "+world, []*regexp.Regexp{
		regexp.MustCompile(`standin to player=` + regexp.QuoteMeta(c.UUID()) + ` world=` + regexp.QuoteMeta(world) +
			` (ok=\S+|missing)(?: at=(\S+))?`),
	})
	if want := fmt.Sprintf("ok=%t", ok); got[0][1] != want {
		t.Fatalf("the teleport of %s to %s was answered %s, want %s; %s's lines since naming %s:\n%s",
			c.Username(), world, got[0][1], want, server, c.Username(), linesNaming(serverLogSince(t, server, from), c))
	}
	return got[0][2]
}

// throughPortal has the stand-in build a portal of kind beside c and step c
// into it, and waits for c to be shown world and placed there.
func throughPortal(t *testing.T, server string, c *mcjoin.Client, kind, world, what string) {
	t.Helper()
	from := serverLogLen(t, server)
	command(t, c, "standin portal "+kind)
	eventually(t, portalWithin, c.Username()+" through "+what+" into "+world, func() (bool, string) {
		connected(t, c)
		if c.InPlay() && c.Dimension() == "minecraft:"+world {
			return true, ""
		}
		return false, sightOf(c) + "; " + server + "'s lines since the portal was asked for:\n" +
			linesNaming(serverLogSince(t, server, from), c)
	})
	placedIn(t, server, from, c, world)
}

// placedIn waits for the stand-in's line, since from, that the server has
// placed c in world. After a change of world c types again only once it has:
// Canvas shows the client the new dimension before it places the player, and
// answers a command or a chat line from a player it has not placed with
// chat.disabled.options. standInTo's own line already comes after the placing.
func placedIn(t *testing.T, server string, from int, c *mcjoin.Client, world string) {
	t.Helper()
	waitLogInOrder(t, server, from, heardWithin, c.Username()+" placed in "+world, []*regexp.Regexp{
		regexp.MustCompile(`changed world player=` + regexp.QuoteMeta(c.UUID()) + ` from=\S+ to=` +
			regexp.QuoteMeta(world) + `\b`),
	})
}

func startMatchWith(t *testing.T, caller *corev1.Pod, attributes map[string]string) *agentpb.MatchState {
	t.Helper()
	var started *agentpb.MatchState
	eventually(t, 2*time.Minute, "a start of "+matchesGame+" with "+fmt.Sprint(attributes)+" to be taken",
		func() (bool, string) {
			s := openProxySession(t, caller)
			defer s.close()
			resp := s.ask(t, &agentpb.CloudRequest{
				Request: &agentpb.CloudRequest_StartMatch{
					StartMatch: &agentpb.StartMatchRequest{Game: matchesGame, Attributes: attributes},
				},
			})
			if m := resp.GetStartMatch().GetMatch(); m != nil {
				started = m
				return true, ""
			}
			if resp.GetError().GetReason() == agentpb.RequestError_UNAVAILABLE {
				return false, resp.GetError().GetMessage()
			}
			t.Fatalf("a start of %s was answered %v, not with a match", matchesGame, resp)
			return false, ""
		})
	return started
}

// endMatchIfLive ends a match that a test may have ended itself.
func endMatchIfLive(t *testing.T, caller *corev1.Pod, id string) {
	t.Helper()
	s := openProxySession(t, caller)
	defer s.close()
	resp := s.ask(t, &agentpb.CloudRequest{
		Request: &agentpb.CloudRequest_EndMatch{EndMatch: &agentpb.EndMatchRequest{MatchId: id}},
	})
	if resp.GetEndMatch() == nil && resp.GetError().GetReason() != agentpb.RequestError_NOT_FOUND {
		t.Errorf("ending match %s was answered %v", id, resp.GetError())
	}
}

// TestMatchesCloudMatchTypedByPlayers has the manager start, list and end a
// match with /cloud match typed in the lobby, and a player join it by name
// from the lobby and again from its arena; the answers to a word that names
// nothing come from the server the player typed on, without a request.
func TestMatchesCloudMatchTypedByPlayers(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	t.Cleanup(func() { endEveryMatch(t, caller) })
	admin := joinClient(t, matchesManager)
	joiner := joinClient(t, "typed_joiner")
	for _, c := range []*mcjoin.Client{admin, joiner} {
		inTheLobby(t, caller, c)
	}

	mark := admin.Mark()
	command(t, admin, "cloud match start "+matchesGame)
	starting := regexp.MustCompile(`(` + regexp.QuoteMeta(matchesGame) + `-\d+) is starting on (\S+?)\.`)
	var found []string
	eventually(t, 2*time.Minute, "the answer to "+matchesManager+"'s cloud match start "+matchesGame,
		func() (bool, string) {
			connected(t, admin)
			for _, l := range admin.LinesSince(mark) {
				if found = starting.FindStringSubmatch(l.Text); found != nil {
					return true, ""
				}
				// The operator takes a start only once each server has reported the games it hosts.
				if strings.Contains(l.Text, "could not start a match of") {
					mark = admin.Mark()
					command(t, admin, "cloud match start "+matchesGame)
					return false, "refused: " + l.Text
				}
			}
			return false, "lines since the start: " + linesText(admin.LinesSince(mark))
		})
	var m *agentpb.MatchState
	for _, listed := range networkPicture(t, caller).GetMatches() {
		if listed.GetName() == found[1] {
			m = listed
		}
	}
	if m == nil || m.GetServer() != found[2] || m.GetGame() != matchesGame {
		t.Fatalf("%s was told %q, and the picture lists %v for that name", matchesManager, found[0], m)
	}
	waitOpen(t, caller, m)

	typedUntilKnown(t, admin, "cloud match list", "a line naming "+m.GetName()+", its server and its players",
		func(l mcjoin.Line) bool {
			return strings.Contains(l.Text, m.GetName()) && strings.Contains(l.Text, m.GetServer()) &&
				strings.Contains(l.Text, "players")
		})
	answeredInPlace(t, admin, "cloud match list tower2", "no game named tower2")
	answeredInPlace(t, admin, "cloud match end "+matchesGame+"-99", "no match named "+matchesGame+"-99")
	answeredInPlace(t, joiner, "cloud match join tower2", "no match or game named tower2")
	answeredInPlace(t, admin, "cloud match send "+m.GetName()+" typed_nobody", "typed_nobody is not online")

	logins := joiner.Logins()
	seated := "you are seated in " + m.GetName()
	// The asking server's line goes on with where the player is.
	fromTheProxy := func(l mcjoin.Line) bool { return strings.HasSuffix(strings.TrimSpace(l.Text), seated) }
	mark = typedUntilKnown(t, joiner, "cloud match join "+m.GetName(), "the proxy's line once the joiner has arrived",
		fromTheProxy)
	inTheArena(t, caller, m, gateway, joiner.Username(), joiner.UUID(), 1)
	waitDimension(t, joiner, arenaDimension(m), "joiner in "+m.GetName()+"'s arena")
	if joiner.Logins() != logins+1 {
		t.Fatalf("joiner logged in %d time(s) since its join, want 1: %s", joiner.Logins()-logins,
			linesText(joiner.LinesSince(mark)))
	}
	caughtUp(t, joiner)
	if n := countLines(joiner.LinesSince(mark), seated); n != 1 {
		t.Fatalf("joiner was told %d times that it is seated, want once: %s", n, linesText(joiner.LinesSince(mark)))
	}

	mark = joiner.Mark()
	command(t, joiner, "cloud match join "+m.GetName())
	eventually(t, heardWithin, "the answer to a join of the match the joiner is in", func() (bool, string) {
		connected(t, joiner)
		return joiner.HeardSince(mark, seated), "lines since the join: " + linesText(joiner.LinesSince(mark))
	})
	caughtUp(t, joiner)
	alreadyOn := seated + ", already on " + m.GetServer()
	answered := slices.ContainsFunc(joiner.LinesSince(mark), func(l mcjoin.Line) bool {
		return fromTheProxy(l) || strings.HasSuffix(strings.TrimSpace(l.Text), alreadyOn)
	})
	if n := countLines(joiner.LinesSince(mark), seated); n != 1 || !answered || joiner.Logins() != logins+1 ||
		joiner.HeardSince(mark, ", on the way to ") {
		t.Fatalf("a join of the match the joiner is in was answered with %d seated line(s) and %d new login(s), "+
			"want the proxy's line or the asking server's %q, and no move: %s", n, joiner.Logins()-logins-1,
			alreadyOn, linesText(joiner.LinesSince(mark)))
	}

	var g spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
		t.Fatalf("get ServerGroup %s: %v", matchesGroup, err)
	}
	places := fmt.Sprint(g.Spec.Matches.PerServer)
	for _, srv := range readyServersOf(t, matchesGroup) {
		want := "matches 0/" + places
		if srv == m.GetServer() {
			want = "matches 1/" + places
		}
		typedUntil(t, admin, "cloud status "+matchesGroup, srv+"'s line with "+want, func(l mcjoin.Line) bool {
			return strings.Contains(l.Text, srv) && strings.Contains(l.Text, want)
		})
	}

	mark = admin.Mark()
	command(t, admin, "cloud match end "+m.GetName())
	ended := m.GetName() + " has ended"
	eventually(t, consoleWithin, "the answer to "+matchesManager+"'s cloud match end "+m.GetName(), func() (bool, string) {
		connected(t, admin)
		return admin.HeardSince(mark, ended), "lines since the end: " + linesText(admin.LinesSince(mark))
	})
	if listed := matchByID(networkPicture(t, caller), m.GetId()); listed != nil {
		t.Fatalf("%s was told %q, and the picture still lists %v", matchesManager, ended, listed)
	}
}

// typedUntilKnown types line as c until c hears a line that is want. The
// agent names matches from its own picture, which follows the operator by a
// moment, so a line answered with no match is typed again after two seconds,
// the pace /cloud match join keeps per player. It returns the mark before
// the line that was answered.
func typedUntilKnown(t *testing.T, c *mcjoin.Client, line, what string, want func(mcjoin.Line) bool) int {
	t.Helper()
	mark := c.Mark()
	command(t, c, line)
	typed := time.Now()
	eventually(t, 30*time.Second, c.Username()+"'s /"+line+": "+what, func() (bool, string) {
		connected(t, c)
		if slices.ContainsFunc(c.LinesSince(mark), want) {
			return true, ""
		}
		if time.Since(typed) > 2*time.Second &&
			(c.HeardSince(mark, "no match") || c.HeardSince(mark, "0 matches")) {
			mark = c.Mark()
			command(t, c, line)
			typed = time.Now()
		}
		return false, "lines since the last /" + line + ": " + linesText(c.LinesSince(mark))
	})
	return mark
}

// typedUntil types line as c every three seconds until c hears a line that
// is want: the operator's counts follow each server's report.
func typedUntil(t *testing.T, c *mcjoin.Client, line, what string, want func(mcjoin.Line) bool) {
	t.Helper()
	var mark int
	var typed time.Time
	eventually(t, 30*time.Second, c.Username()+"'s /"+line+": "+what, func() (bool, string) {
		connected(t, c)
		if !typed.IsZero() && slices.ContainsFunc(c.LinesSince(mark), want) {
			return true, ""
		}
		if time.Since(typed) > 3*time.Second {
			mark = c.Mark()
			command(t, c, line)
			typed = time.Now()
		}
		return false, "lines since the last /" + line + ": " + linesText(c.LinesSince(mark))
	})
}

// answeredInPlace types line as c, wants the answer to hold text, and wants
// c still where it was.
func answeredInPlace(t *testing.T, c *mcjoin.Client, line, text string) {
	t.Helper()
	mark := c.Mark()
	logins := c.Logins()
	command(t, c, line)
	eventually(t, heardWithin, c.Username()+"'s /"+line+" answered "+text, func() (bool, string) {
		connected(t, c)
		return c.HeardSince(mark, text), "lines since: " + linesText(c.LinesSince(mark))
	})
	if c.Logins() != logins {
		t.Fatalf("%s's /%s moved it: %s", c.Username(), line, sightOf(c))
	}
}

// TestMatchesTypedJoinWhoseMoveFails has the match host turn the joiner's
// login away after the agent let it in: the proxy tells the player once that
// the move did not happen, nobody tells them they are seated, and they stay
// in the lobby.
func TestMatchesTypedJoinWhoseMoveFails(t *testing.T) {
	caller, _ := matchesWithClients(t)
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	host := m.GetServer()

	j := joinClient(t, "refused_joiner")
	inTheLobby(t, caller, j)
	lobby := rosterEntry(networkPicture(t, caller), j.Username()).GetServer()
	t.Cleanup(func() { serverConsoleIn(t, host, "standin admit "+j.Username()) })
	from := serverLogLen(t, host)
	serverConsoleIn(t, host, "standin refuse "+j.Username())
	waitLogInOrder(t, host, from, consoleWithin, "the stand-in to turn "+j.Username()+" away", []*regexp.Regexp{
		literal("refusing logins player=" + j.Username()),
	})

	mark := j.Mark()
	logins := j.Logins()
	typed := time.Now()
	command(t, j, "cloud match join "+matchesGame)
	waitLogInOrder(t, host, from, seatedWithin, j.Username()+"'s login turned away by the stand-in", []*regexp.Regexp{
		literal("refused login player=" + j.Username()),
	})
	failed := "could not join " + m.GetName() + ": the move to " + host + " did not happen"
	eventually(t, heardWithin, "the proxy's line that the move did not happen", func() (bool, string) {
		connected(t, j)
		return j.HeardSince(mark, failed), "lines since the join: " + linesText(j.LinesSince(mark))
	})
	caughtUp(t, j)
	lines := j.LinesSince(mark)
	if n, seated := countLines(lines, failed), countLines(lines, "you are seated in"); n != 1 || seated != 0 {
		t.Fatalf("a typed join whose move failed was answered with %d failure line(s) and %d seated line(s), "+
			"want one failure line from the proxy and no seated line: %s", n, seated, linesText(lines))
	}
	t.Logf("the lines since the join: %s", linesText(lines))
	if p := rosterEntry(networkPicture(t, caller), j.Username()); j.Logins() != logins || p == nil ||
		p.GetServer() != lobby {
		t.Fatalf("after the failed move %s has %d new login(s) and the roster lists it as %v, want it still on %s",
			j.Username(), j.Logins()-logins, p, lobby)
	}

	if listed := matchByID(networkPicture(t, caller), m.GetId()); listed == nil ||
		!slices.Contains(listed.GetPlayers(), j.UUID()) {
		t.Fatalf("right after the failed move %s lists %v, want %s's seat, which nobody has logged in for yet",
			m.GetName(), listed, j.Username())
	}
	eventually(t, firstSeatBound+seatReportWithin, "the seat nobody logged in for to lapse", func() (bool, string) {
		listed := matchByID(networkPicture(t, caller), m.GetId())
		if listed == nil {
			t.Fatalf("%s left the picture", m.GetName())
		}
		if !slices.Contains(listed.GetPlayers(), j.UUID()) {
			if gone := time.Since(typed); gone < firstSeatBound {
				t.Fatalf("%s's seat lapsed %s after the join, before the %s a first seat waits for its login",
					j.Username(), gone.Round(100*time.Millisecond), firstSeatBound)
			}
			return true, ""
		}
		return false, fmt.Sprintf("%s still seated %s after the join", j.Username(), time.Since(typed).Round(time.Second))
	})
	t.Logf("%s's seat left the picture %s after the join", j.Username(), time.Since(typed).Round(100*time.Millisecond))
}

// TestMatchesSwitchTakenBackWhileDead seats a dead player of one match in
// another match of the same server, which waits for the respawn, and then
// back in the match it is still in: the move is taken back, so the respawn
// is followed by no replayed quit or join, no onLeave and no onJoin.
func TestMatchesSwitchTakenBackWhileDead(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()
	p := joinClient(t, "takeback")
	inTheLobby(t, caller, p)
	seatFromTheLobby(t, caller, gateway, p, a)

	command(t, p, "standin die")
	eventually(t, heardWithin, "takeback dead", func() (bool, string) {
		connected(t, p)
		return p.Dead(), sightOf(p)
	})
	from := serverLogLen(t, host)
	switchTo(t, caller, p, b)
	waitSeated(t, caller, b, p.UUID(), "the picture to seat the dead player in "+b.GetName())
	switchTo(t, caller, p, a)
	eventually(t, seatedWithin, "the picture to seat takeback in "+a.GetName()+" again and not in "+b.GetName(),
		func() (bool, string) {
			picture := networkPicture(t, caller)
			inA := slices.Contains(matchByID(picture, a.GetId()).GetPlayers(), p.UUID())
			inB := slices.Contains(matchByID(picture, b.GetId()).GetPlayers(), p.UUID())
			return inA && !inB, fmt.Sprintf("seated in %s: %t, in %s: %t", a.GetName(), inA, b.GetName(), inB)
		})
	if !p.Dead() {
		t.Fatalf("takeback left the death screen without asking: %s", sightOf(p))
	}

	if err := p.Respawn(); err != nil {
		t.Fatalf("takeback asks to respawn: %v", err)
	}
	waitLogInOrder(t, host, from, seatedWithin, "takeback's respawn", []*regexp.Regexp{
		regexp.MustCompile(`respawn player=` + regexp.QuoteMeta(p.UUID()) + ` reason=DEATH world=\S+`),
	})
	waitDimension(t, p, arenaDimension(a), "takeback in "+a.GetName()+"'s arena after the respawn")
	// The agent retries a waiting switch once a second.
	for until := time.Now().Add(apartFor); time.Now().Before(until); time.Sleep(500 * time.Millisecond) {
		connected(t, p)
	}
	caughtUp(t, p)
	since := serverLogSince(t, host, from)
	for _, line := range []string{
		"heard quit player=" + p.UUID(),
		"heard join player=" + p.UUID(),
		fmt.Sprintf("onLeave match=%s player=%s", a.GetId(), p.UUID()),
		fmt.Sprintf("onJoin match=%s player=%s", b.GetId(), p.UUID()),
		fmt.Sprintf("onJoin match=%s player=%s", a.GetId(), p.UUID()),
	} {
		if strings.Contains(since, line) {
			t.Fatalf("%s logged %q after the seat back in %s, which came before the switch began and takes "+
				"the move back without a trace; its lines naming takeback:\n%s", host, line, a.GetName(),
				linesNaming(since, p))
		}
	}
	if p.Dimension() != arenaDimension(a) {
		t.Fatalf("after its respawn takeback is shown %s, want %s's arena: %s", p.Dimension(), a.GetName(), sightOf(p))
	}
}

// TestMatchesPluginEventsNameEachMatch has two matches of one server start
// one after the other and end by one request each, sent together: the
// stand-in on the host hears each start and each end through the plugin API's
// events, with its match as a field and the end's reason.
//
// The chat feed is not read here: a player's /cloud events reaches the
// gateway only with a permission there, and Velocity without a permissions
// plugin grants none, so it runs on the lobby, whose feed shows nothing.
func TestMatchesPluginEventsNameEachMatch(t *testing.T) {
	caller, _ := matchesWithClients(t)
	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()
	// From the log's start: the ids are new, and the starts may be logged before the host is known.
	for _, m := range []*agentpb.MatchState{a, b} {
		waitLogInOrder(t, host, 0, heardWithin, "the stand-in's event for the start of "+m.GetName(),
			[]*regexp.Regexp{pluginEventLine("MatchStarted", m.GetId(), "")})
	}

	from := serverLogLen(t, host)
	endTogether(t, caller, a.GetId(), b.GetId())
	for _, m := range []*agentpb.MatchState{a, b} {
		waitEndEvent(t, host, from, m, "ended by request")
	}
}

// endTogether sends one end request per match on one session before it reads
// any answer.
func endTogether(t *testing.T, caller *corev1.Pod, ids ...string) {
	t.Helper()
	s := openProxySession(t, caller)
	defer s.close()
	want := map[uint64]string{}
	for _, id := range ids {
		s.nextID++
		want[s.nextID] = id
		if err := s.stream.Send(&agentpb.ProxyMessage{Message: &agentpb.ProxyMessage_CloudRequest{
			CloudRequest: &agentpb.CloudRequest{Id: s.nextID, Request: &agentpb.CloudRequest_EndMatch{
				EndMatch: &agentpb.EndMatchRequest{MatchId: id}}},
		}}); err != nil {
			t.Fatalf("send the end of %s: %v", id, err)
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(want) > 0 {
		msg, err := s.recv(t, time.Until(deadline))
		if err != nil {
			t.Fatalf("waiting for the answers to the ends of %v: %v", want, err)
		}
		resp := msg.GetCloudResponse()
		if resp == nil {
			continue
		}
		id, ok := want[resp.GetId()]
		if !ok {
			t.Fatalf("the operator answered id %d, which was not asked", resp.GetId())
		}
		if resp.GetEndMatch() == nil {
			t.Fatalf("ending match %s was answered %v, not with an end", id, resp.GetError())
		}
		delete(want, resp.GetId())
	}
}

// TestMatchesEndsByTheGameAndTheClock has the manager start a sprint, whose
// game allows one live match and 30 seconds, and a second start refused;
// a player seated in it is sent on to the lobby when its server ends it at
// that bound and not before. A player of a skyduel match then asks the
// stand-in to end the match it is in. The stand-in on the host hears both
// ends through the plugin API's events with the reason finished.
func TestMatchesEndsByTheGameAndTheClock(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	t.Cleanup(func() { endEveryMatch(t, caller) })
	admin := joinClient(t, matchesManager)
	p := joinClient(t, "ended_by_game")
	for _, c := range []*mcjoin.Client{admin, p} {
		inTheLobby(t, caller, c)
	}

	mark := admin.Mark()
	command(t, admin, "cloud match start "+sprintGame)
	starting := regexp.MustCompile(`(` + sprintGame + `-\d+) is starting on (\S+?)\.`)
	var found []string
	eventually(t, 2*time.Minute, "the answer to cloud match start "+sprintGame, func() (bool, string) {
		connected(t, admin)
		for _, l := range admin.LinesSince(mark) {
			if found = starting.FindStringSubmatch(l.Text); found != nil {
				return true, ""
			}
			if strings.Contains(l.Text, "could not start a match of") {
				if strings.Contains(l.Text, "maxMatches") {
					t.Fatalf("the first start of %s was refused for maxMatches: %s", sprintGame, l.Text)
				}
				mark = admin.Mark()
				command(t, admin, "cloud match start "+sprintGame)
				return false, "refused: " + l.Text
			}
		}
		return false, "lines since the start: " + linesText(admin.LinesSince(mark))
	})
	started := time.Now()
	var sprint *agentpb.MatchState
	for _, listed := range networkPicture(t, caller).GetMatches() {
		if listed.GetName() == found[1] {
			sprint = listed
		}
	}
	if sprint == nil || sprint.GetServer() != found[2] {
		t.Fatalf("%s was told %q, and the picture lists %v for that name", matchesManager, found[0], sprint)
	}
	answeredInPlace(t, admin, "cloud match start "+sprintGame, "maxMatches of 1")
	host := sprint.GetServer()
	from := serverLogLen(t, host)
	waitOpen(t, caller, sprint)
	logins := p.Logins()
	seatFromTheLobby(t, caller, gateway, p, sprint)

	waitLogInOrder(t, host, from, sprintMaxTime+seatedWithin, sprint.GetName()+"'s end by its clock", []*regexp.Regexp{
		literal("onEnd match=" + sprint.GetId()),
	})
	waitEndEvent(t, host, from, sprint, "finished")
	// started is when the answer was read, after the order that maxSeconds counts from.
	if lived := time.Since(started); lived < sprintMaxTime-5*time.Second {
		t.Fatalf("%s ended %s after its start answer, before its maxSeconds of %s", sprint.GetName(),
			lived.Round(100*time.Millisecond), sprintMaxTime)
	}
	sentOn(t, caller, p, logins+1)

	m := startMatch(t, caller)
	waitOpen(t, caller, m)
	host = m.GetServer()
	seatFromTheLobby(t, caller, gateway, p, m)
	logins = p.Logins()
	from = serverLogLen(t, host)
	command(t, p, "standin end")
	waitLogInOrder(t, host, from, seatedWithin, "the stand-in's end of "+m.GetName(), []*regexp.Regexp{
		literal(fmt.Sprintf("end asked match=%s player=%s", m.GetId(), p.UUID())),
		literal("onEnd match=" + m.GetId()),
	})
	waitEndEvent(t, host, from, m, "finished")
	sentOn(t, caller, p, logins)
}

// waitEndEvent waits for the stand-in's line for the plugin API's MatchEnded
// event of m, on its own: the event comes from the operator, so it is not
// ordered against the host's callbacks.
func waitEndEvent(t *testing.T, host string, from int, m *agentpb.MatchState, reason string) {
	t.Helper()
	waitLogInOrder(t, host, from, heardWithin, "the stand-in's event for the end of "+m.GetName(), []*regexp.Regexp{
		pluginEventLine("MatchEnded", m.GetId(), reason),
	})
}

// pluginEventLine is the stand-in's line for a match event of the plugin API.
func pluginEventLine(kind, id, reason string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)cloud event kind=` + kind + ` subject=\S+ match=` + regexp.QuoteMeta(id) +
		` reason=` + regexp.QuoteMeta(reason) + `\r?$`)
}

// sentOn waits for c, whose match has ended, on a lobby server after a login
// past logins.
func sentOn(t *testing.T, caller *corev1.Pod, c *mcjoin.Client, logins int) {
	t.Helper()
	eventually(t, wayOutBound+seatedWithin, c.Username()+" sent on to a "+matchesLobbyGroup+" server",
		func() (bool, string) {
			connected(t, c)
			p := rosterEntry(networkPicture(t, caller), c.Username())
			if p == nil || p.GetServer() == "" || c.Logins() <= logins {
				return false, sightOf(c)
			}
			return groupOfServer(t, p.GetServer()) == matchesLobbyGroup, "on " + p.GetServer()
		})
}

// TestMatchesWayOutWaitsForEveryProxyGroup adds a proxy group whose one pod
// never starts and whose only fallback group hosts matches, so its list has
// no room while the gateway's lobby has. A player of an ended match is kicked
// at the 30-second bound, not after the 5-second grace, and the gateway then
// moves it to the lobby.
func TestMatchesWayOutWaitsForEveryProxyGroup(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	standbyProxyGroup(t, caller, []string{matchesGroup})
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)
	host := m.GetServer()

	p := joinClient(t, "wayout_standby")
	inTheLobby(t, caller, p)
	seatFromTheLobby(t, caller, gateway, p, m)
	logins := p.Logins()
	from := serverLogLen(t, host)
	ended := time.Now()
	endMatch(t, caller, m.GetId())
	waitLogInOrder(t, host, from, wayOutBound+seatedWithin, "the way out's kick of "+p.Username(), []*regexp.Regexp{
		literal("kicked '" + p.Username() + "' for the proxy to move on"),
	})
	// The kick is read from the log after it happened, so this is at least the time it took.
	if after := time.Since(ended); after < wayOutBound-5*time.Second {
		t.Fatalf("%s was kicked %s after the end of %s, while the fallback list %v of proxy group %s has no "+
			"room: the way out waits for room in every proxy group's list, up to %s", p.Username(),
			after.Round(100*time.Millisecond), m.GetName(), []string{matchesGroup}, standbyGroup, wayOutBound)
	}
	sentOn(t, caller, p, logins)
}

const standbyGroup = "standby"

// standbyProxyGroup creates a proxy group like caller's, whose pod never
// starts, with fallbacks as its list, and waits for the picture to name the
// list; it deletes the group when the test ends. A pod that has never
// reported counts as able to hold players.
func standbyProxyGroup(t *testing.T, caller *corev1.Pod, fallbacks []string) {
	t.Helper()
	var like spawneryv1alpha1.ProxyGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesProxyGroup}, &like); err != nil {
		t.Fatalf("get ProxyGroup %s: %v", matchesProxyGroup, err)
	}
	g := &spawneryv1alpha1.ProxyGroup{}
	g.Namespace, g.Name = testNamespace, standbyGroup
	g.Spec = *like.Spec.DeepCopy()
	g.Spec.Routing.FallbackGroups = fallbacks
	if g.Spec.Expose.ClusterIP != nil {
		g.Spec.Expose.ClusterIP.Address = standbyGroup + ".e2e.test"
	}
	if err := k8s.Create(ctx, g); err != nil {
		t.Fatalf("create ProxyGroup %s: %v", standbyGroup, err)
	}
	t.Cleanup(func() {
		if err := k8s.Delete(ctx, g); err != nil {
			t.Errorf("delete ProxyGroup %s: %v", standbyGroup, err)
			return
		}
		eventually(t, seatedWithin, "the picture to drop "+standbyGroup+"'s fallback list", func() (bool, string) {
			listed := fallbacksOf(networkPicture(t, caller), standbyGroup)
			return listed == nil, fmt.Sprintf("listed: %v", listed)
		})
	})
	eventually(t, 2*time.Minute, "the picture to name "+standbyGroup+"'s fallback list", func() (bool, string) {
		listed := fallbacksOf(networkPicture(t, caller), standbyGroup)
		return slices.Equal(listed, fallbacks), fmt.Sprintf("listed: %v", listed)
	})
}

func fallbacksOf(picture *agentpb.NetworkState, proxyGroup string) []string {
	for _, f := range picture.GetProxyFallbacks() {
		if f.GetProxyGroup() == proxyGroup {
			return f.GetGroups()
		}
	}
	return nil
}

// TestMatchesConnectToAGroupPassesClosedDoors runs the lobby group with two
// servers and asks the operator to connect players to the group: with every
// door closed, one from a match arena is refused UNAVAILABLE and stays, and
// one on a lobby server is answered alreadyThere and stays; with one door
// open, the player from the arena is moved there, past the emptier server
// whose door is closed, and a new login lands there too. The lobby group goes
// back to one server when it ends.
func TestMatchesConnectToAGroupPassesClosedDoors(t *testing.T) {
	caller, gateway := matchesWithClients(t)
	x, y := twoLobbies(t, caller)
	m := startMatch(t, caller)
	t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
	waitOpen(t, caller, m)

	out := joinClient(t, "door_out")
	stay := joinClient(t, "door_stay")
	for _, c := range []*mcjoin.Client{out, stay} {
		inTheLobby(t, caller, c)
	}
	seatFromTheLobby(t, caller, gateway, out, m)
	onServer(t, caller, stay, y)

	t.Cleanup(func() {
		setDoor(t, caller, x, true)
		setDoor(t, caller, y, true)
	})
	setDoor(t, caller, x, false)
	setDoor(t, caller, y, false)
	group := &agentpb.ConnectRequest_Group{Group: matchesLobbyGroup}

	logins := out.Logins()
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{PlayerUuid: out.UUID(), Target: group})
	if e := resp.GetError(); e.GetReason() != agentpb.RequestError_UNAVAILABLE ||
		!strings.Contains(e.GetMessage(), "every server of the group "+matchesLobbyGroup+" has closed its door") {
		t.Fatalf("connect(%s, group %s) with the doors of %s and %s closed was answered %v, want UNAVAILABLE "+
			"naming the closed doors", out.Username(), matchesLobbyGroup, x, y, resp)
	}
	staysOn(t, caller, out, m.GetServer(), logins)
	if out.Dimension() != arenaDimension(m) {
		t.Fatalf("after the refused connect %s is shown %s, want %s's arena: %s", out.Username(), out.Dimension(),
			m.GetName(), sightOf(out))
	}

	stayLogins := stay.Logins()
	resp = askToConnect(t, caller, &agentpb.ConnectRequest{PlayerUuid: stay.UUID(), Target: group})
	if got := resp.GetConnect(); !got.GetAlreadyThere() || got.GetOrdered() || got.GetTarget() != y {
		t.Fatalf("connect(%s, group %s) for a player on %s, with every door of the group closed, was answered "+
			"%v, want alreadyThere on %s: a closed door keeps out new players, not the one already there",
			stay.Username(), matchesLobbyGroup, y, resp, y)
	}
	staysOn(t, caller, stay, y, stayLogins)

	setDoor(t, caller, y, true)
	eventually(t, consoleWithin, x+" emptier than "+y+" in the picture", func() (bool, string) {
		picture := networkPicture(t, caller)
		onX, onY := serverState(picture, x).GetPlayers(), serverState(picture, y).GetPlayers()
		return onX == 0 && onY >= 1, fmt.Sprintf("%s holds %d, %s holds %d", x, onX, y, onY)
	})
	resp = askToConnect(t, caller, &agentpb.ConnectRequest{PlayerUuid: out.UUID(), Target: group})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != y {
		t.Fatalf("connect(%s, group %s) with %s's door closed and %s's open was answered %v, want ordered to %s: "+
			"a group pick passes over a closed door, also when that server has the most free slots",
			out.Username(), matchesLobbyGroup, x, y, resp, y)
	}
	eventually(t, seatedWithin, out.Username()+" moved to "+y, func() (bool, string) {
		connected(t, out)
		p := rosterEntry(networkPicture(t, caller), out.Username())
		if p == nil || p.GetServer() != y || out.Logins() != logins+1 || !out.InPlay() {
			return false, fmt.Sprintf("roster: %v; %s", p, sightOf(out))
		}
		return true, ""
	})

	late := joinClient(t, "door_late")
	inTheLobby(t, caller, late)
	if p := rosterEntry(networkPicture(t, caller), late.Username()); p.GetServer() != y {
		t.Fatalf("%s logged in and landed on %s, want %s: the proxy's own pick passes over %s, the emptier "+
			"server, because its door is closed", late.Username(), p.GetServer(), y, x)
	}
}

// twoLobbies runs the lobby group with two servers until the test ends and
// returns them, both Ready, registered and open.
func twoLobbies(t *testing.T, caller *corev1.Pod) (string, string) {
	t.Helper()
	t.Cleanup(func() {
		// 0 would be omitted from the patch and defaulted back to 300.
		stabilization := scaleGroup(t, matchesLobbyGroup, 1, 1)
		defer scaleGroup(t, matchesLobbyGroup, 1, stabilization)
		eventually(t, serverReplacedWithin, "the "+matchesLobbyGroup+" group back to one Ready server",
			func() (bool, string) {
				var seen []string
				for _, srv := range nonFailedServersInGroup(t, matchesLobbyGroup) {
					seen = append(seen, srv.Name+" "+srv.Status.Phase)
				}
				return len(seen) == 1 && len(readyServersOf(t, matchesLobbyGroup)) == 1, strings.Join(seen, " | ")
			})
	})
	scaleGroup(t, matchesLobbyGroup, 2, -1)
	var lobbies []string
	eventually(t, serverReplacedWithin, "two Ready, registered and open servers in "+matchesLobbyGroup,
		func() (bool, string) {
			lobbies = readyServersOf(t, matchesLobbyGroup)
			if len(lobbies) != 2 {
				return false, fmt.Sprintf("Ready: %v", lobbies)
			}
			picture := networkPicture(t, caller)
			for _, name := range lobbies {
				if listed := serverState(picture, name); listed == nil || !listed.GetRegistered() ||
					listed.GetJoinsClosed() {
					return false, fmt.Sprintf("%s listed as %v", name, listed)
				}
			}
			return true, ""
		})
	slices.Sort(lobbies)
	return lobbies[0], lobbies[1]
}

// scaleGroup sets the group's floor and ceiling to replicas and, unless
// stabilization is negative, its scaleDownStabilizationSeconds, and returns
// the seconds it had before.
func scaleGroup(t *testing.T, group string, replicas, stabilization int32) int32 {
	t.Helper()
	var g spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: group}, &g); err != nil {
		t.Fatalf("get ServerGroup %s: %v", group, err)
	}
	before := g.Spec.Scaling.ScaleDownStabilizationSeconds
	patch := client.MergeFrom(g.DeepCopy())
	g.Spec.Scaling.MinReplicas, g.Spec.Scaling.MaxReplicas = replicas, replicas
	if stabilization >= 0 {
		g.Spec.Scaling.ScaleDownStabilizationSeconds = stabilization
	}
	if err := k8s.Patch(ctx, &g, patch); err != nil {
		t.Fatalf("scale ServerGroup %s to %d: %v", group, replicas, err)
	}
	return before
}

// onServer connects c to server by name, unless it is there, and waits for
// the roster to show it there.
func onServer(t *testing.T, caller *corev1.Pod, c *mcjoin.Client, server string) {
	t.Helper()
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: c.UUID(),
		Target:     &agentpb.ConnectRequest_Server{Server: server},
	})
	if got := resp.GetConnect(); got == nil || got.GetTarget() != server {
		t.Fatalf("connect(%s, server %s) was answered %v", c.Username(), server, resp)
	}
	eventually(t, seatedWithin, c.Username()+" on "+server, func() (bool, string) {
		connected(t, c)
		p := rosterEntry(networkPicture(t, caller), c.Username())
		return p != nil && p.GetServer() == server && c.InPlay(), fmt.Sprintf("roster: %v; %s", p, sightOf(c))
	})
}

// staysOn has c catch up and wants it on server without a new login.
func staysOn(t *testing.T, caller *corev1.Pod, c *mcjoin.Client, server string, logins int) {
	t.Helper()
	caughtUp(t, c)
	p := rosterEntry(networkPicture(t, caller), c.Username())
	if c.Logins() != logins || p == nil || p.GetServer() != server {
		t.Fatalf("%s has %d new login(s) and the roster lists it as %v, want it still on %s: %s", c.Username(),
			c.Logins()-logins, p, server, sightOf(c))
	}
}
