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
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/testenv"
)

const (
	matchOne = "11111111-1111-4111-8111-111111111111"
	matchTwo = "22222222-2222-4222-8222-222222222222"
)

var matchCaller = grpcauth.Identity{
	Namespace: "ns", PodName: "duels-a", PodUID: "pod-a", Group: "duels", Role: agent.RoleServer,
}

func matchHost(name string, perServer int32, games ...string) *spawneryv1alpha1.ServerGroup {
	g := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			Type:    spawneryv1alpha1.ServerGroupEphemeral,
			Matches: &spawneryv1alpha1.MatchesSpec{PerServer: perServer},
		},
	}
	for _, game := range games {
		g.Spec.Matches.Games = append(g.Spec.Matches.Games, spawneryv1alpha1.GameSpec{Name: game, MaxPlayers: 12})
	}
	return g
}

func reportedMatch(id, game string) *agentpb.ReportedMatch {
	return &agentpb.ReportedMatch{
		Id: id, Game: game, Number: 1, State: agentpb.MatchState_OPEN, MaxPlayers: 12,
	}
}

func numberedMatches(n int) []*agentpb.ReportedMatch {
	out := make([]*agentpb.ReportedMatch, n)
	for i := range out {
		out[i] = reportedMatch(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), "skyduel")
	}
	return out
}

// An edit of perServer rolls no pod, so a server may be running more matches
// than the group now allows.
func TestAReportAboveALoweredPerServerIsStillTaken(t *testing.T) {
	for _, n := range []int{3, maxMatchesPerServer} {
		got, err := matchReportFrom(&agentpb.MatchReport{Matches: numberedMatches(n)},
			matchHost("duels", 1, "skyduel"), map[string]string{"skyduel": "duels"})
		if err != nil {
			t.Fatalf("%d matches: %v", n, err)
		}
		if len(got.Matches) != n {
			t.Errorf("%d matches reported, %d taken", n, len(got.Matches))
		}
	}
}

