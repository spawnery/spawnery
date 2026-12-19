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

	"k8s.io/utils/ptr"

	"github.com/spawnery/spawnery/internal/phase"
)

func view(name string, p phase.Phase, players, slots int32, stale bool, gen int64, ageSeconds int) ServerView {
	base := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	return ServerView{
		Name:    name,
		Phase:   p,
		Players: players,
		Slots:   slots,
		Stale:   stale,
		// The normal walk; registered() builds the cases where phase and registration part.
		WasRegistered: p == phase.Ready,
		// A Ready server that is not registered (a shut door) is built by hand.
		Registered: p == phase.Ready,
		Generation: gen,
		CreatedAt:  base.Add(time.Duration(ageSeconds) * time.Second),
	}
}

// registered marks a view as routed to at some point, whatever its phase now.
func registered(v ServerView) ServerView {
	v.WasRegistered = true
	return v
}

func sessionsGone(v ServerView) ServerView {
	v.SessionsGone = true
	return v
}

func TestSelectDeletionCandidates(t *testing.T) {
	cases := []struct {
		name  string
		views []ServerView
		count int
		want  []string
	}{
		{
			name: "picks the youngest empty server",
			views: []ServerView{
				view("old", phase.Ready, 0, 100, false, 1, 0),
				view("young", phase.Ready, 0, 100, false, 1, 60),
			},
			count: 1,
			want:  []string{"young"},
		},
		{
			name: "never picks an occupied server",
			views: []ServerView{
				view("busy", phase.Ready, 3, 100, false, 1, 60),
				view("empty", phase.Ready, 0, 100, false, 1, 0),
			},
			count: 1,
			want:  []string{"empty"},
		},
		{
			name: "treats a stale count as occupied",
			views: []ServerView{
				view("stale", phase.Ready, 0, 100, true, 1, 60),
				view("fresh", phase.Ready, 0, 100, false, 1, 0),
			},
			count: 1,
			want:  []string{"fresh"},
		},
		{
			name: "returns fewer than asked when nothing else is free",
			views: []ServerView{
				view("busy-a", phase.Ready, 1, 100, false, 1, 0),
				view("busy-b", phase.Ready, 2, 100, false, 1, 60),
			},
			count: 2,
			want:  nil,
		},
		{
			name: "prefers servers that never took players over ready ones",
			views: []ServerView{
				view("ready", phase.Ready, 0, 100, false, 1, 60),
				view("pending", phase.Pending, 0, 0, true, 1, 0),
			},
			count: 1,
			want:  []string{"pending"},
		},
		{
			name: "ignores servers that are already going away",
			views: []ServerView{
				view("draining", phase.Draining, 0, 100, false, 1, 0),
				view("terminating", phase.Terminating, 0, 100, false, 1, 0),
				view("ready", phase.Ready, 0, 100, false, 1, 60),
			},
			count: 3,
			want:  []string{"ready"},
		},
		{
			// Was Ready until its probe went red and its players are still on it; the count is
			// unreadable, so it is left alone even though the empty peer is older.
			name: "never picks a server that kept its players after a readiness loss",
			views: []ServerView{
				registered(view("recovering", phase.Starting, 0, 100, true, 1, 60)),
				view("empty", phase.Ready, 0, 100, false, 1, 0),
			},
			count: 1,
			want:  []string{"empty"},
		},
		{
			// A Failed server is kept for diagnosis; the Server controller removes it after retention.
			name: "leaves a failed server to its retention",
			views: []ServerView{
				view("failed", phase.Failed, 0, 100, false, 1, 60),
				view("ready", phase.Ready, 0, 100, false, 1, 0),
			},
			count: 2,
			want:  []string{"ready"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SelectDeletionCandidates(tc.views, tc.count)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestSelectNeverReturnsAnOccupiedServer(t *testing.T) {
	views := []ServerView{
		view("a", phase.Ready, 1, 100, false, 1, 0),
		view("b", phase.Ready, 0, 100, true, 1, 10),
		view("c", phase.Starting, 0, 100, true, 1, 20),
		view("d", phase.Ready, 99, 100, false, 1, 30),
		registered(view("e", phase.Starting, 0, 100, true, 1, 40)),
	}
	occupied := map[string]bool{"a": true, "b": true, "d": true, "e": true}

	for count := 0; count <= len(views)+2; count++ {
		for _, name := range SelectDeletionCandidates(views, count) {
			if occupied[name] {
				t.Errorf("count=%d nominated the occupied server %q", count, name)
			}
		}
	}
}

// view() sets only the generation, which selectFailedForPruning still orders by.
func hashed(v ServerView, hash string) ServerView {
	v.PodHash = hash
	return v
}

func TestAggregateGroup(t *testing.T) {
	views := []ServerView{
		hashed(view("current-a", phase.Ready, 20, 100, false, 7, 0), "current"),
		hashed(view("current-b", phase.Ready, 10, 100, false, 7, 10), "current"),
		hashed(view("stale-spec", phase.Ready, 40, 100, false, 6, 20), "old"),
		hashed(view("starting", phase.Starting, 0, 100, true, 7, 30), "current"),
		hashed(view("draining", phase.Draining, 5, 100, false, 7, 40), "current"),
	}

	got := AggregateGroup(ScalingInputs{Views: views, PodHash: "current"})

	if got.Replicas != 5 {
		t.Errorf("Replicas = %d, want 5", got.Replicas)
	}
	if got.ReadyReplicas != 3 {
		t.Errorf("ReadyReplicas = %d, want 3 (two current plus the stale spec)", got.ReadyReplicas)
	}
	if got.OnlinePlayers != 75 {
		t.Errorf("OnlinePlayers = %d, want 75 across every server that has players", got.OnlinePlayers)
	}
	// 80 free on current-a plus 90 on current-b; old-spec, starting and draining servers
	// do not count.
	if got.FreeSlots != 170 {
		t.Errorf("FreeSlots = %d, want 170 from the current spec only", got.FreeSlots)
	}
}

func TestAggregateIgnoresStaleCountsForFreeSlots(t *testing.T) {
	views := []ServerView{
		hashed(view("fresh", phase.Ready, 0, 100, false, 7, 0), "current"),
		hashed(view("stale", phase.Ready, 0, 100, true, 7, 10), "current"),
	}
	if got := AggregateGroup(ScalingInputs{Views: views, PodHash: "current"}).FreeSlots; got != 100 {
		t.Errorf("FreeSlots = %d, want 100 — a server we cannot measure offers no free slots", got)
	}
}

// Failed and Finished servers linger but take no players; counting them would leave
// the group below its floor for that window.
func TestCountsTowardSize(t *testing.T) {
	cases := []struct {
		p    phase.Phase
		want bool
	}{
		{phase.Pending, true},
		{phase.Starting, true},
		{phase.Ready, true},
		{phase.Draining, false},
		{phase.Terminating, false},
		{phase.Failed, false},
		{phase.Finished, false},
	}
	for _, tc := range cases {
		t.Run(string(tc.p), func(t *testing.T) {
			if got := view("s", tc.p, 0, 100, false, 1, 0).countsTowardSize(); got != tc.want {
				t.Errorf("countsTowardSize() = %v, want %v", got, tc.want)
			}
		})
	}
}

// Must match the Server controller's occupied-pod label pod for pod: the group's
// PodDisruptionBudget is built from this number.
func TestOccupiedPodsCountsEveryProtectedPod(t *testing.T) {
	views := []ServerView{
		view("ready-busy", phase.Ready, 4, 100, false, 1, 0),
		view("ready-empty", phase.Ready, 0, 100, false, 1, 10),
		view("ready-stale", phase.Ready, 0, 100, true, 1, 20),
		view("draining-busy", phase.Draining, 2, 100, false, 1, 30),
		// Registered, so its players outlived the readiness loss.
		registered(view("starting-stale", phase.Starting, 0, 100, true, 1, 40)),
		view("terminating-empty", phase.Terminating, 0, 100, false, 1, 50),
	}
	if got := occupiedPods(views); got != 4 {
		t.Errorf("occupiedPods = %d, want 4 — the draining and starting pods stay labelled and must stay protected", got)
	}
}

func TestOccupiedPodsReleasesPodsThatCarryNobody(t *testing.T) {
	cases := []struct {
		name string
		v    ServerView
	}{
		{
			// Failed with a dead pod: its sessions went down with the process.
			name: "failed with a terminal pod",
			v:    sessionsGone(registered(view("dead", phase.Failed, 0, 100, true, 1, 0))),
		},
		{
			// The registry never forgets a dead pod's last count; its sessions are gone whatever
			// that count said.
			name: "failed with a terminal pod and seven players last seen on it",
			v:    sessionsGone(registered(view("dead-busy", phase.Failed, 7, 100, false, 1, 0))),
		},
		{
			// Never registered, so an unreadable count hides nobody.
			name: "starting and never registered",
			v:    view("cold", phase.Starting, 0, 100, true, 1, 0),
		},
		{
			name: "pending without a pod",
			v:    view("waiting", phase.Pending, 0, 0, true, 1, 0),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := occupiedPods([]ServerView{tc.v}); got != 0 {
				t.Errorf("occupiedPods = %d, want 0 — this pod carries nobody and must not hold the budget", got)
			}
		})
	}
}

// The newest generation's first failure survives: it is the one that says what broke.
func TestSelectFailedForPruning(t *testing.T) {
	cases := []struct {
		name  string
		views []ServerView
		keep  int
		want  []string
	}{
		{
			name: "keeps a lone failure",
			views: []ServerView{
				view("failed", phase.Failed, 0, 100, false, 1, 0),
				view("ready", phase.Ready, 0, 100, false, 1, 10),
			},
			keep: 1,
			want: nil,
		},
		{
			name: "keeps the oldest failure and prunes the rest",
			views: []ServerView{
				view("second", phase.Failed, 0, 100, false, 1, 60),
				view("first", phase.Failed, 0, 100, false, 1, 0),
				view("third", phase.Failed, 0, 100, false, 1, 120),
			},
			keep: 1,
			want: []string{"second", "third"},
		},
		{
			name: "never prunes a server that is not failed",
			views: []ServerView{
				view("failed", phase.Failed, 0, 100, false, 1, 0),
				view("ready-a", phase.Ready, 0, 100, false, 1, 10),
				view("ready-b", phase.Ready, 0, 100, false, 1, 20),
				view("draining", phase.Draining, 0, 100, false, 1, 30),
			},
			keep: 1,
			want: nil,
		},
		{
			name: "falls back to the name when two failed in the same second",
			views: []ServerView{
				view("b", phase.Failed, 0, 100, false, 1, 0),
				view("a", phase.Failed, 0, 100, false, 1, 0),
			},
			keep: 1,
			want: []string{"b"},
		},
		{
			// The inherited corpse says nothing about the new image; this one does.
			name: "keeps the newest generation's failure over an inherited older one",
			views: []ServerView{
				view("f-old", phase.Failed, 0, 100, false, 3, 0),
				view("c-new", phase.Failed, 0, 100, false, 4, 7200),
			},
			keep: 1,
			want: []string{"f-old"},
		},
		{
			// Within one generation the first failure still survives.
			name: "still keeps the oldest within the newest generation",
			views: []ServerView{
				view("new-second", phase.Failed, 0, 100, false, 4, 7260),
				view("old", phase.Failed, 0, 100, false, 3, 0),
				view("new-first", phase.Failed, 0, 100, false, 4, 7200),
			},
			keep: 1,
			want: []string{"new-second", "old"},
		},
		{
			// A Failed server on a departing node is also Condemned; pruning it too would delete
			// and announce it twice in one pass.
			name: "leaves a condemned failure to the node drain that is already taking it",
			views: []ServerView{
				view("kept", phase.Failed, 0, 100, false, 1, 0),
				view("prunable", phase.Failed, 0, 100, false, 1, 60),
				func() ServerView {
					v := view("condemned", phase.Failed, 0, 100, false, 1, 120)
					v.Condemned = true
					return v
				}(),
			},
			keep: 1,
			want: []string{"prunable"},
		},
		{
			// Counting a departure already under way would let a second failure through.
			name: "a condemned failure does not push another failure past the cap",
			views: []ServerView{
				view("kept", phase.Failed, 0, 100, false, 1, 0),
				func() ServerView {
					v := view("condemned", phase.Failed, 0, 100, false, 1, 60)
					v.Condemned = true
					return v
				}(),
			},
			keep: 1,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := selectFailedForPruning(tc.views, tc.keep)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestRetiringDoesNotCountTowardSize(t *testing.T) {
	// Retiring dropping out of the size is the whole surge mechanism.
	v := ServerView{Name: "a", Phase: phase.Retiring}
	if v.countsTowardSize() {
		t.Error("a retiring server still holds the group at its floor")
	}
	if !v.leaving() {
		t.Error("leaving() does not recognise Retiring")
	}
}

func TestRetiringServerIsNeverNominatedForDeletion(t *testing.T) {
	// A retiring server has players by definition; the group removes it by letting it empty.
	views := []ServerView{
		{Name: "retiring", Phase: phase.Retiring, Players: 5, WasRegistered: true},
	}
	if got := SelectDeletionCandidates(views, 1); len(got) != 0 {
		t.Errorf("SelectDeletionCandidates = %v, want none", got)
	}
}

func TestRetiringServerStaysInsideTheDisruptionBudget(t *testing.T) {
	// occupiedPods is deliberately not phase-based: the pod keeps the occupied label while
	// anyone is on it.
	views := []ServerView{
		{Name: "a", Phase: phase.Retiring, Players: 2, WasRegistered: true},
		{Name: "b", Phase: phase.Retiring, WasRegistered: true},
	}
	if got := occupiedPods(views); got != 1 {
		t.Errorf("occupiedPods = %d, want 1 — the retiring server with players", got)
	}
}

func TestClampReport(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		players, slots, maxPlay int32
		wantPlayers, wantSlots  int32
	}{
		{"an honest report passes through", 7, 100, 100, 7, 100},
		{"a smaller capacity than the group's is the agent's business", 7, 40, 100, 7, 40},
		{"slots above the group's capacity are cut to it", 0, 1000000, 100, 0, 100},
		{"players follow the cut capacity down", 900, 1000, 100, 100, 100},
		{"players follow a smaller reported capacity, not the group's bound", 60, 40, 100, 40, 40},
		{"a capacity of zero still cannot hide a player", 5, 50, 0, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotPlayers, gotSlots := clampReport(tc.players, tc.slots, tc.maxPlay)
			if gotPlayers != tc.wantPlayers || gotSlots != tc.wantSlots {
				t.Errorf("clampReport(%d, %d, %d) = (%d, %d), want (%d, %d)",
					tc.players, tc.slots, tc.maxPlay,
					gotPlayers, gotSlots, tc.wantPlayers, tc.wantSlots)
			}
		})
	}
}

// Replicas failing on one broken image routinely share a creationTimestamp second;
// failedAt, not the name, must break the tie.
func TestPruningKeepsTheFirstFailureWhenTwoShareASecond(t *testing.T) {
	sameSecond := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)

	// zzz failed first, named so a name-based tiebreak keeps the wrong one.
	views := []ServerView{
		{
			Name: "lobby-aaa", Phase: phase.Failed, Generation: 7,
			CreatedAt: sameSecond, FailedAt: sameSecond.Add(30 * time.Second),
		},
		{
			Name: "lobby-zzz", Phase: phase.Failed, Generation: 7,
			CreatedAt: sameSecond, FailedAt: sameSecond.Add(5 * time.Second),
		},
	}

	pruned := selectFailedForPruning(views, maxRetainedFailures)
	if !slices.Equal(pruned, []string{"lobby-aaa"}) {
		t.Errorf("pruned = %v, want [lobby-aaa]: lobby-zzz failed twenty-five seconds "+
			"earlier and is the one that says what broke. Keeping lobby-aaa means the "+
			"tiebreak is the random suffix rather than status.failedAt", pruned)
	}
}

func TestStaleSpec(t *testing.T) {
	cases := []struct {
		name string
		view string
		want string
		out  bool
	}{
		{"same hash is current", "abc123", "abc123", false},
		{"different hash is stale", "abc123", "def456", true},
		// An empty hash on either side is adopted, not stale; otherwise the first pass after an
		// upgrade would retire every group.
		{"view without a hash is adopted", "", "def456", false},
		{"no desired hash compares nothing", "abc123", "", false},
		{"both empty is not stale", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := staleSpec(ServerView{PodHash: tc.view}, tc.want)
			if got != tc.out {
				t.Fatalf("staleSpec(view %q, want %q) = %v, want %v",
					tc.view, tc.want, got, tc.out)
			}
		})
	}
}

// A capacity edit does not move the render hash, so no server turns stale.
func TestAggregateGroupCapacityEditKeepsFreeSlots(t *testing.T) {
	views := []ServerView{
		{Name: "a", Phase: phase.Ready, Registered: true, PodHash: "same", Slots: 100, Players: 30},
		{Name: "b", Phase: phase.Ready, Registered: true, PodHash: "same", Slots: 100, Players: 10},
	}
	if got := AggregateGroup(ScalingInputs{Views: views, PodHash: "same"}); got.FreeSlots != 160 {
		t.Fatalf("FreeSlots = %d, want 160", got.FreeSlots)
	}
}

// A stale server's free slots must not satisfy the scaler, or a rolling update never
// builds a replacement.
func TestAggregateGroupExcludesStaleFreeSlots(t *testing.T) {
	views := []ServerView{
		{Name: "old", Phase: phase.Ready, Registered: true, PodHash: "old", Slots: 100, Players: 0},
		{Name: "new", Phase: phase.Ready, Registered: true, PodHash: "new", Slots: 100, Players: 40},
	}
	got := AggregateGroup(ScalingInputs{Views: views, PodHash: "new"})
	if got.FreeSlots != 60 {
		t.Fatalf("FreeSlots = %d, want 60 (only the current server counts)", got.FreeSlots)
	}
	// The other totals count every server whatever its hash.
	if got.Replicas != 2 || got.ReadyReplicas != 2 || got.OnlinePlayers != 40 {
		t.Fatalf("totals = %+v, want Replicas 2, ReadyReplicas 2, OnlinePlayers 40", got)
	}
}

func TestAClosedServersSeatsAreNotCapacity(t *testing.T) {
	// Otherwise a group could sit at its floor while every server in it had closed.
	views := []ServerView{
		{Name: "playing", Phase: phase.Ready, Registered: false, PodHash: "same", Slots: 100},
		{Name: "waiting", Phase: phase.Ready, Registered: true, PodHash: "same", Slots: 100},
	}

	got := AggregateGroup(ScalingInputs{Views: views, PodHash: "same"})

	if got.FreeSlots != 100 {
		t.Errorf("FreeSlots = %d, want 100 — only the server anybody can be sent to", got.FreeSlots)
	}
	if got.Replicas != 2 || got.ReadyReplicas != 2 {
		t.Errorf("replicas = %d/%d, want both servers still counted", got.ReadyReplicas, got.Replicas)
	}
}

func TestAClosedDoorIsNotFreeCapacity(t *testing.T) {
	// A running round holds seats nobody can take.
	views := []ServerView{
		{Name: "a", Phase: phase.Ready, Registered: true, JoinsClosed: true, Players: 2, Slots: 80},
		{Name: "b", Phase: phase.Ready, Registered: true, Players: 0, Slots: 80},
	}

	if got, want := AggregateGroup(ScalingInputs{Views: views, PodHash: ""}).FreeSlots, int32(80); got != want {
		t.Errorf("FreeSlots = %d, want %d — the playing server's seats were counted", got, want)
	}
}

func TestPlayableSeatsResolution(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reported int32
		spec     *int32
		slots    int32
		want     int32
	}{
		{"the plugin wins", 8, ptr.To[int32](12), 100, 8},
		{"the spec when the plugin said nothing", 0, ptr.To[int32](12), 100, 12},
		{"slots when neither did", 0, nil, 100, 100},
		{"a plugin figure above the limit is the limit", 500, nil, 100, 100},
		{"a spec figure above a lowered report is the report", 0, ptr.To[int32](12), 10, 10},
		{"nothing reported at all", 0, ptr.To[int32](12), 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := playableSeats(tc.reported, tc.spec, tc.slots); got != tc.want {
				t.Errorf("playableSeats(%d, %v, %d) = %d, want %d",
					tc.reported, ptr.Deref(tc.spec, -1), tc.slots, got, tc.want)
			}
		})
	}
}

