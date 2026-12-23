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
	m, err := r.Reserve(namespace, podUID, server, "arena", game, attributes, 8, Limits{})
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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("id-1", "skyduel", 1)}})
	limits := Limits{PerServer: 2}

	if _, err := r.Reserve(ns, "uid-a", "arena-a", "arena", "skyduel", nil, 8, limits); err != nil {
		t.Fatalf("the second match on arena-a: %v", err)
	}
	if _, err := r.Reserve(ns, "uid-a", "arena-a", "arena", "tower", nil, 8, limits); !errors.Is(err, ErrServerFull) {
		t.Errorf("a third match on arena-a: err = %v, want ErrServerFull: the pending one counts", err)
	}
	if _, err := r.Reserve(ns, "uid-b", "arena-b", "arena", "skyduel", nil, 8, limits); err != nil {
		t.Errorf("a match on arena-b: %v", err)
	}
	if got := r.OnPod("uid-a"); got != 2 {
		t.Errorf("OnPod() = %d, want 2: a refused reservation holds nothing", got)
	}
}

func TestAReservationStopsAtMaxMatches(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("id-1", "skyduel", 1)}})
	limits := Limits{MaxMatches: 2}

	if _, err := r.Reserve(ns, "uid-b", "arena-b", "arena", "skyduel", nil, 8, limits); err != nil {
		t.Fatalf("the second skyduel match: %v", err)
	}
	if _, err := r.Reserve(ns, "uid-c", "arena-c", "arena", "skyduel", nil, 8, limits); !errors.Is(err, ErrGameFull) {
		t.Errorf("a third skyduel match: err = %v, want ErrGameFull", err)
	}
	if _, err := r.Reserve(ns, "uid-c", "arena-c", "arena", "tower", nil, 8, limits); err != nil {
		t.Errorf("a tower match: %v", err)
	}
	if _, err := r.Reserve("elsewhere", "uid-x", "arena-x", "arena", "skyduel", nil, 8, limits); err != nil {
		t.Errorf("a skyduel match in another namespace: %v", err)
	}
	if _, err := r.Reserve(ns, "uid-b", "arena-b", "arena", "skyduel", nil, 8,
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
			if _, err := r.Reserve(ns, "uid-a", "arena-a", "arena", "skyduel", nil, 8, Limits{PerServer: 1}); err == nil {
				onePod.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			pod := fmt.Sprintf("uid-%d", i)
			if _, err := r.Reserve(ns, pod, pod, "arena", "tower", nil, 8, Limits{MaxMatches: 3}); err == nil {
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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("id-1", "skyduel", 1)}})

	if got := mustReserve(t, r, ns, "uid-b", "arena-b", "skyduel", nil).Number; got != 2 {
		t.Errorf("number = %d, want 2", got)
	}
}

func TestAReportReplacesThePodsMatches(t *testing.T) {
	r, _ := newTestRegistry()
	r.Report(ns, "uid-b", "arena-b", "arena", Report{Matches: []Match{reported("id-other", "tower", 1)}})
	r.Report(ns, "uid-a", "arena-a", "arena", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("id-1", "skyduel", 1), reported("id-2", "skyduel", 2)},
	})

	update := reported("id-2", "skyduel", 2)
	update.State = Running
	update.Attributes = map[string]string{"map": "cliffs"}
	update.Namespace, update.Server, update.PodUID = "forged", "forged", "forged"
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Games: []string{"tower"}, Matches: []Match{update}})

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
		_, _, changed := r.Report(ns, podUID, "arena-a", "arena", rep)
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
		r.Report(ns, "uid-a", "arena-a", "arena", base())
		next := base()
		change(&next)

		if _, _, changed := r.Report(ns, "uid-a", "arena-a", "arena", next); !changed {
			t.Errorf("%s: no change", name)
		}
	}
}

func TestAChangeOfPlayersIsAChange(t *testing.T) {
	r, _ := newTestRegistry()
	changed := func(players ...string) bool {
		m := reported("id-1", "skyduel", 1)
		m.Players = players
		_, _, changed := r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{m}})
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

