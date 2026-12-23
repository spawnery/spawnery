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

package agentserver

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/openmatches"
	"github.com/spawnery/spawnery/internal/phase"
)

var keptOpen = map[string]string{"spawnery.cloud/kept-open": "true"}

func keepOn(rig *startRig) *Keeper {
	rig.s.opts.Clock = rig.clock.Now
	rig.s.keeper = newKeeper(rig.s)
	return rig.s.keeper
}

func runKeeper(t *testing.T, k *Keeper) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- k.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("Start = %v, want nil on shutdown", err)
		}
	})
}

func keepLook(k *Keeper) {
	k.look(context.Background(), "ns")
	k.wait()
}

func (r *startRig) startsSent() []*agentpb.StartMatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	pods := make([]string, 0, len(r.orders))
	for pod := range r.orders {
		pods = append(pods, pod)
	}
	sort.Strings(pods)
	var out []*agentpb.StartMatch
	for _, pod := range pods {
		for _, msg := range r.orders[pod] {
			if start := msg.GetStartMatch(); start != nil {
				out = append(out, start)
			}
		}
	}
	return out
}

func keptMatch(id string, number int32, state match.State, players int) match.Match {
	m := match.Match{ID: id, Game: "skyduel", Number: number, State: state, MaxPlayers: 12, Attributes: keptOpen}
	for i := range players {
		m.Players = append(m.Players, fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
	}
	return m
}

func wantStarts(t *testing.T, rig *startRig, n int, why string) {
	t.Helper()
	if got := rig.startsSent(); len(got) != n {
		t.Errorf("%d StartMatch orders went out, want %d: %s", len(got), n, why)
	}
}

func TestAKeptGameGetsARoundWithoutAStartMatch(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	k := keepOn(rig)

	keepLook(k)

	starts := rig.startsSent()
	if len(starts) != 1 {
		t.Fatalf("%d StartMatch orders went out, want 1", len(starts))
	}
	if got := starts[0].GetMatch().GetAttributes(); !reflect.DeepEqual(got, keptOpen) {
		t.Errorf("attributes = %v, want exactly %v", got, keptOpen)
	}
	if got := rig.matches.Matches("ns"); len(got) != 1 || got[0].Game != "skyduel" {
		t.Errorf("matches = %+v, want one skyduel round", got)
	}
}

func TestAWaitingRoundBringsNoSecond(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	k := keepOn(rig)

	keepLook(k)
	keepLook(k)

	wantStarts(t, rig, 1, "the first round is still starting, so it waits")
}

func TestARunningRoundBringsTheNext(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Running, 0))
	rig.answer(acceptStarts)

	keepLook(keepOn(rig))

	wantStarts(t, rig, 1, "a running round waits for nobody")
}

func TestAFullOpenRoundBringsTheNext(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 12))
	rig.answer(acceptStarts)

	keepLook(keepOn(rig))

	wantStarts(t, rig, 1, "an open round with 12 of 12 seats has no room")
}

func TestAPluginsOwnOpenRoundCounts(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	pluginsOwn := match.Match{ID: matchOne, Game: "skyduel", Number: 1, State: match.Open, MaxPlayers: 12}
	rig.host("pod-a", "duels-a", pluginsOwn)
	rig.answer(acceptStarts)

	keepLook(keepOn(rig))

	if sent := rig.sentTo("pod-a"); len(sent) != 0 {
		t.Errorf("orders = %v, want none: the plugin's own open round has a free seat", sent)
	}
}

func TestOneStartPerGameInFlight(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	k := keepOn(rig)

	for range 3 {
		k.look(context.Background(), "ns")
	}
	k.wait()

	wantStarts(t, rig, 1, "the first start was still unanswered when the others looked")
}

func TestARefusedStartBacksTheGameOff(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a")
	rig.host("pod-b", "duels-b")
	rig.answer(refuseStarts(agentpb.MatchOutcome_NO_HOST))
	k := keepOn(rig)

	keepLook(k)
	wantStarts(t, rig, 2, "one round of orders, one to each server")

	rig.clock.advance(5 * time.Second)
	keepLook(k)
	wantStarts(t, rig, 2, "5 s after a refused start the game is backed off")

	rig.clock.advance(5 * time.Second)
	keepLook(k)
	wantStarts(t, rig, 4, "10 s after a refused start the game is tried again")

	rig.clock.advance(19 * time.Second)
	keepLook(k)
	wantStarts(t, rig, 4, "the second refusal doubles the wait to 20 s")

	rig.clock.advance(time.Second)
	keepLook(k)
	wantStarts(t, rig, 6, "20 s after the second refusal the game is tried again")
}

// The running keeper looks while its own start is in flight, so the place it
// reserved is missing from that look.
func TestARefusedStartBacksTheGameOffWhileTheKeeperRuns(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a")
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if start := msg.GetStartMatch(); start != nil {
			go func() {
				time.Sleep(20 * time.Millisecond)
				rig.s.handle(context.Background(), logr.Discard(),
					grpcauth.Identity{Namespace: "ns", PodUID: podUID, Role: agent.RoleServer},
					&agentpb.ServerMessage{Message: &agentpb.ServerMessage_MatchOutcome{MatchOutcome: &agentpb.MatchOutcome{
						Id: start.GetId(), Refusal: agentpb.MatchOutcome_NO_HOST,
					}}}, nil)
			}()
		}
		return nil
	})
	runKeeper(t, keepOn(rig))

	if eventually(t, 2*time.Second, func() []*agentpb.StartMatch {
		if got := rig.startsSent(); len(got) >= 2 {
			return got
		}
		return nil
	}) == nil {
		t.Fatalf("%d StartMatch orders, want the first round of 2", len(rig.startsSent()))
	}
	time.Sleep(time.Second)
	wantStarts(t, rig, 2, "the clock stands still, so the refused game stays backed off")
}