// A kubebuilder marker cannot interpolate a Go constant.
func TestTheReportBoundIsTheCRDsMaximumPerServer(t *testing.T) {
	const rel = "config/crd/bases/spawnery.cloud_servergroups.yaml"
	raw, err := os.ReadFile(testenv.RepoPath(t, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	var node any
	if err := yaml.Unmarshal(raw, &node); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	crd, _ := node.(map[string]any)
	spec, _ := crd["spec"].(map[string]any)
	versions, _ := spec["versions"].([]any)
	if len(versions) == 0 {
		t.Fatalf("%s: no versions", rel)
	}
	node = versions[0]
	for _, key := range []string{"schema", "openAPIV3Schema", "properties", "spec", "properties",
		"matches", "properties", "perServer", "maximum"} {
		m, _ := node.(map[string]any)
		node = m[key]
	}
	if got, _ := node.(float64); got != maxMatchesPerServer {
		t.Errorf("%s: spec.matches.perServer maximum = %v, maxMatchesPerServer = %d",
			rel, node, maxMatchesPerServer)
	}
}

func TestAMalformedMatchReportIsDiscarded(t *testing.T) {
	group := matchHost("duels", 2, "skyduel")
	owned := map[string]string{"skyduel": "duels"}
	tooManyAttributes := map[string]string{}
	for i := range AnnounceMaxAttributes + 1 {
		tooManyAttributes[fmt.Sprintf("key-%d", i)] = "v"
	}

	one := func(change func(*agentpb.ReportedMatch)) *agentpb.MatchReport {
		m := reportedMatch(matchOne, "skyduel")
		change(m)
		return &agentpb.MatchReport{Games: []string{"skyduel"}, Matches: []*agentpb.ReportedMatch{m}}
	}

	for name, c := range map[string]struct {
		report *agentpb.MatchReport
		says   string
	}{
		"more matches than any server may carry": {
			&agentpb.MatchReport{Matches: numberedMatches(maxMatchesPerServer + 1)},
			"257 matches",
		},
		"more than 32 games": {&agentpb.MatchReport{Games: make([]string, 33)}, "games"},
		"an id that is not a UUID": {
			one(func(m *agentpb.ReportedMatch) { m.Id = "match-1" }), "UUID",
		},
		"a number below 1": {
			one(func(m *agentpb.ReportedMatch) { m.Number = 0 }), "number",
		},
		"no state": {
			one(func(m *agentpb.ReportedMatch) { m.State = agentpb.MatchState_STATE_UNSPECIFIED }), "state",
		},
		"an ended match": {
			one(func(m *agentpb.ReportedMatch) { m.State = agentpb.MatchState_ENDED }), "state",
		},
		"a state this operator predates": {
			one(func(m *agentpb.ReportedMatch) { m.State = 99 }), "state",
		},
		"max_players below 1": {
			one(func(m *agentpb.ReportedMatch) { m.MaxPlayers = 0 }), "max_players",
		},
		"too many attributes": {
			one(func(m *agentpb.ReportedMatch) { m.Attributes = tooManyAttributes }), "attributes",
		},
		"an attribute with no name": {
			one(func(m *agentpb.ReportedMatch) { m.Attributes = map[string]string{"": "v"} }), "attribute",
		},
		"an oversized attribute name": {
			one(func(m *agentpb.ReportedMatch) {
				m.Attributes = map[string]string{strings.Repeat("k", AnnounceMaxKeyLength+1): "v"}
			}), "attribute",
		},
		"an oversized attribute value": {
			one(func(m *agentpb.ReportedMatch) {
				m.Attributes = map[string]string{"map": strings.Repeat("v", AnnounceMaxValueLength+1)}
			}), "map",
		},
		"an id twice": {
			&agentpb.MatchReport{Matches: []*agentpb.ReportedMatch{
				reportedMatch(matchOne, "skyduel"), reportedMatch(matchOne, "skyduel"),
			}},
			"twice",
		},
		"a malformed match of a foreign game": {
			one(func(m *agentpb.ReportedMatch) { m.Game, m.Number = "tower", 0 }), "number",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := matchReportFrom(c.report, group, owned)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("err = %v, want one mentioning %q", err, c.says)
			}
			if !reflect.DeepEqual(got, match.Report{}) {
				t.Errorf("report = %+v, want nothing of it", got)
			}
		})
	}
}

