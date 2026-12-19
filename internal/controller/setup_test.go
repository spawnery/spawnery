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

package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/testenv"
)

func TestSetupAllRegistersEveryController(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	opts := Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint: "spawnery-operator.spawnery-system.svc:9443",
		Proxies:       &recordingFleet{},
	}
	if err := SetupAll(mgr, opts); err != nil {
		t.Fatalf("SetupAll: %v", err)
	}

	// controller-runtime rejects duplicate names, so a second SetupAll failing
	// proves the first one registered them.
	if err := SetupAll(mgr, opts); err == nil {
		t.Fatal("SetupAll succeeded twice, so it registered nothing the first time")
	}
}

// A node carrying a configured drain taint key counts as cordoned. Asserted
// through the constructors, since a registered controller is not reachable.
func TestSetupAllThreadsTheDrainTaintKeys(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	keys := []string{"ToBeDeletedByClusterAutoscaler", "example.com/going-away"}
	opts := Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint:  "spawnery-operator.spawnery-system.svc:9443",
		Proxies:        &recordingFleet{},
		DrainTaintKeys: keys,
	}

	// Either reconciler left unwired is half a drain.
	if got := newServerGroupReconciler(mgr, opts).DrainTaintKeys; !slices.Equal(got, keys) {
		t.Errorf("ServerGroupReconciler.DrainTaintKeys = %v, want %v: a configured -drain-taint "+
			"would never reach IsDeparting, and a tainted node would condemn no server", got, keys)
	}
	if got := newProxyGroupReconciler(mgr, opts).DrainTaintKeys; !slices.Equal(got, keys) {
		t.Errorf("ProxyGroupReconciler.DrainTaintKeys = %v, want %v: a configured -drain-taint "+
			"would never reach IsDeparting, and a tainted node would replace no proxy", got, keys)
	}

	// nil means "only cordoned nodes count" and must travel unchanged.
	opts.DrainTaintKeys = nil
	if got := newServerGroupReconciler(mgr, opts).DrainTaintKeys; got != nil {
		t.Errorf("ServerGroupReconciler.DrainTaintKeys = %v with none configured, want nil", got)
	}
	if got := newProxyGroupReconciler(mgr, opts).DrainTaintKeys; got != nil {
		t.Errorf("ProxyGroupReconciler.DrainTaintKeys = %v with none configured, want nil", got)
	}
}

// A notifier left unwired is a server controller that never tells the proxies
// anything, and nothing else fails.
func TestSetupAllThreadsTheStateNotifier(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	state := &recordingState{}
	opts := Options{
		Agents:    agent.New(clock.Now, 5*time.Second),
		Clock:     clock.Now,
		Registrar: NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		Proxies: &recordingFleet{},
		State:   state,
	}

	if got := newServerReconciler(mgr, opts).State; got != StateNotifier(state) {
		t.Errorf("ServerReconciler.State = %v, want the notifier from Options", got)
	}
}

// A registry left unwired reads as "no match anywhere", and a match host would
// be removed with its matches running.
func TestSetupAllThreadsTheMatchRegistry(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	matches := match.New(clock.Now)
	opts := Options{
		Agents:    agent.New(clock.Now, 5*time.Second),
		Matches:   matches,
		Clock:     clock.Now,
		Registrar: NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		Proxies: &recordingFleet{},
	}

	if got := newServerGroupReconciler(mgr, opts).Matches; got != matches {
		t.Errorf("ServerGroupReconciler.Matches = %p, want the registry from Options", got)
	}
	if got := newServerReconciler(mgr, opts).Matches; got != matches {
		t.Errorf("ServerReconciler.Matches = %p, want the registry from Options", got)
	}
}

