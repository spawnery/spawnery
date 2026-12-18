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
	"slices"
	"testing"

	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/match"
)

func endedMatches(t *testing.T, sent []*agentpb.OperatorToServer) []string {
	t.Helper()
	var ids []string
	for _, msg := range sent {
		end := msg.GetEndMatch()
		if end == nil {
			t.Fatalf("order %v, want only EndMatch", msg)
		}
		if end.GetId() != 0 {
			t.Errorf("end = %v, want order id 0: nobody waits for its answer", end)
		}
		ids = append(ids, end.GetMatchId())
	}
	slices.Sort(ids)
	return ids
}

func TestEndMatchesOnEndsEveryMatchOfThePod(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
	rig.host("pod-b", "duels-b", runningMatch(matchThree, 3))

	if n := rig.s.EndMatchesOn("ns", "pod-a"); n != 2 {
		t.Errorf("EndMatchesOn = %d, want 2", n)
	}

	if got := endedMatches(t, rig.sentTo("pod-a")); !slices.Equal(got, []string{matchOne, matchTwo}) {
		t.Errorf("ended on duels-a = %v, want both its matches", got)
	}
	if sent := rig.sentTo("pod-b"); len(sent) != 0 {
		t.Errorf("orders to duels-b = %v, want none", sent)
	}
}

func TestAMatchEndedOnARetiredServerIsObservedAsRetired(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
	events := observeMatches(rig.matches)

	rig.s.EndMatchesOn("ns", "pod-a")
	rig.host("pod-a", "duels-a")

	want := []string{"ended skyduel-1 of duels: retired", "ended skyduel-2 of duels: retired"}
	if got := events.seen(); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

func TestEndMatchesOnLeavesAMatchOfAnotherNamespaceOnTheSamePodUID(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	other, err := rig.matches.Reserve("other", "pod-a", "duels-a", "duels", "skyduel", nil, 12, match.Limits{PerServer: 2})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	if n := rig.s.EndMatchesOn("ns", "pod-a"); n != 1 {
		t.Errorf("EndMatchesOn = %d, want 1", n)
	}

	if got := endedMatches(t, rig.sentTo("pod-a")); !slices.Equal(got, []string{matchOne}) {
		t.Errorf("ended = %v, want only %s: %s belongs to namespace other", got, matchOne, other.ID)
	}
}

func TestEndMatchesOnCountsNoOrderThatCouldNotBeSent(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
	rig.fan.live["pod-a"] = false

	if n := rig.s.EndMatchesOn("ns", "pod-a"); n != 0 {
		t.Errorf("EndMatchesOn = %d with no stream to duels-a, want 0", n)
	}
}

func TestARetirementThatCouldNotBeSentLeavesNoMark(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	rig.fan.live["pod-a"] = false
	events := observeMatches(rig.matches)

	rig.s.EndMatchesOn("ns", "pod-a")
	rig.host("pod-a", "duels-a")

	if got, want := events.seen(), []string{"ended skyduel-1 of duels: finished"}; !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

func TestEndMatchesOnIncludesAMatchStillStarting(t *testing.T) {
	rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
	rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
	ordered, err := rig.matches.Reserve("ns", "pod-a", "duels-a", "duels", "skyduel", nil, 12, match.Limits{PerServer: 2})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	if n := rig.s.EndMatchesOn("ns", "pod-a"); n != 2 {
		t.Errorf("EndMatchesOn = %d, want 2", n)
	}

	want := []string{matchOne, ordered.ID}
	slices.Sort(want)
	if got := endedMatches(t, rig.sentTo("pod-a")); !slices.Equal(got, want) {
		t.Errorf("ended on duels-a = %v, want the running match and the one still starting", got)
	}
}
