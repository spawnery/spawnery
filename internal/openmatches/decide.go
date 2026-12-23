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

// Package openmatches decides, without a clock or I/O, whether a game needs
// another round waiting for players and which waiting rounds are surplus.
package openmatches

import (
	"cmp"
	"slices"
	"time"

	"github.com/spawnery/spawnery/internal/match"
)

const (
	Marker         = "spawnery.cloud/kept-open"
	MarkerValue    = "true"
	ReservedPrefix = "spawnery.cloud/"
	Tick           = 10 * time.Second
	ShortAfter     = 60 * time.Second

	placeFirst = 10 * time.Second
	placeMax   = 2 * time.Minute
	hostFirst  = time.Minute
	hostMax    = 15 * time.Minute
)

type Why string

const (
	WhyNoFreePlace    Why = "NoFreePlace"
	WhyMaxMatches     Why = "MaxMatchesReached"
	WhyAllRefused     Why = "AllRefused"
	WhyHostNotOpening Why = "HostNotOpening"
)

type Round struct {
	ID         string
	Number     int32
	State      match.State
	Seats      int // len(Players), held seats included
	Beyond     int // len(Beyond): listed players the seats do not count, who still keep the round from being empty
	MaxPlayers int // the match's own MaxPlayers, as Target.game reads it
	Marked     bool
	Joinable   bool // its server is one Target.game could send a player to
	Leaving    bool // its server is retiring, being deleted or draining
	Outdated   bool // its server does not carry its group's desired spec
	Pending    bool // its start is in flight: its server has not taken it yet
	Since      time.Time
	Ending     bool // an end of it stands or is in flight
}

type Game struct {
	OpenMatches     int
	MaxMatches      int // 0: no ceiling
	Live            int // live matches of the game in the namespace, ordered ones included
	FreePlaces      int // places left on the servers a start could be placed on
	CurrentFree     int // the part of FreePlaces on servers that are not outdated
	AwaitingReports bool
}

type Backoff struct {
	Step  time.Duration
	Until time.Time
}

type State struct {
	InFlight    bool
	Place, Host Backoff
	LastFailure Why
	BelowSince  time.Time
	FreePlaces  int
	SeenOpen    []string // sorted ids of the marked rounds seen OPEN or RUNNING at the last look
}

type Decision struct {
	Start   bool
	Move    bool     // the start only replaces outdated rounds: current servers only
	Surplus []string // round ids: those on leaving servers, then outdated, then newest first
	Waiting int
	Short   Why           // non-empty only once below OpenMatches for over ShortAfter
	Again   time.Duration // when to look again, at most Tick
}

type Seen struct {
	Group                string
	OpenMatches, Waiting int32
	Short                Why
}

type Outcome int

const (
	Started    Outcome = iota
	NoServer           // no candidate had a free place
	AllRefused         // every try was refused or unanswered
	GameFull           // Reserve said ErrGameFull
	Held               // awaiting reports or an unreadable network: no backoff change
)

func (r Round) Waiting() bool {
	return r.Joinable && !r.Leaving &&
		(r.State == match.Starting || (r.State == match.Open && r.Seats < r.MaxPlayers))
}

// Endable says whether the round may be ended as surplus: an empty marked round
// that waits, or that would wait but for its server leaving.
func (r Round) Endable() bool {
	return r.Marked && r.Seats == 0 && r.Beyond == 0 &&
		(r.Waiting() || r.Leaving && (r.State == match.Starting || r.State == match.Open))
}

