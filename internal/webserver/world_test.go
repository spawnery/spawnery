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
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/worldview"
)

const worldPath = "/api/v1/networks/net-a/servers/lobby-1/world"

// watchedServer is a pod whose agent answers nothing by itself.
type watchedServer struct {
	mu    sync.Mutex
	asked []*agentpb.WatchWorld
	down  time.Duration
}

func (s *watchedServer) Send(_ string, msg *agentpb.OperatorToServer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, msg.GetWatchWorld())
	return true
}

func (s *watchedServer) setDown(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = d
}

func (s *watchedServer) getDown(string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.down
}

func (s *watchedServer) last() *agentpb.WatchWorld {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.asked) == 0 {
		return nil
	}
	return s.asked[len(s.asked)-1]
}

type worldFixture struct {
	*testFixture
	t      *testing.T
	server *watchedServer
	worlds *worldview.Registry
	agents *agent.Registry
	http   *httptest.Server
	stop   func()
}

func newWorldFixture(t *testing.T) *worldFixture {
	f := &worldFixture{
		testFixture: newTestFixture(t,
			makeNetwork("net-a", "alpha", false),
			makeManagedPod("net-a", "lobby-1", podspec.RoleServer, corev1.PodRunning),
			makeManagedPod("net-a", "proxy-1", podspec.RoleProxy, corev1.PodRunning),
		),
		t: t, server: &watchedServer{},
	}
	f.worlds = worldview.New(worldview.Options{Sender: f.server, Down: f.server.getDown, Clock: time.Now})
	f.srv.opts.Worlds = f.worlds
	f.agents = f.srv.opts.Snapshots.Agents
	f.agents.Connect("uid-lobby-1", agent.RoleServer)
	f.agents.ReportWorldView("uid-lobby-1", true)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.worlds.Start(ctx)
	}()
	f.stop = func() {
		cancel()
		<-done
	}
	f.http = httptest.NewServer(f.srv.Handler())
	t.Cleanup(func() {
		f.stop()
		f.http.CloseClientConnections()
		f.http.Close()
	})
	return f
}

type worldStream struct {
	t      *testing.T
	reader *bufio.Reader
	close  func()
}

func (f *worldFixture) open(user, query string) *worldStream {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.http.URL+worldPath+query, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("X-authentik-username", user)
	req.Header.Set("X-authentik-groups", "watchers")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		f.t.Fatalf("opening the world: status %d", resp.StatusCode)
	}
	stop := func() {
		cancel()
		_ = resp.Body.Close()
	}
	f.t.Cleanup(stop)
	return &worldStream{t: f.t, reader: bufio.NewReader(resp.Body), close: stop}
}

// next reads up to the next event of that name and decodes it.
func (s *worldStream) next(event string, into any) {
	s.t.Helper()
	found := false
	for {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			s.t.Fatalf("waiting for %q: %v", event, err)
		}
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			found = name == event
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && found {
			if err := json.Unmarshal([]byte(data), into); err != nil {
				s.t.Fatalf("%s: %v in %s", event, err, data)
			}
			return
		}
	}
}

func (f *worldFixture) eventually(what string, ok func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	f.t.Fatalf("never happened: %s", what)
}