func TestAFreedPlaceEndsTheBackoff(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Running, 0))
	rig.answer(acceptStarts)
	k := keepOn(rig)

	keepLook(k)
	wantStarts(t, rig, 0, "duels-a carries its perServer of 1")

	rig.host("pod-a", "duels-a")
	keepLook(k)
	wantStarts(t, rig, 1, "the running match ended and freed a place, which ends the backoff")
}

func TestMaxMatchesCapsTheKeptRounds(t *testing.T) {
	group := skyduelGroup(4)
	group.Spec.Matches.Games[0].OpenMatches = ptr.To(int32(2))
	group.Spec.Matches.Games[0].MaxMatches = ptr.To(int32(1))
	rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	k := keepOn(rig)

	keepLook(k)
	keepLook(k)

	wantStarts(t, rig, 1, "maxMatches 1 caps openMatches 2")
}

func TestOpenMatchesZeroStartsNothing(t *testing.T) {
	group := skyduelGroup(2)
	group.Spec.Matches.Games[0].OpenMatches = ptr.To(int32(0))
	rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	keepLook(keepOn(rig))

	wantStarts(t, rig, 0, "openMatches 0 turns the game's kept rounds off")
}

func TestAConflictingGroupStartsNothing(t *testing.T) {
	younger := skyduelGroup(2)
	younger.CreationTimestamp = metav1.NewTime(commandNow)
	younger.Spec.Matches.Games[0].OpenMatches = ptr.To(int32(2))
	older := matchHost("arena", 2, "skyduel")
	older.CreationTimestamp = metav1.NewTime(commandNow.Add(-time.Hour))
	older.Spec.Matches.Games[0].OpenMatches = ptr.To(int32(0))
	arena := readyServer("arena-a", "arena", "pod-x")
	arena.Spec.Number, arena.Status.Registered = 1, true
	rig := newStartRig(t, younger, matchServer("duels-a", "pod-a", 1), arena)
	if err := rig.s.opts.State.Reader.(client.Client).Create(context.Background(), older); err != nil {
		t.Fatalf("create the older group: %v", err)
	}
	rig.host("pod-a", "duels-a")
	rig.matches.Report("ns", "pod-x", "arena-a", "arena", match.Report{Games: []string{"skyduel"}})
	rig.answer(acceptStarts)

	keepLook(keepOn(rig))

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none: the older group owns skyduel and keeps no round waiting", n)
	}
}

func TestNoStartDuringTheRestartGrace(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents = agent.New(rig.clock.Now, time.Second)
	rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
	rig.agents.MarkServing()
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	k := keepOn(rig)

	keepLook(k)
	wantStarts(t, rig, 0, "duels-b has not reported since the restart")

	rig.host("pod-b", "duels-b")
	keepLook(k)
	wantStarts(t, rig, 1, "every ready server has reported")
}

func TestARoundOnAClosedOrLeavingServerIsNotWaiting(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, rig *startRig, a *spawneryv1alpha1.Server){
		"closed": func(t *testing.T, rig *startRig, _ *spawneryv1alpha1.Server) {
			rig.agents.Connect("pod-a", agent.RoleServer)
			if _, err := rig.agents.ReportAcceptJoins("pod-a", "ns", false, false); err != nil {
				t.Fatalf("close duels-a: %v", err)
			}
		},
		"retiring": func(t *testing.T, rig *startRig, a *spawneryv1alpha1.Server) {
			a.Spec.Retire = true
			if err := rig.s.opts.State.Reader.(client.Client).Update(context.Background(), a); err != nil {
				t.Fatalf("retire duels-a: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := matchServer("duels-a", "pod-a", 1)
			rig := newStartRig(t, skyduelGroup(2), a, matchServer("duels-b", "pod-b", 2))
			rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
			rig.host("pod-b", "duels-b")
			rig.answer(acceptStarts)
			k := keepOn(rig)

			keepLook(k)
			wantStarts(t, rig, 0, "duels-a's open round waits")

			var current spawneryv1alpha1.Server
			if err := rig.s.opts.State.Reader.Get(context.Background(),
				client.ObjectKey{Namespace: "ns", Name: "duels-a"}, &current); err != nil {
				t.Fatalf("get duels-a: %v", err)
			}
			setup(t, rig, &current)
			keepLook(k)

			if starts := rig.startsSent(); len(starts) != 1 || len(rig.sentTo("pod-b")) != 1 {
				t.Errorf("orders = %v to duels-b of %d, want the one StartMatch there", rig.sentTo("pod-b"), len(starts))
			}
		})
	}
}

func TestAnOutdatedServersRoundCountsAsWaiting(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2),
		outdatedMatchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 3))
	rig.host("pod-b", "duels-b")
	rig.answer(acceptStarts)

	keepLook(keepOn(rig))

	wantStarts(t, rig, 0, "a player is sent to an outdated server's open round too")
}

func leaveDuelsA(t *testing.T, rig *startRig, how string) {
	t.Helper()
	c := rig.s.opts.State.Reader.(client.Client)
	var a spawneryv1alpha1.Server
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "duels-a"}, &a); err != nil {
		t.Fatalf("get duels-a: %v", err)
	}
	var err error
	switch how {
	case "retiring":
		a.Spec.Retire = true
		err = c.Update(context.Background(), &a)
	case "draining":
		a.Status.Phase = string(phase.Draining)
		err = c.Status().Update(context.Background(), &a)
	}
	if err != nil {
		t.Fatalf("%s duels-a: %v", how, err)
	}
}

