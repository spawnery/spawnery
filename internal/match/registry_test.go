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

package match

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const ns = "games"

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newTestRegistry() (*Registry, *fakeClock) {
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return New(clock.Now), clock
}

func reported(id, game string, number int32) Match {
	return Match{ID: id, Game: game, Number: number, State: Open, MaxPlayers: 8}
}

func mustReserve(t *testing.T, r *Registry, namespace, podUID, server, game string, attributes map[string]string) Match {
	t.Helper()
	m, err := r.Reserve(namespace, podUID, server, game, attributes, 8, Limits{})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	return m
}

func names(matches []Match) []string {
	var out []string
	for _, m := range matches {
		out = append(out, m.Name())
	}
	return out
}

func TestAReservedMatchIsStartingOnItsPod(t *testing.T) {
	r, _ := newTestRegistry()

	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", map[string]string{"map": "cliffs"})

	if m.ID == "" || m.Name() != "skyduel-1" || m.State != Starting || m.MaxPlayers != 8 ||
		m.Namespace != ns || m.PodUID != "uid-a" || m.Server != "arena-a" || m.Attributes["map"] != "cliffs" {
		t.Errorf("Reserve() = %+v", m)
	}
	if other := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil); other.ID == m.ID {
		t.Errorf("two reservations share the id %q", m.ID)
	}
	if got := r.OnPod("uid-a"); got != 2 {
		t.Errorf("OnPod() = %d, want 2", got)
	}
	if got := r.Live(ns, "skyduel"); got != 2 {
		t.Errorf("Live() = %d, want 2", got)
	}
	if r.Reported("uid-a") {
		t.Error("a reservation counts as a report")
	}
}

func TestAReservationStopsAtPerServer(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported("id-1", "skyduel", 1)}})
	limits := Limits{PerServer: 2}

	if _, err := r.Reserve(ns, "uid-a", "arena-a", "skyduel", nil, 8, limits); err != nil {
		t.Fatalf("the second match on arena-a: %v", err)
	}
	if _, err := r.Reserve(ns, "uid-a", "arena-a", "tower", nil, 8, limits); !errors.Is(err, ErrServerFull) {
		t.Errorf("a third match on arena-a: err = %v, want ErrServerFull: the pending one counts", err)
	}
	if _, err := r.Reserve(ns, "uid-b", "arena-b", "skyduel", nil, 8, limits); err != nil {
		t.Errorf("a match on arena-b: %v", err)
	}
	if got := r.OnPod("uid-a"); got != 2 {
		t.Errorf("OnPod() = %d, want 2: a refused reservation holds nothing", got)
	}
}

func TestAReservationStopsAtMaxMatches(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported("id-1", "skyduel", 1)}})
	limits := Limits{MaxMatches: 2}

	if _, err := r.Reserve(ns, "uid-b", "arena-b", "skyduel", nil, 8, limits); err != nil {
		t.Fatalf("the second skyduel match: %v", err)
	}
	if _, err := r.Reserve(ns, "uid-c", "arena-c", "skyduel", nil, 8, limits); !errors.Is(err, ErrGameFull) {
		t.Errorf("a third skyduel match: err = %v, want ErrGameFull", err)
	}
	if _, err := r.Reserve(ns, "uid-c", "arena-c", "tower", nil, 8, limits); err != nil {
		t.Errorf("a tower match: %v", err)
	}
	if _, err := r.Reserve("elsewhere", "uid-x", "arena-x", "skyduel", nil, 8, limits); err != nil {
		t.Errorf("a skyduel match in another namespace: %v", err)
	}
	if _, err := r.Reserve(ns, "uid-b", "arena-b", "skyduel", nil, 8,
		Limits{PerServer: 1, MaxMatches: 2}); !errors.Is(err, ErrGameFull) {
		t.Errorf("both limits reached: err = %v, want ErrGameFull, the one that ends the request", err)
	}
}

