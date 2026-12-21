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
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/openmatches"
	"github.com/spawnery/spawnery/internal/phase"
)

const (
	// MatchOrderWait is how long a start waits on one server. Times
	// placeMaxTries it stays inside ExecuteWait, and so inside the ten seconds
	// an agent waits for any answer.
	MatchOrderWait = 2500 * time.Millisecond

	placeMaxTries = 3

	matchOutcomeMaxMessage = 256
)

type placeCandidate struct {
	Name, PodUID  string
	Number        int32
	Matches       int
	HeapExhausted bool
	Outdated      bool
}

// placementOrder fills the fullest server first, so the emptier ones can drain
// and go when the scaler wants them to. A heap-exhausted server comes after
// every other, so exhausted ones cannot use up the tries, yet one accepted
// order can still bring it back. An outdated server comes after every current
// one: the group sizes itself by current places only, and a group waiting for
// its changeover turn still has to start matches somewhere.
func placementOrder(cands []placeCandidate) []placeCandidate {
	sorted := slices.Clone(cands)
	slices.SortFunc(sorted, func(a, b placeCandidate) int {
		return cmp.Or(
			cmp.Compare(trueLast(a.Outdated), trueLast(b.Outdated)),
			cmp.Compare(trueLast(a.HeapExhausted), trueLast(b.HeapExhausted)),
			cmp.Compare(b.Matches, a.Matches),
			cmp.Compare(numberedFirst(a.Number), numberedFirst(b.Number)),
			cmp.Compare(a.Name, b.Name),
		)
	})
	return sorted
}

func trueLast(b bool) int {
	if b {
		return 1
	}
	return 0
}

// numberedFirst sorts 0, an unnumbered server, after every numbered one.
func numberedFirst(n int32) int64 {
	if n == 0 {
		return math.MaxInt64
	}
	return int64(n)
}

func (s *Server) matchOrderWait() time.Duration {
	if s.opts.MatchOrderWait > 0 {
		return s.opts.MatchOrderWait
	}
	return MatchOrderWait
}

func (s *Server) matchesChanged(namespace string) {
	if s.opts.MatchesChanged != nil {
		s.opts.MatchesChanged(namespace)
	}
	if s.keeper != nil {
		s.keeper.poke(namespace)
	}
}

func await[T any](ctx context.Context, wait time.Duration, answer <-chan T, forget func()) (T, bool) {
	deadline, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	select {
	case got := <-answer:
		return got, true
	case <-deadline.Done():
		forget()
		// select picks at random between ready cases, and an answer that came
		// in before the deadline must not be reported as missing.
		select {
		case got := <-answer:
			return got, true
		default:
			var none T
			return none, false
		}
	}
}

type MatchError struct {
	Kind    agentpb.RequestError_Reason
	Message string
}

func (e *MatchError) Error() string { return e.Message }

func (s *Server) StartMatch(
	ctx context.Context,
	logger logr.Logger,
	namespace, game string,
	attributes map[string]string,
) (*agentpb.MatchState, error) {
	refused := func(cause string, reason agentpb.RequestError_Reason, message string) (*agentpb.MatchState, error) {
		MatchStartsRefused.WithLabelValues(cause).Inc()
		return nil, &MatchError{Kind: reason, Message: message}
	}
	unreadable := func() (*agentpb.MatchState, error) {
		return refused(startRefusedUnavailable, agentpb.RequestError_UNAVAILABLE,
			"the operator could not read this network just now")
	}
	if s.opts.Matches == nil {
		return refused(startRefusedUnavailable, agentpb.RequestError_UNAVAILABLE, "this operator does not run matches")
	}
	var groups spawneryv1alpha1.ServerGroupList
	if err := s.opts.State.Reader.List(ctx, &groups, client.InNamespace(namespace)); err != nil {
		logger.V(1).Info("could not list server groups for a match start", "reason", err.Error())
		return unreadable()
	}
	group, spec := gameOwner(groups.Items, game)
	if spec == nil {
		return refused(startRefusedUnknownGame, agentpb.RequestError_NOT_FOUND,
			"no group of this network hosts a game by that name")
	}
	if message, ok := matchAttributesRefusal(attributes); !ok {
		return refused(startRefusedBadAttributes, agentpb.RequestError_REFUSED, message)
	}
	if message, ok := reservedAttributeRefusal(attributes); !ok {
		return refused(startRefusedBadAttributes, agentpb.RequestError_REFUSED, message)
	}

	m, result := s.placeMatch(ctx, logger, namespace, group, spec, attributes, false)
	switch result {
	case placed:
		return netstate.ToMatchState(m), nil
	case placeUnreadable:
		return unreadable()
	case placeAwaitingReports:
		return refused(startRefusedAwaitingReports, agentpb.RequestError_UNAVAILABLE, awaitingReportsMessage)
	case placeGameFull:
		return refused(startRefusedGameFull, agentpb.RequestError_REFUSED,
			fmt.Sprintf("that game has its maxMatches of %d live matches; one has to end first",
				ptr.Deref(spec.MaxMatches, 0)))
	case placeNoServer:
		return refused(startRefusedNoServer, agentpb.RequestError_UNAVAILABLE,
			"no server of that game's group is ready and hosting it with room for another match; "+
				"the same request works once one is")
	default:
		return refused(startRefusedAllRefused, agentpb.RequestError_UNAVAILABLE,
			"no server of that game's group could take a match now; the same request may work in a moment")
	}
}