func TestAnEmptyKeptRoundOnALeavingServerEnds(t *testing.T) {
	for _, how := range []string{"retiring", "draining"} {
		t.Run(how, func(t *testing.T) {
			rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
			rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
			rig.host("pod-b", "duels-b")
			rig.answer(answerOrders)
			k := keepOn(rig)
			heard := &heardEnds{}
			rig.matches.Observe(match.Observers{heard, k})

			keepLook(k)
			wantStarts(t, rig, 0, "duels-a's empty round waits")

			leaveDuelsA(t, rig, how)
			keepLook(k)

			if starts := rig.startsSent(); len(starts) != 1 || len(rig.sentTo("pod-b")) != 1 {
				t.Errorf("orders to duels-b = %v, want one StartMatch there", rig.sentTo("pod-b"))
			}
			wantEnds(t, rig, "nobody can join the round on a leaving server, and the roll waits on it", matchOne)
			if got := heard.heard(); !reflect.DeepEqual(got, []match.EndReason{match.EndSurplus}) {
				t.Errorf("ends heard = %v, want surplus once", got)
			}
		})
	}
}

func TestASeatedRoundOnALeavingServerIsNotEnded(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 1))
	rig.host("pod-b", "duels-b")
	rig.answer(answerOrders)
	k := keepOn(rig)

	keepLook(k)
	leaveDuelsA(t, rig, "retiring")
	keepLook(k)

	wantStarts(t, rig, 1, "the seated round on the retiring server waits for nobody new")
	wantEnds(t, rig, "a round with a seat is never ended for this")
}

func TestAnEmptyKeptRoundMovesOffAnOutdatedServer(t *testing.T) {
	rig := newStartRig(t, keptGroup(1),
		outdatedMatchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	rig.host("pod-b", "duels-b")
	rig.answer(answerOrders)
	k := keepOn(rig)
	heard := &heardEnds{}
	rig.matches.Observe(match.Observers{heard, k})

	keepLook(k)
	if starts := rig.startsSent(); len(starts) != 1 || len(rig.sentTo("pod-b")) != 1 {
		t.Fatalf("orders to duels-b = %v, want one StartMatch on the current server", rig.sentTo("pod-b"))
	}
	wantEnds(t, rig, "the old round waits until its replacement does")

	rig.clock.advance(time.Second)
	keepLook(k)

	wantStarts(t, rig, 1, "the replacement waits")
	wantEnds(t, rig, "the outdated round goes, not its newer replacement", matchOne)
	if got := heard.heard(); !reflect.DeepEqual(got, []match.EndReason{match.EndSurplus}) {
		t.Errorf("ends heard = %v, want surplus once", got)
	}
	if got := rig.matches.Matches("ns"); len(got) != 1 || got[0].Server != "duels-b" {
		t.Errorf("matches = %+v, want the one round on duels-b", got)
	}
}

func TestAnOutdatedRoundStaysWhenNoCurrentServerHasAPlace(t *testing.T) {
	rig := newStartRig(t, keptGroup(1),
		outdatedMatchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	var full []match.Match
	for i, id := range []string{matchTwo, matchThree, "44444444-4444-4444-8444-444444444444", "55555555-5555-4555-8555-555555555555"} {
		full = append(full, match.Match{ID: id, Game: "skyduel", Number: int32(i + 2), State: match.Running, MaxPlayers: 12})
	}
	rig.host("pod-b", "duels-b", full...)
	rig.answer(answerOrders)

	keepLook(keepOn(rig))

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none: the current server is full, so the outdated round still waits", n)
	}
}

func TestAMoveOffAnOutdatedServerGoesToCurrentServersOnly(t *testing.T) {
	rig := newStartRig(t, keptGroup(1),
		outdatedMatchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		start := msg.GetStartMatch()
		if start != nil && podUID == "pod-b" {
			return &agentpb.MatchOutcome{Id: start.GetId(), Refusal: agentpb.MatchOutcome_NO_HOST}
		}
		return answerOrders(podUID, msg)
	})
	k := keepOn(rig)

	keepLook(k)
	keepLook(k)

	if starts := rig.startsSent(); len(starts) != 1 || len(rig.sentTo("pod-b")) != 1 {
		t.Errorf("StartMatch orders %d, to duels-b %v; want the one to duels-b", len(starts), rig.sentTo("pod-b"))
	}
	if sent := rig.sentTo("pod-a"); len(sent) != 0 {
		t.Errorf("orders to the outdated duels-a = %v, want none: a move lands on a current server or nowhere", sent)
	}
	wantEnds(t, rig, "nothing was placed for the move, so nothing is surplus")
	k.mu.Lock()
	st := k.states[keptGame{"ns", "skyduel"}]
	k.mu.Unlock()
	if st.Place.Step != 10*time.Second || st.LastFailure != openmatches.WhyAllRefused {
		t.Errorf("state = %+v, want the placement backoff at its first 10 s step after the refusal", st)
	}
}

func TestAnOutdatedRoundStaysWhileItsReplacementIsUnanswered(t *testing.T) {
	rig := newStartRig(t, keptGroup(1),
		outdatedMatchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	rig.host("pod-b", "duels-b")
	k := keepOn(rig)
	var once sync.Once
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if msg.GetStartMatch() != nil && podUID == "pod-b" {
			// A look while duels-b leaves the move unanswered.
			once.Do(func() { k.look(context.Background(), "ns") })
			return nil
		}
		return answerOrders(podUID, msg)
	})

	keepLook(k)

	if got := rig.endsSent(); slices.Contains(got, matchOne) {
		t.Errorf("EndMatch orders for %v: the outdated round was ended before its replacement was taken", got)
	}
	if got := rig.matches.Matches("ns"); len(got) != 1 || got[0].ID != matchOne {
		t.Errorf("matches = %+v, want the outdated round still there once the replacement was given up", got)
	}

	keepLook(k)
	if got := rig.endsSent(); slices.Contains(got, matchOne) {
		t.Errorf("EndMatch orders for %v after a further look, want none for the outdated round", got)
	}
}

