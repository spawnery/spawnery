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
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/netstatus"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
)

const (
	DefaultSnapshotTTL = 2 * time.Second
	snapshotTimeout    = 10 * time.Second
)

var ErrNoNetwork = errors.New("no network in this namespace")

type NetworkAccess struct {
	Namespace      string `json:"namespace"`
	Name           string `json:"name"`
	ExecuteEnabled bool   `json:"executeEnabled"`
	Capabilities   []Role `json:"capabilities"`
}

type Snapshot struct {
	GeneratedAt      time.Time         `json:"generatedAt"`
	Network          NetworkSummary    `json:"network"`
	MetricsAvailable bool              `json:"metricsAvailable"`
	Total            ResourceUsageView `json:"total"`
	Other            ResourceUsageView `json:"other"`
	Totals           FleetTotalsView   `json:"totals"`
	ProxyGroups      []ProxyGroupView  `json:"proxyGroups"`
	ServerGroups     []ServerGroupView `json:"serverGroups"`
	Proxies          []ProxyView       `json:"proxies"`
	Servers          []ServerView      `json:"servers"`
	Matches          []MatchView       `json:"matches"`
	Players          []PlayerView      `json:"players"`
}

type FleetTotalsView struct {
	Players      int32 `json:"players"`
	Servers      int32 `json:"servers"`
	ReadyServers int32 `json:"readyServers"`
	Proxies      int32 `json:"proxies"`
	ReadyProxies int32 `json:"readyProxies"`
}

type ConditionView struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

type NetworkSummary struct {
	Name             string          `json:"name"`
	Namespace        string          `json:"namespace"`
	ExecuteEnabled   bool            `json:"executeEnabled"`
	VoiceEnabled     bool            `json:"voiceEnabled"`
	ChangeoverBudget int32           `json:"changeoverBudget"`
	Conditions       []ConditionView `json:"conditions"`
}

type ResourceUsageView struct {
	CPUUsedMillicores      int64 `json:"cpuUsedMillicores"`
	CPURequestedMillicores int64 `json:"cpuRequestedMillicores"`
	CPULimitMillicores     int64 `json:"cpuLimitMillicores"`
	CPUUnlimited           bool  `json:"cpuUnlimited"`
	MemoryUsedBytes        int64 `json:"memoryUsedBytes"`
	MemoryRequestedBytes   int64 `json:"memoryRequestedBytes"`
	MemoryLimitBytes       int64 `json:"memoryLimitBytes"`
	MemoryUnlimited        bool  `json:"memoryUnlimited"`
	Pods                   int32 `json:"pods"`
	PodsMeasured           int32 `json:"podsMeasured"`
}

type ProxyGroupView struct {
	Name             string            `json:"name"`
	DisplayName      string            `json:"displayName,omitempty"`
	Phase            string            `json:"phase"`
	Replicas         int32             `json:"replicas"`
	ReadyReplicas    int32             `json:"readyReplicas"`
	ConnectedPlayers int32             `json:"connectedPlayers"`
	Address          string            `json:"address,omitempty"`
	VoiceAddress     string            `json:"voiceAddress,omitempty"`
	BedrockAddress   string            `json:"bedrockAddress,omitempty"`
	Software         string            `json:"software,omitempty"`
	Changeover       string            `json:"changeover,omitempty"`
	ChangeoverStage  int32             `json:"changeoverStage,omitempty"`
	FallbackGroups   []string          `json:"fallbackGroups"`
	Usage            ResourceUsageView `json:"usage"`
	Conditions       []ConditionView   `json:"conditions"`
}

type ProxyView struct {
	Name             string            `json:"name"`
	Group            string            `json:"group"`
	Ready            bool              `json:"ready"`
	Retiring         bool              `json:"retiring"`
	Draining         bool              `json:"draining"`
	AcceptsTransfers bool              `json:"acceptsTransfers"`
	Silent           bool              `json:"silent"`
	Players          int32             `json:"players"`
	Slots            int32             `json:"slots"`
	Node             string            `json:"node,omitempty"`
	AgeSeconds       int64             `json:"ageSeconds"`
	HeapUsedBytes    int64             `json:"heapUsedBytes"`
	HeapMaxBytes     int64             `json:"heapMaxBytes"`
	ServerVersion    string            `json:"serverVersion,omitempty"`
	Usage            ResourceUsageView `json:"usage"`

	// reported is whether the agent's last report is recent enough to record.
	reported bool
}

