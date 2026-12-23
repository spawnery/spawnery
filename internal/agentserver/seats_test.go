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
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/phase"
)

const (
	seatedAlice = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	seatedBob   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	seatedCarol = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

func seatIDs(cands []seatCandidate) []string {
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.ID
	}
	return out
}

func TestSeatOrderFillsTheFullestMatchFirst(t *testing.T) {
	got := seatOrder([]seatCandidate{
		{ID: "m-empty", Number: 1, Players: 0, MaxPlayers: 12},
		{ID: "m-two", Number: 4, Players: 2, MaxPlayers: 12},
		{ID: "m-five", Number: 3, Players: 5, MaxPlayers: 12},
		{ID: "m-two-low", Number: 2, Players: 2, MaxPlayers: 12},
	})

	if want := []string{"m-five", "m-two-low", "m-two", "m-empty"}; !reflect.DeepEqual(seatIDs(got), want) {
		t.Errorf("order = %v, want %v", seatIDs(got), want)
	}
	tie := seatOrder([]seatCandidate{{ID: "m-b", Number: 1}, {ID: "m-a", Number: 1}})
	if want := []string{"m-a", "m-b"}; !reflect.DeepEqual(seatIDs(tie), want) {
		t.Errorf("tie = %v, want %v", seatIDs(tie), want)
	}
}

func TestSeatOrderListsEveryMatch(t *testing.T) {
	var cands []seatCandidate
	for i := range 5 {
		cands = append(cands, seatCandidate{ID: fmt.Sprintf("m-%d", i), Number: int32(i + 1), MaxPlayers: 12})
	}

	want := []string{"m-0", "m-1", "m-2", "m-3", "m-4"}
	if got := seatIDs(seatOrder(cands)); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

const matchFour = "44444444-4444-4444-8444-444444444444"

func fourSeatServers(t *testing.T) *seatRig {
	t.Helper()
	rig := newSeatRig(t, skyduelGroup(2),
		matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2),
		matchServer("duels-c", "pod-c", 3), matchServer("duels-d", "pod-d", 4))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2, seatedBob))
	rig.host("pod-c", "duels-c", openMatch(matchThree, 3, seatedBob))
	rig.host("pod-d", "duels-d", openMatch(matchFour, 4))
	rig.online(t, "lobby-a")
	return rig
}

func TestThreeUnreachableSeatServersDoNotHideAFourth(t *testing.T) {
	rig := fourSeatServers(t)
	rig.fan.mu.Lock()
	for _, pod := range []string{"pod-a", "pod-b", "pod-c"} {
		rig.fan.live[pod] = false
	}
	rig.fan.mu.Unlock()
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); got.GetTarget() != "duels-d" || got.GetMatch() != matchFour {
		t.Errorf("answer = %v, want a move to duels-d, the one server with a session", resp.GetResult())
	}
}

func TestAConnectByGameSendsAtMostThreeSeatOrders(t *testing.T) {
	rig := fourSeatServers(t)
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		return podUID, &agentpb.SeatOutcome{Id: order.GetId(), Refusal: agentpb.SeatOutcome_FULL}
	})

	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "could seat")
	if n := len(rig.seatOrders()); n != placeMaxTries {
		t.Errorf("%d seat orders went out, want %d", n, placeMaxTries)
	}
}

type moveFleet struct {
	stubFleet
	mu    sync.Mutex
	moves []string
	// confirms is whether every proxy has said it confirms moves.
	confirms      bool
	confirmations []*agentpb.MoveConfirmation
	confirmers    map[string]bool
}

func (f *moveFleet) Move(namespace, player, target string, confirmation *agentpb.MoveConfirmation) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, namespace+"/"+player+"->"+target)
	if confirmation == nil || !f.confirms {
		f.confirmations = append(f.confirmations, nil)
		return false
	}
	f.confirmations = append(f.confirmations, confirmation)
	return true
}

func (f *moveFleet) SetConfirmsMoves(podUID string, confirms bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.confirmers == nil {
		f.confirmers = map[string]bool{}
	}
	f.confirmers[podUID] = confirms
}

func (f *moveFleet) sentConfirmations() []*agentpb.MoveConfirmation {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*agentpb.MoveConfirmation(nil), f.confirmations...)
}

func (f *moveFleet) ordered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.moves...)
}

