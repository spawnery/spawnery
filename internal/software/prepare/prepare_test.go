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
package prepare

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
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
	"github.com/spawnery/spawnery/internal/software"
)

const body = "pretend this is a jar"

func hexSHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func hexMD5(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func serve(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	allowPlainHTTP = true
	t.Cleanup(func() { allowPlainHTTP = false })
	return srv.URL + "/jar"
}

func TestDownloadChecksEveryDigestItHas(t *testing.T) {
	url := serve(t)
	other := hexSHA("another jar")
	cases := []struct {
		name    string
		rel     software.Release
		pin     string
		wantErr string
	}{
		{"Fill digest matches", software.Release{URL: url, SHA256: hexSHA(body)}, "", ""},
		{"Fill digest differs", software.Release{URL: url, SHA256: other}, "", "SHA-256"},
		{"Purpur MD5 matches", software.Release{URL: url, MD5: hexMD5(body)}, "", ""},
		{"Purpur MD5 differs", software.Release{URL: url, MD5: hexMD5("another jar")}, "", "MD5"},
		{"pin matches", software.Release{URL: url}, hexSHA(body), ""},
		{"pin differs", software.Release{URL: url}, other, "pinned"},
		{"pin differs from a matching upstream digest", software.Release{URL: url, SHA256: hexSHA(body)}, other, "pinned"},
		{"Canvas has neither digest nor pin", software.Release{URL: url}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "server.jar")
			got, err := Download(t.Context(), tc.rel, tc.pin, dest)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got != hexSHA(body) {
					t.Errorf("sha256 = %s, want %s", got, hexSHA(body))
				}
				b, err := os.ReadFile(dest)
				if err != nil || string(b) != body {
					t.Errorf("dest holds %q, %v", b, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
			}
			if _, statErr := os.Stat(dest); statErr == nil {
				t.Error("a jar that failed its check was left at dest")
			}
		})
	}
}

func TestDownloadRefusesAnUnsafeSource(t *testing.T) {
	url := serve(t)
	allowPlainHTTP = false
	dest := filepath.Join(t.TempDir(), "server.jar")

	if _, err := Download(t.Context(), software.Release{URL: url}, "", dest); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("a plain http URL: err = %v, want a refusal naming https", err)
	}

	allowPlainHTTP = true
	for name, tc := range map[string]struct {
		rel software.Release
		pin string
	}{
		"upper-case digest":   {software.Release{URL: url, SHA256: strings.ToUpper(hexSHA(body))}, ""},
		"short digest":        {software.Release{URL: url, SHA256: "abcd"}, ""},
		"non-hex pin":         {software.Release{URL: url}, strings.Repeat("g", 64)},
		"upper-case pin":      {software.Release{URL: url}, strings.ToUpper(hexSHA(body))},
		"digest with newline": {software.Release{URL: url, SHA256: hexSHA(body) + "\n"}, ""},
	} {
		if _, err := Download(t.Context(), tc.rel, tc.pin, dest); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Errorf("%s: err = %v, want a refusal naming SHA-256", name, err)
		}
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("dest was written by a refused download")
	}
}

func TestDownloadFailsOnAnHTTPError(t *testing.T) {
	url := serve(t)
	dest := filepath.Join(t.TempDir(), "server.jar")
	_, err := Download(t.Context(), software.Release{URL: strings.TrimSuffix(url, "/jar") + "/missing"}, "", dest)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want one naming 404", err)
	}
}

func TestDownloadStopsAfterTenRedirects(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	allowPlainHTTP = true
	t.Cleanup(func() { allowPlainHTTP = false })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	_, err := Download(ctx, software.Release{URL: srv.URL + "/jar"}, "", filepath.Join(t.TempDir(), "server.jar"))
	if err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Errorf("err = %v, want one naming the 10 redirects", err)
	}
	if n := hits.Load(); n != 10 {
		t.Errorf("upstream was asked %d times, want 10, as net/http's own limit does", n)
	}
}

