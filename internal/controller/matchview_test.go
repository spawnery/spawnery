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

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/openmatches"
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
			name: "a roll that adds a game, before a new server has reported",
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

type fakeOpenMatches map[string]openmatches.Seen

func (f fakeOpenMatches) Seen(_, game string) (openmatches.Seen, bool) {
	s, ok := f[game]
	return s, ok
}

func TestTheGroupListsEachGameWithItsWaitingRounds(t *testing.T) {
	group := matchGroup("ns", "duels", "production", "skyduel", "tower", "maze")
	group.Spec.Matches.Games[1].OpenMatches = ptr.To(int32(3))
	view := fakeOpenMatches{
		"skyduel": {Group: "duels", OpenMatches: 1, Waiting: 1},
		"maze":    {Group: "older", OpenMatches: 1, Waiting: 1},
	}

	got := gameStatuses(group, view)

	want := []spawneryv1alpha1.GameStatus{
		{Name: "skyduel", OpenMatches: 1, Waiting: 1},
		{Name: "tower", OpenMatches: 3, Waiting: 0},
		{Name: "maze", OpenMatches: 1, Waiting: 0},
	}
	if !slices.Equal(got, want) {
		t.Errorf("games = %+v, want %+v: spec order, 0 for an unseen game and for one another group owns", got, want)
	}
	if got := gameStatuses(group, nil); len(got) != 3 || got[0].Waiting != 0 {
		t.Errorf("games = %+v without a view, want the three with 0 waiting", got)
	}
	plain := matchGroup("ns", "plain", "production")
	plain.Spec.Matches = nil
	if got := gameStatuses(plain, view); got != nil {
		t.Errorf("games = %+v for a group without spec.matches, want none", got)
	}
}

func TestMatchesWaitingFollowsTheKeepersShortReason(t *testing.T) {
	group := matchGroup("ns", "duels", "production", "tower", "skyduel")
	for _, tc := range []struct {
		name    string
		view    fakeOpenMatches
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		{
			name: "no game short",
			view: fakeOpenMatches{
				"skyduel": {Group: "duels", OpenMatches: 1, Waiting: 1},
				"tower":   {Group: "duels", OpenMatches: 1},
			},
			status: metav1.ConditionTrue,
			reason: spawneryv1alpha1.ReasonWaitingAsAsked,
		},
		{
			name: "a host that does not open",
			view: fakeOpenMatches{
				"skyduel": {Group: "duels", OpenMatches: 1, Short: openmatches.WhyHostNotOpening},
			},
			status: metav1.ConditionFalse,
			reason: spawneryv1alpha1.ReasonHostNotOpening,
			message: "skyduel has 0 of 1 waiting: a round the operator started was ended before its plugin " +
				"opened it, so the next start waits",
		},
		{
			name: "two short games name the first in spec order and both",
			view: fakeOpenMatches{
				"skyduel": {Group: "duels", OpenMatches: 1, Short: openmatches.WhyNoFreePlace},
				"tower":   {Group: "duels", OpenMatches: 1, Short: openmatches.WhyMaxMatches},
			},
			status: metav1.ConditionFalse,
			reason: spawneryv1alpha1.ReasonMaxMatchesReached,
			message: "skyduel has 0 of 1 waiting: no server has a free match place; " +
				"tower has 0 of 1 waiting: the game is at its maxMatches",
		},
		{
			name: "every try refused, with a keeper that still has the old openMatches",
			view: fakeOpenMatches{
				"tower": {Group: "duels", OpenMatches: 2, Short: openmatches.WhyAllRefused},
			},
			status:  metav1.ConditionFalse,
			reason:  spawneryv1alpha1.ReasonAllRefused,
			message: "tower has 0 of 1 waiting: every server refused the start or did not answer",
		},
		{
			name:   "nothing seen yet",
			view:   fakeOpenMatches{},
			status: metav1.ConditionTrue,
			reason: spawneryv1alpha1.ReasonWaitingAsAsked,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := matchesWaiting(group, tc.view)
			if got == nil {
				t.Fatal("no condition")
			}
			if got.Type != spawneryv1alpha1.ConditionMatchesWaiting || got.Status != tc.status || got.Reason != tc.reason {
				t.Errorf("condition = %s %s %s, want %s %s", got.Type, got.Status, got.Reason, tc.status, tc.reason)
			}
			if tc.message != "" && got.Message != tc.message {
				t.Errorf("message = %q, want %q", got.Message, tc.message)
			}
		})
	}
}