func TestConcurrentReservationsKeepTheirLimits(t *testing.T) {
	r, _ := newTestRegistry()
	const tries = 32
	var wg sync.WaitGroup
	var onePod, game atomic.Int32
	for i := range tries {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := r.Reserve(ns, "uid-a", "arena-a", "skyduel", nil, 8, Limits{PerServer: 1}); err == nil {
				onePod.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			pod := fmt.Sprintf("uid-%d", i)
			if _, err := r.Reserve(ns, pod, pod, "tower", nil, 8, Limits{MaxMatches: 3}); err == nil {
				game.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := onePod.Load(); got != 1 {
		t.Errorf("%d reservations on arena-a at perServer 1, want 1", got)
	}
	if got := game.Load(); got != 3 {
		t.Errorf("%d tower reservations at maxMatches 3, want 3", got)
	}
}

func TestTheLowestFreeNumberIsMinted(t *testing.T) {
	r, _ := newTestRegistry()
	reserve := func(namespace, game string) Match {
		return mustReserve(t, r, namespace, "uid-a", "arena-a", game, nil)
	}

	first, second := reserve(ns, "skyduel"), reserve(ns, "skyduel")
	if first.Number != 1 || second.Number != 2 {
		t.Fatalf("numbers = %d, %d, want 1, 2", first.Number, second.Number)
	}
	r.Release(first.ID)
	if got := reserve(ns, "skyduel").Number; got != 1 {
		t.Errorf("number after releasing 1 = %d, want 1", got)
	}
	if got := reserve(ns, "tower").Number; got != 1 {
		t.Errorf("first number of another game = %d, want 1", got)
	}
	if got := reserve("elsewhere", "skyduel").Number; got != 1 {
		t.Errorf("first number in another namespace = %d, want 1", got)
	}
}

func TestANumberAServerReportedIsNotMintedAgain(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported("id-1", "skyduel", 1)}})

	if got := mustReserve(t, r, ns, "uid-b", "arena-b", "skyduel", nil).Number; got != 2 {
		t.Errorf("number = %d, want 2", got)
	}
}

func TestAReportReplacesThePodsMatches(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-b", "arena-b", Report{Matches: []Match{reported("id-other", "tower", 1)}})
	r.Report(ns, "uid-a", "arena-a", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("id-1", "skyduel", 1), reported("id-2", "skyduel", 2)},
	})

	update := reported("id-2", "skyduel", 2)
	update.State = Running
	update.Attributes = map[string]string{"map": "cliffs"}
	update.Namespace, update.Server, update.PodUID = "forged", "forged", "forged"
	r.Report(ns, "uid-a", "arena-a", Report{Games: []string{"tower"}, Matches: []Match{update}})

	if _, ok := r.Find(ns, "id-1"); ok {
		t.Error("a match the report no longer carries is still held")
	}
	got, ok := r.Find(ns, "id-2")
	if !ok || got.State != Running || got.Attributes["map"] != "cliffs" {
		t.Errorf("Find(id-2) = %+v, %v", got, ok)
	}
	if got.Namespace != ns || got.Server != "arena-a" || got.PodUID != "uid-a" {
		t.Errorf("identity came from the report: %+v", got)
	}
	if _, ok := r.Find(ns, "id-other"); !ok {
		t.Error("another pod's match was dropped")
	}
	if _, ok := r.Find("elsewhere", "id-2"); ok {
		t.Error("a match was found in a namespace it is not in")
	}
	if !r.Reported("uid-a") || r.Hosts("uid-a", "skyduel") || !r.Hosts("uid-a", "tower") {
		t.Error("the hosted games are not those of the last report")
	}
}

