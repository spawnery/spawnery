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

// Package match holds the matches, the game rounds one server runs several of,
// and decides which server group owns a game. Matches live in memory only: the
// servers running them report them again.
package match

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/uuid"
)

// RevokedFor is how long a revoked id is refused. A server that reports it
// within that time is told to end the match.
const RevokedFor = 5 * time.Minute

// State is where a match stands. An ended match has none: it is not held.
type State string

const (
	Starting State = "starting"
	Open     State = "open"
	Running  State = "running"
)

// EndReason says why a match left the registry.
type EndReason string

const (
	EndFinished   EndReason = "finished"
	EndRequested  EndReason = "ended by request"
	EndServerLost EndReason = "server lost"
	EndRetired    EndReason = "retired"
	EndSurplus    EndReason = "surplus"
)

// Observer hears of every match the registry confirms or loses. Calls come
// outside the registry's lock, in the order the changes were made, on the
// goroutine of whichever caller made a change, so it must not block.
type Observer interface {
	MatchStarted(m Match)
	MatchEnded(m Match, reason EndReason)
}

// Observers hands each call to every element in order.
type Observers []Observer

func (o Observers) MatchStarted(m Match) {
	for _, each := range o {
		each.MatchStarted(m)
	}
}

func (o Observers) MatchEnded(m Match, reason EndReason) {
	for _, each := range o {
		each.MatchEnded(m, reason)
	}
}

// Match is one game round on one server.
type Match struct {
	ID, Game                  string
	Number                    int32
	Namespace, Server, PodUID string
	Group                     string
	State                     State
	Attributes                map[string]string
	MaxPlayers                int32
	// Players are the UUIDs holding a seat, on the server or not.
	Players []string
	// Beyond are the UUIDs holding a place beyond the seats: a player with
	// spawnery.join.full.<group>. Never in Players, not counted against
	// MaxPlayers.
	Beyond []string
	// Since is when this registry first held the match: its Reserve, or the
	// report that brought it.
	Since time.Time
}

// Name is <game>-<number>, unique among the matches of a namespace as long as
// the numbers were minted here.
func (m Match) Name() string {
	return fmt.Sprintf("%s-%d", m.Game, m.Number)
}

func (m Match) clone() Match {
	m.Attributes = maps.Clone(m.Attributes)
	m.Players = slices.Clone(m.Players)
	m.Beyond = slices.Clone(m.Beyond)
	return m
}

// Report is everything a server says about its matches: the games it can host
// and every match it is running.
type Report struct {
	Games   []string
	Matches []Match
}

type record struct {
	Match
	// pending marks an ordered match the server may not know of yet, so a
	// report without it does not mean it ended.
	pending bool
	// marks are the end orders standing, in the order their reasons were
	// first marked.
	marks []mark
}

type mark struct {
	reason EndReason
	orders int
}

// ending is the reason the match leaves the registry for, empty when no end
// order stands.
func (rec record) ending() EndReason {
	if len(rec.marks) == 0 {
		return ""
	}
	return rec.marks[0].reason
}

type event struct {
	match  Match
	ended  bool
	reason EndReason
}

// Registry is the matches of all servers. It is safe for concurrent use, and
// what it returns are copies.
type Registry struct {
	mu      sync.Mutex
	now     func() time.Time
	matches map[string]record
	// games is keyed by pod UID; a pod has an entry once it has reported.
	games   map[string][]string
	revoked map[string]time.Time
	// refusals counts the heap refusals in a row per pod UID.
	refusals map[string]int
	// idleSince has an entry for a pod that has reported and holds no match.
	idleSince map[string]time.Time
	// forgotten is when each pod was forgotten, keyed by pod UID.
	forgotten map[string]time.Time

	observer Observer
	events   []event
	// delivering is set while one caller hands the queued events to the
	// observer; the others leave theirs in the queue for it.
	delivering bool
}

