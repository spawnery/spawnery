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
	"regexp"
	"slices"
	"strings"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
)

const (
	// matchReportMaxGames bounds what one pod makes the registry hold, far above
	// the games a group would list.
	matchReportMaxGames = 32

	// maxMatchesPerServer is the most spec.matches.perServer can be set to. A
	// report is not held to the group's current value: an edit rolls no pod, and
	// a server above a lowered one still has to be heard.
	maxMatchesPerServer = 256

	// matchMaxAttributeBytes bounds the attribute names and values of one match.
	// maxMatchesPerServer matches at 1 KiB each are 256 KiB, a quarter of
	// MaxMessageBytes, so a report built only from starts the operator accepted
	// always fits.
	matchMaxAttributeBytes = 1 << 10

	// MaxSeatsPerServer bounds the players of all matches in one report. A UUID
	// string is 38 bytes on the wire, so 4096 are 152 KiB; with the 256 KiB of
	// attributes above that is 408 KiB, under half of MaxMessageBytes, which
	// leaves the rest of a report ample room.
	MaxSeatsPerServer = 4096
)

// Lower case only: that is how the operator mints a match id, and the registry
// compares ids as strings.
var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var reportedStates = map[agentpb.MatchState_State]match.State{
	agentpb.MatchState_STARTING: match.Starting,
	agentpb.MatchState_OPEN:     match.Open,
	agentpb.MatchState_RUNNING:  match.Running,
}

// recordMatchReport runs on the session loop, so it reads the cache and writes
// nothing to the cluster.
func (s *Server) recordMatchReport(
	ctx context.Context,
	logger logr.Logger,
	id grpcauth.Identity,
	rep *agentpb.MatchReport,
) {
	if s.opts.Matches == nil {
		return
	}
	report, foreign, err := s.admitMatchReport(ctx, id, rep)
	if err != nil {
		RejectedReports.WithLabelValues(string(agent.RoleServer)).Inc()
		logger.V(1).Info("discarded a match report", "reason", err.Error())
		return
	}
	toEnd, heldElsewhere, changed := s.opts.Matches.Report(id.Namespace, id.PodUID, id.PodName, id.Group, report)
	s.seats.reported(id.PodUID)
	listed := slices.Clone(foreign)
	for _, m := range report.Matches {
		listed = append(listed, m.ID)
	}
	// The sweep forgets the agent before its matches, so a sweep that ran since
	// admitMatchReport looked shows here. toEnd is empty when the sweep came
	// after the store, so every listed match is ended, not only toEnd. Later
	// reports of a forgotten pod are refused, so the ends maxEndsInFlight holds
	// back here are never ordered: the pod is gone.
	if !s.opts.Agents.Lookup(id.PodUID).Known {
		s.opts.Matches.Forget(id.PodUID)
		s.orderEnds(id.PodUID, listed)
		return
	}
	for matchID, holder := range heldElsewhere {
		logger.V(1).Info("left out a reported match another pod holds", "match", matchID, "holder", holder)
	}
	s.ends.settle(id.PodUID, listed)
	retired := slices.DeleteFunc(s.opts.Matches.Marked(id.PodUID, match.EndRetired), func(matchID string) bool {
		return !slices.Contains(listed, matchID)
	})
	sent, _ := s.orderEnds(id.PodUID, slices.Concat(foreign, toEnd, retired))
	for _, matchID := range sent {
		if slices.Contains(retired, matchID) {
			logger.Info("ended a match", "server", id.PodName, "match", matchID, "reason", "retired")
		}
	}
	if changed {
		s.matchesChanged(id.Namespace)
	}
}

func (s *Server) admitMatchReport(
	ctx context.Context,
	id grpcauth.Identity,
	rep *agentpb.MatchReport,
) (match.Report, []string, error) {
	var groups spawneryv1alpha1.ServerGroupList
	if err := s.opts.State.Reader.List(ctx, &groups, client.InNamespace(id.Namespace)); err != nil {
		return match.Report{}, nil, fmt.Errorf("list server groups: %w", err)
	}
	var group *spawneryv1alpha1.ServerGroup
	if own := slices.IndexFunc(groups.Items, func(g spawneryv1alpha1.ServerGroup) bool {
		return g.Name == id.Group
	}); own >= 0 {
		group = &groups.Items[own]
	}
	report, foreign, err := matchReportFrom(rep, group, match.Owners(groups.Items))
	if err != nil {
		return match.Report{}, nil, err
	}
	// A server keeps the max_players its StartMatch named, so a held match
	// never grows; after a restart the first report sets the number held.
	for _, m := range report.Matches {
		if held, ok := s.opts.Matches.Find(id.Namespace, m.ID); ok && held.PodUID == id.PodUID &&
			m.MaxPlayers > held.MaxPlayers {
			return match.Report{}, nil, fmt.Errorf("match %s reports max_players %d, it was given %d",
				m.ID, m.MaxPlayers, held.MaxPlayers)
		}
	}
	// The orphan sweep forgets a pod once. A report taken from a stream that
	// outlived its pod would stay in the registry for good.
	if !s.opts.Agents.Lookup(id.PodUID).Connected {
		return match.Report{}, nil, errors.New("no live stream for this pod")
	}
	return report, foreign, nil
}