func TestAnUnchangedReportIsNotAChange(t *testing.T) {
	r, _ := newTestRegistry()
	first := reported("id-1", "skyduel", 1)
	first.Attributes = map[string]string{"map": "cliffs"}
	second := reported("id-2", "tower", 1)
	report := Report{Games: []string{"skyduel", "tower"}, Matches: []Match{first, second}}
	changed := func(podUID string, rep Report) bool {
		_, _, changed := r.Report(ns, podUID, "arena-a", rep)
		return changed
	}

	if !changed("uid-a", report) {
		t.Fatal("the first report of two matches is no change")
	}
	if changed("uid-a", report) {
		t.Error("the same report again is a change")
	}
	if changed("uid-a", Report{Games: []string{"tower", "skyduel"}, Matches: []Match{second, first}}) {
		t.Error("the same report in another order is a change")
	}
	if changed("uid-b", Report{}) {
		t.Error("an empty first report is a change")
	}

	pending := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	if changed("uid-a", report) {
		t.Error("a report that predates a reservation is a change")
	}
	r.Revoke(pending.ID)
	report.Matches = append(report.Matches, pending)
	if changed("uid-a", report) {
		t.Error("a report carrying a revoked id is a change")
	}
}

func TestAStateChangeIsAChange(t *testing.T) {
	base := func() Report {
		m := reported("id-1", "skyduel", 1)
		m.Attributes = map[string]string{"map": "cliffs"}
		return Report{Games: []string{"skyduel"}, Matches: []Match{m}}
	}
	for name, change := range map[string]func(*Report){
		"state":         func(r *Report) { r.Matches[0].State = Running },
		"attributes":    func(r *Report) { r.Matches[0].Attributes = map[string]string{"map": "caves"} },
		"max players":   func(r *Report) { r.Matches[0].MaxPlayers = 16 },
		"number":        func(r *Report) { r.Matches[0].Number = 2 },
		"match added":   func(r *Report) { r.Matches = append(r.Matches, reported("id-2", "skyduel", 2)) },
		"match removed": func(r *Report) { r.Matches = nil },
		"game added":    func(r *Report) { r.Games = append(r.Games, "tower") },
		"game removed":  func(r *Report) { r.Games = nil },
	} {
		r, _ := newTestRegistry()
		r.Report(ns, "uid-a", "arena-a", base())
		next := base()
		change(&next)

		if _, _, changed := r.Report(ns, "uid-a", "arena-a", next); !changed {
			t.Errorf("%s: no change", name)
		}
	}
}

func TestAChangeOfPlayersIsAChange(t *testing.T) {
	r, _ := newTestRegistry()
	changed := func(players ...string) bool {
		m := reported("id-1", "skyduel", 1)
		m.Players = players
		_, _, changed := r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{m}})
		return changed
	}
	changed("ada", "ben")

	if changed("ben", "ada") {
		t.Error("the same players in another order are a change")
	}
	for step, players := range [][]string{{"ada"}, {"cas"}, {"cas", "ada"}, nil} {
		if !changed(players...) {
			t.Errorf("step %d, %v: no change", step, players)
		}
	}
}

func TestAPendingMatchSurvivesAReportThatPredatesIt(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)

	r.Report(ns, "uid-a", "arena-a", Report{})
	if _, ok := r.Find(ns, m.ID); !ok {
		t.Fatal("a pending match was dropped by a report without it")
	}

	seen := m
	seen.State = Open
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{seen}})
	r.Report(ns, "uid-a", "arena-a", Report{})
	if got, ok := r.Find(ns, m.ID); !ok || got.State != Open {
		t.Fatalf("an unconfirmed match did not stay pending: %+v, %v", got, ok)
	}

	r.Confirm(m.ID)
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{seen}})
	if _, ok := r.Find(ns, m.ID); !ok {
		t.Fatal("a confirmed match the report carries was dropped")
	}
	r.Report(ns, "uid-a", "arena-a", Report{})
	if _, ok := r.Find(ns, m.ID); ok {
		t.Error("a confirmed match outlived a report without it")
	}
}