// HeapRefusalLimit is how many refusals for heap in a row make a server
// exhausted.
const HeapRefusalLimit = 3

const (
	// forgottenFor is far beyond the moments a stream can outlive its pod.
	forgottenFor = time.Hour
	// forgottenMax bounds a fleet that replaces pods faster than forgottenFor.
	forgottenMax = 4096
)

func New(clock func() time.Time) *Registry {
	return &Registry{
		now:       clock,
		matches:   make(map[string]record),
		games:     make(map[string][]string),
		revoked:   make(map[string]time.Time),
		refusals:  make(map[string]int),
		idleSince: make(map[string]time.Time),
		forgotten: make(map[string]time.Time),
	}
}

// Observe(nil) removes the observer.
func (r *Registry) Observe(o Observer) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.observer = o
	if o == nil {
		r.events = nil
	}
}

func (r *Registry) started(m Match) {
	if r.observer != nil {
		r.events = append(r.events, event{match: m.clone()})
	}
}

func (r *Registry) ended(m Match, reason EndReason) {
	if r.observer != nil {
		r.events = append(r.events, event{match: m.clone(), ended: true, reason: reason})
	}
}

// unlock releases r.mu and then hands the queued events to the observer, unless
// another caller is already doing that.
func (r *Registry) unlock() {
	if r.delivering || len(r.events) == 0 {
		r.mu.Unlock()
		return
	}
	r.delivering = true
	defer func() {
		r.delivering = false
		r.mu.Unlock()
	}()
	for len(r.events) > 0 {
		batch, o := r.events, r.observer
		r.events = nil
		r.outsideLock(func() { deliver(o, batch) })
	}
}

func (r *Registry) outsideLock(f func()) {
	r.mu.Unlock()
	defer r.mu.Lock()
	f()
}

func deliver(o Observer, events []event) {
	if o == nil {
		return
	}
	for _, e := range events {
		if e.ended {
			o.MatchEnded(e.match, e.reason)
		} else {
			o.MatchStarted(e.match)
		}
	}
}

// settleIdle starts the pod's idle time when it has reported and holds no
// match, and ends it otherwise. Call it after anything that adds or removes a
// match of the pod or its first report.
func (r *Registry) settleIdle(podUID string) {
	if _, reported := r.games[podUID]; !reported || r.onPod(podUID) > 0 {
		delete(r.idleSince, podUID)
		return
	}
	if _, ok := r.idleSince[podUID]; !ok {
		r.idleSince[podUID] = r.now()
	}
}

// RefusedForHeap counts one more refusal for heap in a row on the pod.
func (r *Registry) RefusedForHeap(podUID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.refusals[podUID]++
}

// HeapExhausted says whether the pod refused HeapRefusalLimit orders for heap
// in a row.
func (r *Registry) HeapExhausted(podUID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.refusals[podUID] >= HeapRefusalLimit
}

// IdleFor says how long the pod has held no match, ordered ones included,
// counted from its first report or from its last match leaving. It is false
// while the pod holds a match and before the pod has reported.
func (r *Registry) IdleFor(podUID string) (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	since, ok := r.idleSince[podUID]
	if !ok {
		return 0, false
	}
	return r.now().Sub(since), true
}

// Limits bound a reservation; 0 is no bound.
type Limits struct {
	// PerServer bounds the matches on the pod.
	PerServer int
	// MaxMatches bounds the live matches of the game in the namespace.
	MaxMatches int
}

var (
	ErrGameFull   = errors.New("the game has as many live matches as it may")
	ErrServerFull = errors.New("the server carries as many matches as it may")
	ErrServerGone = errors.New("the server's pod is gone")
)