func TestAMoveMayPassMaxMatchesByOne(t *testing.T) {
	group := keptGroup(1)
	group.Spec.Matches.Games[0].MaxMatches = ptr.To[int32](1)
	rig := newStartRig(t, group, outdatedMatchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	rig.host("pod-b", "duels-b")
	rig.answer(answerOrders)
	k := keepOn(rig)

	keepLook(k)
	if sent := rig.sentTo("pod-b"); len(sent) != 1 || sent[0].GetStartMatch() == nil {
		t.Fatalf("orders to duels-b = %v, want one StartMatch: the move may pass maxMatches 1 by one", sent)
	}
	rig.clock.advance(time.Second)
	keepLook(k)

	wantEnds(t, rig, "the outdated round ends once its replacement waits", matchOne)
	if got := rig.matches.Matches("ns"); len(got) != 1 || got[0].Server != "duels-b" {
		t.Errorf("matches = %+v, want only the round on duels-b, back at maxMatches", got)
	}
}

func TestARoundWhoseStartIsInFlightIsNotSurplus(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	rig.clock.advance(time.Second)
	if _, err := rig.matches.Reserve("ns", "pod-a", "duels-a", "duels", "skyduel", keptOpen, 12, match.Limits{}); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	rig.answer(answerOrders)

	keepLook(keepOn(rig))

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none: the newest round is still being started", n)
	}
}

func TestARoundWithAnEndStandingIsNotWaiting(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0))
	rig.matches.Ending(matchOne, match.EndRequested)
	rig.answer(answerOrders)

	keepLook(keepOn(rig))

	wantStarts(t, rig, 1, "the round its plugin asked to end takes no player")
	wantEnds(t, rig, "the round already being ended is not ended again")
}

func TestAReportWakesTheKeeper(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.agents.Connect("pod-a", agent.RoleServer)
	rig.answer(acceptStarts)
	runKeeper(t, keepOn(rig))

	first := eventually(t, 2*time.Second, func() []match.Match {
		if got := rig.matches.Matches("ns"); len(got) == 1 {
			return got
		}
		return nil
	})
	if first == nil {
		t.Fatal("the keeper started no round")
	}

	sendReport(rig.s, grpcauth.Identity{
		Namespace: "ns", PodName: "duels-a", PodUID: "pod-a", Group: "duels", Role: agent.RoleServer,
	}, &agentpb.ReportedMatch{
		Id: first[0].ID, Game: "skyduel", Number: first[0].Number, State: agentpb.MatchState_RUNNING,
		MaxPlayers: 12, Attributes: keptOpen,
	})

	if eventually(t, 2*time.Second, func() []*agentpb.StartMatch {
		if got := rig.startsSent(); len(got) == 2 {
			return got
		}
		return nil
	}) == nil {
		t.Errorf("%d StartMatch orders within 2 s of the report, want 2", len(rig.startsSent()))
	}
}

func TestLooksAtANamespaceAreSpacedAndPokesMeet(t *testing.T) {
	g := newLookGate()
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	g.poke("ns")
	if ready, _ := g.due(t0); !reflect.DeepEqual(ready, []string{"ns"}) {
		t.Fatalf("due = %v, want ns: it was never looked at", ready)
	}
	g.looked("ns", t0)
	if ready, next := g.due(t0); ready != nil || !next.IsZero() {
		t.Fatalf("due = %v, %v after the look, want nothing owed", ready, next)
	}

	for range 3 {
		g.poke("ns")
	}
	g.poke("other")
	ready, next := g.due(t0.Add(100 * time.Millisecond))
	if !reflect.DeepEqual(ready, []string{"other"}) || !next.Equal(t0.Add(100*time.Millisecond)) {
		t.Fatalf("due = %v, next %v; want other, due now", ready, next)
	}
	g.looked("other", t0.Add(100*time.Millisecond))
	if _, next := g.due(t0.Add(100 * time.Millisecond)); !next.Equal(t0.Add(lookGap)) {
		t.Fatalf("next = %v, want ns at %v", next, t0.Add(lookGap))
	}
	if _, next := g.due(t0.Add(lookGap + time.Millisecond)); !next.Equal(t0.Add(lookGap + time.Millisecond)) {
		t.Fatalf("next = %v once ns is due, want now so the loop does not sleep past it", next)
	}
	if ready, _ := g.due(t0.Add(lookGap - time.Nanosecond)); ready != nil {
		t.Fatalf("due = %v a moment before the gap ends, want nothing", ready)
	}
	if ready, _ := g.due(t0.Add(lookGap)); !reflect.DeepEqual(ready, []string{"ns"}) {
		t.Fatalf("due = %v when the gap ends, want ns once for its three pokes", ready)
	}
}

func TestTheKeeperSpacesItsLooksAtANamespace(t *testing.T) {
	rig := newStartRig(t, keptGroup(0), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	k := keepOn(rig)
	var mu sync.Mutex
	var looks []time.Time
	k.looking = func(namespace string) {
		mu.Lock()
		defer mu.Unlock()
		if namespace == "ns" {
			looks = append(looks, time.Now())
		}
	}
	runKeeper(t, k)

	for end := time.Now().Add(1200 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		k.poke("ns")
	}
	after := eventually(t, 2*time.Second, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		if len(looks) >= 3 {
			return slices.Clone(looks)
		}
		return nil
	})

	if len(after) < 3 {
		t.Fatalf("%d looks, want at least 3: the start, and the pokes met in later ones", len(after))
	}
	for i := 1; i < len(after); i++ {
		if gap := after[i].Sub(after[i-1]); gap < lookGap-50*time.Millisecond {
			t.Errorf("look %d came %v after the one before, want about %v at least", i+1, gap, lookGap)
		}
	}
}

func eventually[T any](t *testing.T, within time.Duration, probe func() []T) []T {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if got := probe(); got != nil {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	return probe()
}

func TestTheKeeperRunsOnlyOnTheLeader(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2))
	if !keepOn(rig).NeedLeaderElection() {
		t.Error("NeedLeaderElection = false, want true: two keepers would start twice the rounds")
	}
}

