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

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spawnery/spawnery/internal/depot"
)

var upstream *httptest.Server

// Go reads SSL_CERT_FILE once, so the upstream's CA goes in before any test
// opens a TLS connection.
func TestMain(m *testing.M) {
	upstream = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/velocity.jar":
			_, _ = io.WriteString(w, "pretend this is velocity")
		case "/paperclip.jar":
			_, _ = w.Write(paperclipJar(nil))
		case "/plain.jar":
			_, _ = w.Write(paperclipJar(map[string]string{}))
		default:
			http.NotFound(w, r)
		}
	}))
	dir, err := os.MkdirTemp("", "spawnery-software-test")
	if err != nil {
		panic(err)
	}
	pemFile := filepath.Join(dir, "ca.pem")
	cert := upstream.Certificate()
	if err := os.WriteFile(pemFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o644); err != nil {
		panic(err)
	}
	_ = os.Setenv("SSL_CERT_FILE", pemFile)
	code := m.Run()
	upstream.Close()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func hexSHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// paperclipJar is a bundler jar listing one server jar and one library; a
// non-nil entries map replaces them, so an empty map gives a jar that is no
// bundler.
func paperclipJar(entries map[string]string) []byte {
	if entries == nil {
		entries = map[string]string{
			"META-INF/versions.list":  "aa\t1.21.4\t1.21.4/server-1.21.4.jar\n",
			"META-INF/libraries.list": "bb\torg.x:x:1\torg/x/x.jar\n",
			"META-INF/main-class":     "io.papermc.paperclip.Main",
		}
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, _ := zw.Create(name)
		_, _ = io.WriteString(w, body)
	}
	_ = zw.Close()
	return buf.Bytes()
}