// seatRig is a startRig whose servers answer SeatPlayer orders as reply says,
// through the real receive path and under the pod reply names, with a proxy
// holding the players.
type seatRig struct {
	*startRig
	fleet *moveFleet

	seatMu sync.Mutex
	seats  []*agentpb.SeatPlayer
	reply  func(podUID string, order *agentpb.SeatPlayer) (from string, outcome *agentpb.SeatOutcome)
}

func newSeatRig(t *testing.T, objects ...client.Object) *seatRig {
	t.Helper()
	var group *spawneryv1alpha1.ServerGroup
	var servers []*spawneryv1alpha1.Server
	var others []client.Object
	for _, o := range objects {
		switch o := o.(type) {
		case *spawneryv1alpha1.ServerGroup:
			if group == nil {
				group = o
				continue
			}
		case *spawneryv1alpha1.Server:
			servers = append(servers, o)
			continue
		}
		others = append(others, o)
	}
	rig := &seatRig{startRig: newStartRig(t, group, servers...), fleet: &moveFleet{}}
	for _, o := range others {
		if err := rig.s.opts.State.Reader.(client.Client).Create(context.Background(), o); err != nil {
			t.Fatalf("create %s: %v", o.GetName(), err)
		}
	}
	rig.s.opts.Proxies = rig.fleet
	rig.agents.Connect("proxy-a", agent.RoleProxy)

	rig.fan.onMessage = func(podUID string, msg *agentpb.OperatorToServer) {
		rig.mu.Lock()
		rig.orders[podUID] = append(rig.orders[podUID], msg)
		rig.mu.Unlock()
		order := msg.GetSeatPlayer()
		if order == nil {
			return
		}
		rig.seatMu.Lock()
		rig.seats = append(rig.seats, order)
		reply := rig.reply
		rig.seatMu.Unlock()
		if reply == nil {
			return
		}
		if from, outcome := reply(podUID, order); outcome != nil {
			go rig.s.handle(context.Background(), logr.Discard(),
				grpcauth.Identity{Namespace: "ns", PodUID: from, Role: agent.RoleServer},
				&agentpb.ServerMessage{Message: &agentpb.ServerMessage_SeatOutcome{SeatOutcome: outcome}}, nil)
		}
	}
	return rig
}

func (r *seatRig) seat(reply func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome)) {
	r.seatMu.Lock()
	defer r.seatMu.Unlock()
	r.reply = reply
}

func (r *seatRig) online(t *testing.T, server string) {
	t.Helper()
	if err := r.agents.ReportRoster("proxy-a", "ns", []agent.RosterEntry{
		{UUID: seatedAlice, Name: "alice", Server: server},
	}); err != nil {
		t.Fatalf("ReportRoster: %v", err)
	}
}

func (r *seatRig) seatOrders() []*agentpb.SeatPlayer {
	r.seatMu.Lock()
	defer r.seatMu.Unlock()
	return append([]*agentpb.SeatPlayer(nil), r.seats...)
}

func grantSeats(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
	return podUID, &agentpb.SeatOutcome{Id: order.GetId(), Ok: true}
}

func openMatch(id string, number int32, players ...string) match.Match {
	m := runningMatch(id, number)
	m.Players = players
	return m
}

func byMatch(id string) *agentpb.ConnectRequest {
	return &agentpb.ConnectRequest{Target: &agentpb.ConnectRequest_Match{Match: id}}
}

func byGame(name string) *agentpb.ConnectRequest {
	return &agentpb.ConnectRequest{Target: &agentpb.ConnectRequest_Game{Game: name}}
}

func askSeat(s *Server, id grpcauth.Identity, req *agentpb.ConnectRequest) *agentpb.CloudResponse {
	req.PlayerUuid = seatedAlice
	return s.answerCloudRequest(context.Background(), logr.Discard(), id, &agentpb.CloudRequest{
		Id: 8, Request: &agentpb.CloudRequest_Connect{Connect: req},
	})
}