func TestSeenCountsTheWaitingRounds(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	k := keepOn(rig)

	keepLook(k)
	keepLook(k)

	got, ok := k.Seen("ns", "skyduel")
	want := openmatches.Seen{Group: "duels", OpenMatches: 1, Waiting: 1}
	if !ok || got != want {
		t.Errorf("Seen = %+v, %v, want %+v", got, ok, want)
	}
	if _, ok := k.Seen("ns", "towers"); ok {
		t.Error("Seen holds a game nobody lists")
	}
}

func answerOrders(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
	if start := msg.GetStartMatch(); start != nil {
		return &agentpb.MatchOutcome{Id: start.GetId(), Ok: true}
	}
	if end := msg.GetEndMatch(); end != nil {
		return &agentpb.MatchOutcome{Id: end.GetId(), Ok: true}
	}
	return nil
}

func (r *startRig) endsSent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, sent := range r.orders {
		for _, msg := range sent {
			if end := msg.GetEndMatch(); end != nil {
				out = append(out, end.GetMatchId())
			}
		}
	}
	sort.Strings(out)
	return out
}

func wantEnds(t *testing.T, rig *startRig, why string, ids ...string) {
	t.Helper()
	sort.Strings(ids)
	if got := rig.endsSent(); !reflect.DeepEqual(got, ids) && (len(got) != 0 || len(ids) != 0) {
		t.Errorf("EndMatch orders for %v, want for %v: %s", got, ids, why)
	}
}

type heardEnds struct {
	mu      sync.Mutex
	reasons []match.EndReason
}

func (h *heardEnds) MatchStarted(match.Match) {}

func (h *heardEnds) MatchEnded(_ match.Match, reason match.EndReason) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reasons = append(h.reasons, reason)
}

func (h *heardEnds) heard() []match.EndReason {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reasons)
}

type keptEvent struct{ kind, name, eventtype, reason, action, note string }

type keptEvents struct {
	mu  sync.Mutex
	got []keptEvent
}

func (r *keptEvents) Eventf(regarding, _ runtime.Object, eventtype, reason, action, note string, args ...interface{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := keptEvent{eventtype: eventtype, reason: reason, action: action, note: fmt.Sprintf(note, args...)}
	if g, ok := regarding.(*spawneryv1alpha1.ServerGroup); ok {
		e.kind, e.name = "ServerGroup", g.Name
	}
	r.got = append(r.got, e)
}

func (r *keptEvents) take() []keptEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}

func keptGroup(openMatches int32) *spawneryv1alpha1.ServerGroup {
	group := skyduelGroup(4)
	group.Spec.Matches.Games[0].OpenMatches = ptr.To(openMatches)
	return group
}

func TestLoweringOpenMatchesEndsTheEmptyMarkedRounds(t *testing.T) {
	rig := newStartRig(t, keptGroup(0), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Starting, 0))
	rig.answer(answerOrders)
	k := keepOn(rig)
	heard := &heardEnds{}
	rig.matches.Observe(match.Observers{heard, k})

	keepLook(k)

	wantEnds(t, rig, "openMatches 0 leaves no marked empty round waiting", matchOne, matchTwo)
	wantStarts(t, rig, 0, "the game has more rounds waiting than it wants")
	if got := heard.heard(); !reflect.DeepEqual(got, []match.EndReason{match.EndSurplus, match.EndSurplus}) {
		t.Errorf("ends heard = %v, want surplus twice", got)
	}
	if got := rig.matches.Matches("ns"); len(got) != 0 {
		t.Errorf("matches = %+v, want none once the ends are answered", got)
	}
}

func TestASurplusEndsTheNewestFirst(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	oldest := keptMatch(matchThree, 3, match.Open, 0)
	middle := keptMatch(matchTwo, 2, match.Open, 0)
	newest := keptMatch(matchOne, 1, match.Open, 0)
	rig.host("pod-a", "duels-a", oldest)
	rig.clock.advance(time.Second)
	rig.host("pod-a", "duels-a", oldest, middle)
	rig.clock.advance(time.Second)
	rig.host("pod-a", "duels-a", oldest, middle, newest)
	rig.answer(answerOrders)

	keepLook(keepOn(rig))

	wantEnds(t, rig, "the round the registry held first is the one kept, whatever its number", matchOne, matchTwo)
	if got := rig.matches.Matches("ns"); len(got) != 1 || got[0].ID != matchThree {
		t.Errorf("matches = %+v, want only skyduel-3, the oldest", got)
	}
}

func TestTheKeeperEndsTheEmptyRoundNotTheOneWithBeyondSeats(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	empty := keptMatch(matchTwo, 2, match.Open, 0)
	crowded := keptMatch(matchOne, 1, match.Open, 0)
	crowded.Beyond = []string{seatedAlice}
	rig.host("pod-a", "duels-a", empty)
	rig.clock.advance(time.Second)
	rig.host("pod-a", "duels-a", empty, crowded)
	rig.answer(answerOrders)

	keepLook(keepOn(rig))

	wantEnds(t, rig, "the round the registry held last has beyond players, so the empty one goes", matchTwo)
	if got := rig.matches.Matches("ns"); len(got) != 1 || got[0].ID != matchOne {
		t.Errorf("matches = %+v, want only skyduel-1, the one with beyond seats", got)
	}
}

func TestStillEndableKeepsARoundWithBeyondSeats(t *testing.T) {
	rig := newStartRig(t, keptGroup(0), matchServer("duels-a", "pod-a", 1))
	crowded := keptMatch(matchOne, 1, match.Open, 0)
	crowded.Beyond = []string{seatedAlice}
	rig.host("pod-a", "duels-a", crowded, keptMatch(matchTwo, 2, match.Open, 0))
	k := keepOn(rig)

	for id, want := range map[string]bool{matchOne: false, matchTwo: true} {
		m, ok := rig.matches.Find("ns", id)
		if !ok {
			t.Fatalf("match %s is not in the registry", id)
		}
		if got := k.stillEndable(context.Background(), m); got != want {
			t.Errorf("stillEndable(%s) = %v, want %v", id, got, want)
		}
	}
}

