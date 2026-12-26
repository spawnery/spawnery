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
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/openmatches"
	"github.com/spawnery/spawnery/internal/phase"
)

const (
	reasonMatchNotOpened = "MatchNotOpened"
	actionKeepOpen       = "KeepOpen"
)

type keptGame struct{ namespace, game string }

// Keeper starts rounds of each game until openMatches of them wait for players,
// and ends the marked empty rounds beyond that.
type Keeper struct {
	s *Server

	mu        sync.Mutex
	states    map[keptGame]openmatches.State
	seen      map[keptGame]openmatches.Seen
	dirty     map[string]bool
	again     time.Duration
	ending    map[string]bool       // ids of the rounds whose surplus end is in flight
	notOpened map[keptGame][]string // notes of the Warning events the next look records

	wake chan struct{}
	busy sync.WaitGroup

	betweenChecks func() // tests land a seat between endSurplus's two looks at the round
	looking       func(namespace string)
}

// lookGap spaces the looks at one namespace as a report, a start, an end and
// an answer each poke it, often within milliseconds of each other.
const lookGap = 500 * time.Millisecond

// lookGate holds a poke back until lookGap has passed since the namespace's
// last look; the pokes that meet there make one look.
type lookGate struct {
	last map[string]time.Time
	owed map[string]bool
}

func newLookGate() *lookGate {
	return &lookGate{last: map[string]time.Time{}, owed: map[string]bool{}}
}

func (g *lookGate) poke(namespace string) { g.owed[namespace] = true }

func (g *lookGate) looked(namespace string, at time.Time) {
	g.last[namespace] = at
	delete(g.owed, namespace)
}