func TestSetupAllThreadsTheLease(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	lease := &leaseFreshness{}
	opts := Options{
		Agents:    agent.New(clock.Now, 5*time.Second),
		Clock:     clock.Now,
		Registrar: NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		Proxies: &recordingFleet{},
		Lease:   lease,
	}

	if got := newServerReconciler(mgr, opts).Lease; got != Freshness(lease) {
		t.Errorf("ServerReconciler.Lease = %v, want the guard from Options: a leader resumed "+
			"past its lease would take servers out of Ready", got)
	}
	if got := newProxyGroupReconciler(mgr, opts).Lease; got != Freshness(lease) {
		t.Errorf("ProxyGroupReconciler.Lease = %v, want the guard from Options: a leader resumed "+
			"past its lease would delete draining proxies on stale counts", got)
	}
}

func TestSetupAllThreadsTheDepotEndpoint(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)}
	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	const depot = "http://spawnery-depot.spawnery-system.svc:8080"
	opts := Options{Agents: agent.New(clock.Now, 5*time.Second), Clock: clock.Now, DepotEndpoint: depot}

	if got := newServerReconciler(mgr, opts).DepotEndpoint; got != depot {
		t.Errorf("ServerReconciler.DepotEndpoint = %q, want %q", got, depot)
	}
	if got := newProxyGroupReconciler(mgr, opts).DepotEndpoint; got != depot {
		t.Errorf("ProxyGroupReconciler.DepotEndpoint = %q, want %q", got, depot)
	}
}

func TestSetupAllThreadsTheSoftwareOptions(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)}
	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	opts := Options{
		Agents: agent.New(clock.Now, 5*time.Second), Clock: clock.Now,
		Upstream: &fakeUpstream{}, Depot: &fakeDepot{},
		OperatorNamespace: "spawnery-system", DepotEndpoint: testDepotEndpoint,
		ServerImage: testServerImage, ProxyImage: testProxyImage, SoftwareRefresh: 2 * time.Hour,
		ProxyEnv: []corev1.EnvVar{{Name: "NO_PROXY", Value: ".svc"}},
	}

	for name, s := range map[string]*SoftwareResolver{
		"ServerGroupReconciler": newServerGroupReconciler(mgr, opts).Software,
		"ProxyGroupReconciler":  newProxyGroupReconciler(mgr, opts).Software,
	} {
		if s == nil {
			t.Errorf("%s has no software resolver", name)
			continue
		}
		if s.Upstream != opts.Upstream || s.Depot != opts.Depot || s.Recorder == nil || s.Client == nil ||
			s.OperatorNamespace != opts.OperatorNamespace || s.DepotEndpoint != opts.DepotEndpoint ||
			s.ServerImage != opts.ServerImage || s.ProxyImage != opts.ProxyImage ||
			s.Refresh != opts.SoftwareRefresh || s.Clock == nil || !slices.Equal(s.ProxyEnv, opts.ProxyEnv) {
			t.Errorf("%s software resolver = %+v, want every software option from %+v", name, s, opts)
		}
	}
}

// An empty OperatorNamespace renders a legal selector that matches no
// namespace, silently cutting every agent off from the operator.
func TestSetupAllThreadsTheOperatorNamespace(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	const ns = "spawnery-operators-own-namespace"
	opts := Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint:     "spawnery-operator." + ns + ".svc:9443",
		Proxies:           &recordingFleet{},
		OperatorNamespace: ns,
	}

	if got := newNetworkReconciler(mgr, opts).OperatorNamespace; got != ns {
		t.Fatalf("NetworkReconciler.OperatorNamespace = %q, want %q: the "+
			"per-Network policy's egress peer would name no namespace at all", got, ns)
	}

	policy := podspec.BuildNetworkPolicy(
		&spawneryv1alpha1.Network{
			ObjectMeta: metav1.ObjectMeta{Name: "production", Namespace: "minecraft"},
		},
		newNetworkReconciler(mgr, opts).OperatorNamespace,
	)
	var operatorPeer *networkingv1.NetworkPolicyPeer
	for i := range policy.Spec.Egress {
		for j := range policy.Spec.Egress[i].To {
			if sel := policy.Spec.Egress[i].To[j].PodSelector; sel != nil &&
				sel.MatchLabels["app.kubernetes.io/component"] == "operator" {
				operatorPeer = &policy.Spec.Egress[i].To[j]
			}
		}
	}
	if operatorPeer == nil {
		t.Fatal("no egress peer carries a podSelector, so none names the operator")
	}
	if got := operatorPeer.NamespaceSelector.MatchLabels[podspec.NamespaceNameLabel]; got != ns {
		t.Errorf("the operator egress peer selects namespace %q, want %q — an empty "+
			"value here is a legal selector that matches nothing, and every agent "+
			"in every namespace stops dialling at once", got, ns)
	}
}