// answerStartMatch places a new match of a game on a server of the group that
// owns the game, resolved under id.Namespace. Any agent may ask, a server for a
// match on itself included, which is why it is answered off the session loop.
func (s *Server) answerStartMatch(
	ctx context.Context,
	logger logr.Logger,
	id grpcauth.Identity,
	reqID uint64,
	req *agentpb.StartMatchRequest,
) *agentpb.CloudResponse {
	state, err := s.StartMatch(ctx, logger, id.Namespace, req.GetGame(), req.GetAttributes())
	if err != nil {
		var merr *MatchError
		if errors.As(err, &merr) {
			return refuse(reqID, merr.Kind, merr.Message)
		}
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE, err.Error())
	}
	return &agentpb.CloudResponse{
		Id: reqID,
		Result: &agentpb.CloudResponse_StartMatch{StartMatch: &agentpb.StartMatchResult{
			Match: state,
		}},
	}
}

// reservedAttributeRefusal is for starts only: every report of a round the
// operator kept open carries the marker.
func reservedAttributeRefusal(attributes map[string]string) (string, bool) {
	var reserved []string
	for key := range attributes {
		if strings.HasPrefix(key, openmatches.ReservedPrefix) {
			reserved = append(reserved, key)
		}
	}
	if len(reserved) == 0 {
		return "", true
	}
	slices.Sort(reserved)
	return fmt.Sprintf("the attribute %q is reserved: names starting with %q belong to the operator",
		reserved[0], openmatches.ReservedPrefix), false
}

type placeResult int

const (
	placed placeResult = iota
	placeAwaitingReports
	placeGameFull
	placeNoServer
	placeAllRefused
	placeUnreadable
)

func (s *Server) placeMatch(
	ctx context.Context,
	logger logr.Logger,
	namespace string,
	group *spawneryv1alpha1.ServerGroup,
	game *spawneryv1alpha1.GameSpec,
	attributes map[string]string,
	move bool, // replaces a round on an outdated server: current servers only, maxMatches plus one
) (match.Match, placeResult) {
	state, err := s.opts.State.Build(ctx, namespace, netstate.ForProxies)
	if err != nil {
		logger.V(1).Info("could not read the network for a match start", "reason", err.Error())
		return match.Match{}, placeUnreadable
	}
	leaving, err := s.leavingServers(ctx, namespace)
	if err != nil {
		logger.V(1).Info("could not list servers for a match start", "reason", err.Error())
		return match.Match{}, placeUnreadable
	}

	if s.awaitingReports(state, group.Name) {
		return match.Match{}, placeAwaitingReports
	}
	limits := match.Limits{
		PerServer:  int(group.Spec.Matches.PerServer),
		MaxMatches: int(ptr.Deref(game.MaxMatches, 0)),
	}
	if move && limits.MaxMatches > 0 {
		limits.MaxMatches++
	}
	if limits.MaxMatches > 0 && s.opts.Matches.Live(namespace, game.Name) >= limits.MaxMatches {
		return match.Match{}, placeGameFull
	}

	cands := s.placeCandidates(state, leaving, group, game)
	if move {
		cands = slices.DeleteFunc(cands, func(c placeCandidate) bool { return c.Outdated })
	}
	if len(cands) == 0 {
		return match.Match{}, placeNoServer
	}

	order := matchOrder{
		namespace: namespace, group: group.Name, game: game, attributes: attributes, limits: limits,
	}
	if q := group.Spec.Matches.MinFreeHeap; q != nil {
		order.minFreeHeap = q.Value()
	}
	tries := 0
	for _, c := range placementOrder(cands) {
		if tries == placeMaxTries {
			break
		}
		m, sent, taken, err := s.orderMatch(ctx, logger, order, c)
		if errors.Is(err, match.ErrGameFull) {
			return match.Match{}, placeGameFull
		}
		if sent {
			tries++
		}
		if taken {
			return m, placed
		}
	}
	return match.Match{}, placeAllRefused
}

