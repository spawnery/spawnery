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
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheNodeFinishesBeforeTheProcessExits(t *testing.T) {
	for name, serveErr := range map[string]error{"graceful stop": nil, "serve failed": errors.New("listener closed")} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var finished atomic.Bool
			run := func(ctx context.Context) {
				<-ctx.Done()
				time.Sleep(100 * time.Millisecond)
				finished.Store(true)
			}
			serve := func() error {
				if serveErr == nil {
					cancel()
				}
				return serveErr
			}
			var stderr bytes.Buffer
			code := supervise(ctx, cancel, run, serve, time.Minute, &stderr)
			if !finished.Load() {
				t.Fatal("supervise returned while the node was still writing")
			}
			if want := map[bool]int{true: 0, false: 1}[serveErr == nil]; code != want {
				t.Fatalf("code = %d, want %d; stderr = %s", code, want, stderr.String())
			}
		})
	}
}

func TestANodeThatDoesNotStopIsGivenUpOnWithinTheBound(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hung := make(chan struct{})
	defer close(hung)
	var stderr bytes.Buffer
	started := time.Now()
	code := supervise(ctx, cancel, func(context.Context) { <-hung }, func() error { cancel(); return nil }, 50*time.Millisecond, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "did not stop") {
		t.Fatalf("code = %d, stderr = %q; want 1 and a word on the node that did not stop", code, stderr.String())
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Fatalf("waited %v for a bound of 50ms", waited)
	}
}

func TestUnknownSubcommandIsAUsageError(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"nonsense"}, func(string) string { return "" }, &stderr); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
}

func TestImportNeedsTheStore(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"import", "--world", "ns/g/k", "--dir", t.TempDir(), "--keep", "worlds/world"}, func(string) string { return "" }, &stderr)
	if code != 1 || !bytes.Contains(stderr.Bytes(), []byte("WORLDSYNC_ENDPOINT")) {
		t.Fatalf("code = %d, stderr = %s", code, stderr.String())
	}
}

func TestMinFreeFlagRejectsOutOfRange(t *testing.T) {
	for _, v := range []string{"0", "1", "-0.1"} {
		var stderr bytes.Buffer
		code := run([]string{"node", "--min-free", v}, func(string) string { return "" }, &stderr)
		if code != 2 || !bytes.Contains(stderr.Bytes(), []byte("--min-free")) {
			t.Errorf("--min-free %s: code = %d, stderr = %s; want a usage error naming the flag", v, code, stderr.String())
		}
	}
	var stderr bytes.Buffer
	code := run([]string{"node", "--min-free", "0.3"}, func(string) string { return "" }, &stderr)
	if code != 1 || !bytes.Contains(stderr.Bytes(), []byte("WORLDSYNC_ENDPOINT")) {
		t.Fatalf("--min-free 0.3: code = %d, stderr = %s; want it accepted and the run to stop at the missing store", code, stderr.String())
	}
}
