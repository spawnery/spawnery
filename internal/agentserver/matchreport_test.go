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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/openmatches"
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
		got, _, err := matchReportFrom(&agentpb.MatchReport{Matches: numberedMatches(n)},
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
		"one match with a byte of attributes too many": {
			&agentpb.MatchReport{Matches: append(numberedMatches(1), &agentpb.ReportedMatch{
				Id: matchTwo, Game: "skyduel", Number: 2, State: agentpb.MatchState_OPEN, MaxPlayers: 12,
				Attributes: attributesOfBytes(matchMaxAttributeBytes + 1),
			})},
			"1025 bytes",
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
		"a player that is not a UUID": {
			one(func(m *agentpb.ReportedMatch) { m.Players = []string{"steve"} }), "player that is not a UUID",
		},
		"more players than the match seats": {
			one(func(m *agentpb.ReportedMatch) { m.MaxPlayers, m.Players = 1, playerIDs(2) }),
			"2 players for max_players 1",
		},
		"a player twice in one match": {
			one(func(m *agentpb.ReportedMatch) { m.Players = []string{playerOne, playerOne} }), "player twice",
		},
		"a player in two matches": {
			&agentpb.MatchReport{Matches: []*agentpb.ReportedMatch{
				seatedMatch(matchOne, "skyduel", playerOne),
				seatedMatch(matchTwo, "skyduel", strings.ToUpper(playerOne)),
			}},
			"player twice",
		},
		"more seats than a server may report": {
			&agentpb.MatchReport{Matches: []*agentpb.ReportedMatch{
				seatedMatch(matchOne, "skyduel", playerIDs(MaxSeatsPerServer)...),
				seatedMatch(matchTwo, "skyduel", playerOne),
			}},
			"4097 seats",
		},
		"a malformed seat of a foreign game": {
			one(func(m *agentpb.ReportedMatch) { m.Game, m.Players = "tower", []string{"steve"} }),
			"player that is not a UUID",
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, foreign, err := matchReportFrom(c.report, group, owned)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("err = %v, want one mentioning %q", err, c.says)
			}
			if !reflect.DeepEqual(got, match.Report{}) || foreign != nil {
				t.Errorf("report = %+v, foreign = %v, want nothing of it", got, foreign)
			}
		})
	}
}

// Keys of the longest length and values of at most the longest, n bytes in all;
// what is left over after whole pairs must be 0 or hold a key.
func attributesOfBytes(n int) map[string]string {
	out := map[string]string{}
	for i := 0; n > 0; i++ {
		key := fmt.Sprintf("%0*d", AnnounceMaxKeyLength, i)
		value := strings.Repeat("v", min(n-len(key), AnnounceMaxValueLength))
		out[key] = value
		n -= len(key) + len(value)
	}
	return out
}

const playerOne = "abcdef00-0000-4000-8000-00000000000a"

func playerIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
	}
	return out
}

func seatedMatch(id, game string, players ...string) *agentpb.ReportedMatch {
	m := reportedMatch(id, game)
	m.MaxPlayers, m.Players = MaxSeatsPerServer, players
	return m
}

// Every match here is one a start would have been accepted with, so the
// operator may well have placed all of them on one server.
func TestAServerFullOfTheLargestAcceptedMatchesIsHeard(t *testing.T) {
	matches := numberedMatches(maxMatchesPerServer)
	players := playerIDs(MaxSeatsPerServer)
	perMatch := MaxSeatsPerServer / maxMatchesPerServer
	for i, m := range matches {
		m.Attributes = attributesOfBytes(matchMaxAttributeBytes)
		m.MaxPlayers, m.Players = int32(perMatch), players[i*perMatch:(i+1)*perMatch]
	}
	rep := &agentpb.MatchReport{Games: []string{"skyduel"}, Matches: matches}

	got, _, err := matchReportFrom(rep, matchHost("duels", maxMatchesPerServer, "skyduel"),
		map[string]string{"skyduel": "duels"})
	if err != nil {
		t.Fatalf("matchReportFrom: %v", err)
	}
	if len(got.Matches) != maxMatchesPerServer {
		t.Errorf("%d matches reported, %d taken", maxMatchesPerServer, len(got.Matches))
	}
	if size := proto.Size(rep); size > MaxMessageBytes {
		t.Errorf("the report is %d bytes on the wire, the operator takes %d", size, MaxMessageBytes)
	}
}

