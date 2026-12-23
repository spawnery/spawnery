//go:build e2e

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

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/mcjoin"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/webserver"
)

func TestWebInterface(t *testing.T) {
	if os.Getenv(softwareGate) != "1" {
		t.Skip("set " + softwareGate + "=1 to run the software phase; hack/e2e.sh enables the web interface there")
	}

	sliceName := agentendpoint.SliceNameFor(podspec.WebServiceName, "web", discoveryv1.AddressTypeIPv4)
	var leaderPod string
	eventually(t, 2*time.Minute, "EndpointSlice "+sliceName+" with one ready endpoint", func() (bool, string) {
		var slice discoveryv1.EndpointSlice
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: operatorNamespace, Name: sliceName}, &slice); err != nil {
			return false, err.Error()
		}
		ready := 0
		var target string
		for _, ep := range slice.Endpoints {
			if ep.Conditions.Ready != nil && *ep.Conditions.Ready && len(ep.Addresses) > 0 {
				ready++
				if ep.TargetRef != nil && ep.TargetRef.Kind == "Pod" {
					target = ep.TargetRef.Name
				}
			}
		}
		if ready == 1 && target != "" {
			leaderPod = target
			return true, ""
		}
		return false, fmt.Sprintf("%d ready endpoint(s), target=%q", ready, target)
	})

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", startPodPortForward(t, operatorNamespace, leaderPod, 8082))
	httpClient := &http.Client{Timeout: 15 * time.Second}

	eventually(t, 30*time.Second, "web UI index responding on port-forward", func() (bool, string) {
		resp, body, err := webDo(httpClient, http.MethodGet, baseURL+"/", "alice", "viewers", false, nil)
		if err != nil {
			return false, err.Error()
		}
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Sprintf("status %d: %s", resp.StatusCode, body)
		}
		if resp.Header.Get("Content-Security-Policy") == "" {
			return false, "missing Content-Security-Policy header"
		}
		if !strings.Contains(strings.ToLower(body), "<html") {
			return false, "body is not HTML"
		}
		return true, ""
	})

	var lobbyPod, gatewayPod string

	t.Run("auth and CSRF", func(t *testing.T) {
		resp, _, err := webDo(httpClient, http.MethodGet, baseURL+"/api/v1/me", "", "", false, nil)
		if err != nil {
			t.Fatalf("GET /api/v1/me without user: %v", err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("no user header: got %d, want 401", resp.StatusCode)
		}

		resp, _, err = webDo(httpClient, http.MethodGet, baseURL+"/api/v1/me", "mallory", "strangers", false, nil)
		if err != nil {
			t.Fatalf("GET /api/v1/me with unmapped group: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("unmapped group: got %d, want 403", resp.StatusCode)
		}

		resp, _, err = webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/anything/retire",
			"ops", "operators", false, nil)
		if err != nil {
			t.Fatalf("POST without X-Spawnery-UI: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("POST without X-Spawnery-UI: got %d, want 403", resp.StatusCode)
		}

		for _, tc := range []struct {
			name   string
			origin string
			want   int
		}{
			{
				name:   "POST matching X-Forwarded-Host",
				origin: "http://panel.example.test:8082",
				want:   http.StatusNotFound,
			},
			{
				name:   "POST mismatched against X-Forwarded-Host",
				origin: "http://evil.example.test:8082",
				want:   http.StatusForbidden,
			},
		} {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost,
				baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/anything/retire", nil)
			if err != nil {
				t.Fatalf("%s: build request: %v", tc.name, err)
			}
			req.Host = "spawnery-operator-web.spawnery-system.svc:8082"
			req.Header.Set("X-authentik-username", "ops")
			req.Header.Set("X-authentik-groups", "operators")
			req.Header.Set("X-Spawnery-UI", "1")
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("X-Forwarded-Host", "panel.example.test:8082")
			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("%s: got %d, want %d", tc.name, resp.StatusCode, tc.want)
			}
		}
	})

	t.Run("viewers read me, snapshot, and SSE, and cannot read logs or retire", func(t *testing.T) {
		me := fetchMe(t, httpClient, baseURL, "alice", "viewers")
		found := false
		for _, n := range me.Networks {
			if n.Namespace == softwareNamespace {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("/api/v1/me did not list %s: %+v", softwareNamespace, me.Networks)
		}

		eventually(t, time.Minute, "snapshot shows lobby server and gateway proxy Ready", func() (bool, string) {
			s, err := fetchSnapshot(httpClient, baseURL, "alice", "viewers")
			if err != nil {
				return false, err.Error()
			}
			var serverName, proxyName string
			for _, srv := range s.Servers {
				if srv.Group == softwareServers && srv.Ready {
					serverName = srv.Name
				}
			}
			for _, prx := range s.Proxies {
				if prx.Group == softwareProxies && prx.Ready {
					proxyName = prx.Name
				}
			}
			if serverName == "" || proxyName == "" {
				return false, fmt.Sprintf("servers=%d proxies=%d", len(s.Servers), len(s.Proxies))
			}
			lobbyPod = serverName
			gatewayPod = proxyName
			return true, ""
		})
		t.Logf("snapshot ready: server=%s proxy=%s", lobbyPod, gatewayPod)

		frames := readSSE(t, baseURL+"/api/v1/networks/"+softwareNamespace+"/events", "alice", "viewers", 2)
		if frames[0].event != "snapshot" || !strings.Contains(frames[0].data, lobbyPod) {
			t.Fatalf("first SSE frame: %+v, want a snapshot naming %s", frames[0], lobbyPod)
		}
		var recent []webserver.CloudEventPayload
		if frames[1].event != "recent" {
			t.Fatalf("second SSE frame: %+v, want the recent events", frames[1])
		}
		if err := json.Unmarshal([]byte(frames[1].data), &recent); err != nil || len(recent) == 0 {
			t.Fatalf("recent events: %q (err=%v), want at least one", frames[1].data, err)
		}

		eventually(t, 90*time.Second, "the history has a measured point for the lobby", func() (bool, string) {
			var groups webserver.GroupsHistory
			var instance webserver.InstanceHistory
			for path, into := range map[string]any{
				"/history":                            &groups,
				"/instances/" + lobbyPod + "/history": &instance,
			} {
				resp, body, err := webDo(httpClient, http.MethodGet,
					baseURL+"/api/v1/networks/"+softwareNamespace+path, "alice", "viewers", false, nil)
				if err != nil {
					return false, err.Error()
				}
				if resp.StatusCode != http.StatusOK {
					return false, fmt.Sprintf("GET %s: status %d: %s", path, resp.StatusCode, body)
				}
				if err := json.Unmarshal([]byte(body), into); err != nil {
					return false, fmt.Sprintf("GET %s: %v (%s)", path, err, body)
				}
			}
			ready := groups.Groups[softwareServers].Ready
			tps := instance.TPS
			return len(ready) > 0 && ready[len(ready)-1] != nil && *ready[len(ready)-1] > 0 &&
				len(tps) > 0 && tps[len(tps)-1] != nil, fmt.Sprintf("groups=%+v instance=%+v", groups, instance)
		})

		resp, _, err := webDo(httpClient, http.MethodGet,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/logs?tail=10",
			"alice", "viewers", false, nil)
		if err != nil {
			t.Fatalf("viewer GET logs: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer GET logs: got %d, want 403", resp.StatusCode)
		}

		resp, _, err = webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/retire",
			"alice", "viewers", true, nil)
		if err != nil {
			t.Fatalf("viewer POST retire: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer POST retire: got %d, want 403", resp.StatusCode)
		}
	})

	t.Run("loggers stream server and proxy logs and cannot mutate", func(t *testing.T) {
		for _, target := range []string{lobbyPod, gatewayPod} {
			eventName, data := readFirstSSE(t,
				baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+target+"/logs?tail=50",
				"bob", "loggers")
			if eventName != "line" {
				t.Fatalf("logs for %s: got event %q, want line (data=%q)", target, eventName, data)
			}
			var line struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(data), &line); err != nil || strings.TrimSpace(line.Text) == "" {
				t.Fatalf("logs for %s: invalid line payload %q (err=%v)", target, data, err)
			}
		}

		resp, _, err := webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/retire",
			"bob", "loggers", true, nil)
		if err != nil {
			t.Fatalf("logger POST retire: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("logger POST retire: got %d, want 403", resp.StatusCode)
		}

		resp, _, err = webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/console",
			"bob", "loggers", true, map[string]string{"command": "say nope"})
		if err != nil {
			t.Fatalf("logger POST console: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("logger POST console: got %d, want 403", resp.StatusCode)
		}
	})

	t.Run("consolers gate on spec.commands.execute and send consecutive commands to server and proxy", func(t *testing.T) {
		resp, body, err := webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/console",
			"carol", "consolers", true, map[string]string{"command": "say blocked"})
		if err != nil {
			t.Fatalf("POST console while execute disabled: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "execute is not enabled on this network") {
			t.Fatalf("POST console while execute disabled: status=%d body=%q, want 403 execute disabled", resp.StatusCode, body)
		}

		setNetworkExecute(t, true)
		t.Cleanup(func() { setNetworkExecute(t, false) })

		eventually(t, 30*time.Second, "/api/v1/me sees executeEnabled=true", func() (bool, string) {
			me := fetchMe(t, httpClient, baseURL, "carol", "consolers")
			for _, n := range me.Networks {
				if n.Namespace == softwareNamespace {
					return n.ExecuteEnabled, fmt.Sprintf("executeEnabled=%t", n.ExecuteEnabled)
				}
			}
			return false, "network missing from /api/v1/me"
		})

		proxyLogBefore, err := readPodLog(softwareNamespace, gatewayPod, &corev1.PodLogOptions{Container: podspec.ProxyContainerName})
		if err != nil {
			t.Fatalf("read proxy log baseline: %v", err)
		}

		serverCmds := []string{"say web-check-one", "say web-check-two"}
		for _, cmd := range serverCmds {
			resp, body, err := webDo(httpClient, http.MethodPost,
				baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/console",
				"carol", "consolers", true, map[string]string{"command": cmd})
			if err != nil {
				t.Fatalf("POST console %q to %s: %v", cmd, lobbyPod, err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("POST console %q to %s: status=%d body=%q", cmd, lobbyPod, resp.StatusCode, body)
			}
		}

		proxyCmds := []string{"velocity info", "cloud list"}
		for _, cmd := range proxyCmds {
			resp, body, err := webDo(httpClient, http.MethodPost,
				baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+gatewayPod+"/console",
				"carol", "consolers", true, map[string]string{"command": cmd})
			if err != nil {
				t.Fatalf("POST console %q to %s: %v", cmd, gatewayPod, err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("POST console %q to %s: status=%d body=%q", cmd, gatewayPod, resp.StatusCode, body)
			}
		}

		eventually(t, 15*time.Second, "both server console commands in pod logs", func() (bool, string) {
			logs, err := readPodLog(softwareNamespace, lobbyPod, &corev1.PodLogOptions{Container: podspec.ContainerName})
			if err != nil {
				return false, err.Error()
			}
			hasOne := strings.Contains(logs, "web-check-one")
			hasTwo := strings.Contains(logs, "web-check-two")
			return hasOne && hasTwo, fmt.Sprintf("one=%t two=%t", hasOne, hasTwo)
		})

		eventually(t, 15*time.Second, "both proxy console commands in pod logs", func() (bool, string) {
			logs, err := readPodLog(softwareNamespace, gatewayPod, &corev1.PodLogOptions{Container: podspec.ProxyContainerName})
			if err != nil {
				return false, err.Error()
			}
			tail := logs
			if len(logs) >= len(proxyLogBefore) {
				tail = logs[len(proxyLogBefore):]
			}
			hasInfo := strings.Contains(tail, "Velocity")
			hasList := strings.Contains(tail, lobbyPod) || strings.Contains(tail, softwareServers)
			return hasInfo && hasList, fmt.Sprintf("info=%t list=%t tail=%q", hasInfo, hasList, tail)
		})

		// k8s.io/client-go/tools/events aggregates rapid Eventf calls with the same
		// (Regarding, Reason, Action) into a Series on the first Event, keeping the
		// first Note and incrementing Series.Count.
		eventually(t, 15*time.Second, "CommandExecuted events for server and proxy", func() (bool, string) {
			evList, err := clientset.EventsV1().Events(softwareNamespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return false, err.Error()
			}
			var serverEvents, proxyEvents int32
			var serverHasFirst, proxyHasFirst bool
			for _, ev := range evList.Items {
				if ev.Reason != "CommandExecuted" {
					continue
				}
				count := int32(1)
				if ev.Series != nil && ev.Series.Count > count {
					count = ev.Series.Count
				}
				if ev.Regarding.Kind == "Server" && ev.Regarding.Name == lobbyPod {
					serverEvents += count
					if strings.Contains(ev.Note, "say web-check-one") {
						serverHasFirst = true
					}
				}
				if ev.Regarding.Kind == "Pod" && ev.Regarding.Name == gatewayPod {
					proxyEvents += count
					if strings.Contains(ev.Note, "velocity info") {
						proxyHasFirst = true
					}
				}
			}
			return serverHasFirst && serverEvents >= 2 && proxyHasFirst && proxyEvents >= 2,
				fmt.Sprintf("server=(first=%t count=%d) proxy=(first=%t count=%d)",
					serverHasFirst, serverEvents, proxyHasFirst, proxyEvents)
		})
	})

	t.Run("watchers see the world around a player, and consolers do not", func(t *testing.T) {
		world := baseURL + "/api/v1/networks/" + softwareNamespace + "/servers/" + lobbyPod + "/world"
		resp, _, err := webDo(httpClient, http.MethodGet, world, "carol", "consolers", false, nil)
		if err != nil {
			t.Fatalf("GET world without the role: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET world without the role: got %d, want 403", resp.StatusCode)
		}

		// A server with nobody on it has no chunk loaded, and the view loads none.
		proxyPort := startPodPortForward(t, softwareNamespace, gatewayPod, 25565)
		eventually(t, 15*time.Second, "gateway port-forward listening", func() (bool, string) {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), time.Second)
			if err != nil {
				return false, err.Error()
			}
			_ = conn.Close()
			return true, ""
		})
		joinCtx, cancelJoin := context.WithTimeout(ctx, 30*time.Second)
		defer cancelJoin()
		player, err := mcjoin.Connect(joinCtx, "127.0.0.1", proxyPort, "watchedplayer")
		if err != nil {
			t.Fatalf("connect watchedplayer via gateway port-forward: %v", err)
		}
		t.Cleanup(player.Close)

		var view string
		var named, seen, moved bool
		chunks := 0
		followSSE(t, world, "erin", "watchers", time.Minute, func(f sseFrame) bool {
			switch f.event {
			case "view":
				var opened struct {
					View string `json:"view"`
				}
				if err := json.Unmarshal([]byte(f.data), &opened); err != nil || opened.View == "" {
					t.Fatalf("view frame %q: %v", f.data, err)
				}
				view = opened.View
			case "info":
				var info struct {
					World  string `json:"world"`
					Worlds []struct {
						Name string `json:"name"`
					} `json:"worlds"`
				}
				if err := json.Unmarshal([]byte(f.data), &info); err != nil {
					t.Fatalf("info frame %q: %v", f.data, err)
				}
				named = named || info.World != "" && len(info.Worlds) > 0
			case "chunks":
				var got struct {
					Chunks []struct {
						Heights []byte `json:"heights"`
						Top     []byte `json:"top"`
						Palette []byte `json:"palette"`
					} `json:"chunks"`
				}
				if err := json.Unmarshal([]byte(f.data), &got); err != nil {
					t.Fatalf("chunks frame: %v", err)
				}
				for _, c := range got.Chunks {
					if len(c.Heights) != 512 || len(c.Top) != 256 || len(c.Palette) == 0 {
						t.Fatalf("a chunk with %d bytes of heights, %d of colours and %d of palette", len(c.Heights), len(c.Top), len(c.Palette))
					}
				}
				chunks += len(got.Chunks)
			case "players":
				seen = seen || strings.Contains(f.data, `"watchedplayer"`)
			}
			if view != "" && !moved {
				moved = true
				resp, body, err := webDo(httpClient, http.MethodPost, world+"/view", "erin", "watchers", true, map[string]any{"view": view, "radius": 4})
				if err != nil || resp.StatusCode != http.StatusNoContent {
					t.Fatalf("POST world/view: %v, response %+v %q", err, resp, body)
				}
			}
			return named && seen && chunks >= 25
		})
		t.Logf("%d chunks of the lobby's world arrived", chunks)
	})

	t.Run("operators retire and unretire the lobby server", func(t *testing.T) {
		// An empty server drains straight from Retiring to Terminating; keep one
		// player connected so the server stays in Retiring until unretired.
		proxyPort := startPodPortForward(t, softwareNamespace, gatewayPod, 25565)
		proxyAddr := fmt.Sprintf("127.0.0.1:%d", proxyPort)
		eventually(t, 15*time.Second, "gateway port-forward listening", func() (bool, string) {
			conn, err := net.DialTimeout("tcp", proxyAddr, time.Second)
			if err != nil {
				return false, err.Error()
			}
			_ = conn.Close()
			return true, ""
		})
		joinCtx, cancelJoin := context.WithTimeout(ctx, 30*time.Second)
		defer cancelJoin()
		player, err := mcjoin.Connect(joinCtx, "127.0.0.1", proxyPort, "webplayer")
		if err != nil {
			t.Fatalf("connect webplayer via gateway port-forward: %v", err)
		}
		t.Cleanup(player.Close)

		eventually(t, 30*time.Second, "snapshot reports webplayer on lobby server", func() (bool, string) {
			s, err := fetchSnapshot(httpClient, baseURL, "dave", "operators")
			if err != nil {
				return false, err.Error()
			}
			for _, srv := range s.Servers {
				if srv.Name == lobbyPod {
					return srv.Players >= 1, fmt.Sprintf("players=%d", srv.Players)
				}
			}
			return false, lobbyPod + " not in snapshot"
		})

		resp, body, err := webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/retire",
			"dave", "operators", true, nil)
		if err != nil {
			t.Fatalf("POST retire %s: %v", lobbyPod, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST retire %s: status=%d body=%q", lobbyPod, resp.StatusCode, body)
		}

		eventually(t, 30*time.Second, "snapshot shows lobby server retiring", func() (bool, string) {
			s, err := fetchSnapshot(httpClient, baseURL, "dave", "operators")
			if err != nil {
				return false, err.Error()
			}
			for _, srv := range s.Servers {
				if srv.Name == lobbyPod {
					return srv.Retiring, fmt.Sprintf("retiring=%t phase=%s", srv.Retiring, srv.Phase)
				}
			}
			return false, lobbyPod + " not in snapshot"
		})

		resp, body, err = webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/servers/"+lobbyPod+"/unretire",
			"dave", "operators", true, nil)
		if err != nil {
			t.Fatalf("POST unretire %s: %v", lobbyPod, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST unretire %s: status=%d body=%q", lobbyPod, resp.StatusCode, body)
		}

		eventually(t, 30*time.Second, "snapshot shows lobby server Ready and held", func() (bool, string) {
			s, err := fetchSnapshot(httpClient, baseURL, "dave", "operators")
			if err != nil {
				return false, err.Error()
			}
			for _, srv := range s.Servers {
				if srv.Name == lobbyPod {
					return srv.Ready && !srv.Retiring && srv.Held,
						fmt.Sprintf("ready=%t retiring=%t held=%t phase=%s", srv.Ready, srv.Retiring, srv.Held, srv.Phase)
				}
			}
			return false, lobbyPod + " not in snapshot"
		})
	})

	t.Run("consolers force-stop the lobby server and a replacement reaches Ready", func(t *testing.T) {
		resp, body, err := webDo(httpClient, http.MethodPost,
			baseURL+"/api/v1/networks/"+softwareNamespace+"/instances/"+lobbyPod+"/forcestop",
			"carol", "consolers", true, nil)
		if err != nil {
			t.Fatalf("POST forcestop %s: %v", lobbyPod, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST forcestop %s: status=%d body=%q", lobbyPod, resp.StatusCode, body)
		}

		eventually(t, 15*time.Second, "ForceStopped warning event on lobby server", func() (bool, string) {
			evList, err := clientset.EventsV1().Events(softwareNamespace).List(ctx, metav1.ListOptions{})
			if err != nil {
				return false, err.Error()
			}
			for _, ev := range evList.Items {
				if ev.Type == corev1.EventTypeWarning &&
					ev.Reason == "ForceStopped" &&
					ev.Regarding.Kind == "Server" &&
					ev.Regarding.Name == lobbyPod {
					return true, ""
				}
			}
			return false, "no Warning ForceStopped event for Server/" + lobbyPod
		})

		eventually(t, 3*time.Minute, "replacement lobby server reaches Ready", func() (bool, string) {
			s, err := fetchSnapshot(httpClient, baseURL, "carol", "consolers")
			if err != nil {
				return false, err.Error()
			}
			for _, srv := range s.Servers {
				if srv.Group == softwareServers && srv.Name != lobbyPod && srv.Ready {
					return true, ""
				}
			}
			return false, fmt.Sprintf("servers=%d, waiting for Ready replacement of %s", len(s.Servers), lobbyPod)
		})
	})

	t.Run("the operator was never denied", theOperatorWasNeverDenied)
}