// Without it the Server controller would panic on its first pod, in a
// reconcile goroutine long after start.
func TestSetupAllRefusesWithoutABootstrapper(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
		// So a controller name this binary already used cannot be the failure.
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	err = SetupAll(mgr, Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		AgentEndpoint:        "spawnery-operator.spawnery-system.svc:9443",
		// Set so the (equally refused) missing Proxies cannot be the failure.
		Proxies: &recordingFleet{},
	})
	if err == nil {
		t.Fatal("SetupAll accepted a nil Bootstrapper")
	}
	if !strings.Contains(err.Error(), "bootstrapper") {
		t.Errorf("error = %q, want it to name the missing bootstrapper", err)
	}
}

// Without Proxies the ProxyGroup controller would panic on its first pod, in
// a reconcile goroutine long after start.
func TestSetupAllRefusesWithoutProxies(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
		// So a controller name this binary already used cannot be the failure.
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	err = SetupAll(mgr, Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint: "spawnery-operator.spawnery-system.svc:9443",
	})
	if err == nil {
		t.Fatal("SetupAll accepted a nil Proxies")
	}
	if !strings.Contains(err.Error(), "proxies") {
		t.Errorf("error = %q, want it to name the missing proxies", err)
	}
}

// readerlessManager returns a nil API reader. No manager controller-runtime
// builds does that, so the guard is reachable only through this.
type readerlessManager struct{ ctrl.Manager }

func (readerlessManager) GetAPIReader() client.Reader { return nil }

func TestSetupAllRefusesWithoutAnAPIReader(t *testing.T) {
	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
		// So a controller name this binary already used cannot be the failure.
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	err = SetupAll(readerlessManager{mgr}, Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint: "spawnery-operator.spawnery-system.svc:9443",
		Proxies:       &recordingFleet{},
	})
	if err == nil {
		t.Fatal("SetupAll accepted a manager with no API reader")
	}
	if !strings.Contains(err.Error(), "API reader") {
		t.Errorf("error = %q, want it to name the missing reader", err)
	}
}