func TestAConnectToAMatchSeatsThenMoves(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	var movesBeforeOutcome []string
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		movesBeforeOutcome = rig.fleet.ordered()
		return grantSeats(podUID, order)
	})

	resp := askSeat(rig.s, proxyCaller, byMatch(matchOne))

	got := resp.GetConnect()
	if !got.GetOrdered() || got.GetAlreadyThere() || got.GetTarget() != "duels-a" || got.GetMatch() != matchOne {
		t.Fatalf("answer = %v, want a move to duels-a ordered for match %s", resp.GetResult(), matchOne)
	}
	orders := rig.seatOrders()
	if len(orders) != 1 || orders[0].GetId() == 0 || orders[0].GetMatchId() != matchOne ||
		orders[0].GetPlayerUuid() != seatedAlice {
		t.Fatalf("seat orders = %v, want one for alice in %s under a non-zero id", orders, matchOne)
	}
	if len(movesBeforeOutcome) != 0 {
		t.Errorf("moves before the seat was granted = %v, want none", movesBeforeOutcome)
	}
	if moves := rig.fleet.ordered(); !reflect.DeepEqual(moves, []string{"ns/" + seatedAlice + "->duels-a"}) {
		t.Errorf("moves = %v, want alice to duels-a", moves)
	}
}

// The roster is up to a report interval old: a player it shows on the match's
// server may have left it since. The proxy holding the player moves nobody who
// is already on the target.
func TestAPlayerTheRosterShowsOnTheServerIsSeatedAndMovedThere(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1), openMatch(matchTwo, 2))
	rig.online(t, "duels-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, matchCaller, byMatch(matchTwo))

	got := resp.GetConnect()
	if !got.GetOrdered() || got.GetAlreadyThere() || got.GetTarget() != "duels-a" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-a ordered for match %s", resp.GetResult(), matchTwo)
	}
	if len(rig.seatOrders()) != 1 {
		t.Errorf("seat orders = %v, want the seat asked for", rig.seatOrders())
	}
	if moves := rig.fleet.ordered(); !reflect.DeepEqual(moves, []string{"ns/" + seatedAlice + "->duels-a"}) {
		t.Errorf("moves = %v, want alice to duels-a", moves)
	}
}

func TestAConnectToAStartingMatchIsRefused(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	starting := openMatch(matchOne, 1)
	starting.State = match.Starting
	rig.host("pod-a", "duels-a", starting)
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_REFUSED, "opens it")

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("orders = %d, want none for a starting match", n)
	}
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

func TestAConnectToAnUnknownMatchIsNotFound(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.matches.Report("other", "pod-z", "duels-z", "duels", match.Report{
		Games: []string{"skyduel"}, Matches: []match.Match{openMatch(matchThree, 1)},
	})
	rig.online(t, "lobby-a")
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		return podUID, &agentpb.SeatOutcome{Id: order.GetId(), Refusal: agentpb.SeatOutcome_UNKNOWN_MATCH}
	})

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchTwo)), agentpb.RequestError_NOT_FOUND, "no match")
	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchThree)), agentpb.RequestError_NOT_FOUND, "no match")
	if n := len(rig.seatOrders()); n != 0 {
		t.Errorf("seat orders = %d, want none for a match this network does not hold", n)
	}

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_NOT_FOUND, "no longer runs")
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}

	if err := rig.agents.ReportRoster("proxy-a", "ns", nil); err != nil {
		t.Fatalf("ReportRoster: %v", err)
	}
	before := len(rig.seatOrders())
	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_NOT_FOUND, "no player")
	if n := len(rig.seatOrders()) - before; n != 0 {
		t.Errorf("seat orders = %d, want none for a player not on the network", n)
	}
}

func TestAFullMatchRefusesByIdAndPassesOnByGame(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob, seatedCarol))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.online(t, "lobby-a")
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		if order.GetMatchId() == matchOne {
			return podUID, &agentpb.SeatOutcome{
				Id: order.GetId(), Refusal: agentpb.SeatOutcome_FULL, Message: "the last seat went a moment ago",
			}
		}
		return grantSeats(podUID, order)
	})

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)),
		agentpb.RequestError_REFUSED, "the last seat went a moment ago")
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Fatalf("moves = %v, want none after a refused seat", moves)
	}

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-b for match %s", resp.GetResult(), matchTwo)
	}
	var asked []string
	for _, order := range rig.seatOrders()[1:] {
		asked = append(asked, order.GetMatchId())
	}
	if !reflect.DeepEqual(asked, []string{matchOne, matchTwo}) {
		t.Errorf("asked by game = %v, want the fuller match first, then the other", asked)
	}
	if moves := rig.fleet.ordered(); !reflect.DeepEqual(moves, []string{"ns/" + seatedAlice + "->duels-b"}) {
		t.Errorf("moves = %v, want alice to duels-b", moves)
	}
}

