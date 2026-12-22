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
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/netstatus"
)

func newTestSnapshotSource(t *testing.T, namespaces ...string) (*SnapshotSource, *countingMetrics) {
	t.Helper()
	objs := make([]client.Object, 0, len(namespaces))
	for _, ns := range namespaces {
		objs = append(objs, &spawneryv1alpha1.Network{
			ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: ns},
			Spec:       spawneryv1alpha1.NetworkSpec{ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"}},
		})
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	now := time.Unix(30_000, 0).UTC()
	clock := func() time.Time { return now }
	agents := agent.New(clock, 15*time.Second)
	metrics := &countingMetrics{}
	src := &SnapshotSource{
		Reader: cl,
		Agents: agents,
		Status: netstatus.Source{
			Reader:  cl,
			Agents:  agents,
			Metrics: metrics,
			Clock:   clock,
		},
		Clock: clock,
	}
	return src, metrics
}

func TestHubForwardsCloudEventsAndStateToMatchingNamespaceOnly(t *testing.T) {
	src, metrics := newTestSnapshotSource(t, "ns-a", "ns-b")
	hub := NewHub(src, time.Hour)

	chA, unsubA, err := hub.Subscribe("ns-a")
	if err != nil {
		t.Fatalf("Subscribe(ns-a) error = %v", err)
	}
	defer unsubA()

	chB, unsubB, err := hub.Subscribe("ns-b")
	if err != nil {
		t.Fatalf("Subscribe(ns-b) error = %v", err)
	}
	defer unsubB()

	hub.Publish("ns-a", &agentpb.CloudEvent{
		Kind:    "MatchEnded",
		Subject: "lobby-1",
		Group:   "lobby",
		Message: "match bedwars-1 ended",
		Warning: true,
		Reason:  "finished",
		Match:   "m-1",
	})

	select {
	case ev := <-chA:
		if ev.Type != "cloudevent" {
			t.Fatalf("expected cloudevent, got %q", ev.Type)
		}
		var payload CloudEventPayload
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			t.Fatalf("unmarshal cloudevent: %v", err)
		}
		if payload.Kind != "MatchEnded" || payload.Subject != "lobby-1" || payload.Group != "lobby" || !payload.Warning || payload.Reason != "finished" || payload.Match != "m-1" || payload.Timestamp.IsZero() {
			t.Fatalf("unexpected cloudevent payload: %+v", payload)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cloudevent on ns-a")
	}

	select {
	case ev := <-chB:
		t.Fatalf("unexpected event on ns-b: %+v", ev)
	default:
	}

	hub.SendState(context.Background(), "ns-empty")
	if got := metrics.calls.Load(); got != 0 {
		t.Fatalf("expected 0 PodUsage calls for unwatched namespace, got %d", got)
	}

	hub.SendState(context.Background(), "ns-a")
	select {
	case ev := <-chA:
		if ev.Type != "snapshot" {
			t.Fatalf("expected snapshot, got %q", ev.Type)
		}
		var snap Snapshot
		if err := json.Unmarshal(ev.Data, &snap); err != nil {
			t.Fatalf("unmarshal snapshot: %v", err)
		}
		if snap.Network.Namespace != "ns-a" {
			t.Fatalf("expected ns-a snapshot, got %q", snap.Network.Namespace)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for snapshot on ns-a")
	}

	select {
	case ev := <-chB:
		t.Fatalf("unexpected snapshot on ns-b: %+v", ev)
	default:
	}
}

func TestHubEnforcesMaxSSEClients(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a")
	hub := NewHub(src, time.Hour)

	unsubs := make([]func(), 0, MaxSSEClients)
	for i := range MaxSSEClients {
		_, unsub, err := hub.Subscribe("ns-a")
		if err != nil {
			t.Fatalf("Subscribe %d failed: %v", i, err)
		}
		unsubs = append(unsubs, unsub)
	}

	if _, _, err := hub.Subscribe("ns-a"); !errors.Is(err, ErrTooManyClients) {
		t.Fatalf("expected ErrTooManyClients, got %v", err)
	}

	unsubs[0]()
	unsubs[0]()

	_, unsubNew, err := hub.Subscribe("ns-a")
	if err != nil {
		t.Fatalf("Subscribe after release failed: %v", err)
	}
	unsubNew()

	for _, u := range unsubs[1:] {
		u()
	}
}

func recentOf(t *testing.T, ch <-chan Event) []CloudEventPayload {
	t.Helper()
	select {
	case ev := <-ch:
		if ev.Type != "recent" {
			t.Fatalf("first event is %q, want recent", ev.Type)
		}
		var out []CloudEventPayload
		if err := json.Unmarshal(ev.Data, &out); err != nil {
			t.Fatalf("unmarshal recent: %v", err)
		}
		return out
	default:
		return nil
	}
}

func TestHubTellsANewSubscriberWhatHappenedBefore(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a", "ns-b")
	hub := NewHub(src, time.Hour)
	for i := range MaxRecentEvents + 1 {
		hub.Publish("ns-a", &agentpb.CloudEvent{Kind: "Scaled", Subject: "lobby", Message: fmt.Sprint(i)})
	}

	ch, unsub, err := hub.Subscribe("ns-a")
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()
	got := recentOf(t, ch)
	if len(got) != MaxRecentEvents || got[0].Message != "1" || got[len(got)-1].Message != fmt.Sprint(MaxRecentEvents) {
		t.Fatalf("%d recent events, want the newest %d, oldest first", len(got), MaxRecentEvents)
	}

	other, unsubOther, err := hub.Subscribe("ns-b")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubOther()
	if got := recentOf(t, other); got != nil {
		t.Errorf("ns-b was told about another network: %+v", got)
	}
}

func TestHubForgetsTheEventsOfADeletedNetwork(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a", "ns-b")
	hub := NewHub(src, time.Hour)
	hub.Publish("ns-a", &agentpb.CloudEvent{Kind: "Scaled"})
	hub.Publish("ns-gone", &agentpb.CloudEvent{Kind: "Scaled"})
	hub.forgetDeleted(context.Background())
	if len(hub.recent["ns-a"]) != 1 || len(hub.recent) != 1 {
		t.Errorf("kept events of %d networks, want only those of ns-a", len(hub.recent))
	}
}

func TestHubNeitherLosesNorRepeatsAnEventAroundASubscribe(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a")
	const total = 10
	for range 300 {
		hub := NewHub(src, time.Hour)
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := range total {
				hub.Publish("ns-a", &agentpb.CloudEvent{Kind: "Scaled", Message: fmt.Sprint(i)})
			}
		})
		// Many at once, so that some of them wait for the lock while an event
		// is on its way.
		streams := make([]<-chan Event, 16)
		for i := range streams {
			wg.Go(func() {
				ch, _, err := hub.Subscribe("ns-a")
				if err != nil {
					t.Error(err)
				}
				streams[i] = ch
			})
		}
		wg.Wait()
		for _, ch := range streams {
			got := messagesIn(t, ch)
			if len(got) != total || !slices.IsSorted(got) {
				t.Fatalf("got %v, want 0 to %d once each, in order", got, total-1)
			}
		}
	}
}

