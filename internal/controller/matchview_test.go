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
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/phase"
)

type matchViewFixture struct {
	clock   *testClock
	agents  *agent.Registry
	matches *match.Registry
	group   *spawneryv1alpha1.ServerGroup
}

func newMatchViewFixture() *matchViewFixture {
	clock := &testClock{now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
	agents := agent.New(clock.Now, 5*time.Second)
	agents.MarkServing()
	return &matchViewFixture{
		clock:   clock,
		agents:  agents,
		matches: match.New(clock.Now),
		group:   matchGroup("ns", "duels", "production", "skyduel"),
	}
}

func (f *matchViewFixture) reportMatch(podUID string) {
	f.matches.Report("ns", podUID, "duels-a1", f.group.Name, match.Report{
		Games:   []string{"skyduel"},
		Matches: []match.Match{{ID: "m1", Game: "skyduel", Number: 1, State: match.Open}},
	})
}

func TestReadMatchesIsZeroForAGroupWithoutMatches(t *testing.T) {
	f := newMatchViewFixture()
	f.reportMatch("pod-1")
	ordinary := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerGroupSpec{Type: spawneryv1alpha1.ServerGroupEphemeral},
	}

	if got := readMatches(f.matches, f.agents, ordinary, "pod-1", true, false); got != (matchFacts{}) {
		t.Errorf("readMatches = %+v on a group without spec.matches, want nothing", got)
	}
}

func TestReadMatchesCountsAnUnreportedHostDuringTheGrace(t *testing.T) {
	f := newMatchViewFixture()
	f.clock.Advance(phase.ReconnectGrace - time.Second)

	got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false)
	if !got.Unknown || !got.holds() {
		t.Errorf("readMatches = %+v a second before the reconnect grace ends, want Unknown: the "+
			"empty registry does not say the host has no match", got)
	}
}

func TestReadMatchesForgetsTheGraceOnceItHasPassed(t *testing.T) {
	f := newMatchViewFixture()
	f.clock.Advance(phase.ReconnectGrace)

	if got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false); got.Unknown || got.holds() {
		t.Errorf("readMatches = %+v once the reconnect grace has passed, want no match held", got)
	}
}

func TestANeverReportingHostIsIdleSinceTheGraceEnded(t *testing.T) {
	f := newMatchViewFixture()
	f.clock.Advance(100 * time.Second)

	got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false)
	if got.holds() || got.IdleFor != 100*time.Second-phase.ReconnectGrace {
		t.Errorf("readMatches = %+v for a registered host silent for 100 s, want no match held "+
			"and idle for %v, since the grace ended", got, 100*time.Second-phase.ReconnectGrace)
	}
}

func TestANeverRegisteredServerIsNotUnknown(t *testing.T) {
	f := newMatchViewFixture()
	f.clock.Advance(time.Second)

	if got := readMatches(f.matches, f.agents, f.group, "pod-1", false, false); got.Unknown {
		t.Errorf("readMatches = %+v for a server never registered, want it known to hold "+
			"nothing: no match can have reached it", got)
	}

	f.clock.Advance(100 * time.Second)
	if got := readMatches(f.matches, f.agents, f.group, "pod-1", false, false); got.holds() || got.IdleFor != 0 {
		t.Errorf("readMatches = %+v for a server never registered, 101 s in, want no match "+
			"held and no idle time", got)
	}
}

func TestAGoneMatchHostHoldsNoMatches(t *testing.T) {
	f := newMatchViewFixture()
	f.reportMatch("pod-1")

	if got := readMatches(f.matches, f.agents, f.group, "pod-1", true, true); got != (matchFacts{}) {
		t.Errorf("readMatches = %+v for a gone pod, want nothing: its matches ended with it", got)
	}
}

func TestReadMatchesCarriesTheRegistrysFacts(t *testing.T) {
	f := newMatchViewFixture()
	f.reportMatch("pod-1")
	if got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false); got.Live != 1 || got.IdleFor != 0 {
		t.Errorf("readMatches = %+v with one match on the pod, want Live 1 and no idle time", got)
	}

	f.matches.Report("ns", "pod-1", "duels-a1", f.group.Name, match.Report{Games: []string{"skyduel"}})
	for range match.HeapRefusalLimit {
		f.matches.RefusedForHeap("pod-1")
	}
	f.clock.Advance(time.Minute)
	got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false)
	if got.Live != 0 || got.IdleFor != time.Minute || !got.HeapExhausted {
		t.Errorf("readMatches = %+v a minute after the last match ended and three heap "+
			"refusals, want Live 0, IdleFor 1m, HeapExhausted", got)
	}
}