// due returns the owed namespaces whose gap is over, sorted, and when the
// next owed look is due: now if any is ready, zero for none owed.
func (g *lookGate) due(now time.Time) (ready []string, next time.Time) {
	for namespace := range g.owed {
		at := g.last[namespace].Add(lookGap)
		if !now.Before(at) {
			at = now
			ready = append(ready, namespace)
		}
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	slices.Sort(ready)
	return ready, next
}

func newKeeper(s *Server) *Keeper {
	return &Keeper{
		s:         s,
		states:    map[keptGame]openmatches.State{},
		seen:      map[keptGame]openmatches.Seen{},
		dirty:     map[string]bool{},
		again:     openmatches.Tick,
		ending:    map[string]bool{},
		notOpened: map[keptGame][]string{},
		wake:      make(chan struct{}, 1),
	}
}

func (s *Server) Keeper() *Keeper { return s.keeper }

func (k *Keeper) NeedLeaderElection() bool { return true }

func (k *Keeper) Start(ctx context.Context) error {
	ctx = log.IntoContext(ctx, log.FromContext(ctx).WithName("keepopen"))
	defer k.busy.Wait()
	gate := newLookGate()
	next := time.Now()
	for {
		wakeAt := next
		if _, owed := gate.due(time.Now()); !owed.IsZero() && owed.Before(wakeAt) {
			wakeAt = owed
		}
		timer := time.NewTimer(time.Until(wakeAt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-k.wake:
			timer.Stop()
			for _, namespace := range k.takeDirty() {
				gate.poke(namespace)
			}
		case <-timer.C:
		}
		if now := time.Now(); !now.Before(next) {
			for _, namespace := range k.lookEverywhere(ctx) {
				gate.looked(namespace, now)
			}
			next = now.Add(openmatches.Tick)
		}
		ready, _ := gate.due(time.Now())
		for _, namespace := range ready {
			gate.looked(namespace, time.Now())
			k.look(ctx, namespace)
		}
		if soon := time.Now().Add(k.takeAgain()); soon.Before(next) {
			next = soon
		}
	}
}

func (k *Keeper) Seen(namespace, game string) (openmatches.Seen, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	seen, ok := k.seen[keptGame{namespace, game}]
	return seen, ok
}

func (k *Keeper) MatchStarted(match.Match) {}

// MatchEnded backs a game off when a round the operator started leaves before
// its host opened it; no other end says anything about the host.
func (k *Keeper) MatchEnded(m match.Match, reason match.EndReason) {
	k.s.seats.gone(m.ID)
	if reason != match.EndFinished || m.State != match.Starting ||
		m.Attributes[openmatches.Marker] != openmatches.MarkerValue {
		return
	}
	key := keptGame{m.Namespace, m.Game}
	k.mu.Lock()
	st := openmatches.NotOpened(k.states[key], k.s.opts.Clock())
	k.states[key] = st
	k.notOpened[key] = append(k.notOpened[key], fmt.Sprintf(
		"match %s was still starting when its server ended it; the operator starts the next round of %s in %s",
		m.Name(), m.Game, st.Host.Step))
	k.mu.Unlock()
	k.poke(m.Namespace)
}

func (k *Keeper) poke(namespace string) {
	k.mu.Lock()
	k.dirty[namespace] = true
	k.mu.Unlock()
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

func (k *Keeper) wait() { k.busy.Wait() }

func (k *Keeper) takeDirty() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	namespaces := slices.Sorted(maps.Keys(k.dirty))
	clear(k.dirty)
	return namespaces
}

func (k *Keeper) takeAgain() time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	again := k.again
	k.again = openmatches.Tick
	return again
}

func (k *Keeper) lookEverywhere(ctx context.Context) []string {
	var groups spawneryv1alpha1.ServerGroupList
	if err := k.s.opts.State.Reader.List(ctx, &groups); err != nil {
		log.FromContext(ctx).V(1).Info("could not list server groups to keep rounds waiting", "reason", err.Error())
		return nil
	}
	byNamespace := map[string][]spawneryv1alpha1.ServerGroup{}
	for _, g := range groups.Items {
		byNamespace[g.Namespace] = append(byNamespace[g.Namespace], g)
	}
	owned := map[keptGame]bool{}
	var namespaces []string
	for namespace, inNamespace := range byNamespace {
		owners := match.Owners(inNamespace)
		if len(owners) == 0 {
			continue
		}
		namespaces = append(namespaces, namespace)
		for game := range owners {
			owned[keptGame{namespace, game}] = true
		}
	}

	k.mu.Lock()
	for key, st := range k.states {
		if !owned[key] && !st.InFlight {
			delete(k.states, key)
			delete(k.seen, key)
		}
	}
	maps.DeleteFunc(k.notOpened, func(key keptGame, _ []string) bool { return !owned[key] })
	k.mu.Unlock()

	slices.Sort(namespaces)
	for _, namespace := range namespaces {
		k.look(ctx, namespace)
	}
	return namespaces
}

func (k *Keeper) look(ctx context.Context, namespace string) {
	if k.looking != nil {
		k.looking(namespace)
	}
	s := k.s
	if s.opts.Matches == nil {
		return
	}
	logger := log.FromContext(ctx).WithValues("namespace", namespace)
	var groups spawneryv1alpha1.ServerGroupList
	if err := s.opts.State.Reader.List(ctx, &groups, client.InNamespace(namespace)); err != nil {
		logger.V(1).Info("could not list server groups to keep rounds waiting", "reason", err.Error())
		return
	}
	owners := match.Owners(groups.Items)
	if len(owners) == 0 {
		return
	}
	state, err := s.opts.State.Build(ctx, namespace, netstate.ForProxies)
	if err != nil {
		logger.V(1).Info("could not read the network to keep rounds waiting", "reason", err.Error())
		return
	}
	leaving, err := s.leavingServers(ctx, namespace)
	if err != nil {
		logger.V(1).Info("could not list servers to keep rounds waiting", "reason", err.Error())
		return
	}
	matches := s.opts.Matches.Matches(namespace)
	surplusMarked := map[string]bool{}
	for _, pod := range podsOf(matches) {
		for _, id := range s.opts.Matches.Marked(pod, match.EndSurplus) {
			surplusMarked[id] = true
		}
	}
	now := s.opts.Clock()

	for _, name := range slices.Sorted(maps.Keys(owners)) {
		group, game := gameOwner(groups.Items, name)
		key := keptGame{namespace, name}
		var rounds []openmatches.Round
		for _, m := range matches {
			if m.Game == name {
				rounds = append(rounds, s.roundOf(state, leaving, m))
			}
		}
		free, currentFree := freePlaces(s.placeCandidates(state, leaving, group, game), group.Spec.Matches.PerServer)
		g := openmatches.Game{
			OpenMatches:     int(game.WaitingMatches()),
			MaxMatches:      int(ptr.Deref(game.MaxMatches, 0)),
			Live:            len(rounds),
			FreePlaces:      free,
			CurrentFree:     currentFree,
			AwaitingReports: s.awaitingReports(state, group.Name),
		}

		k.mu.Lock()
		var resend []string
		for i := range rounds {
			id := rounds[i].ID
			if surplusMarked[id] && !k.ending[id] {
				k.ending[id] = true
				resend = append(resend, id)
			}
			rounds[i].Ending = k.ending[id] || s.opts.Matches.EndStanding(id)
		}
		d, st := openmatches.Decide(g, rounds, k.states[key], now)
		k.states[key] = st
		k.seen[key] = openmatches.Seen{
			Group: group.Name, OpenMatches: game.WaitingMatches(), Waiting: int32(d.Waiting), Short: d.Short,
		}
		k.again = min(k.again, d.Again)
		notes := k.notOpened[key]
		delete(k.notOpened, key)
		for _, id := range d.Surplus {
			k.ending[id] = true
		}
		k.mu.Unlock()

		if s.opts.Recorder != nil {
			for _, note := range notes {
				s.opts.Recorder.Eventf(group, nil, corev1.EventTypeWarning, reasonMatchNotOpened, actionKeepOpen, "%s", note)
			}
		}
		if d.Start {
			k.busy.Add(1)
			go k.start(ctx, logger, key, group, game, d.Move)
		}
		for _, id := range d.Surplus {
			k.busy.Add(1)
			go k.endSurplus(ctx, logger, namespace, id)
		}
		for _, id := range resend {
			k.busy.Add(1)
			go k.resendSurplus(ctx, logger, namespace, id)
		}
	}
}

func podsOf(matches []match.Match) []string {
	var pods []string
	for _, m := range matches {
		if !slices.Contains(pods, m.PodUID) {
			pods = append(pods, m.PodUID)
		}
	}
	return pods
}

func (s *Server) roundOf(state *agentpb.NetworkState, leaving map[string]bool, m match.Match) openmatches.Round {
	srv := serverOf(state, m)
	return openmatches.Round{
		ID:         m.ID,
		Number:     m.Number,
		State:      m.State,
		Seats:      len(m.Players),
		Beyond:     len(m.Beyond),
		MaxPlayers: int(m.MaxPlayers),
		Marked:     m.Attributes[openmatches.Marker] == openmatches.MarkerValue,
		Joinable:   joinable(state, leaving, m),
		Leaving: leaving[m.Server] ||
			slices.Contains([]phase.Phase{phase.Retiring, phase.Draining}, phase.Phase(srv.GetPhase())),
		Outdated: srv.GetStale(),
		Pending:  s.opts.Matches.Pending(m.ID),
		Since:    m.Since,
	}
}

func (k *Keeper) start(
	ctx context.Context,
	logger logr.Logger,
	key keptGame,
	group *spawneryv1alpha1.ServerGroup,
	game *spawneryv1alpha1.GameSpec,
	move bool,
) {
	defer k.busy.Done()
	_, result := k.s.placeMatch(ctx, logger, key.namespace, group, game,
		map[string]string{openmatches.Marker: openmatches.MarkerValue}, move)
	if result == placed {
		MatchesKeptOpen.WithLabelValues(key.namespace, key.game).Inc()
	}
	k.mu.Lock()
	k.states[key] = openmatches.Answered(k.states[key], keptOutcome(result), k.s.opts.Clock())
	k.mu.Unlock()
	k.poke(key.namespace)
}

// endSurplus marks the round before it looks at it again, so a seat asked
// after the look either keeps the round or is not asked: see seatsAsked.
func (k *Keeper) endSurplus(ctx context.Context, logger logr.Logger, namespace, id string) {
	defer k.busy.Done()
	defer func() {
		k.mu.Lock()
		delete(k.ending, id)
		k.mu.Unlock()
	}()
	s := k.s
	s.opts.Matches.Ending(id, match.EndSurplus)
	// held before Find: a grant's report is stored before it clears held.
	held := s.seats.held(id)
	if k.betweenChecks != nil {
		k.betweenChecks()
	}
	m, ok := s.opts.Matches.Find(namespace, id)
	if held || !ok || !k.stillEndable(ctx, m) {
		s.opts.Matches.Unmark(id, match.EndSurplus)
		return
	}
	k.orderSurplusEnd(ctx, logger, m)
}

// resendSurplus orders again the end of a round whose surplus mark outlived
// an order that did not land; no seat is asked while the mark stands.
func (k *Keeper) resendSurplus(ctx context.Context, logger logr.Logger, namespace, id string) {
	defer k.busy.Done()
	defer func() {
		k.mu.Lock()
		delete(k.ending, id)
		k.mu.Unlock()
	}()
	// An end in flight may have kept the round after the look read its mark.
	m, ok := k.s.opts.Matches.Find(namespace, id)
	if !ok || !slices.Contains(k.s.opts.Matches.Marked(m.PodUID, match.EndSurplus), id) {
		return
	}
	k.orderSurplusEnd(ctx, logger, m)
}

func (k *Keeper) orderSurplusEnd(ctx context.Context, logger logr.Logger, m match.Match) {
	switch result, _ := k.s.orderEnd(ctx, logger, m, match.EndSurplus); result {
	case ended, endUnknown:
		logger.Info("ended a kept round as surplus", "server", m.Server, "match", m.Name())
	default:
		logger.V(1).Info("could not end a kept round as surplus", "server", m.Server, "match", m.Name(),
			"result", result)
	}
}

func (k *Keeper) stillEndable(ctx context.Context, m match.Match) bool {
	if len(m.Players) > 0 || len(m.Beyond) > 0 {
		return false
	}
	state, err := k.s.opts.State.Build(ctx, m.Namespace, netstate.ForProxies)
	if err != nil {
		return false
	}
	leaving, err := k.s.leavingServers(ctx, m.Namespace)
	if err != nil {
		return false
	}
	return k.s.roundOf(state, leaving, m).Endable()
}

func keptOutcome(result placeResult) openmatches.Outcome {
	switch result {
	case placed:
		return openmatches.Started
	case placeNoServer:
		return openmatches.NoServer
	case placeAllRefused:
		return openmatches.AllRefused
	case placeGameFull:
		return openmatches.GameFull
	default:
		return openmatches.Held
	}
}

func freePlaces(cands []placeCandidate, perServer int32) (all, current int) {
	for _, c := range cands {
		all += int(perServer) - c.Matches
		if !c.Outdated {
			current += int(perServer) - c.Matches
		}
	}
	return all, current
}