func TestAGameWithNoOpenSeatIsUnavailable(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(3), matchServer("duels-a", "pod-a", 1))
	full := openMatch(matchOne, 1, seatedBob, seatedCarol)
	full.MaxPlayers = 2
	running := openMatch(matchTwo, 2)
	running.State = match.Running
	starting := openMatch(matchThree, 3)
	starting.State = match.Starting
	rig.host("pod-a", "duels-a", full, running, starting)
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "free seat")
	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("tower")), agentpb.RequestError_NOT_FOUND, "no group")

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("orders = %d, want none", n)
	}
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

func TestAGameConnectSkipsAMatchOnAnUnregisteredServer(t *testing.T) {
	closed := matchServer("duels-a", "pod-a", 1)
	closed.Status.Registered = false
	rig := newSeatRig(t, skyduelGroup(2), closed, matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-b for match %s", resp.GetResult(), matchTwo)
	}
	if sent := rig.sentTo("pod-a"); len(sent) != 0 {
		t.Errorf("orders to the unregistered server = %v, want none", sent)
	}
}

func retiringMatchHost() *spawneryv1alpha1.Server {
	srv := matchServer("duels-a", "pod-a", 1)
	srv.Spec.Retire = true
	return srv
}

func TestAConnectByGamePassesOverARetiringServer(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), retiringMatchHost())
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "free seat")

	if orders := rig.seatOrders(); len(orders) != 0 {
		t.Errorf("seat orders = %v, want none on a retiring server", orders)
	}
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

func TestAConnectByGamePassesOverAServerBeingDeleted(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), deletedMatchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "free seat")

	if orders := rig.seatOrders(); len(orders) != 0 {
		t.Errorf("seat orders = %v, want none on a server whose deletion is in flight", orders)
	}
}

func TestAConnectByIdStillReachesARetiringServer(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), retiringMatchHost())
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byMatch(matchOne))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-a" || got.GetMatch() != matchOne {
		t.Fatalf("answer = %v, want a move to duels-a ordered for match %s", resp.GetResult(), matchOne)
	}
	if orders := rig.seatOrders(); len(orders) != 1 || orders[0].GetMatchId() != matchOne {
		t.Errorf("seat orders = %v, want one for %s", orders, matchOne)
	}
}

func (r *seatRig) closeDoor(t *testing.T, podUID string) {
	t.Helper()
	r.agents.Connect(podUID, agent.RoleServer)
	if _, err := r.agents.ReportAcceptJoins(podUID, "ns", false, false); err != nil {
		t.Fatalf("close the door of %s: %v", podUID, err)
	}
}

func TestAConnectToAMatchBehindAClosedDoorIsRefused(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.closeDoor(t, "pod-a")
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_REFUSED, "closed its door")

	if n := rig.ordersSent(); n != 0 {
		t.Errorf("orders = %d, want none behind a closed door", n)
	}
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

// A closed door keeps out new players; the server grants a seat its player
// already holds (SeatOutcome.NOT_JOINABLE).
func TestAConnectToAMatchBehindAClosedDoorSeatsAPlayerHoldingASeatInIt(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedAlice))
	rig.closeDoor(t, "pod-a")
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byMatch(matchOne))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-a" || got.GetMatch() != matchOne {
		t.Fatalf("answer = %v, want a move to duels-a ordered for match %s", resp.GetResult(), matchOne)
	}
	if orders := rig.seatOrders(); len(orders) != 1 || orders[0].GetMatchId() != matchOne {
		t.Errorf("seat orders = %v, want alice's seat in %s asked for", orders, matchOne)
	}
}

func TestAGameConnectSkipsAMatchBehindAClosedDoor(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.closeDoor(t, "pod-a")
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-b for match %s", resp.GetResult(), matchTwo)
	}
	if sent := rig.sentTo("pod-a"); len(sent) != 0 {
		t.Errorf("orders behind the closed door = %v, want none", sent)
	}
}

func TestAMatchOnAnUnregisteredServerSeatsOnlyThoseAlreadyThere(t *testing.T) {
	draining := matchServer("duels-a", "pod-a", 1)
	draining.Status.Registered = false
	rig := newSeatRig(t, skyduelGroup(2), draining)
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "through the proxies")
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("orders = %d, want none for a player the proxies could not move there", n)
	}

	rig.online(t, "duels-a")
	resp := askSeat(rig.s, matchCaller, byMatch(matchOne))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-a" || got.GetMatch() != matchOne {
		t.Errorf("answer = %v, want a move to duels-a ordered for match %s", resp.GetResult(), matchOne)
	}
	if moves := rig.fleet.ordered(); !reflect.DeepEqual(moves, []string{"ns/" + seatedAlice + "->duels-a"}) {
		t.Errorf("moves = %v, want alice to duels-a, which her proxy leaves undone while she is there", moves)
	}
}