func TestASeatedOrUnmarkedRoundIsNeverSurplus(t *testing.T) {
	rig := newStartRig(t, keptGroup(0), matchServer("duels-a", "pod-a", 1))
	pluginsOwn := match.Match{ID: matchTwo, Game: "skyduel", Number: 2, State: match.Open, MaxPlayers: 12}
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 1), pluginsOwn)
	rig.answer(answerOrders)

	keepLook(keepOn(rig))

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none: one round has a seat, the other is the plugin's own", n)
	}
}

func TestARoundSeatedBeforeItsEndIsKept(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.answer(answerOrders)
	k := keepOn(rig)
	endNow := func(id string) {
		k.busy.Add(1)
		k.endSurplus(context.Background(), logr.Discard(), "ns", id)
	}

	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 0))
	endNow(matchTwo)
	wantEnds(t, rig, "an empty skyduel-2 decided surplus is ended", matchTwo)

	// Decided surplus while empty; a player took a seat before its end went out.
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchThree, 3, match.Open, 1))
	endNow(matchThree)

	wantEnds(t, rig, "skyduel-3 has a seat now", matchTwo)
	if rig.matches.EndStanding(matchThree) {
		t.Error("the surplus mark on skyduel-3 stands, want it taken back")
	}

	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchThree, 3, match.Running, 0))
	endNow(matchThree)
	wantEnds(t, rig, "skyduel-3 runs now, so it waits for nobody", matchTwo)
}

func TestARoundSeatedWhileItsSeatIsInFlightIsKept(t *testing.T) {
	rig := newSeatRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.agents.Connect("pod-a", agent.RoleServer)
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 0))
	rig.online(t, "lobby-a")
	asked := make(chan *agentpb.SeatPlayer, 1)
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		asked <- order
		return podUID, nil
	})
	k := keepOn(rig.startRig)
	endNow := func() {
		k.busy.Add(1)
		k.endSurplus(context.Background(), logr.Discard(), "ns", matchTwo)
	}

	answered := make(chan *agentpb.CloudResponse, 1)
	go func() { answered <- askSeat(rig.s, proxyCaller, byMatch(matchTwo)) }()
	order := <-asked
	endNow()
	wantEnds(t, rig.startRig, "a seat order for skyduel-2 is out and unanswered")

	rig.s.handle(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodUID: "pod-a", Role: agent.RoleServer},
		&agentpb.ServerMessage{Message: &agentpb.ServerMessage_SeatOutcome{
			SeatOutcome: &agentpb.SeatOutcome{Id: order.GetId(), Ok: true},
		}}, nil)
	if got := (<-answered).GetConnect(); got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want alice seated in skyduel-2", got)
	}
	endNow()
	wantEnds(t, rig.startRig, "the seat in skyduel-2 is granted and no report lists it yet")

	caller := grpcauth.Identity{Namespace: "ns", PodName: "duels-a", PodUID: "pod-a", Group: "duels", Role: agent.RoleServer}
	reportedRound := func(id string, number int32, players ...string) *agentpb.ReportedMatch {
		return &agentpb.ReportedMatch{
			Id: id, Game: "skyduel", Number: number, State: agentpb.MatchState_OPEN, MaxPlayers: 12,
			Attributes: keptOpen, Players: players,
		}
	}
	sendReport(rig.s, caller, reportedRound(matchOne, 1), reportedRound(matchTwo, 2, seatedAlice))
	sendReport(rig.s, caller, reportedRound(matchOne, 1), reportedRound(matchTwo, 2))
	endNow()
	wantEnds(t, rig.startRig, "alice left skyduel-2 again, and a report says so", matchTwo)
}

func refuseEnds(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
	if end := msg.GetEndMatch(); end != nil {
		return &agentpb.MatchOutcome{Id: end.GetId(), Refusal: agentpb.MatchOutcome_SHUTTING_DOWN}
	}
	return nil
}

func TestASurplusEndThatDidNotLandIsSentAgain(t *testing.T) {
	for name, c := range map[string]struct {
		live  bool
		reply func(string, *agentpb.OperatorToServer) *agentpb.MatchOutcome
		first []string
	}{
		"unanswered":  {live: true, reply: acceptStarts, first: []string{matchTwo}},
		"refused":     {live: true, reply: refuseEnds, first: []string{matchTwo}},
		"stream gone": {live: false, reply: acceptStarts},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 0))
			rig.answer(c.reply)
			rig.fan.mu.Lock()
			rig.fan.live["pod-a"] = c.live
			rig.fan.mu.Unlock()
			k := keepOn(rig)
			heard := &heardEnds{}
			rig.matches.Observe(match.Observers{heard, k})

			keepLook(k)
			wantEnds(t, rig, "skyduel-2 is surplus; its end does not land", c.first...)
			if !rig.matches.EndStanding(matchTwo) {
				t.Fatal("the surplus mark on skyduel-2 is gone after an end that did not land")
			}

			rig.fan.mu.Lock()
			rig.fan.live["pod-a"] = true
			rig.fan.mu.Unlock()
			rig.answer(acceptStarts)
			// skyduel-1 runs now, so skyduel-2 alone is no longer beyond openMatches.
			rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Running, 0), keptMatch(matchTwo, 2, match.Open, 0))
			keepLook(k)
			wantEnds(t, rig, "the surplus mark on skyduel-2 still stands", append(c.first, matchTwo)...)
			wantStarts(t, rig, 1, "skyduel-2 is being ended, so it takes no player and does not wait")

			rig.answer(answerOrders)
			keepLook(k)
			wantEnds(t, rig, "the end is sent again, and answered this time", append(c.first, matchTwo, matchTwo)...)
			wantStarts(t, rig, 1, "the replacement waits")
			if got := heard.heard(); !reflect.DeepEqual(got, []match.EndReason{match.EndSurplus}) {
				t.Errorf("ends heard = %v, want surplus once", got)
			}

			keepLook(k)
			wantStarts(t, rig, 1, "with skyduel-2 gone, the replacement still waits")
		})
	}
}

