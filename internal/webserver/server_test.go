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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/netstatus"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/worldsync"
)

type fakeLease struct {
	mu         sync.Mutex
	fresh      bool
	confirmErr error
	confirms   int
}

func (l *fakeLease) Fresh() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fresh
}

func (l *fakeLease) Confirm(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.confirms++
	return l.confirmErr
}

type fakeWriter struct {
	mu sync.Mutex

	retireApplied bool
	retireErr     error
	retireCalls   []string

	unretireErr   error
	unretireCalls []string

	stopErr   error
	stopCalls []string

	forceStopErr        error
	forceStopCalls      []string
	forceStopProxyErr   error
	forceStopProxyCalls []string

	headroom      agentserver.Headroom
	headroomErr   error
	pinErr        error
	pinReplicas   int32
	pinExpiresAt  time.Time
	pinCalls      int
	stopBoostsN   int
	stopBoostsErr error

	startServerRes   agentserver.StartedServer
	startServerErr   error
	startServerReq   *agentpb.StartResources
	startServerCalls int

	deleteServerRes   agentserver.DeletedServer
	deleteServerErr   error
	deleteServerCalls int
}

func (w *fakeWriter) Retire(_ context.Context, ns, name string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.retireCalls = append(w.retireCalls, ns+"/"+name)
	return w.retireApplied, w.retireErr
}

func (w *fakeWriter) Headroom(_ context.Context, _, _ string) (agentserver.Headroom, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.headroom, w.headroomErr
}

func (w *fakeWriter) Boost(_ context.Context, _, _ string, _ int32, _ time.Time) error {
	return nil
}

func (w *fakeWriter) Pin(_ context.Context, _, _ string, replicas int32, expiresAt time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pinCalls++
	w.pinReplicas = replicas
	w.pinExpiresAt = expiresAt
	return w.pinErr
}

func (w *fakeWriter) ForceStop(_ context.Context, ns, name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.forceStopCalls = append(w.forceStopCalls, ns+"/"+name)
	return w.forceStopErr
}

func (w *fakeWriter) ForceStopProxy(_ context.Context, ns, name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.forceStopProxyCalls = append(w.forceStopProxyCalls, ns+"/"+name)
	return w.forceStopProxyErr
}

func (w *fakeWriter) StopBoosts(_ context.Context, _, _ string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopBoostsN, w.stopBoostsErr
}

func (w *fakeWriter) StartServer(_ context.Context, _, _, _ string, req *agentpb.StartResources) (agentserver.StartedServer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.startServerCalls++
	w.startServerReq = req
	return w.startServerRes, w.startServerErr
}

func (w *fakeWriter) StopServer(_ context.Context, ns, name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopCalls = append(w.stopCalls, ns+"/"+name)
	return w.stopErr
}

func (w *fakeWriter) DeleteServer(_ context.Context, _, _, _ string) (agentserver.DeletedServer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deleteServerCalls++
	return w.deleteServerRes, w.deleteServerErr
}

func (w *fakeWriter) ListRestorePoints(_ context.Context, _, _, _ string) (agentserver.RestorePoints, error) {
	return agentserver.RestorePoints{}, nil
}

func (w *fakeWriter) RestoreWorld(_ context.Context, _, _, _ string, _ int64) (worldsync.Restored, error) {
	return worldsync.Restored{}, nil
}

func (w *fakeWriter) Unretire(_ context.Context, ns, name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unretireCalls = append(w.unretireCalls, ns+"/"+name)
	return w.unretireErr
}

type fakeMatches struct {
	mu         sync.Mutex
	startRes   *agentpb.MatchState
	startErr   error
	startCalls int
	endErr     error
	endCalls   []string
}

func (m *fakeMatches) StartMatch(_ context.Context, _ logr.Logger, _, _ string, _ map[string]string) (*agentpb.MatchState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startCalls++
	return m.startRes, m.startErr
}

