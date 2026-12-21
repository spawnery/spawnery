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

package webserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/podspec"
)

func TestResolveManagedPod(t *testing.T) {
	scheme := testScheme(t)
	netObj := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: "mc"},
	}
	serverPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "lobby-1",
			Namespace: "mc",
			UID:       "uid-server",
			Labels: map[string]string{
				podspec.LabelManagedBy: podspec.ManagedByValue,
				podspec.LabelRole:      podspec.RoleServer,
			},
		},
	}
	proxyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "gateway-1",
			Namespace: "mc",
			UID:       "uid-proxy",
			Labels: map[string]string{
				podspec.LabelManagedBy: podspec.ManagedByValue,
				podspec.LabelRole:      podspec.RoleProxy,
			},
		},
	}
	foreignPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "postgres-0",
			Namespace: "mc",
			UID:       "uid-db",
		},
	}
	unknownRolePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "prep-1",
			Namespace: "mc",
			UID:       "uid-prep",
			Labels: map[string]string{
				podspec.LabelManagedBy: podspec.ManagedByValue,
				podspec.LabelRole:      "world-prep",
			},
		},
	}
	otherNSPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "lobby-1",
			Namespace: "other",
			UID:       "uid-other",
			Labels: map[string]string{
				podspec.LabelManagedBy: podspec.ManagedByValue,
				podspec.LabelRole:      podspec.RoleServer,
			},
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(netObj, serverPod, proxyPod, foreignPod, unknownRolePod, otherNSPod).
		Build()

	ctx := context.Background()

	got, err := ResolveManagedPod(ctx, cl, "mc", "lobby-1")
	if err != nil {
		t.Fatalf("ResolveManagedPod server: %v", err)
	}
	if got.Role != podspec.RoleServer || got.Container != podspec.ContainerName || got.Pod.UID != "uid-server" {
		t.Fatalf("server resolved = %+v", got)
	}

	got, err = ResolveManagedPod(ctx, cl, "mc", "gateway-1")
	if err != nil {
		t.Fatalf("ResolveManagedPod proxy: %v", err)
	}
	if got.Role != podspec.RoleProxy || got.Container != podspec.ProxyContainerName || got.Pod.UID != "uid-proxy" {
		t.Fatalf("proxy resolved = %+v", got)
	}

	if _, err := ResolveManagedPod(ctx, cl, "mc", "postgres-0"); !errors.Is(err, ErrPodNotManaged) {
		t.Fatalf("foreign pod err = %v, want ErrPodNotManaged", err)
	}
	if _, err := ResolveManagedPod(ctx, cl, "mc", "prep-1"); !errors.Is(err, ErrPodNotManaged) {
		t.Fatalf("unknown role err = %v, want ErrPodNotManaged", err)
	}
	if _, err := ResolveManagedPod(ctx, cl, "mc", "missing"); !errors.Is(err, ErrPodNotFound) {
		t.Fatalf("missing pod err = %v, want ErrPodNotFound", err)
	}
	if _, err := ResolveManagedPod(ctx, cl, "other", "lobby-1"); !errors.Is(err, ErrNoNetwork) {
		t.Fatalf("no network err = %v, want ErrNoNetwork", err)
	}
}

