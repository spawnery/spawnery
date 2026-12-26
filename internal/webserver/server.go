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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/worldview"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

type MatchController interface {
	StartMatch(ctx context.Context, logger logr.Logger, namespace, game string, attributes map[string]string) (*agentpb.MatchState, error)
	EndMatch(ctx context.Context, logger logr.Logger, namespace, matchID string) error
}

type LeaseChecker interface {
	Fresh() bool
	Confirm(ctx context.Context) error
}

type Options struct {
	Addr      string
	Auth      AuthConfig
	Reader    client.Reader
	Snapshots *SnapshotSource
	Hub       *Hub
	History   *History
	Writer    agentserver.ClusterWriter
	Matches   MatchController
	Logs      LogOpener
	Stdin     *StdinPool
	// Worlds nil refuses the world view as unavailable.
	Worlds   *worldview.Registry
	Lease    LeaseChecker
	Recorder events.EventRecorder
	StaticFS fs.FS
	Clock    func() time.Time
}

type Server struct {
	opts        Options
	reader      client.Reader
	logStreamer *LogStreamer
	worldViews  worldViews
	handler     http.Handler

	streamCtx    context.Context
	streamCancel context.CancelFunc

	addr    atomic.Pointer[string]
	serving chan struct{}
}

var (
	_ manager.Runnable               = (*Server)(nil)
	_ manager.LeaderElectionRunnable = (*Server)(nil)
)

func New(opts Options) (*Server, error) {
	if err := opts.Auth.Validate(); err != nil {
		return nil, fmt.Errorf("webserver auth: %w", err)
	}
	if opts.Snapshots == nil {
		return nil, errors.New("webserver: snapshots source is required")
	}
	if opts.Hub == nil {
		return nil, errors.New("webserver: hub is required")
	}
	if opts.History == nil {
		return nil, errors.New("webserver: history is required")
	}
	if opts.Writer == nil {
		return nil, errors.New("webserver: cluster writer is required")
	}
	reader := opts.Reader
	if reader == nil {
		reader = opts.Snapshots.Reader
	}
	if reader == nil {
		return nil, errors.New("webserver: reader is required")
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}

	streamCtx, streamCancel := context.WithCancel(context.Background())
	s := &Server{
		opts:         opts,
		reader:       reader,
		streamCtx:    streamCtx,
		streamCancel: streamCancel,
		serving:      make(chan struct{}),
	}
	if opts.Logs != nil {
		s.logStreamer = NewLogStreamer(opts.Logs)
	}
	s.handler = opts.Auth.Middleware(s.routes())
	return s, nil
}

func (s *Server) NeedLeaderElection() bool { return true }

func (s *Server) Serving() <-chan struct{} { return s.serving }

func (s *Server) Addr() string {
	if a := s.addr.Load(); a != nil {
		return *a
	}
	return ""
}

func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) now() time.Time {
	return s.opts.Clock()
}

func (s *Server) Start(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("webserver")
	defer s.streamCancel()

	listener, err := net.Listen("tcp", s.opts.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.opts.Addr, err)
	}
	bound := listener.Addr().String()
	s.addr.Store(&bound)
	close(s.serving)

	// No WriteTimeout: SSE and pods/log streams stay open across minutes.
	httpSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		logger.Info("stopping the web interface")
		s.streamCancel()
		if s.opts.Stdin != nil {
			s.opts.Stdin.Close()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	logger.Info("serving web interface", "addr", bound)
	if err := httpSrv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve web interface: %w", err)
	}
	<-stopped
	return nil
}
