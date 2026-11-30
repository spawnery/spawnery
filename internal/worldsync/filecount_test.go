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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spawnery/spawnery/internal/prune"
)

func fillPlayers(t *testing.T, data string, from, to int) {
	t.Helper()
	dir := filepath.Join(data, "worlds/world/playerdata")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := from; i < to; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%08x-d9cb-469f-a165-%012x.dat", i, i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAScanStopsAtTheFileLimit(t *testing.T) {
	dir := t.TempDir()
	fillPlayers(t, dir, 0, 300)
	visited := 0
	walkHook = func(string) { visited++ }
	t.Cleanup(func() { walkHook = nil })

	_, err := Scan(dir, keepOf(t, "worlds/world"), 20)
	if !errors.Is(err, ErrTooManyFiles) || !strings.Contains(err.Error(), "more than 20") {
		t.Fatalf("err = %v, want %v naming the limit", err, ErrTooManyFiles)
	}
	if visited > 25 {
		t.Fatalf("the scan visited %d entries for a limit of 20 files", visited)
	}
}

func TestAScanReadsALargeDirectoryInBatches(t *testing.T) {
	dir := t.TempDir()
	fillPlayers(t, dir, 0, 10_000)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err := Scan(dir, keepOf(t, "worlds/world"), 10)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("err = %v, want %v", err, ErrTooManyFiles)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 256<<10 {
		t.Fatalf("a scan that stops after 10 files allocated %d bytes in a directory of 10000", alloc)
	}
}

// The check stops at the first world entry, so what it allocates is what it
// read before it: a directory without one is read whole either way.
func fillRegions(t *testing.T, dir string, n int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("r.%d.0.mca", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func worldOutsideAllocates(t *testing.T, data string) uint64 {
	t.Helper()
	replace, err := prune.ParseReplace(nil)
	if err != nil {
		t.Fatal(err)
	}
	keep := keepOf(t, "worlds/world")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	rel, err := worldOutside(data, keep, replace)
	runtime.ReadMemStats(&after)
	if err != nil || rel == "" {
		t.Fatalf("worldOutside = %q, %v, want a world outside keep", rel, err)
	}
	return after.TotalAlloc - before.TotalAlloc
}

func TestTheKeepCheckReadsALargeUnkeptDirectoryInBatches(t *testing.T) {
	data := t.TempDir()
	fillRegions(t, data, 10_000)
	if alloc := worldOutsideAllocates(t, data); alloc > 256<<10 {
		t.Fatalf("a check that stops at the first world allocated %d bytes in a directory of 10000", alloc)
	}
}

func TestTheKeepCheckReadsALargeDirectoryBelowAnUnkeptOneInBatches(t *testing.T) {
	data := t.TempDir()
	fillRegions(t, filepath.Join(data, "junk"), 10_000)
	if alloc := worldOutsideAllocates(t, data); alloc > 256<<10 {
		t.Fatalf("a check that stops at the first world allocated %d bytes in a directory of 10000", alloc)
	}
}

func TestTheFileLimitCountsThePathsBytes(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	long := strings.Repeat("p", 190)
	writeFile(t, filepath.Join(dir, "worlds/world", long+"1"), 0, now)
	writeFile(t, filepath.Join(dir, "worlds/world", long+"2"), 0, now)
	if _, err := Scan(dir, keepOf(t, "worlds/world"), 4); err != nil {
		t.Fatalf("two paths of %d bytes under a limit of 4 files: %v", len("worlds/world/"+long+"1"), err)
	}
	writeFile(t, filepath.Join(dir, "worlds/world", long+"3"), 0, now)
	if _, err := Scan(dir, keepOf(t, "worlds/world"), 4); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("three paths of %d bytes under a limit of 4 files: err = %v, want %v", len("worlds/world/"+long+"1"), err, ErrTooManyFiles)
	}
}

func TestAWorldAtTheFileLimitRoundTrips(t *testing.T) {
	data := t.TempDir()
	fillPlayers(t, data, 0, 20)
	snap := t.TempDir()
	if _, err := TakeSnapshot(data, snap, keepOf(t, "worlds/world"), nil, 1, time.Unix(1_700_000_000, 0), 20); err != nil {
		t.Fatalf("a world of exactly the limit: %v", err)
	}
	st := NewMemStore(time.Now)
	m, _, err := UploadSnapshot(context.Background(), st, "w/", snap, nil, "", NewWorldID)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := readManifestUpTo(context.Background(), st, "w/", 20)
	if err != nil || len(got.Files) != 20 || got.WorldID != m.WorldID || got.Generation != 1 {
		t.Fatalf("manifest = %d files of %q generation %d, %v", len(got.Files), got.WorldID, got.Generation, err)
	}
	out := t.TempDir()
	if err := Download(context.Background(), st, "w/", out, got, 4, -1); err != nil {
		t.Fatal(err)
	}
	files, err := Scan(out, keepOf(t, "worlds/world"), 20)
	if err != nil || len(files) != 20 {
		t.Fatalf("downloaded %d files, %v", len(files), err)
	}

	fillPlayers(t, data, 20, 21)
	if _, err := TakeSnapshot(data, t.TempDir(), keepOf(t, "worlds/world"), nil, 2, time.Unix(1_700_000_000, 0), 20); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("one file over the limit: err = %v, want %v", err, ErrTooManyFiles)
	}
}

