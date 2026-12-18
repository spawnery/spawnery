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

package depot

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const testKey = "paper/1.21.4/232"

type entry struct {
	name     string
	body     string
	typeflag byte
	linkname string
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func manifestOf(key string, files map[string]string) Manifest {
	r := strings.SplitN(key, "/", 3)
	m := Manifest{Type: r[0], Version: r[1], Build: r[2], UpstreamSHA256: sum("upstream")}
	for p, body := range files {
		m.Files = append(m.Files, File{Path: p, SHA256: sum(body), Size: int64(len(body))})
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	return m
}

func manifestEntry(m Manifest) entry {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return entry{name: "manifest.json", body: string(b)}
}

// tarOf returns the archive and the offset just past each entry's content.
func tarOf(t *testing.T, entries ...entry) ([]byte, []int) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	var ends []int
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typeflag, Linkname: e.linkname}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			t.Fatal(err)
		}
		if err := tw.Flush(); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, buf.Len())
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), ends
}

func buildTar(t *testing.T, key string, files map[string]string) []byte {
	t.Helper()
	entries := []entry{manifestEntry(manifestOf(key, files))}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		entries = append(entries, entry{name: p, body: files[p]})
	}
	b, _ := tarOf(t, entries...)
	return b
}

var sampleFiles = map[string]string{
	"versions/1.21.4/paper-1.21.4.jar": "patched server",
	"libraries/com/example/lib.jar":    "a library",
	"launch.classpath":                 "/opt/server/libraries/com/example/lib.jar",
	"launch.main":                      "io.papermc.paper.PaperBootstrap",
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func newStore(t *testing.T) (*Store, *fakeClock) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	return &Store{Root: t.TempDir(), Clock: clock.Now}, clock
}

func rootEntries(t *testing.T, s *Store) []string {
	t.Helper()
	des, err := os.ReadDir(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

func assertNothingVisible(t *testing.T, s *Store, key string) {
	t.Helper()
	if _, ok, err := s.Manifest(key); err != nil || ok {
		t.Errorf("Manifest(%q) = found %v, err %v; want not found", key, ok, err)
	}
	if got := rootEntries(t, s); len(got) != 1 || got[0] != ".tmp" {
		t.Errorf("Root holds %v, want only .tmp", got)
	}
	if des, err := os.ReadDir(filepath.Join(s.Root, ".tmp")); err != nil || len(des) != 0 {
		t.Errorf(".tmp holds %d entries (err %v), want none", len(des), err)
	}
}

func TestPutStoresAndServesTheTree(t *testing.T) {
	s, _ := newStore(t)
	m, err := s.Put(testKey, bytes.NewReader(buildTar(t, testKey, sampleFiles)))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, ok, err := s.Manifest(testKey)
	if err != nil || !ok {
		t.Fatalf("Manifest: found %v, err %v", ok, err)
	}
	want, _ := m.Digest()
	if d, _ := got.Digest(); d != want {
		t.Errorf("stored manifest digest %s, Put returned %s", d, want)
	}

	var buf bytes.Buffer
	if err := s.WriteTree(testKey, &buf); err != nil {
		t.Fatalf("WriteTree: %v", err)
	}
	tr := tar.NewReader(&buf)
	seen := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		seen[h.Name] = string(b)
	}
	if len(seen) != len(sampleFiles) {
		t.Errorf("tree.tar holds %d files, want %d: %v", len(seen), len(sampleFiles), seen)
	}
	for p, body := range sampleFiles {
		if seen[p] != body {
			t.Errorf("tree.tar %s = %q, want %q", p, seen[p], body)
		}
	}
}

func TestPutVerifiesEveryFileAgainstTheManifest(t *testing.T) {
	cases := map[string][]entry{
		"content differs": {
			manifestEntry(manifestOf(testKey, map[string]string{"a.jar": "hello"})),
			{name: "a.jar", body: "jello"},
		},
		"size differs": {
			manifestEntry(manifestOf(testKey, map[string]string{"a.jar": "hello"})),
			{name: "a.jar", body: "hello!"},
		},
		"file missing": {
			manifestEntry(manifestOf(testKey, map[string]string{"a.jar": "hello", "b.jar": "b"})),
			{name: "a.jar", body: "hello"},
		},
		"file not listed": {
			manifestEntry(manifestOf(testKey, map[string]string{"a.jar": "hello"})),
			{name: "a.jar", body: "hello"},
			{name: "extra.jar", body: "extra"},
		},
		"no manifest": {
			{name: "a.jar", body: "hello"},
		},
		"manifest names another build": {
			manifestEntry(manifestOf("paper/1.21.4/233", map[string]string{"a.jar": "hello"})),
			{name: "a.jar", body: "hello"},
		},
		"manifest lists itself": {
			manifestEntry(manifestOf(testKey, map[string]string{"manifest.json": "x"})),
		},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			b, _ := tarOf(t, entries...)
			_, err := s.Put(testKey, bytes.NewReader(b))
			if err == nil {
				t.Fatal("Put accepted a tree that does not match its manifest")
			}
			if !errors.Is(err, ErrInvalidTree) {
				t.Errorf("err = %v, want ErrInvalidTree", err)
			}
			assertNothingVisible(t, s, testKey)
		})
	}
}

