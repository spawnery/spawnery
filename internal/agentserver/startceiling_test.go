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
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/phase"
)

func ceilingGroup(ceiling int32) *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers", Namespace: "minecraft"},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			Type:         spawneryv1alpha1.ServerGroupOnDemand,
			MaxInstances: &ceiling,
		},
		Status: spawneryv1alpha1.ServerGroupStatus{Conditions: []metav1.Condition{{
			Type: spawneryv1alpha1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: spawneryv1alpha1.ReasonAccepted,
		}}},
	}
}

func membersOf(t *testing.T, r client.Reader, group string) []string {
	t.Helper()
	var servers spawneryv1alpha1.ServerList
	if err := r.List(context.Background(), &servers, client.InNamespace("minecraft")); err != nil {
		t.Fatalf("list: %v", err)
	}
	var names []string
	for _, s := range servers.Items {
		if s.Spec.GroupRef.Name == group {
			names = append(names, s.Name)
		}
	}
	return names
}

// serverListBarrier holds every list of Servers until all expected callers
// have read theirs, so callers that count concurrently all count the same
// number. A caller that is alone gives up waiting after a while.
type serverListBarrier struct {
	client.Client
	want    int
	patient time.Duration

	mu      sync.Mutex
	arrived int
	gaveUp  int
	all     chan struct{}
}

func (b *serverListBarrier) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := b.Client.List(ctx, list, opts...); err != nil {
		return err
	}
	if _, ok := list.(*spawneryv1alpha1.ServerList); !ok {
		return nil
	}
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.want {
		close(b.all)
	}
	b.mu.Unlock()
	select {
	case <-b.all:
	case <-time.After(b.patient):
		b.mu.Lock()
		b.gaveUp++
		b.mu.Unlock()
	}
	return nil
}

func TestConcurrentStartsStopAtTheCeiling(t *testing.T) {
	const ceiling, starts = 2, 5
	api := fakeClient(t, ceilingGroup(ceiling))
	barrier := &serverListBarrier{Client: api, want: starts, patient: 300 * time.Millisecond, all: make(chan struct{})}
	w := KubeWriter{Client: barrier, Reader: barrier, Clock: time.Now}

	errs := make([]error, starts)
	var wg sync.WaitGroup
	for i := range starts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = w.StartServer(context.Background(), "minecraft", "private-servers", fmt.Sprintf("key%d", i), nil)
		}()
	}
	wg.Wait()

	if got := membersOf(t, api, "private-servers"); len(got) != ceiling {
		t.Fatalf("%d members exist after %d concurrent starts, want spec.maxInstances %d: %v",
			len(got), starts, ceiling, got)
	}
	refused := 0
	for _, err := range errs {
		switch {
		case errors.Is(err, ErrTooManyInstances):
			refused++
		case err != nil:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if refused != starts-ceiling {
		t.Errorf("%d starts were refused at the ceiling, want %d", refused, starts-ceiling)
	}
}

func TestStartsInDifferentGroupsDoNotWaitForEachOther(t *testing.T) {
	other := ceilingGroup(1)
	other.Name = "other-servers"
	api := fakeClient(t, ceilingGroup(1), other)
	barrier := &serverListBarrier{Client: api, want: 2, patient: 10 * time.Second, all: make(chan struct{})}
	w := KubeWriter{Client: barrier, Reader: barrier, Clock: time.Now}

	var wg sync.WaitGroup
	for _, group := range []string{"private-servers", "other-servers"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.StartServer(context.Background(), "minecraft", group, "c0ffee", nil); err != nil {
				t.Errorf("start in %s: %v", group, err)
			}
		}()
	}
	wg.Wait()

	if barrier.gaveUp != 0 {
		t.Fatal("one group's start counted only after the other's had finished")
	}
}

// laggingCache is an informer that has not yet seen anything written since it
// synced: reads come from what it held then, writes go to the API.
type laggingCache struct {
	client.Client
	synced client.Reader
}

func (l laggingCache) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return l.synced.Get(ctx, key, obj, opts...)
}

