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

// Package worldview shares one WatchWorld per game server between everybody
// looking at it, and keeps what the server sent for as long as somebody does.
package worldview

import (
	"cmp"
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/spawnery/spawnery/internal/agentpb"
)

const (
	MaxServers = 8
	MaxViews   = 16
	// MaxRadius makes one view the 33 by 33 chunks an agent watches at most.
	MaxRadius = 16

	maxSide = 2*MaxRadius + 1
	// renewEvery leaves two misses before the agent's 30 seconds are over.
	renewEvery = 10 * time.Second
	// sendEvery bounds what a dragged map sends: a full outbox cuts the
	// agent's session.
	sendEvery = 250 * time.Millisecond
	lostAfter = 10 * time.Second
	// confirmWithin is ten times what a first pass over the largest area took.
	confirmWithin = 15 * time.Second
	chunksAtOnce  = 64
	maxPlayers    = 1000
	maxWorlds     = 256
	maxNameBytes  = 256
)

var (
	ErrTooManyViews   = errors.New("too many world views are open")
	ErrTooManyServers = errors.New("too many servers are being watched")
	ErrStopped        = errors.New("the world view has stopped")
)

type Sender interface {
	Send(podUID string, msg *agentpb.OperatorToServer) bool
}

type Pos struct{ X, Z int32 }

// View is what one viewer looks at: Radius chunks around the chunk X, Z.
type View struct {
	// World empty means the server's main world.
	World string
	// AtSpawn puts the middle at the world's spawn; X and Z are ignored.
	AtSpawn bool
	X, Z    int32
	Radius  int32
	// Fresh asks for every chunk again, given before or not.
	Fresh bool
}

// Update is what a viewer has not been given yet. It applies in the order of
// its fields.
type Update struct {
	// World is the one this view is in, which need not be the one the server
	// reads for another viewer. Empty until the worlds are known.
	World string
	// Reset means that every chunk given before is void.
	Reset bool
	Info  *agentpb.WorldInfo
	// Elsewhere, when not nil, says whether the server now reads a part of its
	// worlds this view is not in, because another viewer moved last.
	Elsewhere *bool
	Gone      []Pos
	Chunks    []*agentpb.WorldChunk
	// Players is the full list, of every world; nil when it has not changed.
	Players []*agentpb.WorldPlayer
}

type box struct{ minX, minZ, maxX, maxZ int32 }

func (b box) has(p Pos) bool {
	return p.X >= b.minX && p.X <= b.maxX && p.Z >= b.minZ && p.Z <= b.maxZ
}

func (b box) covers(o box) bool {
	return b.has(Pos{o.minX, o.minZ}) && b.has(Pos{o.maxX, o.maxZ})
}

func (v View) box() box {
	return box{v.X - v.Radius, v.Z - v.Radius, v.X + v.Radius, v.Z + v.Radius}
}

// worldEdge is beyond the world border's largest radius in chunks, and keeps
// the sums above inside an int32.
const worldEdge = 2_000_000

func (v View) bounded() View {
	v.Radius = min(max(v.Radius, 1), MaxRadius)
	v.X = min(max(v.X, -worldEdge), worldEdge)
	v.Z = min(max(v.Z, -worldEdge), worldEdge)
	if v.AtSpawn {
		v.X, v.Z = 0, 0
	}
	return v
}

type watched struct {
	podUID string
	watch  uint64
	asked  string
	area   box
	// sent is the area the agent knows of. Chunks are kept and taken for this
	// one: it sends none twice, not even if the area returns before the next
	// message.
	sent box
	// viewers has the one that opened or moved last at its end; the area
	// follows that one when they are too far apart.
	viewers []*Viewer
	kept    map[Pos]*agentpb.WorldChunk
	info    *agentpb.WorldInfo
	players []*agentpb.WorldPlayer

	// unconfirmed are the kept chunks a renewed stream has not sent again. The
	// agent cannot say that one of them is gone: it has forgotten it sent it.
	unconfirmed map[Pos]struct{}
	confirmBy   time.Time

	sentAt time.Time
	dirty  bool
}