func TestMatchesWaitingIsAbsentWithoutAGameKeptOpen(t *testing.T) {
	view := fakeOpenMatches{"skyduel": {Group: "duels", OpenMatches: 1, Short: openmatches.WhyNoFreePlace}}
	off := matchGroup("ns", "duels", "production", "skyduel")
	off.Spec.Matches.Games[0].OpenMatches = ptr.To(int32(0))
	plain := matchGroup("ns", "duels", "production")
	plain.Spec.Matches = nil
	lost := matchGroup("ns", "newer", "production", "skyduel")

	for name, group := range map[string]*spawneryv1alpha1.ServerGroup{
		"openMatches 0": off, "no spec.matches": plain,
	} {
		if got := matchesWaiting(group, view); got != nil {
			t.Errorf("%s: condition = %+v, want none", name, got)
		}
	}
	if got := matchesWaiting(matchGroup("ns", "duels", "production", "skyduel"), nil); got != nil {
		t.Errorf("without a view: condition = %+v, want none", got)
	}
	if got := matchesWaiting(lost, view); got == nil || got.Status != metav1.ConditionTrue {
		t.Errorf("a game another group owns: condition = %+v, want True: its short reason is not this group's", got)
	}
}

func TestTheReconcilerPublishesTheKeepersViewAndWritesItOnlyOnChange(t *testing.T) {
	f := newFixture(t)
	r := groupReconciler(f)
	group := matchGroup(f.ns, "arena", f.network.Name, "skyduel", "tower")
	if err := f.c.Create(f.ctx, group); err != nil {
		t.Fatal(err)
	}
	get := func() *spawneryv1alpha1.ServerGroup {
		t.Helper()
		got := &spawneryv1alpha1.ServerGroup{}
		if err := f.c.Get(f.ctx, client.ObjectKeyFromObject(group), got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	f.reconcileNamedGroup(t, r, group.Name)
	got := get()
	if want := []spawneryv1alpha1.GameStatus{{Name: "skyduel", OpenMatches: 1}, {Name: "tower", OpenMatches: 1}}; !slices.Equal(got.Status.Games, want) {
		t.Errorf("games without a view = %+v, want %+v", got.Status.Games, want)
	}
	if meta.FindStatusCondition(got.Status.Conditions, spawneryv1alpha1.ConditionMatchesWaiting) != nil {
		t.Error("MatchesWaiting set without a view, want none")
	}

	r.OpenMatches = fakeOpenMatches{
		"skyduel": {Group: "arena", OpenMatches: 1, Waiting: 1},
		"tower":   {Group: "arena", OpenMatches: 1, Short: openmatches.WhyNoFreePlace},
	}
	f.reconcileNamedGroup(t, r, group.Name)
	got = get()
	if want := []spawneryv1alpha1.GameStatus{
		{Name: "skyduel", OpenMatches: 1, Waiting: 1}, {Name: "tower", OpenMatches: 1},
	}; !slices.Equal(got.Status.Games, want) {
		t.Errorf("games = %+v, want %+v", got.Status.Games, want)
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, spawneryv1alpha1.ConditionMatchesWaiting)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != spawneryv1alpha1.ReasonNoFreePlace {
		t.Fatalf("MatchesWaiting = %+v, want False/NoFreePlace", cond)
	}

	f.clock.Advance(time.Minute)
	f.reconcileNamedGroup(t, r, group.Name)
	again := get()
	if again.ResourceVersion != got.ResourceVersion {
		t.Errorf("a pass that saw the same view moved resourceVersion %s to %s", got.ResourceVersion, again.ResourceVersion)
	}

	r.OpenMatches = fakeOpenMatches{"skyduel": {Group: "arena", OpenMatches: 1, Waiting: 1},
		"tower": {Group: "arena", OpenMatches: 1, Waiting: 1}}
	f.reconcileNamedGroup(t, r, group.Name)
	if cond := meta.FindStatusCondition(get().Status.Conditions, spawneryv1alpha1.ConditionMatchesWaiting); cond == nil ||
		cond.Status != metav1.ConditionTrue || cond.Reason != spawneryv1alpha1.ReasonWaitingAsAsked {
		t.Errorf("MatchesWaiting = %+v once the games wait, want True/AsAsked", cond)
	}
}

func TestTheMatchesWaitingReasonsAreTheKeepersShortReasons(t *testing.T) {
	for why, reason := range map[openmatches.Why]string{
		openmatches.WhyNoFreePlace:    spawneryv1alpha1.ReasonNoFreePlace,
		openmatches.WhyMaxMatches:     spawneryv1alpha1.ReasonMaxMatchesReached,
		openmatches.WhyAllRefused:     spawneryv1alpha1.ReasonAllRefused,
		openmatches.WhyHostNotOpening: spawneryv1alpha1.ReasonHostNotOpening,
	} {
		if string(why) != reason {
			t.Errorf("reason %q != Why %q", reason, why)
		}
		if shortReasons[why] == "" {
			t.Errorf("no message for %q", why)
		}
	}
}
