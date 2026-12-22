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
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/streaming/pkg/httpstream"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/podspec"
)

const (
	MaxLogStreams   = 16
	MaxLogLineRunes = 4096
	DefaultLogTail  = 200
	MaxLogTail      = 2000

	logReaderBuffer = 64 * 1024
	// One extra rune beyond MaxLogLineRunes guarantees the first MaxLogLineRunes
	// runes are complete even if a multi-byte sequence straddles the cut.
	maxLogLineBytes = (MaxLogLineRunes + 1) * utf8.UTFMax

	DefaultStdinIdleTimeout  = 2 * time.Minute
	DefaultStdinWriteTimeout = 5 * time.Second
)

var (
	ErrPodNotFound       = errors.New("pod not found")
	ErrPodNotManaged     = errors.New("pod is not managed by spawnery")
	ErrBadCommand        = errors.New("command contains control characters")
	ErrEmptyCommand      = errors.New("command is empty")
	ErrCommandTooLong    = errors.New("command exceeds maximum length")
	ErrTooManyLogStreams = errors.New("too many open log streams")
	ErrStdinPoolClosed   = errors.New("stdin pool is closed")
	ErrStdinWriteTimeout = errors.New("stdin write timed out")
)

type ManagedPod struct {
	Pod       *corev1.Pod
	Role      string
	Container string
}

func ResolveManagedPod(ctx context.Context, r client.Reader, namespace, name string) (ManagedPod, error) {
	var networks spawneryv1alpha1.NetworkList
	if err := r.List(ctx, &networks, client.InNamespace(namespace)); err != nil {
		return ManagedPod{}, fmt.Errorf("list networks: %w", err)
	}
	if len(networks.Items) == 0 {
		return ManagedPod{}, ErrNoNetwork
	}

	var pod corev1.Pod
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &pod); err != nil {
		if apierrors.IsNotFound(err) {
			return ManagedPod{}, ErrPodNotFound
		}
		return ManagedPod{}, fmt.Errorf("get pod %s/%s: %w", namespace, name, err)
	}
	if pod.Labels[podspec.LabelManagedBy] != podspec.ManagedByValue {
		return ManagedPod{}, ErrPodNotManaged
	}

	var container string
	role := pod.Labels[podspec.LabelRole]
	switch role {
	case podspec.RoleServer:
		container = podspec.ContainerName
	case podspec.RoleProxy:
		container = podspec.ProxyContainerName
	default:
		return ManagedPod{}, ErrPodNotManaged
	}

	return ManagedPod{
		Pod:       &pod,
		Role:      role,
		Container: container,
	}, nil
}

func SanitizeCommand(raw string) (string, error) {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", ErrBadCommand
		}
	}
	cmd := strings.TrimSpace(raw)
	cmd = strings.TrimPrefix(cmd, "/")
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return "", ErrEmptyCommand
	}
	if utf8.RuneCountInString(cmd) > agentserver.ExecuteMaxCommandLength {
		return "", ErrCommandTooLong
	}
	return cmd, nil
}

type LogOpener interface {
	Open(ctx context.Context, namespace, pod, container string, tail int64, previous bool) (io.ReadCloser, error)
}

type KubeLogOpener struct {
	Clientset kubernetes.Interface
}

func (o KubeLogOpener) Open(ctx context.Context, namespace, pod, container string, tail int64, previous bool) (io.ReadCloser, error) {
	opts := &corev1.PodLogOptions{
		Container: container,
		Follow:    !previous,
		TailLines: &tail,
		Previous:  previous,
	}
	return o.Clientset.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
}

type LogStreamer struct {
	opener LogOpener
	max    int32
	active atomic.Int32
}

func NewLogStreamer(opener LogOpener) *LogStreamer {
	return &LogStreamer{
		opener: opener,
		max:    MaxLogStreams,
	}
}