func (m *fakeMatches) EndMatch(_ context.Context, _ logr.Logger, ns, matchID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endCalls = append(m.endCalls, ns+"/"+matchID)
	return m.endErr
}

type recordedEvent struct {
	regarding runtime.Object
	eventType string
	reason    string
	action    string
	note      string
}

type capturingRecorder struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (r *capturingRecorder) Eventf(regarding runtime.Object, _ runtime.Object, eventtype, reason, action, note string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	msg := note
	if len(args) > 0 {
		msg = fmt.Sprintf(note, args...)
	}
	r.events = append(r.events, recordedEvent{
		regarding: regarding,
		eventType: eventtype,
		reason:    reason,
		action:    action,
		note:      msg,
	})
}

type testFixture struct {
	srv      *Server
	writer   *fakeWriter
	matches  *fakeMatches
	lease    *fakeLease
	hub      *Hub
	recorder *capturingRecorder
	attacher *fakeAttacher
	stdin    *StdinPool
	logs     fakeLogOpener
	now      time.Time
}

func newTestFixture(t *testing.T, objs ...client.Object) *testFixture {
	t.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()

	agents := agent.New(func() time.Time { return now }, 15*time.Second)
	matchesReg := match.New(func() time.Time { return now })
	snapshots := &SnapshotSource{
		Reader:  c,
		Agents:  agents,
		Matches: matchesReg,
		State:   netstate.Source{Reader: c, Agents: agents, Matches: matchesReg},
		Status:  netstatus.Source{Reader: c, Agents: agents, Clock: func() time.Time { return now }},
		Clock:   func() time.Time { return now },
	}
	hub := NewHub(snapshots, time.Hour)
	writer := &fakeWriter{
		retireApplied: true,
		headroom:      agentserver.Headroom{MinReplicas: 2, MaxReplicas: 10},
		startServerRes: agentserver.StartedServer{
			Name: "private-alice",
		},
		deleteServerRes: agentserver.DeletedServer{
			Name:  "private-alice",
			World: true,
		},
		stopBoostsN: 1,
	}
	mc := &fakeMatches{
		startRes: &agentpb.MatchState{
			Id:         "m-1",
			Game:       "duels",
			Number:     1,
			Server:     "duels-1",
			State:      agentpb.MatchState_STARTING,
			MaxPlayers: 2,
		},
	}
	lease := &fakeLease{fresh: true}
	rec := &capturingRecorder{}
	attacher := newFakeAttacher()
	stdin := NewStdinPool(attacher)
	t.Cleanup(stdin.Close)
	logs := fakeLogOpener{
		openFn: func(_ context.Context, _, _, _ string, _ int64, _ bool) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("line one\nline two\n")), nil
		},
	}

	authCfg := AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants: []Grant{
			{Role: RoleView, Group: "viewers"},
			{Role: RoleLogs, Group: "loggers"},
			{Role: RoleOperate, Group: "operators"},
			{Role: RoleConsole, Group: "consolers"},
			{Role: RoleWatch, Group: "watchers"},
			{Role: RoleView, Namespace: "net-a", Group: "net-a-only"},
		},
	}

	srv, err := New(Options{
		Addr:      "127.0.0.1:0",
		Auth:      authCfg,
		Reader:    c,
		Snapshots: snapshots,
		Hub:       hub,
		History:   NewHistory(snapshots, c, ""),
		Writer:    writer,
		Matches:   mc,
		Logs:      logs,
		Stdin:     stdin,
		Lease:     lease,
		Recorder:  rec,
		StaticFS: fstest.MapFS{
			"index.html": {Data: []byte("<!doctype html><title>Spawnery</title>")},
		},
		Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return &testFixture{
		srv:      srv,
		writer:   writer,
		matches:  mc,
		lease:    lease,
		hub:      hub,
		recorder: rec,
		attacher: attacher,
		stdin:    stdin,
		logs:     logs,
		now:      now,
	}
}

func makeNetwork(ns, name string, execute bool) *spawneryv1alpha1.Network {
	return &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: spawneryv1alpha1.NetworkSpec{
			Commands: &spawneryv1alpha1.NetworkCommands{
				Execute: execute,
			},
		},
	}
}