func TestAMatchReportIsTranslatedWhole(t *testing.T) {
	rep := &agentpb.MatchReport{
		Games: []string{"skyduel"},
		Matches: []*agentpb.ReportedMatch{
			{Id: matchOne, Game: "skyduel", Number: 3, State: agentpb.MatchState_STARTING, MaxPlayers: 12,
				Attributes: map[string]string{"map": "cliffs"}},
			{Id: matchTwo, Game: "skyduel", Number: 4, State: agentpb.MatchState_RUNNING, MaxPlayers: 8},
		},
	}

	got, err := matchReportFrom(rep, matchHost("duels", 2, "skyduel"), map[string]string{"skyduel": "duels"})
	if err != nil {
		t.Fatalf("matchReportFrom: %v", err)
	}

	want := match.Report{
		Games: []string{"skyduel"},
		Matches: []match.Match{
			{ID: matchOne, Game: "skyduel", Number: 3, State: match.Starting, MaxPlayers: 12,
				Attributes: map[string]string{"map": "cliffs"}},
			{ID: matchTwo, Game: "skyduel", Number: 4, State: match.Running, MaxPlayers: 8},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("report = %+v, want %+v", got, want)
	}
}

func TestAForeignGameIsDroppedFromAReport(t *testing.T) {
	rep := &agentpb.MatchReport{
		Games: []string{"tower", "skyduel", "nowhere"},
		Matches: []*agentpb.ReportedMatch{
			reportedMatch(matchOne, "tower"),
			reportedMatch(matchTwo, "skyduel"),
		},
	}
	owned := map[string]string{"skyduel": "duels", "tower": "towers"}

	got, err := matchReportFrom(rep, matchHost("duels", 4, "skyduel", "tower"), owned)
	if err != nil {
		t.Fatalf("matchReportFrom: %v", err)
	}

	if !reflect.DeepEqual(got.Games, []string{"skyduel"}) {
		t.Errorf("games = %v, want only the one this group owns", got.Games)
	}
	if len(got.Matches) != 1 || got.Matches[0].ID != matchTwo {
		t.Errorf("matches = %+v, want only the skyduel one", got.Matches)
	}
}

func TestAGroupWithoutMatchesReportsNothing(t *testing.T) {
	plain := matchHost("duels", 1, "skyduel")
	plain.Spec.Matches = nil
	persistent := matchHost("duels", 1, "skyduel")
	persistent.Spec.Type = spawneryv1alpha1.ServerGroupPersistent

	rep := &agentpb.MatchReport{
		Games:   []string{"skyduel"},
		Matches: []*agentpb.ReportedMatch{reportedMatch(matchOne, "skyduel")},
	}
	for name, group := range map[string]*spawneryv1alpha1.ServerGroup{
		"no spec.matches": plain, "not ephemeral": persistent,
	} {
		got, err := matchReportFrom(rep, group, map[string]string{"skyduel": "duels"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, match.Report{}) {
			t.Errorf("%s: report = %+v, want an empty one", name, got)
		}
	}
}

type orderRecorder struct {
	recordingFanout
	orders map[string][]*agentpb.OperatorToServer
}

func (r *orderRecorder) Send(podUID string, msg *agentpb.OperatorToServer) bool {
	r.orders[podUID] = append(r.orders[podUID], msg)
	return true
}

func matchFixture(t *testing.T) (*Server, *match.Registry, *orderRecorder) {
	t.Helper()
	s, _, _ := commandFixture(t, matchHost("duels", 4, "skyduel"))
	registry := match.New(func() time.Time { return commandNow })
	orders := &orderRecorder{orders: map[string][]*agentpb.OperatorToServer{}}
	s.opts.Matches = registry
	s.opts.Servers = orders
	s.opts.Agents = agent.New(time.Now, time.Second)
	s.opts.Agents.Connect(matchCaller.PodUID, agent.RoleServer)
	return s, registry, orders
}

func sendReport(s *Server, id grpcauth.Identity, matches ...*agentpb.ReportedMatch) *agentpb.OperatorToServer {
	return s.handle(context.Background(), logr.Discard(), id, &agentpb.ServerMessage{
		Message: &agentpb.ServerMessage_MatchReport{MatchReport: &agentpb.MatchReport{
			Games: []string{"skyduel"}, Matches: matches,
		}},
	}, nil)
}

func TestAMatchReportIsStoredUnderTheCallersPod(t *testing.T) {
	s, registry, orders := matchFixture(t)

	if got := sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel")); got != nil {
		t.Errorf("answer = %v, want none", got)
	}

	held := registry.Matches("ns")
	if len(held) != 1 || held[0].ID != matchOne || held[0].PodUID != "pod-a" || held[0].Server != "duels-a" {
		t.Errorf("matches = %+v, want %s on duels-a, pod-a", held, matchOne)
	}
	if !registry.Hosts("pod-a", "skyduel") {
		t.Error("the pod does not host the game it listed")
	}
	if len(orders.orders) != 0 {
		t.Errorf("orders = %v, want none", orders.orders)
	}
}

func TestARevokedMatchIsOrderedToEnd(t *testing.T) {
	s, registry, orders := matchFixture(t)
	registry.Revoke(matchOne)

	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))

	sent := orders.orders["pod-a"]
	if len(sent) != 1 {
		t.Fatalf("orders = %v, want one EndMatch", sent)
	}
	if end := sent[0].GetEndMatch(); end.GetMatchId() != matchOne || end.GetId() != 0 {
		t.Errorf("order = %v, want EndMatch of %s with id 0", sent[0], matchOne)
	}
	if held := registry.Matches("ns"); len(held) != 0 {
		t.Errorf("matches = %+v, want the revoked one left out", held)
	}
}

