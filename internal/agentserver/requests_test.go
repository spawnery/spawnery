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

package agentserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/netstate"
)

func noPending(string) int32 { return 0 }

func networkWith(players []*agentpb.RosterEntry, servers []*agentpb.ServerState) *agentpb.NetworkState {
	return &agentpb.NetworkState{Players: players, Servers: servers}
}

func TestATargetThisNetworkDoesNotHaveIsNotFound(t *testing.T) {
	state := networkWith(
		[]*agentpb.RosterEntry{{Uuid: "u-alice", Name: "alice", Server: "lobby-a"}},
		[]*agentpb.ServerState{{Name: "lobby-a", Group: "lobby", Registered: true}},
	)

	if _, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Server{Server: "somebody-elses-server"},
	}, "", noPending); ok {
		t.Error("a server this network does not have resolved anyway")
	}
}

// connectFixture is a namespace with an on-demand group and three of its
// members -- one running, one still starting, one in another namespace -- next
// to an ordinary group, and a player on a proxy's roster.
func connectFixture(t *testing.T) (
	ask func(grpcauth.Identity, *agentpb.ConnectRequest) *agentpb.CloudResponse,
	named func(string) *agentpb.ConnectRequest,
	proxy, backend grpcauth.Identity,
) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	maxInstances := int32(10)
	group := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers", Namespace: "ns"},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			Type: spawneryv1alpha1.ServerGroupOnDemand, MaxInstances: &maxInstances,
		},
	}
	member := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers-c0ffee", Namespace: "ns"},
		Spec: spawneryv1alpha1.ServerSpec{
			GroupRef: spawneryv1alpha1.ObjectRef{Name: "private-servers"},
			Key:      "c0ffee",
		},
		Status: spawneryv1alpha1.ServerStatus{Phase: "Ready", Slots: 4, Registered: true},
	}
	elsewhere := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "other-secret", Namespace: "other"},
		Spec: spawneryv1alpha1.ServerSpec{
			GroupRef: spawneryv1alpha1.ObjectRef{Name: "private-servers"},
			Key:      "secret",
		},
		Status: spawneryv1alpha1.ServerStatus{Phase: "Ready", Slots: 4, Registered: true},
	}
	starting := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers-d00d", Namespace: "ns"},
		Spec: spawneryv1alpha1.ServerSpec{
			GroupRef: spawneryv1alpha1.ObjectRef{Name: "private-servers"},
			Key:      "d00d",
		},
		Status: spawneryv1alpha1.ServerStatus{Phase: "Starting", Slots: 4, Registered: false},
	}
	lobby := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerGroupSpec{Type: spawneryv1alpha1.ServerGroupEphemeral},
	}
	lobbyC := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby-c", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "lobby"}},
		Status:     spawneryv1alpha1.ServerStatus{Phase: "Ready", Slots: 100, Registered: true},
	}
	ordinary := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby-b", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "lobby"}},
		Status:     spawneryv1alpha1.ServerStatus{Phase: "Ready", Slots: 100, Registered: false},
	}
	registry := agent.New(time.Now, time.Minute)
	registry.Connect("proxy-a", agent.RoleProxy)
	if err := registry.ReportRoster("proxy-a", "ns", []agent.RosterEntry{
		{UUID: "u-alice", Name: "alice", Server: "lobby-a"},
	}); err != nil {
		t.Fatalf("ReportRoster: %v", err)
	}
	s := &Server{
		opts: Options{
			Agents:  registry,
			Proxies: stubFleet{},
			State: netstate.Source{
				Reader: fake.NewClientBuilder().WithScheme(scheme).
					WithStatusSubresource(&spawneryv1alpha1.Server{}).
					WithObjects(group, member, starting, elsewhere, lobby, lobbyC, ordinary).Build(),
				Agents: registry,
			},
		},
		requestRate: newRequestLimiter(time.Now),
	}
	ask = func(id grpcauth.Identity, target *agentpb.ConnectRequest) *agentpb.CloudResponse {
		target.PlayerUuid = "u-alice"
		return s.answerCloudRequest(context.Background(), logr.Discard(), id, &agentpb.CloudRequest{
			Id:      1,
			Request: &agentpb.CloudRequest_Connect{Connect: target},
		})
	}
	named = func(server string) *agentpb.ConnectRequest {
		return &agentpb.ConnectRequest{Target: &agentpb.ConnectRequest_Server{Server: server}}
	}
	proxy = grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy}
	backend = grpcauth.Identity{Namespace: "ns", PodName: "lobby-a", PodUID: "pod-a", Role: agent.RoleServer}
	return
}

func TestAConnectResolvesAgainstThePictureOfWhoAsked(t *testing.T) {
	ask, named, proxy, backend := connectFixture(t)

	if got := ask(proxy, named("private-servers-c0ffee")); !got.GetConnect().GetOrdered() {
		t.Errorf("proxy's response = %+v, want the move ordered", got)
	}

	got := ask(backend, named("private-servers-c0ffee"))
	if got.GetError().GetReason() != agentpb.RequestError_REFUSED {
		t.Errorf("backend naming a private server: response = %+v, want REFUSED", got)
	}
	if !strings.Contains(got.GetError().GetMessage(), "proxy") {
		t.Errorf("message = %q, want it to say a private server is addressed through a proxy",
			got.GetError().GetMessage())
	}

	for name, target := range map[string]*agentpb.ConnectRequest{
		"a server that does not exist":        named("private-servers-nobody"),
		"a group that does not exist":         {Target: &agentpb.ConnectRequest_Group{Group: "nobody"}},
		"a private server of another network": named("other-secret"),
		"an ordinary server, unregistered":    named("lobby-b"),
	} {
		got := ask(backend, target)
		if got.GetError().GetReason() != agentpb.RequestError_NOT_FOUND {
			t.Errorf("backend naming %s: response = %+v, want NOT_FOUND", name, got)
		}
	}
}