func TestAReportThatOnlyChangesBeyondSeatsIsAChange(t *testing.T) {
	r, _ := newTestRegistry()
	changed := func(beyond ...string) bool {
		m := reported("id-1", "skyduel", 1)
		m.Players = []string{"ada"}
		m.Beyond = beyond
		_, _, changed := r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{m}})
		return changed
	}
	changed("ben", "cas")

	if changed("cas", "ben") {
		t.Error("the same places beyond the seats in another order are a change")
	}
	for step, beyond := range [][]string{{"ben"}, {"dan"}, {"dan", "ben"}, nil} {
		if !changed(beyond...) {
			t.Errorf("step %d, %v: no change", step, beyond)
		}
	}
}

func TestAPendingMatchSurvivesAReportThatPredatesIt(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)

	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	if _, ok := r.Find(ns, m.ID); !ok {
		t.Fatal("a pending match was dropped by a report without it")
	}

	seen := m
	seen.State = Open
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen}})
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	if got, ok := r.Find(ns, m.ID); !ok || got.State != Open {
		t.Fatalf("an unconfirmed match did not stay pending: %+v, %v", got, ok)
	}

	r.Confirm(m.ID)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen}})
	if _, ok := r.Find(ns, m.ID); !ok {
		t.Fatal("a confirmed match the report carries was dropped")
	}
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	if _, ok := r.Find(ns, m.ID); ok {
		t.Error("a confirmed match outlived a report without it")
	}
}

func TestAnIdAnotherPodHoldsIsDropped(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	r.Report(ns, "uid-b", "arena-b", "arena", Report{Matches: []Match{reported("id-b", "tower", 1)}})

	stolen := reported(m.ID, "skyduel", 7)
	revoked, heldElsewhere, _ := r.Report(ns, "uid-b", "arena-b", "arena",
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
	if got, _, _ := r.Report(ns, "uid-a", "arena-a", "arena", report); !slices.Equal(got, []string{m.ID}) {
		t.Errorf("revoked = %v, want [%s]", got, m.ID)
	}
	if _, ok := r.Find(ns, m.ID); ok {
		t.Error("a revoked id was stored from a report")
	}
	if _, ok := r.Find(ns, "id-kept"); !ok {
		t.Error("the rest of the report was not stored")
	}

	clock.Advance(time.Second)
	if got, _, _ := r.Report(ns, "uid-a", "arena-a", "arena", report); len(got) != 0 {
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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("id-1", "skyduel", 1)},
	})
	mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	r.Report(ns, "uid-b", "arena-b", "arena", Report{Matches: []Match{reported("id-b", "tower", 1)}})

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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{
		reported("id-3", "tower", 1),
		reported("id-2", "skyduel", 2),
	}})
	r.Report(ns, "uid-b", "arena-b", "arena", Report{Matches: []Match{reported("id-1", "skyduel", 2)}})
	r.Report("elsewhere", "uid-c", "arena-c", "arena", Report{Matches: []Match{reported("id-0", "maze", 1)}})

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
	sent.Beyond = []string{"ben"}
	r.Report(ns, "uid-b", "arena-b", "arena", Report{Games: games, Matches: []Match{sent}})
	games[0] = "changed"
	sent.Attributes["map"] = "changed"
	sent.Players[0] = "changed"
	sent.Beyond[0] = "changed"

	found, _ := r.Find(ns, "id-1")
	found.Attributes["map"] = "changed"
	found.Players[0] = "changed"
	found.Beyond[0] = "changed"
	for _, m := range r.Matches(ns) {
		m.Attributes["map"] = "changed"
		if len(m.Players) > 0 {
			m.Players[0] = "changed"
		}
		if len(m.Beyond) > 0 {
			m.Beyond[0] = "changed"
		}
	}

	for _, m := range r.Matches(ns) {
		if m.Attributes["map"] != "cliffs" {
			t.Errorf("%s has attributes %v", m.Name(), m.Attributes)
		}
		if m.ID == "id-1" && !slices.Equal(m.Players, []string{"ada"}) {
			t.Errorf("%s has players %v", m.Name(), m.Players)
		}
		if m.ID == "id-1" && !slices.Equal(m.Beyond, []string{"ben"}) {
			t.Errorf("%s has beyond seats %v", m.Name(), m.Beyond)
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
			if _, err := r.Reserve(ns, "uid-a", "arena-a", "arena", "tower", nil, 8, Limits{}); err != nil {
				t.Fatalf("Reserve: %v", err)
			}
		},
		"Report": func(r *Registry, m Match) {
			r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported(m.ID, "skyduel", 1)}})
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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Games: []string{"skyduel"}})

	clock.Advance(45 * time.Second)

	if got, ok := r.IdleFor("uid-a"); !ok || got != 45*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 45s, true", got, ok)
	}
	clock.Advance(15 * time.Second)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Games: []string{"skyduel"}})
	if got, ok := r.IdleFor("uid-a"); !ok || got != time.Minute {
		t.Errorf("IdleFor() after a second empty report = %v, %v, want 1m, true", got, ok)
	}
}