func TestReadMatchesWithoutAnAgentRegistryKnowsNothingUnknown(t *testing.T) {
	f := newMatchViewFixture()

	if got := readMatches(f.matches, nil, f.group, "pod-1", true, false); got != (matchFacts{}) {
		t.Errorf("readMatches = %+v without an agent registry, want nothing unknown and nothing held", got)
	}

	f.reportMatch("pod-1")
	if got := readMatches(f.matches, nil, f.group, "pod-1", true, false); got.Live != 1 || got.Unknown {
		t.Errorf("readMatches = %+v with one reported match and no agent registry, want Live 1", got)
	}
}

func TestAReconnectedHostIsUnknownForItsFirstReportInterval(t *testing.T) {
	f := newMatchViewFixture()
	f.clock.Advance(phase.ReconnectGrace + time.Minute)
	f.agents.Connect("pod-1", agent.RoleServer)
	if err := f.agents.ReportPlayers("pod-1", 0, 100); err != nil {
		t.Fatalf("ReportPlayers: %v", err)
	}

	f.clock.Advance(5*time.Second - time.Millisecond)
	if got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false); !got.Unknown || !got.holds() {
		t.Errorf("readMatches = %+v inside the first report interval of a new session, past the "+
			"restart grace, want Unknown: the match report has not had its turn", got)
	}
	if got := readMatches(f.matches, f.agents, f.group, "pod-1", false, false); got.Unknown {
		t.Errorf("readMatches = %+v for a server never registered, want it known to hold nothing", got)
	}

	f.clock.Advance(time.Millisecond)
	if got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false); got.Unknown || got.holds() {
		t.Errorf("readMatches = %+v one report interval into the session, want no match held", got)
	}
}

func TestAReconnectedHostIsKnownAtItsMatchReport(t *testing.T) {
	f := newMatchViewFixture()
	f.clock.Advance(phase.ReconnectGrace + time.Minute)
	f.agents.Connect("pod-1", agent.RoleServer)
	f.matches.Report("ns", "pod-1", "duels-a1", f.group.Name, match.Report{Games: []string{"skyduel"}})

	if got := readMatches(f.matches, f.agents, f.group, "pod-1", true, false); got.Unknown || got.holds() {
		t.Errorf("readMatches = %+v after the session's match report listed no match, want none held", got)
	}
}

func TestHostedGamesListsTheGroupsGamesThePodLast(t *testing.T) {
	f := newMatchViewFixture()
	setGames(f.group, "skyduel", "tower")

	if reported, games := hostedGames(f.matches, f.group, "pod-1", false); reported || games != nil {
		t.Errorf("hostedGames = %v, %v before a report, want unreported and none", reported, games)
	}

	f.matches.Report("ns", "pod-1", "duels-a1", f.group.Name, match.Report{Games: []string{"tower", "maze"}})
	if reported, games := hostedGames(f.matches, f.group, "pod-1", false); !reported ||
		!slices.Equal(games, []string{"tower"}) {
		t.Errorf("hostedGames = %v, %v, want reported and [tower]: maze is not the group's", reported, games)
	}
	if reported, games := hostedGames(f.matches, f.group, "pod-1", true); reported || games != nil {
		t.Errorf("hostedGames = %v, %v for a gone pod, want unreported and none", reported, games)
	}

	plain := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerGroupSpec{Type: spawneryv1alpha1.ServerGroupEphemeral},
	}
	if reported, games := hostedGames(f.matches, plain, "pod-1", false); reported || games != nil {
		t.Errorf("hostedGames = %v, %v for a group without spec.matches, want unreported and none", reported, games)
	}
}