func TestAPrivateServerNotYetRunningIsStillAddressedThroughAProxy(t *testing.T) {
	ask, named, proxy, backend := connectFixture(t)

	if got := ask(proxy, named("private-servers-d00d")); got.GetError().GetReason() != agentpb.RequestError_NOT_FOUND {
		t.Errorf("proxy naming a private server not yet registered: response = %+v, want NOT_FOUND", got)
	}

	got := ask(backend, named("private-servers-d00d"))
	if got.GetError().GetReason() != agentpb.RequestError_REFUSED {
		t.Fatalf("backend naming a private server not yet registered: response = %+v, want REFUSED", got)
	}
	for _, want := range []string{"proxy", "running"} {
		if !strings.Contains(got.GetError().GetMessage(), want) {
			t.Errorf("message = %q, want it to mention %q", got.GetError().GetMessage(), want)
		}
	}
}

func TestAGroupTargetNeverOpensAPrivateServer(t *testing.T) {
	ask, _, proxy, backend := connectFixture(t)
	onDemand := &agentpb.ConnectRequest{Target: &agentpb.ConnectRequest_Group{Group: "private-servers"}}

	for name, id := range map[string]grpcauth.Identity{"proxy": proxy, "backend": backend} {
		got := ask(id, onDemand)
		if got.GetError().GetReason() != agentpb.RequestError_REFUSED {
			t.Errorf("%s naming an on-demand group: response = %+v, want REFUSED", name, got)
			continue
		}
		if !strings.Contains(got.GetError().GetMessage(), "by name") {
			t.Errorf("%s: message = %q, want it to say the members are addressed by name",
				name, got.GetError().GetMessage())
		}
	}

	got := ask(proxy, &agentpb.ConnectRequest{Target: &agentpb.ConnectRequest_Group{Group: "lobby"}})
	if !got.GetConnect().GetOrdered() || got.GetConnect().GetTarget() != "lobby-c" {
		t.Errorf("proxy naming an ordinary group: response = %+v, want a move to lobby-c", got)
	}
}

// routedGroupFixture is a group of the given strategy with two registered
// servers of 10 slots and the given playable slots, lobby-a holding the given
// players and lobby-b none, and ten players on a proxy's roster elsewhere.
// connect asks a proxy's move of one of them to the group and returns the
// target.
func routedGroupFixture(t *testing.T, strategy spawneryv1alpha1.RoutingStrategy, onA, playable int32) (
	connect func(player string) string,
	players []string,
	s *Server,
) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	group := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: "ns"},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			Type:    spawneryv1alpha1.ServerGroupEphemeral,
			Routing: &spawneryv1alpha1.ServerRoutingSpec{Strategy: strategy},
		},
	}
	member := func(name string, players int32) *spawneryv1alpha1.Server {
		return &spawneryv1alpha1.Server{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "lobby"}},
			Status: spawneryv1alpha1.ServerStatus{
				Phase: "Ready", Players: players, Slots: 10, PlayableSlots: playable, Registered: true,
				PodUID: "pod-" + name,
			},
		}
	}

	registry := agent.New(time.Now, time.Minute)
	registry.Connect("proxy-a", agent.RoleProxy)
	var roster []agent.RosterEntry
	for i := range 10 {
		uuid := fmt.Sprintf("u-%d", i)
		players = append(players, uuid)
		roster = append(roster, agent.RosterEntry{UUID: uuid, Name: fmt.Sprintf("p%d", i), Server: "hub-a"})
	}
	if err := registry.ReportRoster("proxy-a", "ns", roster); err != nil {
		t.Fatalf("ReportRoster: %v", err)
	}

	clock := func() time.Time { return time.Unix(1000, 0) }
	s = &Server{
		opts: Options{
			Agents:  registry,
			Proxies: stubFleet{},
			State: netstate.Source{
				Reader: fake.NewClientBuilder().WithScheme(scheme).
					WithObjects(group, member("lobby-a", onA), member("lobby-b", 0)).Build(),
				Agents: registry,
			},
			Clock: clock,
		},
		requestRate: newRequestLimiter(clock),
		pending:     newPendingMoves(clock, 15*time.Second),
	}
	proxy := grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy}
	connect = func(player string) string {
		got := s.answerCloudRequest(context.Background(), logr.Discard(), proxy, &agentpb.CloudRequest{
			Id: 1,
			Request: &agentpb.CloudRequest_Connect{Connect: &agentpb.ConnectRequest{
				PlayerUuid: player,
				Target:     &agentpb.ConnectRequest_Group{Group: "lobby"},
			}},
		})
		if !got.GetConnect().GetOrdered() {
			t.Errorf("connect %s: response = %+v, want a move ordered", player, got)
		}
		return got.GetConnect().GetTarget()
	}
	return connect, players, s
}

func TestAPartyConnectedToAFillGroupNeverPassesMaxPlayers(t *testing.T) {
	connect, party, _ := routedGroupFixture(t, spawneryv1alpha1.RoutingFill, 7, 8)

	onServer := map[string]int{"lobby-a": 7, "lobby-b": 0}
	var targets []string
	for _, player := range party {
		target := connect(player)
		targets = append(targets, target)
		onServer[target]++
	}

	if targets[0] != "lobby-a" {
		t.Errorf("first target = %q, want lobby-a, the fuller server below its line", targets[0])
	}
	for name, n := range onServer {
		if n > 10 {
			t.Errorf("%s holds %d after the party, past its 10 slots; targets were %v", name, n, targets)
		}
	}
}