func fakeJava(t *testing.T, exit int) (java, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	java = filepath.Join(dir, "java")
	script := fmt.Sprintf("#!/bin/sh\npwd > %s\nprintf '%%s\\n' \"$@\" >> %s\nexit %d\n", log, log, exit)
	if err := os.WriteFile(java, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return java, log
}

func TestPatchRunsPaperclipPatchOnlyInTheWorkDir(t *testing.T) {
	clearProxyEnv(t)
	java, log := fakeJava(t, 0)
	work := t.TempDir()
	jar := filepath.Join(t.TempDir(), "server.jar")

	if err := Patch(t.Context(), java, jar, work); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	wd, _ := filepath.EvalSymlinks(work)
	want := wd + "\n-Dpaperclip.patchonly=true\n-DbundlerRepoDir=.\n-jar\n" + jar + "\n"
	if string(got) != want {
		t.Errorf("java saw\n%s\nwant\n%s", got, want)
	}
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		t.Setenv(name, "")
		t.Setenv(strings.ToLower(name), "")
	}
}

func TestPatchHandsTheProxyToJava(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxy.corp.example:3128")
	t.Setenv("HTTP_PROXY", "http://proxy.corp.example:3128")
	t.Setenv("NO_PROXY", "localhost, .svc,.cluster.local,10.0.0.0/8,")
	java, log := fakeJava(t, 0)
	work := t.TempDir()
	jar := filepath.Join(t.TempDir(), "server.jar")

	if err := Patch(t.Context(), java, jar, work); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	wd, _ := filepath.EvalSymlinks(work)
	want := wd + "\n" +
		"-Dhttps.proxyHost=proxy.corp.example\n-Dhttps.proxyPort=3128\n" +
		"-Dhttp.proxyHost=proxy.corp.example\n-Dhttp.proxyPort=3128\n" +
		"-Dhttp.nonProxyHosts=localhost|*.svc|*.cluster.local|10.0.0.0/8\n" +
		"-Dpaperclip.patchonly=true\n-DbundlerRepoDir=.\n-jar\n" + jar + "\n"
	if string(got) != want {
		t.Errorf("java saw\n%s\nwant\n%s", got, want)
	}
}

func TestJavaProxyFlags(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"nothing set": {nil, nil},
		"no_proxy alone": {
			map[string]string{"NO_PROXY": "localhost"}, nil,
		},
		"no port, http": {
			map[string]string{"HTTPS_PROXY": "http://proxy"},
			[]string{"-Dhttps.proxyHost=proxy", "-Dhttps.proxyPort=80"},
		},
		"no port, https": {
			map[string]string{"HTTPS_PROXY": "https://proxy"},
			[]string{"-Dhttps.proxyHost=proxy", "-Dhttps.proxyPort=443"},
		},
		"no scheme": {
			map[string]string{"HTTPS_PROXY": "proxy:8080"},
			[]string{"-Dhttps.proxyHost=proxy", "-Dhttps.proxyPort=8080"},
		},
		"credentials are not a host": {
			map[string]string{"HTTPS_PROXY": "http://user:secret@proxy:3128"},
			[]string{"-Dhttps.proxyHost=proxy", "-Dhttps.proxyPort=3128"},
		},
		"lower case": {
			map[string]string{"http_proxy": "http://proxy:3128", "no_proxy": ".svc"},
			[]string{"-Dhttp.proxyHost=proxy", "-Dhttp.proxyPort=3128", "-Dhttp.nonProxyHosts=*.svc"},
		},
	} {
		got := javaProxyFlags(func(k string) string { return tc.env[k] })
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: flags = %q, want %q", name, got, tc.want)
		}
	}
}

func TestPatchReportsAFailingJava(t *testing.T) {
	java, _ := fakeJava(t, 3)
	err := Patch(t.Context(), java, filepath.Join(t.TempDir(), "server.jar"), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "server.jar") {
		t.Fatalf("err = %v, want one naming the jar", err)
	}
}

