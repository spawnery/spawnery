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

func TestReadMatchesWithoutARegistryIsZero(t *testing.T) {
	f := newMatchViewFixture()

	if got := readMatches(nil, f.agents, f.group, "pod-1", true, false); got != (matchFacts{}) {
		t.Errorf("readMatches = %+v without a registry, want nothing", got)
	}
}