func TestTwoSessionsConnectingAtOnceCannotBothTakeTheLastSeat(t *testing.T) {
	connect, party, s := routedGroupFixture(t, spawneryv1alpha1.RoutingFill, 9, 0)

	chosen, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.pending.afterChoose = func() {
		once.Do(func() {
			close(chosen)
			<-release
		})
	}

	targets := make([]string, 2)
	var first, second sync.WaitGroup
	first.Add(1)
	go func() { defer first.Done(); targets[0] = connect(party[0]) }()
	select {
	case <-chosen:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the first connect never reached the tally")
	}
	second.Add(1)
	secondDone := make(chan struct{})
	go func() { defer second.Done(); defer close(secondDone); targets[1] = connect(party[1]) }()
	// Long enough for the second connect to finish if nothing holds it back;
	// with the tally locked it cannot, and the wait only delays the test.
	select {
	case <-secondDone:
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	first.Wait()
	second.Wait()

	onA := 9
	for _, target := range targets {
		if target == "lobby-a" {
			onA++
		}
	}
	if onA > 10 {
		t.Errorf("lobby-a holds %d, past its 10 slots, while lobby-b was empty; targets were %v", onA, targets)
	}
}

func TestASpreadGroupStillPicksTheMostFreeSlots(t *testing.T) {
	connect, party, _ := routedGroupFixture(t, spawneryv1alpha1.RoutingSpread, 7, 8)

	for _, player := range party {
		if got := connect(player); got != "lobby-b" {
			t.Errorf("connect %s: target = %q, want lobby-b, which has 8 free playable slots to lobby-a's 1",
				player, got)
		}
	}
}

func TestAnUnregisteredTargetIsRefusedEvenThoughItExists(t *testing.T) {
	state := networkWith(nil,
		[]*agentpb.ServerState{{Name: "lobby-a", Group: "lobby", Registered: false}},
	)

	if _, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Server{Server: "lobby-a"},
	}, "", noPending); ok {
		t.Error("an unregistered server was accepted as a move target")
	}
}

func TestAGroupTargetPicksTheServerWithTheMostRoom(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "lobby-a", Group: "lobby", Players: 90, Slots: 100, Registered: true},
		{Name: "lobby-b", Group: "lobby", Players: 10, Slots: 100, Registered: true},
		// Another group's emptier server must not win.
		{Name: "arena-a", Group: "arena", Players: 0, Slots: 100, Registered: true},
	})

	got, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Group{Group: "lobby"},
	}, "", noPending)

	if !ok || got != "lobby-b" {
		t.Errorf("target = %q ok=%v, want lobby-b: a group means wherever that group has room", got, ok)
	}
}

func TestAGroupWithNoRegisteredServerResolvesToNothing(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "lobby-a", Group: "lobby", Registered: false},
	})

	if _, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Group{Group: "lobby"},
	}, "", noPending); ok {
		t.Error("a group whose every server is unroutable resolved to one anyway")
	}
}

func TestRequestsPastTheBurstAreRefused(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRequestLimiter(func() time.Time { return now })

	for i := 0; i < RequestBurst; i++ {
		if !l.allow("pod-a", agent.RoleServer) {
			t.Fatalf("request %d of the burst was refused", i+1)
		}
	}
	if l.allow("pod-a", agent.RoleServer) {
		t.Error("a request past the burst was allowed")
	}
}

func TestOnePodsBurstIsNotAnothersOnesBudget(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRequestLimiter(func() time.Time { return now })

	for i := 0; i < RequestBurst+2; i++ {
		l.allow("noisy", agent.RoleServer)
	}

	if !l.allow("quiet", agent.RoleServer) {
		t.Error("one pod exhausting its budget refused another pod's first request")
	}
}