func TestIdleForCountsFromTheLastMatchLeaving(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})
	clock.Advance(10 * time.Minute)
	if _, ok := r.IdleFor("uid-a"); ok {
		t.Fatal("IdleFor is true while the pod runs a match")
	}

	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	clock.Advance(30 * time.Second)

	if got, ok := r.IdleFor("uid-a"); !ok || got != 30*time.Second {
		t.Errorf("IdleFor() = %v, %v, want 30s, true", got, ok)
	}
}

func TestAMatchReportedAgainEndsTheIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	clock.Advance(time.Minute)

	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})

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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	clock.Advance(time.Minute)
	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true while an ordered match is pending")
	}
}

func TestAReleasedOrderRestartsTheIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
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
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	clock.Advance(time.Minute)

	toEnd, _, _ := r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})

	if !slices.Equal(toEnd, []string{"m1"}) {
		t.Fatalf("toEnd = %v", toEnd)
	}
	if got, ok := r.IdleFor("uid-a"); !ok || got != time.Minute {
		t.Errorf("IdleFor() = %v, %v, want 1m, true: a match the pod must end is not one it holds", got, ok)
	}
}

func TestForgettingAPodDropsItsIdleTime(t *testing.T) {
	r, clock := newTestRegistry()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	clock.Advance(time.Minute)

	r.Forget("uid-a")

	if _, ok := r.IdleFor("uid-a"); ok {
		t.Error("IdleFor is true for a forgotten pod")
	}
	clock.Advance(time.Minute)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	if _, ok := r.IdleFor("uid-a"); ok || r.Reported("uid-a") {
		t.Error("a forgotten pod's late report counts as its first")
	}
}

type recorder struct {
	mu     sync.Mutex
	events []string
	groups []string
}

func (o *recorder) MatchStarted(m Match) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, "started "+m.Name())
	o.groups = append(o.groups, m.Group)
}

func (o *recorder) MatchEnded(m Match, reason EndReason) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, fmt.Sprintf("ended %s: %s", m.Name(), reason))
	o.groups = append(o.groups, m.Group)
}

func (o *recorder) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	got := o.events
	o.events = nil
	return got
}

func observed() (*Registry, *recorder) {
	r, _ := newTestRegistry()
	o := &recorder{}
	r.Observe(o)
	return r, o
}

func confirmed(t *testing.T, r *Registry, podUID, server, game string) Match {
	t.Helper()
	m := mustReserve(t, r, ns, podUID, server, game, nil)
	r.Confirm(m.ID)
	return m
}

func expectEvents(t *testing.T, o *recorder, step string, want ...string) {
	t.Helper()
	if got := o.take(); !slices.Equal(got, want) {
		t.Errorf("%s: events = %q, want %q", step, got, want)
	}
}

func TestAConfirmedMatchStartsOnce(t *testing.T) {
	r, o := observed()

	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	expectEvents(t, o, "Reserve")
	r.Confirm(m.ID)
	expectEvents(t, o, "Confirm", "started skyduel-1")

	r.Confirm(m.ID)
	seen := m
	seen.State = Open
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen}})
	expectEvents(t, o, "a second Confirm and a report carrying it")
}

func TestAnAdoptedMatchStartsNoEvent(t *testing.T) {
	r, o := observed()

	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})
	r.Confirm("m1")

	expectEvents(t, o, "adopting a reported match")
}

func TestAMatchMissingFromTheNextReportEndedAsFinished(t *testing.T) {
	r, o := observed()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})
	m := confirmed(t, r, "uid-a", "arena-a", "tower")
	o.take()

	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported(m.ID, "tower", 1)}})
	expectEvents(t, o, "a report without the adopted match", "ended skyduel-1: finished")

	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	expectEvents(t, o, "a report without the ordered match", "ended tower-1: finished")
}

func TestMarkedByRequestGoneWithTheReport(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRequested)
	expectEvents(t, o, "Ending")
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})
	expectEvents(t, o, "the report without it", "ended skyduel-1: ended by request")

	r.Release(m.ID)
	expectEvents(t, o, "the Release after the report")
}