func TestALateSeatOnTheGamePathMovesNobodyThere(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.online(t, "lobby-a")
	late := make(chan struct{})
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		if podUID != "pod-a" {
			return grantSeats(podUID, order)
		}
		go func() {
			defer close(late)
			time.Sleep(rig.s.opts.MatchOrderWait + 100*time.Millisecond)
			rig.s.handle(context.Background(), logr.Discard(),
				grpcauth.Identity{Namespace: "ns", PodUID: podUID, Role: agent.RoleServer},
				&agentpb.ServerMessage{Message: &agentpb.ServerMessage_SeatOutcome{
					SeatOutcome: &agentpb.SeatOutcome{Id: order.GetId(), Ok: true},
				}}, nil)
		}()
		return podUID, nil
	})

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))
	<-late

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-b for match %s", resp.GetResult(), matchTwo)
	}
	if moves := rig.fleet.ordered(); !reflect.DeepEqual(moves, []string{"ns/" + seatedAlice + "->duels-b"}) {
		t.Errorf("moves = %v, want exactly one, alice to duels-b", moves)
	}
}

func TestASilentServerSeatsNobodyAndNothingMoves(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.online(t, "lobby-a")

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "did not answer")
	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "could seat")
	if n := len(rig.seatOrders()); n != 3 {
		t.Errorf("seat orders = %d, want one by match and one to each match by game", n)
	}

	rig.fan.mu.Lock()
	rig.fan.live["pod-a"] = false
	rig.fan.mu.Unlock()
	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "no agent")

	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

func TestOneServerCannotAnswerAnothersSeat(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(func(_ string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		return "pod-b", &agentpb.SeatOutcome{Id: order.GetId(), Ok: true}
	})

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "did not answer")

	rig.seat(func(podUID string, _ *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		return podUID, &agentpb.SeatOutcome{Id: 0, Ok: true}
	})
	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "did not answer")

	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

func TestAConnectToAMatchGroupOrItsServerIsRefused(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	for _, caller := range []grpcauth.Identity{proxyCaller, serverCaller} {
		for name, req := range map[string]*agentpb.ConnectRequest{
			"the group":  {Target: &agentpb.ConnectRequest_Group{Group: "duels"}},
			"its server": {Target: &agentpb.ConnectRequest_Server{Server: "duels-a"}},
		} {
			got := askSeat(rig.s, caller, req)
			if got.GetError().GetReason() != agentpb.RequestError_REFUSED {
				t.Errorf("%s naming %s: answer = %v, want REFUSED", caller.Role, name, got.GetResult())
				continue
			}
			refusedWith(t, got, agentpb.RequestError_REFUSED, "by match or by game")
		}
	}
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("orders = %d, want none", n)
	}
	if moves := rig.fleet.ordered(); len(moves) != 0 {
		t.Errorf("moves = %v, want none", moves)
	}
}

func TestAConnectToAnOrdinaryGroupIsUnchanged(t *testing.T) {
	lobby := readyServer("lobby-b", "lobby", "pod-l")
	lobby.Status.Registered = true
	lobby.Status.Slots = 100
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1),
		scalableGroup("lobby", 1, 3), lobby)
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	for name, req := range map[string]*agentpb.ConnectRequest{
		"the group":  {Target: &agentpb.ConnectRequest_Group{Group: "lobby"}},
		"its server": {Target: &agentpb.ConnectRequest_Server{Server: "lobby-b"}},
	} {
		got := askSeat(rig.s, proxyCaller, req).GetConnect()
		if !got.GetOrdered() || got.GetTarget() != "lobby-b" || got.GetMatch() != "" {
			t.Errorf("naming %s: answer = %v, want a move to lobby-b and no match", name, got)
		}
		if answersOffTheLoop(&agentpb.CloudRequest{Request: &agentpb.CloudRequest_Connect{Connect: req}}) {
			t.Errorf("naming %s: the connect leaves the session loop, want it answered on it as before", name)
		}
	}
	want := []string{"ns/" + seatedAlice + "->lobby-b", "ns/" + seatedAlice + "->lobby-b"}
	if moves := rig.fleet.ordered(); !reflect.DeepEqual(moves, want) {
		t.Errorf("moves = %v, want two to lobby-b", moves)
	}
	if n := rig.ordersSent(); n != 0 {
		t.Errorf("orders = %d, want no seat asked", n)
	}
	for _, req := range []*agentpb.ConnectRequest{byMatch(matchOne), byGame("skyduel")} {
		if !answersOffTheLoop(&agentpb.CloudRequest{Request: &agentpb.CloudRequest_Connect{Connect: req}}) {
			t.Errorf("a connect to %v is answered on the session loop, want it off it", req.GetTarget())
		}
	}
}