type failingReader struct {
	r     io.Reader
	after int
	read  int
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.read >= f.after {
		return 0, errors.New("connection reset")
	}
	if len(p) > f.after-f.read {
		p = p[:f.after-f.read]
	}
	n, err := f.r.Read(p)
	f.read += n
	return n, err
}

func TestAPutKilledHalfwayLeavesNothingVisible(t *testing.T) {
	s, _ := newStore(t)
	files := map[string]string{"a.jar": "first file", "b.jar": "second file"}
	b, ends := tarOf(t,
		manifestEntry(manifestOf(testKey, files)),
		entry{name: "a.jar", body: files["a.jar"]},
		entry{name: "b.jar", body: files["b.jar"]},
	)
	_, err := s.Put(testKey, &failingReader{r: bytes.NewReader(b), after: ends[1]})
	if err == nil {
		t.Fatal("Put succeeded although its stream broke after the first file")
	}
	assertNothingVisible(t, s, testKey)

	if _, err := s.Put(testKey, bytes.NewReader(b)); err != nil {
		t.Fatalf("a complete Put after the broken one: %v", err)
	}
	if _, ok, err := s.Manifest(testKey); err != nil || !ok {
		t.Errorf("Manifest after the complete Put: found %v, err %v", ok, err)
	}
}

func TestPutRefusesAKeyThatIsThere(t *testing.T) {
	s, _ := newStore(t)
	b := buildTar(t, testKey, sampleFiles)
	if _, err := s.Put(testKey, bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(testKey, bytes.NewReader(b)); !errors.Is(err, ErrExists) {
		t.Errorf("second Put err = %v, want ErrExists", err)
	}
	if des, err := os.ReadDir(filepath.Join(s.Root, ".tmp")); err != nil || len(des) != 0 {
		t.Errorf(".tmp holds %d entries (err %v) after the refused Put", len(des), err)
	}
}

func TestPathsCannotLeaveTheBuild(t *testing.T) {
	const leaves, kind = "leaves the build", "neither a regular file nor a directory"
	cases := map[string]struct {
		bad  entry
		want string
	}{
		"parent":       {entry{name: "../../../x", body: "x"}, leaves},
		"inner parent": {entry{name: "a/../../../../x", body: "x"}, leaves},
		"absolute":     {entry{name: "/etc/x", body: "x"}, leaves},
		"symlink":      {entry{name: "a.jar", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"}, kind},
		"hardlink":     {entry{name: "a.jar", typeflag: tar.TypeLink, linkname: "b.jar"}, kind},
		"device":       {entry{name: "a.jar", typeflag: tar.TypeChar}, kind},
		"fifo":         {entry{name: "a.jar", typeflag: tar.TypeFifo}, kind},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			b, _ := tarOf(t,
				manifestEntry(manifestOf(testKey, map[string]string{"a.jar": "a"})),
				c.bad,
				entry{name: "a.jar", body: "a"},
			)
			_, err := s.Put(testKey, bytes.NewReader(b))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Put of entry %q: err = %v, want one saying %q", c.bad.name, err, c.want)
			}
			assertNothingVisible(t, s, testKey)
			if _, err := os.Lstat(filepath.Join(filepath.Dir(s.Root), "x")); err == nil {
				t.Errorf("an entry was written outside Root")
			}
		})
	}
}