func TestAMarkSurvivesAReportThatStillCarriesTheMatch(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	r.Ending(m.ID, EndRequested)
	o.take()

	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported(m.ID, "skyduel", 1)}})
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "two reports", "ended skyduel-1: ended by request")
}

func TestMarkedRetiredGoneWithTheReport(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRetired)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "the report without it", "ended skyduel-1: retired")
}

// A start that listed the pod before the orphan sweep forgot it would leave a
// match nobody reports and nothing removes.
func TestAForgottenPodTakesNoReservation(t *testing.T) {
	r, _ := newTestRegistry()
	r.Forget("uid-a")

	if _, err := r.Reserve(ns, "uid-a", "arena-a", "arena", "skyduel", nil, 8, Limits{}); !errors.Is(err, ErrServerGone) {
		t.Errorf("Reserve = %v, want ErrServerGone", err)
	}
	if n := r.Live(ns, "skyduel"); n != 0 {
		t.Errorf("Live = %d, want nothing held for a forgotten pod", n)
	}
}

func TestMarkedNamesThePodsMatchesWithThatReasonStanding(t *testing.T) {
	r, _ := newTestRegistry()
	first := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	second := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	requested := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	withdrawn := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	elsewhere := confirmed(t, r, "uid-b", "arena-b", "tower")
	for _, m := range []Match{second, first, withdrawn, elsewhere} {
		r.Ending(m.ID, EndRetired)
	}
	r.Ending(second.ID, EndRequested)
	r.Ending(requested.ID, EndRequested)
	r.Unmark(withdrawn.ID, EndRetired)

	if got, want := r.Marked("uid-a", EndRetired), []string{first.ID, second.ID}; !slices.Equal(got, want) {
		t.Errorf("Marked = %v, want %v", got, want)
	}
}

func TestAReleasedMatchEndedByRequestOrByItsMark(t *testing.T) {
	r, o := observed()
	plain := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	retired := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	r.Ending(retired.ID, EndRetired)
	o.take()

	r.Release(plain.ID)
	r.Release(retired.ID)
	r.Release(retired.ID)

	expectEvents(t, o, "Release", "ended skyduel-1: ended by request", "ended skyduel-2: retired")
}

func TestAForgottenPodLosesItsMatchesAsServerLost(t *testing.T) {
	r, o := observed()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported("m1", "skyduel", 1)}})
	retired := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	r.Ending(retired.ID, EndRetired)
	mustReserve(t, r, ns, "uid-a", "arena-a", "tower", nil)
	confirmed(t, r, "uid-b", "arena-b", "tower")
	o.take()

	r.Forget("uid-a")

	expectEvents(t, o, "Forget", "ended skyduel-1: server lost", "ended skyduel-2: server lost")
}

func TestAForgottenPodsReportAdoptsNothingAndIsToldToEndWhatItLists(t *testing.T) {
	r, o := observed()
	r.Report(ns, "uid-a", "arena-a", "arena", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("m1", "skyduel", 1)},
	})
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()
	r.Forget("uid-a")
	expectEvents(t, o, "Forget", "ended skyduel-1: server lost", "ended skyduel-2: server lost")

	toEnd, heldElsewhere, changed := r.Report(ns, "uid-a", "arena-a", "arena", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("m1", "skyduel", 1), reported(m.ID, "skyduel", 2)},
	})
	r.Forget("uid-a")

	if want := []string{"m1", m.ID}; !slices.Equal(toEnd, want) {
		t.Errorf("toEnd = %v, want %v", toEnd, want)
	}
	if heldElsewhere != nil || changed {
		t.Errorf("heldElsewhere = %v, changed = %v, want nil, false", heldElsewhere, changed)
	}
	if got := r.Matches(ns); len(got) != 0 {
		t.Errorf("matches = %+v, want none adopted", got)
	}
	if _, idle := r.IdleFor("uid-a"); r.Reported("uid-a") || r.Hosts("uid-a", "skyduel") || idle {
		t.Error("the forgotten pod's report was stored")
	}
	expectEvents(t, o, "the late report and the second Forget")
}

