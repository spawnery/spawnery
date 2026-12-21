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
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/controller"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/openmatches"
	"github.com/spawnery/spawnery/internal/phase"
)

const matchThree = "33333333-3333-4333-8333-333333333333"

func names(cands []placeCandidate) []string {
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.Name
	}
	return out
}

func TestPlacementFillsTheFullestServerFirst(t *testing.T) {
	got := placementOrder([]placeCandidate{
		{Name: "duels-a", Number: 1, Matches: 0},
		{Name: "duels-b", Number: 2, Matches: 2},
		{Name: "duels-c", Number: 3, Matches: 1},
	})

	if want := []string{"duels-b", "duels-c", "duels-a"}; !reflect.DeepEqual(names(got), want) {
		t.Errorf("order = %v, want %v", names(got), want)
	}
}

func TestPlacementBreaksTiesByNumberThenName(t *testing.T) {
	for _, c := range []struct {
		cands []placeCandidate
		want  []string
	}{
		{
			[]placeCandidate{{Name: "duels-c", Number: 2}, {Name: "duels-z", Number: 0}, {Name: "duels-a", Number: 1}},
			[]string{"duels-a", "duels-c", "duels-z"},
		},
		{
			[]placeCandidate{{Name: "duels-b"}, {Name: "duels-a"}},
			[]string{"duels-a", "duels-b"},
		},
	} {
		if got := names(placementOrder(c.cands)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("order = %v, want %v", got, c.want)
		}
	}
}

// The tries are counted where the orders go out: a server that fills up or
// loses its stream before its turn costs none.
func TestPlacementOrdersEveryCandidate(t *testing.T) {
	var cands []placeCandidate
	for i := range 5 {
		cands = append(cands, placeCandidate{Name: fmt.Sprintf("duels-%d", i), Number: int32(i + 1)})
	}

	want := []string{"duels-0", "duels-1", "duels-2", "duels-3", "duels-4"}
	if got := names(placementOrder(cands)); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestAnExhaustedServerIsAskedLast(t *testing.T) {
	got := placementOrder([]placeCandidate{
		{Name: "duels-a", Number: 1, Matches: 3, HeapExhausted: true},
		{Name: "duels-b", Number: 2, Matches: 1},
	})
	if want := []string{"duels-b", "duels-a"}; !reflect.DeepEqual(names(got), want) {
		t.Errorf("order = %v, want %v: the fresh server before the exhausted fuller one", names(got), want)
	}

	got = placementOrder([]placeCandidate{
		{Name: "duels-a", Number: 1, Matches: 3, HeapExhausted: true},
		{Name: "duels-b", Number: 2, Matches: 1},
		{Name: "duels-c", Number: 3, Matches: 2, HeapExhausted: true},
		{Name: "duels-d", Number: 4, Matches: 2},
	})
	if want := []string{"duels-d", "duels-b", "duels-a", "duels-c"}; !reflect.DeepEqual(names(got), want) {
		t.Errorf("order = %v, want %v: fullest first within the fresh and within the exhausted", names(got), want)
	}
}

type matchClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *matchClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *matchClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// startRig is a Server with a match registry whose live servers answer the
// orders they are sent through the real receive path, as reply says.
type startRig struct {
	s       *Server
	matches *match.Registry
	agents  *agent.Registry
	clock   *matchClock
	fan     *recordingFanout

	mu      sync.Mutex
	orders  map[string][]*agentpb.OperatorToServer
	changed int
	reply   func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome
}

func skyduelGroup(perServer int32) *spawneryv1alpha1.ServerGroup {
	g := matchHost("duels", perServer, "skyduel")
	heap := resource.MustParse("256Mi")
	g.Spec.Matches.MinFreeHeap = &heap
	return g
}

func matchServer(name, podUID string, number int32) *spawneryv1alpha1.Server {
	srv := readyServer(name, "duels", podUID)
	srv.Spec.Number = number
	srv.Status.Registered = true
	return srv
}

func newStartRig(t *testing.T, group *spawneryv1alpha1.ServerGroup, servers ...*spawneryv1alpha1.Server) *startRig {
	t.Helper()
	objects := []client.Object{group}
	for _, srv := range servers {
		objects = append(objects, srv)
	}
	s, _, _ := commandFixture(t, objects...)
	clock := &matchClock{now: commandNow}
	agents := agent.New(clock.Now, time.Second)
	agents.MarkServing()
	clock.advance(phase.ReconnectGrace)
	registry := match.New(clock.Now)

	rig := &startRig{
		s: s, matches: registry, agents: agents, clock: clock,
		fan:    s.opts.Servers.(*recordingFanout),
		orders: map[string][]*agentpb.OperatorToServer{},
	}
	s.opts.Agents = agents
	s.opts.State.Agents = agents
	s.opts.State.Matches = registry
	s.opts.Matches = registry
	s.opts.MatchOrderWait = 200 * time.Millisecond
	s.opts.MatchesChanged = func(string) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.changed++
	}
	for _, srv := range servers {
		rig.fan.live[srv.Status.PodUID] = true
	}
	rig.fan.onMessage = func(podUID string, msg *agentpb.OperatorToServer) {
		rig.mu.Lock()
		rig.orders[podUID] = append(rig.orders[podUID], msg)
		reply := rig.reply
		rig.mu.Unlock()
		if reply == nil {
			return
		}
		if outcome := reply(podUID, msg); outcome != nil {
			go s.handle(context.Background(), logr.Discard(),
				grpcauth.Identity{Namespace: "ns", PodUID: podUID, Role: agent.RoleServer},
				&agentpb.ServerMessage{Message: &agentpb.ServerMessage_MatchOutcome{MatchOutcome: outcome}}, nil)
		}
	}
	return rig
}

