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

package openmatches

import (
	"reflect"
	"testing"
	"time"

	"github.com/spawnery/spawnery/internal/match"
)

var t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func rnd(id string, number int32, state match.State, seats int, marked bool) Round {
	return Round{
		ID:         id,
		Number:     number,
		State:      state,
		Seats:      seats,
		MaxPlayers: 12,
		Marked:     marked,
		Joinable:   true,
		Since:      t0.Add(-time.Duration(100-number) * time.Minute),
	}
}

func ending(r Round) Round {
	r.Ending = true
	return r
}

func notJoinable(r Round) Round {
	r.Joinable = false
	return r
}

func leaving(r Round) Round {
	r.Leaving = true
	r.Joinable = false
	return r
}

func outdated(r Round) Round {
	r.Outdated = true
	return r
}

func pending(r Round) Round {
	r.Pending = true
	return r
}

func at(r Round, since time.Time) Round {
	r.Since = since
	return r
}

func games(open int) Game { return Game{OpenMatches: open} }

func TestDecide(t *testing.T) {
	rows := []struct {
		name   string
		g      Game
		rounds []Round
		st     State
		want   Decision
		wantSt State
	}{
		{
			name:   "no round, openMatches 1: start one",
			g:      games(1),
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0},
		},
		{
			name:   "a starting round waits: no start",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Starting, 0, true)},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{},
		},
		{
			name:   "an open round with a free seat waits; held seats count",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 11, true)},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "an open round with every seat taken or held does not wait",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 12, true)},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "a running round does not wait: start the next",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Running, 3, true)},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "a round on a server that is not joinable does not wait",
			g:      games(1),
			rounds: []Round{notJoinable(rnd("a", 1, match.Open, 0, true)), notJoinable(rnd("b", 2, match.Starting, 0, true))},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "an unmarked open round of a plugin counts: no start",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 2, false)},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{},
		},
		{
			name: "openMatches 0: nothing starts",
			g:    games(0),
			want: Decision{Again: Tick},
		},
		{
			name:   "a start in flight: no second start",
			g:      games(1),
			st:     State{InFlight: true},
			want:   Decision{Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0},
		},
		{
			name:   "at maxMatches: no start",
			g:      Game{OpenMatches: 1, MaxMatches: 3, Live: 3},
			want:   Decision{Again: Tick},
			wantSt: State{BelowSince: t0},
		},
		{
			name:   "at maxMatches for 60 s: not yet short",
			g:      Game{OpenMatches: 1, MaxMatches: 3, Live: 3},
			st:     State{BelowSince: t0.Add(-ShortAfter)},
			want:   Decision{Again: Tick},
			wantSt: State{BelowSince: t0.Add(-ShortAfter)},
		},
		{
			name:   "at maxMatches for 61 s: short, MaxMatchesReached",
			g:      Game{OpenMatches: 1, MaxMatches: 3, Live: 3},
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second)},
			want:   Decision{Short: WhyMaxMatches, Again: Tick},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second)},
		},
		{
			name:   "one under maxMatches: start",
			g:      Game{OpenMatches: 1, MaxMatches: 3, Live: 2},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0},
		},
		{
			name:   "placement backoff holds until its end",
			g:      games(1),
			st:     State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(4 * time.Second)}, LastFailure: WhyNoFreePlace},
			want:   Decision{Again: 4 * time.Second},
			wantSt: State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(4 * time.Second)}, LastFailure: WhyNoFreePlace, BelowSince: t0},
		},
		{
			name:   "placement backoff over exactly now: start, the step stays for the next doubling",
			g:      games(1),
			st:     State{Place: Backoff{Step: 20 * time.Second, Until: t0}, LastFailure: WhyNoFreePlace},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, Place: Backoff{Step: 20 * time.Second, Until: t0}, LastFailure: WhyNoFreePlace, BelowSince: t0},
		},
		{
			name:   "more free places than last look end the placement backoff",
			g:      Game{OpenMatches: 1, FreePlaces: 1},
			st:     State{Place: Backoff{Step: 40 * time.Second, Until: t0.Add(30 * time.Second)}, LastFailure: WhyNoFreePlace},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, FreePlaces: 1, LastFailure: WhyNoFreePlace, BelowSince: t0},
		},
		{
			name:   "as many free places as last look: the backoff holds",
			g:      Game{OpenMatches: 1, FreePlaces: 1},
			st:     State{FreePlaces: 1, Place: Backoff{Step: 40 * time.Second, Until: t0.Add(30 * time.Second)}},
			want:   Decision{Again: Tick},
			wantSt: State{FreePlaces: 1, Place: Backoff{Step: 40 * time.Second, Until: t0.Add(30 * time.Second)}, BelowSince: t0},
		},
		{
			name:   "fewer free places than last look lower the mark and end nothing",
			g:      Game{OpenMatches: 1, FreePlaces: 1},
			st:     State{FreePlaces: 3, Place: Backoff{Step: 40 * time.Second, Until: t0.Add(30 * time.Second)}},
			want:   Decision{Again: Tick},
			wantSt: State{FreePlaces: 1, Place: Backoff{Step: 40 * time.Second, Until: t0.Add(30 * time.Second)}, BelowSince: t0},
		},
		{
			name:   "the place a start in flight took does not lower the mark",
			g:      Game{OpenMatches: 1, FreePlaces: 1},
			st:     State{InFlight: true, FreePlaces: 2},
			want:   Decision{Again: Tick},
			wantSt: State{InFlight: true, FreePlaces: 2, BelowSince: t0},
		},
		{
			name:   "a place freed while a start is in flight raises the mark",
			g:      Game{OpenMatches: 1, FreePlaces: 3},
			st:     State{InFlight: true, FreePlaces: 2, Place: Backoff{Step: 40 * time.Second, Until: t0}},
			want:   Decision{Again: Tick},
			wantSt: State{InFlight: true, FreePlaces: 3, BelowSince: t0},
		},
		{
			name:   "host backoff holds",
			g:      games(1),
			st:     State{Host: Backoff{Step: time.Minute, Until: t0.Add(8 * time.Second)}},
			want:   Decision{Again: 8 * time.Second},
			wantSt: State{Host: Backoff{Step: time.Minute, Until: t0.Add(8 * time.Second)}, BelowSince: t0},
		},
		{
			name:   "host backoff: a marked open round ends it",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 12, true)},
			st:     State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(3 * time.Minute)}},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "host backoff: a marked running round ends it",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Running, 5, true)},
			st:     State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(3 * time.Minute)}},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "host backoff: an unmarked open round does not end it",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 12, false)},
			st:     State{Host: Backoff{Step: time.Minute, Until: t0.Add(8 * time.Second)}},
			want:   Decision{Again: 8 * time.Second},
			wantSt: State{Host: Backoff{Step: time.Minute, Until: t0.Add(8 * time.Second)}, BelowSince: t0},
		},
		{
			name:   "host backoff: a marked starting round does not end it",
			g:      games(2),
			rounds: []Round{rnd("a", 1, match.Starting, 0, true)},
			st:     State{Host: Backoff{Step: time.Minute, Until: t0.Add(8 * time.Second)}},
			want:   Decision{Waiting: 1, Again: 8 * time.Second},
			wantSt: State{Host: Backoff{Step: time.Minute, Until: t0.Add(8 * time.Second)}, BelowSince: t0},
		},
		{
			name:   "host backoff: an old marked running round does not reset it",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Running, 5, true)},
			st:     State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(8 * time.Second)}, SeenOpen: []string{"a"}},
			want:   Decision{Again: 8 * time.Second},
			wantSt: State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(8 * time.Second)}, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "host backoff: a marked round seen open for the first time resets it",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Running, 5, true), rnd("b", 2, match.Open, 12, true)},
			st:     State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(8 * time.Second)}, SeenOpen: []string{"a"}},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a", "b"}},
		},
		{
			name:   "host backoff: a round that left the rounds is forgotten, and resets it again if it returns",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Running, 5, true)},
			st:     State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(8 * time.Second)}, SeenOpen: []string{"a", "z"}},
			want:   Decision{Again: 8 * time.Second},
			wantSt: State{Host: Backoff{Step: 4 * time.Minute, Until: t0.Add(8 * time.Second)}, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "awaiting reports: neither start nor surplus",
			g:      Game{OpenMatches: 1, AwaitingReports: true},
			rounds: []Round{rnd("a", 1, match.Open, 0, true), rnd("b", 2, match.Open, 0, true), rnd("c", 3, match.Open, 0, true)},
			want:   Decision{Waiting: 3, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b", "c"}},
		},
		{
			name: "awaiting reports with nothing known: no start, below-since untouched",
			g:    Game{OpenMatches: 1, AwaitingReports: true},
			want: Decision{Again: Tick},
		},
		{
			name:   "awaiting reports keeps a below-since already set",
			g:      Game{OpenMatches: 1, AwaitingReports: true},
			st:     State{BelowSince: t0.Add(-5 * time.Minute)},
			want:   Decision{Again: Tick},
			wantSt: State{BelowSince: t0.Add(-5 * time.Minute)},
		},
		{
			name:   "surplus: the newest empty marked rounds, as many as above",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), rnd("b", 2, match.Open, 0, true), rnd("c", 3, match.Open, 0, true)},
			want:   Decision{Waiting: 3, Surplus: []string{"c", "b"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b", "c"}},
		},
		{
			name:   "surplus: the order does not depend on the input order",
			g:      games(1),
			rounds: []Round{rnd("b", 2, match.Starting, 0, true), rnd("c", 3, match.Open, 0, true), rnd("a", 1, match.Open, 0, true)},
			want:   Decision{Waiting: 3, Surplus: []string{"c", "b"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "c"}},
		},
		{
			name:   "surplus: equal since falls back to the higher number, then the id",
			g:      games(1),
			rounds: []Round{at(rnd("x", 1, match.Open, 0, true), t0), at(rnd("z", 2, match.Open, 0, true), t0), at(rnd("y", 2, match.Open, 0, true), t0), at(rnd("w", 3, match.Open, 0, true), t0.Add(-time.Hour))},
			want:   Decision{Waiting: 4, Surplus: []string{"y", "z", "x"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"w", "x", "y", "z"}},
		},
		{
			name:   "surplus never takes a seated or an unmarked round",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 1, true), rnd("b", 2, match.Open, 0, false)},
			want:   Decision{Waiting: 2, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "surplus takes only the empty marked round among others that stay",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 1, true), rnd("b", 2, match.Open, 0, false), rnd("c", 3, match.Open, 0, true)},
			want:   Decision{Waiting: 3, Surplus: []string{"c"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "c"}},
		},
		{
			name:   "surplus never takes a round that does not wait",
			g:      games(0),
			rounds: []Round{rnd("a", 1, match.Running, 0, true), notJoinable(rnd("b", 2, match.Open, 0, true)), rnd("c", 3, match.Open, 12, true)},
			want:   Decision{Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b", "c"}},
		},
		{
			name:   "openMatches lowered to 0 ends every empty marked waiting round",
			g:      games(0),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), rnd("b", 2, match.Starting, 0, true), rnd("c", 3, match.Open, 2, true), rnd("d", 4, match.Open, 0, false)},
			want:   Decision{Waiting: 4, Surplus: []string{"b", "a"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "c"}},
		},
		{
			name:   "a round with an end standing does not wait: start the next",
			g:      games(1),
			rounds: []Round{ending(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "an unmarked round with an end standing does not wait either",
			g:      games(1),
			rounds: []Round{ending(rnd("a", 1, match.Open, 2, false))},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0},
		},
		{
			name:   "an ending round is not picked again, and the ends in flight are not counted twice",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), rnd("b", 2, match.Open, 0, true), ending(rnd("c", 3, match.Open, 0, true))},
			want:   Decision{Waiting: 2, Surplus: []string{"b"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b", "c"}},
		},
		{
			name:   "enough ends in flight: nothing more is ended and nothing starts",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), ending(rnd("b", 2, match.Open, 0, true)), ending(rnd("c", 3, match.Open, 0, true))},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b", "c"}},
		},
		{
			name:   "leaving: an empty kept open round is ended whatever the count",
			g:      games(1),
			rounds: []Round{leaving(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Start: true, Surplus: []string{"a"}, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name:   "leaving: an empty kept starting round is ended beside a round that waits",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), leaving(rnd("b", 2, match.Starting, 0, true))},
			want:   Decision{Waiting: 1, Surplus: []string{"b"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "leaving: the leaving rounds come before the surplus of the count",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), rnd("b", 2, match.Open, 0, true), leaving(rnd("c", 3, match.Open, 0, true))},
			want:   Decision{Waiting: 2, Surplus: []string{"c", "b"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b", "c"}},
		},
		{
			name:   "leaving: a joinable flag does not make a leaving round wait",
			g:      games(1),
			rounds: []Round{func() Round { r := leaving(rnd("a", 1, match.Open, 0, true)); r.Joinable = true; return r }()},
			want:   Decision{Start: true, Surplus: []string{"a"}, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a"}},
		},
		{
			name: "leaving: a seated, unmarked, running or full round is never ended",
			g:    games(1),
			rounds: []Round{
				leaving(rnd("a", 1, match.Open, 1, true)),
				leaving(rnd("b", 2, match.Open, 0, false)),
				leaving(rnd("c", 3, match.Running, 0, true)),
				leaving(rnd("d", 4, match.Open, 12, true)),
			},
			want:   Decision{Start: true, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, SeenOpen: []string{"a", "c", "d"}},
		},
		{
			name:   "leaving: a round already ending is not picked again",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), ending(leaving(rnd("b", 2, match.Open, 0, true)))},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b"}},
		},
		{
			name:   "leaving: nothing is ended while reports are awaited",
			g:      Game{OpenMatches: 1, AwaitingReports: true},
			rounds: []Round{leaving(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "leaving: a round whose start is in flight is not ended yet",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), pending(leaving(rnd("b", 2, match.Starting, 0, true)))},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "surplus: a round whose start is in flight is passed over, and no older round ends in its stead",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true), pending(rnd("b", 2, match.Starting, 0, true))},
			want:   Decision{Waiting: 2, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: an empty kept round does not wait while a current server has a place",
			g:      Game{OpenMatches: 1, FreePlaces: 2, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Start: true, Move: true, Waiting: 1, Again: Tick},
			wantSt: State{InFlight: true, FreePlaces: 2, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: a move that cannot be placed leaves the game not short, for the round still waits",
			g:      Game{OpenMatches: 1, FreePlaces: 2, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			st:     State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(5 * time.Second)}, LastFailure: WhyAllRefused, BelowSince: t0.Add(-5 * time.Minute), FreePlaces: 2},
			want:   Decision{Waiting: 1, Again: 5 * time.Second},
			wantSt: State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(5 * time.Second)}, LastFailure: WhyAllRefused, FreePlaces: 2, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: a start for a real shortfall is no move, though an outdated round stopped counting",
			g:      Game{OpenMatches: 2, FreePlaces: 2, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Start: true, Waiting: 1, Again: Tick},
			wantSt: State{InFlight: true, BelowSince: t0, FreePlaces: 2, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: the outdated round stays until its replacement's start is answered",
			g:      Game{OpenMatches: 1, FreePlaces: 2, CurrentFree: 2},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true)), pending(rnd("b", 2, match.Starting, 0, true))},
			st:     State{InFlight: true, FreePlaces: 2},
			want:   Decision{Waiting: 2, Again: Tick},
			wantSt: State{InFlight: true, FreePlaces: 2, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: a move may pass maxMatches by one",
			g:      Game{OpenMatches: 1, MaxMatches: 1, Live: 1, FreePlaces: 1, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Start: true, Move: true, Waiting: 1, Again: Tick},
			wantSt: State{InFlight: true, FreePlaces: 1, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: a move does not pass maxMatches by two",
			g:      Game{OpenMatches: 1, MaxMatches: 1, Live: 2, FreePlaces: 1, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{FreePlaces: 1, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: a start for a real shortfall keeps the ceiling",
			g:      Game{OpenMatches: 2, MaxMatches: 1, Live: 1, FreePlaces: 1, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{BelowSince: t0, FreePlaces: 1, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: an empty kept round waits when no current server has a place",
			g:      Game{OpenMatches: 1, FreePlaces: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true))},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{FreePlaces: 1, SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: once a current round waits, the outdated one is the surplus, though older",
			g:      Game{OpenMatches: 1, FreePlaces: 2, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true)), rnd("b", 2, match.Open, 0, true)},
			want:   Decision{Waiting: 2, Surplus: []string{"a"}, Again: Tick},
			wantSt: State{FreePlaces: 2, SeenOpen: []string{"a", "b"}},
		},
		{
			name:   "outdated: the outdated round goes first also when no current place is left",
			g:      games(1),
			rounds: []Round{outdated(rnd("a", 1, match.Open, 0, true)), rnd("b", 2, match.Starting, 0, true)},
			want:   Decision{Waiting: 2, Surplus: []string{"a"}, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "outdated: a seated or unmarked round waits as before",
			g:      Game{OpenMatches: 2, FreePlaces: 1, CurrentFree: 1},
			rounds: []Round{outdated(rnd("a", 1, match.Open, 3, true)), outdated(rnd("b", 2, match.Open, 0, false))},
			want:   Decision{Waiting: 2, Again: Tick},
			wantSt: State{FreePlaces: 1, SeenOpen: []string{"a"}},
		},
		{
			name:   "at the target again: below-since is cleared",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true)},
			st:     State{BelowSince: t0.Add(-5 * time.Minute)},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "above the target: below-since is cleared",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 1, true), rnd("b", 2, match.Open, 1, true)},
			st:     State{BelowSince: t0.Add(-5 * time.Minute)},
			want:   Decision{Waiting: 2, Again: Tick},
			wantSt: State{SeenOpen: []string{"a", "b"}},
		},
		{
			name:   "below for 61 s with nothing known: short, NoFreePlace",
			g:      games(1),
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), InFlight: true},
			want:   Decision{Short: WhyNoFreePlace, Again: Tick},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second), InFlight: true},
		},
		{
			name:   "short: the last failure names it",
			g:      games(1),
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), LastFailure: WhyAllRefused, Place: Backoff{Step: 10 * time.Second, Until: t0.Add(3 * time.Second)}},
			want:   Decision{Short: WhyAllRefused, Again: 3 * time.Second},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second), LastFailure: WhyAllRefused, Place: Backoff{Step: 10 * time.Second, Until: t0.Add(3 * time.Second)}},
		},
		{
			name:   "short: the ceiling outranks the last failure",
			g:      Game{OpenMatches: 1, MaxMatches: 2, Live: 2},
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), LastFailure: WhyAllRefused},
			want:   Decision{Short: WhyMaxMatches, Again: Tick},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second), LastFailure: WhyAllRefused},
		},
		{
			name:   "short: a host that does not open outranks the ceiling",
			g:      Game{OpenMatches: 1, MaxMatches: 2, Live: 2},
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(6 * time.Second)}},
			want:   Decision{Short: WhyHostNotOpening, Again: 6 * time.Second},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(6 * time.Second)}},
		},
		{
			name:   "short: a host backoff that has run out still names it until a marked round opens",
			g:      games(1),
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}, InFlight: true},
			want:   Decision{Short: WhyHostNotOpening, Again: Tick},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}, InFlight: true},
		},
		{
			name:   "short: a marked starting round does not clear below-since while the host has not opened",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Starting, 0, true)},
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
			want:   Decision{Waiting: 1, Short: WhyHostNotOpening, Again: Tick},
			wantSt: State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
		},
		{
			name:   "short: with the host stepped, a marked starting round starts the below clock",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Starting, 0, true)},
			st:     State{Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{BelowSince: t0, Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
		},
		{
			name:   "short: with the host stepped, an unmarked starting round still clears below-since",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Starting, 0, false)},
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
		},
		{
			name:   "short: a marked round seen open clears the host and the below clock",
			g:      games(1),
			rounds: []Round{rnd("a", 1, match.Open, 0, true)},
			st:     State{BelowSince: t0.Add(-ShortAfter - time.Second), Host: Backoff{Step: time.Minute, Until: t0.Add(-time.Second)}},
			want:   Decision{Waiting: 1, Again: Tick},
			wantSt: State{SeenOpen: []string{"a"}},
		},
		{
			name:   "again is the nearest backoff end",
			g:      games(1),
			st:     State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(7 * time.Second)}, Host: Backoff{Step: time.Minute, Until: t0.Add(3 * time.Second)}},
			want:   Decision{Again: 3 * time.Second},
			wantSt: State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(7 * time.Second)}, Host: Backoff{Step: time.Minute, Until: t0.Add(3 * time.Second)}, BelowSince: t0},
		},
		{
			name:   "again is at most the tick",
			g:      games(1),
			st:     State{Host: Backoff{Step: 15 * time.Minute, Until: t0.Add(10 * time.Minute)}},
			want:   Decision{Again: Tick},
			wantSt: State{Host: Backoff{Step: 15 * time.Minute, Until: t0.Add(10 * time.Minute)}, BelowSince: t0},
		},
		{
			name:   "again ignores a backoff that is over",
			g:      games(1),
			st:     State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(-time.Second)}, InFlight: true},
			want:   Decision{Again: Tick},
			wantSt: State{Place: Backoff{Step: 10 * time.Second, Until: t0.Add(-time.Second)}, InFlight: true, BelowSince: t0},
		},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			got, gotSt := Decide(tc.g, tc.rounds, tc.st, t0)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("decision:\n got  %+v\n want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(gotSt, tc.wantSt) {
				t.Errorf("state:\n got  %+v\n want %+v", gotSt, tc.wantSt)
			}
		})
	}
}

