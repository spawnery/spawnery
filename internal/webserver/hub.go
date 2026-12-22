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
	"encoding/json"
	"errors"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/manager"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/cloudevent"
	"github.com/spawnery/spawnery/internal/statepush"
)

const (
	MaxSSEClients          = 64
	DefaultRefreshInterval = 5 * time.Second
	subscriberBufferSize   = 16
	MaxRecentEvents        = 500
	forgetInterval         = time.Minute
)

var ErrTooManyClients = errors.New("too many open event streams")

type Event struct {
	Type string
	Data []byte
}

type CloudEventPayload struct {
	Kind      string    `json:"kind"`
	Subject   string    `json:"subject"`
	Group     string    `json:"group"`
	Message   string    `json:"message"`
	Warning   bool      `json:"warning"`
	Reason    string    `json:"reason,omitempty"`
	Match     string    `json:"match,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

type subscriber struct {
	ch chan Event
}

type Hub struct {
	snapshots *SnapshotSource
	refresh   time.Duration

	mu     sync.Mutex
	subs   map[string]map[*subscriber]struct{}
	recent map[string][]json.RawMessage
	total  int
	closed bool
}

var (
	_ cloudevent.Publisher           = (*Hub)(nil)
	_ statepush.Target               = (*Hub)(nil)
	_ manager.Runnable               = (*Hub)(nil)
	_ manager.LeaderElectionRunnable = (*Hub)(nil)
)

func NewHub(snapshots *SnapshotSource, refresh time.Duration) *Hub {
	if refresh <= 0 {
		refresh = DefaultRefreshInterval
	}
	return &Hub{
		snapshots: snapshots,
		refresh:   refresh,
		subs:      make(map[string]map[*subscriber]struct{}),
		recent:    make(map[string][]json.RawMessage),
	}
}

func (h *Hub) NeedLeaderElection() bool { return true }

// Subscribe puts what the hub remembers of the namespace's cloud events, if
// any, into the channel first, as one "recent" event.
func (h *Hub) Subscribe(namespace string) (<-chan Event, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.closed {
		ch := make(chan Event)
		close(ch)
		return ch, func() {}, nil
	}
	if h.total >= MaxSSEClients {
		return nil, nil, ErrTooManyClients
	}

	sub := &subscriber{ch: make(chan Event, subscriberBufferSize)}
	if recent := h.recent[namespace]; len(recent) > 0 {
		data, err := json.Marshal(recent)
		if err != nil {
			return nil, nil, err
		}
		sub.ch <- Event{Type: "recent", Data: data}
	}
	set := h.subs[namespace]
	if set == nil {
		set = make(map[*subscriber]struct{})
		h.subs[namespace] = set
	}
	set[sub] = struct{}{}
	h.total++

	unsub := func() {
		h.mu.Lock()
		h.dropLocked(namespace, sub)
		h.mu.Unlock()
	}
	return sub.ch, unsub, nil
}

func (h *Hub) Publish(namespace string, ev *agentpb.CloudEvent) {
	if ev == nil {
		return
	}

	now := time.Now()
	if h.snapshots != nil {
		now = h.snapshots.now()
	}
	data, err := json.Marshal(CloudEventPayload{
		Kind:      ev.GetKind(),
		Subject:   ev.GetSubject(),
		Group:     ev.GetGroup(),
		Message:   ev.GetMessage(),
		Warning:   ev.GetWarning(),
		Reason:    ev.GetReason(),
		Match:     ev.GetMatch(),
		Timestamp: now.UTC(),
	})
	if err != nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	recent := append(h.recent[namespace], data)
	h.recent[namespace] = recent[max(0, len(recent)-MaxRecentEvents):]
	h.fanoutLocked(namespace, Event{Type: "cloudevent", Data: data})
}

func (h *Hub) SendState(ctx context.Context, namespace string) {
	if h.snapshots == nil || !h.hasSubscribers(namespace) {
		return
	}
	h.snapshots.Invalidate(namespace)
	h.broadcastSnapshot(ctx, namespace)
}

func (h *Hub) Start(ctx context.Context) error {
	ticker := time.NewTicker(h.refresh)
	defer ticker.Stop()
	forget := time.NewTicker(forgetInterval)
	defer forget.Stop()

	for {
		select {
		case <-ctx.Done():
			h.closeAll()
			return nil
		case <-forget.C:
			h.forgetDeleted(ctx)
		case <-ticker.C:
			for _, ns := range h.activeNamespaces() {
				if ctx.Err() != nil {
					break
				}
				h.broadcastSnapshot(ctx, ns)
			}
		}
	}
}

// forgetDeleted drops the events of namespaces that no longer have a network.
func (h *Hub) forgetDeleted(ctx context.Context) {
	if h.snapshots == nil {
		return
	}
	// Collected before the list, which may not show a network created since.
	h.mu.Lock()
	gone := make(map[string]bool, len(h.recent))
	for ns := range h.recent {
		gone[ns] = true
	}
	h.mu.Unlock()
	if len(gone) == 0 {
		return
	}

	var networks spawneryv1alpha1.NetworkList
	if err := h.snapshots.Reader.List(ctx, &networks); err != nil {
		return
	}
	for i := range networks.Items {
		delete(gone, networks.Items[i].Namespace)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	for ns := range gone {
		delete(h.recent, ns)
	}
}

func (h *Hub) broadcastSnapshot(ctx context.Context, namespace string) {
	if h.snapshots == nil {
		return
	}
	snap, err := h.snapshots.Snapshot(ctx, namespace)
	if err != nil {
		return
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	h.fanout(namespace, Event{Type: "snapshot", Data: data})
}

func (h *Hub) hasSubscribers(namespace string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[namespace]) > 0
}

func (h *Hub) activeNamespaces() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.subs))
	for ns, set := range h.subs {
		if len(set) > 0 {
			out = append(out, ns)
		}
	}
	return out
}

func (h *Hub) fanout(namespace string, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fanoutLocked(namespace, ev)
}

func (h *Hub) fanoutLocked(namespace string, ev Event) {
	set := h.subs[namespace]
	for sub := range set {
		select {
		case sub.ch <- ev:
		default:
			h.dropLocked(namespace, sub)
		}
	}
}

func (h *Hub) dropLocked(namespace string, sub *subscriber) {
	set := h.subs[namespace]
	if _, ok := set[sub]; !ok {
		return
	}
	delete(set, sub)
	if len(set) == 0 {
		delete(h.subs, namespace)
	}
	h.total--
	close(sub.ch)
}

func (h *Hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.closed = true
	for ns, set := range h.subs {
		for sub := range set {
			close(sub.ch)
		}
		delete(h.subs, ns)
	}
	h.total = 0
}