func (r *startRig) host(podUID, server string, matches ...match.Match) {
	r.matches.Report("ns", podUID, server, "duels", match.Report{Games: []string{"skyduel"}, Matches: matches})
}

func (r *startRig) sentTo(podUID string) []*agentpb.OperatorToServer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*agentpb.OperatorToServer(nil), r.orders[podUID]...)
}

func (r *startRig) ordersSent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, sent := range r.orders {
		n += len(sent)
	}
	return n
}

func (r *startRig) answer(reply func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reply = reply
}

func acceptStarts(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
	if start := msg.GetStartMatch(); start != nil {
		return &agentpb.MatchOutcome{Id: start.GetId(), Ok: true}
	}
	return nil
}

func runningMatch(id string, number int32) match.Match {
	return match.Match{ID: id, Game: "skyduel", Number: number, State: match.Open, MaxPlayers: 12}
}

func askStartMatch(s *Server, id grpcauth.Identity, game string, attributes map[string]string) *agentpb.CloudResponse {
	return s.answerCloudRequest(context.Background(), logr.Discard(), id, &agentpb.CloudRequest{
		Id: 5, Request: &agentpb.CloudRequest_StartMatch{StartMatch: &agentpb.StartMatchRequest{
			Game: game, Attributes: attributes,
		}},
	})
}

func askEndMatch(s *Server, id grpcauth.Identity, matchID string) *agentpb.CloudResponse {
	return s.answerCloudRequest(context.Background(), logr.Discard(), id, &agentpb.CloudRequest{
		Id: 6, Request: &agentpb.CloudRequest_EndMatch{EndMatch: &agentpb.EndMatchRequest{MatchId: matchID}},
	})
}

func refusedWith(t *testing.T, resp *agentpb.CloudResponse, reason agentpb.RequestError_Reason, says string) {
	t.Helper()
	got := resp.GetError()
	if got.GetReason() != reason || !strings.Contains(got.GetMessage(), says) {
		t.Errorf("answer = %v, want %s mentioning %q", resp.GetResult(), reason, says)
	}
}

func TestAStartIsPlacedAndAnsweredAsStarting(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	resp := askStartMatch(rig.s, proxyCaller, "skyduel", map[string]string{"map": "islands"})

	got := resp.GetStartMatch().GetMatch()
	if got == nil {
		t.Fatalf("answer = %v, want a started match", resp.GetResult())
	}
	if got.GetState() != agentpb.MatchState_STARTING || got.GetName() != "skyduel-1" ||
		got.GetServer() != "duels-a" || got.GetGame() != "skyduel" || got.GetMaxPlayers() != 12 ||
		got.GetAttributes()["map"] != "islands" {
		t.Errorf("match = %v, want skyduel-1 on duels-a, STARTING, with its seats and attributes", got)
	}
	sent := rig.sentTo("pod-a")
	if len(sent) != 1 || sent[0].GetStartMatch() == nil {
		t.Fatalf("orders = %v, want one StartMatch", sent)
	}
	order := sent[0].GetStartMatch()
	if order.GetId() == 0 || order.GetMatch().GetId() != got.GetId() || order.GetMatch().GetNumber() != 1 ||
		order.GetMatch().GetState() != agentpb.MatchState_STARTING || order.GetMatch().GetMaxPlayers() != 12 ||
		order.GetMatch().GetAttributes()["map"] != "islands" {
		t.Errorf("order = %v, want the answered match under a non-zero order id", order)
	}
	if order.GetMaxSeconds() != 3600 || order.GetMinFreeHeapBytes() != 256<<20 {
		t.Errorf("order = %v, want the game's lifetime and the group's heap floor in bytes", order)
	}

	if _, held := rig.matches.Find("ns", got.GetId()); !held {
		t.Fatal("the started match is not in the registry")
	}
	rig.host("pod-a", "duels-a")
	if _, held := rig.matches.Find("ns", got.GetId()); held {
		t.Error("a report without the match kept it: the start was not confirmed")
	}
	if rig.changed != 1 {
		t.Errorf("the match picture was announced %d times, want once for the reservation", rig.changed)
	}
}

func TestAStartCarriesTheGamesRejoinTime(t *testing.T) {
	for name, c := range map[string]struct {
		set  *int32
		want int32
	}{
		"unset":    {nil, 60},
		"zero":     {ptr.To(int32(0)), 0},
		"its own":  {ptr.To(int32(7)), 7},
		"the most": {ptr.To(int32(3600)), 3600},
	} {
		t.Run(name, func(t *testing.T) {
			group := skyduelGroup(2)
			group.Spec.Matches.Games[0].RejoinSeconds = c.set
			rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a")
			rig.answer(acceptStarts)

			askStartMatch(rig.s, proxyCaller, "skyduel", nil)

			sent := rig.sentTo("pod-a")
			if len(sent) != 1 || sent[0].GetStartMatch() == nil {
				t.Fatalf("orders = %v, want one StartMatch", sent)
			}
			if got := sent[0].GetStartMatch().GetRejoinSeconds(); got != c.want {
				t.Errorf("rejoin_seconds = %d, want %d", got, c.want)
			}
		})
	}
}