func TestAReportsPlayersReachThePicture(t *testing.T) {
	s, _, registry, _ := matchFixtureWith(t,
		matchHost("duels", 4, "skyduel"), readyServer("duels-a", "duels", "pod-a"))
	s.opts.State.Agents = s.opts.Agents
	s.opts.State.Matches = registry
	later := "ffffff00-0000-4000-8000-00000000000f"

	sendReport(s, matchCaller, seatedMatch(matchOne, "skyduel", later, strings.ToUpper(playerOne)))

	for _, audience := range []netstate.Audience{netstate.ForProxies, netstate.ForServers} {
		state, err := s.opts.State.Build(context.Background(), "ns", audience)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		matches := state.GetMatches()
		if len(matches) != 1 {
			t.Fatalf("audience %d: matches = %v, want the reported one", audience, matches)
		}
		if got := matches[0].GetPlayers(); !reflect.DeepEqual(got, []string{playerOne, later}) {
			t.Errorf("audience %d: players = %v, want them in lower case and sorted", audience, got)
		}
	}
}

const (
	playerTwo   = "abcdef00-0000-4000-8000-00000000000b"
	playerThree = "abcdef00-0000-4000-8000-00000000000c"
)

func beyondReport(m *agentpb.ReportedMatch, maxPlayers int32, players, beyond []string) *agentpb.MatchReport {
	m.MaxPlayers, m.Players, m.BeyondSeats = maxPlayers, players, beyond
	return &agentpb.MatchReport{Games: []string{"skyduel"}, Matches: []*agentpb.ReportedMatch{m}}
}

func TestAReportCarriesBeyondSeatsApartFromPlayers(t *testing.T) {
	rep := beyondReport(reportedMatch(matchOne, "skyduel"), 2,
		[]string{playerOne}, []string{strings.ToUpper(playerThree), playerTwo})

	got, _, err := matchReportFrom(rep, matchHost("duels", 2, "skyduel"), map[string]string{"skyduel": "duels"})
	if err != nil {
		t.Fatalf("matchReportFrom: %v", err)
	}
	if len(got.Matches) != 1 {
		t.Fatalf("matches = %+v, want the reported one", got.Matches)
	}
	if m := got.Matches[0]; !slices.Equal(m.Players, []string{playerOne}) ||
		!slices.Equal(m.Beyond, []string{playerTwo, playerThree}) {
		t.Errorf("players = %v, beyond = %v, want the seat apart from the other two in lower case and sorted",
			m.Players, m.Beyond)
	}
}

func TestBeyondSeatsDoNotCountAgainstMaxPlayers(t *testing.T) {
	rep := beyondReport(reportedMatch(matchOne, "skyduel"), 1,
		[]string{playerOne}, []string{playerTwo, playerThree})

	if _, _, err := matchReportFrom(rep, matchHost("duels", 2, "skyduel"),
		map[string]string{"skyduel": "duels"}); err != nil {
		t.Fatalf("a match with one seat and two places beyond it was refused: %v", err)
	}
}

func TestAPlayerBeyondTheSeatsAndSeatedIsRefused(t *testing.T) {
	group := matchHost("duels", 2, "skyduel")
	owned := map[string]string{"skyduel": "duels"}
	for name, rep := range map[string]*agentpb.MatchReport{
		"in the seats of another match": {Matches: []*agentpb.ReportedMatch{
			seatedMatch(matchOne, "skyduel", playerThree),
			beyondReport(reportedMatch(matchTwo, "skyduel"), 4, nil, []string{playerThree}).Matches[0],
		}},
		"in the seats of the same match": beyondReport(reportedMatch(matchOne, "skyduel"), 4,
			[]string{playerThree}, []string{playerThree}),
		"beyond the seats of two matches": {Matches: []*agentpb.ReportedMatch{
			beyondReport(reportedMatch(matchOne, "skyduel"), 4, nil, []string{playerThree}).Matches[0],
			beyondReport(reportedMatch(matchTwo, "skyduel"), 4, nil, []string{playerThree}).Matches[0],
		}},
		"twice beyond the seats of one match": beyondReport(reportedMatch(matchOne, "skyduel"), 4,
			nil, []string{playerThree, playerThree}),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := matchReportFrom(rep, group, owned)
			if err == nil || !strings.Contains(err.Error(), "twice or one seated in another match") {
				t.Fatalf("err = %v, want one naming a player twice", err)
			}
		})
	}
}

