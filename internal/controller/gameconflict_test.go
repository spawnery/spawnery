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

package controller

import (
	"context"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/testenv"
)

func matchGroup(ns, name, network string, games ...string) *spawneryv1alpha1.ServerGroup {
	g := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: network},
			Type:       spawneryv1alpha1.ServerGroupEphemeral,
			Image:      "ghcr.io/spawnery/paper:1.21.4-0.1.0",
			MaxPlayers: 100,
			Scaling:    &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 2, SpareSlots: 10},
			Matches:    &spawneryv1alpha1.MatchesSpec{PerServer: 4},
		},
	}
	setGames(g, games...)
	return g
}

func setGames(g *spawneryv1alpha1.ServerGroup, games ...string) {
	g.Spec.Matches.Games = nil
	for _, name := range games {
		g.Spec.Matches.Games = append(g.Spec.Matches.Games, spawneryv1alpha1.GameSpec{Name: name, MaxPlayers: 8})
	}
}

func gameConflictOf(t *testing.T, ctx context.Context, c client.Client, g *spawneryv1alpha1.ServerGroup) *metav1.Condition {
	t.Helper()
	got := &spawneryv1alpha1.ServerGroup{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), got); err != nil {
		t.Fatalf("get group %s: %v", g.Name, err)
	}
	return meta.FindStatusCondition(got.Status.Conditions, spawneryv1alpha1.ConditionGameConflict)
}

func changeGames(t *testing.T, ctx context.Context, c client.Client, g *spawneryv1alpha1.ServerGroup, games ...string) {
	t.Helper()
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), g); err != nil {
		t.Fatalf("get group %s: %v", g.Name, err)
	}
	patch := client.MergeFrom(g.DeepCopy())
	setGames(g, games...)
	if err := c.Patch(ctx, g, patch); err != nil {
		t.Fatalf("change the games of %s: %v", g.Name, err)
	}
}

func setMatches(
	t *testing.T, ctx context.Context, c client.Client,
	g *spawneryv1alpha1.ServerGroup, matches *spawneryv1alpha1.MatchesSpec,
) {
	t.Helper()
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), g); err != nil {
		t.Fatalf("get group %s: %v", g.Name, err)
	}
	g.Spec.Matches = matches
	if err := c.Update(ctx, g); err != nil {
		t.Fatalf("set spec.matches of %s: %v", g.Name, err)
	}
}

func TestGameConflictNamesEveryLostGame(t *testing.T) {
	older := matchGroup("ns", "first", "production", "tower", "skyduel")
	older.CreationTimestamp = metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	younger := matchGroup("ns", "second", "production", "tower", "maze", "skyduel")
	younger.CreationTimestamp = metav1.NewTime(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))

	got := gameConflict(younger, []spawneryv1alpha1.ServerGroup{*older})
	if got == nil {
		t.Fatal("gameConflict(younger) = nil, want a condition")
	}
	want := metav1.Condition{
		Type:    "GameConflict",
		Status:  metav1.ConditionTrue,
		Reason:  "GameListedTwice",
		Message: "skyduel, tower belong to an older group of this network; this group hosts no match of them",
	}
	if *got != want {
		t.Errorf("gameConflict(younger) = %+v, want %+v", *got, want)
	}
	// A list of the namespace holds the group itself too.
	if got := gameConflict(younger, []spawneryv1alpha1.ServerGroup{*younger, *older}); got == nil || *got != want {
		t.Errorf("gameConflict(younger) over the whole namespace = %+v, want %+v", got, want)
	}
	if got := gameConflict(older, []spawneryv1alpha1.ServerGroup{*younger}); got != nil {
		t.Errorf("gameConflict(older) = %+v, want nil", got)
	}

	setGames(older, "skyduel")
	want.Message = "skyduel belongs to an older group of this network; this group hosts no match of it"
	if got := gameConflict(younger, []spawneryv1alpha1.ServerGroup{*older}); got == nil || *got != want {
		t.Errorf("gameConflict(younger) with one game lost = %+v, want %+v", got, want)
	}
}

// Creation timestamps have one-second resolution and a tie goes to the lower
// name, so the group meant to be older also sorts first.
func TestTheYoungerGroupCarriesGameConflict(t *testing.T) {
	f := newFixture(t)
	r := groupReconciler(f)
	older := matchGroup(f.ns, "arena-a", f.network.Name, "skyduel")
	younger := matchGroup(f.ns, "arena-b", f.network.Name, "skyduel", "tower")
	for _, g := range []*spawneryv1alpha1.ServerGroup{older, younger} {
		if err := f.c.Create(f.ctx, g); err != nil {
			t.Fatalf("create group %s: %v", g.Name, err)
		}
		f.reconcileNamedGroup(t, r, g.Name)
	}

	cond := gameConflictOf(t, f.ctx, f.c, younger)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != spawneryv1alpha1.ReasonGameListedTwice {
		t.Fatalf("GameConflict on the younger group = %+v, want True/GameListedTwice", cond)
	}
	if want := "skyduel belongs to an older group of this network; this group hosts no match of it"; cond.Message != want {
		t.Errorf("message = %q, want %q", cond.Message, want)
	}
	if cond := gameConflictOf(t, f.ctx, f.c, older); cond != nil {
		t.Errorf("GameConflict on the older group = %+v, want none", cond)
	}
}

