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

package controller

import (
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/phase"
)

type matchFacts struct {
	Live int32
	// Unended counts the live matches without a retirement end standing.
	Unended       int32
	Unknown       bool
	IdleFor       time.Duration
	HeapExhausted bool
}

func (f matchFacts) holds() bool {
	return f.Live > 0 || f.Unknown
}

func readMatches(
	matches *match.Registry,
	agents *agent.Registry,
	group *spawneryv1alpha1.ServerGroup,
	podUID string,
	wasRegistered, gone bool,
) matchFacts {
	if !group.HostsMatches() || matches == nil || podUID == "" || gone {
		return matchFacts{}
	}
	var serving time.Duration
	inGrace, newSession := false, false
	if agents != nil {
		serving = agents.ServingFor()
		// The restart gate of agentserver's awaitingReports; the two must agree.
		inGrace = serving < phase.ReconnectGrace
		// The match report follows the player report as a message of its own.
		newSession = agents.InFirstReportInterval(podUID)
	}
	f := matchFacts{
		Live:          int32(matches.OnPod(podUID)),
		Unknown:       wasRegistered && !matches.Reported(podUID) && (inGrace || newSession),
		HeapExhausted: matches.HeapExhausted(podUID),
	}
	f.Unended = f.Live - int32(len(matches.Marked(podUID, match.EndRetired)))
	if f.holds() {
		return f
	}
	if idle, ok := matches.IdleFor(podUID); ok {
		f.IdleFor = idle
	} else if wasRegistered && agents != nil && !inGrace {
		// Never reported: known matchless only since the grace ended.
		f.IdleFor = serving - phase.ReconnectGrace
	}
	return f
}

// hostedGames says whether the pod has reported, and which of the group's games
// its last report listed, in the order of spec.matches.games.
func hostedGames(
	matches *match.Registry,
	group *spawneryv1alpha1.ServerGroup,
	podUID string,
	gone bool,
) (bool, []string) {
	if !group.HostsMatches() || matches == nil || podUID == "" || gone || !matches.Reported(podUID) {
		return false, nil
	}
	var games []string
	for _, g := range group.Spec.Matches.Games {
		if matches.Hosts(podUID, g.Name) {
			games = append(games, g.Name)
		}
	}
	return true, games
}

// gamesHosted is the group's GamesHosted condition, nil for a group without
// spec.matches. Only Ready, registered, reported servers of podHash count: an
// outdated one cannot host a game added since. GameConflict reports the lost
// games.
func gamesHosted(
	group *spawneryv1alpha1.ServerGroup,
	views []ServerView,
	podHash string,
	lost []string,
) *metav1.Condition {
	if !group.HostsMatches() {
		return nil
	}
	hosted := make(map[string]bool)
	for _, game := range lost {
		hosted[game] = true
	}
	reported := false
	for _, v := range views {
		if v.Phase != phase.Ready || !v.Registered || !v.MatchesReported || staleSpec(v, podHash) {
			continue
		}
		reported = true
		for _, game := range v.HostedGames {
			hosted[game] = true
		}
	}
	if !reported {
		return &metav1.Condition{
			Type:    spawneryv1alpha1.ConditionGamesHosted,
			Status:  metav1.ConditionUnknown,
			Reason:  spawneryv1alpha1.ReasonAwaitingReports,
			Message: "no Ready, registered server of this group has reported its games yet",
		}
	}
	var missing []string
	for _, g := range group.Spec.Matches.Games {
		if !hosted[g.Name] {
			missing = append(missing, g.Name)
		}
	}
	if len(missing) == 0 {
		return &metav1.Condition{
			Type:    spawneryv1alpha1.ConditionGamesHosted,
			Status:  metav1.ConditionTrue,
			Reason:  spawneryv1alpha1.ReasonHosted,
			Message: "a Ready, registered server of this group hosts each of its games",
		}
	}
	slices.Sort(missing)
	return &metav1.Condition{
		Type:   spawneryv1alpha1.ConditionGamesHosted,
		Status: metav1.ConditionFalse,
		Reason: spawneryv1alpha1.ReasonNoHost,
		Message: fmt.Sprintf("no Ready, registered server of this group hosts %s; "+
			"a server hosts a game once a plugin on it calls hostGame", strings.Join(missing, ", ")),
	}
}

// reportGamesHosted sets GamesHosted and warns once as it turns False.
func (r *ServerGroupReconciler) reportGamesHosted(
	group *spawneryv1alpha1.ServerGroup,
	views []ServerView,
	podHash string,
	lost []string,
) {
	condition := gamesHosted(group, views, podHash, lost)
	if condition == nil {
		meta.RemoveStatusCondition(&group.Status.Conditions, spawneryv1alpha1.ConditionGamesHosted)
		return
	}
	was := meta.FindStatusCondition(group.Status.Conditions, spawneryv1alpha1.ConditionGamesHosted)
	wasFalse := was != nil && was.Status == metav1.ConditionFalse
	meta.SetStatusCondition(&group.Status.Conditions, *condition)
	if condition.Status == metav1.ConditionFalse && !wasFalse {
		r.Recorder.Eventf(group, nil, corev1.EventTypeWarning, "GamesNotHosted", actionSyncStatus, "%s",
			eventNote("%s", condition.Message))
	}
}