func messagesIn(t *testing.T, ch <-chan Event) []string {
	t.Helper()
	var out []string
	for len(ch) > 0 {
		ev := <-ch
		data := ev.Data
		if ev.Type != "recent" {
			data = slices.Concat([]byte("["), data, []byte("]"))
		}
		var events []CloudEventPayload
		if err := json.Unmarshal(data, &events); err != nil {
			t.Fatalf("unmarshal %s: %v", ev.Type, err)
		}
		for _, e := range events {
			out = append(out, e.Message)
		}
	}
	return out
}

func TestHubDropsSlowSubscriberWithoutBlockingOthers(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a")
	hub := NewHub(src, time.Hour)

	slowCh, slowUnsub, err := hub.Subscribe("ns-a")
	if err != nil {
		t.Fatalf("Subscribe slow: %v", err)
	}
	defer slowUnsub()

	fastCh, fastUnsub, err := hub.Subscribe("ns-a")
	if err != nil {
		t.Fatalf("Subscribe fast: %v", err)
	}
	defer fastUnsub()

	const total = subscriberBufferSize + 8
	for i := range total {
		hub.Publish("ns-a", &agentpb.CloudEvent{
			Kind:    "ReadyGatePassed",
			Subject: "lobby-1",
			Group:   "lobby",
			Message: "ready",
		})
		select {
		case _, ok := <-fastCh:
			if !ok {
				t.Fatalf("fast subscriber closed early at event %d", i)
			}
		case <-time.After(time.Second):
			t.Fatalf("fast subscriber stalled behind slow subscriber at event %d", i)
		}
	}

	for range subscriberBufferSize + 2 {
		if _, ok := <-slowCh; !ok {
			return
		}
	}
	t.Fatal("expected slow subscriber channel to be closed after overflow")
}

func TestHubStartRefreshesActiveNamespacesAndClosesOnCancel(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a")
	hub := NewHub(src, 20*time.Millisecond)

	if !hub.NeedLeaderElection() {
		t.Fatal("expected Hub.NeedLeaderElection() == true")
	}

	ch, unsub, err := hub.Subscribe("ns-a")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- hub.Start(ctx)
	}()

	select {
	case ev, ok := <-ch:
		if !ok || ev.Type != "snapshot" {
			t.Fatalf("expected periodic snapshot event, got ok=%v ev=%+v", ok, ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for periodic snapshot")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Hub.Start() returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Hub.Start() did not exit on context cancel")
	}

	for range 20 {
		if _, ok := <-ch; !ok {
			return
		}
	}
	t.Fatal("expected subscriber channel to be closed on Hub shutdown")
}