func TestARefusingServerHandsTheStartToTheNext(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		start := msg.GetStartMatch()
		if podUID == "pod-a" {
			return &agentpb.MatchOutcome{Id: start.GetId(), Refusal: agentpb.MatchOutcome_LOW_HEAP, Message: "low heap"}
		}
		return &agentpb.MatchOutcome{Id: start.GetId(), Ok: true}
	})

	got := askStartMatch(rig.s, serverCaller, "skyduel", nil).GetStartMatch().GetMatch()

	if got.GetServer() != "duels-b" {
		t.Fatalf("match = %v, want it on duels-b after duels-a refused", got)
	}
	refused, taken := rig.sentTo("pod-a"), rig.sentTo("pod-b")
	if len(refused) != 1 || len(taken) != 1 {
		t.Fatalf("orders = %v and %v, want one each, the fuller duels-a first", refused, taken)
	}
	if first := refused[0].GetStartMatch().GetMatch().GetId(); first == got.GetId() {
		t.Error("both orders carried one match id; every order mints its own")
	} else if _, held := rig.matches.Find("ns", first); held {
		t.Error("the refused match is still in the registry")
	}
	if held := rig.matches.Matches("ns"); len(held) != 2 {
		t.Errorf("matches = %+v, want the running one and the new one", held)
	}
}

func TestASilentServerIsRevokedAndToldToEndTheMatch(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a")
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if podUID == "pod-a" {
			return nil
		}
		return acceptStarts(podUID, msg)
	})

	got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch()

	if got.GetServer() != "duels-b" {
		t.Fatalf("match = %v, want it on duels-b after duels-a stayed silent", got)
	}
	sent := rig.sentTo("pod-a")
	if len(sent) != 2 || sent[0].GetStartMatch() == nil || sent[1].GetEndMatch() == nil {
		t.Fatalf("orders to duels-a = %v, want a StartMatch and then an EndMatch", sent)
	}
	silent := sent[0].GetStartMatch().GetMatch().GetId()
	if end := sent[1].GetEndMatch(); end.GetMatchId() != silent || end.GetId() != 0 {
		t.Errorf("end = %v, want match %s under order id 0", end, silent)
	}
	if toEnd, _, _ := rig.matches.Report("ns", "pod-a", "duels-a", "duels",
		match.Report{Games: []string{"skyduel"}, Matches: []match.Match{runningMatch(silent, 1)}}); !reflect.DeepEqual(toEnd, []string{silent}) {
		t.Errorf("a late report of the silent match was answered with %v, want it ended: its id is revoked", toEnd)
	}
	if rig.changed != 3 {
		t.Errorf("the match picture was announced %d times, want three: two reservations and a revocation", rig.changed)
	}
}

func TestAStartSkipsAServerItCannotReach(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.host("pod-b", "duels-b")
	rig.fan.live["pod-a"] = false
	rig.answer(acceptStarts)

	got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch()

	if got.GetServer() != "duels-b" {
		t.Fatalf("match = %v, want it on duels-b: duels-a has no session", got)
	}
	if held := rig.matches.Matches("ns"); len(held) != 2 || rig.matches.OnPod("pod-a") != 1 {
		t.Errorf("matches = %+v, want duels-a's running one and the new one: the unsent reservation is released", held)
	}
	if rig.changed != 3 {
		t.Errorf("the match picture was announced %d times, want three: two reservations and a release", rig.changed)
	}
}

// The candidates are listed once, and a second try comes a whole wait later.
func TestAServerFilledWhileAStartWaitsGetsNoOrder(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if podUID == "pod-a" && msg.GetStartMatch() != nil {
			rig.host("pod-b", "duels-b", runningMatch(matchTwo, 2), runningMatch(matchThree, 3))
		}
		return nil
	})

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_UNAVAILABLE, "could take a match now")
	if sent := rig.sentTo("pod-b"); len(sent) != 0 {
		t.Errorf("orders to duels-b = %v, want none: it filled up while duels-a was asked", sent)
	}
	if got := rig.matches.OnPod("pod-b"); got != 2 {
		t.Errorf("duels-b carries %d matches, want its perServer of 2", got)
	}
	if rig.changed != 2 {
		t.Errorf("the match picture was announced %d times, want two: a reservation and its revocation", rig.changed)
	}
}

func TestAGameFilledWhileAStartWaitsIsRefused(t *testing.T) {
	group := skyduelGroup(4)
	group.Spec.Matches.Games[0].MaxMatches = ptr.To[int32](2)
	rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if podUID == "pod-a" && msg.GetStartMatch() != nil {
			rig.host("pod-x", "duels-x", runningMatch(matchTwo, 2))
		}
		return nil
	})

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_REFUSED, "maxMatches of 2")
	if sent := rig.sentTo("pod-b"); len(sent) != 0 {
		t.Errorf("orders to duels-b = %v, want none: the game reached maxMatches while duels-a was asked", sent)
	}
}

func TestAStartNobodyTakesIsUnavailable(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a")
	rig.host("pod-b", "duels-b")
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if podUID == "pod-a" {
			return nil
		}
		return &agentpb.MatchOutcome{Id: msg.GetStartMatch().GetId(), Refusal: agentpb.MatchOutcome_SHUTTING_DOWN}
	})

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil),
		agentpb.RequestError_UNAVAILABLE, "no server of that game's group could take a match now")
	if held := rig.matches.Matches("ns"); len(held) != 0 {
		t.Errorf("matches = %+v, want none left behind", held)
	}
}