func TestAnIdAnotherPodHoldsIsDropped(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	r.Report(ns, "uid-b", "arena-b", Report{Matches: []Match{reported("id-b", "tower", 1)}})

	stolen := reported(m.ID, "skyduel", 7)
	revoked, heldElsewhere, _ := r.Report(ns, "uid-b", "arena-b",
		Report{Matches: []Match{stolen, reported("id-b", "tower", 1)}})

	if len(revoked) != 0 {
		t.Errorf("revoked = %v, want nothing", revoked)
	}
	if want := map[string]string{m.ID: "arena-a"}; !maps.Equal(heldElsewhere, want) {
		t.Errorf("held elsewhere = %v, want %v", heldElsewhere, want)
	}
	got, ok := r.Find(ns, m.ID)
	if !ok || got.PodUID != "uid-a" || got.Number != 1 {
		t.Errorf("Find() = %+v, %v, want the first pod's match", got, ok)
	}
	if got := r.OnPod("uid-b"); got != 1 {
		t.Errorf("OnPod(uid-b) = %d, want 1", got)
	}
}

func TestARevokedIdIsHandedBackAndNotStored(t *testing.T) {
	r, clock := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	r.Revoke(m.ID)
	if _, ok := r.Find(ns, m.ID); ok {
		t.Fatal("a revoked match is still held")
	}

	report := Report{Matches: []Match{m, reported("id-kept", "skyduel", 2)}}
	clock.Advance(RevokedFor - time.Second)
	if got, _, _ := r.Report(ns, "uid-a", "arena-a", report); !slices.Equal(got, []string{m.ID}) {
		t.Errorf("revoked = %v, want [%s]", got, m.ID)
	}
	if _, ok := r.Find(ns, m.ID); ok {
		t.Error("a revoked id was stored from a report")
	}
	if _, ok := r.Find(ns, "id-kept"); !ok {
		t.Error("the rest of the report was not stored")
	}

	clock.Advance(time.Second)
	if got, _, _ := r.Report(ns, "uid-a", "arena-a", report); len(got) != 0 {
		t.Errorf("revoked after RevokedFor = %v, want nothing", got)
	}
	if _, ok := r.Find(ns, m.ID); !ok {
		t.Error("the id was not stored again after RevokedFor")
	}
}

func TestReleasingOrConfirmingAnUnknownIdDoesNothing(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)

	r.Release("nobody")
	r.Confirm("nobody")

	if got := r.Matches(ns); len(got) != 1 || got[0].ID != m.ID {
		t.Errorf("Matches() = %+v", got)
	}
}

func TestForgettingAPodDropsItsMatchesAndItsReport(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("id-1", "skyduel", 1)},
	})
	mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	r.Report(ns, "uid-b", "arena-b", Report{Matches: []Match{reported("id-b", "tower", 1)}})

	r.Forget("uid-a")

	if r.Reported("uid-a") || r.Hosts("uid-a", "skyduel") || r.OnPod("uid-a") != 0 || r.Live(ns, "skyduel") != 0 {
		t.Error("something of the forgotten pod is left")
	}
	if !r.Reported("uid-b") || r.OnPod("uid-b") != 1 {
		t.Error("another pod was forgotten too")
	}
}

func TestMatchesAreSortedByNameThenId(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{
		reported("id-3", "tower", 1),
		reported("id-2", "skyduel", 2),
	}})
	r.Report(ns, "uid-b", "arena-b", Report{Matches: []Match{reported("id-1", "skyduel", 2)}})
	r.Report("elsewhere", "uid-c", "arena-c", Report{Matches: []Match{reported("id-0", "maze", 1)}})

	got := r.Matches(ns)

	if want := []string{"skyduel-2", "skyduel-2", "tower-1"}; !slices.Equal(names(got), want) {
		t.Fatalf("Matches() = %v, want %v", names(got), want)
	}
	if got[0].ID != "id-1" || got[1].ID != "id-2" {
		t.Errorf("equal names are ordered %s, %s, want id-1, id-2", got[0].ID, got[1].ID)
	}
}

