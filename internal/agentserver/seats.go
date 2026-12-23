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
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
)

type seatCandidate struct {
	ID, Name, PodUID    string
	Server              string
	Number              int32
	Players, MaxPlayers int
	// HeldBefore is a match that listed the player before the ask: a late
	// answer there renewed their seat and created none.
	HeldBefore bool
}

// seatsAsked holds, per match, the seats asked of its server and not yet
// answered, and the seats granted there that no stored report lists yet. The
// agent sends the report listing a grant right behind it on the same stream.
type seatsAsked struct {
	mu    sync.Mutex
	asked map[string]int
	owed  map[string]string // match id → the pod whose next report lists a grant there
}

// ask counts a seat order unless the match's end stands. Checking under the
// same lock as held means an end marked before held is asked sees this order,
// or this order sees the mark.
func (a *seatsAsked) ask(matchID string, endStanding func(string) bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if endStanding(matchID) {
		return false
	}
	if a.asked == nil {
		a.asked = map[string]int{}
	}
	a.asked[matchID]++
	return true
}

func (a *seatsAsked) answered(podUID, matchID string, granted bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asked[matchID]--; a.asked[matchID] <= 0 {
		delete(a.asked, matchID)
	}
	if granted {
		if a.owed == nil {
			a.owed = map[string]string{}
		}
		a.owed[matchID] = podUID
	}
}

func (a *seatsAsked) reported(podUID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	maps.DeleteFunc(a.owed, func(_, pod string) bool { return pod == podUID })
}

func (a *seatsAsked) gone(matchID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.owed, matchID)
}

func (a *seatsAsked) held(matchID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, owed := a.owed[matchID]
	return a.asked[matchID] > 0 || owed
}

var seatInEndingMatch = &agentpb.SeatOutcome{
	Refusal: agentpb.SeatOutcome_NOT_JOINABLE, Message: "the operator is ending that match",
}

func listsPlayer(m match.Match, player string) bool {
	player = strings.ToLower(player)
	return slices.Contains(m.Players, player) || slices.Contains(m.Beyond, player)
}

// seatOrder fills the fullest match first, so one round fills and starts
// rather than several waiting half empty.
func seatOrder(cands []seatCandidate) []seatCandidate {
	sorted := slices.Clone(cands)
	slices.SortFunc(sorted, func(a, b seatCandidate) int {
		return cmp.Or(
			cmp.Compare(b.Players, a.Players),
			cmp.Compare(a.Number, b.Number),
			cmp.Compare(a.ID, b.ID),
		)
	})
	return sorted
}

func seatsAPlayer(req *agentpb.ConnectRequest) bool {
	switch req.GetTarget().(type) {
	case *agentpb.ConnectRequest_Match, *agentpb.ConnectRequest_Game:
		return true
	}
	return false
}

// answerSeatConnect asks a match's server for a seat and moves the player only
// once it is granted, so nobody arrives at a door that turns them away. The
// operator keeps no seats of its own: the server's next report lists the
// player, and until then a server's FULL settles a race between two connects.
func (s *Server) answerSeatConnect(
	ctx context.Context,
	logger logr.Logger,
	id grpcauth.Identity,
	reqID uint64,
	state *agentpb.NetworkState,
	player *agentpb.RosterEntry,
	req *agentpb.ConnectRequest,
) *agentpb.CloudResponse {
	if s.opts.Matches == nil {
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE, "this operator does not run matches")
	}
	if _, byGame := req.GetTarget().(*agentpb.ConnectRequest_Game); byGame {
		return s.seatInGame(ctx, logger, id, reqID, state, player, req.GetGame(), req.GetConfirm())
	}
	return s.seatInMatch(ctx, logger, id, reqID, state, player, req.GetMatch(), req.GetConfirm(), req.GetBeyondSeats())
}