// kubectl port-forward resolves Services via spec.selector, which the
// leader-published web Service omits; forward directly to the target Pod.
func startPodPortForward(t *testing.T, namespace, podName string, remotePort int) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free local port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	pfCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(pfCtx, "kubectl", "port-forward",
		"-n", namespace,
		"--address", "127.0.0.1",
		"pod/"+podName,
		fmt.Sprintf("%d:%d", port, remotePort),
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start kubectl port-forward to %s/%s:%d: %v", namespace, podName, remotePort, err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() && stderr.Len() > 0 {
			t.Logf("kubectl port-forward (%s/%s:%d) stderr:\n%s", namespace, podName, remotePort, stderr.String())
		}
	})
	return port
}

func webDo(c *http.Client, method, url, user, groups string, uiHeader bool, body any) (*http.Response, string, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, "", err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return nil, "", err
	}
	if user != "" {
		req.Header.Set("X-authentik-username", user)
	}
	if groups != "" {
		req.Header.Set("X-authentik-groups", groups)
	}
	if uiHeader {
		req.Header.Set("X-Spawnery-UI", "1")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp, "", err
	}
	return resp, string(raw), nil
}

type meResponse struct {
	User     string                    `json:"user"`
	Groups   []string                  `json:"groups"`
	Networks []webserver.NetworkAccess `json:"networks"`
}