func (r *seatRig) releases(podUID string) []string {
	var out []string
	for _, msg := range r.sentTo(podUID) {
		if release := msg.GetReleaseSeat(); release != nil {
			out = append(out, release.GetMatchId()+" "+release.GetPlayerUuid())
		}
	}
	return out
}

func kinds(sent []*agentpb.OperatorToServer) []string {
	var out []string
	for _, msg := range sent {
		switch {
		case msg.GetSeatPlayer() != nil:
			out = append(out, "seat "+msg.GetSeatPlayer().GetMatchId())
		case msg.GetReleaseSeat() != nil:
			out = append(out, "release "+msg.GetReleaseSeat().GetMatchId())
		default:
			out = append(out, fmt.Sprintf("%T", msg.GetMessage()))
		}
	}
	return out
}

func TestASeatNotAnsweredInTimeIsGivenBack(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedBob))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.online(t, "lobby-a")

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "did not answer")

	want := []string{"seat " + matchOne, "release " + matchOne}
	if got := kinds(rig.sentTo("pod-a")); !reflect.DeepEqual(got, want) {
		t.Fatalf("sent to duels-a = %v, want %v", got, want)
	}
	if got := rig.releases("pod-a"); !reflect.DeepEqual(got, []string{matchOne + " " + seatedAlice}) {
		t.Errorf("releases = %v, want alice's seat in %s", got, matchOne)
	}

	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		if podUID == "pod-a" {
			return podUID, nil
		}
		return grantSeats(podUID, order)
	})
	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" {
		t.Fatalf("answer = %v, want a move to duels-b", resp.GetResult())
	}
	want = append(want, "seat "+matchOne, "release "+matchOne)
	if got := kinds(rig.sentTo("pod-a")); !reflect.DeepEqual(got, want) {
		t.Errorf("sent to duels-a = %v, want %v", got, want)
	}
	if got := rig.releases("pod-b"); len(got) != 0 {
		t.Errorf("releases to the server that granted = %v, want none", got)
	}
}

func TestARefusedSeatIsNotGivenBack(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(func(podUID string, order *agentpb.SeatPlayer) (string, *agentpb.SeatOutcome) {
		return podUID, &agentpb.SeatOutcome{Id: order.GetId(), Refusal: agentpb.SeatOutcome_FULL}
	})

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_REFUSED, "no free seat")
	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "could seat")

	if got := rig.releases("pod-a"); len(got) != 0 {
		t.Errorf("releases = %v, want none after a refusal", got)
	}
}

func TestASeatGrantedGivesBackTheSeatsOnOtherServers(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2),
		matchServer("duels-c", "pod-c", 3))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedAlice, seatedBob))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2), openMatch(matchThree, 3, seatedAlice))
	rig.host("pod-c", "duels-c", openMatch("44444444-4444-4444-8444-444444444444", 4, seatedBob))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byMatch(matchTwo))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-b for match %s", resp.GetResult(), matchTwo)
	}
	if got := rig.releases("pod-a"); !reflect.DeepEqual(got, []string{matchOne + " " + seatedAlice}) {
		t.Errorf("releases to duels-a = %v, want alice's seat in %s", got, matchOne)
	}
	if got := rig.releases("pod-b"); len(got) != 0 {
		t.Errorf("releases to the server that granted = %v, want none; it ends its other seats itself", got)
	}
	if got := rig.releases("pod-c"); len(got) != 0 {
		t.Errorf("releases to duels-c = %v, want none where alice holds no seat", got)
	}
}