func TestAStartBeyondMaxMatchesIsRefused(t *testing.T) {
	group := skyduelGroup(4)
	group.Spec.Matches.Games[0].MaxMatches = ptr.To[int32](2)
	rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
	rig.answer(acceptStarts)

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_REFUSED, "2")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none", n)
	}
}

func TestAStartWithAttributesBeyondTheBoundsIsRefused(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel",
		map[string]string{"map": strings.Repeat("v", AnnounceMaxValueLength+1)}),
		agentpb.RequestError_REFUSED, "map")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none", n)
	}
}

func TestAStartsAttributesAreBoundedInAll(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", attributesOfBytes(matchMaxAttributeBytes+1)),
		agentpb.RequestError_REFUSED, "1025 bytes of names and values, and the operator carries at most 1024")
	if n := rig.ordersSent(); n != 0 {
		t.Fatalf("%d orders went out, want none", n)
	}

	resp := askStartMatch(rig.s, proxyCaller, "skyduel", attributesOfBytes(matchMaxAttributeBytes))
	if resp.GetStartMatch().GetMatch() == nil {
		t.Errorf("answer = %v, want a start at exactly the bound placed", resp.GetResult())
	}
}

func TestAStartNamingAReservedKeyIsRefused(t *testing.T) {
	refusedStarts := MatchStartsRefused.WithLabelValues(startRefusedBadAttributes)
	for _, key := range []string{openmatches.Marker, openmatches.ReservedPrefix + "x"} {
		t.Run(key, func(t *testing.T) {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a")
			rig.answer(acceptStarts)
			before := testutil.ToFloat64(refusedStarts)

			refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", map[string]string{key: "true"}),
				agentpb.RequestError_REFUSED, key)
			if n := rig.ordersSent(); n != 0 {
				t.Errorf("%d orders went out, want none", n)
			}
			if got := testutil.ToFloat64(refusedStarts) - before; got != 1 {
				t.Errorf("bad_attributes refusals rose by %v, want 1", got)
			}
		})
	}
}

func TestAStartWithAKeyThatOnlyLooksAlikeIsPlaced(t *testing.T) {
	for _, key := range []string{"spawnery.cloudy/x", "x/spawnery.cloud/", "Spawnery.cloud/x"} {
		t.Run(key, func(t *testing.T) {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a")
			rig.answer(acceptStarts)

			resp := askStartMatch(rig.s, proxyCaller, "skyduel", map[string]string{key: "v"})
			if resp.GetStartMatch().GetMatch() == nil {
				t.Errorf("answer = %v, want the start placed", resp.GetResult())
			}
		})
	}
}

func TestAStartForAnUnknownGameIsNotFound(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "tower", nil), agentpb.RequestError_NOT_FOUND, "no group")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none", n)
	}
}

func TestAStartWithoutARegistryIsUnavailable(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.s.opts.Matches = nil

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_UNAVAILABLE, "match")
	refusedWith(t, askEndMatch(rig.s, proxyCaller, matchOne), agentpb.RequestError_UNAVAILABLE, "match")
}

func TestAStartWaitsForTheFleetToReportAfterARestart(t *testing.T) {
	group := skyduelGroup(2)
	rig := newStartRig(t, group, matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents = agent.New(rig.clock.Now, time.Second)
	rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
	rig.agents.MarkServing()
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	rig.clock.advance(phase.ReconnectGrace - time.Second)
	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_UNAVAILABLE, "moments ago")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out while duels-b had not reported, want none", n)
	}

	rig.clock.advance(time.Second)
	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-a" {
		t.Errorf("match = %v, want it on duels-a once the grace has passed", got)
	}
}

// A server on its way out may still run matches that count against maxMatches.
func TestAStartWaitsForALeavingServerToReportAfterARestart(t *testing.T) {
	for _, leaving := range []phase.Phase{phase.Retiring, phase.Draining} {
		t.Run(string(leaving), func(t *testing.T) {
			out := matchServer("duels-b", "pod-b", 2)
			out.Status.Phase = string(leaving)
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), out)
			rig.agents = agent.New(rig.clock.Now, time.Second)
			rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
			rig.agents.MarkServing()
			rig.host("pod-a", "duels-a")
			rig.answer(acceptStarts)

			refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_UNAVAILABLE, "moments ago")

			rig.host("pod-b", "duels-b")
			if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-a" {
				t.Errorf("match = %v, want it on duels-a once duels-b has reported: a %s server takes none", got, leaving)
			}
		})
	}
}

func TestARetiringOrClosedServerIsNoCandidate(t *testing.T) {
	retiring := matchServer("duels-a", "pod-a", 1)
	retiring.Spec.Retire = true
	closed := matchServer("duels-b", "pod-b", 2)
	outdatedRetiring := matchServer("duels-c", "pod-c", 3)
	outdatedRetiring.Spec.PodHash, outdatedRetiring.Spec.Retire = "old", true
	unregistered := matchServer("duels-d", "pod-d", 4)
	unregistered.Status.Registered = false
	starting := matchServer("duels-e", "pod-e", 5)
	starting.Status.Phase = string(phase.Starting)
	podless := matchServer("duels-f", "", 6)
	rig := newStartRig(t, skyduelGroup(2), retiring, closed, outdatedRetiring, unregistered, starting, podless)
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.agents.Connect("pod-b", agent.RoleServer)
	if _, err := rig.agents.ReportAcceptJoins("pod-b", "ns", false, false); err != nil {
		t.Fatalf("close duels-b: %v", err)
	}
	for _, srv := range []*spawneryv1alpha1.Server{retiring, closed, outdatedRetiring, unregistered, starting} {
		rig.host(srv.Status.PodUID, srv.Name)
	}
	rig.answer(acceptStarts)

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil),
		agentpb.RequestError_UNAVAILABLE, "no server of that game's group is ready and hosting it")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none", n)
	}
}