func fetchMe(t *testing.T, c *http.Client, baseURL, user, groups string) meResponse {
	t.Helper()
	resp, body, err := webDo(c, http.MethodGet, baseURL+"/api/v1/me", user, groups, false, nil)
	if err != nil {
		t.Fatalf("GET /api/v1/me: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/me: status=%d body=%q", resp.StatusCode, body)
	}
	var out meResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode /api/v1/me: %v (%q)", err, body)
	}
	return out
}

func fetchSnapshot(c *http.Client, baseURL, user, groups string) (webserver.Snapshot, error) {
	resp, body, err := webDo(c, http.MethodGet, baseURL+"/api/v1/networks/"+softwareNamespace+"/snapshot", user, groups, false, nil)
	if err != nil {
		return webserver.Snapshot{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return webserver.Snapshot{}, fmt.Errorf("status %d: %s", resp.StatusCode, body)
	}
	var out webserver.Snapshot
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return webserver.Snapshot{}, fmt.Errorf("decode snapshot: %w", err)
	}
	return out, nil
}

type sseFrame struct{ event, data string }

func readFirstSSE(t *testing.T, url, user, groups string) (string, string) {
	t.Helper()
	first := readSSE(t, url, user, groups, 1)[0]
	return first.event, first.data
}

func readSSE(t *testing.T, url, user, groups string, count int) []sseFrame {
	t.Helper()
	var frames []sseFrame
	followSSE(t, url, user, groups, 15*time.Second, func(f sseFrame) bool {
		frames = append(frames, f)
		return len(frames) == count
	})
	return frames
}