// Verbs that answer off the session loop get a goroutine each, but only once
// the limiter has admitted them: a refused one is answered on the loop, with
// the same answer an inline verb gets, and never reaches the mailbox.
func TestAnOffLoopRequestPastTheBudgetIsRefusedOnTheLoop(t *testing.T) {
	now := time.Unix(1000, 0)
	s := &Server{requestRate: newRequestLimiter(func() time.Time { return now })}
	backend := grpcauth.Identity{Namespace: "ns", PodName: "lobby-a", PodUID: "pod-a", Role: agent.RoleServer}
	proxy := grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy}
	for range RequestBurst {
		s.requestRate.allow(backend.PodUID, backend.Role)
	}
	for range ProxyRequestBurst {
		s.requestRate.allow(proxy.PodUID, proxy.Role)
	}
	ctx := context.Background()
	inline := s.answerCloudRequest(ctx, logr.Discard(), backend, &agentpb.CloudRequest{Id: 1}).GetError()
	if inline.GetReason() != agentpb.RequestError_RATE_LIMITED {
		t.Fatalf("inline answer past the budget = %v, want RATE_LIMITED", inline)
	}

	offLoop := func() []*agentpb.CloudRequest {
		return []*agentpb.CloudRequest{
			{Request: &agentpb.CloudRequest_ListRestorePoints{ListRestorePoints: &agentpb.ListRestorePointsRequest{Group: "g", Key: "k"}}},
			{Request: &agentpb.CloudRequest_RestoreWorld{RestoreWorld: &agentpb.RestoreWorldRequest{Group: "g", Key: "k", Generation: 1}}},
		}
	}
	check := func(who string, id uint64, got *agentpb.CloudResponse) {
		t.Helper()
		if got == nil {
			t.Fatalf("%s request %d past the budget was not answered on the loop", who, id)
		}
		if got.GetId() != id || got.GetError().GetReason() != inline.GetReason() ||
			got.GetError().GetMessage() != inline.GetMessage() {
			t.Fatalf("%s request %d: answer = %v, want id %d and the inline refusal %v", who, id, got, id, inline)
		}
	}

	box := newMailbox()
	var id uint64
	for range 2 * mailboxSize {
		for _, req := range offLoop() {
			id++
			req.Id = id
			answer := s.handle(ctx, logr.Discard(), backend,
				&agentpb.ServerMessage{Message: &agentpb.ServerMessage_CloudRequest{CloudRequest: req}}, box)
			check("server", id, answer.GetCloudResponse())
		}
		for _, req := range append(offLoop(), &agentpb.CloudRequest{
			Request: &agentpb.CloudRequest_Execute{Execute: &agentpb.ExecuteRequest{Command: "list"}},
		}) {
			id++
			req.Id = id
			answer := s.handleProxy(ctx, logr.Discard(), proxy,
				&agentpb.ProxyMessage{Message: &agentpb.ProxyMessage_CloudRequest{CloudRequest: req}}, box)
			check("proxy", id, answer.GetCloudResponse())
		}
	}
	if n := len(box.ch); n != 0 {
		t.Errorf("%d answers in the mailbox, want none: every request was refused on the loop", n)
	}
}

// An admitted off-loop request spends one token, not one when admitted and
// another when answered.
func TestAnAdmittedOffLoopRequestSpendsOneToken(t *testing.T) {
	now := time.Unix(1000, 0)
	s := &Server{requestRate: newRequestLimiter(func() time.Time { return now })}
	proxy := grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy}
	box := newMailbox()
	ask := func(id uint64) *agentpb.OperatorToProxy {
		return s.handleProxy(context.Background(), logr.Discard(), proxy, &agentpb.ProxyMessage{
			Message: &agentpb.ProxyMessage_CloudRequest{CloudRequest: &agentpb.CloudRequest{
				Id: id, Request: &agentpb.CloudRequest_Execute{Execute: &agentpb.ExecuteRequest{}},
			}},
		}, box)
	}

	for i := range uint64(ProxyRequestBurst) {
		if answer := ask(i + 1); answer != nil {
			t.Fatalf("request %d of a burst of %d was answered on the loop: %v", i+1, ProxyRequestBurst, answer)
		}
	}
	for range ProxyRequestBurst {
		select {
		case got := <-box.ch:
			if got.GetError().GetReason() != agentpb.RequestError_REFUSED {
				t.Errorf("off-loop answer = %v, want the verb's own refusal of an empty command", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("an admitted request was never answered")
		}
	}
	if got := ask(ProxyRequestBurst + 1).GetCloudResponse().GetError().GetReason(); got != agentpb.RequestError_RATE_LIMITED {
		t.Errorf("request past the burst: reason = %v, want RATE_LIMITED", got)
	}
}

func TestTheBucketRefills(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRequestLimiter(func() time.Time { return now })
	for i := 0; i < RequestBurst; i++ {
		l.allow("pod-a", agent.RoleServer)
	}
	if l.allow("pod-a", agent.RoleServer) {
		t.Fatal("the bucket was not empty")
	}

	now = now.Add(RequestRefill)

	if !l.allow("pod-a", agent.RoleServer) {
		t.Error("a token did not come back after the refill interval")
	}
}

func TestAProxyMayAskMoreBackToBackThanAServer(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRequestLimiter(func() time.Time { return now })

	for i := 0; i < ProxyRequestBurst; i++ {
		if !l.allow("gateway", agent.RoleProxy) {
			t.Fatalf("request %d of a proxy's burst was refused", i+1)
		}
	}
	if l.allow("gateway", agent.RoleProxy) {
		t.Error("a request past a proxy's burst was allowed")
	}
}

func TestAProxysBucketRefillsFasterThanAServers(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRequestLimiter(func() time.Time { return now })
	for i := 0; i < ProxyRequestBurst; i++ {
		l.allow("gateway", agent.RoleProxy)
	}

	now = now.Add(ProxyRequestRefill)

	if !l.allow("gateway", agent.RoleProxy) {
		t.Error("a proxy's token did not come back after its refill interval")
	}
}

func TestRefilledBucketsAreSweptOnceTheMapIsFull(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newRequestLimiter(func() time.Time { return now })
	l.maxBuckets = 4
	for i := 0; i < 4; i++ {
		l.allow(fmt.Sprintf("pod-%d", i), agent.RoleServer)
	}
	// Refill everything, then a fifth pod arrives.
	now = now.Add(time.Duration(RequestBurst) * RequestRefill)
	l.allow("pod-4", agent.RoleServer)

	if got := len(l.buckets); got != 1 {
		t.Errorf("%d buckets after the sweep, want 1: the refilled ones are indistinguishable "+
			"from pods that never asked", got)
	}
	if _, ok := l.buckets["pod-4"]; !ok {
		t.Error("the pod that triggered the sweep lost its own bucket")
	}
}

func announcement(state string, attributes map[string]string) *agentpb.AnnounceRequest {
	return &agentpb.AnnounceRequest{State: state, Attributes: attributes}
}

func TestAnAnnouncementWithinItsBoundsIsAccepted(t *testing.T) {
	if message, ok := announcementRefusal(announcement("running",
		map[string]string{"map": "arena"})); !ok {
		t.Errorf("an ordinary announcement was refused: %s", message)
	}
	if _, ok := announcementRefusal(announcement("", nil)); !ok {
		t.Error("clearing a description was refused")
	}
}

func TestAStateLongerThanTheOperatorCarriesIsRefused(t *testing.T) {
	long := strings.Repeat("x", AnnounceMaxStateLength+1)

	message, ok := announcementRefusal(announcement(long, nil))
	if ok {
		t.Fatal("an oversized state was accepted")
	}
	if !strings.Contains(message, "64") {
		t.Errorf("refusal = %q, want it to name the bound", message)
	}
}

func TestMoreAttributesThanTheOperatorCarriesAreRefused(t *testing.T) {
	attributes := make(map[string]string)
	for i := 0; i <= AnnounceMaxAttributes; i++ {
		attributes[fmt.Sprintf("key-%d", i)] = "v"
	}

	if message, ok := announcementRefusal(announcement("", attributes)); ok {
		t.Error("too many attributes were accepted")
	} else if !strings.Contains(message, "attributes") {
		t.Errorf("refusal = %q, want it to name what was too many", message)
	}
}

func TestAnAttributeNameOrValueBeyondTheBoundIsRefused(t *testing.T) {
	if _, ok := announcementRefusal(announcement("",
		map[string]string{strings.Repeat("k", AnnounceMaxKeyLength+1): "v"})); ok {
		t.Error("an oversized attribute name was accepted")
	}
	message, ok := announcementRefusal(announcement("",
		map[string]string{"map": strings.Repeat("v", AnnounceMaxValueLength+1)}))
	if ok {
		t.Fatal("an oversized attribute value was accepted")
	}
	if !strings.Contains(message, `"map"`) {
		t.Errorf("refusal = %q, want it to name the attribute", message)
	}
}

func TestAnAttributeWithNoNameIsRefused(t *testing.T) {
	if _, ok := announcementRefusal(announcement("", map[string]string{"": "v"})); ok {
		t.Error("a nameless attribute was accepted")
	}
}

func TestAnAnnouncementIsStoredUnderTheIdentitysOwnName(t *testing.T) {
	registry := agent.New(time.Now, time.Second)
	registry.Connect("pod-a", agent.RoleServer)
	// Not New, which needs the fleets and certificates this verb never reaches.
	s := &Server{opts: Options{Agents: registry, Proxies: stubFleet{}}, requestRate: newRequestLimiter(time.Now)}

	response := s.answerCloudRequest(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "lobby-a", PodUID: "pod-a", Role: agent.RoleServer},
		&agentpb.CloudRequest{
			Id:      7,
			Request: &agentpb.CloudRequest_Announce{Announce: announcement("running", nil)},
		})

	if response.GetAnnounce() == nil {
		t.Fatalf("response = %+v, want an accepted announcement", response)
	}
	if response.GetId() != 7 {
		t.Errorf("id = %d, want the request's own", response.GetId())
	}
	if got := registry.Announcements("ns")["lobby-a"].State; got != "running" {
		t.Errorf("stored state = %q, want it under the identity's name", got)
	}
}

