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
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
)

const (
	keptOpenMarker = "spawnery.cloud/kept-open"
	keptOpenWithin = 2 * time.Minute
	// Past the keeper's look every 10 s, so a picture that holds this long
	// shows it started nothing more.
	keptOpenHold = 15 * time.Second
)

// TestMatchesKeptOpen sets skyduel to keep one round waiting with one seat a
// round: the operator starts a marked round, starts the next once the plugin
// sets that one running and again once a player fills the next, and ends the
// empty marked round as surplus when openMatches goes back to 0, leaving the
// running and the full one.
func TestMatchesKeptOpen(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}
	joinPath, err := exec.LookPath("spawnery-join")
	if err != nil {
		t.Fatalf("spawnery-join not on PATH (%v); the dev shell carries it, run this through nix develop", err)
	}

	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)
	waitForTheWayIn(t)
	endEveryMatch(t, caller)

	since := time.Now()
	patchSkyduel(t, func(g *spawneryv1alpha1.GameSpec) {
		g.OpenMatches = ptr.To[int32](1)
		g.MaxPlayers = 1
	})
	t.Cleanup(func() {
		patchSkyduel(t, func(g *spawneryv1alpha1.GameSpec) {
			g.OpenMatches = ptr.To[int32](0)
			g.MaxPlayers = 4
		})
		endEveryKeptRound(t, caller)
	})

	var first *agentpb.MatchState
	eventually(t, keptOpenWithin, "the operator to start a marked "+matchesGame+" round and the stand-in to open it",
		func() (bool, string) {
			rounds := keptRounds(t, caller, 1).GetMatches()
			if len(rounds) == 0 {
				return false, "no match listed"
			}
			if rounds[0].GetState() != agentpb.MatchState_OPEN {
				return false, rounds[0].GetName() + " is " + rounds[0].GetState().String()
			}
			first = rounds[0]
			return true, ""
		})
	if first.GetMaxPlayers() != 1 {
		t.Fatalf("%s has %d seats, want the 1 of the patched maxPlayers", first.GetName(), first.GetMaxPlayers())
	}
	waitSkyduelStatus(t, 1, 1, true)
	roundsHold(t, caller, 1, 1)
	matchEvent(t, since, consoleWithin, "MatchStarted", "StartMatch", first.GetName(),
		fmt.Sprintf("match %s of %s started to keep a round waiting", first.GetName(), matchesGame),
		"Server/"+first.GetServer())

	from := serverLogLen(t, first.GetServer())
	serverConsoleIn(t, first.GetServer(), "standin running "+first.GetId())
	said := waitLogInOrder(t, first.GetServer(), from, consoleWithin, "the stand-in's answer to running "+first.GetId(),
		[]*regexp.Regexp{regexp.MustCompile(`running match=` + regexp.QuoteMeta(first.GetId()) + `( unknown)?`)})
	if said[0][1] != "" {
		t.Fatalf("the stand-in on %s knows no match %s, so it set nothing running", first.GetServer(), first.GetId())
	}
	var second *agentpb.MatchState
	eventually(t, keptOpenWithin, first.GetName()+" RUNNING and a second marked round open", func() (bool, string) {
		picture := keptRounds(t, caller, 2)
		f := roundByID(t, picture, first)
		if f.GetState() != agentpb.MatchState_RUNNING {
			return false, first.GetName() + " is " + f.GetState().String()
		}
		next := otherRound(picture, first)
		if next == nil {
			return false, "no second round listed"
		}
		if next.GetState() != agentpb.MatchState_OPEN {
			return false, next.GetName() + " is " + next.GetState().String()
		}
		second = next
		return true, ""
	})
	roundsHold(t, caller, 2, 1)

	const username = "keptopen"
	before := connectionCounts(t, username)
	player := startHeldJoin(t, joinPath, username, 10*time.Minute)
	defer player.stop()
	gateway, uuid := onALobbyServer(t, caller, player, before)
	seatByGame(t, caller, second, gateway, username, uuid, 1)

	var third *agentpb.MatchState
	eventually(t, keptOpenWithin, "a third marked round open beside the full "+second.GetName(), func() (bool, string) {
		picture := keptRounds(t, caller, 3)
		roundByID(t, picture, first)
		if s := roundByID(t, picture, second); !slices.Equal(s.GetPlayers(), []string{uuid}) {
			t.Fatalf("%s lists %v, want only %s, seated in it", second.GetName(), s.GetPlayers(), username)
		}
		next := otherRound(picture, first, second)
		if next == nil {
			return false, "no third round listed"
		}
		if next.GetState() != agentpb.MatchState_OPEN {
			return false, next.GetName() + " is " + next.GetState().String()
		}
		third = next
		return true, ""
	})
	roundsHold(t, caller, 3, 1)

	since = time.Now()
	patchSkyduel(t, func(g *spawneryv1alpha1.GameSpec) { g.OpenMatches = ptr.To[int32](0) })
	eventually(t, keptOpenWithin, "the empty "+third.GetName()+" to end as surplus", func() (bool, string) {
		picture := keptRounds(t, caller, 3)
		roundByID(t, picture, first)
		roundByID(t, picture, second)
		if t3 := matchByID(picture, third.GetId()); t3 != nil {
			return false, third.GetName() + " still listed as " + t3.GetState().String()
		}
		return true, ""
	})
	matchEvent(t, since, consoleWithin, "MatchEnded", "EndMatchSurplus", third.GetName(),
		fmt.Sprintf("match %s of %s ended: surplus", third.GetName(), matchesGame), "Server/"+third.GetServer())
	roundsHold(t, caller, 2, 0)
	waitSkyduelStatus(t, 0, 0, false)
}