func (l laggingCache) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return l.synced.List(ctx, list, opts...)
}

func TestAStartRightAfterACreateCountsTheNewMember(t *testing.T) {
	api := fakeClient(t, ceilingGroup(1))
	w := KubeWriter{
		Client: laggingCache{Client: api, synced: fakeClient(t, ceilingGroup(1))},
		Reader: api,
		Clock:  time.Now,
	}
	ctx := context.Background()

	if _, err := w.StartServer(ctx, "minecraft", "private-servers", "one", nil); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if _, err := w.StartServer(ctx, "minecraft", "private-servers", "two", nil); !errors.Is(err, ErrTooManyInstances) {
		t.Errorf("second key: err = %v, want ErrTooManyInstances", err)
	}
	if got := membersOf(t, api, "private-servers"); len(got) != 1 {
		t.Fatalf("%d members exist, want spec.maxInstances 1: %v", len(got), got)
	}

	again, err := w.StartServer(ctx, "minecraft", "private-servers", "one", nil)
	if err != nil || !again.AlreadyRunning {
		t.Errorf("second press of the same key: %+v, err = %v, want already running", again, err)
	}
}

type staleLease struct{}

func (staleLease) Fresh() bool { return false }

func TestAProcessUnsureItLeadsCreatesNoMember(t *testing.T) {
	running := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers-one", Namespace: "minecraft"},
		Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "private-servers"}, Key: "one"},
	}
	api := fakeClient(t, ceilingGroup(5), running)
	w := KubeWriter{Client: api, Reader: api, Clock: time.Now, Lease: staleLease{}}
	ctx := context.Background()

	if _, err := w.StartServer(ctx, "minecraft", "private-servers", "two", nil); !errors.Is(err, ErrLeaseUnconfirmed) {
		t.Fatalf("err = %v, want ErrLeaseUnconfirmed", err)
	}
	if got := membersOf(t, api, "private-servers"); len(got) != 1 {
		t.Fatalf("members = %v, want only the running one", got)
	}
	s := &Server{opts: Options{Writer: w}, requestRate: newRequestLimiter(time.Now)}
	resp := s.answerStartServer(ctx, logr.Discard(),
		grpcauth.Identity{Namespace: "minecraft", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy},
		7, &agentpb.StartServerRequest{Group: "private-servers", Key: "two"})
	if resp.GetError().GetReason() != agentpb.RequestError_UNAVAILABLE {
		t.Errorf("reason = %v, want UNAVAILABLE", resp.GetError().GetReason())
	}

	again, err := w.StartServer(ctx, "minecraft", "private-servers", "one", nil)
	if err != nil || !again.AlreadyRunning {
		t.Errorf("running member: %+v, err = %v, want it answered", again, err)
	}
}

func TestAProcessUnsureItLeadsLeavesTheFailedMemberInPlace(t *testing.T) {
	failed := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers-one", Namespace: "minecraft"},
		Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "private-servers"}, Key: "one"},
		Status:     spawneryv1alpha1.ServerStatus{Phase: string(phase.Failed)},
	}
	api := fakeClient(t, ceilingGroup(5), failed)
	var before spawneryv1alpha1.Server
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(failed), &before); err != nil {
		t.Fatalf("get: %v", err)
	}
	w := KubeWriter{Client: api, Reader: api, Clock: time.Now, Lease: staleLease{}}

	if _, err := w.StartServer(context.Background(), "minecraft", "private-servers", "one", nil); !errors.Is(err, ErrLeaseUnconfirmed) {
		t.Fatalf("err = %v, want ErrLeaseUnconfirmed", err)
	}
	var after spawneryv1alpha1.Server
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(failed), &after); err != nil {
		t.Fatalf("the failed member is gone: %v", err)
	}
	if after.UID != before.UID || after.Status.Phase != string(phase.Failed) {
		t.Fatalf("the failed member was replaced: uid %s -> %s, phase %q", before.UID, after.UID, after.Status.Phase)
	}
}