type readCountingStore struct {
	Store
	read int
}

type countingReader struct {
	io.ReadCloser
	n *int
}

func (r countingReader) Read(b []byte) (int, error) {
	n, err := r.ReadCloser.Read(b)
	*r.n += n
	return n, err
}

func (c *readCountingStore) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	rc, info, err := c.Store.Get(ctx, key)
	if err != nil {
		return nil, info, err
	}
	return countingReader{rc, &c.read}, info, nil
}

func TestAManifestOverTheLimitIsRefusedBeforeItIsReadWhole(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore(time.Now)
	m := Manifest{WorldID: "w1", Generation: 4, Taken: 7}
	for i := 0; i < 2000; i++ {
		m.Files = append(m.Files, FileEntry{Path: fmt.Sprintf("worlds/world/playerdata/%05d.dat", i), Mode: 0o644, Object: "packs/4-0123456789abcdef.tar.gz"})
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, "w/"+ManifestName, bytes.NewReader(body), PutCondition{}); err != nil {
		t.Fatal(err)
	}

	counting := &readCountingStore{Store: st}
	if _, _, err := readManifestUpTo(ctx, counting, "w/", 10); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("err = %v, want %v", err, ErrTooManyFiles)
	}
	if counting.read > len(body)/4 {
		t.Fatalf("read %d of %d bytes to refuse a manifest over a limit of 10 files", counting.read, len(body))
	}

	got, _, err := readManifestUpTo(ctx, st, "w/", 2000)
	if err != nil || got.WorldID != "w1" || got.Generation != 4 || got.Taken != 7 || len(got.Files) != 2000 || got.Files[1999] != m.Files[1999] {
		t.Fatalf("manifest at the limit = %q generation %d taken %d with %d files, %v", got.WorldID, got.Generation, got.Taken, len(got.Files), err)
	}
}

func TestACutOffListingIsRefused(t *testing.T) {
	const whole = `{"worldId":"w1","files":[{"path":"a","object":"o"},{"path":"b","object":"o"}]}`
	var m Manifest
	if err := decodeListing(strings.NewReader(whole), 0, &m, func(e FileEntry) { m.Files = append(m.Files, e) }); err != nil ||
		m.WorldID != "w1" || len(m.Files) != 2 {
		t.Fatalf("the whole listing = %q with %d files, %v", m.WorldID, len(m.Files), err)
	}
	for _, cut := range []string{
		`{"worldId":"w1"`,
		`{"worldId":"w1","files":[]`,
		`{"files":[],"worldId":"w1"`,
		`{"worldId":"w1","files":[`,
		`{"worldId":"w1","files":[{"path":"a","object":"o"}`,
		`{"worldId":"w1","files":[{"path":"a","object":"o"},`,
		`{"worldId":"w1","files":[{"path":"a","object":"o"},{"path":"b"`,
	} {
		var m Manifest
		if err := decodeListing(strings.NewReader(cut), 0, &m, func(FileEntry) {}); err == nil {
			t.Errorf("%s decoded without error", cut)
		}
	}
}

func TestASnapshotListingOverTheLimitIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := Snap{Seq: 3, Taken: 9}
	for i := 0; i < 50; i++ {
		s.Files = append(s.Files, SnapFile{FileEntry: FileEntry{Path: fmt.Sprintf("worlds/world/playerdata/%05d.dat", i)}, Copied: i%2 == 0})
	}
	if err := writeJSON(filepath.Join(dir, snapFile), s); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnap(dir, 10); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("err = %v, want %v", err, ErrTooManyFiles)
	}
	got, err := ReadSnap(dir, 50)
	if err != nil || got.Seq != 3 || got.Taken != 9 || len(got.Files) != 50 || !got.Files[48].Copied || got.Files[49].Copied {
		t.Fatalf("snapshot at the limit = %+v, %v", got, err)
	}
}