func Decide(g Game, rounds []Round, st State, now time.Time) (Decision, State) {
	waiting, all, hostless, pending := 0, 0, 0, 0
	var seen []string
	for _, r := range rounds {
		if r.Marked && (r.State == match.Open || r.State == match.Running) {
			if _, known := slices.BinarySearch(st.SeenOpen, r.ID); !known {
				st.Host = Backoff{}
			}
			seen = append(seen, r.ID)
		}
		if !r.Waiting() || r.Ending {
			continue
		}
		all++
		if r.Marked && r.State == match.Starting {
			hostless++
		}
		if r.Pending {
			pending++
		}
		// A current server can take its place, so the roll need not wait on it.
		if g.CurrentFree > 0 && r.Outdated && r.Marked && r.Seats == 0 && r.Beyond == 0 {
			continue
		}
		waiting++
	}
	slices.Sort(seen)
	st.SeenOpen = seen
	if g.FreePlaces > st.FreePlaces {
		st.Place = Backoff{}
	}
	// The start in flight holds a place of its own until it is answered.
	if !st.InFlight || g.FreePlaces > st.FreePlaces {
		st.FreePlaces = g.FreePlaces
	}

	d := Decision{Waiting: all, Again: again(st, now)}
	if g.AwaitingReports {
		return d, st
	}

	// While the host has not opened a round since its last backoff, a round of
	// ours still starting does not make the game any less short.
	below := all
	if st.Host.Step > 0 {
		below -= hostless
	}
	if below < g.OpenMatches {
		if st.BelowSince.IsZero() {
			st.BelowSince = now
		}
	} else {
		st.BelowSince = time.Time{}
	}

	move := all >= g.OpenMatches
	ceiling := g.MaxMatches
	if move {
		// The round a move replaces is live until the replacement is taken.
		ceiling++
	}
	if waiting < g.OpenMatches &&
		!st.InFlight &&
		(g.MaxMatches == 0 || g.Live < ceiling) &&
		!now.Before(st.Place.Until) && !now.Before(st.Host.Until) {
		d.Start = true
		d.Move = move
		st.InFlight = true
	}

	// A round whose start is unanswered may still be given up, so it cannot
	// yet make another round surplus.
	d.Surplus = surplus(rounds, all-pending-g.OpenMatches)

	if !st.BelowSince.IsZero() && now.Sub(st.BelowSince) > ShortAfter {
		switch {
		case st.Host.Step > 0:
			d.Short = WhyHostNotOpening
		case g.MaxMatches > 0 && g.Live >= g.MaxMatches:
			d.Short = WhyMaxMatches
		case st.LastFailure != "":
			d.Short = st.LastFailure
		default:
			d.Short = WhyNoFreePlace
		}
	}
	return d, st
}

// surplus picks every endable round on a leaving server, then over of the
// others: outdated first, then newest first. A pick whose start is still in
// flight is left for a later look rather than replaced by an older round.
func surplus(rounds []Round, over int) []string {
	var leaving, cands []Round
	for _, r := range rounds {
		switch {
		case r.Ending || !r.Endable():
		case r.Leaving:
			leaving = append(leaving, r)
		default:
			cands = append(cands, r)
		}
	}
	newest := func(a, b Round) int {
		return cmp.Or(b.Since.Compare(a.Since), cmp.Compare(b.Number, a.Number), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(leaving, newest)
	slices.SortFunc(cands, func(a, b Round) int {
		return cmp.Or(cmp.Compare(outdatedFirst(a), outdatedFirst(b)), newest(a, b))
	})
	cands = cands[:min(len(cands), max(over, 0))]
	var ids []string
	for _, r := range slices.Concat(leaving, cands) {
		if !r.Pending {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func outdatedFirst(r Round) int {
	if r.Outdated {
		return 0
	}
	return 1
}

func again(st State, now time.Time) time.Duration {
	next := Tick
	for _, until := range []time.Time{st.Place.Until, st.Host.Until} {
		if until.After(now) {
			next = min(next, until.Sub(now))
		}
	}
	return next
}

func Answered(st State, o Outcome, now time.Time) State {
	st.InFlight = false
	switch o {
	case Started:
		st.Place = Backoff{}
		st.LastFailure = ""
	case NoServer:
		st.Place = step(st.Place, placeFirst, placeMax, now)
		st.LastFailure = WhyNoFreePlace
	case AllRefused:
		st.Place = step(st.Place, placeFirst, placeMax, now)
		st.LastFailure = WhyAllRefused
	case GameFull:
		st.LastFailure = WhyMaxMatches
	}
	return st
}

func NotOpened(st State, now time.Time) State {
	st.Host = step(st.Host, hostFirst, hostMax, now)
	return st
}

func step(b Backoff, first, limit time.Duration, now time.Time) Backoff {
	next := first
	if b.Step > 0 {
		next = min(b.Step*2, limit)
	}
	return Backoff{Step: next, Until: now.Add(next)}
}