func TestSanitizeCommand(t *testing.T) {
	maxASCII := strings.Repeat("a", agentserver.ExecuteMaxCommandLength)
	maxUTF8 := strings.Repeat("ä", agentserver.ExecuteMaxCommandLength)

	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr error
	}{
		{name: "plain", raw: "say hello", want: "say hello"},
		{name: "leading slash", raw: "/say hello", want: "say hello"},
		{name: "surrounding spaces and slash", raw: "  /  say hello  ", want: "say hello"},
		{name: "double slash strips one", raw: "//wand", want: "/wand"},
		{name: "exact max ascii", raw: maxASCII, want: maxASCII},
		{name: "exact max utf8", raw: maxUTF8, want: maxUTF8},
		{name: "empty", raw: "", wantErr: ErrEmptyCommand},
		{name: "spaces only", raw: "   ", wantErr: ErrEmptyCommand},
		{name: "slash only", raw: "/", wantErr: ErrEmptyCommand},
		{name: "spaces and slash only", raw: "  /  ", wantErr: ErrEmptyCommand},
		{name: "too long", raw: strings.Repeat("a", agentserver.ExecuteMaxCommandLength+1), wantErr: ErrCommandTooLong},
		{name: "too long utf8", raw: strings.Repeat("ä", agentserver.ExecuteMaxCommandLength+1), wantErr: ErrCommandTooLong},
		{name: "embedded newline", raw: "say hi\nop evil", wantErr: ErrBadCommand},
		{name: "trailing newline", raw: "say hi\n", wantErr: ErrBadCommand},
		{name: "carriage return", raw: "say hi\r", wantErr: ErrBadCommand},
		{name: "nul byte", raw: "say\x00hi", wantErr: ErrBadCommand},
		{name: "ansi escape", raw: "say \x1b[31mhi", wantErr: ErrBadCommand},
		{name: "del char", raw: "say\x7fhi", wantErr: ErrBadCommand},
		{name: "leading tab rejected before trim", raw: "\tsay hi", wantErr: ErrBadCommand},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SanitizeCommand(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("SanitizeCommand(%q) err = %v, want %v", tc.raw, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SanitizeCommand(%q) unexpected err: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("SanitizeCommand(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

type fakeLogOpener struct {
	openFn func(ctx context.Context, namespace, pod, container string, tail int64, previous bool) (io.ReadCloser, error)
}

func (f fakeLogOpener) Open(ctx context.Context, namespace, pod, container string, tail int64, previous bool) (io.ReadCloser, error) {
	return f.openFn(ctx, namespace, pod, container, tail, previous)
}

func sampleManagedPod(name string, uid k8stypes.UID) ManagedPod {
	return ManagedPod{
		Pod: &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "mc",
				UID:       uid,
			},
		},
		Role:      podspec.RoleServer,
		Container: podspec.ContainerName,
	}
}

func TestLogStreamerLinesAndClamping(t *testing.T) {
	var gotNS, gotPod, gotContainer string
	var gotTail int64
	var gotPrev bool

	longASCII := strings.Repeat("x", 100*1024)
	longUTF8 := strings.Repeat("€", MaxLogLineRunes+500)
	input := "first line\nsecond line\r\n\n" + longASCII + "\n" + longUTF8 + "\nlast without newline"

	streamer := NewLogStreamer(fakeLogOpener{
		openFn: func(_ context.Context, ns, pod, container string, tail int64, previous bool) (io.ReadCloser, error) {
			gotNS, gotPod, gotContainer, gotTail, gotPrev = ns, pod, container, tail, previous
			return io.NopCloser(strings.NewReader(input)), nil
		},
	})

	var lines []string
	err := streamer.Stream(context.Background(), sampleManagedPod("lobby-1", "u1"), 0, true, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if gotNS != "mc" || gotPod != "lobby-1" || gotContainer != podspec.ContainerName || gotTail != DefaultLogTail || !gotPrev {
		t.Fatalf("Open args = (%q, %q, %q, %d, %v)", gotNS, gotPod, gotContainer, gotTail, gotPrev)
	}
	if len(lines) != 6 {
		t.Fatalf("len(lines) = %d, want 6: %q", len(lines), lines)
	}
	if lines[0] != "first line" || lines[1] != "second line" || lines[2] != "" || lines[5] != "last without newline" {
		t.Fatalf("lines = %q", lines)
	}
	if utf8.RuneCountInString(lines[3]) != MaxLogLineRunes {
		t.Fatalf("long ASCII clipped runes = %d, want %d", utf8.RuneCountInString(lines[3]), MaxLogLineRunes)
	}
	if utf8.RuneCountInString(lines[4]) != MaxLogLineRunes || !utf8.ValidString(lines[4]) {
		t.Fatalf("long UTF8 clipped runes = %d valid=%v, want %d", utf8.RuneCountInString(lines[4]), utf8.ValidString(lines[4]), MaxLogLineRunes)
	}

	err = streamer.Stream(context.Background(), sampleManagedPod("lobby-1", "u1"), MaxLogTail+500, false, func(string) error {
		return nil
	})
	if err != nil {
		t.Fatalf("Stream clamp: %v", err)
	}
	if gotTail != MaxLogTail {
		t.Fatalf("clamped tail = %d, want %d", gotTail, MaxLogTail)
	}
}

func TestLogStreamerLimitAndCancel(t *testing.T) {
	started := make(chan struct{}, MaxLogStreams)
	streamer := NewLogStreamer(fakeLogOpener{
		openFn: func(_ context.Context, _, _, _ string, _ int64, _ bool) (io.ReadCloser, error) {
			pr, pw := io.Pipe()
			started <- struct{}{}
			_ = pw
			return pr, nil
		},
	})

	cancels := make([]context.CancelFunc, 0, MaxLogStreams)
	var wg sync.WaitGroup
	for range MaxLogStreams {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = streamer.Stream(ctx, sampleManagedPod("lobby-1", "u1"), 10, false, func(string) error {
				return nil
			})
		}()
		<-started
	}

	err := streamer.Stream(context.Background(), sampleManagedPod("lobby-1", "u1"), 10, false, func(string) error {
		return nil
	})
	if !errors.Is(err, ErrTooManyLogStreams) {
		t.Fatalf("17th stream err = %v, want ErrTooManyLogStreams", err)
	}

	cancels[0]()
	deadline := time.Now().Add(2 * time.Second)
	for {
		ctx, cancel := context.WithCancel(context.Background())
		err := func() error {
			done := make(chan error, 1)
			go func() {
				done <- streamer.Stream(ctx, sampleManagedPod("lobby-1", "u1"), 10, false, func(string) error {
					return nil
				})
			}()
			select {
			case <-started:
				cancel()
				<-done
				return nil
			case err := <-done:
				cancel()
				return err
			}
		}()
		if err == nil {
			break
		}
		if !errors.Is(err, ErrTooManyLogStreams) {
			t.Fatalf("unexpected err after cancel: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot was not released after context cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, cancel := range cancels[1:] {
		cancel()
	}
	wg.Wait()
}

type fakeAttacher struct {
	mu       sync.Mutex
	calls    int
	received chan string
	onAttach func(call int, ctx context.Context, namespace, pod, container string, stdin io.Reader) error
}

func newFakeAttacher() *fakeAttacher {
	return &fakeAttacher{
		received: make(chan string, 64),
	}
}

func (f *fakeAttacher) Attach(ctx context.Context, namespace, pod, container string, stdin io.Reader) error {
	f.mu.Lock()
	f.calls++
	call := f.calls
	fn := f.onAttach
	f.mu.Unlock()

	if fn != nil {
		return fn(call, ctx, namespace, pod, container, stdin)
	}
	// Mimic real kubelet attach: read lines from stdin and block until ctx.Done().
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		br := bufio.NewReader(stdin)
		for {
			line, err := br.ReadString('\n')
			if len(line) > 0 {
				f.received <- line
			}
			if err != nil {
				return
			}
		}
	}()
	<-ctx.Done()
	<-readDone
	return ctx.Err()
}

func (f *fakeAttacher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestStdinPoolReusesSessionAcrossCommands(t *testing.T) {
	att := newFakeAttacher()
	pool := NewStdinPool(att)
	defer pool.Close()

	pod := sampleManagedPod("lobby-1", "uid-1")
	if err := pool.Send(context.Background(), pod, "say one"); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	if err := pool.Send(context.Background(), pod, "say two"); err != nil {
		t.Fatalf("Send 2: %v", err)
	}

	got1 := <-att.received
	got2 := <-att.received
	if got1 != "say one\n" || got2 != "say two\n" {
		t.Fatalf("received = %q, %q", got1, got2)
	}
	if att.callCount() != 1 {
		t.Fatalf("Attach calls = %d, want 1", att.callCount())
	}
}

func TestStdinPoolReconnectsOnBrokenPipe(t *testing.T) {
	att := newFakeAttacher()
	dropFirst := make(chan struct{})
	att.onAttach = func(call int, ctx context.Context, _, _, _ string, stdin io.Reader) error {
		if call == 1 {
			br := bufio.NewReader(stdin)
			line, _ := br.ReadString('\n')
			att.received <- line
			<-dropFirst
			return errors.New("connection reset")
		}
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			br := bufio.NewReader(stdin)
			for {
				line, err := br.ReadString('\n')
				if len(line) > 0 {
					att.received <- line
				}
				if err != nil {
					return
				}
			}
		}()
		<-ctx.Done()
		<-readDone
		return ctx.Err()
	}

	pool := NewStdinPool(att)
	defer pool.Close()

	pod := sampleManagedPod("lobby-1", "uid-1")
	if err := pool.Send(context.Background(), pod, "first"); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	if got := <-att.received; got != "first\n" {
		t.Fatalf("got %q", got)
	}

	close(dropFirst)
	time.Sleep(20 * time.Millisecond)

	if err := pool.Send(context.Background(), pod, "second"); err != nil {
		t.Fatalf("Send 2 after broken pipe: %v", err)
	}
	if got := <-att.received; got != "second\n" {
		t.Fatalf("got %q", got)
	}
	if att.callCount() != 2 {
		t.Fatalf("Attach calls = %d, want 2", att.callCount())
	}
}

func TestStdinPoolNewSessionOnPodUIDChange(t *testing.T) {
	att := newFakeAttacher()
	pool := NewStdinPool(att)
	defer pool.Close()

	if err := pool.Send(context.Background(), sampleManagedPod("lobby-1", "uid-old"), "say old"); err != nil {
		t.Fatalf("Send old: %v", err)
	}
	if err := pool.Send(context.Background(), sampleManagedPod("lobby-1", "uid-new"), "say new"); err != nil {
		t.Fatalf("Send new: %v", err)
	}
	if got := <-att.received; got != "say old\n" {
		t.Fatalf("got %q", got)
	}
	if got := <-att.received; got != "say new\n" {
		t.Fatalf("got %q", got)
	}
	if att.callCount() != 2 {
		t.Fatalf("Attach calls = %d, want 2", att.callCount())
	}
}

func TestStdinPoolIdleDetachAndClose(t *testing.T) {
	var cancelled atomic.Int32
	att := newFakeAttacher()
	att.onAttach = func(_ int, ctx context.Context, _, _, _ string, stdin io.Reader) error {
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			_, _ = io.Copy(io.Discard, stdin)
		}()
		<-ctx.Done()
		cancelled.Add(1)
		<-readDone
		return ctx.Err()
	}

	pool := NewStdinPool(att, WithIdleTimeout(40*time.Millisecond))
	pod := sampleManagedPod("lobby-1", "uid-1")
	if err := pool.Send(context.Background(), pod, "say ping"); err != nil {
		t.Fatalf("Send 1: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for cancelled.Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("idle session was not detached")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := pool.Send(context.Background(), pod, "say pong"); err != nil {
		t.Fatalf("Send 2 after idle detach: %v", err)
	}
	if att.callCount() != 2 {
		t.Fatalf("Attach calls = %d, want 2", att.callCount())
	}

	pool.Close()
	if cancelled.Load() != 2 {
		t.Fatalf("cancelled = %d after Close, want 2", cancelled.Load())
	}
	if err := pool.Send(context.Background(), pod, "after close"); !errors.Is(err, ErrStdinPoolClosed) {
		t.Fatalf("Send after Close err = %v, want ErrStdinPoolClosed", err)
	}
}

func TestStdinPoolWriteTimeoutUnwedgesSession(t *testing.T) {
	att := newFakeAttacher()
	att.onAttach = func(call int, ctx context.Context, _, _, _ string, stdin io.Reader) error {
		if call == 1 {
			// Never read from stdin so pw.Write blocks until WriteTimeout closes the session.
			<-ctx.Done()
			return ctx.Err()
		}
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			br := bufio.NewReader(stdin)
			for {
				line, err := br.ReadString('\n')
				if len(line) > 0 {
					att.received <- line
				}
				if err != nil {
					return
				}
			}
		}()
		<-ctx.Done()
		<-readDone
		return ctx.Err()
	}

	pool := NewStdinPool(att, WithWriteTimeout(50*time.Millisecond))
	defer pool.Close()

	pod := sampleManagedPod("lobby-1", "uid-1")
	if err := pool.Send(context.Background(), pod, "stalled"); !errors.Is(err, ErrStdinWriteTimeout) {
		t.Fatalf("Send stalled err = %v, want ErrStdinWriteTimeout", err)
	}
	if err := pool.Send(context.Background(), pod, "recovered"); err != nil {
		t.Fatalf("Send recovered: %v", err)
	}
	if got := <-att.received; got != "recovered\n" {
		t.Fatalf("got %q, want %q", got, "recovered\n")
	}
}

func TestStdinPoolSerializesConcurrentWrites(t *testing.T) {
	att := newFakeAttacher()
	pool := NewStdinPool(att)
	defer pool.Close()

	pod := sampleManagedPod("lobby-1", "uid-1")
	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := pool.Send(context.Background(), pod, fmt.Sprintf("say msg-%02d", i)); err != nil {
				t.Errorf("Send %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	seen := make(map[string]bool, n)
	for range n {
		line := <-att.received
		seen[line] = true
	}
	if len(seen) != n {
		t.Fatalf("received %d unique lines, want %d", len(seen), n)
	}
	if att.callCount() != 1 {
		t.Fatalf("Attach calls = %d, want 1", att.callCount())
	}
}

func TestStdinPoolEvictionDoesNotDuplicateAttach(t *testing.T) {
	var active, maxActive atomic.Int32
	att := newFakeAttacher()
	att.onAttach = func(_ int, ctx context.Context, _, _, _ string, stdin io.Reader) error {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			br := bufio.NewReader(stdin)
			for {
				line, err := br.ReadString('\n')
				if len(line) > 0 {
					att.received <- line
				}
				if err != nil {
					return
				}
			}
		}()
		<-ctx.Done()
		<-readDone
		return ctx.Err()
	}

	pool := NewStdinPool(att, WithIdleTimeout(time.Hour))
	defer pool.Close()

	for round := range 50 {
		pod := sampleManagedPod("lobby-1", k8stypes.UID(fmt.Sprintf("uid-%d", round)))
		if err := pool.Send(context.Background(), pod, "init"); err != nil {
			t.Fatalf("round %d init: %v", round, err)
		}
		if got := <-att.received; got != "init\n" {
			t.Fatalf("round %d init got %q", round, got)
		}

		pool.mu.Lock()
		entry := pool.entries[pod.Pod.UID]
		pool.mu.Unlock()
		entry.mu.Lock()
		sess := entry.session
		entry.mu.Unlock()

		sess.close()
		<-sess.done

		start := make(chan struct{})
		errCh := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			pool.evictSession(pod.Pod.UID, entry, sess)
		}()
		go func() {
			defer wg.Done()
			<-start
			errCh <- pool.Send(context.Background(), pod, "cmd-a")
		}()
		go func() {
			defer wg.Done()
			<-start
			errCh <- pool.Send(context.Background(), pod, "cmd-b")
		}()
		close(start)
		wg.Wait()
		close(errCh)

		for err := range errCh {
			if err != nil {
				t.Fatalf("round %d concurrent Send: %v", round, err)
			}
		}
		got := map[string]bool{
			<-att.received: true,
			<-att.received: true,
		}
		if !got["cmd-a\n"] || !got["cmd-b\n"] {
			t.Fatalf("round %d received = %v, want cmd-a and cmd-b", round, got)
		}

		pool.mu.Lock()
		curEntry := pool.entries[pod.Pod.UID]
		pool.mu.Unlock()
		if curEntry != nil {
			curEntry.mu.Lock()
			curSess := curEntry.session
			curEntry.mu.Unlock()
			if curSess != nil {
				curSess.close()
				<-curSess.done
				pool.evictSession(pod.Pod.UID, curEntry, curSess)
			}
		}

		if got := maxActive.Load(); got > 1 {
			t.Fatalf("round %d had %d concurrent Attach sessions for the same pod UID, want <= 1", round, got)
		}
	}
}