type Options struct {
	Sender Sender
	// Down is how long an agent's stream has been down, zero while it is up.
	Down  func(podUID string) time.Duration
	Clock func() time.Time
}

// Registry holds the watched servers. Safe for concurrent use.
type Registry struct {
	opts Options

	mu      sync.Mutex
	servers map[string]*watched
	views   int
	// next starts at random: an agent outlives this process and must not see a
	// watch number twice.
	next    uint64
	stopped bool
}

var (
	_ manager.Runnable               = (*Registry)(nil)
	_ manager.LeaderElectionRunnable = (*Registry)(nil)
)

func New(opts Options) *Registry {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	return &Registry{opts: opts, servers: make(map[string]*watched), next: rand.Uint64() >> 1}
}

func (r *Registry) NeedLeaderElection() bool { return true }

func (r *Registry) Start(ctx context.Context) error {
	ticker := time.NewTicker(sendEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.stop()
			return nil
		case <-ticker.C:
			r.tick()
		}
	}
}

func (r *Registry) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for _, s := range r.servers {
		r.endLocked(s, false)
	}
}

func (r *Registry) tick() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.opts.Clock()
	for _, s := range r.servers {
		if r.opts.Down(s.podUID) > lostAfter {
			r.endLocked(s, true)
			continue
		}
		if len(s.unconfirmed) > 0 && now.After(s.confirmBy) {
			if s.info.GetPaused() {
				s.confirmBy = now.Add(confirmWithin)
			} else {
				for pos := range s.unconfirmed {
					s.lose(pos)
				}
				clear(s.unconfirmed)
			}
		}
		if s.dirty || now.Sub(s.sentAt) >= renewEvery {
			r.sendLocked(s)
		}
	}
}

// endLocked ends every view of a server without telling its agent.
func (r *Registry) endLocked(s *watched, lost bool) {
	for _, v := range s.viewers {
		v.lost = lost
		close(v.done)
	}
	r.views -= len(s.viewers)
	s.viewers = nil
	delete(r.servers, s.podUID)
}

func (r *Registry) sendLocked(s *watched) {
	s.sentAt = r.opts.Clock()
	s.dirty = !r.opts.Sender.Send(s.podUID, watchMessage(&agentpb.WatchWorld{
		Watch: s.watch, World: s.asked,
		MinX: s.area.minX, MinZ: s.area.minZ, MaxX: s.area.maxX, MaxZ: s.area.maxZ,
	}))
	if s.dirty || s.sent == s.area {
		return
	}
	s.sent = s.area
	for pos := range s.kept {
		if !s.sent.has(pos) {
			delete(s.kept, pos)
			delete(s.unconfirmed, pos)
		}
	}
}

func watchMessage(m *agentpb.WatchWorld) *agentpb.OperatorToServer {
	return &agentpb.OperatorToServer{Message: &agentpb.OperatorToServer_WatchWorld{WatchWorld: m}}
}

func (r *Registry) watchNumber() uint64 {
	r.next++
	return r.next
}

// Open starts a view of the server in the pod. The caller must Close it.
func (r *Registry) Open(podUID string, view View) (*Viewer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return nil, ErrStopped
	}
	if r.views >= MaxViews {
		return nil, ErrTooManyViews
	}
	s := r.servers[podUID]
	if s == nil {
		if len(r.servers) >= MaxServers {
			return nil, ErrTooManyServers
		}
		s = &watched{
			podUID: podUID, watch: r.watchNumber(), asked: view.World,
			kept:        make(map[Pos]*agentpb.WorldChunk),
			unconfirmed: make(map[Pos]struct{}),
		}
		r.servers[podUID] = s
	}
	v := &Viewer{
		registry: r, server: s, view: view.bounded(),
		given: make(map[Pos]struct{}), chunks: make(map[Pos]struct{}), gone: make(map[Pos]struct{}),
		wake: make(chan struct{}, 1), done: make(chan struct{}),
		info: s.info != nil, players: s.players != nil,
	}
	r.views++
	s.viewers = append(s.viewers, v)
	r.planLocked(s)
	v.restart()
	if s.sentAt.IsZero() {
		r.sendLocked(s)
	}
	return v, nil
}