func TestManifestPathsCannotLeaveTheBuild(t *testing.T) {
	for _, p := range []string{"../x", "/etc/x", "a/../b", "./a", "a//b", "", "."} {
		m := manifestOf(testKey, nil)
		m.Files = []File{{Path: p, SHA256: sum("x"), Size: 1}}
		if err := m.validate(); err == nil {
			t.Errorf("validate accepted path %q", p)
		}
	}
}

func TestKeysAreThreePlainSegments(t *testing.T) {
	good := []string{"paper/1.21.4/232", "velocity/3.4.0-SNAPSHOT/500", "canvas/1.21.4/a_b.c-d"}
	bad := []string{
		"", "paper", "paper/1.21.4", "paper/1.21.4/232/x", "/paper/1.21.4/232",
		"paper/1.21.4/232/", "paper//232", "paper/../232", "paper/./232",
		"paper/1.21.4/.hidden", "paper/1.21.4/-x", "paper/1 21/232", "paper/1.21.4/2%2F",
		"pa\\per/1/2",
	}
	for _, k := range good {
		if _, err := parseKey(k); err != nil {
			t.Errorf("parseKey(%q) = %v, want ok", k, err)
		}
	}
	s, _ := newStore(t)
	for _, k := range bad {
		if _, err := parseKey(k); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("parseKey(%q) = %v, want ErrInvalidKey", k, err)
		}
		if _, _, err := s.Manifest(k); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Manifest(%q) = %v, want ErrInvalidKey", k, err)
		}
		if _, err := s.Put(k, bytes.NewReader(nil)); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Put(%q) = %v, want ErrInvalidKey", k, err)
		}
		if err := s.Retain([]string{testKey, k}); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Retain(%q) = %v, want ErrInvalidKey", k, err)
		}
	}
}