func makeManagedPod(ns, name, role string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       types.UID("uid-" + name),
			Labels: map[string]string{
				podspec.LabelManagedBy: podspec.ManagedByValue,
				podspec.LabelRole:      role,
			},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func makeServer(ns, name string) *spawneryv1alpha1.Server {
	return &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			UID:       types.UID("srv-uid-" + name),
		},
	}
}

func doReq(t *testing.T, h http.Handler, method, path, user, groups, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rBody io.Reader
	if body != "" {
		rBody = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rBody)
	if user != "" {
		req.Header.Set("X-authentik-username", user)
	}
	if groups != "" {
		req.Header.Set("X-authentik-groups", groups)
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-Spawnery-UI", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestMeReturnsAccessibleNetworksOnly(t *testing.T) {
	f := newTestFixture(t,
		makeNetwork("net-a", "alpha", true),
		makeNetwork("net-b", "beta", false),
	)

	rr := doReq(t, f.srv.Handler(), http.MethodGet, "/api/v1/me", "alice", "net-a-only", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		User     string          `json:"user"`
		Groups   []string        `json:"groups"`
		Networks []NetworkAccess `json:"networks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.User != "alice" {
		t.Fatalf("user = %q, want alice", resp.User)
	}
	if len(resp.Networks) != 1 {
		t.Fatalf("networks = %+v, want 1 (net-a only)", resp.Networks)
	}
	if resp.Networks[0].Namespace != "net-a" || !resp.Networks[0].ExecuteEnabled {
		t.Fatalf("network[0] = %+v, want net-a with executeEnabled=true", resp.Networks[0])
	}
	if len(resp.Networks[0].Capabilities) != 1 || resp.Networks[0].Capabilities[0] != RoleView {
		t.Fatalf("capabilities = %+v, want [view]", resp.Networks[0].Capabilities)
	}
}

func TestRoleEnforcementAcrossEndpoints(t *testing.T) {
	f := newTestFixture(t,
		makeNetwork("net-a", "alpha", true),
		makeServer("net-a", "lobby-1"),
		makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
	)

	type endpoint struct {
		name   string
		method string
		path   string
		body   string
		role   Role
	}
	cases := []endpoint{
		{"retire", http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/retire", "", RoleOperate},
		{"unretire", http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/unretire", "", RoleOperate},
		{"stop", http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/stop", "", RoleOperate},
		{"scale-post", http.MethodPost, "/api/v1/networks/net-a/groups/lobby/scale", `{"replicas":3,"durationSeconds":60}`, RoleOperate},
		{"scale-delete", http.MethodDelete, "/api/v1/networks/net-a/groups/lobby/scale", "", RoleOperate},
		{"member-start", http.MethodPost, "/api/v1/networks/net-a/groups/private/members", `{"key":"alice"}`, RoleOperate},
		{"member-delete", http.MethodDelete, "/api/v1/networks/net-a/groups/private/members/alice", "", RoleOperate},
		{"match-start", http.MethodPost, "/api/v1/networks/net-a/matches", `{"game":"duels"}`, RoleOperate},
		{"match-end", http.MethodDelete, "/api/v1/networks/net-a/matches/m-1", "", RoleOperate},
		{"logs", http.MethodGet, "/api/v1/networks/net-a/instances/lobby-1/logs", "", RoleLogs},
		{"forcestop", http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/forcestop", "", RoleConsole},
		{"console", http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/console", `{"command":"say hi"}`, RoleConsole},
	}

	groups := []struct {
		group string
		caps  map[Role]bool
	}{
		{"viewers", map[Role]bool{RoleView: true}},
		{"loggers", map[Role]bool{RoleView: true, RoleLogs: true}},
		{"operators", map[Role]bool{RoleView: true, RoleOperate: true}},
		{"consolers", map[Role]bool{RoleView: true, RoleLogs: true, RoleOperate: true, RoleConsole: true}},
		{"watchers", map[Role]bool{RoleView: true, RoleWatch: true}},
	}

	for _, ep := range cases {
		for _, g := range groups {
			t.Run(ep.name+"/"+g.group, func(t *testing.T) {
				rr := doReq(t, f.srv.Handler(), ep.method, ep.path, "alice", g.group, ep.body)
				if g.caps[ep.role] {
					if rr.Code != http.StatusOK {
						t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
					}
				} else {
					if rr.Code != http.StatusForbidden {
						t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
					}
				}
			})
		}
	}
}

func TestDeposedLeaderReturns503OnMutationsAndConsole(t *testing.T) {
	f := newTestFixture(t,
		makeNetwork("net-a", "alpha", true),
		makeServer("net-a", "lobby-1"),
		makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
	)
	f.lease.fresh = false

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/retire", ""},
		{http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/unretire", ""},
		{http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/stop", ""},
		{http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/forcestop", ""},
		{http.MethodPost, "/api/v1/networks/net-a/groups/lobby/scale", `{"replicas":3}`},
		{http.MethodDelete, "/api/v1/networks/net-a/groups/lobby/scale", ""},
		{http.MethodPost, "/api/v1/networks/net-a/groups/private/members", `{"key":"alice"}`},
		{http.MethodDelete, "/api/v1/networks/net-a/groups/private/members/alice", ""},
		{http.MethodPost, "/api/v1/networks/net-a/matches", `{"game":"duels"}`},
		{http.MethodDelete, "/api/v1/networks/net-a/matches/m-1", ""},
		{http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/console", `{"command":"say hi"}`},
	}

	for _, ep := range endpoints {
		rr := doReq(t, f.srv.Handler(), ep.method, ep.path, "alice", "consolers", ep.body)
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status = %d, want 503: %s", ep.method, ep.path, rr.Code, rr.Body.String())
		}
	}

	f.lease.fresh = true
	f.lease.confirmErr = errors.New("lost lease")
	for _, ep := range []struct{ path, body string }{
		{"/api/v1/networks/net-a/instances/lobby-1/forcestop", ""},
		{"/api/v1/networks/net-a/instances/lobby-1/console", `{"command":"say hi"}`},
	} {
		rr := doReq(t, f.srv.Handler(), http.MethodPost, ep.path, "alice", "consolers", ep.body)
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("Confirm error on %s: status = %d, want 503: %s", ep.path, rr.Code, rr.Body.String())
		}
	}
}

func TestForceStopRoutesServerAndProxyAndRecordsEvents(t *testing.T) {
	srvObj := makeServer("net-a", "lobby-1")
	proxyPod := makeManagedPod("net-a", "gateway-0", podspec.RoleProxy, corev1.PodRunning)
	f := newTestFixture(t,
		makeNetwork("net-a", "alpha", true),
		srvObj,
		proxyPod,
	)

	rr := doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/forcestop", "alice", "consolers", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("server forcestop status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if len(f.writer.forceStopCalls) != 1 || f.writer.forceStopCalls[0] != "net-a/lobby-1" {
		t.Fatalf("forceStopCalls = %v", f.writer.forceStopCalls)
	}

	f.writer.forceStopErr = agentserver.ErrNotAServer
	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/gateway-0/forcestop", "bob", "consolers", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("proxy forcestop status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if len(f.writer.forceStopProxyCalls) != 1 || f.writer.forceStopProxyCalls[0] != "net-a/gateway-0" {
		t.Fatalf("forceStopProxyCalls = %v", f.writer.forceStopProxyCalls)
	}

	f.writer.forceStopErr = agentserver.ErrNoSuchServer
	f.writer.forceStopProxyErr = agentserver.ErrNoSuchProxy
	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/ghost/forcestop", "bob", "consolers", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown forcestop status = %d, want 404: %s", rr.Code, rr.Body.String())
	}

	if len(f.recorder.events) != 2 {
		t.Fatalf("recorded events = %d, want 2", len(f.recorder.events))
	}
	if _, ok := f.recorder.events[0].regarding.(*spawneryv1alpha1.Server); !ok {
		t.Fatalf("event[0] regarding = %T, want *Server", f.recorder.events[0].regarding)
	}
	if f.recorder.events[0].eventType != corev1.EventTypeWarning || f.recorder.events[0].reason != "ForceStopped" ||
		f.recorder.events[0].note != "force-stopped by alice from the web console" {
		t.Fatalf("event[0] = %+v", f.recorder.events[0])
	}
	if _, ok := f.recorder.events[1].regarding.(*corev1.Pod); !ok {
		t.Fatalf("event[1] regarding = %T, want *Pod", f.recorder.events[1].regarding)
	}
	if f.recorder.events[1].eventType != corev1.EventTypeWarning || f.recorder.events[1].reason != "ForceStopped" ||
		f.recorder.events[1].note != "force-stopped by bob from the web console" {
		t.Fatalf("event[1] = %+v", f.recorder.events[1])
	}
}

func TestConsoleExecuteSwitchAndEvents(t *testing.T) {
	srvObj := makeServer("net-a", "lobby-1")
	srvPod := makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning)
	proxyPod := makeManagedPod("net-a", "gateway-0", podspec.RoleProxy, corev1.PodRunning)
	pendingPod := makeManagedPod("net-a", "lobby-2", podspec.RoleServer, corev1.PodPending)
	foreignPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "net-a", Name: "db-0"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}

	t.Run("execute disabled returns 403", func(t *testing.T) {
		f := newTestFixture(t, makeNetwork("net-a", "alpha", false), srvObj, srvPod)
		rr := doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/console",
			"alice", "consolers", `{"command":"say hi"}`)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "execute is not enabled on this network") {
			t.Fatalf("body = %q, want execute disabled message", rr.Body.String())
		}
	})

	t.Run("execute enabled sends command and records events on server and proxy", func(t *testing.T) {
		f := newTestFixture(t, makeNetwork("net-a", "alpha", true), srvObj, srvPod, proxyPod, pendingPod, foreignPod)

		rr := doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/console",
			"alice", "consolers", `{"command":"say hi\nstop"}`)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("bad command status = %d, want 400", rr.Code)
		}

		rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/db-0/console",
			"alice", "consolers", `{"command":"say hi"}`)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("foreign pod status = %d, want 404", rr.Code)
		}

		rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/lobby-2/console",
			"alice", "consolers", `{"command":"say hi"}`)
		if rr.Code != http.StatusConflict {
			t.Fatalf("pending pod status = %d, want 409", rr.Code)
		}

		rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/console",
			"alice", "consolers", `{"command":"/say hello"}`)
		if rr.Code != http.StatusOK {
			t.Fatalf("server console status = %d, want 200: %s", rr.Code, rr.Body.String())
		}

		rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/gateway-0/console",
			"bob", "consolers", `{"command":"velocity info"}`)
		if rr.Code != http.StatusOK {
			t.Fatalf("proxy console status = %d, want 200: %s", rr.Code, rr.Body.String())
		}

		if len(f.recorder.events) != 2 {
			t.Fatalf("recorded events = %d, want 2", len(f.recorder.events))
		}
		if _, ok := f.recorder.events[0].regarding.(*spawneryv1alpha1.Server); !ok {
			t.Fatalf("event[0] regarding = %T, want *Server", f.recorder.events[0].regarding)
		}
		if f.recorder.events[0].eventType != corev1.EventTypeNormal || f.recorder.events[0].reason != "CommandExecuted" ||
			f.recorder.events[0].note != "alice ran say hello from the web console" {
			t.Fatalf("event[0] = %+v", f.recorder.events[0])
		}
		if _, ok := f.recorder.events[1].regarding.(*corev1.Pod); !ok {
			t.Fatalf("event[1] regarding = %T, want *Pod", f.recorder.events[1].regarding)
		}
		if f.recorder.events[1].eventType != corev1.EventTypeNormal || f.recorder.events[1].reason != "CommandExecuted" ||
			f.recorder.events[1].note != "bob ran velocity info from the web console" {
			t.Fatalf("event[1] = %+v", f.recorder.events[1])
		}
	})
}

func TestScaleValidationAndPinningBelowMinReplicas(t *testing.T) {
	f := newTestFixture(t, makeNetwork("net-a", "alpha", false))

	rr := doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/groups/lobby/scale",
		"alice", "operators", `{"replicas":0,"durationSeconds":0}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("pin to 0 status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if f.writer.pinReplicas != 0 {
		t.Fatalf("pinReplicas = %d, want 0", f.writer.pinReplicas)
	}
	if !f.writer.pinExpiresAt.Equal(f.now.Add(time.Hour)) {
		t.Fatalf("pinExpiresAt = %v, want %v", f.writer.pinExpiresAt, f.now.Add(time.Hour))
	}

	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/groups/lobby/scale",
		"alice", "operators", `{"replicas":11,"durationSeconds":60}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("exceed max status = %d, want 400", rr.Code)
	}

	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/groups/lobby/scale",
		"alice", "operators", `{"replicas":3,"durationSeconds":604801}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("exceed duration status = %d, want 400", rr.Code)
	}
}

func TestMutationErrorMappings(t *testing.T) {
	f := newTestFixture(t, makeNetwork("net-a", "alpha", false))

	f.writer.retireApplied = false
	rr := doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/instances/lobby-1/retire", "alice", "operators", "")
	if rr.Code != http.StatusConflict {
		t.Fatalf("retire already retiring = %d, want 409", rr.Code)
	}

	f.writer.unretireErr = agentserver.ErrNotRetiring
	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/unretire", "alice", "operators", "")
	if rr.Code != http.StatusConflict {
		t.Fatalf("unretire not retiring = %d, want 409", rr.Code)
	}
	f.writer.unretireErr = agentserver.ErrServerStopping
	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/unretire", "alice", "operators", "")
	if rr.Code != http.StatusConflict {
		t.Fatalf("unretire stopping = %d, want 409", rr.Code)
	}

	f.writer.stopErr = agentserver.ErrNotAnInstance
	rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/servers/lobby-1/stop", "alice", "operators", "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("stop non-instance = %d, want 400", rr.Code)
	}

	for _, tc := range []struct {
		kind agentpb.RequestError_Reason
		want int
	}{
		{agentpb.RequestError_NOT_FOUND, http.StatusNotFound},
		{agentpb.RequestError_REFUSED, http.StatusBadRequest},
		{agentpb.RequestError_UNAVAILABLE, http.StatusServiceUnavailable},
	} {
		f.matches.startErr = &agentserver.MatchError{Kind: tc.kind, Message: "msg"}
		rr = doReq(t, f.srv.Handler(), http.MethodPost, "/api/v1/networks/net-a/matches", "alice", "operators", `{"game":"duels"}`)
		if rr.Code != tc.want {
			t.Fatalf("MatchError(%v) start = %d, want %d", tc.kind, rr.Code, tc.want)
		}
		f.matches.endErr = &agentserver.MatchError{Kind: tc.kind, Message: "msg"}
		rr = doReq(t, f.srv.Handler(), http.MethodDelete, "/api/v1/networks/net-a/matches/m-1", "alice", "operators", "")
		if rr.Code != tc.want {
			t.Fatalf("MatchError(%v) end = %d, want %d", tc.kind, rr.Code, tc.want)
		}
	}
}

