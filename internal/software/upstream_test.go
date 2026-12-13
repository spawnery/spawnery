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
package software

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newFake(t *testing.T, routes map[string]string) *fake {
	t.Helper()
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.URL.RequestURI())
		f.mu.Unlock()
		if got := r.Header.Get("User-Agent"); got != "spawnery-operator" {
			t.Errorf("User-Agent = %q", got)
		}
		body, ok := routes[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(body, "STATUS ") {
			var code int
			if _, err := fmt.Sscanf(body, "STATUS %d", &code); err != nil {
				t.Errorf("fixture %q: %v", body, err)
			}
			http.Error(w, "boom", code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

func upstreamFor(f *fake) Upstream {
	return NewUpstream(Endpoints{Fill: f.URL + "/v3", Purpur: f.URL + "/v2", Canvas: f.URL + "/api/v2", HTTP: f.Client()})
}

func fillJSON(id int, channel string) string {
	return fmt.Sprintf(`{"id":%d,"channel":%q,"downloads":{"server:default":{"name":"paper-1.21.11-%d.jar","checksums":{"sha256":"%064d"},"size":1,"url":"https://fill-data.papermc.io/v1/objects/%d/paper-1.21.11-%d.jar"}}}`, id, channel, id, id, id, id)
}

func TestFillLatestPrefersStableThenBeta(t *testing.T) {
	const list = "/v3/projects/paper/versions/%s/builds"
	f := newFake(t, map[string]string{
		fmt.Sprintf(list, "1.21.11"): "[" + fillJSON(133, "BETA") + "," + fillJSON(131, "STABLE") + "," + fillJSON(130, "STABLE") + "," + fillJSON(134, "ALPHA") + "]",
		fmt.Sprintf(list, "26.3"):    "[" + fillJSON(120, "BETA") + "," + fillJSON(118, "BETA") + "]",
		fmt.Sprintf(list, "26.4"):    "[" + fillJSON(5, "ALPHA") + "]",
		fmt.Sprintf(list, "26.5"):    "[]",
	})
	up := upstreamFor(f)
	ctx := context.Background()

	rel, err := up.Lookup(ctx, Ref{Type: Paper, Version: "1.21.11", Build: Latest})
	if err != nil {
		t.Fatal(err)
	}
	want := Release{
		Ref:    Ref{Type: Paper, Version: "1.21.11", Build: "131"},
		URL:    "https://fill-data.papermc.io/v1/objects/131/paper-1.21.11-131.jar",
		SHA256: fmt.Sprintf("%064d", 131),
	}
	if rel != want {
		t.Fatalf("got %+v, want %+v", rel, want)
	}

	rel, err = up.Lookup(ctx, Ref{Type: Paper, Version: "26.3", Build: Latest})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Ref.Build != "120" {
		t.Fatalf("beta-only listing resolved to %q, want 120", rel.Ref.Build)
	}

	for _, v := range []string{"26.4", "26.5", "27.0"} {
		if _, err := up.Lookup(ctx, Ref{Type: Paper, Version: v, Build: Latest}); !errors.Is(err, ErrBuildNotFound) {
			t.Errorf("version %s: err = %v, want ErrBuildNotFound", v, err)
		}
	}
}

func TestFillNumberedBuild(t *testing.T) {
	f := newFake(t, map[string]string{
		"/v3/projects/paper/versions/1.21.11/builds/132": testdata(t, "fill-latest.json"),
		"/v3/projects/paper/versions/1.21.11/builds":     testdata(t, "fill-builds.json"),
	})
	up := upstreamFor(f)
	rel, err := up.Lookup(context.Background(), Ref{Type: Paper, Version: "1.21.11", Build: "132"})
	if err != nil {
		t.Fatal(err)
	}
	want := Release{
		Ref:    Ref{Type: Paper, Version: "1.21.11", Build: "132"},
		URL:    "https://fill-data.papermc.io/v1/objects/5ffef465eeeb5f2a3c23a24419d97c51afd7dbb4923ff42df9a3f58bba1ccfba/paper-1.21.11-132.jar",
		SHA256: "5ffef465eeeb5f2a3c23a24419d97c51afd7dbb4923ff42df9a3f58bba1ccfba",
	}
	if rel != want {
		t.Fatalf("got %+v, want %+v", rel, want)
	}

	rel, err = up.Lookup(context.Background(), Ref{Type: Paper, Version: "1.21.11", Build: Latest})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Ref.Build != "132" || rel.SHA256 != want.SHA256 {
		t.Fatalf("latest from the real listing: %+v", rel)
	}

	_, err = up.Lookup(context.Background(), Ref{Type: Paper, Version: "1.21.11", Build: "999"})
	if !errors.Is(err, ErrBuildNotFound) {
		t.Fatalf("build 999: err = %v, want ErrBuildNotFound", err)
	}
}

func TestPurpurLatestAndNumbered(t *testing.T) {
	failed := strings.Replace(testdata(t, "purpur-build.json"), `"SUCCESS"`, `"FAILURE"`, 1)
	f := newFake(t, map[string]string{
		"/v2/purpur/26.3":      testdata(t, "purpur-version.json"),
		"/v2/purpur/26.3/2661": testdata(t, "purpur-build.json"),
		"/v2/purpur/26.3/2662": failed,
	})
	up := upstreamFor(f)
	ctx := context.Background()

	rel, err := up.Lookup(ctx, Ref{Type: Purpur, Version: "26.3", Build: "2661"})
	if err != nil {
		t.Fatal(err)
	}
	want := Release{
		Ref: Ref{Type: Purpur, Version: "26.3", Build: "2661"},
		URL: f.URL + "/v2/purpur/26.3/2661/download",
		MD5: "555bf273fec88a7d0912c4de918b1f3f",
	}
	if rel != want {
		t.Fatalf("got %+v, want %+v", rel, want)
	}

	_, err = up.Lookup(ctx, Ref{Type: Purpur, Version: "26.3", Build: Latest})
	if !errors.Is(err, ErrBuildNotFound) {
		t.Fatalf("latest is 2662, which failed: err = %v, want ErrBuildNotFound", err)
	}
	if _, err := up.Lookup(ctx, Ref{Type: Purpur, Version: "26.3", Build: "2662"}); !errors.Is(err, ErrBuildNotFound) {
		t.Fatalf("numbered failed build: err = %v, want ErrBuildNotFound", err)
	}
	if _, err := up.Lookup(ctx, Ref{Type: Purpur, Version: "26.3", Build: "1"}); !errors.Is(err, ErrBuildNotFound) {
		t.Fatalf("unknown build: err = %v, want ErrBuildNotFound", err)
	}

	routes := map[string]string{
		"/v2/purpur/26.3":      strings.Replace(testdata(t, "purpur-version.json"), `"2662"`, `"2661"`, 1),
		"/v2/purpur/26.3/2661": testdata(t, "purpur-build.json"),
	}
	rel, err = upstreamFor(newFake(t, routes)).Lookup(ctx, Ref{Type: Purpur, Version: "26.3", Build: Latest})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Ref.Build != "2661" || rel.MD5 != want.MD5 || rel.SHA256 != "" {
		t.Fatalf("latest: %+v", rel)
	}
}

func TestCanvasLatestIsTheNewestSuccessfulStableNonExperimental(t *testing.T) {
	f := newFake(t, map[string]string{"/api/v2/builds?project=canvas": testdata(t, "canvas-builds.json")})
	up := upstreamFor(f)
	ctx := context.Background()

	rel, err := up.Lookup(ctx, Ref{Type: Canvas, Version: "26.3", Build: Latest})
	if err != nil {
		t.Fatal(err)
	}
	want := Release{
		Ref: Ref{Type: Canvas, Version: "26.3", Build: "1060"},
		URL: "https://jenkins.canvasmc.io/job/Canvas/1060/artifact/canvas-server/build/libs/canvas-build.1060.jar",
	}
	if rel != want {
		t.Fatalf("got %+v, want %+v", rel, want)
	}

	rel, err = up.Lookup(ctx, Ref{Type: Canvas, Version: "26.3", Build: "1058"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Ref.Build != "1058" || !strings.HasSuffix(rel.URL, "canvas-build.1058.jar") {
		t.Fatalf("numbered: %+v", rel)
	}

	for _, b := range []string{"1065", "1064", "1063", "1062", "1061", "1059", "9999"} {
		if _, err := up.Lookup(ctx, Ref{Type: Canvas, Version: "26.3", Build: b}); !errors.Is(err, ErrBuildNotFound) {
			t.Errorf("build %s: err = %v, want ErrBuildNotFound", b, err)
		}
	}
	if _, err := up.Lookup(ctx, Ref{Type: Canvas, Version: "1.21.10", Build: Latest}); !errors.Is(err, ErrBuildNotFound) {
		t.Errorf("version without builds: err = %v, want ErrBuildNotFound", err)
	}
}

func TestVelocityGoesThroughFill(t *testing.T) {
	f := newFake(t, map[string]string{
		"/v3/projects/velocity/versions/4.3.2-SNAPSHOT/builds": "[" + fillJSON(59, "STABLE") + "]",
		"/v3/projects/folia/versions/1.21.11/builds/7":         fillJSON(7, "STABLE"),
	})
	up := upstreamFor(f)
	ctx := context.Background()

	rel, err := up.Lookup(ctx, Ref{Type: Velocity, Version: "4.3.2-SNAPSHOT", Build: Latest})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Ref != (Ref{Type: Velocity, Version: "4.3.2-SNAPSHOT", Build: "59"}) || rel.URL == "" {
		t.Fatalf("velocity: %+v", rel)
	}
	rel, err = up.Lookup(ctx, Ref{Type: Folia, Version: "1.21.11", Build: "7"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Ref != (Ref{Type: Folia, Version: "1.21.11", Build: "7"}) {
		t.Fatalf("folia: %+v", rel)
	}
	for _, p := range f.paths() {
		if strings.Contains(p, "/projects/paper/") {
			t.Errorf("asked for paper: %s", p)
		}
	}
}

func TestAnUnreachableUpstreamIsNotBuildNotFound(t *testing.T) {
	f := newFake(t, nil)
	up := upstreamFor(f)
	f.Close()
	for _, ref := range []Ref{
		{Type: Paper, Version: "1.21.11", Build: Latest},
		{Type: Paper, Version: "1.21.11", Build: "132"},
		{Type: Purpur, Version: "26.3", Build: Latest},
		{Type: Canvas, Version: "26.3", Build: Latest},
	} {
		_, err := up.Lookup(context.Background(), ref)
		if err == nil || errors.Is(err, ErrBuildNotFound) {
			t.Errorf("%v: err = %v, want a non-ErrBuildNotFound error", ref, err)
		}
	}
}

func TestAServerErrorIsNotBuildNotFound(t *testing.T) {
	f := newFake(t, map[string]string{
		"/v3/projects/paper/versions/1.21.11/builds":     "STATUS 503",
		"/v3/projects/paper/versions/1.21.11/builds/132": "STATUS 500",
		"/v2/purpur/26.3":               "STATUS 502",
		"/api/v2/builds?project=canvas": "STATUS 500",
	})
	up := upstreamFor(f)
	for _, ref := range []Ref{
		{Type: Paper, Version: "1.21.11", Build: Latest},
		{Type: Paper, Version: "1.21.11", Build: "132"},
		{Type: Purpur, Version: "26.3", Build: Latest},
		{Type: Canvas, Version: "26.3", Build: Latest},
	} {
		_, err := up.Lookup(context.Background(), ref)
		if err == nil || errors.Is(err, ErrBuildNotFound) {
			t.Errorf("%v: err = %v, want a non-ErrBuildNotFound error", ref, err)
		}
	}
}

func TestLookupRefusesWhatIsNotAConcreteRef(t *testing.T) {
	f := newFake(t, nil)
	up := upstreamFor(f)
	for _, ref := range []Ref{
		{Type: Paper, Version: Latest, Build: Latest},
		{Type: Paper, Version: "", Build: Latest},
		{Type: Paper, Version: "1.21.11", Build: "x1"},
		{Type: Paper, Version: "../1.21", Build: "1"},
		{Type: "spigot", Version: "1.21.11", Build: "1"},
	} {
		if _, err := up.Lookup(context.Background(), ref); err == nil || errors.Is(err, ErrBuildNotFound) {
			t.Errorf("%v: err = %v", ref, err)
		}
	}
	if len(f.paths()) != 0 {
		t.Errorf("asked upstream anyway: %v", f.paths())
	}
}

func TestLookupHonoursItsContext(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	t.Cleanup(func() { close(block); srv.Close() })
	up := NewUpstream(Endpoints{Fill: srv.URL, Purpur: srv.URL, Canvas: srv.URL, HTTP: srv.Client()})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := up.Lookup(ctx, Ref{Type: Paper, Version: "1.21.11", Build: Latest}); err == nil || errors.Is(err, ErrBuildNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestDefaultEndpoints(t *testing.T) {
	e := DefaultEndpoints()
	if e.Fill != "https://fill.papermc.io/v3" || e.Purpur != "https://api.purpurmc.org/v2" || e.Canvas != "https://canvasmc.io/api/v2" {
		t.Fatalf("%+v", e)
	}
	if e.HTTP == nil || e.HTTP.Timeout != 30*time.Second {
		t.Fatalf("HTTP = %+v", e.HTTP)
	}
}
