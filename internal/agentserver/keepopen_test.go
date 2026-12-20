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
	"sort"
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/openmatches"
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