// Reserve creates a match to be ordered from a server, with a new id and the
// lowest number no match of that game in the namespace holds. It is Starting
// and survives reports that lack it until Confirm; call Release or Revoke if
// the server does not take it. Limits are checked under the same lock, so two
// reservations cannot both take the last place; ErrGameFull is checked first. A
// forgotten pod takes none (ErrServerGone): Forget would not come again to
// remove it.
func (r *Registry) Reserve(
	namespace, podUID, server, group, game string,
	attributes map[string]string,
	maxPlayers int32,
	limits Limits,
) (Match, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if limits.MaxMatches > 0 && r.live(namespace, game) >= limits.MaxMatches {
		return Match{}, ErrGameFull
	}
	if r.isForgotten(podUID) {
		return Match{}, ErrServerGone
	}
	if limits.PerServer > 0 && r.onPod(podUID) >= limits.PerServer {
		return Match{}, ErrServerFull
	}
	m := Match{
		ID:         string(uuid.NewUUID()),
		Game:       game,
		Number:     r.freeNumber(namespace, game),
		Namespace:  namespace,
		Server:     server,
		PodUID:     podUID,
		Group:      group,
		State:      Starting,
		Attributes: maps.Clone(attributes),
		MaxPlayers: maxPlayers,
		Since:      r.now(),
	}
	r.matches[m.ID] = record{Match: m, pending: true}
	r.settleIdle(podUID)
	return m.clone(), nil
}

// Confirm records that the server took the match: from now on a report without
// it removes it. The observer hears that it started.
func (r *Registry) Confirm(id string) {
	r.mu.Lock()
	defer r.unlock()

	if rec, ok := r.matches[id]; ok {
		if rec.pending {
			r.started(rec.Match)
		}
		rec.pending = false
		r.matches[id] = rec
		delete(r.refusals, rec.PodUID)
	}
}

// Ending marks a match whose end is about to be ordered, so whichever way it
// leaves the registry ends it for that reason. Marks count per call and
// reason, however often a call's order is sent; with several reasons
// standing, the one marked first wins.
func (r *Registry) Ending(id string, reason EndReason) {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.matches[id]
	if !ok {
		return
	}
	if i := slices.IndexFunc(rec.marks, func(m mark) bool { return m.reason == reason }); i >= 0 {
		rec.marks[i].orders++
	} else {
		rec.marks = append(rec.marks, mark{reason: reason, orders: 1})
	}
	r.matches[id] = rec
}

// Unmark takes back one Ending of that reason, for an end no longer ordered:
// one not sent or refused, or a round kept after all. A reason goes with its
// last mark.
func (r *Registry) Unmark(id string, reason EndReason) {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.matches[id]
	if !ok {
		return
	}
	i := slices.IndexFunc(rec.marks, func(m mark) bool { return m.reason == reason })
	if i < 0 {
		return
	}
	if rec.marks[i].orders--; rec.marks[i].orders == 0 {
		rec.marks = slices.Delete(rec.marks, i, i+1)
	}
	r.matches[id] = rec
}

// EndStanding says whether an end order of any reason stands for the match.
func (r *Registry) EndStanding(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.matches[id].marks) > 0
}

// Pending says whether the match was ordered here and its server has not yet
// taken it.
func (r *Registry) Pending(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.matches[id].pending
}

// Marked returns the ids of the pod's matches with an end order of that reason
// standing, sorted by name, then id.
func (r *Registry) Marked(podUID string, reason EndReason) []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var marked []Match
	for _, rec := range r.matches {
		if rec.PodUID == podUID && slices.ContainsFunc(rec.marks, func(m mark) bool { return m.reason == reason }) {
			marked = append(marked, rec.Match)
		}
	}
	slices.SortFunc(marked, func(a, b Match) int {
		return cmp.Or(cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.ID, b.ID))
	})
	ids := make([]string, len(marked))
	for i, m := range marked {
		ids[i] = m.ID
	}
	return ids
}

// Release removes a match. A later report carrying it brings it back. A
// confirmed match ends for its mark, or as ended by request.
func (r *Registry) Release(id string) {
	r.mu.Lock()
	defer r.unlock()

	r.remove(id)
}