func outdatedMatchServer(name, podUID string, number int32) *spawneryv1alpha1.Server {
	srv := matchServer(name, podUID, number)
	srv.Spec.PodHash = "old"
	return srv
}

func TestAStartFallsBackToAnOutdatedServer(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2),
		matchServer("duels-a", "pod-a", 1), outdatedMatchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
	rig.host("pod-b", "duels-b")
	rig.answer(acceptStarts)

	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-b" {
		t.Errorf("match = %v, want it on duels-b: the only current server is full", got)
	}
}

func TestAStartLandsOnAnOutdatedServerWhenNoneIsCurrent(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2),
		outdatedMatchServer("duels-a", "pod-a", 1), outdatedMatchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a")
	rig.host("pod-b", "duels-b", runningMatch(matchOne, 1))
	rig.answer(acceptStarts)

	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-b" {
		t.Errorf("match = %v, want it on duels-b, the fuller of the two outdated servers", got)
	}
}

func TestAStartPrefersACurrentServerToAnOutdatedOne(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2),
		matchServer("duels-a", "pod-a", 1), outdatedMatchServer("duels-b", "pod-b", 2))
	rig.agents.SetDesiredServerHash("ns", "duels", "new")
	rig.host("pod-a", "duels-a")
	rig.host("pod-b", "duels-b", runningMatch(matchOne, 1))
	rig.answer(acceptStarts)

	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-a" {
		t.Errorf("match = %v, want it on duels-a: a current server with room goes before a fuller outdated one", got)
	}
	if sent := rig.sentTo("pod-b"); len(sent) != 0 {
		t.Errorf("orders to the outdated duels-b = %v, want none", sent)
	}
}

func TestAnOutdatedServerIsAskedAfterEveryCurrentOne(t *testing.T) {
	got := placementOrder([]placeCandidate{
		{Name: "duels-a", Number: 1, Matches: 3, Outdated: true},
		{Name: "duels-b", Number: 2, Matches: 1, HeapExhausted: true},
		{Name: "duels-c", Number: 3, Matches: 0},
		{Name: "duels-d", Number: 4, Matches: 2, Outdated: true, HeapExhausted: true},
		{Name: "duels-e", Number: 5, Matches: 0, Outdated: true},
	})
	if want := []string{"duels-c", "duels-b", "duels-a", "duels-e", "duels-d"}; !reflect.DeepEqual(names(got), want) {
		t.Errorf("order = %v, want %v: current fresh, current exhausted, then the outdated the same way", names(got), want)
	}

	got = placementOrder([]placeCandidate{
		{Name: "duels-a", Number: 1, Matches: 0, Outdated: true},
		{Name: "duels-d", Number: 4, Matches: 2, Outdated: true, HeapExhausted: true},
		{Name: "duels-e", Number: 5, Matches: 1, Outdated: true},
	})
	if want := []string{"duels-e", "duels-a", "duels-d"}; !reflect.DeepEqual(names(got), want) {
		t.Errorf("order = %v, want %v: today's order among outdated servers", names(got), want)
	}
}

func deletedMatchServer(name, podUID string, number int32) *spawneryv1alpha1.Server {
	srv := matchServer(name, podUID, number)
	srv.DeletionTimestamp = &metav1.Time{Time: commandNow}
	srv.Finalizers = []string{controller.ServerFinalizer}
	return srv
}

func TestAServerBeingDeletedIsNoCandidate(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), deletedMatchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil),
		agentpb.RequestError_UNAVAILABLE, "no server of that game's group is ready and hosting it")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out to a server whose deletion is in flight, want none", n)
	}
}

func TestAFullServerIsNoCandidate(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
	rig.host("pod-b", "duels-b")
	rig.answer(acceptStarts)

	got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch()

	if got.GetServer() != "duels-b" {
		t.Errorf("match = %v, want it on duels-b: duels-a carries perServer already", got)
	}
	if sent := rig.sentTo("pod-a"); len(sent) != 0 {
		t.Errorf("orders to the full duels-a = %v, want none", sent)
	}
}

func refuseStarts(refusal agentpb.MatchOutcome_Refusal) func(string, *agentpb.OperatorToServer) *agentpb.MatchOutcome {
	return func(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if start := msg.GetStartMatch(); start != nil {
			return &agentpb.MatchOutcome{Id: start.GetId(), Refusal: refusal}
		}
		return nil
	}
}

func TestALowHeapRefusalIsCounted(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(refuseStarts(agentpb.MatchOutcome_LOW_HEAP))

	for i := range match.HeapRefusalLimit {
		if rig.matches.HeapExhausted("pod-a") {
			t.Fatalf("duels-a is exhausted after %d refusals, want %d", i, match.HeapRefusalLimit)
		}
		askStartMatch(rig.s, proxyCaller, "skyduel", nil)
	}

	if !rig.matches.HeapExhausted("pod-a") {
		t.Errorf("duels-a is not exhausted after %d refusals for heap", match.HeapRefusalLimit)
	}
}

