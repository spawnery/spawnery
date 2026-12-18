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
	"slices"
	"strings"
	"testing"
	"time"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/serverreg"
)

// endingAgent plays a Paper agent on a real server fan-out: it reads the
// session's outbox one message at a time, ends what it is told to end, and
// reports at once after every end, as MatchMessages does. Its report is handled
// before the next message leaves the outbox, the order that fills it fastest.
type endingAgent struct {
	t       *testing.T
	s       *Server
	outbox  <-chan *agentpb.OperatorToServer
	running []*agentpb.ReportedMatch
	ended   []string
}

func newEndingAgent(t *testing.T, s *Server, running []*agentpb.ReportedMatch) *endingAgent {
	t.Helper()
	s.opts.State.Agents = s.opts.Agents
	fan := serverreg.New(serverreg.Options{State: s.opts.State})
	s.opts.Servers = fan
	outbox, leave, err := fan.Join(context.Background(), "ns", matchCaller.PodUID)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	t.Cleanup(leave)
	return &endingAgent{t: t, s: s, outbox: outbox, running: running}
}

func (a *endingAgent) report() {
	sendReport(a.s, matchCaller, a.running...)
}

// drain runs until the outbox is empty and fails the test if the operator cut
// the session on the way.
func (a *endingAgent) drain() {
	a.t.Helper()
	for {
		select {
		case msg, ok := <-a.outbox:
			if !ok {
				a.t.Fatalf("the operator cut the session after %d of %d ends", len(a.ended), len(a.ended)+len(a.running))
			}
			end := msg.GetEndMatch()
			if end == nil {
				continue
			}
			i := slices.IndexFunc(a.running, func(m *agentpb.ReportedMatch) bool { return m.GetId() == end.GetMatchId() })
			if i >= 0 {
				a.ended = append(a.ended, end.GetMatchId())
				a.running = slices.Delete(a.running, i, i+1)
			}
			a.report()
		default:
			return
		}
	}
}

func ids(matches []*agentpb.ReportedMatch) []string {
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.GetId()
	}
	return out
}

func TestAServerToldToEndManyMatchesKeepsItsSession(t *testing.T) {
	s, c, _, _ := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
	running := numberedMatches(20)
	a := newEndingAgent(t, s, slices.Clone(running))
	a.report()

	editGroup(t, c, func(g *spawneryv1alpha1.ServerGroup) { g.Spec.Matches = nil })
	a.report()
	a.drain()

	if got, want := slices.Sorted(slices.Values(a.ended)), ids(running); !slices.Equal(got, want) {
		t.Errorf("ended %v, want all of %v", got, want)
	}
}

func TestARetiredServerWithManyMatchesKeepsItsSession(t *testing.T) {
	s, _, registry, _ := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
	running := numberedMatches(20)
	a := newEndingAgent(t, s, slices.Clone(running))
	a.report()
	a.drain()
	events := observeMatches(registry)

	s.EndMatchesOn("ns", matchCaller.PodUID)
	a.drain()

	if got, want := slices.Sorted(slices.Values(a.ended)), ids(running); !slices.Equal(got, want) {
		t.Errorf("ended %v, want all of %v", got, want)
	}
	for _, e := range events.seen() {
		if e != "ended skyduel-1 of duels: retired" {
			t.Errorf("event %q, want every match ended as retired", e)
		}
	}
	if got := len(events.seen()); got != len(running) {
		t.Errorf("%d matches observed ended, want %d", got, len(running))
	}
}

func endOrders(sent []*agentpb.OperatorToServer) []string {
	var out []string
	for _, msg := range sent {
		if end := msg.GetEndMatch(); end != nil {
			out = append(out, end.GetMatchId())
		}
	}
	return out
}

// A new stream's Join resets what was under way: the old outbox closed with
// whatever it still held.
func TestAnEndStillUnderWayIsNotRepeatedUntilANewStream(t *testing.T) {
	s, c, _, orders := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
	running := numberedMatches(maxEndsInFlight + 2)
	sendReport(s, matchCaller, running...)
	editGroup(t, c, func(g *spawneryv1alpha1.ServerGroup) { g.Spec.Matches = nil })

	sendReport(s, matchCaller, running...)
	first := endOrders(orders.orders["pod-a"])
	sendReport(s, matchCaller, running...)
	if got := endOrders(orders.orders["pod-a"]); !slices.Equal(got, first) || len(first) != maxEndsInFlight {
		t.Fatalf("ends ordered = %v, want the first %d once", got, maxEndsInFlight)
	}

	s.ends.reset(matchCaller.PodUID)
	sendReport(s, matchCaller, running...)

	if got := endOrders(orders.orders["pod-a"]); !slices.Equal(got, slices.Concat(first, first)) {
		t.Errorf("ends ordered = %v, want %v twice", got, first)
	}
}

// Only what a report lists is ordered again; an order for a match the server
// does not know would be answered by a report without it, and so on forever.
func TestARetiredMatchNotYetReportedIsOrderedOnce(t *testing.T) {
	s, _, registry, orders := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
	sendReport(s, matchCaller)
	ordered, err := registry.Reserve("ns", "pod-a", "duels-a", "duels", "skyduel", nil, 12, match.Limits{})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	s.EndMatchesOn("ns", matchCaller.PodUID)
	for range 3 {
		sendReport(s, matchCaller)
	}

	if got := endOrders(orders.orders["pod-a"]); !slices.Equal(got, []string{ordered.ID}) {
		t.Errorf("ends ordered = %v, want %s once", got, ordered.ID)
	}
}

func TestARetirementThatCouldNotBeSentLeavesNoMarkBeyondTheBound(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	var held []match.Match
	for i := range maxEndsInFlight + 2 {
		held = append(held, runningMatch(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), int32(i+1)))
	}
	rig.host("pod-a", "duels-a", held...)
	rig.fan.live["pod-a"] = false
	events := observeMatches(rig.matches)

	rig.s.EndMatchesOn("ns", "pod-a")
	rig.host("pod-a", "duels-a")

	for _, e := range events.seen() {
		if !strings.HasSuffix(e, ": finished") {
			t.Errorf("event %q, want every match finished: no end order went out", e)
		}
	}
}

// The pod is gone, so nothing brings the rest: what matters is that the burst
// does not cut the stream that outlived it.
func TestASweptPodWithManyMatchesIsNotCut(t *testing.T) {
	s, _, _, _ := matchFixtureWith(t, matchHost("duels", 4, "skyduel"))
	running := numberedMatches(20)
	a := newEndingAgent(t, s, slices.Clone(running))
	a.s.opts.Matches = match.New(func() time.Time {
		s.opts.Agents.Forget(matchCaller.PodUID)
		return commandNow
	})

	a.report()

	queued := 0
	for {
		select {
		case msg, ok := <-a.outbox:
			if !ok {
				t.Fatalf("the operator cut the session after queueing %d ends", queued)
			}
			if msg.GetEndMatch() != nil {
				queued++
			}
			continue
		default:
		}
		break
	}
	if queued == 0 {
		t.Error("no match was ordered to end")
	}
}
