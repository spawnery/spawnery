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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/netstatus"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/testenv"
	"github.com/spawnery/spawnery/internal/webserver"
	"github.com/spawnery/spawnery/internal/webserver/ui"
)

func TestWebEndpointFollowsTheLeader(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: podspec.WebServiceName, Namespace: ns},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{
			Name: "web", Port: 8082, Protocol: corev1.ProtocolTCP,
		}}},
	}
	if err := c.Create(ctx, svc); err != nil {
		t.Fatalf("create Service: %v", err)
	}

	netObj := &spawneryv1alpha1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: ns},
		Spec: spawneryv1alpha1.NetworkSpec{
			ForwardingSecretRef: spawneryv1alpha1.ObjectRef{Name: "fwd"},
		},
	}
	if err := c.Create(ctx, netObj); err != nil {
		t.Fatalf("create Network: %v", err)
	}

	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}

	mgr, err := ctrl.NewManager(testenv.Config(t), managerOptions(managerFlags{
		leaderElect: true, operatorNamespace: ns, watchNamespace: ns, metricsAddr: "0", probeAddr: "0",
	}))
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	direct, err := newDirectClient(testenv.Config(t), mgr)
	if err != nil {
		t.Fatalf("direct client: %v", err)
	}

	registry := agent.New(time.Now, 5*time.Second)
	matches := match.New(time.Now)
	state := netstate.Source{Reader: mgr.GetClient(), Agents: registry, Matches: matches}
	status := netstatus.Source{Reader: mgr.GetClient(), Agents: registry, Matches: matches, Clock: time.Now}
	snapshots := &webserver.SnapshotSource{
		Reader:  mgr.GetClient(),
		Agents:  registry,
		Matches: matches,
		State:   state,
		Status:  status,
		Clock:   time.Now,
	}
	hub := webserver.NewHub(snapshots, webserver.DefaultRefreshInterval)
	if err := mgr.Add(hub); err != nil {
		t.Fatalf("add hub: %v", err)
	}
	history := webserver.NewHistory(snapshots, mgr.GetClient(), ns)
	if err := mgr.Add(history); err != nil {
		t.Fatalf("add history: %v", err)
	}

	auth := webserver.AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants:          []webserver.Grant{{Role: webserver.RoleView, Group: "viewers"}},
		WatchNamespace:  ns,
	}
	webSrv, err := webserver.New(webserver.Options{
		Addr:      "127.0.0.1:0",
		Auth:      auth,
		Reader:    mgr.GetClient(),
		Snapshots: snapshots,
		Hub:       hub,
		History:   history,
		Writer:    agentserver.KubeWriter{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Clock: time.Now},
		StaticFS:  ui.FS(),
		Recorder:  mgr.GetEventRecorder("webserver"),
	})
	if err != nil {
		t.Fatalf("new webserver: %v", err)
	}
	if err := mgr.Add(webSrv); err != nil {
		t.Fatalf("add webserver: %v", err)
	}

	pod := agentendpoint.Identity{
		Name:     "op-web",
		Hostname: hostname,
		UID:      types.UID("uid-web"),
		IPs:      []string{"10.0.0.2"},
	}
	if err := mgr.Add(webPublisher(direct, ns, 8082, pod, webSrv.Serving(), true)); err != nil {
		t.Fatalf("add web publisher: %v", err)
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

	wantSlice := agentendpoint.SliceNameFor(podspec.WebServiceName, "web", discoveryv1.AddressTypeIPv4)
	within(t, 20*time.Second, "web EndpointSlice "+wantSlice+" to be published", func() (bool, string) {
		var slice discoveryv1.EndpointSlice
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: wantSlice}, &slice); err != nil {
			return false, err.Error()
		}
		if len(slice.Endpoints) != 1 || slice.Endpoints[0].TargetRef == nil {
			return false, fmt.Sprintf("endpoints = %+v", slice.Endpoints)
		}
		if slice.Endpoints[0].TargetRef.UID != pod.UID {
			return false, fmt.Sprintf("uid = %s, want %s", slice.Endpoints[0].TargetRef.UID, pod.UID)
		}
		if len(slice.Ports) != 1 || slice.Ports[0].Name == nil || *slice.Ports[0].Name != "web" ||
			slice.Ports[0].Port == nil || *slice.Ports[0].Port != 8082 {
			return false, fmt.Sprintf("ports = %+v", slice.Ports)
		}
		return true, ""
	})

	addr := webSrv.Addr()
	if addr == "" {
		t.Fatal("webServer.Addr() is empty after Serving() closed")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/v1/me", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-authentik-username", "alice")
	req.Header.Set("X-authentik-groups", "viewers")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/me: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		User     string                    `json:"user"`
		Networks []webserver.NetworkAccess `json:"networks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /api/v1/me: %v", err)
	}
	if body.User != "alice" {
		t.Errorf("user = %q, want alice", body.User)
	}
	if len(body.Networks) != 1 || body.Networks[0].Namespace != ns || body.Networks[0].Name != "main" {
		t.Errorf("networks = %+v, want [{Namespace:%s Name:main}]", body.Networks, ns)
	}
}