func TestANoHostRefusalIsNotCounted(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(refuseStarts(agentpb.MatchOutcome_NO_HOST))

	for range match.HeapRefusalLimit {
		askStartMatch(rig.s, proxyCaller, "skyduel", nil)
	}

	if rig.matches.HeapExhausted("pod-a") {
		t.Errorf("duels-a is exhausted after %d refusals for NO_HOST, want only heap counted", match.HeapRefusalLimit)
	}
}

func TestAnUnansweredOrderIsNotCounted(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")

	for range match.HeapRefusalLimit {
		askStartMatch(rig.s, proxyCaller, "skyduel", nil)
	}

	if n := rig.ordersSent(); n != 2*match.HeapRefusalLimit {
		t.Fatalf("%d orders went out, want a start and an end per ask", n)
	}
	if rig.matches.HeapExhausted("pod-a") {
		t.Errorf("duels-a is exhausted after %d unanswered orders, want only heap refusals counted", match.HeapRefusalLimit)
	}
}

func fourDuelServers(t *testing.T) *startRig {
	t.Helper()
	rig := newStartRig(t, skyduelGroup(2),
		matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2),
		matchServer("duels-c", "pod-c", 3), matchServer("duels-d", "pod-d", 4))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.host("pod-b", "duels-b", runningMatch(matchTwo, 2))
	rig.host("pod-c", "duels-c", runningMatch(matchThree, 3))
	rig.host("pod-d", "duels-d")
	return rig
}

// Only an order that went out costs a wait, so only such an order uses a try.
func TestThreeUnreachableServersDoNotHideAFourth(t *testing.T) {
	rig := fourDuelServers(t)
	for _, pod := range []string{"pod-a", "pod-b", "pod-c"} {
		rig.fan.live[pod] = false
	}
	rig.answer(acceptStarts)

	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-d" {
		t.Errorf("match = %v, want it on duels-d, the one server with a session", got)
	}
}

func TestAStartSendsAtMostThreeOrders(t *testing.T) {
	rig := fourDuelServers(t)
	rig.answer(refuseStarts(agentpb.MatchOutcome_SHUTTING_DOWN))

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_UNAVAILABLE, "could take a match now")
	if n := rig.ordersSent(); n != placeMaxTries {
		t.Errorf("%d orders went out, want %d", n, placeMaxTries)
	}
}

func TestServersFilledWhileAStartWaitsDoNotHideAFourth(t *testing.T) {
	rig := fourDuelServers(t)
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if podUID != "pod-a" {
			return acceptStarts(podUID, msg)
		}
		if msg.GetStartMatch() != nil {
			rig.host("pod-b", "duels-b", runningMatch(matchTwo, 2), runningMatch("44444444-4444-4444-8444-444444444444", 4))
			rig.host("pod-c", "duels-c", runningMatch(matchThree, 3), runningMatch("55555555-5555-4555-8555-555555555555", 5))
		}
		return nil
	})

	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-d" {
		t.Errorf("match = %v, want it on duels-d: duels-b and duels-c filled up while duels-a was asked", got)
	}
}

func TestThreeExhaustedServersDoNotHideAFourth(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(4),
		matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2),
		matchServer("duels-c", "pod-c", 3), matchServer("duels-d", "pod-d", 4))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.host("pod-b", "duels-b", runningMatch(matchTwo, 2))
	rig.host("pod-c", "duels-c", runningMatch(matchThree, 3))
	rig.host("pod-d", "duels-d")
	for _, pod := range []string{"pod-a", "pod-b", "pod-c"} {
		for range match.HeapRefusalLimit {
			rig.matches.RefusedForHeap(pod)
		}
	}
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if podUID == "pod-d" {
			return acceptStarts(podUID, msg)
		}
		return refuseStarts(agentpb.MatchOutcome_LOW_HEAP)(podUID, msg)
	})

	got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch()

	if got.GetServer() != "duels-d" {
		t.Fatalf("match = %v, want it on duels-d, the one server not exhausted", got)
	}
	for _, pod := range []string{"pod-a", "pod-b", "pod-c"} {
		if sent := rig.sentTo(pod); len(sent) != 0 {
			t.Errorf("orders to the exhausted %s = %v, want none", pod, sent)
		}
	}
}

func TestAServerThatDoesNotHostTheGameIsNoCandidate(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.matches.Report("ns", "pod-a", "duels-a", "duels", match.Report{})
	rig.host("pod-b", "duels-b")
	rig.answer(acceptStarts)

	if got := askStartMatch(rig.s, proxyCaller, "skyduel", nil).GetStartMatch().GetMatch(); got.GetServer() != "duels-b" {
		t.Errorf("match = %v, want it on duels-b, the only server hosting skyduel", got)
	}
}

func TestOneServerCannotAnswerAnothersOrder(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.fan.live["pod-b"] = true
	rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		start := msg.GetStartMatch()
		if start == nil {
			return nil
		}
		outcome := &agentpb.MatchOutcome{Id: start.GetId(), Ok: true}
		go rig.s.handle(context.Background(), logr.Discard(),
			grpcauth.Identity{Namespace: "ns", PodUID: "pod-b", Role: agent.RoleServer},
			&agentpb.ServerMessage{Message: &agentpb.ServerMessage_MatchOutcome{MatchOutcome: outcome}}, nil)
		return nil
	})

	refusedWith(t, askStartMatch(rig.s, proxyCaller, "skyduel", nil), agentpb.RequestError_UNAVAILABLE, "could take a match now")
	if held := rig.matches.Matches("ns"); len(held) != 0 {
		t.Errorf("matches = %+v, want none: duels-b's answer is not duels-a's", held)
	}
}