func (s *Server) seatInMatch(
	ctx context.Context,
	logger logr.Logger,
	id grpcauth.Identity,
	reqID uint64,
	state *agentpb.NetworkState,
	player *agentpb.RosterEntry,
	matchID string,
	confirm, beyond bool,
) *agentpb.CloudResponse {
	m, ok := s.opts.Matches.Find(id.Namespace, matchID)
	if !ok {
		return refuse(reqID, agentpb.RequestError_NOT_FOUND, "no match with that id is on this network")
	}
	if m.State == match.Starting {
		return refuse(reqID, agentpb.RequestError_REFUSED,
			"that match is still starting; it takes players once its host opens it")
	}
	srv := serverOf(state, m)
	if srv == nil {
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			"that match's server is not on this network just now, so nobody can be seated in it")
	}
	if srv.GetJoinsClosed() && !listsPlayer(m, player.GetUuid()) {
		return refuse(reqID, agentpb.RequestError_REFUSED,
			"that match's server has closed its door, so it gives no new seats until it opens it again")
	}
	if !srv.GetRegistered() && player.GetServer() != m.Server {
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			"that match's server is not taking players through the proxies right now, "+
				"so only a player already on it can be seated there")
	}

	c := seatCandidate{
		ID: m.ID, Name: m.Name(), PodUID: m.PodUID, Server: m.Server, Number: m.Number,
		HeldBefore: listsPlayer(m, player.GetUuid()),
	}
	outcome, sent := s.askSeat(ctx, c, player.GetUuid(), beyond)
	switch {
	case outcome == seatInEndingMatch:
		return refuse(reqID, agentpb.RequestError_REFUSED, "that match is being ended, so it seats nobody")
	case !sent:
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			"that match's server has no agent connected, so nothing can reach it")
	case outcome == nil:
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			fmt.Sprintf("that match's server did not answer within %s", s.matchOrderWait()))
	case outcome.GetOk():
		return s.seated(logger, id, reqID, player, c, confirm)
	}
	logger.V(1).Info("a server refused a seat", "server", c.Server, "match", c.ID,
		"refusal", outcome.GetRefusal().String(), "message", clip(outcome.GetMessage(), matchOutcomeMaxMessage))
	switch outcome.GetRefusal() {
	case agentpb.SeatOutcome_UNKNOWN_MATCH:
		return refuse(reqID, agentpb.RequestError_NOT_FOUND, "that match's server no longer runs it")
	case agentpb.SeatOutcome_FULL:
		return refuse(reqID, agentpb.RequestError_REFUSED, serverSaid("that match has no free seat", outcome))
	case agentpb.SeatOutcome_NOT_JOINABLE:
		return refuse(reqID, agentpb.RequestError_REFUSED,
			serverSaid("that match does not take players just now", outcome))
	case agentpb.SeatOutcome_SHUTTING_DOWN:
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			serverSaid("that match's server is shutting down", outcome))
	default:
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			serverSaid("that match's server did not seat the player", outcome))
	}
}

func (s *Server) seatInGame(
	ctx context.Context,
	logger logr.Logger,
	id grpcauth.Identity,
	reqID uint64,
	state *agentpb.NetworkState,
	player *agentpb.RosterEntry,
	name string,
	confirm bool,
) *agentpb.CloudResponse {
	var groups spawneryv1alpha1.ServerGroupList
	if err := s.opts.State.Reader.List(ctx, &groups, client.InNamespace(id.Namespace)); err != nil {
		logger.V(1).Info("could not list server groups for a connect by game", "reason", err.Error())
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE, "the operator could not read this network just now")
	}
	group, game := gameOwner(groups.Items, name)
	if game == nil {
		return refuse(reqID, agentpb.RequestError_NOT_FOUND, "no group of this network hosts a game by that name")
	}
	if s.awaitingReports(state, group.Name) {
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE, awaitingReportsMessage)
	}
	leaving, err := s.leavingServers(ctx, id.Namespace)
	if err != nil {
		logger.V(1).Info("could not list servers for a connect by game", "reason", err.Error())
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE, "the operator could not read this network just now")
	}

	var cands []seatCandidate
	for _, m := range s.opts.Matches.Matches(id.Namespace) {
		if m.Game != name || m.State != match.Open || len(m.Players) >= int(m.MaxPlayers) ||
			!joinable(state, leaving, m) || s.opts.Matches.EndStanding(m.ID) {
			continue
		}
		cands = append(cands, seatCandidate{
			ID: m.ID, Name: m.Name(), PodUID: m.PodUID, Server: m.Server, Number: m.Number,
			Players: len(m.Players), MaxPlayers: int(m.MaxPlayers),
			HeldBefore: listsPlayer(m, player.GetUuid()),
		})
	}
	if len(cands) == 0 {
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
			"no open match of that game has a free seat; the operator starts none for a connect, "+
				"so starting one is the caller's decision")
	}

	tries := 0
	for _, c := range seatOrder(cands) {
		if tries == placeMaxTries {
			break
		}
		// A pick by game never takes a place beyond the seats, whatever the request says.
		outcome, sent := s.askSeat(ctx, c, player.GetUuid(), false)
		if sent {
			tries++
		}
		if outcome.GetOk() {
			return s.seated(logger, id, reqID, player, c, confirm)
		}
		logger.V(1).Info("a match did not seat a player", "server", c.Server, "match", c.ID, "sent", sent,
			"answered", outcome != nil, "refusal", outcome.GetRefusal().String(),
			"message", clip(outcome.GetMessage(), matchOutcomeMaxMessage))
	}
	return refuse(reqID, agentpb.RequestError_UNAVAILABLE,
		"none of the open matches of that game asked could seat the player; "+
			"the same request may work in a moment, or a new match can be started")
}