// followSSE hands every frame to done until it says that this was the last.
func followSSE(t *testing.T, url, user, groups string, within time.Duration, done func(sseFrame) bool) {
	t.Helper()
	sseCtx, cancel := context.WithTimeout(ctx, within)
	defer cancel()

	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build SSE request %s: %v", url, err)
	}
	req.Header.Set("X-authentik-username", user)
	req.Header.Set("X-authentik-groups", groups)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("open SSE %s: status=%d body=%q", url, resp.StatusCode, string(body))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	seen := map[string]int{}
	var frame sseFrame
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			frame.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			frame.data = strings.TrimPrefix(line, "data: ")
		case line == "" && frame.event != "":
			seen[frame.event]++
			if done(frame) {
				return
			}
			frame = sseFrame{}
		}
	}
	t.Fatalf("SSE %s ended before what was waited for, frames so far: %v (err=%v)", url, seen, scanner.Err())
}

func setNetworkExecute(t *testing.T, enabled bool) {
	t.Helper()
	var netObj spawneryv1alpha1.Network
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: softwareNamespace, Name: "software"}, &netObj); err != nil {
		t.Fatalf("get Network/software: %v", err)
	}
	patch := client.MergeFrom(netObj.DeepCopy())
	if netObj.Spec.Commands == nil {
		netObj.Spec.Commands = &spawneryv1alpha1.NetworkCommands{}
	}
	netObj.Spec.Commands.Execute = enabled
	if err := k8s.Patch(ctx, &netObj, patch); err != nil {
		t.Fatalf("patch Network/software execute=%t: %v", enabled, err)
	}
}