func (s *LogStreamer) acquire() bool {
	limit := s.max
	if limit <= 0 {
		limit = MaxLogStreams
	}
	for {
		cur := s.active.Load()
		if cur >= limit {
			return false
		}
		if s.active.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (s *LogStreamer) Stream(
	ctx context.Context,
	pod ManagedPod,
	tail int64,
	previous bool,
	emit func(line string) error,
) error {
	return s.stream(ctx, pod, tail, previous, nil, emit)
}

func (s *LogStreamer) stream(
	ctx context.Context,
	pod ManagedPod,
	tail int64,
	previous bool,
	onOpen func(),
	emit func(line string) error,
) error {
	if !s.acquire() {
		return ErrTooManyLogStreams
	}
	defer s.active.Add(-1)

	if tail <= 0 {
		tail = DefaultLogTail
	} else if tail > MaxLogTail {
		tail = MaxLogTail
	}

	rc, err := s.opener.Open(ctx, pod.Pod.Namespace, pod.Pod.Name, pod.Container, tail, previous)
	if err != nil {
		return err
	}
	if onOpen != nil {
		onOpen()
	}

	var closeOnce sync.Once
	closeRC := func() {
		closeOnce.Do(func() {
			_ = rc.Close()
		})
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			closeRC()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		wg.Wait()
		closeRC()
	}()

	br := bufio.NewReaderSize(rc, logReaderBuffer)
	buf := make([]byte, 0, 256)

	for {
		buf = buf[:0]
		truncated := false
		var readErr error

		for {
			chunk, err := br.ReadSlice('\n')
			if len(chunk) > 0 && !truncated {
				remaining := maxLogLineBytes - len(buf)
				if len(chunk) > remaining {
					buf = append(buf, chunk[:remaining]...)
					truncated = true
				} else {
					buf = append(buf, chunk...)
				}
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				readErr = err
				break
			}
		}

		if len(buf) == 0 && errors.Is(readErr, io.EOF) {
			return nil
		}

		if !truncated {
			if len(buf) > 0 && buf[len(buf)-1] == '\n' {
				buf = buf[:len(buf)-1]
			}
			if len(buf) > 0 && buf[len(buf)-1] == '\r' {
				buf = buf[:len(buf)-1]
			}
		}

		if len(buf) > 0 || readErr == nil {
			if err := emit(clipLogLine(string(buf), MaxLogLineRunes)); err != nil {
				return err
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return readErr
		}
	}
}

func clipLogLine(s string, maxRunes int) string {
	if len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

type StreamAttacher interface {
	Attach(ctx context.Context, namespace, pod, container string, stdin io.Reader) error
}

type KubeAttacher struct {
	Config    *rest.Config
	Clientset kubernetes.Interface
}

func (a KubeAttacher) Attach(ctx context.Context, namespace, pod, container string, stdin io.Reader) error {
	req := a.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(pod).
		Namespace(namespace).
		SubResource("attach").
		VersionedParams(&corev1.PodAttachOptions{
			Container: container,
			Stdin:     true,
			Stdout:    false,
			Stderr:    false,
			TTY:       false,
		}, scheme.ParameterCodec)

	wsExec, err := remotecommand.NewWebSocketExecutor(a.Config, http.MethodGet, req.URL().String())
	if err != nil {
		return fmt.Errorf("create websocket attach executor: %w", err)
	}
	spdyExec, err := remotecommand.NewSPDYExecutor(a.Config, http.MethodPost, req.URL())
	if err != nil {
		return fmt.Errorf("create spdy attach executor: %w", err)
	}
	exec, err := remotecommand.NewFallbackExecutor(wsExec, spdyExec, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	if err != nil {
		return fmt.Errorf("create fallback attach executor: %w", err)
	}
	return exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin: stdin,
	})
}

type StdinPoolOption func(*StdinPool)

func WithIdleTimeout(d time.Duration) StdinPoolOption {
	return func(p *StdinPool) {
		if d > 0 {
			p.idleTimeout = d
		}
	}
}

func WithWriteTimeout(d time.Duration) StdinPoolOption {
	return func(p *StdinPool) {
		if d > 0 {
			p.writeTimeout = d
		}
	}
}

type stdinEntry struct {
	mu      sync.Mutex
	session *stdinSession
	refs    int // guarded by StdinPool.mu
}

type stdinSession struct {
	pr     *io.PipeReader
	pw     *io.PipeWriter
	cancel context.CancelFunc
	done   chan struct{}

	errMu     sync.Mutex
	attachErr error

	idleMu    sync.Mutex
	idleTimer *time.Timer

	closeOnce sync.Once
}

func (s *stdinSession) exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *stdinSession) setAttachErr(err error) {
	s.errMu.Lock()
	s.attachErr = err
	s.errMu.Unlock()
}

func (s *stdinSession) getAttachErr() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.attachErr
}

func (s *stdinSession) resetIdle(d time.Duration) {
	s.idleMu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Reset(d)
	}
	s.idleMu.Unlock()
}

func (s *stdinSession) close() {
	s.closeOnce.Do(func() {
		s.idleMu.Lock()
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
		s.idleMu.Unlock()
		s.cancel()
		_ = s.pw.Close()
		_ = s.pr.Close()
	})
}

// StdinPool reuses one pods/attach pipe per pod UID because remotecommand on
// attach does not return on local stdin EOF; it stays open until the context
// cancels or the container exits.
type StdinPool struct {
	attacher     StreamAttacher
	idleTimeout  time.Duration
	writeTimeout time.Duration

	mu       sync.Mutex
	closed   bool
	entries  map[types.UID]*stdinEntry
	sessions map[*stdinSession]struct{}
	wg       sync.WaitGroup
}