// planLocked follows the views after one of them or the world list changed.
func (r *Registry) planLocked(s *watched) {
	if len(s.viewers) == 0 {
		return
	}
	for _, v := range s.viewers {
		s.settle(v)
	}
	newest := s.viewers[len(s.viewers)-1]
	switched := s.resolve(newest.view.World) != s.resolve(s.asked)
	if switched {
		s.asked = newest.view.World
		s.watch = r.watchNumber()
		clear(s.kept)
		clear(s.unconfirmed)
		s.dirty = true
	}

	area := newest.view.box()
	for _, v := range s.viewers {
		if s.sameWorld(v) {
			b := v.view.box()
			area = box{min(area.minX, b.minX), min(area.minZ, b.minZ), max(area.maxX, b.maxX), max(area.maxZ, b.maxZ)}
		}
	}
	if area.maxX-area.minX >= maxSide {
		area.minX, area.maxX = newest.view.X-MaxRadius, newest.view.X+MaxRadius
	}
	if area.maxZ-area.minZ >= maxSide {
		area.minZ, area.maxZ = newest.view.Z-MaxRadius, newest.view.Z+MaxRadius
	}
	if area != s.area {
		s.area = area
		s.dirty = true
	}

	for _, v := range s.viewers {
		same := s.sameWorld(v)
		elsewhere := !same || !area.covers(v.view.box())
		if same && (switched || v.elsewhere && !elsewhere) {
			v.restart()
		} else if switched {
			clear(v.chunks)
		}
		if elsewhere != v.elsewhere {
			v.elsewhere, v.state = elsewhere, true
			v.signal()
		}
	}
}

// settle gives a view that waits at a spawn its place once the spawn is known.
func (s *watched) settle(v *Viewer) {
	if !v.view.AtSpawn {
		return
	}
	name := s.resolve(v.view.World)
	for _, world := range s.info.GetWorlds() {
		if world.GetName() == name {
			v.view.AtSpawn = false
			v.view.X, v.view.Z = world.GetSpawnX()>>4, world.GetSpawnZ()>>4
			v.view = v.view.bounded()
			return
		}
	}
}

func (s *watched) resolve(world string) string {
	if worlds := s.info.GetWorlds(); world == "" && len(worlds) > 0 {
		return worlds[0].GetName()
	}
	return world
}

func (s *watched) sameWorld(v *Viewer) bool {
	return s.resolve(v.view.World) == s.resolve(s.asked)
}

func (s *watched) lose(pos Pos) {
	if _, ok := s.kept[pos]; !ok {
		return
	}
	delete(s.kept, pos)
	for _, v := range s.viewers {
		if s.sameWorld(v) {
			v.withdraw(pos)
		}
	}
}

// Connected is called when an agent has greeted on a new stream.
func (r *Registry) Connected(podUID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.servers[podUID]
	if s == nil {
		return
	}
	s.watch = r.watchNumber()
	for pos := range s.kept {
		s.unconfirmed[pos] = struct{}{}
	}
	s.confirmBy = r.opts.Clock().Add(confirmWithin)
	r.sendLocked(s)
}

