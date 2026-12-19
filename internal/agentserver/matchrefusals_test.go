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
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/utils/ptr"

	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/phase"
)

func TestEachRefusedStartIsCountedByItsReason(t *testing.T) {
	maxTwo := func() *startRig {
		group := skyduelGroup(4)
		group.Spec.Matches.Games[0].MaxMatches = ptr.To[int32](2)
		return newStartRig(t, group, matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
	}
	for _, tc := range []struct {
		reason     string
		game       string
		attributes map[string]string
		rig        func() *startRig
	}{
		{reason: "unknown_game", game: "tower", rig: func() *startRig {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.host("pod-a", "duels-a")
			return rig
		}},
		{reason: "bad_attributes", attributes: map[string]string{"map": strings.Repeat("v", AnnounceMaxValueLength+1)},
			rig: func() *startRig {
				rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
				rig.host("pod-a", "duels-a")
				return rig
			}},
		{reason: "awaiting_reports", rig: func() *startRig {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.agents = agent.New(rig.clock.Now, time.Second)
			rig.s.opts.Agents, rig.s.opts.State.Agents = rig.agents, rig.agents
			rig.agents.MarkServing()
			rig.clock.advance(phase.ReconnectGrace - time.Second)
			return rig
		}},
		{reason: "game_full", rig: func() *startRig {
			rig := maxTwo()
			rig.host("pod-a", "duels-a", runningMatch(matchOne, 1), runningMatch(matchTwo, 2))
			return rig
		}},
		{reason: "game_full", rig: func() *startRig {
			rig := maxTwo()
			rig.host("pod-a", "duels-a", runningMatch(matchOne, 1))
			rig.host("pod-b", "duels-b")
			rig.answer(func(podUID string, msg *agentpb.OperatorToServer) *agentpb.MatchOutcome {
				if podUID == "pod-a" && msg.GetStartMatch() != nil {
					rig.host("pod-x", "duels-x", runningMatch(matchThree, 3))
				}
				return nil
			})
			return rig
		}},
		{reason: "no_server", rig: func() *startRig {
			return newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
		}},
		{reason: "all_refused", rig: func() *startRig {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1), matchServer("duels-b", "pod-b", 2))
			rig.host("pod-a", "duels-a")
			rig.host("pod-b", "duels-b")
			rig.answer(refuseStarts(agentpb.MatchOutcome_SHUTTING_DOWN))
			return rig
		}},
		{reason: "unavailable", rig: func() *startRig {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.s.opts.Matches = nil
			return rig
		}},
		{reason: "unavailable", rig: func() *startRig {
			rig := newStartRig(t, skyduelGroup(2), matchServer("duels-a", "pod-a", 1))
			rig.s.opts.State.Reader = failingReader{}
			return rig
		}},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			if !slices.Contains(matchStartRefusals, tc.reason) {
				t.Fatalf("%q is not created at init", tc.reason)
			}
			game := tc.game
			if game == "" {
				game = "skyduel"
			}
			rig := tc.rig()
			before := map[string]float64{}
			for _, r := range matchStartRefusals {
				before[r] = testutil.ToFloat64(MatchStartsRefused.WithLabelValues(r))
			}

			if resp := askStartMatch(rig.s, proxyCaller, game, tc.attributes); resp.GetError() == nil {
				t.Fatalf("answer = %v, want a refusal", resp.GetResult())
			}

			for _, r := range matchStartRefusals {
				want := 0.0
				if r == tc.reason {
					want = 1
				}
				if got := testutil.ToFloat64(MatchStartsRefused.WithLabelValues(r)) - before[r]; got != want {
					t.Errorf("refused (%s) moved by %v, want %v", r, got, want)
				}
			}
		})
	}
}

func TestTheStartRefusalsCreatedAtInitAreTheSeven(t *testing.T) {
	want := []string{"all_refused", "awaiting_reports", "bad_attributes", "game_full", "no_server", "unavailable",
		"unknown_game"}
	if got := slices.Sorted(slices.Values(matchStartRefusals)); !slices.Equal(got, want) {
		t.Errorf("reasons = %v, want %v", got, want)
	}
}