func rel(typ software.Type) software.Release {
	return software.Release{Ref: software.Ref{Type: typ, Version: "26.3", Build: "42"}}
}

func paperclipTree(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	for _, f := range []string{
		"versions/paper-26.3.jar", "libraries/com/example/a.jar", "libraries/b.jar",
		"cache/mojang_26.3.jar", "launch.classpath", "launch.main",
		"paper.jar", "logs/latest.log", "libraries.txt",
	} {
		touch(t, work, f)
	}
	return work
}

func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			r, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(r))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func tarTree(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range listFiles(t, dir) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(b))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAssembleKeepsOnlyThePaperclipTreeAndTheDepotAcceptsIt(t *testing.T) {
	work := paperclipTree(t)
	r := rel(software.Paper)

	m, err := Assemble(r, hexSHA(body), work)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"cache/mojang_26.3.jar", "launch.classpath", "launch.main", "libraries/b.jar",
		"libraries/com/example/a.jar", "manifest.json", "versions/paper-26.3.jar",
	}
	if got := listFiles(t, work); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tree = %v, want %v", got, want)
	}
	if m.Type != "paper" || m.Version != "26.3" || m.Build != "42" || m.UpstreamSHA256 != hexSHA(body) {
		t.Errorf("manifest header = %+v", m)
	}
	for i, f := range m.Files {
		if i > 0 && m.Files[i-1].Path >= f.Path {
			t.Errorf("files not sorted at %s", f.Path)
		}
		if f.Path == "libraries/b.jar" && (f.Size != int64(len("libraries/b.jar")) || f.SHA256 != hexSHA("libraries/b.jar")) {
			t.Errorf("libraries/b.jar = %+v", f)
		}
	}
	if len(m.Files) != len(want)-1 {
		t.Errorf("%d files listed, want %d (manifest.json is not one)", len(m.Files), len(want)-1)
	}
	raw, err := os.ReadFile(filepath.Join(work, depot.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk depot.Manifest
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	a, _ := onDisk.Digest()
	b, _ := m.Digest()
	if a != b {
		t.Error("manifest.json differs from the returned manifest")
	}

	store := &depot.Store{Root: t.TempDir()}
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(r.Ref.Key(), bytes.NewReader(tarTree(t, work))); err != nil {
		t.Fatalf("the depot refused the tree: %v", err)
	}
}

func TestAssembleIsRepeatable(t *testing.T) {
	work := paperclipTree(t)
	m1, err := Assemble(rel(software.Paper), hexSHA(body), work)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := Assemble(rel(software.Paper), hexSHA(body), work)
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := m1.Digest()
	d2, _ := m2.Digest()
	if d1 != d2 || len(m1.Files) != len(m2.Files) {
		t.Error("a second Assemble over the same tree lists different files")
	}
}

func TestAssembleVelocityListsTheJar(t *testing.T) {
	work := t.TempDir()
	touch(t, work, "velocity.jar")

	m, err := Assemble(rel(software.Velocity), hexSHA(body), work)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "velocity.jar" {
		t.Errorf("files = %+v", m.Files)
	}
	if got := listFiles(t, work); strings.Join(got, ",") != "manifest.json,velocity.jar" {
		t.Errorf("tree = %v", got)
	}
}

func TestAssembleRefusesASymlink(t *testing.T) {
	work := paperclipTree(t)
	if err := os.Symlink("/etc/passwd", filepath.Join(work, "libraries", "link.jar")); err != nil {
		t.Fatal(err)
	}
	if _, err := Assemble(rel(software.Paper), hexSHA(body), work); err == nil || !strings.Contains(err.Error(), "link.jar") {
		t.Fatalf("err = %v, want one naming link.jar", err)
	}
}

func TestAssembleRefusesAnUnresolvedRef(t *testing.T) {
	r := software.Release{Ref: software.Ref{Type: software.Paper, Version: "26.3"}}
	if _, err := Assemble(r, hexSHA(body), t.TempDir()); err == nil {
		t.Fatal("a ref without a build was accepted")
	}
}