func (r *Registry) remove(id string) {
	rec, ok := r.matches[id]
	if !ok {
		return
	}
	delete(r.matches, id)
	r.settleIdle(rec.PodUID)
	if !rec.pending {
		r.ended(rec.Match, cmp.Or(rec.ending(), EndRequested))
	}
}

// Revoke removes a match as Release does and refuses its id for RevokedFor, for
// an order that was given up on but may still have reached its server.
func (r *Registry) Revoke(id string) {
	r.mu.Lock()
	defer r.unlock()

	r.expireRevoked()
	r.remove(id)
	r.revoked[id] = r.now()
}

// Report replaces what a pod hosts and runs. Namespace, server, pod UID and
// group of every match are taken from the arguments, never from the report; the
// rest is stored as it comes, so validate it first. An id another pod holds is
// dropped and returned in heldElsewhere with that pod's server name. The
// reported ids that are revoked are returned in toEnd and not stored. changed
// says that the pod's matches or hosted games are not what they were. A
// confirmed match the report lacks ends for its mark, or as finished; a match
// reported without having been ordered here starts no event. A forgotten pod's
// report is not stored, and every match it lists is returned in toEnd.
func (r *Registry) Report(
	namespace, podUID, server, group string, rep Report,
) (toEnd []string, heldElsewhere map[string]string, changed bool) {
	r.mu.Lock()
	defer r.unlock()

	r.expireRevoked()
	if r.isForgotten(podUID) {
		for _, m := range rep.Matches {
			toEnd = append(toEnd, m.ID)
		}
		return toEnd, nil, false
	}
	matchesBefore, gamesBefore := r.podMatches(podUID), r.games[podUID]
	r.games[podUID] = slices.Clone(rep.Games)
	confirmed := make(map[string]record)
	maps.DeleteFunc(r.matches, func(id string, rec record) bool {
		if rec.PodUID == podUID && !rec.pending {
			confirmed[id] = rec
			return true
		}
		return false
	})

	for _, m := range rep.Matches {
		if _, ok := r.revoked[m.ID]; ok {
			toEnd = append(toEnd, m.ID)
			continue
		}
		held, ok := r.matches[m.ID]
		if ok && held.PodUID != podUID {
			if heldElsewhere == nil {
				heldElsewhere = make(map[string]string)
			}
			heldElsewhere[m.ID] = held.Server
			continue
		}
		m.Namespace, m.Server, m.PodUID, m.Group = namespace, server, podUID, group
		if before, ok := confirmed[m.ID]; ok {
			held = before
			delete(confirmed, m.ID)
		}
		m.Since = held.Since
		if m.Since.IsZero() {
			m.Since = r.now()
		}
		held.Match = m.clone()
		r.matches[m.ID] = held
	}
	for _, rec := range sortedByName(confirmed) {
		r.ended(rec.Match, cmp.Or(rec.ending(), EndFinished))
	}
	r.settleIdle(podUID)
	changed = !maps.EqualFunc(matchesBefore, r.podMatches(podUID), Match.equals) ||
		!slices.Equal(sortedSet(gamesBefore), sortedSet(rep.Games))
	return toEnd, heldElsewhere, changed
}

func (r *Registry) isForgotten(podUID string) bool {
	at, ok := r.forgotten[podUID]
	return ok && r.now().Sub(at) < forgottenFor
}

func (r *Registry) podMatches(podUID string) map[string]Match {
	out := make(map[string]Match)
	for id, rec := range r.matches {
		if rec.PodUID == podUID {
			out[id] = rec.Match
		}
	}
	return out
}

func (m Match) equals(o Match) bool {
	return m.ID == o.ID && m.Game == o.Game && m.Number == o.Number &&
		m.Namespace == o.Namespace && m.Server == o.Server && m.PodUID == o.PodUID && m.Group == o.Group &&
		m.State == o.State && m.MaxPlayers == o.MaxPlayers && maps.Equal(m.Attributes, o.Attributes) &&
		slices.Equal(sortedSet(m.Players), sortedSet(o.Players)) &&
		slices.Equal(sortedSet(m.Beyond), sortedSet(o.Beyond))
}