func TestANewPodOfTheSameServerNameReportsNormally(t *testing.T) {
	r, o := observed()
	confirmed(t, r, "uid-a", "arena-a", "skyduel")
	r.Forget("uid-a")
	o.take()

	toEnd, _, changed := r.Report(ns, "uid-a2", "arena-a", "arena", Report{
		Games:   []string{"skyduel"},
		Matches: []Match{reported("m1", "skyduel", 1)},
	})

	if toEnd != nil || !changed {
		t.Errorf("toEnd = %v, changed = %v, want nil, true", toEnd, changed)
	}
	if !r.Reported("uid-a2") || !r.Hosts("uid-a2", "skyduel") || r.OnPod("uid-a2") != 1 {
		t.Error("the new pod's report was not stored")
	}
	expectEvents(t, o, "the new pod's report")
}

func TestTheForgottenPodsAreBounded(t *testing.T) {
	stored := func(r *Registry, podUID string) bool {
		r.Report(ns, podUID, "arena", "arena", Report{Matches: []Match{reported("m-"+podUID, "skyduel", 1)}})
		return r.OnPod(podUID) == 1
	}
	t.Run("by time", func(t *testing.T) {
		r, clock := newTestRegistry()
		r.Forget("uid-a")
		clock.Advance(forgottenFor - time.Second)
		if stored(r, "uid-a") {
			t.Fatal("a pod forgotten moments before the bound reports normally")
		}
		clock.Advance(time.Second)
		if !stored(r, "uid-a") {
			t.Error("a pod forgotten for forgottenFor is still refused")
		}
	})
	t.Run("by count", func(t *testing.T) {
		r, clock := newTestRegistry()
		for i := range forgottenMax + 1 {
			r.Forget(fmt.Sprintf("uid-%d", i))
			clock.Advance(time.Millisecond)
		}
		if n := len(r.forgotten); n != forgottenMax {
			t.Errorf("%d pods remembered, want %d", n, forgottenMax)
		}
		if !stored(r, "uid-0") {
			t.Error("the oldest forgotten pod is still refused")
		}
		if stored(r, "uid-1") {
			t.Error("the second oldest forgotten pod reports normally")
		}
	})
}

func TestAnUnconfirmedMatchEndsSilently(t *testing.T) {
	for name, end := range map[string]func(r *Registry, m Match){
		"Release": func(r *Registry, m Match) { r.Release(m.ID) },
		"Revoke":  func(r *Registry, m Match) { r.Revoke(m.ID) },
		"Forget":  func(r *Registry, m Match) { r.Forget(m.PodUID) },
		"Report":  func(r *Registry, m Match) { r.Report(ns, m.PodUID, m.Server, "arena", Report{}) },
	} {
		t.Run(name, func(t *testing.T) {
			r, o := observed()
			m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
			r.Ending(m.ID, EndRequested)

			end(r, m)

			expectEvents(t, o, name)
		})
	}
}

func TestASecondMarkDoesNotReplaceTheFirst(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRetired)
	r.Ending(m.ID, EndRequested)
	r.Ending("nobody", EndRequested)
	r.Release(m.ID)

	expectEvents(t, o, "Release", "ended skyduel-1: retired")
}

func TestTwoMarksByRequestOneWithdrawnStillByRequest(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRequested)
	r.Ending(m.ID, EndRequested)
	r.Unmark(m.ID, EndRequested)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "the report without it", "ended skyduel-1: ended by request")
}

func TestAWithdrawnMarkLeavesTheNextEndFinished(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRequested)
	r.Unmark(m.ID, EndRequested)
	r.Unmark(m.ID, EndRequested)
	r.Unmark("nobody", EndRequested)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "the report without it", "ended skyduel-1: finished")
}

func TestAWithdrawnMarkStaysWithdrawnAcrossAReport(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRequested)
	r.Ending(m.ID, EndRequested)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{reported(m.ID, "skyduel", 1)}})
	r.Unmark(m.ID, EndRequested)
	r.Unmark(m.ID, EndRequested)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "the report without it", "ended skyduel-1: finished")
}