func patchSkyduel(t *testing.T, edit func(*spawneryv1alpha1.GameSpec)) {
	t.Helper()
	patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) {
		for i := range spec.Matches.Games {
			if spec.Matches.Games[i].Name == matchesGame {
				edit(&spec.Matches.Games[i])
				return
			}
		}
		t.Fatalf("ServerGroup %s lists no game %s", matchesGroup, matchesGame)
	})
}

// keptRounds returns the network picture and fails the test on more than
// most matches in it, on a match of another game, or on one without the
// marker: nothing but the operator starts a match here.
func keptRounds(t *testing.T, caller *corev1.Pod, most int) *agentpb.NetworkState {
	t.Helper()
	picture := networkPicture(t, caller)
	rounds := picture.GetMatches()
	var seen []string
	for _, m := range rounds {
		seen = append(seen, fmt.Sprintf("%s (%s) %s on %s, attributes %v, players %v", m.GetName(), m.GetId(),
			m.GetState(), m.GetServer(), m.GetAttributes(), m.GetPlayers()))
	}
	for _, m := range rounds {
		if m.GetGame() != matchesGame {
			t.Fatalf("the picture lists a match of %s, which nothing here starts: %s", m.GetGame(), strings.Join(seen, " | "))
		}
		if m.GetAttributes()[keptOpenMarker] != "true" {
			t.Fatalf("%s carries no %s: \"true\", but only the operator starts a round here: %s",
				m.GetName(), keptOpenMarker, strings.Join(seen, " | "))
		}
	}
	if len(rounds) > most {
		t.Fatalf("the picture lists %d matches, want at most %d: the operator started more than one "+
			"waiting round asks for: %s", len(rounds), most, strings.Join(seen, " | "))
	}
	return picture
}

// roundByID fails the test if want has left the picture.
func roundByID(t *testing.T, picture *agentpb.NetworkState, want *agentpb.MatchState) *agentpb.MatchState {
	t.Helper()
	m := matchByID(picture, want.GetId())
	if m == nil {
		t.Fatalf("%s (%s) left the picture: an end as surplus takes only an empty waiting round", want.GetName(), want.GetId())
	}
	return m
}