func TestManagerReconcilesEndToEnd(t *testing.T) {
	c, setupCtx := testenv.Client(t)
	ns := testenv.Namespace(t, setupCtx, c)

	// Stands for what the other tests in this binary leave behind.
	foreign := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "left-behind", Namespace: testenv.Namespace(t, setupCtx, c)},
		Spec: spawneryv1alpha1.NetworkSpec{
			ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "velocity-forwarding-secret"},
		},
	}
	if err := c.Create(setupCtx, foreign); err != nil {
		t.Fatalf("create foreign network: %v", err)
	}
	t.Cleanup(func() { _ = c.Delete(setupCtx, foreign) })

	start := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: start}

	logs := &managerLog{}
	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:                  testenv.Scheme(t),
		Logger:                  logs.logger(),
		Metrics:                 metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress:  "0",
		LeaderElection:          true,
		LeaderElectionNamespace: ns,
		LeaderElectionID:        "spawnery-e2e-test",
		// The other tests in this binary leave their groups behind, and a
		// cluster-wide manager would reconcile them, re-creating their
		// Services and the node ports later tests ask for.
		Cache: cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
		// controller-runtime's name-collision check is process-global; this
		// manager has its own metrics, so the collision cannot happen.
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	opts := Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint: "spawnery-operator.spawnery-system.svc:9443",
		Proxies:       &recordingFleet{},
	}
	if err := SetupAll(mgr, opts); err != nil {
		t.Fatalf("SetupAll: %v", err)
	}

	mgrCtx, cancel := context.WithCancel(context.Background())
	mgrDone := make(chan error, 1)
	go func() { mgrDone <- mgr.Start(mgrCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-mgrDone:
			if err != nil {
				t.Errorf("manager exited with an error after context cancellation: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("manager did not stop within 20s of context cancellation")
		}
	})

	// Nobody contends the lease, so election must complete quickly.
	select {
	case <-mgr.Elected():
	case <-time.After(15 * time.Second):
		t.Fatal("manager was not elected leader within 15s")
	}

	network := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "production", Namespace: ns},
		Spec: spawneryv1alpha1.NetworkSpec{
			ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "velocity-forwarding-secret"},
		},
	}
	if err := c.Create(setupCtx, network); err != nil {
		t.Fatalf("create network: %v", err)
	}

	// The group controller only sizes against an accepted Network and would
	// otherwise fall back to its 30s retry.
	created := time.Now()
	var got spawneryv1alpha1.Network
	networkAccepted := false
	for i := 0; i < 40; i++ {
		if err := c.Get(setupCtx, types.NamespacedName{Name: network.Name, Namespace: ns}, &got); err != nil {
			t.Fatalf("get network: %v", err)
		}
		if meta.IsStatusConditionTrue(got.Status.Conditions, spawneryv1alpha1.ConditionAccepted) {
			networkAccepted = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !networkAccepted {
		t.Logf("network status: %+v", got.Status)
		t.Logf("manager log:\n%s", logs.String())
		t.Fatal("running manager never accepted the network, gave up after 20s")
	}
	t.Logf("network accepted %s after its create", time.Since(created).Round(time.Millisecond))

	group := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: network.Name},
			Type:       spawneryv1alpha1.ServerGroupEphemeral,
			Image:      "ghcr.io/spawnery/paper:1.21.4-0.1.0",
			MaxPlayers: 100,
			Scaling:    &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 2, SpareSlots: 10},
		},
	}
	if err := c.Create(setupCtx, group); err != nil {
		t.Fatalf("create server group: %v", err)
	}

	var servers spawneryv1alpha1.ServerList
	found := false
	for i := 0; i < 60; i++ {
		if err := c.List(setupCtx, &servers, client.InNamespace(ns)); err != nil {
			t.Fatalf("list servers: %v", err)
		}
		if len(servers.Items) == 1 {
			found = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !found {
		t.Logf("manager log:\n%s", logs.String())
		t.Fatalf("running manager never created a Server for the group, got %d after 30s", len(servers.Items))
	}
	srv := servers.Items[0]
	if srv.Spec.GroupRef.Name != group.Name {
		t.Fatalf("server group ref = %q, want %q", srv.Spec.GroupRef.Name, group.Name)
	}

	podFound := false
	for i := 0; i < 60; i++ {
		var pod corev1.Pod
		err := c.Get(setupCtx, types.NamespacedName{Name: srv.Name, Namespace: ns}, &pod)
		if err == nil {
			podFound = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !podFound {
		t.Logf("manager log:\n%s", logs.String())
		t.Fatal("running manager never created a pod for the server, gave up after 30s")
	}

	if err := c.Get(setupCtx, client.ObjectKeyFromObject(foreign), foreign); err != nil {
		t.Fatalf("get foreign network: %v", err)
	}
	if len(foreign.Status.Conditions) != 0 {
		t.Errorf("the manager reconciled a network outside its namespace: %+v", foreign.Status.Conditions)
	}
}

// managerLog keeps everything the manager and its reconcilers log, down to
// controller-runtime's per-reconcile V(5) lines.
type managerLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *managerLog) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, time.Now().Format("15:04:05.000")+" "+prefix+" "+args)
	}, funcr.Options{Verbosity: 5})
}