func NewStdinPool(attacher StreamAttacher, opts ...StdinPoolOption) *StdinPool {
	p := &StdinPool{
		attacher:     attacher,
		idleTimeout:  DefaultStdinIdleTimeout,
		writeTimeout: DefaultStdinWriteTimeout,
		entries:      make(map[types.UID]*stdinEntry),
		sessions:     make(map[*stdinSession]struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func (p *StdinPool) Send(ctx context.Context, pod ManagedPod, command string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrStdinPoolClosed
	}
	entry, ok := p.entries[pod.Pod.UID]
	if !ok {
		entry = &stdinEntry{}
		p.entries[pod.Pod.UID] = entry
	}
	entry.refs++
	p.mu.Unlock()

	entry.mu.Lock()
	defer func() {
		sessionNil := entry.session == nil
		p.mu.Lock()
		entry.refs--
		if entry.refs == 0 && sessionNil && p.entries[pod.Pod.UID] == entry {
			delete(p.entries, pod.Pod.UID)
		}
		p.mu.Unlock()
		entry.mu.Unlock()
	}()

	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrStdinPoolClosed
	}

	payload := []byte(command + "\n")

	if entry.session != nil && !entry.session.exited() {
		err := p.writeWithTimeout(ctx, entry.session, payload)
		if err == nil {
			entry.session.resetIdle(p.idleTimeout)
			return nil
		}
		entry.session.close()
		entry.session = nil
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrStdinWriteTimeout) {
			return err
		}
	} else if entry.session != nil {
		entry.session.close()
		entry.session = nil
	}

	sess, err := p.openSession(pod, entry)
	if err != nil {
		return err
	}
	entry.session = sess

	if err := p.writeWithTimeout(ctx, sess, payload); err != nil {
		sess.close()
		entry.session = nil
		if errors.Is(err, ErrStdinWriteTimeout) || ctx.Err() != nil {
			return err
		}
		if aerr := sess.getAttachErr(); aerr != nil {
			return aerr
		}
		return err
	}
	sess.resetIdle(p.idleTimeout)
	return nil
}

func (p *StdinPool) openSession(pod ManagedPod, entry *stdinEntry) (*stdinSession, error) {
	pr, pw := io.Pipe()
	sctx, cancel := context.WithCancel(context.Background())
	sess := &stdinSession{
		pr:     pr,
		pw:     pw,
		cancel: cancel,
		done:   make(chan struct{}),
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		cancel()
		_ = pw.Close()
		_ = pr.Close()
		return nil, ErrStdinPoolClosed
	}
	p.entries[pod.Pod.UID] = entry
	p.sessions[sess] = struct{}{}
	p.wg.Add(1)
	p.mu.Unlock()

	sess.idleMu.Lock()
	sess.idleTimer = time.AfterFunc(p.idleTimeout, func() {
		sess.close()
		p.evictSession(pod.Pod.UID, entry, sess)
	})
	sess.idleMu.Unlock()

	go func() {
		defer p.wg.Done()
		defer func() {
			p.mu.Lock()
			delete(p.sessions, sess)
			p.mu.Unlock()
			close(sess.done)
		}()
		err := p.attacher.Attach(sctx, pod.Pod.Namespace, pod.Pod.Name, pod.Container, pr)
		sess.setAttachErr(err)
		sess.close()
	}()

	return sess, nil
}

func (p *StdinPool) evictSession(uid types.UID, entry *stdinEntry, sess *stdinSession) {
	entry.mu.Lock()
	if entry.session == sess {
		entry.session = nil
		p.mu.Lock()
		if entry.refs == 0 && p.entries[uid] == entry {
			delete(p.entries, uid)
		}
		p.mu.Unlock()
	}
	entry.mu.Unlock()
}

func (p *StdinPool) writeWithTimeout(ctx context.Context, sess *stdinSession, payload []byte) error {
	writeErr := make(chan error, 1)
	go func() {
		_, err := sess.pw.Write(payload)
		writeErr <- err
	}()

	timer := time.NewTimer(p.writeTimeout)
	defer timer.Stop()

	select {
	case err := <-writeErr:
		return err
	case <-timer.C:
		sess.close()
		<-writeErr
		return ErrStdinWriteTimeout
	case <-ctx.Done():
		sess.close()
		<-writeErr
		return ctx.Err()
	}
}

func (p *StdinPool) Close() {
	p.mu.Lock()
	p.closed = true
	active := make([]*stdinSession, 0, len(p.sessions))
	for sess := range p.sessions {
		active = append(active, sess)
	}
	p.entries = nil
	p.mu.Unlock()

	for _, sess := range active {
		sess.close()
	}
	p.wg.Wait()
}