func TestTheWorldReachesTheBrowser(t *testing.T) {
	f := newWorldFixture(t)
	s := f.open("alice", "?world=minecraft:overworld&x=3&z=-2&radius=1")
	var opened struct{ View string }
	s.next("view", &opened)
	if opened.View == "" {
		t.Fatal("the stream did not name its view")
	}
	f.eventually("the watch was sent", func() bool { return f.server.last() != nil })
	w := f.server.last()
	if w.GetMinX() != 2 || w.GetMaxX() != 4 || w.GetMinZ() != -3 || w.GetMaxZ() != -1 {
		t.Fatalf("asked for the wrong area: %v", w)
	}

	f.worlds.Deliver("uid-lobby-1", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldInfo{WorldInfo: &agentpb.WorldInfo{
		Watch: w.GetWatch(), World: "minecraft:overworld",
		Worlds: []*agentpb.WorldState{{Name: "minecraft:overworld", MinY: -64, MaxY: 320, SpawnX: 8, SpawnY: 70, SpawnZ: 9, Time: 6000, Sky: true, Players: 1}},
	}}})
	var info worldInfoJSON
	s.next("info", &info)
	if info.World != "minecraft:overworld" || len(info.Worlds) != 1 || info.Worlds[0].Spawn != [3]int32{8, 70, 9} || !info.Worlds[0].Sky {
		t.Errorf("info = %+v", info)
	}

	heights := make([]byte, 512)
	heights[0], heights[1] = 0, 64
	f.worlds.Deliver("uid-lobby-1", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldChunks{WorldChunks: &agentpb.WorldChunks{
		Watch: w.GetWatch(),
		Chunks: []*agentpb.WorldChunk{{
			X: 3, Z: -2, Heights: heights, Top: make([]byte, 256), Side: make([]byte, 256),
			Light: make([]byte, 128), Palette: []byte{10, 20, 30},
		}},
	}}})
	// The reset of a new view may come on its own, before or after the info.
	var chunks worldChunksJSON
	for len(chunks.Chunks) == 0 {
		s.next("chunks", &chunks)
	}
	if len(chunks.Chunks) != 1 || chunks.Chunks[0].X != 3 || chunks.Chunks[0].Z != -2 ||
		len(chunks.Chunks[0].Heights) != 512 || chunks.Chunks[0].Heights[1] != 64 || string(chunks.Chunks[0].Palette) != "\x0a\x14\x1e" {
		t.Errorf("chunks = %+v", chunks)
	}

	f.worlds.Deliver("uid-lobby-1", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldPlayers{WorldPlayers: &agentpb.WorldPlayers{
		Watch:   w.GetWatch(),
		Players: []*agentpb.WorldPlayer{{Uuid: "u-1", Name: "Steve", World: "minecraft:overworld", X: 1.5, Y: 70, Z: -2.5, Yaw: 90}},
	}}})
	var players []worldPlayerJSON
	s.next("players", &players)
	if len(players) != 1 || players[0] != (worldPlayerJSON{UUID: "u-1", Name: "Steve", World: "minecraft:overworld", X: 1.5, Y: 70, Z: -2.5, Yaw: 90}) {
		t.Errorf("players = %+v", players)
	}
}

func TestOnlyTheUserWhoOpenedAViewMovesIt(t *testing.T) {
	f := newWorldFixture(t)
	s := f.open("alice", "")
	var opened struct{ View string }
	s.next("view", &opened)
	body := `{"view":"` + opened.View + `","world":"minecraft:the_nether","x":50,"z":0,"radius":2}`

	if rr := doReq(t, f.srv.Handler(), http.MethodPost, worldPath+"/view", "bob", "watchers", body); rr.Code != http.StatusNotFound {
		t.Errorf("another user's move: status %d, want 404", rr.Code)
	}
	if rr := doReq(t, f.srv.Handler(), http.MethodPost, worldPath+"/view", "alice", "watchers", body); rr.Code != http.StatusNoContent {
		t.Fatalf("move: status %d, want 204: %s", rr.Code, rr.Body.String())
	}
	f.eventually("the server was asked for the new area", func() bool {
		w := f.server.last()
		return w.GetWorld() == "minecraft:the_nether" && w.GetMinX() == 48 && w.GetMaxX() == 52
	})

	s.close()
	f.eventually("the watch ended with the stream", func() bool { return f.server.last().GetStop() })
	if rr := doReq(t, f.srv.Handler(), http.MethodPost, worldPath+"/view", "alice", "watchers", body); rr.Code != http.StatusNotFound {
		t.Errorf("moving a closed view: status %d, want 404", rr.Code)
	}
}

func TestALostServerEndsTheStreamWithAReason(t *testing.T) {
	f := newWorldFixture(t)
	s := f.open("alice", "")
	f.server.setDown(time.Minute)
	var nothing struct{}
	s.next("lost", &nothing)
}

