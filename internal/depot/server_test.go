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
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

const testNamespace = "spawnery-system"

type token struct {
	username  string
	audiences []string
	podName   string
	podUID    string
}

type fakeReviewer struct {
	tokens map[string]token
	fail   bool
}

func (f *fakeReviewer) Create(_ context.Context, tr *authnv1.TokenReview, _ metav1.CreateOptions) (*authnv1.TokenReview, error) {
	if f.fail {
		return nil, errors.New("connection refused")
	}
	tok, ok := f.tokens[tr.Spec.Token]
	if !ok {
		return &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{Error: "invalid bearer token"}}, nil
	}
	user := authnv1.UserInfo{Username: tok.username, Extra: map[string]authnv1.ExtraValue{}}
	if tok.podName != "" {
		user.Extra["authentication.kubernetes.io/pod-name"] = authnv1.ExtraValue{tok.podName}
	}
	if tok.podUID != "" {
		user.Extra["authentication.kubernetes.io/pod-uid"] = authnv1.ExtraValue{tok.podUID}
	}
	return &authnv1.TokenReview{Status: authnv1.TokenReviewStatus{
		Authenticated: true, User: user, Audiences: tok.audiences,
	}}, nil
}

type fakePods struct {
	pods map[string]*corev1.Pod
	fail bool
}

func (f *fakePods) Pod(_ context.Context, namespace, name string) (*corev1.Pod, error) {
	if f.fail {
		return nil, errors.New("connection refused")
	}
	pod, ok := f.pods[name]
	if !ok || namespace != pod.Namespace {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, name)
	}
	return pod, nil
}

func preparePod(name, uid, key string, labelled bool) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: testNamespace, UID: types.UID(uid),
		Annotations: map[string]string{SoftwareKeyAnnotation: key},
	}}
	if labelled {
		pod.Labels = map[string]string{ComponentLabel: PrepareComponent}
	}
	return pod
}

const otherKey = "paper/1.21.4/999"

var testPods = map[string]*corev1.Pod{
	"prepare-pod":    preparePod("prepare-pod", "uid-prepare", testKey, true),
	"other-key-pod":  preparePod("other-key-pod", "uid-other", otherKey, true),
	"unlabelled-pod": preparePod("unlabelled-pod", "uid-unlabelled", testKey, false),
}

func sa(name string) string { return "system:serviceaccount:" + testNamespace + ":" + name }

var (
	prepareSA = sa(PrepareServiceAccount)
	depotAud  = []string{TokenAudience}
)

var testTokens = map[string]token{
	"prepare":             {prepareSA, depotAud, "prepare-pod", "uid-prepare"},
	"prepare-unbound":     {prepareSA, depotAud, "", ""},
	"prepare-no-podname":  {prepareSA, depotAud, "", "uid-prepare"},
	"prepare-no-poduid":   {prepareSA, depotAud, "prepare-pod", ""},
	"prepare-elsewhere":   {"system:serviceaccount:other:" + PrepareServiceAccount, depotAud, "prepare-pod", "uid-prepare"},
	"prepare-agent-aud":   {prepareSA, []string{"spawnery-operator"}, "prepare-pod", "uid-prepare"},
	"prepare-other-key":   {prepareSA, depotAud, "other-key-pod", "uid-other"},
	"prepare-stale-uid":   {prepareSA, depotAud, "prepare-pod", "uid-of-an-earlier-pod"},
	"prepare-gone":        {prepareSA, depotAud, "gone-pod", "uid-gone"},
	"prepare-unlabelled":  {prepareSA, depotAud, "unlabelled-pod", "uid-unlabelled"},
	"operator":            {sa(OperatorServiceAccount), depotAud, "operator-pod", "uid-operator"},
	"operator-unbound":    {sa(OperatorServiceAccount), depotAud, "", ""},
	"operator-no-podname": {sa(OperatorServiceAccount), depotAud, "", "uid-operator"},
	"server":              {sa("spawnery-server"), depotAud, "prepare-pod", "uid-prepare"},
	"user":                {"alice", depotAud, "", ""},
}

func newServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s, _ := newStore(t)
	srv := &Server{
		Store:     s,
		Reviews:   &fakeReviewer{tokens: testTokens},
		Pods:      &fakePods{pods: testPods},
		Namespace: testNamespace,
		Audience:  TokenAudience,
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return srv, hs
}