func TestAMatchEndsForTheFirstReasonStillMarked(t *testing.T) {
	for name, c := range map[string]struct {
		withdrawn []EndReason
		want      EndReason
	}{
		"the request withdrawn":    {[]EndReason{EndRequested}, EndRetired},
		"both standing":            {nil, EndRequested},
		"the retirement withdrawn": {[]EndReason{EndRetired}, EndRequested},
		"both withdrawn":           {[]EndReason{EndRequested, EndRetired}, EndFinished},
	} {
		t.Run(name, func(t *testing.T) {
			r, o := observed()
			m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
			o.take()

			r.Ending(m.ID, EndRequested)
			r.Ending(m.ID, EndRetired)
			for _, reason := range c.withdrawn {
				r.Unmark(m.ID, reason)
			}
			r.Report(ns, "uid-a", "arena-a", "arena", Report{})

			expectEvents(t, o, "the report without it", "ended skyduel-1: "+string(c.want))
		})
	}
}

func TestAMarkOfAnotherReasonIsNotWithdrawnByTheWrongReason(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndRetired)
	r.Ending(m.ID, EndRequested)
	r.Unmark(m.ID, EndRequested)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "the report without it", "ended skyduel-1: retired")
}

type reentrant struct {
	r    *Registry
	seen []int
}

func (o *reentrant) MatchStarted(m Match) { o.seen = append(o.seen, len(o.r.Matches(m.Namespace))) }

func (o *reentrant) MatchEnded(m Match, _ EndReason) {
	o.seen = append(o.seen, len(o.r.Matches(m.Namespace)))
	o.r.Release(m.ID)
}

func TestTheObserverIsCalledOutsideTheLock(t *testing.T) {
	r, _ := newTestRegistry()
	o := &reentrant{r: r}
	r.Observe(o)

	done := make(chan struct{})
	go func() {
		defer close(done)
		m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
		r.Confirm(m.ID)
		r.Release(m.ID)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the observer deadlocked on the registry")
	}

	if want := []int{1, 0}; !slices.Equal(o.seen, want) {
		t.Errorf("the observer saw %v matches, want %v", o.seen, want)
	}
}

type hooked struct {
	recorder
	onStart func(m Match)
}

func (o *hooked) MatchStarted(m Match) {
	o.recorder.MatchStarted(m)
	o.onStart(m)
}

func TestEventsQueuedDuringADeliveryAreDeliveredBeforeItReturns(t *testing.T) {
	r, _ := newTestRegistry()
	m2 := confirmed(t, r, "uid-b", "arena-b", "tower")
	m1 := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	o := &hooked{onStart: func(m Match) {
		if m.ID == m1.ID {
			r.Release(m2.ID)
		}
	}}
	r.Observe(o)

	r.Confirm(m1.ID)

	expectEvents(t, &o.recorder, "Confirm", "started skyduel-1", "ended tower-1: ended by request")
}

func TestASecondCallersEventsWaitForTheFirstDelivery(t *testing.T) {
	r, _ := newTestRegistry()
	m2 := confirmed(t, r, "uid-b", "arena-b", "tower")
	m1 := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	inside, proceed := make(chan struct{}), make(chan struct{})
	o := &hooked{onStart: func(Match) {
		close(inside)
		<-proceed
	}}
	r.Observe(o)

	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Confirm(m1.ID)
	}()
	select {
	case <-inside:
	case <-time.After(5 * time.Second):
		t.Fatal("the observer never heard of the first match")
	}
	r.Release(m2.ID)
	expectEvents(t, &o.recorder, "while the first delivery is blocked", "started skyduel-1")

	close(proceed)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the first delivery never returned")
	}
	expectEvents(t, &o.recorder, "after the first delivery", "ended tower-1: ended by request")
}

func TestNoObserverHearsNothing(t *testing.T) {
	r, o := observed()
	r.Observe(nil)

	confirmed(t, r, "uid-a", "arena-a", "skyduel")
	r.Forget("uid-a")

	expectEvents(t, o, "after Observe(nil)")
}

func TestTheGroupTravelsWithTheMatch(t *testing.T) {
	r, o := observed()

	m, err := r.Reserve(ns, "uid-a", "arena-a", "duels", "skyduel", nil, 8, Limits{})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if m.Group != "duels" {
		t.Errorf("Reserve().Group = %q, want duels", m.Group)
	}
	r.Confirm(m.ID)

	forged := reported("m2", "tower", 1)
	forged.Group = "forged"
	r.Report(ns, "uid-b", "arena-b", "towers", Report{Matches: []Match{forged}})
	if got, _ := r.Find(ns, "m2"); got.Group != "towers" {
		t.Errorf("an adopted match has the group %q, want towers", got.Group)
	}
	r.Forget("uid-b")

	if want := []string{"duels", "towers"}; !slices.Equal(o.groups, want) {
		t.Errorf("the observer saw the groups %v, want %v", o.groups, want)
	}
}

