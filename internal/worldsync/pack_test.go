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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// writeNoise fills dir with incompressible files below PackBelow, total bytes
// in all.
func writeNoise(t *testing.T, dir string, total int64) map[string][]byte {
	t.Helper()
	r := rand.New(rand.NewSource(1))
	then := time.Unix(1_700_000_000, 0)
	files := map[string][]byte{}
	for i := 0; total > 0; i++ {
		b := make([]byte, min(1+r.Int63n(PackBelow-1), total))
		r.Read(b)
		total -= int64(len(b))
		rel := fmt.Sprintf("worlds/world/data/f%05d.dat", i)
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, then, then); err != nil {
			t.Fatal(err)
		}
		files[rel] = b
	}
	return files
}

// smallPacks lets a test spread a few hundred KiB over several packs.
func smallPacks(t *testing.T) {
	old := packCap
	packCap = 4 * packRoom
	t.Cleanup(func() { packCap = old })
}

type packSize struct{ body, tar int64 }

// packRecorder keeps no bodies, only what each pack put weighed and how many
// pack puts ran at once.
type packRecorder struct {
	hold time.Duration

	mu          sync.Mutex
	packs       map[string]packSize
	inFlight    int
	maxInFlight int
}

func (r *packRecorder) Get(context.Context, string) (io.ReadCloser, ObjectInfo, error) {
	return nil, ObjectInfo{}, ErrNotFound
}

func (r *packRecorder) Head(context.Context, string) (ObjectInfo, error) {
	return ObjectInfo{}, ErrNotFound
}

func (r *packRecorder) Put(_ context.Context, key string, body io.ReadSeeker, _ PutCondition) (ObjectInfo, error) {
	if !strings.Contains(key, "/"+PacksDir) {
		_, err := io.Copy(io.Discard, body)
		return ObjectInfo{ETag: "e"}, err
	}
	r.mu.Lock()
	r.inFlight++
	r.maxInFlight = max(r.maxInFlight, r.inFlight)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()
	time.Sleep(r.hold)
	n, err := io.Copy(io.Discard, body)
	if err != nil {
		return ObjectInfo{}, err
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return ObjectInfo{}, err
	}
	gz, err := gzip.NewReader(body)
	if err != nil {
		return ObjectInfo{}, err
	}
	tn, err := io.Copy(io.Discard, gz)
	if err != nil {
		return ObjectInfo{}, err
	}
	r.mu.Lock()
	if r.packs == nil {
		r.packs = map[string]packSize{}
	}
	r.packs[key] = packSize{body: n, tar: tn}
	r.mu.Unlock()
	return ObjectInfo{ETag: "e"}, nil
}

func (r *packRecorder) Delete(context.Context, string) error { return nil }

func (r *packRecorder) List(context.Context, string) ([]string, error) { return nil, nil }

func (r *packRecorder) ListDirs(context.Context, string) ([]string, error) { return nil, nil }

func TestNoPackOutgrowsTheCap(t *testing.T) {
	smallPacks(t)
	data := t.TempDir()
	writeNoise(t, data, 10*packCap)
	st := &packRecorder{}
	if _, _, err := CommitSnapshot(context.Background(), st, prefix, snapshotOf(t, data, nil, 1), nil, "", false, NewWorldID); err != nil {
		t.Fatal(err)
	}
	if len(st.packs) < 10 {
		t.Errorf("%d packs for %d bytes of small files; want them split at %d", len(st.packs), 10*packCap, packCap)
	}
	for k, s := range st.packs {
		if s.tar > packCap || s.body > packBody(packCap) {
			t.Errorf("%s: %d bytes of tar in a body of %d; want at most %d and %d", k, s.tar, s.body, packCap, packBody(packCap))
		}
	}
}

func TestANodeHoldsAtMostPacksInFlightPacksAcrossItsWorlds(t *testing.T) {
	smallPacks(t)
	data := t.TempDir()
	writeNoise(t, data, 3*packCap/2)
	snap := snapshotOf(t, data, nil, 1)
	st := &packRecorder{hold: 50 * time.Millisecond}
	var g sync.WaitGroup
	errs := make(chan error, 2*packsInFlight)
	for w := range 2 * packsInFlight {
		g.Add(1)
		go func() {
			defer g.Done()
			_, _, err := CommitSnapshot(context.Background(), st, fmt.Sprintf("ns/g/w%d/", w), snap, nil, "", false, NewWorldID)
			errs <- err
		}()
	}
	g.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if st.maxInFlight > packsInFlight {
		t.Fatalf("%d packs uploading at once; want at most %d", st.maxInFlight, packsInFlight)
	}
	if want := 2 * 2 * packsInFlight; len(st.packs) < want {
		t.Fatalf("%d packs; want at least %d", len(st.packs), want)
	}
}