func TestGamesHosted(t *testing.T) {
	host := func(name string, games ...string) ServerView {
		return ServerView{Name: name, Phase: phase.Ready, Registered: true, MatchHost: true,
			MatchesReported: true, HostedGames: games}
	}
	stale := func(v ServerView) ServerView { v.PodHash = "old"; return v }
	current := func(v ServerView) ServerView { v.PodHash = "current"; return v }
	group := matchGroup("ns", "duels", "production", "skyduel", "tower", "maze")
	for _, tc := range []struct {
		name    string
		views   []ServerView
		lost    []string
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		{
			name:   "a roll that adds a game, before a new server has reported",
			views: []ServerView{
				stale(host("a", "skyduel", "tower")),
				current(ServerView{Name: "b", Phase: phase.Ready, Registered: true, MatchHost: true}),
				current(starting("c")),
			},
			status: metav1.ConditionUnknown,
			reason: spawneryv1alpha1.ReasonAwaitingReports,
		},
		{
			name:    "a roll that adds a game, judged on the new servers",
			views:   []ServerView{stale(host("a", "skyduel", "tower")), current(host("b", "skyduel", "maze"))},
			status:  metav1.ConditionFalse,
			reason:  spawneryv1alpha1.ReasonNoHost,
			message: "no Ready, registered server of this group hosts tower; a server hosts a game once a plugin on it calls hostGame",
		},
		{
			name:   "a game lost to an older group",
			views:  []ServerView{host("a", "skyduel", "maze")},
			lost:   []string{"tower"},
			status: metav1.ConditionTrue,
			reason: spawneryv1alpha1.ReasonHosted,
		},
		{
			name:    "a lost game beside one nobody hosts",
			views:   []ServerView{host("a", "skyduel")},
			lost:    []string{"tower"},
			status:  metav1.ConditionFalse,
			reason:  spawneryv1alpha1.ReasonNoHost,
			message: "no Ready, registered server of this group hosts maze; a server hosts a game once a plugin on it calls hostGame",
		},
		{
			name:    "nobody hosts tower or maze",
			views:   []ServerView{host("a", "skyduel"), host("b", "skyduel")},
			status:  metav1.ConditionFalse,
			reason:  spawneryv1alpha1.ReasonNoHost,
			message: "no Ready, registered server of this group hosts maze, tower; a server hosts a game once a plugin on it calls hostGame",
		},
		{
			name:   "each game has a host",
			views:  []ServerView{host("a", "skyduel"), host("b", "tower", "maze")},
			status: metav1.ConditionTrue,
			reason: spawneryv1alpha1.ReasonHosted,
		},
		{
			name: "only reported, Ready, registered servers count",
			views: []ServerView{
				host("a", "skyduel", "tower"),
				{Name: "b", Phase: phase.Ready, Registered: true, MatchHost: true},
				func() ServerView { v := host("c", "maze"); v.Phase = phase.Starting; return v }(),
				func() ServerView { v := host("d", "maze"); v.Registered = false; return v }(),
			},
			status:  metav1.ConditionFalse,
			reason:  spawneryv1alpha1.ReasonNoHost,
			message: "no Ready, registered server of this group hosts maze; a server hosts a game once a plugin on it calls hostGame",
		},
		{
			name: "no report yet",
			views: []ServerView{
				{Name: "a", Phase: phase.Ready, Registered: true, MatchHost: true},
				func() ServerView { v := host("b", "skyduel"); v.Phase = phase.Starting; return v }(),
			},
			status: metav1.ConditionUnknown,
			reason: spawneryv1alpha1.ReasonAwaitingReports,
		},
		{
			name:   "no server at all",
			status: metav1.ConditionUnknown,
			reason: spawneryv1alpha1.ReasonAwaitingReports,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := gamesHosted(group, tc.views, "current", tc.lost)
			if got == nil {
				t.Fatal("gamesHosted = nil for a group with spec.matches, want a condition")
			}
			if got.Type != spawneryv1alpha1.ConditionGamesHosted || got.Status != tc.status || got.Reason != tc.reason {
				t.Errorf("condition = %+v, want %s %s/%s", got, spawneryv1alpha1.ConditionGamesHosted, tc.status, tc.reason)
			}
			if tc.message != "" && got.Message != tc.message {
				t.Errorf("message = %q, want %q", got.Message, tc.message)
			}
		})
	}

	plain := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerGroupSpec{Type: spawneryv1alpha1.ServerGroupEphemeral},
	}
	if got := gamesHosted(plain, []ServerView{host("a")}, "", nil); got != nil {
		t.Errorf("gamesHosted = %+v for a group without spec.matches, want no condition", got)
	}
}

func TestReadMatchesWithoutARegistryIsZero(t *testing.T) {
	f := newMatchViewFixture()

	if got := readMatches(nil, f.agents, f.group, "pod-1", true, false); got != (matchFacts{}) {
		t.Errorf("readMatches = %+v without a registry, want nothing", got)
	}
}