func TestEndingAMatchReachesItsServer(t *testing.T) {
	for name, c := range map[string]struct {
		live  bool
		reply *agentpb.MatchOutcome
		want  agentpb.RequestError_Reason
	}{
		"ended":                     {true, &agentpb.MatchOutcome{Ok: true}, agentpb.RequestError_REASON_UNSPECIFIED},
		"already gone from it":      {true, &agentpb.MatchOutcome{Refusal: agentpb.MatchOutcome_UNKNOWN_MATCH}, agentpb.RequestError_REASON_UNSPECIFIED},
		"refused for another cause": {true, &agentpb.MatchOutcome{Refusal: agentpb.MatchOutcome_SHUTTING_DOWN, Message: "stopping"}, agentpb.RequestError_UNAVAILABLE},
		"no answer":                 {true, nil, agentpb.RequestError_UNAVAILABLE},
		"no session":                {false, nil, agentpb.RequestError_UNAVAILABLE},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
			rig.fan.live["pod-a"] = c.live
			rig.answer(func(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
				if c.reply == nil || msg.GetEndMatch() == nil {
					return nil
				}
				return &agentpb.MatchOutcome{
					Id: msg.GetEndMatch().GetId(), Ok: c.reply.GetOk(),
					Refusal: c.reply.GetRefusal(), Message: c.reply.GetMessage(),
				}
			})

			resp := askEndMatch(rig.s, serverCaller, matchOne)

			ended := c.want == agentpb.RequestError_REASON_UNSPECIFIED
			if ended {
				if resp.GetEndMatch() == nil {
					t.Errorf("answer = %v, want the match ended", resp.GetResult())
				}
			} else if resp.GetError().GetReason() != c.want {
				t.Errorf("answer = %v, want %s", resp.GetResult(), c.want)
			}
			if _, held := rig.matches.Find("ns", matchOne); held == ended {
				t.Errorf("the match is held = %v after the answer, want %v", held, !ended)
			}
			if !c.live {
				return
			}
			sent := rig.sentTo("pod-a")
			if len(sent) != 1 || sent[0].GetEndMatch().GetMatchId() != matchOne || sent[0].GetEndMatch().GetId() == 0 {
				t.Errorf("orders = %v, want one EndMatch of %s under a non-zero order id", sent, matchOne)
			}
		})
	}
}

// The server may yet take the match: its StartMatch can be on a stream the
// EndMatch overtook.
func TestAMatchItsServerDidNotKnowIsNotBroughtBackByAReport(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.agents.Connect("pod-a", agent.RoleServer)
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.answer(func(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		if end := msg.GetEndMatch(); end != nil && end.GetId() != 0 {
			return &agentpb.MatchOutcome{Id: end.GetId(), Refusal: agentpb.MatchOutcome_UNKNOWN_MATCH}
		}
		return nil
	})
	if resp := askEndMatch(rig.s, serverCaller, matchOne); resp.GetEndMatch() == nil {
		t.Fatalf("answer = %v, want the match ended", resp.GetResult())
	}

	sendReport(rig.s, matchCaller, reportedMatch(matchOne, "skyduel"))

	if _, held := rig.matches.Find("ns", matchOne); held {
		t.Error("the match is held again after a report carried it")
	}
	if got := endOrders(rig.sentTo("pod-a")); !slices.Equal(got, []string{matchOne, matchOne}) {
		t.Errorf("ends ordered = %v, want the request's and one more for the report", got)
	}
}

func TestTheMarkOfAnEndOrderStandsOnlyWhileTheServerMayAct(t *testing.T) {
	for name, c := range map[string]struct {
		live     bool
		reply    *agentpb.MatchOutcome
		inFlight bool
		want     match.EndReason
	}{
		"not sent":                        {false, nil, false, match.EndFinished},
		"refused":                         {true, &agentpb.MatchOutcome{Refusal: agentpb.MatchOutcome_SHUTTING_DOWN}, false, match.EndFinished},
		"not answered":                    {true, nil, false, match.EndRequested},
		"not sent, another request waits": {false, nil, true, match.EndRequested},
		"refused, another request waits":  {true, &agentpb.MatchOutcome{Refusal: agentpb.MatchOutcome_NO_HOST}, true, match.EndRequested},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
			rig.fan.live["pod-a"] = c.live
			rig.answer(func(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
				if c.reply == nil || msg.GetEndMatch() == nil {
					return nil
				}
				return &agentpb.MatchOutcome{Id: msg.GetEndMatch().GetId(), Refusal: c.reply.GetRefusal()}
			})
			if c.inFlight {
				rig.matches.Ending(matchOne, match.EndRequested)
			}
			events := observeMatches(rig.matches)

			if resp := askEndMatch(rig.s, serverCaller, matchOne); resp.GetError() == nil {
				t.Fatalf("answer = %v, want a refusal", resp.GetResult())
			}
			rig.host("pod-a", "duels-a")

			want := []string{"ended skyduel-1 of duels: " + string(c.want)}
			if got := events.seen(); !slices.Equal(got, want) {
				t.Errorf("events = %q, want %q", got, want)
			}
		})
	}
}