// fakeJava stands in for the JVM paperclip would run in: it lays down the
// trees the patch step produces, plus a file the served tree must not keep.
func fakeJava(t *testing.T) (argsLog string) {
	t.Helper()
	bin := t.TempDir()
	argsLog = filepath.Join(t.TempDir(), "args")
	script := `#!/bin/sh
echo "$@" > "$FAKE_JAVA_ARGS"
mkdir -p versions/1.21.4 libraries/org/x cache
printf server > versions/1.21.4/server-1.21.4.jar
printf lib > libraries/org/x/x.jar
printf cache > cache/mojang_1.21.4.jar
printf junk > ignored.txt
`
	if err := os.WriteFile(filepath.Join(bin, "java"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_JAVA_ARGS", argsLog)
	return argsLog
}

func runCmd(t *testing.T, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	code := run(ctx, args, &stderr)
	return code, stderr.String()
}

func readManifest(t *testing.T, dir string) depot.Manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, depot.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	var m depot.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPrepareToADirectoryForVelocity(t *testing.T) {
	out := filepath.Join(t.TempDir(), "tree")
	code, stderr := runCmd(t, "prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7",
		"--url", upstream.URL+"/velocity.jar", "--sha256", hexSHA("pretend this is velocity"), "--out", out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	jar, err := os.ReadFile(filepath.Join(out, "velocity.jar"))
	if err != nil || string(jar) != "pretend this is velocity" {
		t.Fatalf("velocity.jar = %q, %v", jar, err)
	}
	m := readManifest(t, out)
	if m.Key() != "velocity/3.4.0/7" || m.UpstreamSHA256 != hexSHA("pretend this is velocity") {
		t.Errorf("manifest = %+v", m)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "velocity.jar" {
		t.Errorf("manifest files = %+v, want velocity.jar only", m.Files)
	}
}

func TestPrepareAPaperclipServerPatchesAndWritesTheLaunchFiles(t *testing.T) {
	argsLog := fakeJava(t)
	out := filepath.Join(t.TempDir(), "tree")
	code, stderr := runCmd(t, "prepare", "--type", "paper", "--version", "1.21.4", "--build", "232",
		"--url", upstream.URL+"/paperclip.jar", "--out", out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	args, _ := os.ReadFile(argsLog)
	if !strings.Contains(string(args), "-Dpaperclip.patchonly=true") {
		t.Errorf("java ran with %q, want a patch-only run", args)
	}
	cp, err := os.ReadFile(filepath.Join(out, "launch.classpath"))
	want := "/opt/server/versions/1.21.4/server-1.21.4.jar:/opt/server/libraries/org/x/x.jar\n"
	if err != nil || string(cp) != want {
		t.Errorf("launch.classpath = %q, %v; want %q", cp, err, want)
	}
	var paths []string
	for _, f := range readManifest(t, out).Files {
		paths = append(paths, f.Path)
	}
	wantFiles := []string{"cache/mojang_1.21.4.jar", "launch.classpath", "launch.main", "libraries/org/x/x.jar", "versions/1.21.4/server-1.21.4.jar"}
	if !slices.Equal(paths, wantFiles) {
		t.Errorf("manifest lists %v, want %v", paths, wantFiles)
	}
}

func TestPrepareRefusesWhatItCannotServe(t *testing.T) {
	fakeJava(t)
	cases := map[string][]string{
		"a version before 1.21": {"--type", "paper", "--version", "1.20.4", "--build", "1", "--url", upstream.URL + "/paperclip.jar"},
		"an unknown type":       {"--type", "spigot", "--version", "1.21.4", "--build", "1", "--url", upstream.URL + "/paperclip.jar"},
		"a jar without bundler": {"--type", "paper", "--version", "1.21.4", "--build", "1", "--url", upstream.URL + "/plain.jar"},
		"a missing flag":        {"--type", "paper", "--version", "1.21.4", "--url", upstream.URL + "/paperclip.jar"},
	}
	for name, args := range cases {
		out := filepath.Join(t.TempDir(), "tree")
		code, stderr := runCmd(t, append(append([]string{"prepare"}, args...), "--out", out)...)
		if code != 2 {
			t.Errorf("%s: exit %d (%s), want 2", name, code, stderr)
		}
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		if last := lines[len(lines)-1]; !strings.Contains(last, "spawnery-software:") || strings.Contains(last, "downloading") {
			t.Errorf("%s: stderr ends in %q, want the one-line reason", name, last)
		}
	}
}

func TestPrepareRefusesPlainHTTPUpstreams(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "x") }))
	t.Cleanup(plain.Close)
	out := filepath.Join(t.TempDir(), "tree")
	code, stderr := runCmd(t, "prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7", "--url", plain.URL, "--out", out)
	if code != 1 || !strings.Contains(stderr, "https") {
		t.Errorf("exit %d, stderr %q; want 1 naming https", code, stderr)
	}
}

func TestPrepareAWrongPinnedDigestFails(t *testing.T) {
	out := filepath.Join(t.TempDir(), "tree")
	code, stderr := runCmd(t, "prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7",
		"--url", upstream.URL+"/velocity.jar", "--pin", hexSHA("something else"), "--out", out)
	if code != 1 || !strings.Contains(stderr, "pinned") {
		t.Errorf("exit %d, stderr %q; want 1 naming the pin", code, stderr)
	}
}

func TestPrepareNeedsExactlyOneDestination(t *testing.T) {
	base := []string{"prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7", "--url", upstream.URL + "/velocity.jar"}
	for name, extra := range map[string][]string{
		"none": nil,
		"both": {"--out", t.TempDir(), "--upload", "http://depot"},
	} {
		if code, stderr := runCmd(t, append(base, extra...)...); code != 2 {
			t.Errorf("%s: exit %d (%s), want 2", name, code, stderr)
		}
	}
}

func TestPrepareRefusesAnOutDirectoryThatHoldsFiles(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _ := runCmd(t, "prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7",
		"--url", upstream.URL+"/velocity.jar", "--out", out)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if _, err := os.Stat(filepath.Join(out, "keep")); err != nil {
		t.Error("the file in --out was removed")
	}
}

func TestPrepareUploadsToTheDepotWithTheMountedToken(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := tokenPath
	tokenPath = tokenFile
	t.Cleanup(func() { tokenPath = old })

	var gotAuth, gotPath string
	var files []string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		tr := tar.NewReader(r.Body)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			files = append(files, h.Name)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(hs.Close)

	code, stderr := runCmd(t, "prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7",
		"--url", upstream.URL+"/velocity.jar", "--upload", hs.URL)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if gotAuth != "Bearer secret-token" || gotPath != "/v1/builds/velocity/3.4.0/7" {
		t.Errorf("PUT %s with %q", gotPath, gotAuth)
	}
	if strings.Join(files, " ") != "manifest.json velocity.jar" && strings.Join(files, " ") != "velocity.jar manifest.json" {
		t.Errorf("uploaded %v", files)
	}
}

func TestPrepareAnExistingBuildIsNotAFailure(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tokenFile, []byte("t"), 0o600)
	old := tokenPath
	tokenPath = tokenFile
	t.Cleanup(func() { tokenPath = old })
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusConflict)
	}))
	t.Cleanup(hs.Close)
	code, stderr := runCmd(t, "prepare", "--type", "velocity", "--version", "3.4.0", "--build", "7",
		"--url", upstream.URL+"/velocity.jar", "--upload", hs.URL)
	if code != 0 {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

type fakeDepot struct {
	manifest depot.Manifest
	tree     map[string]string
	calls    atomic.Int32
	failing  int32
}

func newFakeDepot(t *testing.T, tree map[string]string, failing int32) (*fakeDepot, string) {
	t.Helper()
	d := &fakeDepot{tree: tree, failing: failing}
	d.manifest = depot.Manifest{Type: "velocity", Version: "3.4.0", Build: "7", UpstreamSHA256: hexSHA("up")}
	for p, body := range tree {
		d.manifest.Files = append(d.manifest.Files, depot.File{Path: p, SHA256: hexSHA(body), Size: int64(len(body))})
	}
	digest, err := d.manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") && d.calls.Add(1) <= d.failing {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifest.json"):
			_ = json.NewEncoder(w).Encode(d.manifest)
		case strings.HasSuffix(r.URL.Path, "/tree.tar"):
			tw := tar.NewWriter(w)
			for p, body := range d.tree {
				_ = tw.WriteHeader(&tar.Header{Name: p, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
				_, _ = io.WriteString(tw, body)
			}
			_ = tw.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hs.Close)
	t.Setenv("SPAWNERY_DEPOT", hs.URL)
	return d, digest
}

func fastRetries(t *testing.T) {
	t.Helper()
	old := retryStart
	retryStart = time.Millisecond
	t.Cleanup(func() { retryStart = old })
}

func TestFetchRetriesUntilTheDepotAnswers(t *testing.T) {
	fastRetries(t)
	d, digest := newFakeDepot(t, map[string]string{"velocity.jar": "jar", "launch/x": "x"}, 2)
	dest := filepath.Join(t.TempDir(), "server")
	code, stderr := runCmd(t, "fetch", "--key", "velocity/3.4.0/7", "--tree-digest", digest, "--dest", dest)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for p, body := range d.tree {
		got, err := os.ReadFile(filepath.Join(dest, p))
		if err != nil || string(got) != body {
			t.Errorf("%s = %q, %v", p, got, err)
		}
	}
	if n := strings.Count(stderr, "failed"); n != 2 {
		t.Errorf("stderr reports %d failed attempts, want 2:\n%s", n, stderr)
	}
	if !strings.Contains(stderr, "503") {
		t.Errorf("the log lacks the reason: %s", stderr)
	}
}

func TestFetchStopsOnADigestMismatch(t *testing.T) {
	fastRetries(t)
	d, _ := newFakeDepot(t, map[string]string{"velocity.jar": "jar"}, 0)
	code, stderr := runCmd(t, "fetch", "--key", "velocity/3.4.0/7", "--tree-digest", hexSHA("other"), "--dest", filepath.Join(t.TempDir(), "server"))
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if n := d.calls.Load(); n != 1 {
		t.Errorf("the depot saw %d manifest requests, want 1 (no retry)", n)
	}
	if stderr == "" {
		t.Error("nothing on stderr")
	}
}

func TestFetchStopsOnATamperedFile(t *testing.T) {
	fastRetries(t)
	d, digest := newFakeDepot(t, map[string]string{"velocity.jar": "jar"}, 0)
	d.tree["velocity.jar"] = "jaX"
	dest := filepath.Join(t.TempDir(), "server")
	code, _ := runCmd(t, "fetch", "--key", "velocity/3.4.0/7", "--tree-digest", digest, "--dest", dest)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if n := d.calls.Load(); n != 1 {
		t.Errorf("the depot saw %d manifest requests, want 1", n)
	}
	if des, _ := os.ReadDir(dest); len(des) != 0 {
		t.Errorf("dest holds %d entries after the refusal", len(des))
	}
}

func TestFetchGivesUpWhenItsContextEnds(t *testing.T) {
	t.Setenv("SPAWNERY_DEPOT", "http://127.0.0.1:1")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var stderr bytes.Buffer
	code := run(ctx, []string{"fetch", "--key", "velocity/3.4.0/7", "--tree-digest", hexSHA("d"), "--dest", t.TempDir()}, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
}

func TestFetchNeedsTheDepotAddress(t *testing.T) {
	t.Setenv("SPAWNERY_DEPOT", "")
	code, stderr := runCmd(t, "fetch", "--key", "velocity/3.4.0/7", "--tree-digest", hexSHA("d"), "--dest", t.TempDir())
	if code != 2 || !strings.Contains(stderr, "SPAWNERY_DEPOT") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestRetryDelayDoublesUpToThirtySeconds(t *testing.T) {
	d := time.Second
	var seen []time.Duration
	for range 8 {
		seen = append(seen, d)
		d = nextDelay(d)
	}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	for i, w := range want {
		if seen[i] != w*time.Second {
			t.Errorf("delay %d = %v, want %v", i, seen[i], w*time.Second)
		}
	}
}

func TestUnknownCommandIsAUsageError(t *testing.T) {
	for _, args := range [][]string{nil, {"launch"}, {"fetch", "--bogus"}} {
		if code, _ := runCmd(t, args...); code != 2 {
			t.Errorf("run(%v) = %d, want 2", args, code)
		}
	}
}
