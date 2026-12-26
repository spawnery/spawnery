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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
)

const savedRounds = "saved-rounds"

func (f *fixture) attachWorlds(t *testing.T) *ServerGroupReconciler {
	t.Helper()
	setMatches(t, f.ctx, f.c, f.group, &spawneryv1alpha1.MatchesSpec{
		PerServer:      4,
		Games:          []spawneryv1alpha1.GameSpec{{Name: "rounds", MaxPlayers: 4}},
		AttachWorldsOf: savedRounds,
	})
	r := groupReconciler(f)
	r.WorldSync = true
	return r
}

func (f *fixture) refusedFor(t *testing.T, reason string) {
	t.Helper()
	if got := f.serverGroup(t, f.group.Name); !hasCondition(got.Status.Conditions, spawneryv1alpha1.ConditionAccepted, metav1.ConditionFalse, reason) {
		t.Errorf("conditions = %+v, want Accepted=False with reason %s", got.Status.Conditions, reason)
	}
	if servers := f.listServers(t); len(servers) != 0 {
		t.Errorf("%d servers were created", len(servers))
	}
}

func TestAGroupThatAttachesWorldsWaitsForTheirGroup(t *testing.T) {
	f := newFixture(t)
	r := f.attachWorlds(t)
	f.reconcileGroup(t, r)
	f.refusedFor(t, spawneryv1alpha1.ReasonAttachWorldsInvalid)

	source := f.createOnDemandGroup(t, savedRounds, 50)
	f.reconcileGroup(t, r)
	f.refusedFor(t, spawneryv1alpha1.ReasonAttachWorldsInvalid)
	if n := scalingEvents(r.Recorder.(*nonBlockingRecorder), spawneryv1alpha1.ReasonAttachWorldsInvalid); n != 1 {
		t.Errorf("%d events for one lasting refusal, want 1", n)
	}

	source.Spec.Storage = &spawneryv1alpha1.StorageSpec{Backend: spawneryv1alpha1.StorageBackendObjectStore, Keep: []string{"world"}}
	if err := f.c.Update(f.ctx, source); err != nil {
		t.Fatal(err)
	}
	f.reconcileGroup(t, r)
	if got := f.serverGroup(t, f.group.Name); !hasCondition(got.Status.Conditions, spawneryv1alpha1.ConditionAccepted, metav1.ConditionTrue, spawneryv1alpha1.ReasonAccepted) {
		t.Errorf("conditions = %+v, want Accepted=True", got.Status.Conditions)
	}
	if len(f.listServers(t)) == 0 {
		t.Error("no server was created")
	}
}

func TestAGroupThatAttachesWorldsNeedsWorldSync(t *testing.T) {
	f := newFixture(t)
	r := f.attachWorlds(t)
	r.WorldSync = false
	f.createObjectStoreGroup(t, savedRounds)
	f.reconcileGroup(t, r)
	f.refusedFor(t, ReasonWorldSyncOff)
}

func TestAServerThatAttachesWorldsGetsItsPodOnceTheyCanBeServed(t *testing.T) {
	f := newFixture(t)
	srv := f.createServer("lobby-attach")
	f.attachWorlds(t)
	f.reconcile(srv.Name)
	if _, ok := f.pod(srv.Name); ok {
		t.Fatal("a pod exists although world sync is off")
	}
	if got := f.server(srv.Name); !hasCondition(got.Status.Conditions, spawneryv1alpha1.ConditionAccepted, metav1.ConditionFalse, ReasonWorldSyncOff) {
		t.Errorf("conditions = %+v, want reason %s", got.Status.Conditions, ReasonWorldSyncOff)
	}

	f.reconc.WorldSync = true
	f.reconcile(srv.Name)
	if got := f.server(srv.Name); !hasCondition(got.Status.Conditions, spawneryv1alpha1.ConditionAccepted, metav1.ConditionFalse, spawneryv1alpha1.ReasonAttachWorldsInvalid) {
		t.Errorf("conditions = %+v, want reason %s", got.Status.Conditions, spawneryv1alpha1.ReasonAttachWorldsInvalid)
	}

	f.createObjectStoreGroup(t, savedRounds)
	f.reconcile(srv.Name)
	pod, ok := f.pod(srv.Name)
	if !ok {
		t.Fatal("no pod although the worlds can be served")
	}
	for _, v := range pod.Spec.Volumes {
		if v.Name == podspec.AttachVolumeName {
			return
		}
	}
	t.Error("the pod has no volume to attach worlds in")
}

func TestAnEditOfTheAttachedGroupWakesTheOnesThatAttach(t *testing.T) {
	f := newFixture(t)
	r := f.attachWorlds(t)
	source := f.createObjectStoreGroup(t, savedRounds)
	other := f.createObjectStoreGroup(t, "other")
	if got := r.attachersOf(f.ctx, source); len(got) != 1 || got[0].Name != f.group.Name {
		t.Errorf("an edit of %s wakes %v, want %s", source.Name, got, f.group.Name)
	}
	if got := r.attachersOf(f.ctx, other); len(got) != 0 {
		t.Errorf("an edit of %s wakes %v", other.Name, got)
	}
}