func TestAnOperatorThatStopsDoesNotCallTheServerLost(t *testing.T) {
	f := newWorldFixture(t)
	s := f.open("alice", "")
	f.stop()
	rest, err := io.ReadAll(s.reader)
	if err != nil {
		t.Fatalf("the stream did not end cleanly: %v", err)
	}
	if strings.Contains(string(rest), "event: lost") {
		t.Errorf("the browser was told that the server is gone: %s", rest)
	}
}

func TestABrowserThatStopsReadingEndsTheWatch(t *testing.T) {
	was := worldWriteTimeout
	worldWriteTimeout = 200 * time.Millisecond
	defer func() { worldWriteTimeout = was }()
	f := newWorldFixture(t)
	f.open("alice", "")
	watch := f.server.last().GetWatch()
	filler := strings.Repeat("x", 200)
	n := 0
	f.eventually("the watch ended", func() bool {
		n++
		players := make([]*agentpb.WorldPlayer, 1000)
		for i := range players {
			players[i] = &agentpb.WorldPlayer{Uuid: filler, Name: filler, World: filler, X: float64(n)}
		}
		f.worlds.Deliver("uid-lobby-1", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldPlayers{WorldPlayers: &agentpb.WorldPlayers{
			Watch: watch, Players: players,
		}}})
		return f.server.last().GetStop()
	})
}

func TestOpeningAWorldIsLoggedWithTheUser(t *testing.T) {
	f := newWorldFixture(t)
	var mu sync.Mutex
	var lines []string
	logger := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, prefix+" "+args)
	}, funcr.Options{})
	ctx, cancel := context.WithCancel(log.IntoContext(context.Background(), logger))
	req := httptest.NewRequest(http.MethodGet, worldPath, nil).WithContext(ctx)
	req.Header.Set("X-authentik-username", "alice")
	req.Header.Set("X-authentik-groups", "watchers")
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}()
	f.eventually("a line names the user and the server", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, "a world view was opened") && strings.Contains(line, `"issuer"="alice"`) && strings.Contains(line, `"server"="lobby-1"`)
		})
	})
	cancel()
	<-done
}

func TestWhoAndWhatCannotBeWatched(t *testing.T) {
	f := newWorldFixture(t)
	get := func(path, groups string) int {
		t.Helper()
		return doReq(t, f.srv.Handler(), http.MethodGet, path, "alice", groups, "").Code
	}
	for _, group := range []string{"viewers", "loggers", "operators", "consolers"} {
		if code := get(worldPath, group); code != http.StatusForbidden {
			t.Errorf("%s opened a world: status %d, want 403", group, code)
		}
		if rr := doReq(t, f.srv.Handler(), http.MethodPost, worldPath+"/view", "alice", group, `{}`); rr.Code != http.StatusForbidden {
			t.Errorf("%s moved a view: status %d, want 403", group, rr.Code)
		}
	}
	for name, want := range map[string]int{"proxy-1": http.StatusNotFound, "nobody": http.StatusNotFound} {
		if code := get("/api/v1/networks/net-a/servers/"+name+"/world", "watchers"); code != want {
			t.Errorf("%s: status %d, want %d", name, code, want)
		}
	}
	for _, query := range []string{"?x=1", "?x=a&z=1", "?radius=big"} {
		if code := get(worldPath+query, "watchers"); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", query, code)
		}
	}

	f.agents.ReportWorldView("uid-lobby-1", false)
	if code := get(worldPath, "watchers"); code != http.StatusConflict {
		t.Errorf("an agent without the world view: status %d, want 409", code)
	}
	f.agents.ReportWorldView("uid-lobby-1", true)
	f.agents.Disconnect("uid-lobby-1")
	if code := get(worldPath, "watchers"); code != http.StatusConflict {
		t.Errorf("an agent without a stream: status %d, want 409", code)
	}
	f.agents.Connect("uid-lobby-1", agent.RoleServer)

	for range worldview.MaxViews {
		f.open("alice", "")
	}
	if code := get(worldPath, "watchers"); code != http.StatusTooManyRequests {
		t.Errorf("one view too many: status %d, want 429", code)
	}

	f.srv.opts.Worlds = nil
	if code := get(worldPath, "watchers"); code != http.StatusServiceUnavailable {
		t.Errorf("no world view: status %d, want 503", code)
	}
}