func TestGarbageKeepsWhatWasRetainedWithinTheGrace(t *testing.T) {
	const grace = 7 * 24 * time.Hour
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	retainedKey := "paper/1.21.4/233"

	setup := func(t *testing.T) (*Store, *fakeClock) {
		s, clock := newStore(t)
		clock.now = t0
		for _, k := range []string{testKey, retainedKey} {
			if _, err := s.Put(k, bytes.NewReader(buildTar(t, k, sampleFiles))); err != nil {
				t.Fatal(err)
			}
		}
		return s, clock
	}
	present := func(t *testing.T, s *Store, k string) bool {
		_, ok, err := s.Manifest(k)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	t.Run("kept just inside the grace", func(t *testing.T) {
		s, clock := setup(t)
		clock.now = t0.Add(grace - time.Second)
		removed, err := s.CollectGarbage(grace)
		if err != nil {
			t.Fatal(err)
		}
		if len(removed) != 0 || !present(t, s, testKey) {
			t.Errorf("removed %v at t0+7d-1s, want nothing", removed)
		}
	})

	t.Run("removed just past the grace, retained survives", func(t *testing.T) {
		s, clock := setup(t)
		clock.now = t0.Add(6 * 24 * time.Hour)
		if err := s.Retain([]string{retainedKey, "paper/1.21.4/999"}); err != nil {
			t.Fatal(err)
		}
		clock.now = t0.Add(grace + time.Second)
		removed, err := s.CollectGarbage(grace)
		if err != nil {
			t.Fatal(err)
		}
		if len(removed) != 1 || removed[0] != testKey {
			t.Errorf("removed %v at t0+7d+1s, want [%s]", removed, testKey)
		}
		if present(t, s, testKey) {
			t.Errorf("%s still present after it was collected", testKey)
		}
		if _, err := os.Stat(filepath.Join(s.Root, "builds", "paper", "1.21.4", "232")); !os.IsNotExist(err) {
			t.Errorf("the collected build's directory is still there: %v", err)
		}

		clock.now = t0.Add(8 * 24 * time.Hour)
		removed, err = s.CollectGarbage(grace)
		if err != nil {
			t.Fatal(err)
		}
		if len(removed) != 0 || !present(t, s, retainedKey) {
			t.Errorf("removed %v at t0+8d, want the build retained at t0+6d kept", removed)
		}
	})

	t.Run("an abandoned upload goes too", func(t *testing.T) {
		s, clock := setup(t)
		leftover := filepath.Join(s.Root, ".tmp", "put-abandoned")
		if err := os.MkdirAll(filepath.Join(leftover, "tree"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(leftover, t0, t0); err != nil {
			t.Fatal(err)
		}
		clock.now = t0.Add(grace + time.Second)
		if _, err := s.CollectGarbage(grace); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Errorf("an upload abandoned at t0 is still in .tmp: %v", err)
		}
	})
}

func TestPutRefusesMoreFilesThanTheCap(t *testing.T) {
	files := map[string]string{"a.jar": "a", "b.jar": "b", "c.jar": "c"}
	s, _ := newStore(t)
	s.MaxFiles = 2
	_, err := s.Put(testKey, bytes.NewReader(buildTar(t, testKey, files)))
	if !errors.Is(err, ErrInvalidTree) || !strings.Contains(err.Error(), "more than 2 files") {
		t.Fatalf("Put of 3 files under a cap of 2: err = %v, want a refusal for the count", err)
	}
	assertNothingVisible(t, s, testKey)
	s.MaxFiles = 3
	if _, err := s.Put(testKey, bytes.NewReader(buildTar(t, testKey, files))); err != nil {
		t.Errorf("Put of 3 files under a cap of 3: %v", err)
	}
}

func TestInitClearsWhatAKilledDepotLeftInTmp(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Put(testKey, bytes.NewReader(buildTar(t, testKey, sampleFiles))); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"put-123/tree/libraries", "gc-456/build"} {
		if err := os.MkdirAll(filepath.Join(s.Root, ".tmp", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	if des, err := os.ReadDir(filepath.Join(s.Root, ".tmp")); err != nil || len(des) != 0 {
		t.Errorf(".tmp holds %d entries (err %v) after Init, want none", len(des), err)
	}
	if _, ok, err := s.Manifest(testKey); err != nil || !ok {
		t.Errorf("Init lost a published build: found %v, err %v", ok, err)
	}
	fresh := &Store{Root: filepath.Join(t.TempDir(), "new")}
	if err := fresh.Init(); err != nil {
		t.Errorf("Init on an empty volume: %v", err)
	}
}

func TestConcurrentPutsOfOneKeyLeaveOneTree(t *testing.T) {
	s, _ := newStore(t)
	b := buildTar(t, testKey, sampleFiles)
	const n = 8
	errs := make(chan error, n)
	start := make(chan struct{})
	for range n {
		go func() {
			<-start
			_, err := s.Put(testKey, bytes.NewReader(b))
			errs <- err
		}()
	}
	close(start)
	won := 0
	for range n {
		switch err := <-errs; {
		case err == nil:
			won++
		case !errors.Is(err, ErrExists):
			t.Errorf("a losing Put: %v, want ErrExists", err)
		}
	}
	if won != 1 {
		t.Errorf("%d Puts succeeded, want exactly 1", won)
	}
	var buf bytes.Buffer
	if err := s.WriteTree(testKey, &buf); err != nil {
		t.Fatalf("WriteTree after the race: %v", err)
	}
	if des, err := os.ReadDir(filepath.Join(s.Root, ".tmp")); err != nil || len(des) != 0 {
		t.Errorf(".tmp holds %d entries (err %v) after the race", len(des), err)
	}
	if got := listTree(t, filepath.Join(s.Root, "builds", "paper", "1.21.4", "232", "tree")); len(got) != len(sampleFiles) {
		t.Errorf("the tree holds %v, want the %d sample files", got, len(sampleFiles))
	}
}