func TestManyPacksRoundTripAndAreCollectedTogether(t *testing.T) {
	smallPacks(t)
	st := NewMemStore(time.Now)
	data := t.TempDir()
	files := writeNoise(t, data, 5*packCap/2)
	then := time.Unix(1_700_000_000, 0)
	writeFile(t, filepath.Join(data, "worlds/world/region/r.0.0.mca"), PackBelow+5, then)

	m1, e1, err := UploadSnapshot(context.Background(), st, prefix, snapshotOf(t, data, nil, 1), nil, "", NewWorldID)
	if err != nil {
		t.Fatal(err)
	}
	gen1, _ := st.List(context.Background(), prefix+PacksDir)
	if len(gen1) < 3 {
		t.Fatalf("packs = %v; want the small files split over several", gen1)
	}
	assertRestores(t, st, m1, files)

	changed := "worlds/world/data/f00000.dat"
	files[changed] = []byte("changed")
	if err := os.WriteFile(filepath.Join(data, changed), files[changed], 0o644); err != nil {
		t.Fatal(err)
	}
	m2, _, err := UploadSnapshot(context.Background(), st, prefix, snapshotOf(t, data, m1.Files, 2), &m1, e1, NewWorldID)
	if err != nil {
		t.Fatal(err)
	}
	gen2, _ := st.List(context.Background(), prefix+PacksDir)
	named := map[string]bool{}
	for _, f := range m2.Files {
		named[f.Object] = true
	}
	for _, k := range gen2 {
		if !named[strings.TrimPrefix(k, prefix)] {
			t.Errorf("%s survived the prune, and generation 2 does not name it", k)
		}
	}
	if len(gen2) < 3 {
		t.Errorf("packs after generation 2 = %v", gen2)
	}
	assertRestores(t, st, m2, files)

	if _, err := Prune(context.Background(), st, prefix, PruneRequest{Current: m2, Sweep: true}); err != nil {
		t.Fatal(err)
	}
	if swept, _ := st.List(context.Background(), prefix+PacksDir); len(swept) != len(gen2) {
		t.Fatalf("packs after the sweep = %v, before = %v; the sweep took one the manifest names", swept, gen2)
	}
	assertRestores(t, st, m2, files)
}

func TestHistoryKeepsEveryPackOfAKeptGeneration(t *testing.T) {
	smallPacks(t)
	st := NewMemStore(time.Now)
	data := t.TempDir()
	files := writeNoise(t, data, 5*packCap/2)
	m1, e1, err := CommitSnapshot(context.Background(), st, prefix, snapshotOf(t, data, nil, 1), nil, "", true, NewWorldID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "worlds/world/data/f00000.dat"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	m2, _, err := CommitSnapshot(context.Background(), st, prefix, snapshotOf(t, data, m1.Files, 2), &m1, e1, true, NewWorldID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(context.Background(), st, prefix, PruneRequest{Current: m2, Replaced: &m1, Policy: Retention{Last: 2}, Sweep: true}); err != nil {
		t.Fatal(err)
	}
	assertRestores(t, st, m1, files)
}

func assertRestores(t *testing.T, st Store, m Manifest, files map[string][]byte) {
	t.Helper()
	out := t.TempDir()
	if err := Download(context.Background(), st, prefix, out, m, 4, -1); err != nil {
		t.Fatal(err)
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(out, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: restored %d bytes that differ from the %d written", rel, len(got), len(want))
		}
	}
}

// heldUpload blocks every object put until its context ends.
type heldUpload struct {
	*MemStore
	started, finished atomic.Int32
}

func (h *heldUpload) Put(ctx context.Context, key string, body io.ReadSeeker, cond PutCondition) (ObjectInfo, error) {
	if !strings.Contains(key, "/"+ObjectsDir) {
		return h.MemStore.Put(ctx, key, body, cond)
	}
	h.started.Add(1)
	defer h.finished.Add(1)
	select {
	case <-ctx.Done():
		return ObjectInfo{}, ctx.Err()
	case <-time.After(10 * time.Second):
		return ObjectInfo{}, errors.New("held upload timed out")
	}
}

func TestAFailedCommitLeavesNoUploadRunning(t *testing.T) {
	st := &heldUpload{MemStore: NewMemStore(time.Now)}
	data := t.TempDir()
	then := time.Unix(1_700_000_000, 0)
	writeFile(t, filepath.Join(data, "worlds/world/a.mca"), PackBelow+1, then)
	writeFile(t, filepath.Join(data, "worlds/world/b.dat"), 3, then)
	snap := snapshotOf(t, data, nil, 1)
	if err := os.Remove(filepath.Join(snap, "worlds/world/b.dat")); err != nil {
		t.Fatal(err)
	}
	_, _, err := CommitSnapshot(context.Background(), st, prefix, snap, nil, "", false, NewWorldID)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want the missing file", err)
	}
	time.Sleep(100 * time.Millisecond)
	if s, f := st.started.Load(), st.finished.Load(); s != f {
		t.Fatalf("%d uploads started and %d finished; the commit returned with uploads still reading the snapshot", s, f)
	}
}

func TestATarHeaderNeverOutgrowsPackRoom(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	long := strings.Repeat("d/", 2047) + "f"
	if err := tw.WriteHeader(&tar.Header{Name: long, Mode: 0o644, Size: PackBelow - 1, ModTime: time.Unix(0, 1_700_000_000_123_456_789)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(make([]byte, PackBelow-1)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() > packRoom {
		t.Fatalf("one file below PackBelow with a %d-byte path takes %d bytes of tar; packRoom is %d", len(long), buf.Len(), packRoom)
	}
}