func TestAProxyAnnouncementIsRefusedRatherThanDropped(t *testing.T) {
	registry := agent.New(time.Now, time.Second)
	registry.Connect("proxy-a", agent.RoleProxy)
	s := &Server{opts: Options{Agents: registry, Proxies: stubFleet{}}, requestRate: newRequestLimiter(time.Now)}

	response := s.answerCloudRequest(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy},
		&agentpb.CloudRequest{
			Id:      1,
			Request: &agentpb.CloudRequest_Announce{Announce: announcement("running", nil)},
		})

	if response.GetError() == nil {
		t.Fatalf("response = %+v, want a refusal", response)
	}
	if response.GetError().GetReason() != agentpb.RequestError_REFUSED {
		t.Errorf("reason = %v, want REFUSED", response.GetError().GetReason())
	}
}

func TestAServerClosesItsOwnDoorAndNobodyElses(t *testing.T) {
	registry := agent.New(time.Now, time.Second)
	registry.Connect("pod-a", agent.RoleServer)
	registry.Connect("pod-b", agent.RoleServer)
	s := &Server{opts: Options{Agents: registry, Proxies: stubFleet{}}, requestRate: newRequestLimiter(time.Now)}

	response := s.answerCloudRequest(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "lobby-a", PodUID: "pod-a", Role: agent.RoleServer},
		&agentpb.CloudRequest{
			Id: 3,
			Request: &agentpb.CloudRequest_AcceptJoins{
				AcceptJoins: &agentpb.AcceptJoinsRequest{Accept: false},
			},
		})

	if response.GetAcceptJoins() == nil {
		t.Fatalf("response = %+v, want the door closed", response)
	}
	if registry.Lookup("pod-a").AcceptingJoins {
		t.Error("the door of the server that asked is still open")
	}
	if !registry.Lookup("pod-b").AcceptingJoins {
		t.Error("one server's request closed another server's door")
	}
}

type stateRecorder struct {
	stubFleet
	namespaces []string
}

func (r *stateRecorder) SendState(_ context.Context, namespace string) {
	r.namespaces = append(r.namespaces, namespace)
}