func (s *Server) placeCandidates(
	state *agentpb.NetworkState,
	leaving map[string]bool,
	group *spawneryv1alpha1.ServerGroup,
	game *spawneryv1alpha1.GameSpec,
) []placeCandidate {
	perServer := int(group.Spec.Matches.PerServer)
	var cands []placeCandidate
	for _, srv := range readyMembers(state, group.Name) {
		pod := srv.GetIncarnation()
		if !srv.GetRegistered() || srv.GetJoinsClosed() || leaving[srv.GetName()] ||
			!s.opts.Matches.Hosts(pod, game.Name) {
			continue
		}
		if n := s.opts.Matches.OnPod(pod); n < perServer {
			cands = append(cands, placeCandidate{
				Name: srv.GetName(), PodUID: pod, Number: srv.GetNumber(), Matches: n,
				HeapExhausted: s.opts.Matches.HeapExhausted(pod), Outdated: srv.GetStale(),
			})
		}
	}
	return cands
}

type matchOrder struct {
	namespace   string
	group       string
	game        *spawneryv1alpha1.GameSpec
	attributes  map[string]string
	minFreeHeap int64
	limits      match.Limits
}

// orderMatch reserves a match on one server and orders it there. sent means the
// order went out, taken that the server took it; the only error is
// match.ErrGameFull, which ends the request. The candidate list is seconds old
// by the second try, so the limits are checked again by Reserve.
func (s *Server) orderMatch(
	ctx context.Context,
	logger logr.Logger,
	o matchOrder,
	c placeCandidate,
) (m match.Match, sent, taken bool, err error) {
	namespace, game := o.namespace, o.game
	m, err = s.opts.Matches.Reserve(namespace, c.PodUID, c.Name, o.group, game.Name, o.attributes, game.MaxPlayers,
		o.limits)
	switch {
	case errors.Is(err, match.ErrServerFull), errors.Is(err, match.ErrServerGone):
		return match.Match{}, false, false, nil
	case err != nil:
		return match.Match{}, false, false, err
	}
	s.matchesChanged(namespace)

	orderID, answer, forget := s.matchOrders.open(c.PodUID)
	sent = s.opts.Servers.Send(c.PodUID, &agentpb.OperatorToServer{
		Message: &agentpb.OperatorToServer_StartMatch{StartMatch: &agentpb.StartMatch{
			Id: orderID,
			Match: &agentpb.ReportedMatch{
				Id:         m.ID,
				Game:       m.Game,
				Number:     m.Number,
				State:      agentpb.MatchState_STARTING,
				Attributes: m.Attributes,
				MaxPlayers: m.MaxPlayers,
			},
			MaxSeconds:       game.LifetimeSeconds(),
			MinFreeHeapBytes: o.minFreeHeap,
			RejoinSeconds:    game.RejoinWindowSeconds(),
		}},
	})
	if !sent {
		forget()
		s.opts.Matches.Release(m.ID)
		s.matchesChanged(namespace)
		MatchOrdersRefused.WithLabelValues(orderRefusedNotSent).Inc()
		return match.Match{}, false, false, nil
	}

	outcome, answered := await(ctx, s.matchOrderWait(), answer, forget)
	switch {
	case !answered:
		MatchOrdersRefused.WithLabelValues(orderRefusedNoAnswer).Inc()
		// The order may still arrive: the id is refused from now on, and the
		// server is told to end the match should it have started it.
		s.opts.Matches.Revoke(m.ID)
		s.matchesChanged(namespace)
		s.opts.Servers.Send(c.PodUID, &agentpb.OperatorToServer{
			Message: &agentpb.OperatorToServer_EndMatch{EndMatch: &agentpb.EndMatch{MatchId: m.ID}},
		})
		logger.Info("a server did not answer a match order in time", "server", c.Name, "match", m.Name())
		return match.Match{}, true, false, nil
	case outcome.GetOk():
		s.opts.Matches.Confirm(m.ID)
		logger.V(1).Info("started a match", "server", c.Name, "match", m.Name())
		return m, true, true, nil
	default:
		s.opts.Matches.Release(m.ID)
		if outcome.GetRefusal() == agentpb.MatchOutcome_LOW_HEAP {
			s.opts.Matches.RefusedForHeap(c.PodUID)
		}
		s.matchesChanged(namespace)
		MatchOrdersRefused.WithLabelValues(orderRefusal(outcome.GetRefusal())).Inc()
		logger.V(1).Info("a server refused a match", "server", c.Name, "refusal", outcome.GetRefusal().String(),
			"message", clip(outcome.GetMessage(), matchOutcomeMaxMessage))
		return match.Match{}, true, false, nil
	}
}