func TestBeyondSeatsCountTowardTheServerCap(t *testing.T) {
	players := playerIDs(MaxSeatsPerServer + 1)
	rep := beyondReport(reportedMatch(matchOne, "skyduel"), MaxSeatsPerServer,
		players[:MaxSeatsPerServer], players[MaxSeatsPerServer:])

	_, _, err := matchReportFrom(rep, matchHost("duels", 2, "skyduel"), map[string]string{"skyduel": "duels"})
	if err == nil || !strings.Contains(err.Error(), "4097 seats") {
		t.Fatalf("err = %v, want one naming 4097 seats", err)
	}
}

func TestABeyondSeatThatIsNotAUUIDIsRefused(t *testing.T) {
	rep := beyondReport(reportedMatch(matchOne, "skyduel"), 2, nil, []string{"steve"})

	_, _, err := matchReportFrom(rep, matchHost("duels", 2, "skyduel"), map[string]string{"skyduel": "duels"})
	if err == nil || !strings.Contains(err.Error(), "not a UUID") {
		t.Fatalf("err = %v, want one naming a UUID", err)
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

	got, _, err := matchReportFrom(rep, matchHost("duels", 2, "skyduel"), map[string]string{"skyduel": "duels"})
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

	got, foreign, err := matchReportFrom(rep, matchHost("duels", 4, "skyduel", "tower"), owned)
	if err != nil {
		t.Fatalf("matchReportFrom: %v", err)
	}

	if !reflect.DeepEqual(got.Games, []string{"skyduel"}) {
		t.Errorf("games = %v, want only the one this group owns", got.Games)
	}
	if len(got.Matches) != 1 || got.Matches[0].ID != matchTwo {
		t.Errorf("matches = %+v, want only the skyduel one", got.Matches)
	}
	if !reflect.DeepEqual(foreign, []string{matchOne}) {
		t.Errorf("foreign = %v, want the tower match", foreign)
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
		"no spec.matches": plain, "not ephemeral": persistent, "no group": nil,
	} {
		got, foreign, err := matchReportFrom(rep, group, map[string]string{"skyduel": "duels"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, match.Report{}) {
			t.Errorf("%s: report = %+v, want an empty one", name, got)
		}
		if !reflect.DeepEqual(foreign, []string{matchOne}) {
			t.Errorf("%s: foreign = %v, want the reported match", name, foreign)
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
	s, _, registry, orders := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
	return s, registry, orders
}

func matchFixtureWith(t *testing.T, objects ...client.Object) (*Server, client.Client, *match.Registry, *orderRecorder) {
	t.Helper()
	s, c, _ := commandFixture(t, objects...)
	registry := match.New(func() time.Time { return commandNow })
	orders := &orderRecorder{orders: map[string][]*agentpb.OperatorToServer{}}
	s.opts.Matches = registry
	s.opts.Servers = orders
	s.opts.Agents = agent.New(time.Now, time.Second)
	s.opts.Agents.Connect(matchCaller.PodUID, agent.RoleServer)
	return s, c, registry, orders
}

func endedWithoutOrder(t *testing.T, sent []*agentpb.OperatorToServer, ids ...string) {
	t.Helper()
	var got []string
	for _, msg := range sent {
		end := msg.GetEndMatch()
		if end == nil || end.GetId() != 0 {
			t.Fatalf("orders = %v, want only EndMatch with id 0", sent)
		}
		got = append(got, end.GetMatchId())
	}
	if !reflect.DeepEqual(got, ids) {
		t.Errorf("ended %v, want %v", got, ids)
	}
}

// The server keeps running a match the operator stops listing, so it is told
// to end it, the way spec.matches says a game that is not the group's is.
func TestAMatchOfAGameTheGroupNoLongerOwnsIsOrderedToEnd(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, c client.Client){
		"the game is removed": func(t *testing.T, c client.Client) {
			editGroup(t, c, func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Matches.Games = matchHost("duels", 4, "tower").Spec.Matches.Games
			})
		},
		"spec.matches is removed": func(t *testing.T, c client.Client) {
			editGroup(t, c, func(g *spawneryv1alpha1.ServerGroup) { g.Spec.Matches = nil })
		},
		"an older group takes the game": func(t *testing.T, c client.Client) {
			older := matchHost("towers", 4, "skyduel")
			older.CreationTimestamp = metav1.NewTime(commandNow.Add(-time.Hour))
			if err := c.Create(context.Background(), older); err != nil {
				t.Fatalf("create the older group: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			duels := matchHost("duels", 4, "skyduel")
			duels.CreationTimestamp = metav1.NewTime(commandNow)
			s, c, registry, orders := matchFixtureWith(t, duels)
			sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
			if len(registry.Matches("ns")) != 1 {
				t.Fatalf("matches = %+v, want the reported one held", registry.Matches("ns"))
			}

			change(t, c)
			sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))

			endedWithoutOrder(t, orders.orders["pod-a"], matchOne)
			if held := registry.Matches("ns"); len(held) != 0 {
				t.Errorf("matches = %+v, want none", held)
			}
		})
	}
}

func editGroup(t *testing.T, c client.Client, edit func(*spawneryv1alpha1.ServerGroup)) {
	t.Helper()
	var g spawneryv1alpha1.ServerGroup
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "duels"}, &g); err != nil {
		t.Fatalf("get duels: %v", err)
	}
	edit(&g)
	if err := c.Update(context.Background(), &g); err != nil {
		t.Fatalf("update duels: %v", err)
	}
}

