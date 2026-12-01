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

package worldsync

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTheRestorePointsAreTheCurrentAndItsOlderEntriesNewestFirst(t *testing.T) {
	st := NewMemStore(time.Now)
	cur := fiveGenerations(t, st)
	seedEntry(t, st, cur) // left by a crash between the history write and the manifest put
	points, err := ListRestorePoints(context.Background(), st, prefix)
	if err != nil {
		t.Fatal(err)
	}
	var gens []int64
	for i, p := range points {
		gens = append(gens, p.Generation)
		if p.Current != (i == 0) {
			t.Errorf("point %d current = %v", p.Generation, p.Current)
		}
	}
	if !slices.Equal(gens, []int64{5, 4, 3, 2, 1}) {
		t.Fatalf("generations = %v, want [5 4 3 2 1] with the current listed once", gens)
	}
	if !points[0].Taken.Equal(time.UnixMilli(cur.Taken)) {
		t.Fatalf("current taken = %v, want %v", points[0].Taken, time.UnixMilli(cur.Taken))
	}
}

func TestARestoreRefusesTheCurrentAnUnknownGenerationAndAMissingWorld(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	if _, err := RestoreWorld(ctx, st, prefix, 5, Retention{Last: 10}, time.Now()); !errors.Is(err, ErrCurrentGeneration) {
		t.Fatalf("restore of the current: err = %v, want ErrCurrentGeneration", err)
	}
	if _, err := RestoreWorld(ctx, st, prefix, 99, Retention{Last: 10}, time.Now()); !errors.Is(err, ErrNoGeneration) {
		t.Fatalf("restore of generation 99: err = %v, want ErrNoGeneration", err)
	}
	const none = "ns/g/none/"
	if _, err := RestoreWorld(ctx, st, none, 1, Retention{Last: 10}, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore of a missing world: err = %v, want ErrNotFound", err)
	}
	if stored(t, st, none+LeaseName) {
		t.Fatal("a restore of a missing world left a lease in the bucket")
	}
	m, _, err := ReadManifest(ctx, st, prefix)
	if err != nil || m.Generation != 5 {
		t.Fatalf("manifest = %+v, %v; a refused restore changed it", m, err)
	}
	if l, _, err := ReadLease(ctx, st, prefix); err != nil || l.Node != "" {
		t.Fatalf("lease = %+v, %v; want released", l, err)
	}
}

func TestARestoreRefusesGenerationZeroAndBelowOnANeverRestoredWorld(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	for _, gen := range []int64{0, -1} {
		if got, err := RestoreWorld(ctx, st, prefix, gen, Retention{Last: 10}, time.Now()); !errors.Is(err, ErrNoGeneration) {
			t.Fatalf("restore of generation %d: %+v, %v; want ErrNoGeneration", gen, got, err)
		}
	}
	m, _, err := ReadManifest(ctx, st, prefix)
	if err != nil || m.Generation != 5 {
		t.Fatalf("manifest = %+v, %v; a refused restore changed it", m, err)
	}
	if stored(t, st, prefix+LeaseName) {
		t.Fatal("a refused restore took the lease")
	}
}

func TestARestoreWhoseCommitWasAnswered412IsARestore(t *testing.T) {
	mem := NewMemStore(time.Now)
	fiveGenerations(t, mem)
	st := &committedButRefused{MemStore: mem, match: func(key string) bool { return strings.HasSuffix(key, ManifestName) }}
	st.armed.Store(true)
	got, err := RestoreWorld(context.Background(), st, prefix, 2, Retention{Last: 10}, time.Now())
	if err != nil || got.Generation != 6 || got.RestoredFrom != 2 {
		t.Fatalf("restore = %+v, %v; want generation 6 from 2", got, err)
	}
	if st.refused.Load() == 0 {
		t.Fatal("the store refused nothing")
	}
}