func do(t *testing.T, method, url, tok string, body []byte) int {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestWritesNeedThePrepareAccount(t *testing.T) {
	_, hs := newServer(t)
	put := func(key, tok string) int {
		return do(t, http.MethodPut, hs.URL+"/v1/builds/"+key, tok, buildTar(t, key, sampleFiles))
	}
	retain := func(tok string) int {
		return do(t, http.MethodPost, hs.URL+"/v1/retain", tok, []byte(`{"keys":["`+testKey+`"]}`))
	}

	if got := put(testKey, ""); got != http.StatusUnauthorized {
		t.Errorf("PUT without a token = %d, want 401", got)
	}
	if got := put(testKey, "garbage"); got != http.StatusUnauthorized {
		t.Errorf("PUT with an invalid token = %d, want 401", got)
	}
	if got := put(testKey, "prepare-agent-aud"); got != http.StatusUnauthorized {
		t.Errorf("PUT with a token for another audience = %d, want 401", got)
	}
	for _, tok := range []string{
		"prepare-unbound", "prepare-no-podname", "prepare-no-poduid", "prepare-elsewhere", "operator", "server", "user",
	} {
		if got := put(testKey, tok); got != http.StatusForbidden {
			t.Errorf("PUT as %s = %d, want 403", tok, got)
		}
	}
	if got := put(testKey, "prepare"); got != http.StatusCreated {
		t.Fatalf("PUT as the prepare account = %d, want 201", got)
	}
	if got := put(testKey, "prepare"); got != http.StatusConflict {
		t.Errorf("a second PUT of the same build = %d, want 409", got)
	}
	if got := put("paper/1.21.4/.x", "prepare"); got != http.StatusBadRequest {
		t.Errorf("PUT of an invalid key = %d, want 400", got)
	}

	if got := retain(""); got != http.StatusUnauthorized {
		t.Errorf("retain without a token = %d, want 401", got)
	}
	for _, tok := range []string{"prepare", "operator-unbound", "operator-no-podname", "server"} {
		if got := retain(tok); got != http.StatusForbidden {
			t.Errorf("retain as %s = %d, want 403", tok, got)
		}
	}
	if got := retain("operator"); got != http.StatusNoContent {
		t.Errorf("retain as the operator = %d, want 204", got)
	}
	if got := do(t, http.MethodPost, hs.URL+"/v1/retain", "operator", []byte(`{"keys":["../x/y"]}`)); got != http.StatusBadRequest {
		t.Errorf("retain of an invalid key = %d, want 400", got)
	}

	for _, p := range []string{"/manifest.json", "/tree.tar"} {
		if got := do(t, http.MethodGet, hs.URL+"/v1/builds/"+testKey+p, "", nil); got != http.StatusOK {
			t.Errorf("GET %s without a token = %d, want 200", p, got)
		}
		if got := do(t, http.MethodGet, hs.URL+"/v1/builds/paper/1.21.4/998"+p, "", nil); got != http.StatusNotFound {
			t.Errorf("GET %s of a missing build = %d, want 404", p, got)
		}
		if got := do(t, http.MethodGet, hs.URL+"/v1/builds/paper/1.21.4/-x"+p, "", nil); got != http.StatusBadRequest {
			t.Errorf("GET %s of an invalid key = %d, want 400", p, got)
		}
	}
}

func TestWritesAreBoundToTheirBuild(t *testing.T) {
	_, hs := newServer(t)
	put := func(key, tok string) int {
		return do(t, http.MethodPut, hs.URL+"/v1/builds/"+key, tok, buildTar(t, key, sampleFiles))
	}
	cases := []struct {
		why, tok string
	}{
		{"a pod made for another build", "prepare-other-key"},
		{"a token whose pod uid is not the pod's", "prepare-stale-uid"},
		{"a pod that does not exist", "prepare-gone"},
		{"a pod without the prepare component label", "prepare-unlabelled"},
	}
	for _, c := range cases {
		if got := put(testKey, c.tok); got != http.StatusForbidden {
			t.Errorf("PUT of %s from %s = %d, want 403", testKey, c.why, got)
		}
	}
	if got := put(otherKey, "prepare-other-key"); got != http.StatusCreated {
		t.Errorf("PUT of %s from the pod made for it = %d, want 201", otherKey, got)
	}
	if got := put(testKey, "prepare"); got != http.StatusCreated {
		t.Errorf("PUT of %s from the pod made for it = %d, want 201", testKey, got)
	}
}

func TestAnUnreachableAPIServerIsUnavailable(t *testing.T) {
	srv, hs := newServer(t)
	put := func() int {
		return do(t, http.MethodPut, hs.URL+"/v1/builds/"+testKey, "prepare", buildTar(t, testKey, sampleFiles))
	}
	srv.Reviews = &fakeReviewer{fail: true}
	if got := put(); got != http.StatusServiceUnavailable {
		t.Errorf("PUT while TokenReview fails = %d, want 503", got)
	}
	srv.Reviews = &fakeReviewer{tokens: testTokens}
	srv.Pods = &fakePods{fail: true}
	if got := put(); got != http.StatusServiceUnavailable {
		t.Errorf("PUT while the pod lookup fails = %d, want 503", got)
	}
}

func TestAnUploadOverTheByteCapIsRefused(t *testing.T) {
	srv, hs := newServer(t)
	body := buildTar(t, testKey, map[string]string{"big.jar": strings.Repeat("x", 64<<10)})
	srv.MaxUploadBytes = int64(len(body)) - 1
	if got := do(t, http.MethodPut, hs.URL+"/v1/builds/"+testKey, "prepare", body); got != http.StatusRequestEntityTooLarge {
		t.Errorf("PUT one byte over the cap = %d, want 413", got)
	}
	assertNothingVisible(t, srv.Store, testKey)
	srv.MaxUploadBytes = int64(len(body))
	if got := do(t, http.MethodPut, hs.URL+"/v1/builds/"+testKey, "prepare", body); got != http.StatusCreated {
		t.Errorf("PUT at the cap = %d, want 201", got)
	}
}

func testClient(hs *httptest.Server, tok string) *Client {
	return &Client{Base: hs.URL, HTTP: hs.Client(), Token: func() (string, error) { return tok, nil }}
}

func writeDir(t *testing.T, key string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := manifestEntry(manifestOf(key, files))
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(m.body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func listTree(t *testing.T, dir string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	sort.Strings(got)
	return got
}

func uploaded(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	_, hs := newServer(t)
	ctx := context.Background()
	if err := testClient(hs, "prepare").Upload(ctx, testKey, writeDir(t, testKey, sampleFiles)); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	m, ok, err := testClient(hs, "").Manifest(ctx, testKey)
	if err != nil || !ok {
		t.Fatalf("Manifest: found %v, err %v", ok, err)
	}
	d, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return hs, d
}

func TestUploadThenFetchGivesBackTheTree(t *testing.T) {
	hs, digest := uploaded(t)
	dest := filepath.Join(t.TempDir(), "server")
	if err := os.MkdirAll(filepath.Join(dest, "left", "over"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "left", "over", "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := testClient(hs, "").Fetch(context.Background(), testKey, digest, dest); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	var want []string
	for p := range sampleFiles {
		want = append(want, p)
	}
	sort.Strings(want)
	if got := listTree(t, dest); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("dest holds %v, want %v", got, want)
	}
	for p, body := range sampleFiles {
		b, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(p)))
		if err != nil || string(b) != body {
			t.Errorf("%s = %q (err %v), want %q", p, b, err, body)
		}
	}
	if _, ok, _ := testClient(hs, "").Manifest(context.Background(), "paper/1.21.4/999"); ok {
		t.Error("Manifest found a build that was never uploaded")
	}
}

func TestUploadRefusesADirWithoutAManifest(t *testing.T) {
	_, hs := newServer(t)
	dir := writeDir(t, testKey, sampleFiles)
	if err := os.Remove(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if err := testClient(hs, "prepare").Upload(context.Background(), testKey, dir); err == nil {
		t.Error("Upload accepted a directory without manifest.json")
	}
}

func TestFetchRefusesAnotherTreeDigest(t *testing.T) {
	hs, digest := uploaded(t)
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, "sentinel"), []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := sum("another tree")
	if other == digest {
		t.Fatal("test digest collides with the real one")
	}
	if err := testClient(hs, "").Fetch(context.Background(), testKey, other, dest); err == nil {
		t.Fatal("Fetch accepted a manifest whose digest is not the one asked for")
	}
	if got := listTree(t, dest); len(got) != 1 || got[0] != "sentinel" {
		t.Errorf("dest holds %v after the refused Fetch, want only the sentinel", got)
	}
}

// tamperedClient fetches through a proxy that hands tree.tar to change.
func tamperedClient(t *testing.T, hs *httptest.Server, change func([]byte) []byte) *Client {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := hs.Client().Get(hs.URL + r.URL.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(resp.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		b := buf.Bytes()
		if strings.HasSuffix(r.URL.Path, "/tree.tar") {
			b = change(b)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(b)
	}))
	t.Cleanup(proxy.Close)
	return &Client{Base: proxy.URL, HTTP: proxy.Client()}
}

func sampleEntries() []entry {
	var es []entry
	for p, body := range sampleFiles {
		es = append(es, entry{name: p, body: body})
	}
	return es
}

func assertEmpty(t *testing.T, dest string) {
	t.Helper()
	des, err := os.ReadDir(dest)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, de := range des {
		t.Errorf("dest holds %s after the refused Fetch", de.Name())
	}
}

func TestFetchRefusesAFileThatChangedInTransit(t *testing.T) {
	hs, digest := uploaded(t)
	c := tamperedClient(t, hs, func(b []byte) []byte {
		return bytes.Replace(b, []byte("patched server"), []byte("patched_server"), 1)
	})
	dest := filepath.Join(t.TempDir(), "server")
	if err := c.Fetch(context.Background(), testKey, digest, dest); err == nil {
		t.Fatal("Fetch accepted a tree.tar whose file changed in transit")
	}
	assertEmpty(t, dest)
}

func TestFetchRefusesAnEntryTheManifestDoesNotList(t *testing.T) {
	hs, digest := uploaded(t)
	c := tamperedClient(t, hs, func([]byte) []byte {
		b, _ := tarOf(t, append(sampleEntries(), entry{name: "plugins/evil.jar", body: "evil"})...)
		return b
	})
	dest := filepath.Join(t.TempDir(), "server")
	err := c.Fetch(context.Background(), testKey, digest, dest)
	if err == nil || !strings.Contains(err.Error(), "plugins/evil.jar") {
		t.Fatalf("Fetch err = %v, want a refusal naming plugins/evil.jar", err)
	}
	assertEmpty(t, dest)
}

func TestFetchRefusesAnEntryThatLeavesDest(t *testing.T) {
	hs, digest := uploaded(t)
	c := tamperedClient(t, hs, func([]byte) []byte {
		b, _ := tarOf(t, append([]entry{{name: "../../escaped", body: "x"}}, sampleEntries()...)...)
		return b
	})
	dest := filepath.Join(t.TempDir(), "server")
	err := c.Fetch(context.Background(), testKey, digest, dest)
	if err == nil || !strings.Contains(err.Error(), "leaves the build") {
		t.Fatalf("Fetch err = %v, want a refusal of the path", err)
	}
	assertEmpty(t, dest)
	if _, err := os.Lstat(filepath.Join(filepath.Dir(dest), "escaped")); err == nil {
		t.Error("an entry was written outside dest")
	}
}

func TestFetchTellsAVerificationFailureFromAnUnreachableDepot(t *testing.T) {
	hs, digest := uploaded(t)
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "server")

	verification := map[string]*Client{
		"another tree digest": testClient(hs, ""),
		"a changed file": tamperedClient(t, hs, func(b []byte) []byte {
			return bytes.Replace(b, []byte("patched server"), []byte("patched_server"), 1)
		}),
		"an unlisted entry": tamperedClient(t, hs, func([]byte) []byte {
			b, _ := tarOf(t, append(sampleEntries(), entry{name: "plugins/evil.jar", body: "evil"})...)
			return b
		}),
	}
	for name, c := range verification {
		d := digest
		if name == "another tree digest" {
			d = sum("another tree")
		}
		if err := c.Fetch(ctx, testKey, d, dest); !errors.Is(err, ErrVerification) {
			t.Errorf("%s: Fetch err = %v, want ErrVerification", name, err)
		}
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	unreachable := map[string]*Client{
		"a 503":            testClient(down, ""),
		"an unknown build": testClient(hs, ""),
		"a closed port":    {Base: "http://127.0.0.1:1"},
	}
	for name, c := range unreachable {
		key := testKey
		if name == "an unknown build" {
			key = "paper/1.21.4/999"
		}
		err := c.Fetch(ctx, key, digest, dest)
		if err == nil || errors.Is(err, ErrVerification) {
			t.Errorf("%s: Fetch err = %v, want a failure that is not ErrVerification", name, err)
		}
	}
}

func TestFetchTreatsATruncatedTreeAsATransportFailure(t *testing.T) {
	hs, digest := uploaded(t)
	c := tamperedClient(t, hs, func(b []byte) []byte { return b[:len(b)*2/3] })
	dest := filepath.Join(t.TempDir(), "server")
	err := c.Fetch(context.Background(), testKey, digest, dest)
	if err == nil || errors.Is(err, ErrVerification) {
		t.Fatalf("Fetch err = %v, want a failure that is not ErrVerification", err)
	}
	assertEmpty(t, dest)
}