// Discarding the report would leave the pod's last picture standing until the
// sweep, with matches it may have ended long ago.
func TestAPodWithoutAGroupHostsNothing(t *testing.T) {
	groupless := matchCaller
	groupless.Group = ""
	for name, c := range map[string]struct {
		caller grpcauth.Identity
		remove bool
	}{
		"its group is gone": {matchCaller, true},
		"it has no group":   {groupless, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, cl, registry, orders := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
			sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
			if c.remove {
				if err := cl.Delete(context.Background(), matchHost("duels", 4)); err != nil {
					t.Fatalf("delete duels: %v", err)
				}
			}
			rejected := RejectedReports.WithLabelValues(string(agent.RoleServer))
			before := testutil.ToFloat64(rejected)

			sendReport(s, c.caller, reportedMatch(matchOne, "skyduel"))

			if got := testutil.ToFloat64(rejected) - before; got != 0 {
				t.Errorf("rejected reports rose by %v, want 0", got)
			}
			if !registry.Reported("pod-a") || registry.Hosts("pod-a", "skyduel") {
				t.Error("the pod's report was not stored as hosting nothing")
			}
			if held := registry.Matches("ns"); len(held) != 0 {
				t.Errorf("matches = %+v, want none", held)
			}
			endedWithoutOrder(t, orders.orders["pod-a"], matchOne)
		})
	}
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
	if len(held) != 1 || held[0].ID != matchOne || held[0].PodUID != "pod-a" || held[0].Server != "duels-a" ||
		held[0].Group != "duels" {
		t.Errorf("matches = %+v, want %s on duels-a, pod-a, of group duels", held, matchOne)
	}
	if !registry.Hosts("pod-a", "skyduel") {
		t.Error("the pod does not host the game it listed")
	}
	if len(orders.orders) != 0 {
		t.Errorf("orders = %v, want none", orders.orders)
	}
}