// Deliver takes what an agent sent. Anything but an answer to the current
// watch of its own server is ignored.
func (r *Registry) Deliver(podUID string, msg *agentpb.ServerMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.servers[podUID]
	if s == nil {
		return
	}
	switch m := msg.GetMessage().(type) {
	case *agentpb.ServerMessage_WorldInfo:
		if m.WorldInfo.GetWatch() == s.watch && validInfo(m.WorldInfo) {
			strip(m.WorldInfo)
			for _, world := range m.WorldInfo.GetWorlds() {
				strip(world)
			}
			s.info = m.WorldInfo
			for _, v := range s.viewers {
				v.info = true
				v.signal()
			}
			r.planLocked(s)
		}
	case *agentpb.ServerMessage_WorldChunks:
		if m.WorldChunks.GetWatch() == s.watch {
			s.take(m.WorldChunks)
		}
	case *agentpb.ServerMessage_WorldPlayers:
		if m.WorldPlayers.GetWatch() == s.watch {
			s.players = validPlayers(m.WorldPlayers.GetPlayers())
			for _, v := range s.viewers {
				v.players = true
				v.signal()
			}
		}
	}
}

func (s *watched) take(batch *agentpb.WorldChunks) {
	for _, gone := range batch.GetGone() {
		s.lose(Pos{gone.GetX(), gone.GetZ()})
	}
	for _, chunk := range batch.GetChunks() {
		pos := Pos{chunk.GetX(), chunk.GetZ()}
		if !s.sent.has(pos) || !validChunk(chunk) {
			continue
		}
		strip(chunk)
		delete(s.unconfirmed, pos)
		if old := s.kept[pos]; old != nil && proto.Equal(old, chunk) {
			continue
		}
		s.kept[pos] = chunk
		for _, v := range s.viewers {
			if s.sameWorld(v) && v.view.box().has(pos) {
				v.offer(pos)
			}
		}
	}
}

// strip removes the fields this version does not know. They pass every check of
// a length and would be kept with the message.
func strip(m proto.Message) { m.ProtoReflect().SetUnknown(nil) }

func validInfo(info *agentpb.WorldInfo) bool {
	if len(info.GetWorlds()) > maxWorlds || len(info.GetWorld()) > maxNameBytes {
		return false
	}
	for _, world := range info.GetWorlds() {
		if len(world.GetName()) > maxNameBytes {
			return false
		}
	}
	return true
}

func validPlayers(players []*agentpb.WorldPlayer) []*agentpb.WorldPlayer {
	out := make([]*agentpb.WorldPlayer, 0, min(len(players), maxPlayers))
	for _, p := range players {
		if len(out) == maxPlayers {
			break
		}
		if max(len(p.GetUuid()), len(p.GetName()), len(p.GetWorld())) > maxNameBytes ||
			!finite(p.GetX(), p.GetY(), p.GetZ(), float64(p.GetYaw())) {
			continue
		}
		strip(p)
		out = append(out, p)
	}
	return out
}

// finite tells what JSON can carry.
func finite(values ...float64) bool {
	return !slices.ContainsFunc(values, func(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) })
}

func validChunk(c *agentpb.WorldChunk) bool {
	if len(c.GetHeights()) != 512 || len(c.GetTop()) != 256 || len(c.GetSide()) != 256 || len(c.GetLight()) != 128 ||
		len(c.GetPalette())%3 != 0 || len(c.GetPalette()) > 768 {
		return false
	}
	ground, top, leaves := len(c.GetGround()), len(c.GetGroundTop()), len(c.GetLeaves())
	return ground == 0 && top == 0 && leaves == 0 || ground == 512 && top == 256 && leaves == 256
}

// Viewer is one open view. Updates pile up as positions, not as messages, so a
// slow viewer gets fewer of them and costs no memory.
type Viewer struct {
	registry *Registry
	server   *watched
	wake     chan struct{}
	done     chan struct{}
	lost     bool // written before done is closed

	// The rest is guarded by the registry's mutex.
	view      View
	elsewhere bool
	given     map[Pos]struct{}
	chunks    map[Pos]struct{}
	gone      map[Pos]struct{}
	reset     bool
	info      bool
	players   bool
	state     bool
}

// Wake receives when Take has something to give.
func (v *Viewer) Wake() <-chan struct{} { return v.wake }

// Done is closed when the server is lost or the operator stops.
func (v *Viewer) Done() <-chan struct{} { return v.done }