func TestFreeSeatsNeverGoNegative(t *testing.T) {
	v := ServerView{Players: 14, Slots: 100, Playable: 12}
	if got := v.freeSeats(); got != 0 {
		t.Errorf("freeSeats = %d, want 0 with spectators beyond the playable seats", got)
	}
	v.Players = 9
	if got := v.freeSeats(); got != 3 {
		t.Errorf("freeSeats = %d, want 3", got)
	}
	v.Playable = 0
	if got := v.freeSeats(); got != 91 {
		t.Errorf("freeSeats = %d, want 91: no playable figure means every seat", got)
	}
}

func TestAggregateGroupCountsPlayableSeats(t *testing.T) {
	views := []ServerView{
		{Name: "a", Phase: phase.Ready, Registered: true, Slots: 100, Playable: 12, Players: 9},
		{Name: "b", Phase: phase.Ready, Registered: true, Slots: 100, Playable: 12, Players: 14},
	}
	got := AggregateGroup(ScalingInputs{Views: views, PodHash: ""})
	if got.FreeSlots != 3 {
		t.Errorf("FreeSlots = %d, want 3 playable seats", got.FreeSlots)
	}
	if got.OnlinePlayers != 23 {
		t.Errorf("OnlinePlayers = %d, want all 23 including the spectators", got.OnlinePlayers)
	}
}