func TestADoorThatMovesReachesTheProxiesAtOnce(t *testing.T) {
	registry := agent.New(time.Now, time.Second)
	registry.Connect("pod-a", agent.RoleServer)
	proxies := &stateRecorder{}
	s := &Server{opts: Options{Agents: registry, Proxies: proxies}, requestRate: newRequestLimiter(time.Now)}
	id := grpcauth.Identity{Namespace: "ns", PodName: "lobby-a", PodUID: "pod-a", Role: agent.RoleServer}
	door := func(reqID uint64, accept bool) {
		response := s.answerCloudRequest(context.Background(), logr.Discard(), id, &agentpb.CloudRequest{
			Id:      reqID,
			Request: &agentpb.CloudRequest_AcceptJoins{AcceptJoins: &agentpb.AcceptJoinsRequest{Accept: accept}},
		})
		if response.GetAcceptJoins() == nil {
			t.Fatalf("response = %+v, want accepted", response)
		}
	}

	door(1, false)
	if len(proxies.namespaces) != 1 || proxies.namespaces[0] != "ns" {
		t.Fatalf("after closing: state pushes = %v, want one to ns", proxies.namespaces)
	}
	door(2, false)
	if len(proxies.namespaces) != 1 {
		t.Fatalf("a repeated close pushed again: %v", proxies.namespaces)
	}
	door(3, true)
	if len(proxies.namespaces) != 2 {
		t.Fatalf("after opening: state pushes = %v, want a second one", proxies.namespaces)
	}
}

func TestAServerSaysItsRoundIsOver(t *testing.T) {
	registry := agent.New(time.Now, time.Second)
	registry.Connect("pod-a", agent.RoleServer)
	s := &Server{opts: Options{Agents: registry, Proxies: stubFleet{}}, requestRate: newRequestLimiter(time.Now)}

	response := s.answerCloudRequest(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "arena-a", PodUID: "pod-a", Role: agent.RoleServer},
		&agentpb.CloudRequest{
			Id: 5,
			Request: &agentpb.CloudRequest_AcceptJoins{
				AcceptJoins: &agentpb.AcceptJoinsRequest{Accept: false, RoundEnded: true},
			},
		})

	if response.GetAcceptJoins() == nil {
		t.Fatalf("response = %+v, want the round recorded", response)
	}
	if !registry.Lookup("pod-a").RoundEnded {
		t.Error("the server said its round was over and the registry never heard it")
	}
}

func TestAProxyIsRefusedADoor(t *testing.T) {
	registry := agent.New(time.Now, time.Second)
	registry.Connect("proxy-a", agent.RoleProxy)
	s := &Server{opts: Options{Agents: registry, Proxies: stubFleet{}}, requestRate: newRequestLimiter(time.Now)}

	response := s.answerCloudRequest(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy},
		&agentpb.CloudRequest{
			Id: 4,
			Request: &agentpb.CloudRequest_AcceptJoins{
				AcceptJoins: &agentpb.AcceptJoinsRequest{Accept: false},
			},
		})

	if response.GetError() == nil ||
		response.GetError().GetReason() != agentpb.RequestError_REFUSED {
		t.Fatalf("response = %+v, want a refusal with a reason", response)
	}
}

func TestStartRefusesAnOnDemandGroupWithNoCeiling(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	unbounded := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers", Namespace: "ns"},
		Spec:       spawneryv1alpha1.ServerGroupSpec{Type: spawneryv1alpha1.ServerGroupOnDemand},
	}
	w := KubeWriter{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(unbounded).Build(),
		Clock:  time.Now,
	}

	_, err := w.StartServer(context.Background(), "ns", "private-servers", "c0ffee", nil)
	if !errors.Is(err, ErrNoCeiling) {
		t.Fatalf("err = %v, want ErrNoCeiling: an unbounded group started a member", err)
	}
	var srv spawneryv1alpha1.Server
	if err := w.Client.Get(context.Background(),
		client.ObjectKey{Namespace: "ns", Name: "private-servers-c0ffee"}, &srv); err == nil {
		t.Fatal("the member of an unbounded group was created anyway")
	}

	s := &Server{opts: Options{Writer: w}, requestRate: newRequestLimiter(time.Now)}
	resp := s.answerStartServer(context.Background(), logr.Discard(),
		grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy},
		7, &agentpb.StartServerRequest{Group: "private-servers", Key: "c0ffee"})
	if resp.GetError().GetReason() != agentpb.RequestError_REFUSED {
		t.Fatalf("reason = %v, want REFUSED", resp.GetError().GetReason())
	}
	if !strings.Contains(resp.GetError().GetMessage(), "no spec.maxInstances") {
		t.Errorf("message = %q, which does not say the group has no ceiling",
			resp.GetError().GetMessage())
	}
}

func TestAGroupTargetPicksByPlayableSeats(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "duels-a", Group: "duels", Players: 12, Slots: 100, PlayableSlots: 12, Registered: true},
		{Name: "duels-b", Group: "duels", Players: 20, Slots: 100, PlayableSlots: 24, Registered: true},
	})
	got, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Group{Group: "duels"},
	}, "", noPending)
	if !ok || got != "duels-b" {
		t.Errorf("target = %q ok=%v, want duels-b: duels-a is full at its playable seats", got, ok)
	}
}

func TestAPlayableFigureOfZeroReadsAsEverySeat(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "lobby-a", Group: "lobby", Players: 90, Slots: 100, PlayableSlots: 12, Registered: true},
		{Name: "lobby-b", Group: "lobby", Players: 50, Slots: 100, Registered: true},
	})
	got, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Group{Group: "lobby"},
	}, "", noPending)
	if !ok || got != "lobby-b" {
		t.Errorf("target = %q ok=%v, want lobby-b: an older status's 0 is all 100 seats", got, ok)
	}
}

