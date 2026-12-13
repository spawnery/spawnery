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
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/spawnery/spawnery/internal/depot"
)

type fakeReviewer struct{}

func (fakeReviewer) Create(context.Context, *authnv1.TokenReview, metav1.CreateOptions) (*authnv1.TokenReview, error) {
	return &authnv1.TokenReview{}, nil
}

type noPods struct{}

func (noPods) Pod(context.Context, string, string) (*corev1.Pod, error) { return nil, nil }

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestFlagsBuildAWorkingServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := make(chan net.Addr, 1)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() {
		done <- run(ctx, []string{"--root", t.TempDir(), "--listen", "127.0.0.1:0"}, deps{
			getenv:    env(map[string]string{"POD_NAMESPACE": "ops"}),
			reviews:   fakeReviewer{},
			pods:      noPods{},
			listening: func(a net.Addr) { addr <- a },
		}, &stderr)
	}()
	var a net.Addr
	select {
	case a = <-addr:
	case code := <-done:
		t.Fatalf("run returned %d before listening: %s", code, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the depot never started listening")
	}
	resp, err := http.Get("http://" + a.String() + "/v1/builds/paper/26.3/271/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	resp, err = http.Post("http://"+a.String()+"/v1/retain", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an unauthenticated retain got %d, want 401", resp.StatusCode)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("code = %d, want 0; stderr = %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the depot did not stop on cancel")
	}
}

func TestTheNamespaceIsRequired(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), []string{"--root", t.TempDir()}, deps{getenv: env(nil), reviews: fakeReviewer{}, pods: noPods{}}, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "--namespace") {
		t.Fatalf("code = %d, stderr = %q; want 2 naming --namespace", code, stderr.String())
	}
}

func TestNonPositiveIntervalsAreRefused(t *testing.T) {
	for _, flag := range []string{"--gc-interval=0s", "--gc-grace=-1h"} {
		var stderr bytes.Buffer
		code := run(context.Background(), []string{"--root", t.TempDir(), flag}, deps{getenv: env(map[string]string{"POD_NAMESPACE": "ops"}), reviews: fakeReviewer{}, pods: noPods{}}, &stderr)
		if code != 2 {
			t.Errorf("%s: code = %d, want 2", flag, code)
		}
	}
}

func TestOldBuildsAreCollectedOnATicker(t *testing.T) {
	store := &depot.Store{Root: t.TempDir()}
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	const key = "paper/26.3/271"
	if _, err := store.Put(key, emptyBuild(t, key)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr bytes.Buffer
	go collectEvery(ctx, store, 5*time.Millisecond, 20*time.Millisecond, &stderr)
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, ok, err := store.Manifest(key)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the build outlived its grace; stderr = %s", stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func emptyBuild(t *testing.T, key string) io.Reader {
	t.Helper()
	parts := strings.SplitN(key, "/", 3)
	b, err := json.Marshal(depot.Manifest{Type: parts[0], Version: parts[1], Build: parts[2], UpstreamSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: depot.ManifestName, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(b))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}