func matchHost(v ServerView) ServerView {
	v.MatchHost = true
	return v
}

func TestAggregateGroupCountsMatchesAndFreePlaces(t *testing.T) {
	host := func(edit func(*ServerView)) ServerView {
		v := matchHost(hashed(view("host", phase.Ready, 3, 16, false, 1, 0), "current"))
		v.Matches = 1
		if edit != nil {
			edit(&v)
		}
		return v
	}
	for _, tc := range []struct {
		name            string
		view            ServerView
		pendingRetire   bool
		refused         bool
		matches, places int32
	}{
		{name: "a ready host with one of two places used", view: host(nil), matches: 1, places: 1},
		{name: "a full host", view: host(func(v *ServerView) { v.Matches = 2 }), matches: 2, places: 0},
		{name: "a retiring host", view: host(func(v *ServerView) { v.Retire = true }), matches: 1, places: 0},
		{name: "a host whose retirement is reserved", view: host(nil), pendingRetire: true, matches: 1, places: 0},
		{name: "a held host", view: host(func(v *ServerView) { v.Hold = true }), matches: 1, places: 0},
		{name: "a condemned host", view: host(func(v *ServerView) { v.Condemned = true }), matches: 1, places: 0},
		{name: "an outdated host", view: host(func(v *ServerView) { v.PodHash = "old" }), matches: 1, places: 0},
		{
			name:    "an outdated host while the changeover waits for its turn",
			view:    host(func(v *ServerView) { v.PodHash = "old" }),
			refused: true, matches: 1, places: 1,
		},
		{name: "a heap-exhausted host", view: host(func(v *ServerView) { v.HeapExhausted = true }), matches: 1, places: 0},
		{
			name:    "a host whose matches are unknown",
			view:    host(func(v *ServerView) { v.Matches, v.MatchesUnknown = 0, true }),
			matches: 0, places: 0,
		},
		{name: "a starting host", view: host(func(v *ServerView) { v.Phase = phase.Starting }), matches: 1, places: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ScalingInputs{
				Views:             []ServerView{tc.view},
				PodHash:           "current",
				PerServer:         2,
				SpareMatches:      1,
				ChangeoverRefused: tc.refused,
			}
			if tc.pendingRetire {
				in.PendingRetires = map[string]bool{tc.view.Name: true}
			}
			got := AggregateGroup(in)
			if got.Matches != tc.matches || got.FreeMatchPlaces != tc.places {
				t.Errorf("Matches, FreeMatchPlaces = %d, %d; want %d, %d", got.Matches, got.FreeMatchPlaces,
					tc.matches, tc.places)
			}
		})
	}

	views := []ServerView{
		host(func(v *ServerView) { v.Name, v.Matches = "a", 0 }),
		host(func(v *ServerView) { v.Name = "b" }),
		host(func(v *ServerView) { v.Name, v.PodHash = "c", "old" }),
	}
	got := AggregateGroup(ScalingInputs{Views: views, PodHash: "current", PerServer: 2})
	if got.Matches != 2 || got.FreeMatchPlaces != 3 {
		t.Errorf("Matches, FreeMatchPlaces = %d, %d; want 2 on every host and 3 places on the current ones",
			got.Matches, got.FreeMatchPlaces)
	}
}

