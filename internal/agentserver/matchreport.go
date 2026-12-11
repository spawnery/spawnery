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
)

// Lower case only: that is how the operator mints a match id, and the registry
// compares ids as strings.
var matchID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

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
	report, err := s.admitMatchReport(ctx, id, rep)
	if err != nil {
		RejectedReports.WithLabelValues(string(agent.RoleServer)).Inc()
		logger.V(1).Info("discarded a match report", "reason", err.Error())
		return
	}
	toEnd, changed := s.opts.Matches.Report(id.Namespace, id.PodUID, id.PodName, report)
	// The sweep forgets the agent before its matches, so a sweep that ran since
	// admitMatchReport looked shows here.
	if !s.opts.Agents.Lookup(id.PodUID).Known {
		s.opts.Matches.Forget(id.PodUID)
		return
	}
	for _, ended := range toEnd {
		s.opts.Servers.Send(id.PodUID, &agentpb.OperatorToServer{
			Message: &agentpb.OperatorToServer_EndMatch{EndMatch: &agentpb.EndMatch{MatchId: ended}},
		})
	}
	if changed && s.opts.MatchesChanged != nil {
		s.opts.MatchesChanged(id.Namespace)
	}
}

func (s *Server) admitMatchReport(
	ctx context.Context,
	id grpcauth.Identity,
	rep *agentpb.MatchReport,
) (match.Report, error) {
	var groups spawneryv1alpha1.ServerGroupList
	if err := s.opts.State.Reader.List(ctx, &groups, client.InNamespace(id.Namespace)); err != nil {
		return match.Report{}, fmt.Errorf("list server groups: %w", err)
	}
	own := slices.IndexFunc(groups.Items, func(g spawneryv1alpha1.ServerGroup) bool { return g.Name == id.Group })
	if own < 0 {
		return match.Report{}, fmt.Errorf("no server group %q", id.Group)
	}
	report, err := matchReportFrom(rep, &groups.Items[own], match.Owners(groups.Items))
	if err != nil {
		return match.Report{}, err
	}
	// The orphan sweep forgets a pod once. A report taken from a stream that
	// outlived its pod would stay in the registry for good.
	if !s.opts.Agents.Lookup(id.PodUID).Connected {
		return match.Report{}, errors.New("no live stream for this pod")
	}
	return report, nil
}

// matchReportFrom checks a report against the sender's group. A malformed one
// is an error as a whole; a game the group does not own, and its matches, are
// left out.
func matchReportFrom(
	rep *agentpb.MatchReport,
	group *spawneryv1alpha1.ServerGroup,
	owned map[string]string,
) (match.Report, error) {
	if !group.HostsMatches() {
		return match.Report{}, nil
	}
	if n := len(rep.GetMatches()); n > maxMatchesPerServer {
		return match.Report{}, fmt.Errorf("%d matches, a server carries at most %d", n, maxMatchesPerServer)
	}
	if n := len(rep.GetGames()); n > matchReportMaxGames {
		return match.Report{}, fmt.Errorf("%d games, the operator takes at most %d", n, matchReportMaxGames)
	}

	var out match.Report
	for _, game := range rep.GetGames() {
		if owned[game] == group.Name {
			out.Games = append(out.Games, game)
		}
	}
	seen := make(map[string]bool, len(rep.GetMatches()))
	for _, m := range rep.GetMatches() {
		state, live := reportedStates[m.GetState()]
		switch {
		case !matchID.MatchString(m.GetId()):
			return match.Report{}, errors.New("a match id is not a UUID")
		case seen[m.GetId()]:
			return match.Report{}, fmt.Errorf("match %s is listed twice", m.GetId())
		case m.GetNumber() < 1:
			return match.Report{}, fmt.Errorf("match %s has number %d", m.GetId(), m.GetNumber())
		case !live:
			return match.Report{}, fmt.Errorf("match %s is in state %s", m.GetId(), m.GetState())
		case m.GetMaxPlayers() < 1:
			return match.Report{}, fmt.Errorf("match %s has max_players %d", m.GetId(), m.GetMaxPlayers())
		}
		if message, ok := attributesRefusal("match", m.GetAttributes()); !ok {
			return match.Report{}, errors.New(message)
		}
		seen[m.GetId()] = true

		if owned[m.GetGame()] != group.Name {
			continue
		}
		out.Matches = append(out.Matches, match.Match{
			ID:         m.GetId(),
			Game:       m.GetGame(),
			Number:     m.GetNumber(),
			State:      state,
			Attributes: m.GetAttributes(),
			MaxPlayers: m.GetMaxPlayers(),
		})
	}
	return out, nil
}