func TestAGroupWhoseServersAreAllFullStillResolves(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "duels-a", Group: "duels", Players: 14, Slots: 100, PlayableSlots: 12, Registered: true},
	})
	if got, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Group{Group: "duels"},
	}, "", noPending); !ok || got != "duels-a" {
		t.Errorf("target = %q ok=%v, want duels-a: full is not unroutable", got, ok)
	}
}

func TestAGroupTargetPassesOverAClosedDoor(t *testing.T) {
	for _, strategy := range []agentpb.GroupState_RoutingStrategy{
		agentpb.GroupState_ROUTING_SPREAD, agentpb.GroupState_ROUTING_FILL,
	} {
		state := &agentpb.NetworkState{
			Groups: []*agentpb.GroupState{{Name: "lobby", RoutingStrategy: strategy}},
			Servers: []*agentpb.ServerState{
				{Name: "lobby-a", Group: "lobby", Players: 5, Slots: 10, Number: 1, Registered: true, JoinsClosed: true},
				{Name: "lobby-b", Group: "lobby", Players: 0, Slots: 10, Number: 2, Registered: true, JoinsClosed: true},
				{Name: "lobby-c", Group: "lobby", Players: 1, Slots: 10, Number: 3, Registered: true},
			},
		}
		got, ok := resolveTarget(state, &agentpb.ConnectRequest{
			Target: &agentpb.ConnectRequest_Group{Group: "lobby"},
		}, "", noPending)
		if !ok || got != "lobby-c" {
			t.Errorf("%v: target = %q ok=%v, want lobby-c, the only member whose door is open", strategy, got, ok)
		}
	}
}

func TestAGroupWhoseEveryDoorIsClosedResolvesToNothing(t *testing.T) {
	for _, strategy := range []agentpb.GroupState_RoutingStrategy{
		agentpb.GroupState_ROUTING_SPREAD, agentpb.GroupState_ROUTING_FILL,
	} {
		state := &agentpb.NetworkState{
			Groups: []*agentpb.GroupState{{Name: "lobby", RoutingStrategy: strategy}},
			Servers: []*agentpb.ServerState{
				{Name: "lobby-a", Group: "lobby", Slots: 10, Registered: true, JoinsClosed: true},
				{Name: "lobby-b", Group: "lobby", Slots: 10, Registered: true, JoinsClosed: true},
			},
		}
		if got, ok := resolveTarget(state, &agentpb.ConnectRequest{
			Target: &agentpb.ConnectRequest_Group{Group: "lobby"},
		}, "", noPending); ok {
			t.Errorf("%v: target = %q, want nothing: every member has closed its door", strategy, got)
		}
	}
}

func TestANamedServerWithAClosedDoorStillResolves(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "lobby-a", Group: "lobby", Slots: 10, Registered: true, JoinsClosed: true},
	})
	got, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Server{Server: "lobby-a"},
	}, "", noPending)
	if !ok || got != "lobby-a" {
		t.Errorf("target = %q ok=%v, want lobby-a: a send by name lands behind a closed door", got, ok)
	}
}

func TestAConnectToAGroupWhoseEveryDoorIsClosedIsUnavailable(t *testing.T) {
	for _, strategy := range []spawneryv1alpha1.RoutingStrategy{
		spawneryv1alpha1.RoutingSpread, spawneryv1alpha1.RoutingFill,
	} {
		_, players, s := routedGroupFixture(t, strategy, 3, 0)
		for _, pod := range []string{"pod-lobby-a", "pod-lobby-b"} {
			s.opts.Agents.Connect(pod, agent.RoleServer)
			if _, err := s.opts.Agents.ReportAcceptJoins(pod, "ns", false, false); err != nil {
				t.Fatalf("ReportAcceptJoins %s: %v", pod, err)
			}
		}

		got := s.answerCloudRequest(context.Background(), logr.Discard(),
			grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy},
			&agentpb.CloudRequest{
				Id: 1,
				Request: &agentpb.CloudRequest_Connect{Connect: &agentpb.ConnectRequest{
					PlayerUuid: players[0],
					Target:     &agentpb.ConnectRequest_Group{Group: "lobby"},
				}},
			})
		if got.GetError().GetReason() != agentpb.RequestError_UNAVAILABLE {
			t.Errorf("%s: response = %+v, want UNAVAILABLE: the group is there, its doors are shut", strategy, got)
		}
		for _, want := range []string{"lobby", "closed its door"} {
			if !strings.Contains(got.GetError().GetMessage(), want) {
				t.Errorf("%s: message = %q, want it to mention %q", strategy, got.GetError().GetMessage(), want)
			}
		}
	}
}

func TestAPlayerOnAClosedMemberStaysPickableForThemAlone(t *testing.T) {
	for _, strategy := range []agentpb.GroupState_RoutingStrategy{
		agentpb.GroupState_ROUTING_SPREAD, agentpb.GroupState_ROUTING_FILL,
	} {
		state := &agentpb.NetworkState{
			Groups: []*agentpb.GroupState{{Name: "lobby", RoutingStrategy: strategy}},
			Servers: []*agentpb.ServerState{
				{Name: "lobby-a", Group: "lobby", Players: 5, Slots: 10, Number: 1, Registered: true, JoinsClosed: true},
				{Name: "lobby-b", Group: "lobby", Players: 5, Slots: 10, Number: 2, Registered: true},
			},
		}
		group := &agentpb.ConnectRequest{Target: &agentpb.ConnectRequest_Group{Group: "lobby"}}

		if got, ok := resolveTarget(state, group, "lobby-a", noPending); !ok || got != "lobby-a" {
			t.Errorf("%v, player on lobby-a: target = %q ok=%v, want lobby-a, where they already are", strategy, got, ok)
		}
		if got, ok := resolveTarget(state, group, "hub-a", noPending); !ok || got != "lobby-b" {
			t.Errorf("%v, player elsewhere: target = %q ok=%v, want lobby-b, past lobby-a's closed door", strategy, got, ok)
		}
	}
}