func waitDone(t *testing.T, n *Node, target, seq string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n.Settle(context.Background())
		b, err := os.ReadFile(filepath.Join(target, DoneFile))
		if got := strings.TrimSpace(string(b)); err == nil && (got == seq || strings.HasPrefix(got, "failed "+seq+" ")) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("request %s was never answered under %s", seq, target)
	return ""
}

func TestAWorldOverTheFileLimitFailsOnlyItsOwnSnapshot(t *testing.T) {
	h := newHarness(t)
	h.maxFiles = 10
	a := h.node("a")
	target, err := h.publish("a", w, "p1")
	if err != nil {
		t.Fatal(err)
	}
	fillPlayers(t, target, 0, 5)
	h.request(target, "1")
	if got := waitDone(t, a, target, "1"); got != "1" {
		t.Fatalf("done = %q, want 1", got)
	}
	a.Settle(context.Background())

	fillPlayers(t, target, 5, 15)
	h.request(target, "2")
	want := "failed 2 " + ErrTooManyFiles.Error() + ": more than 10"
	if got := waitDone(t, a, target, "2"); !strings.HasPrefix(got, want) {
		t.Fatalf("done = %q, want it to start with %q", got, want)
	}

	other := "ns/g/k2"
	target2, err := h.publish("a", other, "p2")
	if err != nil {
		t.Fatal(err)
	}
	fillPlayers(t, target2, 0, 3)
	h.request(target2, "1")
	if got := waitDone(t, a, target2, "1"); got != "1" {
		t.Fatalf("the other world's snapshot: done = %q, want 1", got)
	}
	a.Settle(context.Background())
	if m, _, err := ReadManifest(context.Background(), h.st, WorldPrefix("", other)); err != nil || len(m.Files) != 3 {
		t.Fatalf("the other world's manifest: %d files, %v", len(m.Files), err)
	}
	if m, _, err := ReadManifest(context.Background(), h.st, WorldPrefix("", w)); err != nil || m.Generation != 1 || len(m.Files) != 5 {
		t.Fatalf("the world over the limit lost its last good generation: generation %d with %d files, %v", m.Generation, len(m.Files), err)
	}
}

func TestAPendingSnapshotOverTheFileLimitHoldsUpNoOtherWorld(t *testing.T) {
	h := newHarness(t)
	target, _ := h.publish("a", w, "p1")
	fillPlayers(t, target, 0, 15)
	h.st.SetOutage(errors.New("down"))
	h.unpublish("a", target)
	h.st.SetOutage(nil)

	cfg := h.node("a").cfg
	cfg.MaxFiles = 10
	restarted, err := NewNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	restarted.Settle(context.Background())
	if exists, _ := WorldExists(context.Background(), h.st, "", w); exists {
		t.Fatal("a snapshot over the limit went up")
	}

	other := "ns/g/k2"
	target2 := filepath.Join(t.TempDir(), "mount")
	if err := restarted.Publish(context.Background(), PublishRequest{World: other, Keep: []string{"worlds/world"}, Target: target2, Pod: "p2"}); err != nil {
		t.Fatal(err)
	}
	fillPlayers(t, target2, 0, 3)
	h.request(target2, "1")
	if got := waitDone(t, restarted, target2, "1"); got != "1" {
		t.Fatalf("the other world's snapshot: done = %q, want 1", got)
	}
	restarted.Settle(context.Background())
	if exists, _ := WorldExists(context.Background(), h.st, "", other); !exists {
		t.Fatal("the other world did not upload")
	}
}

func TestAManifestOverTheFileLimitIsRefusedAtPublish(t *testing.T) {
	h := newHarness(t)
	data := t.TempDir()
	fillPlayers(t, data, 0, 15)
	if _, err := Import(context.Background(), h.st, "", w, []string{"worlds/world"}, data, DefaultMaxFiles); err != nil {
		t.Fatal(err)
	}
	h.maxFiles = 10
	if _, err := h.publish("a", w, "p1"); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), ErrTooManyFiles.Error()) {
		t.Fatalf("err = %v, want %v naming %v", err, ErrUnavailable, ErrTooManyFiles)
	}
	target2, err := h.publish("a", "ns/g/k2", "p2")
	if err != nil {
		t.Fatalf("another world on the same node: %v", err)
	}
	h.waitFile(target2, ReadyFile)
}

func TestImportRefusesAWorldOverTheFileLimit(t *testing.T) {
	st := NewMemStore(time.Now)
	data := t.TempDir()
	fillPlayers(t, data, 0, 15)
	if _, err := Import(context.Background(), st, "", w, []string{"worlds/world"}, data, 10); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("err = %v, want %v", err, ErrTooManyFiles)
	}
	if exists, _ := WorldExists(context.Background(), st, "", w); exists {
		t.Fatal("an import over the limit went up")
	}
}
