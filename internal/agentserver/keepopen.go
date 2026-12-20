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
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/openmatches"
)

type keptGame struct{ namespace, game string }

// Keeper starts rounds of each game until openMatches of them wait for players.
type Keeper struct {
	s *Server

	mu     sync.Mutex
	states map[keptGame]openmatches.State
	seen   map[keptGame]openmatches.Seen
	dirty  map[string]bool
	again  time.Duration

	wake   chan struct{}
	starts sync.WaitGroup
}

func newKeeper(s *Server) *Keeper {
	return &Keeper{
		s:      s,
		states: map[keptGame]openmatches.State{},
		seen:   map[keptGame]openmatches.Seen{},
		dirty:  map[string]bool{},
		again:  openmatches.Tick,
		wake:   make(chan struct{}, 1),
	}
}

func (s *Server) Keeper() *Keeper { return s.keeper }

func (k *Keeper) NeedLeaderElection() bool { return true }

func (k *Keeper) Start(ctx context.Context) error {
	ctx = log.IntoContext(ctx, log.FromContext(ctx).WithName("keepopen"))
	defer k.starts.Wait()
	next := time.Now()
	for {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-k.wake:
			timer.Stop()
			for _, namespace := range k.takeDirty() {
				k.look(ctx, namespace)
			}
		case <-timer.C:
			k.lookEverywhere(ctx)
			next = time.Now().Add(openmatches.Tick)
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

func (k *Keeper) poke(namespace string) {
	k.mu.Lock()
	k.dirty[namespace] = true
	k.mu.Unlock()
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

func (k *Keeper) wait() { k.starts.Wait() }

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

func (k *Keeper) lookEverywhere(ctx context.Context) {
	var groups spawneryv1alpha1.ServerGroupList
	if err := k.s.opts.State.Reader.List(ctx, &groups); err != nil {
		log.FromContext(ctx).V(1).Info("could not list server groups to keep rounds waiting", "reason", err.Error())
		return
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
	k.mu.Unlock()

	slices.Sort(namespaces)
	for _, namespace := range namespaces {
		k.look(ctx, namespace)
	}
}

func (k *Keeper) look(ctx context.Context, namespace string) {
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
	now := s.opts.Clock()

	for _, name := range slices.Sorted(maps.Keys(owners)) {
		group, game := gameOwner(groups.Items, name)
		key := keptGame{namespace, name}
		var rounds []openmatches.Round
		for _, m := range matches {
			if m.Game != name {
				continue
			}
			rounds = append(rounds, openmatches.Round{
				ID:         m.ID,
				Number:     m.Number,
				State:      m.State,
				Seats:      len(m.Players),
				MaxPlayers: int(m.MaxPlayers),
				Marked:     m.Attributes[openmatches.Marker] == openmatches.MarkerValue,
				Joinable:   joinable(state, leaving, m),
			})
		}
		g := openmatches.Game{
			OpenMatches:     int(game.WaitingMatches()),
			MaxMatches:      int(ptr.Deref(game.MaxMatches, 0)),
			Live:            len(rounds),
			FreePlaces:      freePlaces(s.placeCandidates(state, leaving, group, game), group.Spec.Matches.PerServer),
			AwaitingReports: s.awaitingReports(state, group.Name),
		}

		k.mu.Lock()
		d, st := openmatches.Decide(g, rounds, k.states[key], now)
		k.states[key] = st
		k.seen[key] = openmatches.Seen{
			Group: group.Name, OpenMatches: game.WaitingMatches(), Waiting: int32(d.Waiting), Short: d.Short,
		}
		k.again = min(k.again, d.Again)
		k.mu.Unlock()

		if d.Start {
			k.starts.Add(1)
			go k.start(ctx, logger, key, group, game)
		}
	}
}

func (k *Keeper) start(
	ctx context.Context,
	logger logr.Logger,
	key keptGame,
	group *spawneryv1alpha1.ServerGroup,
	game *spawneryv1alpha1.GameSpec,
) {
	defer k.starts.Done()
	_, result := k.s.placeMatch(ctx, logger, key.namespace, group, game,
		map[string]string{openmatches.Marker: openmatches.MarkerValue})
	k.mu.Lock()
	k.states[key] = openmatches.Answered(k.states[key], keptOutcome(result), k.s.opts.Clock())
	k.mu.Unlock()
	k.poke(key.namespace)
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

func freePlaces(cands []placeCandidate, perServer int32) int {
	n := 0
	for _, c := range cands {
		n += int(perServer) - c.Matches
	}
	return n
}
