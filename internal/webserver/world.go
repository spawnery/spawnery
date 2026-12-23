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
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/worldview"
)

const defaultWorldRadius = 8

// A variable for the test.
var worldWriteTimeout = 20 * time.Second

type openView struct {
	user   string
	viewer *worldview.Viewer
}

// worldViews finds the open stream a moved view belongs to.
type worldViews struct {
	mu   sync.Mutex
	open map[string]openView
}

func (v *worldViews) add(user string, viewer *worldview.Viewer) (string, func()) {
	id := rand.Text()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.open == nil {
		v.open = make(map[string]openView)
	}
	v.open[id] = openView{user: user, viewer: viewer}
	return id, func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		delete(v.open, id)
	}
}

func (v *worldViews) find(user, id string) *worldview.Viewer {
	v.mu.Lock()
	defer v.mu.Unlock()
	if view, ok := v.open[id]; ok && view.user == user {
		return view.viewer
	}
	return nil
}

type worldStateJSON struct {
	Name    string   `json:"name"`
	MinY    int32    `json:"minY"`
	MaxY    int32    `json:"maxY"`
	Spawn   [3]int32 `json:"spawn"`
	Time    int64    `json:"time"`
	Sky     bool     `json:"sky"`
	Players int32    `json:"players"`
}

type worldInfoJSON struct {
	// World is the viewer's, not the one the server reads for somebody else.
	World  string           `json:"world"`
	Worlds []worldStateJSON `json:"worlds"`
	Paused bool             `json:"paused"`
}

// The byte fields are base64 in JSON and laid out as in the proto's WorldChunk.
type worldChunkJSON struct {
	X         int32  `json:"x"`
	Z         int32  `json:"z"`
	Heights   []byte `json:"heights"`
	Top       []byte `json:"top"`
	Side      []byte `json:"side"`
	Light     []byte `json:"light"`
	Palette   []byte `json:"palette"`
	Ground    []byte `json:"ground,omitempty"`
	GroundTop []byte `json:"groundTop,omitempty"`
	Leaves    []byte `json:"leaves,omitempty"`
}

type worldChunksJSON struct {
	World  string           `json:"world"`
	Reset  bool             `json:"reset"`
	Gone   [][2]int32       `json:"gone"`
	Chunks []worldChunkJSON `json:"chunks"`
}

