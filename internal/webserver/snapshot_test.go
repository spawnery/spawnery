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
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/netstatus"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1 to scheme: %v", err)
	}
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add spawnery to scheme: %v", err)
	}
	return scheme
}

type countingMetrics struct {
	calls atomic.Int32
	usage map[string]netstatus.Usage
	err   error
	gate  chan struct{}
	enter chan struct{}
}

func (m *countingMetrics) PodUsage(ctx context.Context, _ string) (map[string]netstatus.Usage, error) {
	m.calls.Add(1)
	if m.enter != nil {
		select {
		case m.enter <- struct{}{}:
		default:
		}
	}
	if m.gate != nil {
		select {
		case <-m.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return m.usage, m.err
}

func testPod(ns, name, role, group, uid, node string, created time.Time) *corev1.Pod {
	containerName := "minecraft"
	if role == podspec.RoleProxy {
		containerName = podspec.ProxyContainerName
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         ns,
			UID:               k8stypes.UID(uid),
			CreationTimestamp: metav1.NewTime(created),
			Labels: map[string]string{
				podspec.LabelManagedBy: podspec.ManagedByValue,
				podspec.LabelRole:      role,
				podspec.LabelGroup:     group,
			},
		},
		Spec: corev1.PodSpec{
			NodeName: node,
			Containers: []corev1.Container{{
				Name: containerName,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("2Gi"),
					},
				},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{{
				Type:   corev1.PodReady,
				Status: corev1.ConditionTrue,
			}},
		},
	}
}

func TestSnapshotMergesFleetStateMetricsHeapMatchesAndPlayers(t *testing.T) {
	const ns = "survival-net"
	now := time.Unix(20_000, 0).UTC()
	clock := func() time.Time { return now }

	pinnedUntil := metav1.NewTime(now.Add(30 * time.Minute))
	netObj := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: ns},
		Spec: spawneryv1alpha1.NetworkSpec{
			ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"},
			Commands:            &spawneryv1alpha1.NetworkCommands{Execute: true},
			Voice:               &spawneryv1alpha1.NetworkVoiceSpec{BackendPort: 24454},
			Update:              &spawneryv1alpha1.NetworkUpdateSpec{MaxConcurrentChangeovers: ptr.To(int32(2))},
		},
		Status: spawneryv1alpha1.NetworkStatus{
			Conditions: []metav1.Condition{{
				Type:    spawneryv1alpha1.ConditionReady,
				Status:  metav1.ConditionTrue,
				Reason:  "Accepted",
				Message: "network accepted",
			}},
		},
	}

	pg := &spawneryv1alpha1.ProxyGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: ns},
		Spec: spawneryv1alpha1.ProxyGroupSpec{
			NetworkRef:      spawneryv1alpha1.ObjectRef{Name: "main"},
			Replicas:        2,
			ChangeoverStage: 1,
			Routing:         spawneryv1alpha1.RoutingSpec{FallbackGroups: []string{"lobby"}},
			Software:        &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwareVelocity, Version: "3.4.0", Build: "latest"},
		},
		Status: spawneryv1alpha1.ProxyGroupStatus{
			Phase:            "Ready",
			ReadyReplicas:    1,
			Address:          "play.example.test",
			VoiceAddress:     "play.example.test:24454",
			BedrockAddress:   "play.example.test:19132",
			ConnectedPlayers: 2,
			Changeover:       spawneryv1alpha1.ChangeoverBegun,
			Software: &spawneryv1alpha1.SoftwareStatus{
				Type:    spawneryv1alpha1.SoftwareVelocity,
				Version: "3.4.0",
				Build:   "480",
			},
			Conditions: []metav1.Condition{{
				Type:   spawneryv1alpha1.ConditionReady,
				Status: metav1.ConditionTrue,
				Reason: "Ready",
			}},
		},
	}

	lobbyGroup := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef:      spawneryv1alpha1.ObjectRef{Name: "main"},
			Type:            spawneryv1alpha1.ServerGroupEphemeral,
			DisplayName:     "Main Lobby",
			MaxPlayers:      50,
			ChangeoverStage: 2,
			Scaling:         &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 5, SpareSlots: 10},
			Matches: &spawneryv1alpha1.MatchesSpec{
				PerServer: 4,
				Games: []spawneryv1alpha1.GameSpec{{
					Name:        "bedwars",
					MaxPlayers:  8,
					MaxMatches:  ptr.To(int32(10)),
					OpenMatches: ptr.To(int32(1)),
				}},
			},
			Software: &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePaper, Version: "1.21.4", Build: "latest"},
		},
		Status: spawneryv1alpha1.ServerGroupStatus{
			Phase:           "Ready",
			Replicas:        1,
			ReadyReplicas:   1,
			OnlinePlayers:   2,
			FreeSlots:       48,
			PinnedReplicas:  ptr.To(int32(3)),
			PinnedUntil:     &pinnedUntil,
			Matches:         ptr.To(int32(1)),
			FreeMatchPlaces: ptr.To(int32(3)),
			Changeover:      spawneryv1alpha1.ChangeoverWaiting,
			Games: []spawneryv1alpha1.GameStatus{{
				Name:        "bedwars",
				OpenMatches: 1,
				Waiting:     1,
			}},
			Software: &spawneryv1alpha1.SoftwareStatus{
				Type:    spawneryv1alpha1.SoftwarePaper,
				Version: "1.21.4",
				Build:   "120",
			},
		},
	}

	persistentGroup := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "survival", Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "main"},
			Type:       spawneryv1alpha1.ServerGroupPersistent,
			Image:      "ghcr.io/example/paper:1.21.4",
			Replicas:   ptr.To(int32(1)),
			MaxPlayers: 20,
		},
		Status: spawneryv1alpha1.ServerGroupStatus{
			Phase:         "Ready",
			Replicas:      0,
			ReadyReplicas: 0,
		},
	}

	onDemandGroup := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "private", Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef:   spawneryv1alpha1.ObjectRef{Name: "main"},
			Type:         spawneryv1alpha1.ServerGroupOnDemand,
			Image:        "ghcr.io/example/paper:1.21.4",
			MaxPlayers:   10,
			MaxInstances: ptr.To(int32(8)),
			MemberResources: &spawneryv1alpha1.MemberResourcesSpec{
				Max: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
				NonHeap: ptr.To(resource.MustParse("1Gi")),
			},
		},
		Status: spawneryv1alpha1.ServerGroupStatus{
			Phase:         "Ready",
			Replicas:      1,
			ReadyReplicas: 0,
		},
	}

	lobbySrv := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "lobby-1",
			Namespace:         ns,
			CreationTimestamp: metav1.NewTime(now.Add(-10 * time.Minute)),
		},
		Spec: spawneryv1alpha1.ServerSpec{
			GroupRef: spawneryv1alpha1.ObjectRef{Name: "lobby"},
			Number:   1,
			Retire:   true,
			Hold:     true,
			PodHash:  "old-hash",
		},
		Status: spawneryv1alpha1.ServerStatus{
			Phase:         string(phase.Ready),
			PodName:       "lobby-1",
			PodUID:        "srv-uid-1",
			Players:       2,
			Slots:         50,
			PlayableSlots: 50,
			Registered:    true,
		},
	}

	privateSrv := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "private-alice",
			Namespace:         ns,
			CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Minute)),
		},
		Spec: spawneryv1alpha1.ServerSpec{
			GroupRef: spawneryv1alpha1.ObjectRef{Name: "private"},
			Key:      "alice",
			Resources: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("500m"),
					corev1.ResourceMemory: resource.MustParse("2Gi"),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("3Gi"),
				},
			},
			Heap: ptr.To(resource.MustParse("2Gi")),
		},
		Status: spawneryv1alpha1.ServerStatus{
			Phase: string(phase.Pending),
			Conditions: []metav1.Condition{{
				Type:   spawneryv1alpha1.ConditionReady,
				Status: metav1.ConditionFalse,
				Reason: phase.ReasonPodUnschedulable,
			}},
		},
	}

	lobbyPod := testPod(ns, "lobby-1", podspec.RoleServer, "lobby", "srv-uid-1", "node-a", now.Add(-5*time.Minute))
	proxyPod := testPod(ns, "gateway-0", podspec.RoleProxy, "gateway", "proxy-uid-1", "node-b", now.Add(-15*time.Minute))
	proxyPod.Annotations = map[string]string{
		podspec.AnnotationRetireRequested:    "true",
		podspec.AnnotationProxyDrainingSince: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}
	proxyPod.Spec.Containers[0].Env = []corev1.EnvVar{{
		Name:  podspec.EnvTransferForceAfterSeconds,
		Value: "120",
	}}

	cl := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(netObj, pg, lobbyGroup, persistentGroup, onDemandGroup, lobbySrv, privateSrv, lobbyPod, proxyPod).
		Build()

	agents := agent.New(clock, 15*time.Second)
	agents.SetDesiredServerHash(ns, "lobby", "new-hash")

	agents.Connect("srv-uid-1", agent.RoleServer)
	agents.MarkReady("srv-uid-1")
	_ = agents.ReportPlayers("srv-uid-1", 2, 50)
	_ = agents.ReportTicks("srv-uid-1", 19.8, 12.5)
	_ = agents.ReportHeap("srv-uid-1", 512<<20, 1024<<20)
	agents.ReportServerVersion("srv-uid-1", "Paper 1.21.4-120")
	agents.ReportWorldView("srv-uid-1", true)
	_ = agents.ReportAnnouncement("srv-uid-1", ns, "lobby-1", agent.Announcement{
		State:      "WAITING",
		Attributes: map[string]string{"map": "desert"},
	})
	_, _ = agents.ReportAcceptJoins("srv-uid-1", ns, false, false)

	agents.Connect("proxy-uid-1", agent.RoleProxy)
	agents.MarkReady("proxy-uid-1")
	_ = agents.ReportPlayers("proxy-uid-1", 2, 200)
	_ = agents.ReportHeap("proxy-uid-1", 256<<20, 512<<20)
	agents.ReportServerVersion("proxy-uid-1", "Velocity 3.4.0-480")
	_ = agents.ReportRoster("proxy-uid-1", ns, []agent.RosterEntry{
		{UUID: "00000000-0000-0000-0000-000000000001", Name: "Alex", Server: "lobby-1"},
		{UUID: "00000000-0000-0000-0000-000000000002", Name: "Steve", Server: "lobby-1"},
	})

	matches := match.New(clock)
	reserved, err := matches.Reserve(ns, "srv-uid-1", "lobby-1", "lobby", "bedwars", map[string]string{"arena": "1"}, 8, match.Limits{PerServer: 4})
	if err != nil {
		t.Fatalf("reserve match: %v", err)
	}
	matches.Confirm(reserved.ID)
	matches.Report(ns, "srv-uid-1", "lobby-1", "lobby", match.Report{
		Games: []string{"bedwars"},
		Matches: []match.Match{{
			ID:         reserved.ID,
			Game:       "bedwars",
			Number:     reserved.Number,
			State:      match.Open,
			Players:    []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000099"},
			MaxPlayers: 8,
			Attributes: map[string]string{"arena": "1"},
		}},
	})

	metrics := &countingMetrics{
		usage: map[string]netstatus.Usage{
			"lobby-1":   {CPUMilli: 320, MemoryBytes: 900 << 20},
			"gateway-0": {CPUMilli: 110, MemoryBytes: 300 << 20},
		},
	}

	src := &SnapshotSource{
		Reader:  cl,
		Agents:  agents,
		Matches: matches,
		State:   netstate.Source{Reader: cl, Agents: agents, Matches: matches},
		Status: netstatus.Source{
			Reader:  cl,
			Agents:  agents,
			Matches: matches,
			Metrics: metrics,
			Clock:   clock,
		},
		Clock: clock,
	}

	snap, err := src.Snapshot(context.Background(), ns)
	if err != nil {
		t.Fatalf("Snapshot() error = %v", err)
	}

	if snap.Network.Name != "main" || snap.Network.Namespace != ns {
		t.Fatalf("unexpected network summary: %+v", snap.Network)
	}
	if !snap.Network.ExecuteEnabled || !snap.Network.VoiceEnabled || snap.Network.ChangeoverBudget != 2 {
		t.Fatalf("unexpected network flags: %+v", snap.Network)
	}
	if len(snap.Network.Conditions) != 1 || snap.Network.Conditions[0].Type != spawneryv1alpha1.ConditionReady {
		t.Fatalf("unexpected network conditions: %+v", snap.Network.Conditions)
	}
	if !snap.MetricsAvailable {
		t.Fatal("expected MetricsAvailable=true")
	}
	if snap.Total.CPUUsedMillicores != 430 || snap.Total.MemoryUsedBytes != (1200<<20) {
		t.Fatalf("unexpected total usage: %+v", snap.Total)
	}
	if snap.Totals.Players != 2 || snap.Totals.Servers != 2 || snap.Totals.ReadyServers != 1 || snap.Totals.Proxies != 1 || snap.Totals.ReadyProxies != 1 {
		t.Fatalf("unexpected fleet totals: %+v", snap.Totals)
	}

	if len(snap.ProxyGroups) != 1 {
		t.Fatalf("expected 1 proxy group, got %d", len(snap.ProxyGroups))
	}
	gotPG := snap.ProxyGroups[0]
	if gotPG.Name != "gateway" || gotPG.Address != "play.example.test" || gotPG.BedrockAddress != "play.example.test:19132" || gotPG.Changeover != string(spawneryv1alpha1.ChangeoverBegun) {
		t.Fatalf("unexpected proxy group: %+v", gotPG)
	}
	if gotPG.Software != "velocity 3.4.0 #480" {
		t.Fatalf("unexpected proxy software: %q", gotPG.Software)
	}
	if gotPG.Usage.CPUUsedMillicores != 110 {
		t.Fatalf("unexpected proxy group usage: %+v", gotPG.Usage)
	}

	if len(snap.Proxies) != 1 {
		t.Fatalf("expected 1 proxy, got %d", len(snap.Proxies))
	}
	gotProxy := snap.Proxies[0]
	if !gotProxy.Ready || !gotProxy.Retiring || !gotProxy.Draining || !gotProxy.AcceptsTransfers {
		t.Fatalf("unexpected proxy flags: %+v", gotProxy)
	}
	if gotProxy.HeapUsedBytes != 256<<20 || gotProxy.HeapMaxBytes != 512<<20 || gotProxy.ServerVersion != "Velocity 3.4.0-480" {
		t.Fatalf("unexpected proxy agent fields: %+v", gotProxy)
	}
	if gotProxy.AgeSeconds != 900 || gotProxy.Usage.CPUUsedMillicores != 110 {
		t.Fatalf("unexpected proxy age/usage: %+v", gotProxy)
	}

	if len(snap.ServerGroups) != 3 {
		t.Fatalf("expected 3 server groups, got %d", len(snap.ServerGroups))
	}
	groupByName := map[string]ServerGroupView{}
	for _, g := range snap.ServerGroups {
		groupByName[g.Name] = g
	}
	gotLobby := groupByName["lobby"]
	if gotLobby.Kind != "Ephemeral" || !gotLobby.Pinned || gotLobby.PinnedReplicas != 3 || gotLobby.PinnedUntilUnix != pinnedUntil.Unix() {
		t.Fatalf("unexpected lobby group: %+v", gotLobby)
	}
	if gotLobby.Software != "paper 1.21.4 #120" || gotLobby.LowestTPS != 19.8 || gotLobby.Changeover != string(spawneryv1alpha1.ChangeoverWaiting) {
		t.Fatalf("unexpected lobby software/tps/changeover: %+v", gotLobby)
	}
	if len(gotLobby.Games) != 1 || gotLobby.Games[0].Name != "bedwars" || gotLobby.Games[0].Waiting != 1 {
		t.Fatalf("unexpected lobby games: %+v", gotLobby.Games)
	}
	gotPrivate := groupByName["private"]
	if gotPrivate.Kind != "OnDemand" || gotPrivate.MemberResources == nil || gotPrivate.MemberResources.MaxMemory != "4Gi" || gotPrivate.MemberResources.NonHeap != "1Gi" {
		t.Fatalf("unexpected on-demand group: %+v", gotPrivate)
	}
	if groupByName["survival"].Kind != "Persistent" || groupByName["survival"].Software != "ghcr.io/example/paper:1.21.4" {
		t.Fatalf("unexpected persistent group: %+v", groupByName["survival"])
	}

	if len(snap.Servers) != 2 {
		t.Fatalf("expected 2 servers, got %d", len(snap.Servers))
	}
	srvByName := map[string]ServerView{}
	for _, s := range snap.Servers {
		srvByName[s.Name] = s
	}
	gotLobbySrv := srvByName["lobby-1"]
	if !gotLobbySrv.Ready || !gotLobbySrv.Registered || !gotLobbySrv.Retiring || !gotLobbySrv.Held || !gotLobbySrv.JoinsClosed || !gotLobbySrv.Stale {
		t.Fatalf("unexpected lobby server flags: %+v", gotLobbySrv)
	}
	if gotLobbySrv.TPS != 19.8 || gotLobbySrv.MSPT != 12.5 || gotLobbySrv.HeapUsedBytes != 512<<20 || gotLobbySrv.HeapMaxBytes != 1024<<20 {
		t.Fatalf("unexpected lobby server metrics: %+v", gotLobbySrv)
	}
	if !gotLobbySrv.WorldView || gotLobbySrv.ServerVersion != "Paper 1.21.4-120" || gotLobbySrv.State != "WAITING" || gotLobbySrv.Attributes["map"] != "desert" {
		t.Fatalf("unexpected lobby server version/announcement: %+v", gotLobbySrv)
	}
	if gotLobbySrv.Matches != 1 || gotLobbySrv.MatchPlaces != 4 || gotLobbySrv.AgeSeconds != 300 || gotLobbySrv.Usage.CPUUsedMillicores != 320 {
		t.Fatalf("unexpected lobby server matches/age/usage: %+v", gotLobbySrv)
	}
	gotPrivSrv := srvByName["private-alice"]
	if gotPrivSrv.Key != "alice" || !gotPrivSrv.Unschedulable || gotPrivSrv.Resources == nil || gotPrivSrv.Resources.Heap != "2Gi" {
		t.Fatalf("unexpected private server: %+v", gotPrivSrv)
	}

	if len(snap.Matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(snap.Matches))
	}
	gotMatch := snap.Matches[0]
	if gotMatch.State != "Open" || len(gotMatch.Players) != 2 {
		t.Fatalf("unexpected match: %+v", gotMatch)
	}
	if !gotMatch.Players[0].Online || gotMatch.Players[0].Name != "Alex" {
		t.Fatalf("expected first seated player resolved online as Alex, got %+v", gotMatch.Players[0])
	}
	if gotMatch.Players[1].Online || gotMatch.Players[1].Name != "" {
		t.Fatalf("expected second seated player offline with empty name, got %+v", gotMatch.Players[1])
	}

	if len(snap.Players) != 2 {
		t.Fatalf("expected 2 players, got %d", len(snap.Players))
	}
	for _, p := range snap.Players {
		if p.Proxy != "gateway-0" {
			t.Errorf("player %s is on proxy %q, want gateway-0", p.Name, p.Proxy)
		}
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(raw), ":null") {
		t.Fatalf("snapshot JSON contains null slice/field: %s", string(raw))
	}

	agents.Disconnect("srv-uid-1")
	src.Invalidate(ns)
	snap, err = src.Snapshot(context.Background(), ns)
	if err != nil {
		t.Fatalf("Snapshot after the agent left: %v", err)
	}
	for _, s := range snap.Servers {
		if s.WorldView {
			t.Errorf("%s offers its world without an agent", s.Name)
		}
	}
}