type GameView struct {
	Name        string `json:"name"`
	MaxPlayers  int32  `json:"maxPlayers"`
	MaxMatches  int32  `json:"maxMatches,omitempty"`
	OpenMatches int32  `json:"openMatches"`
	Waiting     int32  `json:"waiting"`
}

type MemberResourcesView struct {
	MaxCPU    string `json:"maxCpu,omitempty"`
	MaxMemory string `json:"maxMemory,omitempty"`
	NonHeap   string `json:"nonHeap,omitempty"`
}

type ServerGroupView struct {
	Name                 string               `json:"name"`
	DisplayName          string               `json:"displayName,omitempty"`
	Kind                 string               `json:"kind"`
	Phase                string               `json:"phase"`
	RoutingStrategy      string               `json:"routingStrategy,omitempty"`
	Replicas             int32                `json:"replicas"`
	ReadyReplicas        int32                `json:"readyReplicas"`
	MinReplicas          int32                `json:"minReplicas,omitempty"`
	MaxReplicas          int32                `json:"maxReplicas,omitempty"`
	MaxInstances         int32                `json:"maxInstances,omitempty"`
	OnlinePlayers        int32                `json:"onlinePlayers"`
	FreeSlots            int32                `json:"freeSlots"`
	PlayableSlots        int32                `json:"playableSlots,omitempty"`
	EnforcePlayableSlots bool                 `json:"enforcePlayableSlots"`
	LowestTPS            float64              `json:"lowestTps,omitempty"`
	BoostedReplicas      int32                `json:"boostedReplicas,omitempty"`
	Pinned               bool                 `json:"pinned"`
	PinnedReplicas       int32                `json:"pinnedReplicas,omitempty"`
	PinnedUntilUnix      int64                `json:"pinnedUntilUnix,omitempty"`
	HostsMatches         bool                 `json:"hostsMatches"`
	Matches              int32                `json:"matches,omitempty"`
	FreeMatchPlaces      int32                `json:"freeMatchPlaces,omitempty"`
	Games                []GameView           `json:"games"`
	Software             string               `json:"software,omitempty"`
	Changeover           string               `json:"changeover,omitempty"`
	ChangeoverStage      int32                `json:"changeoverStage,omitempty"`
	MemberResources      *MemberResourcesView `json:"memberResources,omitempty"`
	Usage                ResourceUsageView    `json:"usage"`
	Conditions           []ConditionView      `json:"conditions"`
}

type ServerResourcesView struct {
	CPURequest    string `json:"cpuRequest,omitempty"`
	CPULimit      string `json:"cpuLimit,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	MemoryLimit   string `json:"memoryLimit,omitempty"`
	Heap          string `json:"heap,omitempty"`
}

type ServerView struct {
	Name        string `json:"name"`
	Group       string `json:"group"`
	Key         string `json:"key,omitempty"`
	Number      int32  `json:"number,omitempty"`
	Phase       string `json:"phase"`
	Ready       bool   `json:"ready"`
	Registered  bool   `json:"registered"`
	Retiring    bool   `json:"retiring"`
	Draining    bool   `json:"draining"`
	Held        bool   `json:"held"`
	JoinsClosed bool   `json:"joinsClosed"`
	// Stale is a pod from an earlier spec of its group, Silent an agent that
	// has stopped reporting. LostReady is a server that was Ready before and
	// may still have its players; its phase is back at Starting.
	Stale         bool                 `json:"stale"`
	Silent        bool                 `json:"silent"`
	LostReady     bool                 `json:"lostReady"`
	Unschedulable bool                 `json:"unschedulable"`
	State         string               `json:"state,omitempty"`
	Attributes    map[string]string    `json:"attributes,omitempty"`
	Players       int32                `json:"players"`
	Slots         int32                `json:"slots"`
	PlayableSlots int32                `json:"playableSlots"`
	TPS           float64              `json:"tps"`
	MSPT          float64              `json:"mspt"`
	HeapUsedBytes int64                `json:"heapUsedBytes"`
	HeapMaxBytes  int64                `json:"heapMaxBytes"`
	ServerVersion string               `json:"serverVersion,omitempty"`
	WorldView     bool                 `json:"worldView"`
	Matches       int32                `json:"matches,omitempty"`
	MatchPlaces   int32                `json:"matchPlaces,omitempty"`
	Node          string               `json:"node,omitempty"`
	AgeSeconds    int64                `json:"ageSeconds"`
	Resources     *ServerResourcesView `json:"resources,omitempty"`
	Usage         ResourceUsageView    `json:"usage"`

	reported bool
}

type MatchPlayerView struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name,omitempty"`
	Online bool   `json:"online"`
}