func otherRound(picture *agentpb.NetworkState, known ...*agentpb.MatchState) *agentpb.MatchState {
	for _, m := range picture.GetMatches() {
		if !slices.ContainsFunc(known, func(k *agentpb.MatchState) bool { return k.GetId() == m.GetId() }) {
			return m
		}
	}
	return nil
}

// roundsHold waits for the picture to list exactly n rounds and the status
// waiting of skyduel, both unchanged for keptOpenHold.
func roundsHold(t *testing.T, caller *corev1.Pod, n int, waiting int32) {
	t.Helper()
	eventuallyStable(t, matchStatusWithin+keptOpenHold, keptOpenHold,
		fmt.Sprintf("%d rounds listed and %s's status showing %d waiting", n, matchesGame, waiting),
		func() (bool, string) {
			if listed := len(keptRounds(t, caller, n).GetMatches()); listed != n {
				return false, fmt.Sprintf("%d rounds listed", listed)
			}
			status, detail := skyduelStatus(t)
			if status == nil || status.Waiting != waiting {
				return false, detail
			}
			return true, ""
		})
}

// waitSkyduelStatus waits for duels' status.games to show skyduel with
// openMatches and waiting, and for its MatchesWaiting condition to be True
// as asked, or absent when no game keeps rounds waiting.
func waitSkyduelStatus(t *testing.T, openMatches, waiting int32, kept bool) {
	t.Helper()
	eventually(t, matchStatusWithin, fmt.Sprintf("%s's status to show %s with openMatches %d and %d waiting",
		matchesGroup, matchesGame, openMatches, waiting), func() (bool, string) {
		status, detail := skyduelStatus(t)
		if status == nil || status.OpenMatches != openMatches || status.Waiting != waiting {
			return false, detail
		}
		var g spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
			return false, err.Error()
		}
		c := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionMatchesWaiting)
		switch {
		case !kept && c != nil:
			return false, fmt.Sprintf("MatchesWaiting %s %s: %s, want none", c.Status, c.Reason, c.Message)
		case kept && c == nil:
			return false, "no MatchesWaiting condition"
		case kept && (c.Status != metav1.ConditionTrue || c.Reason != spawneryv1alpha1.ReasonWaitingAsAsked):
			return false, fmt.Sprintf("MatchesWaiting %s %s: %s", c.Status, c.Reason, c.Message)
		}
		return true, ""
	})
}

func skyduelStatus(t *testing.T) (*spawneryv1alpha1.GameStatus, string) {
	t.Helper()
	var g spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
		return nil, err.Error()
	}
	for i := range g.Status.Games {
		if g.Status.Games[i].Name == matchesGame {
			return &g.Status.Games[i], fmt.Sprintf("status.games %+v", g.Status.Games)
		}
	}
	return nil, fmt.Sprintf("status.games %+v lists no %s", g.Status.Games, matchesGame)
}

// endEveryKeptRound ends every listed match until none is listed for
// keptOpenHold, so a surplus end landing first or a start the keeper made
// with the old spec leaves nothing behind.
func endEveryKeptRound(t *testing.T, caller *corev1.Pod) {
	t.Helper()
	eventuallyStable(t, 30*time.Second+keptOpenHold, keptOpenHold, "no match listed", func() (bool, string) {
		listed := networkPicture(t, caller).GetMatches()
		var refused []string
		for _, m := range listed {
			s := openProxySession(t, caller)
			resp := s.ask(t, &agentpb.CloudRequest{
				Request: &agentpb.CloudRequest_EndMatch{EndMatch: &agentpb.EndMatchRequest{MatchId: m.GetId()}},
			})
			s.close()
			if resp.GetEndMatch() == nil && resp.GetError().GetReason() != agentpb.RequestError_NOT_FOUND {
				refused = append(refused, fmt.Sprintf("%s: %v", m.GetName(), resp.GetError()))
			}
		}
		if len(listed) > 0 {
			return false, fmt.Sprintf("%d listed; refused ends: %v", len(listed), refused)
		}
		return true, ""
	})
}