type matchEvents struct {
	mu  sync.Mutex
	got []string
}

func observeMatches(registry *match.Registry) *matchEvents {
	o := &matchEvents{}
	registry.Observe(o)
	return o
}

func (o *matchEvents) MatchStarted(m match.Match) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, fmt.Sprintf("started %s of %s", m.Name(), m.Group))
}

func (o *matchEvents) MatchEnded(m match.Match, reason match.EndReason) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, fmt.Sprintf("ended %s of %s: %s", m.Name(), m.Group, reason))
}

func (o *matchEvents) seen() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.got)
}

func TestAStartedMatchIsObservedWithItsGroup(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(acceptStarts)
	events := observeMatches(rig.matches)

	resp := askStartMatch(rig.s, proxyCaller, "skyduel", nil)

	if resp.GetStartMatch() == nil {
		t.Fatalf("answer = %v, want a started match", resp.GetResult())
	}
	if got, want := events.seen(), []string{"started skyduel-1 of duels"}; !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

func TestAMatchEndedByRequestIsObservedOnce(t *testing.T) {
	for name, reportFirst := range map[string]bool{
		"the answer removes it":                 false,
		"the report lacks it before the answer": true,
	} {
		t.Run(name, func(t *testing.T) {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
			events := observeMatches(rig.matches)
			rig.answer(func(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
				if msg.GetEndMatch() == nil {
					return nil
				}
				if reportFirst {
					rig.host("pod-a", "duels-a")
				}
				return &agentpb.MatchOutcome{Id: msg.GetEndMatch().GetId(), Ok: true}
			})

			if resp := askEndMatch(rig.s, serverCaller, matchOne); resp.GetEndMatch() == nil {
				t.Fatalf("answer = %v, want the match ended", resp.GetResult())
			}
			rig.host("pod-a", "duels-a")

			if got, want := events.seen(), []string{"ended skyduel-1 of duels: ended by request"}; !slices.Equal(got, want) {
				t.Errorf("events = %q, want %q", got, want)
			}
		})
	}
}

func TestEndingAnUnknownMatchIsNotFound(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.matches.Report("elsewhere", "pod-x", "duels-x", "duels",
		match.Report{Games: []string{"skyduel"}, Matches: []match.Match{runningMatch(matchTwo, 1)}})

	refusedWith(t, askEndMatch(rig.s, proxyCaller, matchOne), agentpb.RequestError_NOT_FOUND, "match")
	refusedWith(t, askEndMatch(rig.s, proxyCaller, matchTwo), agentpb.RequestError_NOT_FOUND, "match")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("%d orders went out, want none", n)
	}
}

func TestServerStartAndEndMatchFromOperator(t *testing.T) {
	ctx := context.Background()
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a")
	rig.answer(func(_ string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
		switch {
		case msg.GetStartMatch() != nil:
			return &agentpb.MatchOutcome{Id: msg.GetStartMatch().GetId(), Ok: true}
		case msg.GetEndMatch() != nil:
			return &agentpb.MatchOutcome{Id: msg.GetEndMatch().GetId(), Ok: true}
		default:
			return nil
		}
	})

	state, err := rig.s.StartMatch(ctx, logr.Discard(), "ns", "skyduel", map[string]string{"mode": "1v1"})
	if err != nil {
		t.Fatalf("StartMatch = %v, want nil", err)
	}
	if state.GetGame() != "skyduel" || state.GetId() == "" {
		t.Fatalf("StartMatch state = %+v, want skyduel with id", state)
	}
	if _, ok := rig.matches.Find("ns", state.GetId()); !ok {
		t.Errorf("started match %q not present in registry", state.GetId())
	}
	rig.mu.Lock()
	afterStart := rig.changed
	rig.mu.Unlock()
	if afterStart == 0 {
		t.Error("MatchesChanged was not called on StartMatch")
	}

	if _, err := rig.s.StartMatch(ctx, logr.Discard(), "ns", "unknown-game", nil); err == nil {
		t.Fatal("StartMatch(unknown-game) = nil, want MatchError")
	} else {
		var merr *MatchError
		if !errors.As(err, &merr) || merr.Kind != agentpb.RequestError_NOT_FOUND {
			t.Errorf("StartMatch(unknown-game) err = %v, want *MatchError{Kind: NOT_FOUND}", err)
		}
	}

	if err := rig.s.EndMatch(ctx, logr.Discard(), "ns", state.GetId()); err != nil {
		t.Fatalf("EndMatch = %v, want nil", err)
	}
	if _, ok := rig.matches.Find("ns", state.GetId()); ok {
		t.Errorf("ended match %q still present in registry", state.GetId())
	}
	rig.mu.Lock()
	afterEnd := rig.changed
	rig.mu.Unlock()
	if afterEnd <= afterStart {
		t.Errorf("MatchesChanged count = %d, want > %d after EndMatch", afterEnd, afterStart)
	}

	if err := rig.s.EndMatch(ctx, logr.Discard(), "ns", "no-such-id"); err == nil {
		t.Fatal("EndMatch(no-such-id) = nil, want MatchError")
	} else {
		var merr *MatchError
		if !errors.As(err, &merr) || merr.Kind != agentpb.RequestError_NOT_FOUND {
			t.Errorf("EndMatch(no-such-id) err = %v, want *MatchError{Kind: NOT_FOUND}", err)
		}
	}
}