func TestLogsEndpointStreamsLinesAndRejectsForeignPods(t *testing.T) {
	f := newTestFixture(t,
		makeNetwork("net-a", "alpha", false),
		makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "net-a", Name: "db-0"}},
	)

	rr := doReq(t, f.srv.Handler(), http.MethodGet, "/api/v1/networks/net-a/instances/lobby-1/logs?tail=50&previous=true",
		"alice", "loggers", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("logs status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if rr.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", rr.Header().Get("X-Accel-Buffering"))
	}
	body := rr.Body.String()
	if !strings.Contains(body, "event: line\ndata: {\"text\":\"line one\"}\n\n") ||
		!strings.Contains(body, "event: line\ndata: {\"text\":\"line two\"}\n\n") ||
		!strings.Contains(body, "event: end\n") {
		t.Fatalf("unexpected SSE body:\n%s", body)
	}

	rr = doReq(t, f.srv.Handler(), http.MethodGet, "/api/v1/networks/net-a/instances/db-0/logs", "alice", "loggers", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("foreign pod logs status = %d, want 404", rr.Code)
	}

	rr = doReq(t, f.srv.Handler(), http.MethodGet, "/api/v1/networks/net-a/instances/lobby-1/logs?tail=9999", "alice", "loggers", "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("out-of-range tail status = %d, want 400", rr.Code)
	}

	f.srv.logStreamer.active.Store(MaxLogStreams)
	defer f.srv.logStreamer.active.Store(0)
	rr = doReq(t, f.srv.Handler(), http.MethodGet, "/api/v1/networks/net-a/instances/lobby-1/logs", "alice", "loggers", "")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("exhausted logs status = %d, want 503: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("exhausted logs Content-Type = %q, want application/json", ct)
	}
}