func orderRefusal(refusal agentpb.MatchOutcome_Refusal) string {
	switch refusal {
	case agentpb.MatchOutcome_LOW_HEAP:
		return orderRefusedLowHeap
	case agentpb.MatchOutcome_SHUTTING_DOWN:
		return orderRefusedShuttingDown
	case agentpb.MatchOutcome_NO_HOST:
		return orderRefusedNoHost
	default:
		return orderRefusedOther
	}
}

func gameOwner(groups []spawneryv1alpha1.ServerGroup, name string) (*spawneryv1alpha1.ServerGroup, *spawneryv1alpha1.GameSpec) {
	owner, ok := match.Owners(groups)[name]
	if !ok {
		return nil, nil
	}
	for i := range groups {
		g := &groups[i]
		if g.Name != owner {
			continue
		}
		for j := range g.Spec.Matches.Games {
			if g.Spec.Matches.Games[j].Name == name {
				return g, &g.Spec.Matches.Games[j]
			}
		}
	}
	return nil, nil
}

func readyMembers(state *agentpb.NetworkState, group string) []*agentpb.ServerState {
	return membersIn(state, group, phase.Ready)
}

func membersIn(state *agentpb.NetworkState, group string, phases ...phase.Phase) []*agentpb.ServerState {
	var members []*agentpb.ServerState
	for _, srv := range state.GetServers() {
		if srv.GetGroup() == group && slices.Contains(phases, phase.Phase(srv.GetPhase())) && srv.GetIncarnation() != "" {
			members = append(members, srv)
		}
	}
	return members
}

const awaitingReportsMessage = "the operator came up moments ago and not every server of that game's group " +
	"has told it its matches yet; the same request works shortly"

// awaitingReports holds back a start or a connect by game after a restart:
// until every server that may run a match has reported, the registry misses
// matches, so a start could overfill a server or pass maxMatches, and a
// connect could pass over the match with room. A Retiring or Draining server
// takes no new match but may still run some.
func (s *Server) awaitingReports(state *agentpb.NetworkState, group string) bool {
	if s.opts.Agents.ServingFor() >= phase.ReconnectGrace {
		return false
	}
	for _, srv := range membersIn(state, group, phase.Ready, phase.Retiring, phase.Draining) {
		if !s.opts.Matches.Reported(srv.GetIncarnation()) {
			return true
		}
	}
	return false
}

