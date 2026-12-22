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

package webserver

import (
	"context"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

const (
	// metrics-server measures every 15 seconds by default.
	InstanceHistoryStep = 15 * time.Second
	GroupHistoryStep    = time.Minute
	HistoryPoints       = 60

	slotsPerGroupPoint = int64(GroupHistoryStep / InstanceHistoryStep)
)

// GroupSeries holds one value per step, the newest last; null is a step
// nothing was recorded in.
type GroupSeries struct {
	Players []*int64 `json:"players"`
	Slots   []*int64 `json:"slots"`
	Ready   []*int64 `json:"ready"`
}

type GroupsHistory struct {
	StepSeconds int                    `json:"stepSeconds"`
	Groups      map[string]GroupSeries `json:"groups"`
	ProxyGroups map[string]GroupSeries `json:"proxyGroups"`
}

// InstanceHistory holds one value per step, the newest last; null is a value
// that was not measured.
type InstanceHistory struct {
	StepSeconds   int        `json:"stepSeconds"`
	Players       []*int64   `json:"players"`
	TPS           []*float64 `json:"tps"`
	MSPT          []*float64 `json:"mspt"`
	CPUMillicores []*int64   `json:"cpuMillicores"`
	MemoryBytes   []*int64   `json:"memoryBytes"`
	HeapBytes     []*int64   `json:"heapBytes"`
}

type groupPoint struct {
	players, slots, ready *int64
}

type instancePoint struct {
	players, cpu, memory, heap *int64
	tps, mspt                  *float64
}

type series[T any] struct {
	last   int64
	points []T
}

func (s *series[T]) put(slot int64, point T) {
	if len(s.points) > 0 && slot <= s.last {
		s.points[len(s.points)-1] = point
		return
	}
	s.points = append(s.upTo(slot-1), point)
	s.points = s.points[max(0, len(s.points)-HistoryPoints):]
	s.last = slot
}

// upTo is a copy that ends at slot, with empty points for what is missing.
func (s *series[T]) upTo(slot int64) []T {
	out := make([]T, len(s.points), HistoryPoints+1)
	copy(out, s.points)
	if len(out) > 0 {
		out = append(out, make([]T, min(max(0, slot-s.last), HistoryPoints))...)
	}
	return out[max(0, len(out)-HistoryPoints):]
}

type namespaceHistory struct {
	groups      map[string]*series[groupPoint]
	proxyGroups map[string]*series[groupPoint]
	instances   map[string]*series[instancePoint]
}

// History records what the web interface draws as lines. It lives in the
// leader's memory, so a new leader starts without one.
type History struct {
	snapshots *SnapshotSource
	reader    client.Reader
	namespace string

	mu    sync.Mutex
	began time.Time
	slot  int64
	nets  map[string]*namespaceHistory
}

var (
	_ manager.Runnable               = (*History)(nil)
	_ manager.LeaderElectionRunnable = (*History)(nil)
)

// NewHistory records every network in watchNamespace, or in all namespaces if
// that is empty.
func NewHistory(snapshots *SnapshotSource, reader client.Reader, watchNamespace string) *History {
	return &History{
		snapshots: snapshots,
		reader:    reader,
		namespace: watchNamespace,
		nets:      make(map[string]*namespaceHistory),
	}
}

func (h *History) NeedLeaderElection() bool { return true }

func (h *History) Start(ctx context.Context) error {
	ticker := time.NewTicker(InstanceHistoryStep)
	defer ticker.Stop()
	for {
		h.sample(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (h *History) sample(ctx context.Context) {
	now := h.snapshots.now()
	logger := log.FromContext(ctx).WithName("webhistory")

	var networks spawneryv1alpha1.NetworkList
	var opts []client.ListOption
	if h.namespace != "" {
		opts = append(opts, client.InNamespace(h.namespace))
	}
	if err := h.reader.List(ctx, &networks, opts...); err != nil {
		logger.V(1).Info("could not list networks", "error", err.Error())
	}
	seen := make(map[string]bool, len(networks.Items))
	snaps := make(map[string]*Snapshot, len(networks.Items))
	for i := range networks.Items {
		ns := networks.Items[i].Namespace
		if seen[ns] {
			continue
		}
		seen[ns] = true
		snap, err := h.snapshots.Snapshot(ctx, ns)
		if err != nil {
			logger.V(1).Info("could not read a network", "namespace", ns, "error", err.Error())
			continue
		}
		snaps[ns] = snap
	}
	h.record(now, snaps)
}

func (h *History) record(now time.Time, snaps map[string]*Snapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.began.IsZero() {
		h.began = now
	}
	// Rounded, so that a ticker a few milliseconds off neither skips a slot
	// nor fills one twice.
	h.slot = int64(now.Sub(h.began).Round(InstanceHistoryStep) / InstanceHistoryStep)
	for ns, snap := range snaps {
		h.recordLocked(ns, snap)
	}
	h.expireLocked()
}

func (h *History) recordLocked(ns string, snap *Snapshot) {
	net := h.nets[ns]
	if net == nil {
		net = &namespaceHistory{
			groups:      make(map[string]*series[groupPoint]),
			proxyGroups: make(map[string]*series[groupPoint]),
			instances:   make(map[string]*series[instancePoint]),
		}
		h.nets[ns] = net
	}

	for i := range snap.Servers {
		srv := &snap.Servers[i]
		point := instancePoint{
			tps:  positive(srv.TPS),
			mspt: positive(srv.MSPT),
			heap: positive(srv.HeapUsedBytes),
		}
		if srv.reported {
			point.players = ptrTo(int64(srv.Players))
		}
		point.cpu, point.memory = measured(srv.Usage)
		put(net.instances, srv.Name, h.slot, point)
	}
	for i := range snap.Proxies {
		p := &snap.Proxies[i]
		point := instancePoint{heap: positive(p.HeapUsedBytes)}
		if p.reported {
			point.players = ptrTo(int64(p.Players))
		}
		point.cpu, point.memory = measured(p.Usage)
		put(net.instances, p.Name, h.slot, point)
	}

	minute := h.slot / slotsPerGroupPoint
	for i := range snap.ServerGroups {
		g := &snap.ServerGroups[i]
		var slots, ready int64
		var heard hearing
		for j := range snap.Servers {
			srv := &snap.Servers[j]
			if srv.Group != g.Name {
				continue
			}
			heard.add(srv.Ready || srv.LostReady, srv.reported)
			if !srv.Ready || srv.Retiring {
				continue
			}
			ready++
			if srv.PlayableSlots > 0 {
				slots += int64(srv.PlayableSlots)
			} else {
				slots += int64(srv.Slots)
			}
		}
		put(net.groups, g.Name, minute, groupPoint{players: heard.count(g.OnlinePlayers), slots: &slots, ready: &ready})
	}
	for i := range snap.ProxyGroups {
		g := &snap.ProxyGroups[i]
		var slots, ready int64
		var heard hearing
		for j := range snap.Proxies {
			p := &snap.Proxies[j]
			if p.Group != g.Name {
				continue
			}
			heard.add(p.Ready, p.reported)
			if !p.Ready || p.Retiring || p.Draining {
				continue
			}
			ready++
			slots += int64(p.Slots)
		}
		put(net.proxyGroups, g.Name, minute, groupPoint{players: heard.count(g.ConnectedPlayers), slots: &slots, ready: &ready})
	}
}

// hearing tells a group without players from one whose agents all keep silent,
// which its status shows as 0 as well.
type hearing struct{ up, reported bool }

func (h *hearing) add(up, reported bool) {
	h.up = h.up || up
	h.reported = h.reported || reported
}

func (h *hearing) count(players int32) *int64 {
	if h.up && !h.reported {
		return nil
	}
	return ptrTo(int64(players))
}

func (h *History) expireLocked() {
	minute := h.slot / slotsPerGroupPoint
	for ns, net := range h.nets {
		expire(net.instances, h.slot)
		expire(net.groups, minute)
		expire(net.proxyGroups, minute)
		if len(net.instances)+len(net.groups)+len(net.proxyGroups) == 0 {
			delete(h.nets, ns)
		}
	}
}

func (h *History) Groups(namespace string) GroupsHistory {
	h.mu.Lock()
	defer h.mu.Unlock()

	out := GroupsHistory{
		StepSeconds: int(GroupHistoryStep / time.Second),
		Groups:      map[string]GroupSeries{},
		ProxyGroups: map[string]GroupSeries{},
	}
	net := h.nets[namespace]
	if net == nil {
		return out
	}
	minute := h.slot / slotsPerGroupPoint
	for name, s := range net.groups {
		out.Groups[name] = groupSeries(s.upTo(minute))
	}
	for name, s := range net.proxyGroups {
		out.ProxyGroups[name] = groupSeries(s.upTo(minute))
	}
	return out
}

func (h *History) Instance(namespace, name string) (InstanceHistory, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	net := h.nets[namespace]
	if net == nil || net.instances[name] == nil {
		return InstanceHistory{}, false
	}
	points := net.instances[name].upTo(h.slot)
	return InstanceHistory{
		StepSeconds:   int(InstanceHistoryStep / time.Second),
		Players:       column(points, func(p instancePoint) *int64 { return p.players }),
		TPS:           column(points, func(p instancePoint) *float64 { return p.tps }),
		MSPT:          column(points, func(p instancePoint) *float64 { return p.mspt }),
		CPUMillicores: column(points, func(p instancePoint) *int64 { return p.cpu }),
		MemoryBytes:   column(points, func(p instancePoint) *int64 { return p.memory }),
		HeapBytes:     column(points, func(p instancePoint) *int64 { return p.heap }),
	}, true
}

func groupSeries(points []groupPoint) GroupSeries {
	return GroupSeries{
		Players: column(points, func(p groupPoint) *int64 { return p.players }),
		Slots:   column(points, func(p groupPoint) *int64 { return p.slots }),
		Ready:   column(points, func(p groupPoint) *int64 { return p.ready }),
	}
}

func column[P, V any](points []P, of func(P) *V) []*V {
	out := make([]*V, len(points))
	for i, p := range points {
		out[i] = of(p)
	}
	return out
}

func put[T any](all map[string]*series[T], name string, slot int64, point T) {
	s := all[name]
	if s == nil {
		s = &series[T]{}
		all[name] = s
	}
	s.put(slot, point)
}

func expire[T any](all map[string]*series[T], slot int64) {
	for name, s := range all {
		if slot-s.last >= HistoryPoints {
			delete(all, name)
		}
	}
}

func measured(u ResourceUsageView) (cpu, memory *int64) {
	if u.PodsMeasured == 0 {
		return nil, nil
	}
	return ptrTo(u.CPUUsedMillicores), ptrTo(u.MemoryUsedBytes)
}

// positive reads zero as not reported, as agent.Snapshot documents it.
func positive[T int64 | float64](v T) *T {
	if v <= 0 {
		return nil
	}
	return &v
}

func ptrTo[T any](v T) *T { return &v }