func TestStaticUIAndUnknownAPIRoute(t *testing.T) {
	f := newTestFixture(t, makeNetwork("net-a", "alpha", false))

	rr := doReq(t, f.srv.Handler(), http.MethodGet, "/", "alice", "viewers", "")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Spawnery") {
		t.Fatalf("GET / = %d %q", rr.Code, rr.Body.String())
	}

	rr = doReq(t, f.srv.Handler(), http.MethodGet, "/api/v1/nonexistent", "alice", "viewers", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/nonexistent = %d, want 404", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("unknown api Content-Type = %q, want application/json", ct)
	}
}

func TestStartLifecycleClosesServingAndShutsDownStreams(t *testing.T) {
	f := newTestFixture(t,
		makeNetwork("net-a", "alpha", true),
		makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
	)
	if !f.srv.NeedLeaderElection() {
		t.Fatal("NeedLeaderElection() = false, want true")
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- f.srv.Start(ctx)
	}()

	select {
	case <-f.srv.Serving():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Serving()")
	}
	if f.srv.Addr() == "" {
		t.Fatal("Addr() is empty after Serving() closed")
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+f.srv.Addr()+"/api/v1/networks/net-a/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-authentik-username", "alice")
	req.Header.Set("X-authentik-groups", "viewers")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events status = %d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "event: snapshot" {
		t.Fatalf("first SSE line = %q, err = %v, want event: snapshot", line, err)
	}

	if err := f.stdin.Send(context.Background(), ManagedPod{
		Pod:       makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
		Role:      podspec.RoleServer,
		Container: podspec.ContainerName,
	}, "say test"); err != nil {
		t.Fatalf("stdin.Send: %v", err)
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Start did not shut down promptly with active SSE stream")
	}

	err = f.stdin.Send(context.Background(), ManagedPod{
		Pod:       makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
		Role:      podspec.RoleServer,
		Container: podspec.ContainerName,
	}, "say after")
	if !errors.Is(err, ErrStdinPoolClosed) {
		t.Fatalf("stdin.Send after shutdown = %v, want ErrStdinPoolClosed", err)
	}
}