func TestABurstStartsOnce(t *testing.T) {
	g := games(1)
	var st State
	starts := 0
	for i := range 5 {
		var d Decision
		d, st = Decide(g, nil, st, t0.Add(time.Duration(i)*time.Second))
		if d.Start {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("starts = %d, want 1", starts)
	}
}

func TestAnAnsweredStartMakesRoomForTheNext(t *testing.T) {
	g := games(1)
	_, st := Decide(g, nil, State{}, t0)
	st = Answered(st, Started, t0)
	d, _ := Decide(g, nil, st, t0.Add(time.Second))
	if !d.Start {
		t.Fatalf("no start after the answer: %+v", d)
	}
}

func beyond(r Round, n int) Round {
	r.Beyond = n
	return r
}

func TestAKeptRoundWithOnlyBeyondSeatsIsNotSurplus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		beyond int
		want   []string
	}{
		{"no one beyond the seats: the newest round ends", 0, []string{"b"}},
		{"someone beyond the seats: the older round ends instead", 1, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rounds := []Round{rnd("a", 1, match.Open, 0, true), beyond(rnd("b", 2, match.Open, 0, true), tc.beyond)}

			d, _ := Decide(games(1), rounds, State{}, t0)

			if !reflect.DeepEqual(d.Surplus, tc.want) {
				t.Errorf("surplus = %v, want %v", d.Surplus, tc.want)
			}
		})
	}
}