// A start and a report share this check, so what the operator places it can
// also hear back.
func matchAttributesRefusal(attributes map[string]string) (string, bool) {
	if message, ok := attributesRefusal("match", attributes); !ok {
		return message, false
	}
	total := 0
	for key, value := range attributes {
		total += len(key) + len(value)
	}
	if total > matchMaxAttributeBytes {
		return fmt.Sprintf("that match's attributes are %d bytes of names and values, "+
			"and the operator carries at most %d per match", total, matchMaxAttributeBytes), false
	}
	return "", true
}

// matchReportFrom checks a report against the sender's group, nil if it has
// none. A malformed one is an error as a whole. A game the group does not own
// is left out, and the ids of its matches are returned in foreign.
func matchReportFrom(
	rep *agentpb.MatchReport,
	group *spawneryv1alpha1.ServerGroup,
	owned map[string]string,
) (report match.Report, foreign []string, err error) {
	if n := len(rep.GetMatches()); n > maxMatchesPerServer {
		return match.Report{}, nil, fmt.Errorf("%d matches, a server carries at most %d", n, maxMatchesPerServer)
	}
	if n := len(rep.GetGames()); n > matchReportMaxGames {
		return match.Report{}, nil, fmt.Errorf("%d games, the operator takes at most %d", n, matchReportMaxGames)
	}
	seats := 0
	for _, m := range rep.GetMatches() {
		seats += len(m.GetPlayers()) + len(m.GetBeyondSeats())
	}
	if seats > MaxSeatsPerServer {
		return match.Report{}, nil, fmt.Errorf("%d seats, a server reports at most %d", seats, MaxSeatsPerServer)
	}
	owns := func(game string) bool {
		return group != nil && group.HostsMatches() && owned[game] == group.Name
	}

	var out match.Report
	for _, game := range rep.GetGames() {
		if owns(game) {
			out.Games = append(out.Games, game)
		}
	}
	seen := make(map[string]bool, len(rep.GetMatches()))
	seated := make(map[string]bool, seats)
	for _, m := range rep.GetMatches() {
		state, live := reportedStates[m.GetState()]
		switch {
		case !canonicalUUID.MatchString(m.GetId()):
			return match.Report{}, nil, errors.New("a match id is not a UUID")
		case seen[m.GetId()]:
			return match.Report{}, nil, fmt.Errorf("match %s is listed twice", m.GetId())
		case m.GetNumber() < 1:
			return match.Report{}, nil, fmt.Errorf("match %s has number %d", m.GetId(), m.GetNumber())
		case !live:
			return match.Report{}, nil, fmt.Errorf("match %s is in state %s", m.GetId(), m.GetState())
		case m.GetMaxPlayers() < 1:
			return match.Report{}, nil, fmt.Errorf("match %s has max_players %d", m.GetId(), m.GetMaxPlayers())
		case len(m.GetPlayers()) > int(m.GetMaxPlayers()):
			return match.Report{}, nil, fmt.Errorf("match %s lists %d players for max_players %d",
				m.GetId(), len(m.GetPlayers()), m.GetMaxPlayers())
		}
		if message, ok := matchAttributesRefusal(m.GetAttributes()); !ok {
			return match.Report{}, nil, errors.New(message)
		}
		players, err := seatedPlayers(m, m.GetPlayers(), seated)
		if err != nil {
			return match.Report{}, nil, err
		}
		beyond, err := seatedPlayers(m, m.GetBeyondSeats(), seated)
		if err != nil {
			return match.Report{}, nil, err
		}
		slices.Sort(beyond)
		seen[m.GetId()] = true

		if !owns(m.GetGame()) {
			foreign = append(foreign, m.GetId())
			continue
		}
		out.Matches = append(out.Matches, match.Match{
			ID:         m.GetId(),
			Game:       m.GetGame(),
			Number:     m.GetNumber(),
			State:      state,
			Attributes: m.GetAttributes(),
			MaxPlayers: m.GetMaxPlayers(),
			Players:    players,
			Beyond:     beyond,
		})
	}
	return out, foreign, nil
}

func seatedPlayers(m *agentpb.ReportedMatch, players []string, seated map[string]bool) ([]string, error) {
	var out []string
	for _, player := range players {
		id := strings.ToLower(player)
		switch {
		case !canonicalUUID.MatchString(id):
			return nil, fmt.Errorf("match %s lists a player that is not a UUID", m.GetId())
		case seated[id]:
			return nil, fmt.Errorf("match %s lists a player twice or one seated in another match", m.GetId())
		}
		seated[id] = true
		out = append(out, id)
	}
	return out, nil
}