func TestAPlayerInAGroupWhoseEveryDoorIsClosedIsAlreadyThere(t *testing.T) {
	for _, strategy := range []spawneryv1alpha1.RoutingStrategy{
		spawneryv1alpha1.RoutingSpread, spawneryv1alpha1.RoutingFill,
	} {
		_, players, s := routedGroupFixture(t, strategy, 3, 0)
		if err := s.opts.Agents.ReportRoster("proxy-a", "ns", []agent.RosterEntry{
			{UUID: players[0], Name: "p0", Server: "lobby-a"},
		}); err != nil {
			t.Fatalf("ReportRoster: %v", err)
		}
		for _, pod := range []string{"pod-lobby-a", "pod-lobby-b"} {
			s.opts.Agents.Connect(pod, agent.RoleServer)
			if _, err := s.opts.Agents.ReportAcceptJoins(pod, "ns", false, false); err != nil {
				t.Fatalf("ReportAcceptJoins %s: %v", pod, err)
			}
		}

		got := s.answerCloudRequest(context.Background(), logr.Discard(),
			grpcauth.Identity{Namespace: "ns", PodName: "gateway-0", PodUID: "proxy-a", Role: agent.RoleProxy},
			&agentpb.CloudRequest{
				Id: 1,
				Request: &agentpb.CloudRequest_Connect{Connect: &agentpb.ConnectRequest{
					PlayerUuid: players[0],
					Target:     &agentpb.ConnectRequest_Group{Group: "lobby"},
				}},
			})
		if !got.GetConnect().GetAlreadyThere() || got.GetConnect().GetTarget() != "lobby-a" {
			t.Errorf("%s: response = %+v, want already there on lobby-a", strategy, got)
		}
	}
}

func TestOnlyAGroupWithEveryRegisteredDoorClosedReadsAsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		servers []*agentpb.ServerState
		current string
		want    bool
	}{
		"every registered member closed": {[]*agentpb.ServerState{
			{Name: "lobby-a", Group: "lobby", Registered: true, JoinsClosed: true},
			{Name: "lobby-b", Group: "lobby", Registered: false},
		}, "hub-a", true},
		"one member open": {[]*agentpb.ServerState{
			{Name: "lobby-a", Group: "lobby", Registered: true, JoinsClosed: true},
			{Name: "lobby-b", Group: "lobby", Registered: true},
		}, "", false},
		"no registered member": {[]*agentpb.ServerState{
			{Name: "lobby-a", Group: "lobby", Registered: false, JoinsClosed: true},
		}, "", false},
		"only another group's members": {[]*agentpb.ServerState{
			{Name: "arena-a", Group: "arena", Registered: true, JoinsClosed: true},
		}, "", false},
		"every member closed, the player on one of them": {[]*agentpb.ServerState{
			{Name: "lobby-a", Group: "lobby", Registered: true, JoinsClosed: true},
			{Name: "lobby-b", Group: "lobby", Registered: true, JoinsClosed: true},
		}, "lobby-b", false},
	} {
		if got := everyDoorClosed(networkWith(nil, tc.servers), "lobby", tc.current); got != tc.want {
			t.Errorf("%s: everyDoorClosed = %v, want %v", name, got, tc.want)
		}
	}
}

func TestAmongFullRoundsAGroupTargetPicksOneWithRoomLeft(t *testing.T) {
	state := networkWith(nil, []*agentpb.ServerState{
		{Name: "duels-a", Group: "duels", Players: 16, Slots: 16, PlayableSlots: 12, Registered: true},
		{Name: "duels-b", Group: "duels", Players: 12, Slots: 16, PlayableSlots: 12, Registered: true},
	})
	got, ok := resolveTarget(state, &agentpb.ConnectRequest{
		Target: &agentpb.ConnectRequest_Group{Group: "duels"},
	}, "", noPending)
	if !ok || got != "duels-b" {
		t.Errorf("target = %q ok=%v, want duels-b: duels-a is at its hard limit", got, ok)
	}
}

func TestTheLoserOfACreateRaceIsAnsweredWithTheWinnersValues(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("scheme: %v", err)
	}
	heap := resource.MustParse("5Gi")
	winner := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers-c0ffee", Namespace: "ns"},
		Spec: spawneryv1alpha1.ServerSpec{
			GroupRef: spawneryv1alpha1.ObjectRef{Name: "private-servers"},
			Key:      "c0ffee",
			Resources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("7Gi")},
			},
			Heap: &heap,
		},
	}
	w := KubeWriter{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(winner).Build()}

	got, err := w.occupant(context.Background(), "ns", "private-servers-c0ffee", "private-servers", "c0ffee")
	if err != nil {
		t.Fatalf("occupant: %v", err)
	}
	if !got.AlreadyRunning || got.Resources.GetMemoryLimit() != "7Gi" || got.Resources.GetHeap() != "5Gi" {
		t.Errorf("got %+v, want already running with memory limit 7Gi and heap 5Gi", got)
	}
}