// Lost says which of the two it was, once Done is closed.
func (v *Viewer) Lost() bool { return v.lost }

func (v *Viewer) signal() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (v *Viewer) offer(pos Pos) {
	v.chunks[pos] = struct{}{}
	delete(v.gone, pos)
	v.signal()
}

func (v *Viewer) withdraw(pos Pos) {
	delete(v.chunks, pos)
	if _, ok := v.given[pos]; ok {
		delete(v.given, pos)
		v.gone[pos] = struct{}{}
		v.signal()
	}
}

func (v *Viewer) restart() {
	v.reset = true
	clear(v.given)
	clear(v.chunks)
	clear(v.gone)
	if v.server.sameWorld(v) {
		b := v.view.box()
		for pos := range v.server.kept {
			if b.has(pos) {
				v.chunks[pos] = struct{}{}
			}
		}
	}
	v.signal()
}

// Move changes what the viewer looks at.
func (v *Viewer) Move(view View) {
	r, s := v.registry, v.server
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.Index(s.viewers, v)
	if i < 0 {
		return
	}
	s.viewers = append(slices.Delete(s.viewers, i, i+1), v)
	before := s.resolve(v.view.World)
	fresh := view.Fresh
	view.Fresh = false
	v.view = view.bounded()
	s.settle(v)
	if fresh || s.resolve(v.view.World) != before {
		r.planLocked(s)
		v.restart()
		return
	}
	b := v.view.box()
	for pos := range v.given {
		if !b.has(pos) {
			v.withdraw(pos)
		}
	}
	for pos := range v.chunks {
		if !b.has(pos) {
			delete(v.chunks, pos)
		}
	}
	if s.sameWorld(v) {
		for pos := range s.kept {
			if _, ok := v.given[pos]; !ok && b.has(pos) {
				v.offer(pos)
			}
		}
	}
	r.planLocked(s)
}

func (v *Viewer) Close() {
	r, s := v.registry, v.server
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.Index(s.viewers, v)
	if i < 0 {
		return
	}
	s.viewers = slices.Delete(s.viewers, i, i+1)
	r.views--
	if len(s.viewers) > 0 {
		r.planLocked(s)
		return
	}
	delete(r.servers, s.podUID)
	r.opts.Sender.Send(s.podUID, watchMessage(&agentpb.WatchWorld{Watch: s.watch, Stop: true}))
}

// Take returns what has changed since the last call, chunks from the middle of
// the view outwards. When chunks are left it wakes the viewer again.
func (v *Viewer) Take() Update {
	s := v.server
	v.registry.mu.Lock()
	defer v.registry.mu.Unlock()

	u := Update{World: s.resolve(v.view.World), Reset: v.reset}
	if v.info {
		u.Info = s.info
	}
	if v.players {
		u.Players = s.players
	}
	if v.state {
		elsewhere := v.elsewhere
		u.Elsewhere = &elsewhere
	}
	v.reset, v.info, v.players, v.state = false, false, false, false

	for pos := range v.gone {
		u.Gone = append(u.Gone, pos)
	}
	clear(v.gone)

	order := make([]Pos, 0, len(v.chunks))
	for pos := range v.chunks {
		order = append(order, pos)
	}
	far := func(p Pos) int64 {
		dx, dz := int64(p.X-v.view.X), int64(p.Z-v.view.Z)
		return dx*dx + dz*dz
	}
	slices.SortFunc(order, func(a, b Pos) int {
		return cmp.Or(cmp.Compare(far(a), far(b)), cmp.Compare(a.X, b.X), cmp.Compare(a.Z, b.Z))
	})
	if len(order) > chunksAtOnce {
		order = order[:chunksAtOnce]
		v.signal()
	}
	for _, pos := range order {
		delete(v.chunks, pos)
		if chunk := s.kept[pos]; chunk != nil {
			v.given[pos] = struct{}{}
			u.Chunks = append(u.Chunks, chunk)
		}
	}
	return u
}