func TestACallerCannotReachTheRegistryThroughSharedMapsOrSlices(t *testing.T) {
	r, _ := newTestRegistry()

	given := map[string]string{"map": "cliffs"}
	reserved := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", given)
	given["map"] = "changed"
	reserved.Attributes["map"] = "changed"

	games := []string{"skyduel"}
	sent := reported("id-1", "tower", 1)
	sent.Attributes = map[string]string{"map": "cliffs"}
	sent.Players = []string{"ada"}
	r.Report(ns, "uid-b", "arena-b", Report{Games: games, Matches: []Match{sent}})
	games[0] = "changed"
	sent.Attributes["map"] = "changed"
	sent.Players[0] = "changed"

	found, _ := r.Find(ns, "id-1")
	found.Attributes["map"] = "changed"
	found.Players[0] = "changed"
	for _, m := range r.Matches(ns) {
		m.Attributes["map"] = "changed"
		if len(m.Players) > 0 {
			m.Players[0] = "changed"
		}
	}

	for _, m := range r.Matches(ns) {
		if m.Attributes["map"] != "cliffs" {
			t.Errorf("%s has attributes %v", m.Name(), m.Attributes)
		}
		if m.ID == "id-1" && !slices.Equal(m.Players, []string{"ada"}) {
			t.Errorf("%s has players %v", m.Name(), m.Players)
		}
	}
	if !r.Hosts("uid-b", "skyduel") {
		t.Error("the hosted games changed with the caller's slice")
	}
}

func refuseForHeap(r *Registry, podUID string, times int) {
	for range times {
		r.RefusedForHeap(podUID)
	}
}

func TestThreeHeapRefusalsExhaustAServer(t *testing.T) {
	r, _ := newTestRegistry()

	refuseForHeap(r, "uid-a", HeapRefusalLimit)

	if !r.HeapExhausted("uid-a") {
		t.Errorf("a server refused %d times is not exhausted", HeapRefusalLimit)
	}
	if r.HeapExhausted("uid-b") {
		t.Error("another pod's refusals exhausted this one")
	}
}

func TestTwoHeapRefusalsAreNotYetExhaustion(t *testing.T) {
	r, _ := newTestRegistry()

	refuseForHeap(r, "uid-a", HeapRefusalLimit-1)

	if r.HeapExhausted("uid-a") {
		t.Errorf("%d refusals exhausted the server", HeapRefusalLimit-1)
	}
}

func TestAnAcceptedOrderEndsTheExhaustion(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	refuseForHeap(r, "uid-a", HeapRefusalLimit)

	r.Confirm(m.ID)

	if r.HeapExhausted("uid-a") {
		t.Error("the server is still exhausted after it took an order")
	}
	refuseForHeap(r, "uid-a", HeapRefusalLimit-1)
	if r.HeapExhausted("uid-a") {
		t.Error("the refusals before the accepted order still count")
	}
}

func TestOnlyAnAcceptedOrderResetsTheRefusals(t *testing.T) {
	steps := map[string]func(r *Registry, m Match){
		"Reserve": func(r *Registry, _ Match) {
			if _, err := r.Reserve(ns, "uid-a", "arena-a", "tower", nil, 8, Limits{}); err != nil {
				t.Fatalf("Reserve: %v", err)
			}
		},
		"Report": func(r *Registry, m Match) {
			r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported(m.ID, "skyduel", 1)}})
		},
		"Release": func(r *Registry, m Match) { r.Release(m.ID) },
		"Revoke":  func(r *Registry, m Match) { r.Revoke(m.ID) },
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			r, _ := newTestRegistry()
			m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
			refuseForHeap(r, "uid-a", HeapRefusalLimit)

			step(r, m)

			if !r.HeapExhausted("uid-a") {
				t.Errorf("%s reset the refusals", name)
			}
		})
	}
}

func TestAForgottenPodStartsWithNoRefusals(t *testing.T) {
	r, _ := newTestRegistry()
	refuseForHeap(r, "uid-a", HeapRefusalLimit)

	r.Forget("uid-a")

	if r.HeapExhausted("uid-a") {
		t.Error("a forgotten pod is still exhausted")
	}
	refuseForHeap(r, "uid-a", HeapRefusalLimit-1)
	if r.HeapExhausted("uid-a") {
		t.Error("the refusals before Forget still count")
	}
}