func (s *Server) EndMatch(
	ctx context.Context,
	logger logr.Logger,
	namespace, matchID string,
) error {
	if s.opts.Matches == nil {
		return &MatchError{Kind: agentpb.RequestError_UNAVAILABLE, Message: "this operator does not run matches"}
	}
	m, ok := s.opts.Matches.Find(namespace, matchID)
	if !ok {
		return &MatchError{Kind: agentpb.RequestError_NOT_FOUND, Message: "no match with that id is on this network"}
	}

	switch result, outcome := s.endMatch(ctx, logger, m, match.EndRequested); result {
	case endNotSent:
		return &MatchError{
			Kind:    agentpb.RequestError_UNAVAILABLE,
			Message: "that match's server has no agent connected, so nothing can reach it",
		}
	case endNoAnswer:
		return &MatchError{
			Kind:    agentpb.RequestError_UNAVAILABLE,
			Message: fmt.Sprintf("that match's server did not answer within %s", s.matchOrderWait()),
		}
	case ended, endUnknown:
		return nil
	default:
		return &MatchError{
			Kind: agentpb.RequestError_UNAVAILABLE,
			Message: fmt.Sprintf("that match's server did not end it (%s): %s",
				outcome.GetRefusal(), clip(outcome.GetMessage(), matchOutcomeMaxMessage)),
		}
	}
}

// answerEndMatch ends a match on whichever server runs it, resolved under
// id.Namespace. A server that no longer runs it has done what was asked.
func (s *Server) answerEndMatch(
	ctx context.Context,
	logger logr.Logger,
	id grpcauth.Identity,
	reqID uint64,
	req *agentpb.EndMatchRequest,
) *agentpb.CloudResponse {
	if err := s.EndMatch(ctx, logger, id.Namespace, req.GetMatchId()); err != nil {
		var merr *MatchError
		if errors.As(err, &merr) {
			return refuse(reqID, merr.Kind, merr.Message)
		}
		return refuse(reqID, agentpb.RequestError_UNAVAILABLE, err.Error())
	}
	return &agentpb.CloudResponse{
		Id:     reqID,
		Result: &agentpb.CloudResponse_EndMatch{EndMatch: &agentpb.EndMatchResult{}},
	}
}

type endResult int

const (
	ended endResult = iota
	endUnknown
	endNotSent
	endNoAnswer
	endRefused
)

func (s *Server) endMatch(
	ctx context.Context,
	logger logr.Logger,
	m match.Match,
	reason match.EndReason,
) (endResult, *agentpb.MatchOutcome) {
	s.opts.Matches.Ending(m.ID, reason)
	result, outcome := s.orderEnd(ctx, logger, m, reason)
	// After no answer the server may still act on the order, so its mark stands.
	if result == endNotSent || result == endRefused {
		s.opts.Matches.Unmark(m.ID, reason)
	}
	return result, outcome
}

// orderEnd orders the end of a match already marked for reason and leaves
// taking the mark back to its caller.
func (s *Server) orderEnd(
	ctx context.Context,
	logger logr.Logger,
	m match.Match,
	reason match.EndReason,
) (endResult, *agentpb.MatchOutcome) {
	orderID, answer, forget := s.matchOrders.open(m.PodUID)
	if !s.opts.Servers.Send(m.PodUID, &agentpb.OperatorToServer{
		Message: &agentpb.OperatorToServer_EndMatch{EndMatch: &agentpb.EndMatch{Id: orderID, MatchId: m.ID}},
	}) {
		forget()
		return endNotSent, nil
	}
	outcome, answered := await(ctx, s.matchOrderWait(), answer, forget)
	switch {
	case !answered:
		return endNoAnswer, nil
	case outcome.GetOk(), outcome.GetRefusal() == agentpb.MatchOutcome_UNKNOWN_MATCH:
		result := ended
		if outcome.GetOk() {
			s.opts.Matches.Release(m.ID)
		} else {
			// Its StartMatch may still reach the server on a stream the EndMatch
			// overtook.
			s.opts.Matches.Revoke(m.ID)
			result = endUnknown
		}
		s.matchesChanged(m.Namespace)
		logger.V(1).Info("ended a match", "server", m.Server, "match", m.Name(), "reason", string(reason))
		return result, outcome
	default:
		return endRefused, outcome
	}
}