func TestARestoreMakesAnOldGenerationCurrentUnderANewNumber(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	setPolicy(t, h.st, Retention{Last: 10})
	target, err := h.publish("a", w, "p1")
	if err != nil {
		t.Fatal(err)
	}
	h.upload("a", target, 5, 1)
	h.upload("a", target, 6, 2)
	h.unpublish("a", target)
	if held, err := (BucketWorlds{Store: h.st}).Held(ctx, w); err != nil || !held {
		t.Fatalf("held = %v, %v before the final upload; want held", held, err)
	}
	h.node("a").Settle(ctx) // generation 3, the final snapshot, and the release
	if held, err := (BucketWorlds{Store: h.st}).Held(ctx, w); err != nil || held {
		t.Fatalf("held = %v, %v after the release; want free", held, err)
	}
	before, _, err := ReadManifest(ctx, h.st, prefix)
	if err != nil || before.Generation != 3 {
		t.Fatalf("manifest = %+v, %v; want generation 3", before, err)
	}

	got, err := BucketWorlds{Store: h.st}.Restore(ctx, w, 1, Retention{Last: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got.Generation != 4 || got.RestoredFrom != 1 || got.PruneErr != nil {
		t.Fatalf("restore = %+v, want generation 4 from 1", got)
	}
	m, _, err := ReadManifest(ctx, h.st, prefix)
	if err != nil || m.Generation != 4 || m.RestoredFrom != 1 || m.WorldID != before.WorldID || len(m.Files) != 1 || m.Files[0].Size != 5 {
		t.Fatalf("manifest = %+v, %v; want generation 4 holding generation 1's level.dat of 5 bytes", m, err)
	}
	points, err := BucketWorlds{Store: h.st}.RestorePoints(ctx, w)
	if err != nil || len(points) != 4 || points[0].Generation != 4 || points[1].Generation != 3 {
		t.Fatalf("restore points = %+v, %v; want 4 (current), 3, 2, 1", points, err)
	}

	downloads := downloadsCounted(h.node("a"))
	target2, err := h.publish("a", w, "p2")
	if err != nil {
		t.Fatal(err)
	}
	h.waitFile(target2, ReadyFile)
	if got := downloadsCounted(h.node("a")); got != downloads+1 {
		t.Fatalf("downloads = %d, want %d: the node's copy of generation 3 was taken for current", got, downloads+1)
	}
	if got := h.orphans("a"); got != 0 {
		t.Fatalf("orphans = %d after a restore", got)
	}
	st, err := os.Stat(filepath.Join(target2, "worlds/world/level.dat"))
	if err != nil || st.Size() != 5 {
		t.Fatalf("level.dat = %v, %v; want the restored 5 bytes", st, err)
	}
}

func TestARestoreIsRefusedWhileANodeHoldsTheLease(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	setPolicy(t, h.st, Retention{Last: 10})
	target, _ := h.publish("a", w, "p1")
	h.upload("a", target, 5, 1)
	h.upload("a", target, 6, 2)
	_, err := RestoreWorld(ctx, h.st, prefix, 1, Retention{Last: 10}, h.now)
	var held *HeldError
	if !errors.As(err, &held) || held.Node != "a" {
		t.Fatalf("err = %v, want HeldError{a}", err)
	}
	if m, _, err := ReadManifest(ctx, h.st, prefix); err != nil || m.Generation != 2 {
		t.Fatalf("manifest = %+v, %v; a refused restore changed it", m, err)
	}
}

func TestAPublishWaitsForARestore(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	etag, err := TakeLease(ctx, h.st, prefix, Lease{Node: OperatorLeaseNode, RenewedAt: h.now}, StaleAfter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.publish("b", w, "p1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("publish during a restore: err = %v, want ErrUnavailable", err)
	}
	if err := ReleaseLease(ctx, h.st, prefix, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := h.publish("b", w, "p1"); err != nil {
		t.Fatalf("publish after the restore: %v", err)
	}
}

func TestASecondRestoreFindsTheLeaseHeldAndLeavesItAlone(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	first := Lease{Node: OperatorLeaseNode + "/first", RenewedAt: time.Now()}
	if _, err := TakeLease(ctx, st, prefix, first, StaleAfter); err != nil {
		t.Fatal(err)
	}
	_, before, err := ReadLease(ctx, st, prefix)
	if err != nil {
		t.Fatal(err)
	}
	_, err = RestoreWorld(ctx, st, prefix, 2, Retention{Last: 10}, time.Now())
	var held *HeldError
	if !errors.As(err, &held) || held.Node != first.Node {
		t.Fatalf("err = %v, want HeldError{%s}", err, first.Node)
	}
	l, after, err := ReadLease(ctx, st, prefix)
	if err != nil || l.Node != first.Node || after.ETag != before.ETag {
		t.Fatalf("lease = %+v (%v), %v; want the first restore's, untouched", l, after.ETag, err)
	}
}

type duringHistoryPut struct {
	*MemStore
	hook func()
}

func (d *duringHistoryPut) Put(ctx context.Context, key string, body io.ReadSeeker, cond PutCondition) (ObjectInfo, error) {
	if strings.Contains(key, HistoryDir) && d.hook != nil {
		hook := d.hook
		d.hook = nil
		hook()
	}
	return d.MemStore.Put(ctx, key, body, cond)
}

func TestAFailedSecondRestoreDoesNotFreeTheLeaseTheFirstHolds(t *testing.T) {
	mem := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, mem)
	st := &duringHistoryPut{MemStore: mem}
	st.hook = func() {
		var held *HeldError
		if _, err := RestoreWorld(ctx, st, prefix, 99, Retention{Last: 10}, time.Now()); !errors.As(err, &held) {
			t.Errorf("second restore err = %v, want HeldError", err)
		}
		if _, err := TakeLease(ctx, st, prefix, Lease{Node: "a", RenewedAt: time.Now()}, StaleAfter); !errors.As(err, &held) {
			t.Errorf("a node's TakeLease err = %v, want HeldError: the second restore freed the first one's lease", err)
		}
	}
	if _, err := RestoreWorld(ctx, st, prefix, 2, Retention{Last: 10}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

type cancelAfterManifest struct {
	*MemStore
	cancel context.CancelFunc
}

func (c *cancelAfterManifest) Put(ctx context.Context, key string, body io.ReadSeeker, cond PutCondition) (ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return ObjectInfo{}, err
	}
	info, err := c.MemStore.Put(ctx, key, body, cond)
	if err == nil && strings.HasSuffix(key, ManifestName) {
		c.cancel()
	}
	return info, err
}

func TestTheLeaseIsReleasedWhenTheRequestIsCancelledAfterTheCommit(t *testing.T) {
	mem := NewMemStore(time.Now)
	fiveGenerations(t, mem)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &cancelAfterManifest{MemStore: mem, cancel: cancel}
	if _, err := RestoreWorld(ctx, st, prefix, 2, Retention{Last: 10}, time.Now()); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	if m, _, err := ReadManifest(context.Background(), mem, prefix); err != nil || m.Generation != 6 {
		t.Fatalf("manifest = %+v, %v; want the restore committed", m, err)
	}
	if l, _, err := ReadLease(context.Background(), mem, prefix); err != nil || l.Node != "" {
		t.Fatalf("lease = %+v, %v; want released", l, err)
	}
}

func TestARestoreUnderAPolicyThatDropsItsSourceKeepsTheRestoredObjects(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	got, err := RestoreWorld(ctx, st, prefix, 1, Retention{Last: 2}, time.Now())
	if err != nil || got.Generation != 6 || got.PruneErr != nil {
		t.Fatalf("restore = %+v, %v", got, err)
	}
	if h := historyGenerations(t, st); slices.Contains(h, 1) {
		t.Fatalf("history = %v; the policy kept generation 1's entry, so the test proves nothing", h)
	}
	m, _, err := ReadManifest(ctx, st, prefix)
	if err != nil || m.Generation != 6 || m.RestoredFrom != 1 {
		t.Fatalf("manifest = %+v, %v", m, err)
	}
	dir := t.TempDir()
	if err := Download(ctx, st, prefix, dir, m, 2, -1); err != nil {
		t.Fatalf("the restored world does not download: %v; store = %v", err, st.Keys())
	}
	for _, f := range m.Files {
		b, err := os.ReadFile(filepath.Join(dir, f.Path))
		if err != nil || string(b) != f.Object {
			t.Errorf("%s = %q, %v; want the content of %s", f.Path, b, err, f.Object)
		}
	}
}

func TestARestoreKeepsTheGenerationItReplacedWhateverThePolicy(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	cur := fiveGenerations(t, st)
	now := time.UnixMilli(cur.Taken).Add(time.Hour)
	policy := Retention{Daily: 7}
	if keep := policy.Select([]Point{{Generation: 6, Taken: now}, {Generation: 5, Taken: time.UnixMilli(cur.Taken)}}); keep[1] {
		t.Fatal("the policy keeps generation 5 by itself; the test proves nothing")
	}
	got, err := RestoreWorld(ctx, st, prefix, 2, policy, now)
	if err != nil || got.Generation != 6 || got.PruneErr != nil {
		t.Fatalf("restore = %+v, %v", got, err)
	}
	if !slices.Contains(historyGenerations(t, st), 5) {
		t.Fatalf("history = %v; the generation the restore replaced is gone, so the restore cannot be undone", historyGenerations(t, st))
	}
	if !stored(t, st, prefix+ObjectsDir+"g5") {
		t.Fatalf("store = %v; generation 5's own object is gone", st.Keys())
	}
	undo, err := RestoreWorld(ctx, st, prefix, 5, policy, now.Add(time.Minute))
	if err != nil || undo.Generation != 7 || undo.RestoredFrom != 5 {
		t.Fatalf("undo = %+v, %v; want generation 7 from 5", undo, err)
	}
}

func TestARestoreRefusesAnEntryOfAnotherWorld(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	foreign := manifestOf(3, ObjectsDir+"g3")
	foreign.WorldID = "an-earlier-world"
	putJSON(t, st, entryKey(foreign), foreign)
	if _, err := RestoreWorld(ctx, st, prefix, 3, Retention{Last: 10}, time.Now()); !errors.Is(err, ErrNoGeneration) {
		t.Fatalf("restore of another world's entry: err = %v, want ErrNoGeneration", err)
	}
	if m, _, err := ReadManifest(ctx, st, prefix); err != nil || m.Generation != 5 {
		t.Fatalf("manifest = %+v, %v; a refused restore changed it", m, err)
	}
}

func TestAskingAgainForTheSameRestoreMakesNoNewGeneration(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	first, err := RestoreWorld(ctx, st, prefix, 2, Retention{Last: 10}, time.Now())
	if err != nil || first.Generation != 6 {
		t.Fatalf("restore = %+v, %v", first, err)
	}
	again, err := RestoreWorld(ctx, st, prefix, 2, Retention{Last: 10}, time.Now())
	if err != nil || again.Generation != 6 || again.RestoredFrom != 2 || !again.RestoredTaken.Equal(first.RestoredTaken) {
		t.Fatalf("second restore = %+v, %v; want the first one's generation 6 from 2", again, err)
	}
	if m, _, err := ReadManifest(ctx, st, prefix); err != nil || m.Generation != 6 {
		t.Fatalf("manifest = %+v, %v; want generation 6", m, err)
	}
	if got := historyGenerations(t, st); !slices.Equal(got, []int64{5, 4, 3, 2, 1}) {
		t.Fatalf("history = %v, want [5 4 3 2 1]", got)
	}
	if l, _, err := ReadLease(ctx, st, prefix); err != nil || l.Node != "" {
		t.Fatalf("lease = %+v, %v; want released", l, err)
	}

	other, err := RestoreWorld(ctx, st, prefix, 3, Retention{Last: 10}, time.Now())
	if err != nil || other.Generation != 7 || other.RestoredFrom != 3 {
		t.Fatalf("restore of another generation = %+v, %v; want generation 7 from 3", other, err)
	}
}

func TestAskingAgainAfterThePruneDroppedTheRestoredEntryAnswersTheSameRestore(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	fiveGenerations(t, st)
	first, err := RestoreWorld(ctx, st, prefix, 2, Retention{Last: 2}, time.Now())
	if err != nil || first.Generation != 6 {
		t.Fatalf("restore = %+v, %v", first, err)
	}
	history := historyGenerations(t, st)
	if slices.Contains(history, 2) {
		t.Fatalf("history = %v; the prune kept generation 2's entry, so the test proves nothing", history)
	}
	_, etag, err := ReadManifest(ctx, st, prefix)
	if err != nil {
		t.Fatal(err)
	}

	again, err := RestoreWorld(ctx, st, prefix, 2, Retention{Last: 2}, time.Now())
	if err != nil || again.Generation != 6 || again.RestoredFrom != 2 || !again.RestoredTaken.Equal(first.RestoredTaken) {
		t.Fatalf("second restore = %+v, %v; want the first one's generation 6 from 2", again, err)
	}
	if _, after, err := ReadManifest(ctx, st, prefix); err != nil || after != etag {
		t.Fatalf("manifest etag = %q, %v; want %q, the repeat wrote a manifest", after, err, etag)
	}
	if got := historyGenerations(t, st); !slices.Equal(got, history) {
		t.Fatalf("history = %v, want %v", got, history)
	}
	if l, _, err := ReadLease(ctx, st, prefix); err != nil || l.Node != "" {
		t.Fatalf("lease = %+v, %v; want released", l, err)
	}
}

func TestAskingAgainAfterTheMemberUploadedRestoresAgain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	setPolicy(t, h.st, Retention{Last: 10})
	target, err := h.publish("a", w, "p1")
	if err != nil {
		t.Fatal(err)
	}
	h.upload("a", target, 5, 1)
	h.upload("a", target, 6, 2)
	h.unpublish("a", target)
	h.node("a").Settle(ctx)
	first, err := BucketWorlds{Store: h.st}.Restore(ctx, w, 1, Retention{Last: 10})
	if err != nil || first.RestoredFrom != 1 {
		t.Fatalf("restore = %+v, %v", first, err)
	}

	target2, err := h.publish("a", w, "p2")
	if err != nil {
		t.Fatal(err)
	}
	h.waitFile(target2, ReadyFile)
	h.upload("a", target2, 7, 1)
	uploaded, _, err := ReadManifest(ctx, h.st, prefix)
	if err != nil || uploaded.Generation <= first.Generation || uploaded.RestoredFrom != 0 {
		t.Fatalf("manifest = %+v, %v; want an upload after generation %d that is no restore", uploaded, err, first.Generation)
	}
	h.unpublish("a", target2)
	h.node("a").Settle(ctx)
	stopped, _, err := ReadManifest(ctx, h.st, prefix)
	if err != nil {
		t.Fatal(err)
	}

	again, err := BucketWorlds{Store: h.st}.Restore(ctx, w, 1, Retention{Last: 10})
	if err != nil || again.Generation != stopped.Generation+1 || again.RestoredFrom != 1 {
		t.Fatalf("restore after the member ran = %+v, %v; want generation %d from 1", again, err, stopped.Generation+1)
	}
}

func TestARestoresReplacedStateStaysForTheAgeLimitAfterTheRestore(t *testing.T) {
	st := NewMemStore(time.Now)
	ctx := context.Background()
	resetWorld(t, st)
	policy := Retention{Last: 10, MaxAgeDays: 7}
	restoredAt := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	if _, err := RestoreWorld(ctx, st, prefix, 1, policy, restoredAt); err != nil {
		t.Fatal(err)
	}
	if got := historyGenerations(t, st); !slices.Equal(got, []int64{4}) {
		t.Fatalf("history after the restore = %v, want [4]: the replaced generation, the rest aged out", got)
	}
	if !stored(t, st, prefix+ObjectsDir+"large") || !stored(t, st, prefix+ObjectsDir+"built1") {
		t.Fatalf("store = %v; the restored generation's objects must stay", st.Keys())
	}

	restored, _, err := ReadManifest(ctx, st, prefix)
	if err != nil {
		t.Fatal(err)
	}
	seedEntry(t, st, restored)
	upload := manifestAt(restored.Generation+1, restoredAt.Add(24*time.Hour), ObjectsDir+"large", ObjectsDir+"built1")
	seedCurrent(t, st, upload)
	day := 24 * time.Hour
	if _, err := Prune(ctx, st, prefix, PruneRequest{Current: upload, Policy: policy, Now: restoredAt.Add(7 * day)}); err != nil {
		t.Fatal(err)
	}
	if got := historyGenerations(t, st); !slices.Equal(got, []int64{5, 4}) {
		t.Fatalf("history 7 days after the restore = %v, want [5 4]: the replaced state stays restorable", got)
	}
	if _, err := Prune(ctx, st, prefix, PruneRequest{Current: upload, Policy: policy, Now: restoredAt.Add(7*day + time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got := historyGenerations(t, st); !slices.Equal(got, []int64{5}) {
		t.Fatalf("history past 7 days after the restore = %v, want [5]", got)
	}
	if stored(t, st, prefix+ObjectsDir+"fresh") {
		t.Fatalf("store = %v; the expired replaced state's object must go", st.Keys())
	}
}