func sortedSet(values []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(values)))
}

// Forget drops everything about a pod that is gone and refuses its later
// reports for forgottenFor. Its confirmed matches end as server lost, whatever
// their mark.
func (r *Registry) Forget(podUID string) {
	r.mu.Lock()
	defer r.unlock()

	now := r.now()
	maps.DeleteFunc(r.forgotten, func(_ string, at time.Time) bool { return now.Sub(at) >= forgottenFor })
	r.forgotten[podUID] = now
	if len(r.forgotten) > forgottenMax {
		oldest := slices.MinFunc(slices.Collect(maps.Keys(r.forgotten)), func(a, b string) int {
			return cmp.Or(r.forgotten[a].Compare(r.forgotten[b]), cmp.Compare(a, b))
		})
		delete(r.forgotten, oldest)
	}
	delete(r.games, podUID)
	delete(r.refusals, podUID)
	delete(r.idleSince, podUID)
	lost := make(map[string]record)
	maps.DeleteFunc(r.matches, func(id string, rec record) bool {
		if rec.PodUID != podUID {
			return false
		}
		if !rec.pending {
			lost[id] = rec
		}
		return true
	})
	for _, rec := range sortedByName(lost) {
		r.ended(rec.Match, EndServerLost)
	}
}

func sortedByName(records map[string]record) []record {
	return slices.SortedFunc(maps.Values(records), func(a, b record) int {
		return cmp.Or(cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.ID, b.ID))
	})
}

// Reported says whether the pod has sent a report that was stored; a forgotten
// pod's never are. Until then OnPod counts only what was ordered from it here.
func (r *Registry) Reported(podUID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, ok := r.games[podUID]
	return ok
}

// Hosts says whether the pod's last report listed the game.
func (r *Registry) Hosts(podUID, game string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Contains(r.games[podUID], game)
}

// OnPod counts the pod's matches, ordered ones included.
func (r *Registry) OnPod(podUID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.onPod(podUID)
}

func (r *Registry) onPod(podUID string) int {
	n := 0
	for _, rec := range r.matches {
		if rec.PodUID == podUID {
			n++
		}
	}
	return n
}

// Live counts the matches of a game in a namespace, ordered ones included.
func (r *Registry) Live(namespace, game string) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.live(namespace, game)
}

func (r *Registry) live(namespace, game string) int {
	n := 0
	for _, rec := range r.matches {
		if rec.Namespace == namespace && rec.Game == game {
			n++
		}
	}
	return n
}

// Find returns the match with that id, if the namespace holds it.
func (r *Registry) Find(namespace, id string) (Match, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.matches[id]
	if !ok || rec.Namespace != namespace {
		return Match{}, false
	}
	return rec.clone(), true
}

// Matches returns the namespace's matches, sorted by name, then id.
func (r *Registry) Matches(namespace string) []Match {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []Match
	for _, rec := range r.matches {
		if rec.Namespace == namespace {
			out = append(out, rec.clone())
		}
	}
	slices.SortFunc(out, func(a, b Match) int {
		return cmp.Or(cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.ID, b.ID))
	})
	return out
}

func (r *Registry) freeNumber(namespace, game string) int32 {
	taken := make(map[int32]bool)
	for _, rec := range r.matches {
		if rec.Namespace == namespace && rec.Game == game {
			taken[rec.Number] = true
		}
	}
	n := int32(1)
	for taken[n] {
		n++
	}
	return n
}

func (r *Registry) expireRevoked() {
	now := r.now()
	maps.DeleteFunc(r.revoked, func(_ string, at time.Time) bool { return now.Sub(at) >= RevokedFor })
}