func TestADiscardedMatchReportIsCountedAndChangesNothing(t *testing.T) {
	groupless, strayed := matchCaller, matchCaller
	groupless.Group = ""
	strayed.Group = "gone"
	malformed := reportedMatch("nope", "skyduel")

	for name, c := range map[string]struct {
		caller grpcauth.Identity
		match  *agentpb.ReportedMatch
	}{
		"malformed":            {matchCaller, malformed},
		"a pod with no group":  {groupless, reportedMatch(matchTwo, "skyduel")},
		"a group that is gone": {strayed, reportedMatch(matchTwo, "skyduel")},
	} {
		t.Run(name, func(t *testing.T) {
			s, registry, _ := matchFixture(t)
			sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
			rejected := RejectedReports.WithLabelValues(string(agent.RoleServer))
			before := testutil.ToFloat64(rejected)

			if got := sendReport(s, c.caller, c.match); got != nil {
				t.Errorf("answer = %v, want none", got)
			}

			if got := testutil.ToFloat64(rejected) - before; got != 1 {
				t.Errorf("rejected reports rose by %v, want 1", got)
			}
			if held := registry.Matches("ns"); len(held) != 1 || held[0].ID != matchOne {
				t.Errorf("matches = %+v, want the earlier report to stand", held)
			}
		})
	}
}

// The sweep forgets a pod once, so a report arriving on a stream that outlived
// its pod would never be dropped again.
func TestAReportFromAForgottenPodIsNotStored(t *testing.T) {
	s, registry, _ := matchFixture(t)
	s.opts.Agents.Forget(matchCaller.PodUID)

	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))

	if registry.Reported("pod-a") || len(registry.Matches("ns")) != 0 {
		t.Errorf("matches = %+v, want nothing held for a forgotten pod", registry.Matches("ns"))
	}
}

func TestOnlyAChangedMatchPictureIsAnnounced(t *testing.T) {
	s, _, _ := matchFixture(t)
	var changed []string
	s.opts.MatchesChanged = func(namespace string) { changed = append(changed, namespace) }

	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
	if !reflect.DeepEqual(changed, []string{"ns"}) {
		t.Fatalf("announced %v after one report sent twice, want the namespace once", changed)
	}

	running := reportedMatch(matchOne, "skyduel")
	running.State = agentpb.MatchState_RUNNING
	sendReport(s, matchCaller, running)
	sendReport(s, matchCaller, reportedMatch("nope", "skyduel"))
	if len(changed) != 2 {
		t.Errorf("announced %d times, want once more for the new state and not for a discarded report", len(changed))
	}
}

func TestAMatchReportWithoutARegistryIsIgnored(t *testing.T) {
	s, _, _ := matchFixture(t)
	s.opts.Matches = nil

	if got := sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel")); got != nil {
		t.Errorf("answer = %v, want none", got)
	}
}

func TestAReportFollowsTheOwnerOfAGame(t *testing.T) {
	older := matchHost("towers", 4, "skyduel")
	older.CreationTimestamp = metav1.NewTime(commandNow.Add(-time.Hour))
	younger := matchHost("duels", 4, "skyduel")
	younger.CreationTimestamp = metav1.NewTime(commandNow)
	s, _, _ := commandFixture(t, older, younger)
	registry := match.New(time.Now)
	s.opts.Matches = registry
	s.opts.Agents = agent.New(time.Now, time.Second)
	s.opts.Agents.Connect(matchCaller.PodUID, agent.RoleServer)

	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))

	if registry.Hosts("pod-a", "skyduel") || len(registry.Matches("ns")) != 0 {
		t.Errorf("matches = %+v, want nothing from a group that does not own the game", registry.Matches("ns"))
	}
}