func TestAReportCarryingTheMarkerIsStored(t *testing.T) {
	s, registry, orders := matchFixture(t)
	marked := reportedMatch(matchOne, "skyduel")
	marked.Attributes = map[string]string{openmatches.Marker: openmatches.MarkerValue}

	sendReport(s, matchCaller, marked)

	held := registry.Matches("ns")
	if len(held) != 1 || held[0].Attributes[openmatches.Marker] != openmatches.MarkerValue {
		t.Errorf("matches = %+v, want %s stored with its marker", held, matchOne)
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
	s, registry, _ := matchFixture(t)
	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
	rejected := RejectedReports.WithLabelValues(string(agent.RoleServer))
	before := testutil.ToFloat64(rejected)

	if got := sendReport(s, matchCaller, reportedMatch("nope", "skyduel")); got != nil {
		t.Errorf("answer = %v, want none", got)
	}

	if got := testutil.ToFloat64(rejected) - before; got != 1 {
		t.Errorf("rejected reports rose by %v, want 1", got)
	}
	if held := registry.Matches("ns"); len(held) != 1 || held[0].ID != matchOne {
		t.Errorf("matches = %+v, want the earlier report to stand", held)
	}
}

func TestAMatchCannotReportMoreSeatsThanItWasGiven(t *testing.T) {
	s, registry, _ := matchFixture(t)
	ordered, err := registry.Reserve("ns", "pod-a", "duels-a", "duels", "skyduel", nil, 4, match.Limits{})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	registry.Confirm(ordered.ID)
	grown := reportedMatch(ordered.ID, "skyduel")
	grown.MaxPlayers = 4096
	rejected := RejectedReports.WithLabelValues(string(agent.RoleServer))
	before := testutil.ToFloat64(rejected)

	sendReport(s, matchCaller, grown)

	if got := testutil.ToFloat64(rejected) - before; got != 1 {
		t.Errorf("rejected reports rose by %v, want 1 for a match reporting 4096 seats it was given 4 of", got)
	}
	if held, _ := registry.Find("ns", ordered.ID); held.MaxPlayers != 4 {
		t.Errorf("max players = %d, want the 4 it was given", held.MaxPlayers)
	}

	honest := reportedMatch(ordered.ID, "skyduel")
	honest.MaxPlayers = 4
	sendReport(s, matchCaller, honest, reportedMatch(matchTwo, "skyduel"))
	if got := testutil.ToFloat64(rejected) - before; got != 1 {
		t.Errorf("rejected reports rose by %v, want an honest report and a match first heard of taken", got)
	}
	if n := len(registry.Matches("ns")); n != 2 {
		t.Errorf("matches = %d, want both held", n)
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

// The match registry reads its clock inside Report, which is where a sweep
// running between the live-stream check and the store would land.
func TestAReportStoredWhileTheSweepForgetsThePodIsDropped(t *testing.T) {
	s, _, _ := matchFixture(t)
	registry := match.New(func() time.Time {
		s.opts.Agents.Forget(matchCaller.PodUID)
		return commandNow
	})
	s.opts.Matches = registry

	sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))

	if registry.Reported("pod-a") || len(registry.Matches("ns")) != 0 {
		t.Errorf("matches = %+v, want nothing held for a pod forgotten during the store", registry.Matches("ns"))
	}
}

// The report passed admitMatchReport while the agent was connected; the sweep
// forgets the agent and its matches before the registry looks at the report,
// or right after it stored it.
func TestAPodSweptWhileItsReportIsAdmittedIsToldToEndItsMatches(t *testing.T) {
	for name, matchesForgottenFirst := range map[string]bool{
		"forgotten before the store": true,
		"forgotten after the store":  false,
	} {
		t.Run(name, func(t *testing.T) {
			s, _, orders := matchFixture(t)
			var sweep atomic.Bool
			registry := match.New(func() time.Time {
				if sweep.CompareAndSwap(true, false) {
					s.opts.Agents.Forget(matchCaller.PodUID)
				}
				return commandNow
			})
			s.opts.Matches = registry
			sendReport(s, matchCaller, reportedMatch(matchOne, "skyduel"))
			events := observeMatches(registry)
			delete(orders.orders, matchCaller.PodUID)

			if matchesForgottenFirst {
				registry.Forget(matchCaller.PodUID)
			}
			sweep.Store(true)
			sendReport(s, matchCaller, reportedMatch(matchTwo, "tower"), reportedMatch(matchOne, "skyduel"))

			endedWithoutOrder(t, orders.orders[matchCaller.PodUID], matchTwo, matchOne)
			if held := registry.Matches("ns"); len(held) != 0 {
				t.Errorf("matches = %+v, want none held for a swept pod", held)
			}
			if got, want := events.seen(), []string{"ended skyduel-1 of duels: server lost"}; !slices.Equal(got, want) {
				t.Errorf("events = %q, want %q", got, want)
			}
		})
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