type worldPlayerJSON struct {
	UUID  string  `json:"uuid"`
	Name  string  `json:"name"`
	World string  `json:"world"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Z     float64 `json:"z"`
	Yaw   float32 `json:"yaw"`
}

func worldInfoView(u worldview.Update) worldInfoJSON {
	out := worldInfoJSON{World: u.World, Worlds: []worldStateJSON{}, Paused: u.Info.GetPaused()}
	for _, w := range u.Info.GetWorlds() {
		out.Worlds = append(out.Worlds, worldStateJSON{
			Name: w.GetName(), MinY: w.GetMinY(), MaxY: w.GetMaxY(),
			Spawn: [3]int32{w.GetSpawnX(), w.GetSpawnY(), w.GetSpawnZ()},
			Time:  w.GetTime(), Sky: w.GetSky(), Players: w.GetPlayers(),
		})
	}
	return out
}

func worldChunksView(u worldview.Update) worldChunksJSON {
	out := worldChunksJSON{World: u.World, Reset: u.Reset, Gone: [][2]int32{}, Chunks: []worldChunkJSON{}}
	for _, pos := range u.Gone {
		out.Gone = append(out.Gone, [2]int32{pos.X, pos.Z})
	}
	for _, c := range u.Chunks {
		out.Chunks = append(out.Chunks, worldChunkJSON{
			X: c.GetX(), Z: c.GetZ(), Heights: c.GetHeights(), Top: c.GetTop(), Side: c.GetSide(),
			Light: c.GetLight(), Palette: c.GetPalette(),
			Ground: c.GetGround(), GroundTop: c.GetGroundTop(), Leaves: c.GetLeaves(),
		})
	}
	return out
}

func worldPlayersView(players []*agentpb.WorldPlayer) []worldPlayerJSON {
	out := make([]worldPlayerJSON, 0, len(players))
	for _, p := range players {
		out = append(out, worldPlayerJSON{
			UUID: p.GetUuid(), Name: p.GetName(), World: p.GetWorld(),
			X: p.GetX(), Y: p.GetY(), Z: p.GetZ(), Yaw: p.GetYaw(),
		})
	}
	return out
}

func parseWorldView(q url.Values) (worldview.View, error) {
	view := worldview.View{World: q.Get("world"), Radius: defaultWorldRadius, AtSpawn: q.Get("x") == "" && q.Get("z") == ""}
	for name, field := range map[string]*int32{"x": &view.X, "z": &view.Z, "radius": &view.Radius} {
		raw := q.Get(name)
		if raw == "" && (name == "radius" || view.AtSpawn) {
			continue
		}
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return worldview.View{}, errors.New(name + " must be a chunk count")
		}
		*field = int32(n)
	}
	return view, nil
}

func (s *Server) handleWorld(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	p, ok := s.requireRole(w, r, ns, RoleWatch)
	if !ok {
		return
	}
	if s.opts.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "the world view is not configured")
		return
	}
	view, err := parseWorldView(r.URL.Query())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	pod, err := ResolveManagedPod(r.Context(), s.reader, ns, name)
	if err == nil && pod.Role != podspec.RoleServer {
		err = ErrPodNotFound
	}
	if err != nil {
		if errors.Is(err, ErrNoNetwork) || errors.Is(err, ErrPodNotFound) || errors.Is(err, ErrPodNotManaged) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "could not resolve the server")
		return
	}
	podUID := string(pod.Pod.UID)
	agent := s.opts.Snapshots.Agents.Lookup(podUID)
	if !agent.Connected {
		writeJSONError(w, http.StatusConflict, "the server's agent is not connected")
		return
	}
	if !agent.WorldView {
		writeJSONError(w, http.StatusConflict, "the server's agent cannot show its worlds")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	viewer, err := s.opts.Worlds.Open(podUID, view)
	switch {
	case errors.Is(err, worldview.ErrTooManyViews), errors.Is(err, worldview.ErrTooManyServers):
		writeJSONError(w, http.StatusTooManyRequests, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer viewer.Close()
	id, forget := s.worldViews.add(p.User, viewer)
	defer forget()
	log.FromContext(r.Context()).WithName("webserver").Info("a world view was opened",
		"namespace", ns, "server", name, "issuer", clipRunes(p.User, issuerMaxRunes))

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// A browser that is there but reads nothing would keep the server working.
	conn := http.NewResponseController(w)
	defer func() { _ = conn.SetWriteDeadline(time.Time{}) }()
	send := func(event string, v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(worldWriteTimeout))
		return writeSSEFrame(w, flusher, event, data)
	}
	// Not "open": an EventSource fires an event of that name itself.
	if err := send("view", struct {
		View string `json:"view"`
	}{id}); err != nil {
		return
	}

	ticker := time.NewTicker(sseKeepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.streamCtx.Done():
			return
		case <-viewer.Done():
			if viewer.Lost() {
				_ = send("lost", struct{}{})
			}
			return
		case <-viewer.Wake():
			if err := sendWorldUpdate(viewer.Take(), send); err != nil {
				return
			}
		case <-ticker.C:
			_ = conn.SetWriteDeadline(time.Now().Add(worldWriteTimeout))
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			if err := conn.Flush(); err != nil {
				return
			}
		}
	}
}

func sendWorldUpdate(u worldview.Update, send func(string, any) error) error {
	if u.Info != nil {
		if err := send("info", worldInfoView(u)); err != nil {
			return err
		}
	}
	if u.Elsewhere != nil {
		if err := send("state", struct {
			Elsewhere bool `json:"elsewhere"`
		}{*u.Elsewhere}); err != nil {
			return err
		}
	}
	if u.Reset || len(u.Gone) > 0 || len(u.Chunks) > 0 {
		if err := send("chunks", worldChunksView(u)); err != nil {
			return err
		}
	}
	if u.Players != nil {
		return send("players", worldPlayersView(u.Players))
	}
	return nil
}

func (s *Server) handleWorldView(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireRole(w, r, r.PathValue("namespace"), RoleWatch)
	if !ok {
		return
	}
	var body struct {
		View   string `json:"view"`
		World  string `json:"world"`
		X      *int32 `json:"x"`
		Z      *int32 `json:"z"`
		Radius int32  `json:"radius"`
		Fresh  bool   `json:"fresh"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	viewer := s.worldViews.find(p.User, body.View)
	if viewer == nil {
		writeJSONError(w, http.StatusNotFound, "no such world view")
		return
	}
	view := worldview.View{World: body.World, Radius: body.Radius, AtSpawn: body.X == nil || body.Z == nil, Fresh: body.Fresh}
	if !view.AtSpawn {
		view.X, view.Z = *body.X, *body.Z
	}
	viewer.Move(view)
	w.WriteHeader(http.StatusNoContent)
}