// askSeat sends one SeatPlayer and waits for its answer. A nil outcome with
// sent true is a server that did not answer in time; unless the player held a
// seat there before, it is sent a ReleaseSeat, which follows the SeatPlayer on
// the same stream and so undoes a late grant. A match whose end stands is not
// asked: the outcome is seatInEndingMatch and sent false.
func (s *Server) askSeat(
	ctx context.Context, c seatCandidate, player string, beyond bool,
) (*agentpb.SeatOutcome, bool) {
	if !s.seats.ask(c.ID, s.opts.Matches.EndStanding) {
		return seatInEndingMatch, false
	}
	orderID, answer, forget := s.seatOrders.open(c.PodUID)
	if !s.opts.Servers.Send(c.PodUID, &agentpb.OperatorToServer{
		Message: &agentpb.OperatorToServer_SeatPlayer{SeatPlayer: &agentpb.SeatPlayer{
			Id: orderID, MatchId: c.ID, PlayerUuid: player, BeyondSeats: beyond,
		}},
	}) {
		forget()
		s.seats.answered(c.PodUID, c.ID, false)
		return nil, false
	}
	outcome, answered := await(ctx, s.matchOrderWait(), answer, forget)
	if !answered && !c.HeldBefore {
		s.releaseSeat(c.PodUID, c.ID, player)
	}
	s.seats.answered(c.PodUID, c.ID, outcome.GetOk())
	if !answered {
		return nil, true
	}
	return outcome, true
}

func (s *Server) releaseSeat(podUID, matchID, player string) {
	s.opts.Servers.Send(podUID, &agentpb.OperatorToServer{
		Message: &agentpb.OperatorToServer_ReleaseSeat{ReleaseSeat: &agentpb.ReleaseSeat{
			MatchId: matchID, PlayerUuid: player,
		}},
	})
}

// releaseSeatsElsewhere gives back the player's seats on every server but the
// one that just seated them; the agent ends seats there itself.
func (s *Server) releaseSeatsElsewhere(namespace, player string, granted seatCandidate) {
	for _, m := range s.opts.Matches.Matches(namespace) {
		if m.PodUID != granted.PodUID && listsPlayer(m, player) {
			s.releaseSeat(m.PodUID, m.ID, strings.ToLower(player))
		}
	}
}

func (s *Server) seated(
	logger logr.Logger,
	id grpcauth.Identity,
	reqID uint64,
	player *agentpb.RosterEntry,
	c seatCandidate,
	confirm bool,
) *agentpb.CloudResponse {
	logger.V(1).Info("seated a player", "server", c.Server, "match", c.ID)
	defer s.releaseSeatsElsewhere(id.Namespace, player.GetUuid(), c)
	// Even when the roster shows the player there: it is a report interval old,
	// and the proxy moves nobody already on the target.
	var confirmation *agentpb.MoveConfirmation
	if confirm {
		confirmation = &agentpb.MoveConfirmation{MatchName: c.Name}
	}
	confirming := s.opts.Proxies.Move(id.Namespace, player.GetUuid(), c.Server, confirmation)
	if confirm && !confirming {
		logger.Info("left a typed join's line to the asking server: a proxy of the namespace does not confirm "+
			"moves, or the move cut a proxy's stream", "server", c.Server, "match", c.ID)
	}
	return connected(reqID, &agentpb.ConnectResult{Ordered: true, Target: c.Server, Match: c.ID, Confirming: confirming})
}

// serverOf is the server of the picture the match runs on, or nil when the pod
// that runs it is no longer the one behind that server.
func serverOf(state *agentpb.NetworkState, m match.Match) *agentpb.ServerState {
	for _, srv := range state.GetServers() {
		if srv.GetName() == m.Server && srv.GetIncarnation() == m.PodUID {
			return srv
		}
	}
	return nil
}

func joinable(state *agentpb.NetworkState, leaving map[string]bool, m match.Match) bool {
	srv := serverOf(state, m)
	return srv != nil && srv.GetRegistered() && !srv.GetJoinsClosed() && !leaving[m.Server]
}

func serverSaid(sentence string, outcome *agentpb.SeatOutcome) string {
	if said := clip(outcome.GetMessage(), matchOutcomeMaxMessage); said != "" {
		return sentence + "; its server says: " + said
	}
	return sentence
}

// A player moved to a match host without a seat would be turned away at the
// door.
func (s *Server) namesAMatchHost(ctx context.Context, namespace string, req *agentpb.ConnectRequest) bool {
	group := req.GetGroup()
	if name := req.GetServer(); name != "" {
		var srv spawneryv1alpha1.Server
		if err := s.opts.State.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &srv); err != nil {
			return false
		}
		group = srv.Spec.GroupRef.Name
	}
	if group == "" {
		return false
	}
	var g spawneryv1alpha1.ServerGroup
	if err := s.opts.State.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: group}, &g); err != nil {
		return false
	}
	return g.HostsMatches()
}