func TestTheConditionGoesWhenTheOlderGroupDropsTheGame(t *testing.T) {
	f := newFixture(t)
	r := groupReconciler(f)
	older := matchGroup(f.ns, "arena-a", f.network.Name, "skyduel", "tower")
	younger := matchGroup(f.ns, "arena-b", f.network.Name, "skyduel")
	for _, g := range []*spawneryv1alpha1.ServerGroup{older, younger} {
		if err := f.c.Create(f.ctx, g); err != nil {
			t.Fatalf("create group %s: %v", g.Name, err)
		}
	}
	f.reconcileNamedGroup(t, r, younger.Name)
	if gameConflictOf(t, f.ctx, f.c, younger) == nil {
		t.Fatal("the younger group carries no GameConflict, so its removal would prove nothing")
	}

	changeGames(t, f.ctx, f.c, older, "tower")
	f.reconcileNamedGroup(t, r, younger.Name)

	if cond := gameConflictOf(t, f.ctx, f.c, younger); cond != nil {
		t.Errorf("GameConflict = %+v after the older group dropped the game, want none", cond)
	}
}

// The groups name a Network that does not exist, so that each is requeued only
// after networkRetryInterval: within the deadline here, nothing but the watch
// on the sibling reconciles the younger one again.
func TestAChangeToAMatchGroupWakesItsSiblings(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	var readMu sync.Mutex
	lastRead := map[string]string{}
	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:     testenv.Scheme(t),
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Cache:      cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
		NewClient: func(cfg *rest.Config, opts client.Options) (client.Client, error) {
			inner, err := client.NewWithWatch(cfg, opts)
			if err != nil {
				return nil, err
			}
			return interceptor.NewClient(inner, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
					opts ...client.GetOption) error {
					err := c.Get(ctx, key, obj, opts...)
					if _, ok := obj.(*spawneryv1alpha1.ServerGroup); ok && err == nil {
						readMu.Lock()
						lastRead[key.Name] = obj.GetResourceVersion()
						readMu.Unlock()
					}
					return err
				},
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	r := newServerGroupReconciler(mgr, Options{Agents: agent.New(time.Now, 5*time.Second), Clock: time.Now})
	if err := r.SetupWithManager(mgr); err != nil {
		t.Fatalf("SetupWithManager: %v", err)
	}
	mgrCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(mgrCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("manager did not stop within 20s")
		}
	})

	create := func(name, game string) *spawneryv1alpha1.ServerGroup {
		t.Helper()
		g := matchGroup(ns, name, "missing", game)
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create group %s: %v", name, err)
		}
		t.Cleanup(func() {
			got := &spawneryv1alpha1.ServerGroup{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(g), got); err != nil {
				return
			}
			got.Finalizers = nil
			_ = c.Update(ctx, got)
			_ = client.IgnoreNotFound(c.Delete(ctx, got))
		})
		return g
	}
	await := func(g *spawneryv1alpha1.ServerGroup, conflict bool, after string) {
		t.Helper()
		deadline := time.Now().Add(networkRetryInterval / 3)
		for (gameConflictOf(t, ctx, c, g) != nil) != conflict {
			if time.Now().After(deadline) {
				t.Fatalf("after %s: GameConflict on %s present = %t, want %t", after, g.Name, !conflict, conflict)
			}
			time.Sleep(50 * time.Millisecond)
		}
		// The status write just seen queues a pass of the group's own, which
		// could stand in for the watch at the next step. Once a pass has read
		// the group as it now is, that one has run.
		for {
			current := &spawneryv1alpha1.ServerGroup{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(g), current); err != nil {
				t.Fatalf("get group %s: %v", g.Name, err)
			}
			readMu.Lock()
			read := lastRead[g.Name]
			readMu.Unlock()
			if read == current.ResourceVersion {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("after %s: no pass read %s at resource version %s, the last read %q",
					after, g.Name, current.ResourceVersion, read)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	older := create("arena-a", "skyduel")
	younger := create("arena-b", "skyduel")
	await(younger, true, "both groups were created")

	changeGames(t, ctx, c, older, "tower")
	await(younger, false, "the older group dropped the game")

	changeGames(t, ctx, c, older, "skyduel")
	await(younger, true, "the older group listed the game again")

	// The new object sets no spec.matches, so only the old one maps.
	setMatches(t, ctx, c, older, nil)
	await(younger, false, "the older group dropped spec.matches")

	setMatches(t, ctx, c, older, matchGroup(ns, older.Name, "missing", "skyduel").Spec.Matches)
	await(younger, true, "the older group set spec.matches again")

	if err := c.Delete(ctx, older); err != nil {
		t.Fatalf("delete %s: %v", older.Name, err)
	}
	await(younger, false, "the older group was deleted")

	held := create("arena-c", "tower")
	waiting := create("arena-d", "tower")
	await(waiting, true, "a second pair was created")

	if err := c.Get(ctx, client.ObjectKeyFromObject(held), held); err != nil {
		t.Fatalf("get %s: %v", held.Name, err)
	}
	held.Finalizers = []string{"spawnery.cloud/test-hold"}
	if err := c.Update(ctx, held); err != nil {
		t.Fatalf("hold %s: %v", held.Name, err)
	}
	time.Sleep(time.Second)
	if err := c.Delete(ctx, held); err != nil {
		t.Fatalf("delete %s: %v", held.Name, err)
	}
	await(waiting, false, "the older group got a deletion timestamp")
}