func TestSnapshotReturnsErrNoNetworkWhenMissing(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	clock := func() time.Time { return time.Unix(1000, 0) }
	agents := agent.New(clock, 15*time.Second)

	src := &SnapshotSource{
		Reader: cl,
		Agents: agents,
		Status: netstatus.Source{
			Reader:  cl,
			Agents:  agents,
			Metrics: &countingMetrics{},
			Clock:   clock,
		},
		Clock: clock,
	}

	_, err := src.Snapshot(context.Background(), "missing")
	if !errors.Is(err, ErrNoNetwork) {
		t.Fatalf("expected ErrNoNetwork, got %v", err)
	}
}

func TestSnapshotCoalescesConcurrentCallsAndCachesForTTL(t *testing.T) {
	const ns = "games"
	now := time.Unix(50_000, 0).UTC()
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	netObj := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: ns},
		Spec:       spawneryv1alpha1.NetworkSpec{ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"}},
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(netObj).Build()
	agents := agent.New(clock, 15*time.Second)

	metrics := &countingMetrics{
		gate:  make(chan struct{}),
		enter: make(chan struct{}, 1),
	}

	src := &SnapshotSource{
		Reader: cl,
		Agents: agents,
		Status: netstatus.Source{
			Reader:  cl,
			Agents:  agents,
			Metrics: metrics,
			Clock:   clock,
		},
		Clock: clock,
	}

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := src.Snapshot(context.Background(), ns)
			errs <- err
		}()
	}

	<-metrics.enter
	// Give sibling goroutines time to join the singleflight call before releasing.
	time.Sleep(15 * time.Millisecond)
	close(metrics.gate)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Snapshot() error = %v", err)
		}
	}
	if got := metrics.calls.Load(); got != 1 {
		t.Fatalf("expected 1 PodUsage call across %d concurrent callers, got %d", callers, got)
	}

	advance(1 * time.Second)
	if _, err := src.Snapshot(context.Background(), ns); err != nil {
		t.Fatalf("cached Snapshot() error = %v", err)
	}
	if got := metrics.calls.Load(); got != 1 {
		t.Fatalf("expected cache hit within TTL, got %d PodUsage calls", got)
	}

	src.Invalidate(ns)
	if _, err := src.Snapshot(context.Background(), ns); err != nil {
		t.Fatalf("post-invalidate Snapshot() error = %v", err)
	}
	if got := metrics.calls.Load(); got != 2 {
		t.Fatalf("expected 2 PodUsage calls after Invalidate, got %d", got)
	}

	advance(DefaultSnapshotTTL)
	if _, err := src.Snapshot(context.Background(), ns); err != nil {
		t.Fatalf("post-TTL Snapshot() error = %v", err)
	}
	if got := metrics.calls.Load(); got != 3 {
		t.Fatalf("expected 3 PodUsage calls after TTL expiry, got %d", got)
	}
}