func TestIdleForIsFalseBeforeTheFirstReport(t *testing.T) {
	r, clock := newTestRegistry()

	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true for a pod that never reported")
	}
	clock.Advance(time.Hour)
	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true for a pod that never reported, an hour on")
	}
}

func TestIdleForCountsFromTheFirstReport(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{Games: []string{"skyduel"}})

	clock.Advance(45 * time.Second)

	if got, ok := r.IdleFor("uid-a"); !ok || got != 45*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 45s, true", got, ok)
	}
	clock.Advance(15 * time.Second)
	r.Report(ns, "uid-a", "arena-a", Report{Games: []string{"skyduel"}})
	if got, ok := r.IdleFor("uid-a"); !ok || got != time.Minute {
		t.Errorf("IdleFor() after a second empty report = %v, %v, want 1m, true", got, ok)
	}
}

func TestIdleForCountsFromTheLastMatchLeaving(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported("m1", "skyduel", 1)}})
	clock.Advance(10 * time.Minute)
	if _, ok := r.IdleFor("uid-a"); ok {
		t.Fatal("IdleFor is true while the pod runs a match")
	}

	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(30 * time.Second)

	if got, ok := r.IdleFor("uid-a"); !ok || got != 30*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 30s, true", got, ok)
	}
}

func TestAMatchReportedAgainEndsTheIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(time.Minute)

	r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported("m1", "skyduel", 1)}})

	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true while the pod runs a match")
	}
}

func TestIdleForIsFalseWhileAnOrderedMatchIsPending(t *testing.T) {
	r, clock := newTestRegistry()
	mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)

	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true for an unreported pod with an ordered match")
	}
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(time.Minute)
	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true while an ordered match is pending")
	}
}

func TestAReleasedOrderRestartsTheIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(10 * time.Minute)
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	if _, ok := r.IdleFor("uid-a"); ok {
		t.Fatal("IdleFor is true while an ordered match is pending")
	}
	clock.Advance(time.Minute)

	r.Release(m.ID)
	clock.Advance(20 * time.Second)

	if got, ok := r.IdleFor("uid-a"); !ok || got != 20*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 20s, true", got, ok)
	}
}

func TestARevokedOrderRestartsTheIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(10 * time.Minute)
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	clock.Advance(time.Minute)

	r.Revoke(m.ID)
	clock.Advance(20 * time.Second)

	if got, ok := r.IdleFor("uid-a"); !ok || got != 20*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 20s, true", got, ok)
	}
}

func TestAReleasedOrderOnAnUnreportedPodStaysFalse(t *testing.T) {
	r, clock := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)

	r.Release(m.ID)
	clock.Advance(time.Minute)

	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true for a pod that never reported")
	}
}

func TestAReportedRevokedMatchLeavesThePodIdle(t *testing.T) {
	r, clock := newTestRegistry()
	r.Revoke("m1")
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(time.Minute)

	toEnd, _, _ := r.Report(ns, "uid-a", "arena-a", Report{Matches: []Match{reported("m1", "skyduel", 1)}})

	if !slices.Equal(toEnd, []string{"m1"}) {
		t.Fatalf("toEnd = %v", toEnd)
	}
	if got, ok := r.IdleFor("uid-a"); !ok || got != time.Minute {
		t.Errorf("IdleFor() = %v, %v, want 1m, true: a match the pod must end is not one it holds", got, ok)
	}
}

func TestForgettingAPodDropsItsIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(time.Minute)

	r.Forget("uid-a")

	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true for a forgotten pod")
	}
	clock.Advance(time.Minute)
	r.Report(ns, "uid-a", "arena-a", Report{})
	clock.Advance(5 * time.Second)
	if got, ok := r.IdleFor("uid-a"); !ok || got != 5*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 5s, true", got, ok)
	}
}