func TestAServerWithAMatchIsNeverNominatedForDeletion(t *testing.T) {
	busy := matchHost(view("busy", phase.Ready, 0, 100, false, 1, 60))
	busy.Matches = 1
	idle := matchHost(view("idle", phase.Ready, 0, 100, false, 1, 0))

	if got := SelectDeletionCandidates([]ServerView{busy, idle}, 2); !slices.Equal(got, []string{"idle"}) {
		t.Errorf("SelectDeletionCandidates = %v, want only the server without a match", got)
	}
}

func TestAnUnreportedMatchHostIsNeverNominated(t *testing.T) {
	unknown := matchHost(view("unknown", phase.Ready, 0, 100, false, 1, 60))
	unknown.MatchesUnknown = true

	if got := SelectDeletionCandidates([]ServerView{unknown}, 1); got != nil {
		t.Errorf("SelectDeletionCandidates = %v, want none: a host that has not reported since "+
			"the operator came up may be running a match", got)
	}
}

func TestARetiringMatchHostDoesNotCountTowardSize(t *testing.T) {
	v := matchHost(view("retiring", phase.Ready, 0, 100, false, 1, 0))
	v.Retire = true

	if v.countsTowardSize() {
		t.Error("a Ready match host with spec.retire counts toward size, want it leaving: " +
			"its replacement is ordered while its matches finish")
	}
}