func TestAnOutdatedRoundWithOnlyBeyondSeatsStillWaits(t *testing.T) {
	g := Game{OpenMatches: 1, FreePlaces: 2, CurrentFree: 1}
	for _, tc := range []struct {
		name      string
		beyond    int
		wantStart bool
	}{
		{"no one beyond the seats: a current server takes its place", 0, true},
		{"someone beyond the seats: the round waits until it is gone", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rounds := []Round{beyond(outdated(rnd("a", 1, match.Open, 0, true)), tc.beyond)}

			d, _ := Decide(g, rounds, State{}, t0)

			if d.Start != tc.wantStart || d.Waiting != 1 {
				t.Errorf("start = %v, waiting = %d, want start = %v, waiting = 1", d.Start, d.Waiting, tc.wantStart)
			}
		})
	}
}

func TestWaiting(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    Round
		want bool
	}{
		{"starting", rnd("a", 1, match.Starting, 0, true), true},
		{"open with a seat", rnd("a", 1, match.Open, 11, true), true},
		{"open and full", rnd("a", 1, match.Open, 12, true), false},
		{"open and over full", rnd("a", 1, match.Open, 13, true), false},
		{"running", rnd("a", 1, match.Running, 0, true), false},
		{"starting, not joinable", notJoinable(rnd("a", 1, match.Starting, 0, true)), false},
		{"open, not joinable", notJoinable(rnd("a", 1, match.Open, 0, true)), false},
		{"ending", ending(rnd("a", 1, match.Open, 0, true)), true},
		{"open on a leaving server", leaving(rnd("a", 1, match.Open, 0, true)), false},
		{"open on an outdated server", outdated(rnd("a", 1, match.Open, 0, true)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.Waiting(); got != tc.want {
				t.Fatalf("Waiting() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnswered(t *testing.T) {
	t.Run("every outcome clears in flight", func(t *testing.T) {
		for _, o := range []Outcome{Started, NoServer, AllRefused, GameFull, Held} {
			if got := Answered(State{InFlight: true}, o, t0); got.InFlight {
				t.Errorf("outcome %d left InFlight set", o)
			}
		}
	})

	t.Run("started resets the placement backoff and the last failure", func(t *testing.T) {
		st := State{
			InFlight:    true,
			Place:       Backoff{Step: time.Minute, Until: t0.Add(time.Minute)},
			Host:        Backoff{Step: 2 * time.Minute, Until: t0.Add(time.Minute)},
			LastFailure: WhyAllRefused,
			FreePlaces:  4,
		}
		want := State{Host: st.Host, FreePlaces: 4}
		if got := Answered(st, Started, t0); !reflect.DeepEqual(got, want) {
			t.Fatalf("got  %+v\nwant %+v", got, want)
		}
	})

	for _, tc := range []struct {
		name string
		o    Outcome
		why  Why
	}{
		{"no server", NoServer, WhyNoFreePlace},
		{"all refused", AllRefused, WhyAllRefused},
	} {
		t.Run(tc.name+" steps 10 s, doubling, capped at 2 min", func(t *testing.T) {
			want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 120 * time.Second, 120 * time.Second}
			st := State{InFlight: true}
			for i, step := range want {
				now := t0.Add(time.Duration(i) * time.Hour)
				st = Answered(st, tc.o, now)
				if st.Place.Step != step || !st.Place.Until.Equal(now.Add(step)) {
					t.Fatalf("answer %d: Place = %+v, want step %v until %v", i+1, st.Place, step, now.Add(step))
				}
				if st.LastFailure != tc.why {
					t.Fatalf("answer %d: LastFailure = %q, want %q", i+1, st.LastFailure, tc.why)
				}
				if st.InFlight {
					t.Fatalf("answer %d: InFlight still set", i+1)
				}
				st.InFlight = true
			}
		})
	}

	t.Run("a start after refusals begins again at 10 s", func(t *testing.T) {
		st := State{}
		for range 3 {
			st = Answered(st, NoServer, t0)
		}
		st = Answered(st, Started, t0)
		st = Answered(st, NoServer, t0)
		if st.Place.Step != 10*time.Second {
			t.Fatalf("Place.Step = %v, want 10s", st.Place.Step)
		}
	})

	t.Run("game full names the ceiling and sets no backoff", func(t *testing.T) {
		got := Answered(State{InFlight: true, LastFailure: WhyAllRefused}, GameFull, t0)
		want := State{LastFailure: WhyMaxMatches}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got  %+v\nwant %+v", got, want)
		}
	})

	t.Run("game full leaves a placement backoff as it was", func(t *testing.T) {
		place := Backoff{Step: 40 * time.Second, Until: t0.Add(10 * time.Second)}
		got := Answered(State{Place: place}, GameFull, t0)
		if got.Place != place {
			t.Fatalf("Place = %+v, want %+v", got.Place, place)
		}
	})

	t.Run("held changes nothing but in flight", func(t *testing.T) {
		st := State{
			InFlight:    true,
			Place:       Backoff{Step: 40 * time.Second, Until: t0.Add(10 * time.Second)},
			Host:        Backoff{Step: time.Minute, Until: t0.Add(time.Minute)},
			LastFailure: WhyAllRefused,
			BelowSince:  t0.Add(-time.Minute),
			FreePlaces:  2,
		}
		want := st
		want.InFlight = false
		if got := Answered(st, Held, t0); !reflect.DeepEqual(got, want) {
			t.Fatalf("got  %+v\nwant %+v", got, want)
		}
	})
}

func TestNotOpened(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	var st State
	for i, step := range want {
		now := t0.Add(time.Duration(i) * time.Hour)
		st = NotOpened(st, now)
		if st.Host.Step != step || !st.Host.Until.Equal(now.Add(step)) {
			t.Fatalf("call %d: Host = %+v, want step %v until %v", i+1, st.Host, step, now.Add(step))
		}
	}
}

func TestNotOpenedTouchesOnlyTheHostBackoff(t *testing.T) {
	st := State{
		InFlight:    true,
		Place:       Backoff{Step: 40 * time.Second, Until: t0.Add(10 * time.Second)},
		LastFailure: WhyAllRefused,
		BelowSince:  t0.Add(-time.Minute),
		FreePlaces:  2,
	}
	got := NotOpened(st, t0)
	want := st
	want.Host = Backoff{Step: time.Minute, Until: t0.Add(time.Minute)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestAHostThatNeverOpensIsNeverRetriedSooner(t *testing.T) {
	g := games(1)
	var st State
	now := t0
	prev := time.Duration(0)
	for i := range 5 {
		st = NotOpened(st, now)
		wait := st.Host.Until.Sub(now)
		if wait < prev {
			t.Fatalf("round %d: waits %v, less than the %v before", i+1, wait, prev)
		}
		prev = wait

		d, next := Decide(g, nil, st, now.Add(wait-time.Second))
		if d.Start {
			t.Fatalf("round %d: started a second before the backoff ended", i+1)
		}
		st = next
		now = now.Add(wait)
		d, st = Decide(g, nil, st, now)
		if !d.Start {
			t.Fatalf("round %d: no start when the backoff ended", i+1)
		}
		st = Answered(st, Started, now)
	}
}

func TestAnOldRunningRoundDoesNotUndoTheBackoff(t *testing.T) {
	g := games(1)
	old := []Round{rnd("old", 1, match.Running, 8, true)}
	d, st := Decide(g, old, State{}, t0)
	if !d.Start {
		t.Fatalf("no first start: %+v", d)
	}
	st = Answered(st, Started, t0)
	st = NotOpened(st, t0)

	if d, st = Decide(g, old, st, t0.Add(30*time.Second)); d.Start {
		t.Fatal("started while the host backoff held, an old running round undid it")
	}
	if d, _ = Decide(g, old, st, t0.Add(time.Minute)); !d.Start {
		t.Fatal("no start when the host backoff ended")
	}
}