func TestAGameConnectWaitsForTheFleetToReportAfterARestart(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.agents = agent.New(rig.clock.Now, time.Second)
	rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
	rig.agents.MarkServing()
	rig.agents.Connect("proxy-a", agent.RoleProxy)
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.seat(grantSeats)

	rig.clock.advance(phase.ReconnectGrace - time.Second)
	rig.online(t, "lobby-a")
	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "moments ago")
	if n := len(rig.seatOrders()); n != 0 {
		t.Errorf("seat orders = %d while duels-b had not reported, want none", n)
	}

	rig.clock.advance(time.Second)
	rig.online(t, "lobby-a")
	if got := askSeat(rig.s, proxyCaller, byGame("skyduel")).GetConnect(); got.GetMatch() != matchOne {
		t.Errorf("answer = %v, want alice seated in %s once the grace has passed", got, matchOne)
	}
}

func TestAGameConnectWaitsForARetiringServerToReportAfterARestart(t *testing.T) {
	retiring := matchServer("duels-b", "pod-b", 2)
	retiring.Status.Phase = string(phase.Retiring)
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), retiring)
	rig.agents = agent.New(rig.clock.Now, time.Second)
	rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
	rig.agents.MarkServing()
	rig.agents.Connect("proxy-a", agent.RoleProxy)
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.seat(grantSeats)

	rig.online(t, "lobby-a")
	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "moments ago")
	if n := len(rig.seatOrders()); n != 0 {
		t.Errorf("seat orders = %d while the retiring duels-b had not reported, want none", n)
	}
}

func TestASeatHeldBeforeAnUnansweredAskIsNotGivenBack(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedAlice))
	rig.online(t, "lobby-a")

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "did not answer")
	refusedWith(t, askSeat(rig.s, proxyCaller, byGame("skyduel")), agentpb.RequestError_UNAVAILABLE, "could seat")

	if got := kinds(rig.sentTo("pod-a")); !reflect.DeepEqual(got, []string{"seat " + matchOne, "seat " + matchOne}) {
		t.Errorf("sent to duels-a = %v, want the two asks and no release of the seat alice held", got)
	}
}

func TestAPlayerSeatedWhereTheyAreGivesBackTheirSeatsElsewhere(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1, seatedAlice))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2))
	rig.online(t, "duels-b")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, matchCaller, byMatch(matchTwo))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetTarget() != "duels-b" || got.GetMatch() != matchTwo {
		t.Fatalf("answer = %v, want a move to duels-b ordered for match %s", resp.GetResult(), matchTwo)
	}
	if got := rig.releases("pod-a"); !reflect.DeepEqual(got, []string{matchOne + " " + seatedAlice}) {
		t.Errorf("releases to duels-a = %v, want alice's seat in %s", got, matchOne)
	}
}

func confirmed(req *agentpb.ConnectRequest) *agentpb.ConnectRequest {
	req.Confirm = true
	return req
}

func TestATypedJoinCarriesItsConfirmationIntoTheMove(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.host("pod-b", "duels-b", openMatch(matchTwo, 2, seatedBob))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)
	rig.fleet.confirms = true

	byID := askSeat(rig.s, serverCaller, confirmed(byMatch(matchOne))).GetConnect()
	byName := askSeat(rig.s, serverCaller, confirmed(byGame("skyduel"))).GetConnect()

	if !byID.GetOrdered() || !byID.GetConfirming() || !byName.GetOrdered() || !byName.GetConfirming() {
		t.Fatalf("answers = %v and %v, want both ordered and confirming", byID, byName)
	}
	got := rig.fleet.sentConfirmations()
	if len(got) != 2 || got[0].GetMatchName() != "skyduel-1" || got[1].GetMatchName() != "skyduel-2" {
		t.Errorf("confirmations = %v, want skyduel-1 for the join by id and skyduel-2, the fuller match, by game", got)
	}
}

func TestAConnectThatAsksNoConfirmationMovesWithoutOne(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)
	rig.fleet.confirms = true

	got := askSeat(rig.s, serverCaller, byMatch(matchOne)).GetConnect()

	if !got.GetOrdered() || got.GetConfirming() {
		t.Errorf("answer = %v, want ordered and not confirming", got)
	}
	if c := rig.fleet.sentConfirmations(); len(c) != 1 || c[0] != nil {
		t.Errorf("confirmations = %v, want one move without one", c)
	}
}

func TestAConfirmationNoProxyCanSendIsNotPromised(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	got := askSeat(rig.s, serverCaller, confirmed(byMatch(matchOne))).GetConnect()

	if !got.GetOrdered() || got.GetConfirming() {
		t.Errorf("answer = %v, want ordered and not confirming, so the asking agent says it itself", got)
	}
	if moves := rig.fleet.ordered(); len(moves) != 1 {
		t.Errorf("moves = %v, want the move all the same", moves)
	}
}