func TestASeatGrantedWhileTheSurplusEndLooksIsKept(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 0))
	rig.answer(answerOrders)
	k := keepOn(rig)
	if !rig.s.seats.ask(matchTwo, rig.matches.EndStanding) {
		t.Fatal("a seat in skyduel-2 was not asked before any end stood")
	}
	// The grant and the report the agent sends right behind it land between
	// the keeper's two looks at skyduel-2.
	k.betweenChecks = func() {
		rig.s.seats.answered("pod-a", matchTwo, true)
		rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 1))
		rig.s.seats.reported("pod-a")
	}

	k.busy.Add(1)
	k.endSurplus(context.Background(), logr.Discard(), "ns", matchTwo)

	wantEnds(t, rig, "skyduel-2 seated a player while its end was being decided")
	if rig.matches.EndStanding(matchTwo) {
		t.Error("the surplus mark on skyduel-2 stands, want it taken back")
	}
}

func TestAReSendForARoundKeptSinceTheLookSendsNothing(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 1))
	rig.answer(answerOrders)
	k := keepOn(rig)
	// The look read skyduel-2's surplus mark; an earlier end then found the
	// seat, took the mark back and left k.ending before this look claimed it.
	k.mu.Lock()
	k.ending[matchTwo] = true
	k.mu.Unlock()

	k.busy.Add(1)
	k.resendSurplus(context.Background(), logr.Discard(), "ns", matchTwo)

	wantEnds(t, rig, "skyduel-2 has no surplus mark any more")
	if _, ok := rig.matches.Find("ns", matchTwo); !ok {
		t.Error("skyduel-2 left the registry, want it kept")
	}
}

func TestTargetGamePassesOverARoundBeingEnded(t *testing.T) {
	rig := newSeatRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a",
		keptMatch(matchOne, 1, match.Open, 2), keptMatch(matchTwo, 2, match.Open, 0))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)
	rig.matches.Ending(matchOne, match.EndSurplus)

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); got.GetMatch() != matchTwo {
		t.Errorf("answer = %v, want alice seated in skyduel-2", resp.GetResult())
	}
	for _, order := range rig.seatOrders() {
		if order.GetMatchId() == matchOne {
			t.Errorf("a seat was asked in skyduel-1, whose end stands")
		}
	}

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_REFUSED, "being ended")
}

func TestALateReportAfterTheGraceEndsTheSurplus(t *testing.T) {
	rig := newStartRig(t, keptGroup(1), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents = agent.New(rig.clock.Now, time.Second)
	rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
	rig.agents.MarkServing()
	rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Open, 0), keptMatch(matchTwo, 2, match.Open, 0))
	rig.answer(answerOrders)
	k := keepOn(rig)

	keepLook(k)
	wantEnds(t, rig, "duels-b has not reported since the restart")

	rig.clock.advance(phase.ReconnectGrace)
	rig.host("pod-b", "duels-b", keptMatch(matchThree, 3, match.Open, 0))
	keepLook(k)

	wantEnds(t, rig, "three rounds wait for one wanted, the newest go", matchThree, matchTwo)
	wantStarts(t, rig, 0, "one round still waits")
}

func notOpened(name, wait string) keptEvent {
	return keptEvent{"ServerGroup", "duels", "Warning", "MatchNotOpened", "KeepOpen",
		"match " + name + " was still starting when its server ended it; " +
			"the operator starts the next round of skyduel in " + wait}
}

func keptRound(t *testing.T, rig *startRig) match.Match {
	t.Helper()
	got := rig.matches.Matches("ns")
	if len(got) != 1 {
		t.Fatalf("matches = %+v, want the one round the keeper started", got)
	}
	return got[0]
}

func TestAMarkedRoundEndedStillStartingBacksTheGameOff(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(answerOrders)
	rec := &keptEvents{}
	rig.s.opts.Recorder = rec
	k := keepOn(rig)
	rig.matches.Observe(k)

	keepLook(k)
	wantStarts(t, rig, 1, "the first round")
	rig.host("pod-a", "duels-a")

	rig.clock.advance(30 * time.Second)
	keepLook(k)
	wantStarts(t, rig, 1, "30 s after a round ended before it opened")
	if got := rec.take(); !reflect.DeepEqual(got, []keptEvent{notOpened("skyduel-1", "1m0s")}) {
		t.Errorf("events = %+v, want the one Warning for the end", got)
	}

	rig.clock.advance(30 * time.Second)
	keepLook(k)
	wantStarts(t, rig, 2, "a minute after the round ended before it opened")
	rig.host("pod-a", "duels-a")

	rig.clock.advance(2*time.Minute - time.Second)
	keepLook(k)
	wantStarts(t, rig, 2, "the second round that never opened doubles the wait to 2 min")
	if got := rec.take(); !reflect.DeepEqual(got, []keptEvent{notOpened("skyduel-1", "2m0s")}) {
		t.Errorf("events = %+v, want the one Warning for the second end", got)
	}

	rig.clock.advance(time.Second)
	keepLook(k)
	wantStarts(t, rig, 3, "2 min after the second end")
}