type MatchView struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Game       string            `json:"game"`
	Number     int32             `json:"number"`
	Server     string            `json:"server"`
	State      string            `json:"state"`
	Players    []MatchPlayerView `json:"players"`
	MaxPlayers int32             `json:"maxPlayers"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

type PlayerView struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Server string `json:"server,omitempty"`
	Proxy  string `json:"proxy,omitempty"`
}

type cachedSnapshot struct {
	snap      *Snapshot
	expiresAt time.Time
}

type SnapshotSource struct {
	Reader  client.Reader
	Agents  *agent.Registry
	Matches *match.Registry
	State   netstate.Source
	Status  netstatus.Source
	Clock   func() time.Time
	TTL     time.Duration

	mu    sync.Mutex
	cache map[string]cachedSnapshot
	gen   map[string]uint64
	group singleflight.Group
}

// silentGrace is how long a new leader waits for a pod's first report.
const silentGrace = time.Minute

func (s *SnapshotSource) silent(a agent.Snapshot) bool {
	if a.PlayersReportedAt.IsZero() && s.Agents.ServingFor() < silentGrace {
		return false
	}
	return a.PlayersStale
}

func (s *SnapshotSource) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

func (s *SnapshotSource) ttl() time.Duration {
	if s.TTL > 0 {
		return s.TTL
	}
	return DefaultSnapshotTTL
}

func (s *SnapshotSource) AccessibleNetworks(ctx context.Context, p Principal, auth AuthConfig) ([]NetworkAccess, error) {
	var list spawneryv1alpha1.NetworkList
	var opts []client.ListOption
	if auth.WatchNamespace != "" {
		opts = append(opts, client.InNamespace(auth.WatchNamespace))
	}
	if err := s.Reader.List(ctx, &list, opts...); err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}

	out := make([]NetworkAccess, 0, len(list.Items))
	for i := range list.Items {
		netObj := &list.Items[i]
		caps := p.Capabilities(netObj.Namespace, auth)
		if !caps.Has(RoleView) {
			continue
		}
		out = append(out, NetworkAccess{
			Namespace:      netObj.Namespace,
			Name:           netObj.Name,
			ExecuteEnabled: netObj.ExecuteEnabled(),
			Capabilities:   caps.List(),
		})
	}
	slices.SortFunc(out, func(a, b NetworkAccess) int {
		if c := cmp.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (s *SnapshotSource) Invalidate(namespace string) {
	s.mu.Lock()
	delete(s.cache, namespace)
	if s.gen == nil {
		s.gen = make(map[string]uint64)
	}
	s.gen[namespace]++
	s.mu.Unlock()
	s.group.Forget(namespace)
}

func (s *SnapshotSource) Snapshot(ctx context.Context, namespace string) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	now := s.now()
	s.mu.Lock()
	if entry, ok := s.cache[namespace]; ok && now.Before(entry.expiresAt) {
		s.mu.Unlock()
		return entry.snap, nil
	}
	s.mu.Unlock()

	ch := s.group.DoChan(namespace, func() (any, error) {
		s.mu.Lock()
		startGen := s.gen[namespace]
		s.mu.Unlock()

		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
		defer cancel()

		snap, err := s.buildSnapshot(buildCtx, namespace)
		if err != nil {
			return nil, err
		}

		s.mu.Lock()
		if s.gen[namespace] == startGen {
			if s.cache == nil {
				s.cache = make(map[string]cachedSnapshot)
			}
			s.cache[namespace] = cachedSnapshot{
				snap:      snap,
				expiresAt: s.now().Add(s.ttl()),
			}
		}
		s.mu.Unlock()
		return snap, nil
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*Snapshot), nil
	}
}

type captureMetrics struct {
	inner netstatus.MetricsReader
	usage map[string]netstatus.Usage
}

func (m *captureMetrics) PodUsage(ctx context.Context, namespace string) (map[string]netstatus.Usage, error) {
	if m.inner == nil {
		return nil, errors.New("metrics reader not configured")
	}
	usage, err := m.inner.PodUsage(ctx, namespace)
	if err == nil {
		m.usage = usage
	}
	return usage, err
}

func (s *SnapshotSource) buildSnapshot(ctx context.Context, namespace string) (*Snapshot, error) {
	now := s.now()

	var networks spawneryv1alpha1.NetworkList
	if err := s.Reader.List(ctx, &networks, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list networks in %s: %w", namespace, err)
	}
	if len(networks.Items) == 0 {
		return nil, ErrNoNetwork
	}
	slices.SortFunc(networks.Items, func(a, b spawneryv1alpha1.Network) int {
		return cmp.Compare(a.Name, b.Name)
	})
	netObj := &networks.Items[0]

	stateSrc := s.State
	if stateSrc.Reader == nil {
		stateSrc.Reader = s.Reader
	}
	if stateSrc.Agents == nil {
		stateSrc.Agents = s.Agents
	}
	if stateSrc.Matches == nil {
		stateSrc.Matches = s.Matches
	}

	netState, err := stateSrc.Build(ctx, namespace, netstate.ForProxies)
	if err != nil {
		return nil, fmt.Errorf("build network state in %s: %w", namespace, err)
	}

	captured := &captureMetrics{inner: s.Status.Metrics}
	statusSrc := s.Status
	if statusSrc.Reader == nil {
		statusSrc.Reader = s.Reader
	}
	if statusSrc.Agents == nil {
		statusSrc.Agents = s.Agents
	}
	if statusSrc.Matches == nil {
		statusSrc.Matches = s.Matches
	}
	if statusSrc.Clock == nil {
		statusSrc.Clock = s.now
	}
	statusSrc.Log = statusSrc.Log.V(1)
	statusSrc.Metrics = captured

	netStatus, err := statusSrc.Status(ctx, namespace, netstate.ForProxies, "")
	if err != nil {
		return nil, fmt.Errorf("build network status in %s: %w", namespace, err)
	}

	var serverGroups spawneryv1alpha1.ServerGroupList
	if err := s.Reader.List(ctx, &serverGroups, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list server groups in %s: %w", namespace, err)
	}
	slices.SortFunc(serverGroups.Items, func(a, b spawneryv1alpha1.ServerGroup) int {
		return cmp.Compare(a.Name, b.Name)
	})

	var proxyGroups spawneryv1alpha1.ProxyGroupList
	if err := s.Reader.List(ctx, &proxyGroups, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list proxy groups in %s: %w", namespace, err)
	}
	slices.SortFunc(proxyGroups.Items, func(a, b spawneryv1alpha1.ProxyGroup) int {
		return cmp.Compare(a.Name, b.Name)
	})

	var servers spawneryv1alpha1.ServerList
	if err := s.Reader.List(ctx, &servers, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list servers in %s: %w", namespace, err)
	}
	srvByName := make(map[string]*spawneryv1alpha1.Server, len(servers.Items))
	for i := range servers.Items {
		srvByName[servers.Items[i].Name] = &servers.Items[i]
	}

	var pods corev1.PodList
	if err := s.Reader.List(ctx, &pods, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list pods in %s: %w", namespace, err)
	}
	podByName := make(map[string]*corev1.Pod, len(pods.Items))
	podNameByUID := make(map[string]string, len(pods.Items))
	for i := range pods.Items {
		p := &pods.Items[i]
		podNameByUID[string(p.UID)] = p.Name
		if p.Status.Phase == corev1.PodPending || p.Status.Phase == corev1.PodRunning {
			podByName[p.Name] = p
		}
	}

	sgStatusByName := make(map[string]*agentpb.GroupStatus, len(netStatus.Groups))
	pgStatusByName := make(map[string]*agentpb.GroupStatus, len(netStatus.Groups))
	for _, g := range netStatus.Groups {
		if g.Kind == agentpb.GroupState_PROXY {
			pgStatusByName[g.Name] = g
		} else {
			sgStatusByName[g.Name] = g
		}
	}

	sgStateByName := make(map[string]*agentpb.GroupState, len(netState.Groups))
	for _, g := range netState.Groups {
		if g.Kind != agentpb.GroupState_PROXY {
			sgStateByName[g.Name] = g
		}
	}

	sgCRByName := make(map[string]*spawneryv1alpha1.ServerGroup, len(serverGroups.Items))
	for i := range serverGroups.Items {
		sgCRByName[serverGroups.Items[i].Name] = &serverGroups.Items[i]
	}

	_, voiceEnabled := netObj.VoiceBackendPort()
	snap := &Snapshot{
		GeneratedAt: now.UTC(),
		Network: NetworkSummary{
			Name:             netObj.Name,
			Namespace:        netObj.Namespace,
			ExecuteEnabled:   netObj.ExecuteEnabled(),
			VoiceEnabled:     voiceEnabled,
			ChangeoverBudget: netObj.ChangeoverBudget(),
			Conditions:       conditionViews(netObj.Status.Conditions),
		},
		MetricsAvailable: netStatus.MetricsAvailable,
		Total:            usageView(netStatus.Total),
		Other:            usageView(netStatus.Other),
		ProxyGroups:      make([]ProxyGroupView, 0, len(proxyGroups.Items)),
		ServerGroups:     make([]ServerGroupView, 0, len(serverGroups.Items)),
		Proxies:          make([]ProxyView, 0, len(netState.Proxies)),
		Servers:          make([]ServerView, 0, len(netState.Servers)),
		Matches:          make([]MatchView, 0, len(netState.Matches)),
		Players:          make([]PlayerView, 0, len(netState.Players)),
	}

	for i := range proxyGroups.Items {
		g := &proxyGroups.Items[i]
		fallbacks := make([]string, len(g.Spec.Routing.FallbackGroups))
		copy(fallbacks, g.Spec.Routing.FallbackGroups)
		view := ProxyGroupView{
			Name:             g.Name,
			DisplayName:      g.Spec.DisplayName,
			Phase:            g.Status.Phase,
			Replicas:         g.Spec.Replicas,
			ReadyReplicas:    g.Status.ReadyReplicas,
			ConnectedPlayers: g.Status.ConnectedPlayers,
			Address:          g.Status.Address,
			VoiceAddress:     g.Status.VoiceAddress,
			BedrockAddress:   g.Status.BedrockAddress,
			Software:         softwareLabel(g.Spec.Software, g.Status.Software, g.Spec.Image),
			Changeover:       string(g.Status.Changeover),
			ChangeoverStage:  g.Spec.ChangeoverStage,
			FallbackGroups:   fallbacks,
			Conditions:       conditionViews(g.Status.Conditions),
		}
		if st := pgStatusByName[g.Name]; st != nil {
			view.Usage = usageView(st.Usage)
		}
		snap.ProxyGroups = append(snap.ProxyGroups, view)
	}

	for i := range serverGroups.Items {
		g := &serverGroups.Items[i]
		view := ServerGroupView{
			Name:                 g.Name,
			DisplayName:          g.Spec.DisplayName,
			Kind:                 string(g.Spec.Type),
			Phase:                g.Status.Phase,
			Replicas:             g.Status.Replicas,
			ReadyReplicas:        g.Status.ReadyReplicas,
			OnlinePlayers:        g.Status.OnlinePlayers,
			FreeSlots:            g.Status.FreeSlots,
			PlayableSlots:        ptr.Deref(g.Spec.PlayableSlots, 0),
			EnforcePlayableSlots: g.Spec.EnforcePlayableSlots,
			BoostedReplicas:      g.Status.BoostedReplicas,
			Pinned:               g.Status.PinnedReplicas != nil,
			PinnedReplicas:       ptr.Deref(g.Status.PinnedReplicas, 0),
			HostsMatches:         g.HostsMatches(),
			Matches:              ptr.Deref(g.Status.Matches, 0),
			FreeMatchPlaces:      ptr.Deref(g.Status.FreeMatchPlaces, 0),
			Games:                gameViews(g),
			Software:             softwareLabel(g.Spec.Software, g.Status.Software, g.Spec.Image),
			Changeover:           string(g.Status.Changeover),
			ChangeoverStage:      g.Spec.ChangeoverStage,
			MemberResources:      memberResourcesView(g.Spec.MemberResources),
			Conditions:           conditionViews(g.Status.Conditions),
		}
		if g.Status.PinnedUntil != nil {
			view.PinnedUntilUnix = g.Status.PinnedUntil.Unix()
		}
		if g.Spec.Scaling != nil {
			view.MinReplicas = g.Spec.Scaling.MinReplicas
			view.MaxReplicas = g.Spec.Scaling.MaxReplicas
		}
		if g.Spec.MaxInstances != nil {
			view.MaxInstances = *g.Spec.MaxInstances
		}
		if gs := sgStateByName[g.Name]; gs != nil {
			view.RoutingStrategy = routingStrategyString(gs.RoutingStrategy)
		}
		if st := sgStatusByName[g.Name]; st != nil {
			view.LowestTPS = st.LowestTps
			view.Usage = usageView(st.Usage)
		}
		snap.ServerGroups = append(snap.ServerGroups, view)
	}

	var readyProxies int32
	for _, p := range netState.Proxies {
		view := ProxyView{
			Name:             p.Name,
			Group:            p.Group,
			Ready:            p.Ready,
			Draining:         p.Draining,
			AcceptsTransfers: p.AcceptsTransfers,
			Players:          p.Players,
			Node:             p.Node,
		}
		if pod := podByName[p.Name]; pod != nil {
			view.Retiring = pod.Annotations[podspec.AnnotationRetireRequested] != ""
			view.AgeSeconds = ageSeconds(now, pod.CreationTimestamp.Time)
			view.Usage = podUsageView(pod, captured.usage)
			if s.Agents != nil {
				agentSnap := s.Agents.Lookup(string(pod.UID))
				view.Silent = view.Ready && s.silent(agentSnap)
				view.Slots = agentSnap.Slots
				if view.reported = !agentSnap.PlayersStale; view.reported {
					view.HeapUsedBytes = agentSnap.HeapUsed
					view.HeapMaxBytes = agentSnap.HeapMax
				}
				view.ServerVersion = agentSnap.ServerVersion
			}
		}
		if view.Ready {
			readyProxies++
		}
		snap.Proxies = append(snap.Proxies, view)
	}

	var readyServers int32
	for _, srv := range netState.Servers {
		view := ServerView{
			Name:          srv.Name,
			Group:         srv.Group,
			Number:        srv.Number,
			Phase:         srv.Phase,
			Ready:         srv.Phase == string(phase.Ready),
			Registered:    srv.Registered,
			Held:          srv.Held,
			JoinsClosed:   srv.JoinsClosed,
			Stale:         srv.Stale,
			Unschedulable: srv.Unschedulable,
			State:         srv.State,
			Attributes:    maps.Clone(srv.Attributes),
			Players:       srv.Players,
			Slots:         srv.Slots,
			PlayableSlots: srv.PlayableSlots,
			Node:          srv.Node,
		}
		if srvCR := srvByName[srv.Name]; srvCR != nil {
			view.Key = srvCR.Spec.Key
			view.Retiring = srvCR.Spec.Retire || srvCR.Status.Phase == string(phase.Retiring)
			view.Draining = srvCR.Status.Phase == string(phase.Draining)
			view.LostReady = srvCR.Status.Phase == string(phase.Starting) && srvCR.Status.WasRegistered
			view.Resources = serverResourcesView(srvCR.Spec.Resources, srvCR.Spec.Heap)

			started := srvCR.CreationTimestamp.Time
			if pod := podByName[srvCR.Name]; pod != nil {
				view.Usage = podUsageView(pod, captured.usage)
				started = pod.CreationTimestamp.Time
			}
			view.AgeSeconds = ageSeconds(now, started)
		}
		if sg := sgCRByName[srv.Group]; sg != nil && sg.HostsMatches() {
			view.MatchPlaces = sg.Spec.Matches.PerServer
			if s.Matches != nil && srv.Incarnation != "" {
				view.Matches = int32(s.Matches.OnPod(srv.Incarnation))
			}
		}
		if s.Agents != nil && srv.Incarnation != "" {
			agentSnap := s.Agents.Lookup(srv.Incarnation)
			view.Silent = (view.Ready || view.LostReady) && s.silent(agentSnap)
			if view.reported = !agentSnap.PlayersStale; view.reported {
				view.TPS = agentSnap.TPS
				view.MSPT = agentSnap.MSPT
				view.HeapUsedBytes = agentSnap.HeapUsed
				view.HeapMaxBytes = agentSnap.HeapMax
			}
			view.ServerVersion = agentSnap.ServerVersion
			view.WorldView = agentSnap.WorldView && agentSnap.Connected
		}
		if view.Ready {
			readyServers++
		}
		snap.Servers = append(snap.Servers, view)
	}

	var proxyOf map[string]string
	if s.Agents != nil {
		proxyOf = s.Agents.ProxyOf(namespace)
	}
	playerByUUID := make(map[string]string, len(netState.Players))
	for _, p := range netState.Players {
		playerByUUID[p.Uuid] = p.Name
		snap.Players = append(snap.Players, PlayerView{
			UUID:   p.Uuid,
			Name:   p.Name,
			Server: p.Server,
			Proxy:  podNameByUID[proxyOf[p.Uuid]],
		})
	}

	for _, m := range netState.Matches {
		players := make([]MatchPlayerView, 0, len(m.Players))
		for _, id := range m.Players {
			name, online := playerByUUID[id]
			players = append(players, MatchPlayerView{
				UUID:   id,
				Name:   name,
				Online: online,
			})
		}
		snap.Matches = append(snap.Matches, MatchView{
			ID:         m.Id,
			Name:       m.Name,
			Game:       m.Game,
			Number:     m.Number,
			Server:     m.Server,
			State:      matchStateString(m.State),
			Players:    players,
			MaxPlayers: m.MaxPlayers,
			Attributes: maps.Clone(m.Attributes),
		})
	}

	snap.Totals = FleetTotalsView{
		Players:      netStatus.Players,
		Servers:      int32(len(snap.Servers)),
		ReadyServers: readyServers,
		Proxies:      int32(len(snap.Proxies)),
		ReadyProxies: readyProxies,
	}

	return snap, nil
}

func conditionViews(conds []metav1.Condition) []ConditionView {
	out := make([]ConditionView, 0, len(conds))
	for _, c := range conds {
		out = append(out, ConditionView{
			Type:    c.Type,
			Status:  string(c.Status),
			Reason:  c.Reason,
			Message: c.Message,
		})
	}
	return out
}

func usageView(u *agentpb.ResourceUsage) ResourceUsageView {
	if u == nil {
		return ResourceUsageView{}
	}
	return ResourceUsageView{
		CPUUsedMillicores:      u.CpuUsedMillicores,
		CPURequestedMillicores: u.CpuRequestedMillicores,
		CPULimitMillicores:     u.CpuLimitMillicores,
		CPUUnlimited:           u.CpuUnlimited,
		MemoryUsedBytes:        u.MemoryUsedBytes,
		MemoryRequestedBytes:   u.MemoryRequestedBytes,
		MemoryLimitBytes:       u.MemoryLimitBytes,
		MemoryUnlimited:        u.MemoryUnlimited,
		Pods:                   u.Pods,
		PodsMeasured:           u.PodsMeasured,
	}
}

func podUsageView(p *corev1.Pod, usage map[string]netstatus.Usage) ResourceUsageView {
	v := ResourceUsageView{Pods: 1}
	for _, c := range p.Spec.Containers {
		v.CPURequestedMillicores += c.Resources.Requests.Cpu().MilliValue()
		v.MemoryRequestedBytes += c.Resources.Requests.Memory().Value()
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			v.CPULimitMillicores += q.MilliValue()
		} else {
			v.CPUUnlimited = true
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			v.MemoryLimitBytes += q.Value()
		} else {
			v.MemoryUnlimited = true
		}
	}
	if m, ok := usage[p.Name]; ok {
		v.PodsMeasured = 1
		v.CPUUsedMillicores = m.CPUMilli
		v.MemoryUsedBytes = m.MemoryBytes
	}
	return v
}

func softwareLabel(spec *spawneryv1alpha1.SoftwareSpec, status *spawneryv1alpha1.SoftwareStatus, image string) string {
	if status != nil && status.Type != "" {
		if status.Build != "" {
			return fmt.Sprintf("%s %s #%s", status.Type, status.Version, status.Build)
		}
		return fmt.Sprintf("%s %s", status.Type, status.Version)
	}
	if spec != nil && spec.Type != "" {
		if spec.Build != "" {
			return fmt.Sprintf("%s %s #%s", spec.Type, spec.Version, spec.Build)
		}
		return fmt.Sprintf("%s %s", spec.Type, spec.Version)
	}
	return image
}

func gameViews(g *spawneryv1alpha1.ServerGroup) []GameView {
	if !g.HostsMatches() {
		return []GameView{}
	}
	waitingByName := make(map[string]spawneryv1alpha1.GameStatus, len(g.Status.Games))
	for _, gs := range g.Status.Games {
		waitingByName[gs.Name] = gs
	}
	out := make([]GameView, 0, len(g.Spec.Matches.Games))
	for _, game := range g.Spec.Matches.Games {
		gs := waitingByName[game.Name]
		openMatches := gs.OpenMatches
		if openMatches == 0 {
			openMatches = game.WaitingMatches()
		}
		out = append(out, GameView{
			Name:        game.Name,
			MaxPlayers:  game.MaxPlayers,
			MaxMatches:  ptr.Deref(game.MaxMatches, 0),
			OpenMatches: openMatches,
			Waiting:     gs.Waiting,
		})
	}
	return out
}

func memberResourcesView(spec *spawneryv1alpha1.MemberResourcesSpec) *MemberResourcesView {
	if spec == nil {
		return nil
	}
	v := &MemberResourcesView{}
	if q, ok := spec.Max[corev1.ResourceCPU]; ok {
		v.MaxCPU = q.String()
	}
	if q, ok := spec.Max[corev1.ResourceMemory]; ok {
		v.MaxMemory = q.String()
	}
	if spec.NonHeap != nil {
		v.NonHeap = spec.NonHeap.String()
	}
	return v
}

func serverResourcesView(res *corev1.ResourceRequirements, heap *resource.Quantity) *ServerResourcesView {
	if res == nil && heap == nil {
		return nil
	}
	v := &ServerResourcesView{}
	if res != nil {
		if q, ok := res.Requests[corev1.ResourceCPU]; ok {
			v.CPURequest = q.String()
		}
		if q, ok := res.Limits[corev1.ResourceCPU]; ok {
			v.CPULimit = q.String()
		}
		if q, ok := res.Requests[corev1.ResourceMemory]; ok {
			v.MemoryRequest = q.String()
		}
		if q, ok := res.Limits[corev1.ResourceMemory]; ok {
			v.MemoryLimit = q.String()
		}
	}
	if heap != nil {
		v.Heap = heap.String()
	}
	return v
}

func routingStrategyString(r agentpb.GroupState_RoutingStrategy) string {
	switch r {
	case agentpb.GroupState_ROUTING_FILL:
		return string(spawneryv1alpha1.RoutingFill)
	case agentpb.GroupState_ROUTING_SPREAD:
		return string(spawneryv1alpha1.RoutingSpread)
	default:
		return ""
	}
}

func matchStateString(s agentpb.MatchState_State) string {
	switch s {
	case agentpb.MatchState_STARTING:
		return "Starting"
	case agentpb.MatchState_OPEN:
		return "Open"
	case agentpb.MatchState_RUNNING:
		return "Running"
	case agentpb.MatchState_ENDED:
		return "Ended"
	default:
		return ""
	}
}

func ageSeconds(now, started time.Time) int64 {
	if started.IsZero() {
		return 0
	}
	return max(int64(now.Sub(started)/time.Second), 0)
}