// The proxy sends the confirmation without moving a player already on the
// target, so the asking agent stays silent there too.
func TestAJoinWhereThePlayerAlreadyIsIsConfirmedByTheProxy(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1), openMatch(matchTwo, 2))
	rig.online(t, "duels-a")
	rig.seat(grantSeats)
	rig.fleet.confirms = true

	got := askSeat(rig.s, matchCaller, confirmed(byMatch(matchTwo))).GetConnect()

	if !got.GetOrdered() || !got.GetConfirming() {
		t.Errorf("answer = %v, want ordered and confirming", got)
	}
	if c := rig.fleet.sentConfirmations(); len(c) != 1 || c[0].GetMatchName() != "skyduel-2" {
		t.Errorf("confirmations = %v, want skyduel-2 with the move", c)
	}
}

func TestAProxysHelloSaysWhetherItConfirmsMoves(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))

	rig.s.handleProxy(context.Background(), logr.Discard(), proxyCaller, &agentpb.ProxyMessage{
		Message: &agentpb.ProxyMessage_Hello{Hello: &agentpb.Hello{Version: "test", ConfirmsMoves: true}},
	}, nil)
	rig.s.handleProxy(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "gateway-1", PodUID: "proxy-old", Role: agent.RoleProxy},
		&agentpb.ProxyMessage{Message: &agentpb.ProxyMessage_Hello{Hello: &agentpb.Hello{Version: "old"}}}, nil)

	rig.fleet.mu.Lock()
	defer rig.fleet.mu.Unlock()
	if want := map[string]bool{"proxy-a": true, "proxy-old": false}; !reflect.DeepEqual(rig.fleet.confirmers, want) {
		t.Errorf("confirmers = %v, want %v", rig.fleet.confirmers, want)
	}
}

func beyondSeats(req *agentpb.ConnectRequest) *agentpb.ConnectRequest {
	req.BeyondSeats = true
	return req
}

func TestAMatchConnectForwardsBeyondSeats(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	askSeat(rig.s, proxyCaller, byMatch(matchOne))
	askSeat(rig.s, proxyCaller, beyondSeats(byMatch(matchOne)))

	orders := rig.seatOrders()
	if len(orders) != 2 || orders[0].GetBeyondSeats() || !orders[1].GetBeyondSeats() {
		t.Errorf("seat orders = %v, want the flag only on the second, which asked for it", orders)
	}
}

func TestAGameConnectNeverForwardsBeyondSeats(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", openMatch(matchOne, 1))
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, beyondSeats(byGame("skyduel")))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != matchOne {
		t.Fatalf("answer = %v, want a move for match %s", resp.GetResult(), matchOne)
	}
	if orders := rig.seatOrders(); len(orders) != 1 || orders[0].GetBeyondSeats() {
		t.Errorf("seat orders = %v, want one without the flag", orders)
	}
}

func TestAPlayerBeyondTheSeatsPassesAClosedDoor(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	held := openMatch(matchOne, 1)
	held.Beyond = []string{seatedAlice}
	rig.host("pod-a", "duels-a", held)
	rig.closeDoor(t, "pod-a")
	rig.online(t, "lobby-a")

	refusedWith(t, askSeat(rig.s, proxyCaller, byMatch(matchOne)), agentpb.RequestError_UNAVAILABLE, "did not answer")

	want := []string{"seat " + matchOne}
	if got := kinds(rig.sentTo("pod-a")); !reflect.DeepEqual(got, want) {
		t.Errorf("sent to duels-a = %v, want the ask and no release: alice is listed beyond the seats", got)
	}
}

func TestBeyondSeatsLeaveAGameCandidateOpen(t *testing.T) {
	rig := newSeatRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	crowded := openMatch(matchOne, 1, seatedBob)
	crowded.MaxPlayers = 2
	crowded.Beyond = []string{seatedCarol, seatedAlice}
	rig.host("pod-a", "duels-a", crowded)
	rig.online(t, "lobby-a")
	rig.seat(grantSeats)

	resp := askSeat(rig.s, proxyCaller, byGame("skyduel"))

	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != matchOne {
		t.Fatalf("answer = %v, want a move for match %s: one of two seats is free", resp.GetResult(), matchOne)
	}
}