func TestSinceIsWhenTheRegistryFirstHeldIt(t *testing.T) {
	r, clock := newTestRegistry()
	t0 := clock.now
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	clock.Advance(time.Minute)
	r.Confirm(m.ID)
	seen := m
	seen.State, seen.Since = Open, time.Time{}
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen}})

	if got, _ := r.Find(ns, m.ID); !got.Since.Equal(t0) {
		t.Errorf("Since = %v, want the reservation's %v", got.Since, t0)
	}

	clock.Advance(time.Minute)
	t2 := clock.now
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen, reported("m2", "skyduel", 2)}})
	if got, _ := r.Find(ns, "m2"); !got.Since.Equal(t2) {
		t.Errorf("Since of an adopted match = %v, want its first report's %v", got.Since, t2)
	}
	clock.Advance(time.Minute)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen, reported("m2", "skyduel", 2)}})
	if got, _ := r.Find(ns, "m2"); !got.Since.Equal(t2) {
		t.Errorf("Since after a second report = %v, want still %v", got.Since, t2)
	}
}

func TestEndStandingSeesAnyMark(t *testing.T) {
	r, _ := newTestRegistry()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")

	if r.EndStanding(m.ID) {
		t.Error("EndStanding = true before any mark")
	}
	for _, reason := range []EndReason{EndRequested, EndRetired, EndSurplus} {
		r.Ending(m.ID, reason)
		if !r.EndStanding(m.ID) {
			t.Errorf("EndStanding = false with a %s mark", reason)
		}
		r.Unmark(m.ID, reason)
		if r.EndStanding(m.ID) {
			t.Errorf("EndStanding = true after the %s mark was taken back", reason)
		}
	}
	if r.EndStanding("no-such-match") {
		t.Error("EndStanding = true for a match the registry does not hold")
	}
}

func TestPendingLastsUntilTheServerTakesTheMatch(t *testing.T) {
	r, _ := newTestRegistry()
	m := mustReserve(t, r, ns, "uid-a", "arena-a", "skyduel", nil)
	if !r.Pending(m.ID) {
		t.Error("Pending = false for an ordered match")
	}
	seen := m
	seen.State = Open
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen}})
	if !r.Pending(m.ID) {
		t.Error("Pending = false once reported, before the order was answered")
	}
	r.Confirm(m.ID)
	if r.Pending(m.ID) {
		t.Error("Pending = true after Confirm")
	}
	reported := reported("m2", "skyduel", 2)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{Matches: []Match{seen, reported}})
	if r.Pending("m2") {
		t.Error("Pending = true for a match only reported")
	}
	if r.Pending("no-such-match") {
		t.Error("Pending = true for a match the registry does not hold")
	}
}

func TestObserversHearEveryCallInOrder(t *testing.T) {
	var heard []string
	first, second := &recorder{}, &recorder{}
	o := Observers{orderOf{first, "first", &heard}, orderOf{second, "second", &heard}}

	m := Match{ID: "m1", Game: "skyduel", Number: 1}
	o.MatchStarted(m)
	o.MatchEnded(m, EndSurplus)

	want := []string{"first", "second", "first", "second"}
	if !slices.Equal(heard, want) {
		t.Errorf("order = %v, want %v", heard, want)
	}
	for _, r := range []*recorder{first, second} {
		expectEvents(t, r, "both calls", "started skyduel-1", "ended skyduel-1: surplus")
	}
}

type orderOf struct {
	*recorder
	name  string
	heard *[]string
}

func (o orderOf) MatchStarted(m Match) {
	*o.heard = append(*o.heard, o.name)
	o.recorder.MatchStarted(m)
}

func (o orderOf) MatchEnded(m Match, reason EndReason) {
	*o.heard = append(*o.heard, o.name)
	o.recorder.MatchEnded(m, reason)
}

func TestASurplusMarkEndsAsSurplus(t *testing.T) {
	r, o := observed()
	m := confirmed(t, r, "uid-a", "arena-a", "skyduel")
	o.take()

	r.Ending(m.ID, EndSurplus)
	r.Report(ns, "uid-a", "arena-a", "arena", Report{})

	expectEvents(t, o, "the report without it", "ended skyduel-1: surplus")
}