func TestAnOpenedMarkedRoundResetsTheHostBackoff(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(answerOrders)
	rec := &keptEvents{}
	rig.s.opts.Recorder = rec
	k := keepOn(rig)
	rig.matches.Observe(k)

	keepLook(k)
	rig.host("pod-a", "duels-a")
	rig.clock.advance(time.Minute)
	keepLook(k)
	wantStarts(t, rig, 2, "a minute after the first round ended before it opened")

	opened := keptRound(t, rig)
	opened.State = match.Open
	rig.host("pod-a", "duels-a", opened)
	keepLook(k)
	opened.State = match.Running
	rig.host("pod-a", "duels-a", opened)
	keepLook(k)
	wantStarts(t, rig, 3, "the opened round runs, so the next starts at once")
	rec.take()

	rig.host("pod-a", "duels-a", opened)
	rig.clock.advance(time.Minute - time.Second)
	keepLook(k)
	wantStarts(t, rig, 3, "the next round ended before it opened")
	if got := rec.take(); len(got) != 1 || got[0] != notOpened("skyduel-2", "1m0s") {
		t.Errorf("events = %+v, want one Warning that waits 1 min again", got)
	}
	rig.clock.advance(time.Second)
	keepLook(k)
	wantStarts(t, rig, 4, "a round that opened reset the wait to 1 min")
}

func TestOnlyAFinishedStartingRoundBacksOff(t *testing.T) {
	unmarked := keptMatch(matchOne, 1, match.Starting, 0)
	unmarked.Attributes = nil
	for name, c := range map[string]struct {
		m       match.Match
		reason  match.EndReason
		backoff bool
	}{
		"finished while starting": {keptMatch(matchOne, 1, match.Starting, 0), match.EndFinished, true},
		"surplus":                 {keptMatch(matchOne, 1, match.Starting, 0), match.EndSurplus, false},
		"by request":              {keptMatch(matchOne, 1, match.Starting, 0), match.EndRequested, false},
		"retired":                 {keptMatch(matchOne, 1, match.Starting, 0), match.EndRetired, false},
		"server lost":             {keptMatch(matchOne, 1, match.Starting, 0), match.EndServerLost, false},
		"finished once open":      {keptMatch(matchOne, 1, match.Open, 0), match.EndFinished, false},
		"finished unmarked":       {unmarked, match.EndFinished, false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a")
			rig.answer(answerOrders)
			rec := &keptEvents{}
			rig.s.opts.Recorder = rec
			k := keepOn(rig)
			c.m.Namespace, c.m.Server, c.m.Group = "ns", "duels-a", "duels"

			k.MatchEnded(c.m, c.reason)
			keepLook(k)

			if c.backoff {
				wantStarts(t, rig, 0, "the game is backed off")
				if got := rec.take(); len(got) != 1 {
					t.Errorf("events = %+v, want one Warning", got)
				}
				return
			}
			wantStarts(t, rig, 1, "nothing backs the game off")
			if got := rec.take(); len(got) != 0 {
				t.Errorf("events = %+v, want none", got)
			}
		})
	}
}

func keptStarts() float64 {
	return testutil.ToFloat64(MatchesKeptOpen.WithLabelValues("ns", "skyduel"))
}

func TestAKeptStartIsCounted(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(4), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	k := keepOn(rig)
	before := keptStarts()

	keepLook(k)
	if got := keptStarts() - before; got != 1 {
		t.Errorf("kept-open counter rose by %v after the keeper's start, want 1", got)
	}

	askStartMatch(rig.s, proxyCaller, "skyduel", nil)
	if got := keptStarts() - before; got != 1 {
		t.Errorf("kept-open counter rose by %v after a plugin's startMatch too, want it unchanged at 1", got)
	}

	keepLook(k)
	wantStarts(t, rig, 2, "the plugin's round waits, so the keeper added no second")
	if got := keptStarts() - before; got != 1 {
		t.Errorf("kept-open counter rose by %v, want 1", got)
	}
}

func TestARefusedKeptStartIsNotCounted(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(refuseStarts(agentpb.MatchOutcome_NO_HOST))
	before := keptStarts()

	keepLook(keepOn(rig))

	wantStarts(t, rig, 1, "one try")
	if got := keptStarts() - before; got != 0 {
		t.Errorf("kept-open counter rose by %v for a refused start, want 0", got)
	}
}

func TestSeenTurnsShortAfterSixtySeconds(t *testing.T) {
	short := func(t *testing.T, k *Keeper) openmatches.Why {
		t.Helper()
		seen, ok := k.Seen("ns", "skyduel")
		if !ok {
			t.Fatal("Seen holds nothing for skyduel after a look")
		}
		return seen.Short
	}

	t.Run("every server at perServer", func(t *testing.T) {
		group := skyduelGroup(1)
		group.Spec.Matches.SpareMatches = ptr.To(int32(0))
		rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1))
		rig.host("pod-a", "duels-a", keptMatch(matchOne, 1, match.Running, 0))
		rig.answer(acceptStarts)
		k := keepOn(rig)

		keepLook(k)
		rig.clock.advance(60 * time.Second)
		keepLook(k)
		if got := short(t, k); got != "" {
			t.Errorf("Short = %q at +60 s, want none", got)
		}

		rig.clock.advance(time.Second)
		keepLook(k)
		if got := short(t, k); got != openmatches.WhyNoFreePlace {
			t.Errorf("Short = %q at +61 s, want %q", got, openmatches.WhyNoFreePlace)
		}
	})

	t.Run("every try refused", func(t *testing.T) {
		rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
		rig.host("pod-a", "duels-a")
		rig.answer(refuseStarts(agentpb.MatchOutcome_NO_HOST))
		k := keepOn(rig)

		keepLook(k)
		rig.clock.advance(60 * time.Second)
		keepLook(k)
		if got := short(t, k); got != "" {
			t.Errorf("Short = %q at +60 s, want none", got)
		}

		rig.clock.advance(time.Second)
		keepLook(k)
		if got := short(t, k); got != openmatches.WhyAllRefused {
			t.Errorf("Short = %q at +61 s, want %q", got, openmatches.WhyAllRefused)
		}
	})
}