func TestAccessibleNetworksFiltersAndSortsByRoleAndWatchNamespace(t *testing.T) {
	objs := []client.Object{
		&spawneryv1alpha1.Network{
			ObjectMeta: metav1.ObjectMeta{Name: "net-z", Namespace: "zeta"},
			Spec:       spawneryv1alpha1.NetworkSpec{ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"}},
		},
		&spawneryv1alpha1.Network{
			ObjectMeta: metav1.ObjectMeta{Name: "net-a", Namespace: "alpha"},
			Spec: spawneryv1alpha1.NetworkSpec{
				ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"},
				Commands:            &spawneryv1alpha1.NetworkCommands{Execute: true},
			},
		},
		&spawneryv1alpha1.Network{
			ObjectMeta: metav1.ObjectMeta{Name: "net-b", Namespace: "beta"},
			Spec:       spawneryv1alpha1.NetworkSpec{ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	src := &SnapshotSource{Reader: cl}

	principal := Principal{User: "alice", Groups: []string{"z-viewers", "a-admins"}}
	auth := AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants: []Grant{
			{Role: RoleView, Namespace: "zeta", Group: "z-viewers"},
			{Role: RoleConsole, Namespace: "alpha", Group: "a-admins"},
			{Role: RoleView, Namespace: "beta", Group: "other"},
		},
	}

	got, err := src.AccessibleNetworks(context.Background(), principal, auth)
	if err != nil {
		t.Fatalf("AccessibleNetworks() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 accessible networks, got %+v", got)
	}
	if got[0].Namespace != "alpha" || got[0].Name != "net-a" || !got[0].ExecuteEnabled || len(got[0].Capabilities) != 4 {
		t.Fatalf("unexpected first network: %+v", got[0])
	}
	if got[1].Namespace != "zeta" || got[1].Name != "net-z" || got[1].ExecuteEnabled || len(got[1].Capabilities) != 1 || got[1].Capabilities[0] != RoleView {
		t.Fatalf("unexpected second network: %+v", got[1])
	}

	auth.WatchNamespace = "zeta"
	got, err = src.AccessibleNetworks(context.Background(), principal, auth)
	if err != nil {
		t.Fatalf("AccessibleNetworks(WatchNamespace) error = %v", err)
	}
	if len(got) != 1 || got[0].Namespace != "zeta" {
		t.Fatalf("expected only zeta under WatchNamespace, got %+v", got)
	}
}

func TestSnapshotDemotesMetricsUnavailableLogToDebug(t *testing.T) {
	const ns = "demo"
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	netObj := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: ns},
		Spec:       spawneryv1alpha1.NetworkSpec{ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"}},
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(netObj).Build()
	agents := agent.New(clock, 15*time.Second)
	metrics := &countingMetrics{err: errors.New("metrics.k8s.io unavailable")}

	var infoLines []string
	infoLog := funcr.New(func(prefix, args string) {
		infoLines = append(infoLines, prefix+" "+args)
	}, funcr.Options{Verbosity: 0})

	srcInfo := &SnapshotSource{
		Reader: cl,
		Agents: agents,
		Status: netstatus.Source{
			Reader:  cl,
			Agents:  agents,
			Metrics: metrics,
			Clock:   clock,
			Log:     infoLog,
		},
		Clock: clock,
	}

	snap, err := srcInfo.Snapshot(context.Background(), ns)
	if err != nil {
		t.Fatalf("Snapshot() at verbosity 0 error = %v", err)
	}
	if snap.MetricsAvailable {
		t.Fatalf("expected MetricsAvailable=false when metrics fail")
	}
	if len(infoLines) != 0 {
		t.Fatalf("expected zero log lines at verbosity 0, got %d: %v", len(infoLines), infoLines)
	}

	var debugLines []string
	debugLog := funcr.New(func(prefix, args string) {
		debugLines = append(debugLines, prefix+" "+args)
	}, funcr.Options{Verbosity: 1})

	srcDebug := &SnapshotSource{
		Reader: cl,
		Agents: agents,
		Status: netstatus.Source{
			Reader:  cl,
			Agents:  agents,
			Metrics: metrics,
			Clock:   clock,
			Log:     debugLog,
		},
		Clock: clock,
	}

	snap, err = srcDebug.Snapshot(context.Background(), ns)
	if err != nil {
		t.Fatalf("Snapshot() at verbosity 1 error = %v", err)
	}
	if snap.MetricsAvailable {
		t.Fatalf("expected MetricsAvailable=false at verbosity 1 when metrics fail")
	}
	if len(debugLines) == 0 {
		t.Fatalf("expected at least one log line at verbosity 1, got none")
	}
}

func TestSnapshotTellsASilentAgentFromAFreshLeader(t *testing.T) {
	const ns = "net-a"
	now := time.Unix(20_000, 0).UTC()
	clock := func() time.Time { return now }
	srv := makeServer(ns, "lobby-1")
	srv.Status = spawneryv1alpha1.ServerStatus{Phase: string(phase.Ready), PodName: "lobby-1", PodUID: "srv-1"}
	lost := makeServer(ns, "lobby-3")
	lost.Status = spawneryv1alpha1.ServerStatus{Phase: string(phase.Starting), WasRegistered: true, PodName: "lobby-3", PodUID: "srv-3"}
	starting := makeServer(ns, "lobby-2")
	starting.Status = spawneryv1alpha1.ServerStatus{Phase: string(phase.Pending), PodName: "lobby-2", PodUID: "srv-2"}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		makeNetwork(ns, "alpha", false), srv, starting, lost,
		testPod(ns, "lobby-1", podspec.RoleServer, "lobby", "srv-1", "node-a", now),
		testPod(ns, "edge-1", podspec.RoleProxy, "edge", "proxy-1", "node-a", now),
	).Build()
	agents := agent.New(clock, 15*time.Second)
	agents.MarkServing()
	silent := func() map[string]bool {
		t.Helper()
		src := &SnapshotSource{
			Reader: cl, Agents: agents, Clock: clock,
			State:  netstate.Source{Reader: cl, Agents: agents},
			Status: netstatus.Source{Reader: cl, Agents: agents, Clock: clock},
		}
		snap, err := src.Snapshot(context.Background(), ns)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, s := range snap.Servers {
			out[s.Name] = s.Silent
		}
		for _, p := range snap.Proxies {
			out[p.Name] = p.Silent
		}
		return out
	}
	expect := func(when string, want map[string]bool) {
		t.Helper()
		if got := silent(); !maps.Equal(got, want) {
			t.Errorf("%s: silent = %v, want %v", when, got, want)
		}
	}

	expect("a leader that has just taken over", map[string]bool{"lobby-1": false, "lobby-2": false, "lobby-3": false, "edge-1": false})
	now = now.Add(2 * time.Minute)
	expect("two minutes later, still no report", map[string]bool{"lobby-1": true, "lobby-2": false, "lobby-3": true, "edge-1": true})

	for uid, role := range map[string]agent.Role{"srv-1": agent.RoleServer, "srv-3": agent.RoleServer, "proxy-1": agent.RoleProxy} {
		agents.Connect(uid, role)
		agents.MarkReady(uid)
		if err := agents.ReportPlayers(uid, 0, 10); err != nil {
			t.Fatal(err)
		}
	}
	expect("all reported", map[string]bool{"lobby-1": false, "lobby-2": false, "lobby-3": false, "edge-1": false})
	now = now.Add(time.Minute)
	expect("then nothing for a minute", map[string]bool{"lobby-1": true, "lobby-2": false, "lobby-3": true, "edge-1": true})
}