func TestAFailedMatchHostWithRetireIsPrunedLikeAnyOther(t *testing.T) {
	base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	kept := matchHost(ServerView{Name: "duels-aaa", Phase: phase.Failed, Generation: 3, CreatedAt: base})
	retired := matchHost(ServerView{
		Name: "duels-bbb", Phase: phase.Failed, Generation: 3, CreatedAt: base.Add(time.Minute), Retire: true,
	})

	if got := selectFailedForPruning([]ServerView{kept, retired}, maxRetainedFailures); !slices.Equal(got, []string{"duels-bbb"}) {
		t.Errorf("pruned = %v, want [duels-bbb]: spec.retire does not make a Failed match host leave", got)
	}
}

func TestAWaitingHostThatLostReadinessStaysOutOfTheSize(t *testing.T) {
	waiting := host("w", 1)
	waiting.Retire = true
	waiting.Phase, waiting.Registered, waiting.ReadinessLosses = phase.Starting, false, 1
	in := matchInputs(waiting, host("x", 1), host("y", 1), idleHost("z", time.Hour))
	in.MinReplicas, in.MaxReplicas = 3, 3

	got := DecideSize(in)
	if got.Surplus != 0 || len(got.Delete) != 0 || got.Create != 0 {
		t.Errorf("Surplus = %d, Delete = %v, Create = %d; want nothing: w was out of the size "+
			"before the flap, and z would come straight back", got.Surplus, got.Delete, got.Create)
	}
}

func TestAReadyServerWithRetireStillCountsInAnOrdinaryGroup(t *testing.T) {
	v := view("retiring", phase.Ready, 0, 100, false, 1, 0)
	v.Retire = true

	if !v.countsTowardSize() {
		t.Error("a Ready server with spec.retire outside a match group does not count toward size")
	}
}

func TestAMatchHostWithAMatchAndNobodyOnIsOccupied(t *testing.T) {
	v := matchHost(view("busy", phase.Ready, 0, 100, false, 1, 0))
	v.Matches = 1

	if !v.Occupied() {
		t.Error("a match host running a match with nobody on is not occupied")
	}
	if v.knownEmpty() {
		t.Error("a match host running a match is known empty")
	}
}

func TestAMatchHostWithoutAMatchIsKnownEmptyWithPlayersOn(t *testing.T) {
	v := matchHost(view("lobbyish", phase.Ready, 5, 100, false, 1, 0))

	if !v.knownEmpty() {
		t.Error("a match host without a match is not known empty with players on it")
	}
	v.Stale = true
	if v.knownEmpty() {
		t.Error("a match host with a stale count is known empty")
	}
}