func (l *managerLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

type informerRecorder struct {
	cache.Cache
	mu    sync.Mutex
	types map[string]bool
}

func (r *informerRecorder) GetInformer(ctx context.Context, obj client.Object, opts ...cache.InformerGetOption) (cache.Informer, error) {
	r.mu.Lock()
	r.types[fmt.Sprintf("%T", obj)] = true
	r.mu.Unlock()
	return r.Cache.GetInformer(ctx, obj, opts...)
}

func (r *informerRecorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.types))
}

// The operator's readiness check waits on WatchedObjects' informers: a type
// missing there is not waited for, and one too many adds a watch nothing reads.
func TestWatchedObjectsAreWhatTheControllersWatch(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	recorder := &informerRecorder{types: map[string]bool{}}
	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:                 testenv.Scheme(t),
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Cache:                  cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
		NewCache: func(cfg *rest.Config, opts cache.Options) (cache.Cache, error) {
			inner, err := cache.New(cfg, opts)
			recorder.Cache = inner
			return recorder, err
		},
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	clock := &testClock{now: time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)}
	if err := SetupAll(mgr, Options{
		Agents:               agent.New(clock.Now, 5*time.Second),
		Clock:                clock.Now,
		StartupDeadline:      5 * time.Minute,
		PlayerStatusInterval: 30 * time.Second,
		OrphanInterval:       time.Minute,
		Registrar:            NoopRegistrar{},
		Bootstrapper: &Bootstrapper{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(),
			CA: func() []byte { return []byte("test-ca") },
		},
		AgentEndpoint:     "spawnery-operator.spawnery-system.svc:9443",
		OperatorNamespace: "spawnery-system",
		Proxies:           &recordingFleet{},
	}); err != nil {
		t.Fatalf("SetupAll: %v", err)
	}

	mgrCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(mgrCtx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("manager did not stop within 20s")
		}
	})

	var want []string
	for _, obj := range WatchedObjects() {
		want = append(want, fmt.Sprintf("%T", obj))
	}
	slices.Sort(want)

	deadline := time.Now().Add(30 * time.Second)
	for !mgr.GetCache().WaitForCacheSync(ctx) || len(recorder.seen()) < len(want) {
		if time.Now().After(deadline) {
			t.Fatalf("after 30s the controllers asked for informers %v, WatchedObjects names %v",
				recorder.seen(), want)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// A controller asks for its sources' informers one after another.
	time.Sleep(time.Second)
	if got := recorder.seen(); !slices.Equal(got, want) {
		t.Errorf("the controllers asked for informers %v, WatchedObjects names %v", got, want)
	}
}

type readerAndRetainer struct {
	*fakeDepot
	*recordingRetainer
}

func TestSetupAllRetainsBuildsOnlyWithADepotThatCan(t *testing.T) {
	mgr, err := ctrl.NewManager(testenv.Config(t), manager.Options{
		Scheme:         testenv.Scheme(t),
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
	})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	if r := newRetainer(mgr, Options{}); r != nil {
		t.Errorf("retainer without a depot = %+v, want nil", r)
	}
	if r := newRetainer(mgr, Options{Depot: &fakeDepot{}}); r != nil {
		t.Errorf("retainer for a depot that cannot retain = %+v, want nil", r)
	}
	d := &readerAndRetainer{&fakeDepot{}, &recordingRetainer{}}
	r := newRetainer(mgr, Options{Depot: d})
	if r == nil || r.Depot != DepotRetainer(d) || r.Client == nil || r.Interval != 10*time.Minute {
		t.Errorf("retainer = %+v, want the depot, the manager's client and a 10 m interval", r)
	}
}
