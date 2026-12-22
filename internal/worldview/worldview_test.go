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

package worldview

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/spawnery/spawnery/internal/agentpb"
)

const (
	overworld = "minecraft:overworld"
	nether    = "minecraft:the_nether"
)

type rig struct {
	t    *testing.T
	reg  *Registry
	mu   sync.Mutex
	now  time.Time
	down time.Duration
	sent []*agentpb.WatchWorld
	// refuse makes Send fail, as for a pod without a session.
	refuse bool
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, now: time.Unix(1000, 0)}
	r.reg = New(Options{Sender: r, Down: func(string) time.Duration { return r.down }, Clock: func() time.Time { return r.now }})
	return r
}

func (r *rig) Send(_ string, msg *agentpb.OperatorToServer) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refuse {
		return false
	}
	r.sent = append(r.sent, msg.GetWatchWorld())
	return true
}

func (r *rig) last() *agentpb.WatchWorld {
	r.t.Helper()
	if len(r.sent) == 0 {
		r.t.Fatal("nothing was sent to the agent")
	}
	return r.sent[len(r.sent)-1]
}

func (r *rig) after(d time.Duration) {
	r.now = r.now.Add(d)
	r.reg.tick()
}

func (r *rig) open(pod string, v View) *Viewer {
	r.t.Helper()
	viewer, err := r.reg.Open(pod, v)
	if err != nil {
		r.t.Fatalf("Open: %v", err)
	}
	return viewer
}

func (r *rig) info(pod string, edit func(*agentpb.WorldInfo)) {
	info := &agentpb.WorldInfo{
		Watch: r.last().GetWatch(), World: r.last().GetWorld(),
		Worlds: []*agentpb.WorldState{
			{Name: overworld, SpawnX: 165, SpawnZ: -40},
			{Name: nether},
		},
	}
	if info.World == "" {
		info.World = overworld
	}
	if edit != nil {
		edit(info)
	}
	r.reg.Deliver(pod, &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldInfo{WorldInfo: info}})
}

func chunkAt(x, z int32, height byte) *agentpb.WorldChunk {
	heights := make([]byte, 512)
	heights[1] = height
	return &agentpb.WorldChunk{
		X: x, Z: z, Heights: heights, Top: make([]byte, 256), Side: make([]byte, 256),
		Light: make([]byte, 128), Palette: []byte{1, 2, 3},
	}
}

func (r *rig) chunks(pod string, watch uint64, gone []Pos, chunks ...*agentpb.WorldChunk) {
	batch := &agentpb.WorldChunks{Watch: watch, Chunks: chunks}
	for _, pos := range gone {
		batch.Gone = append(batch.Gone, &agentpb.ChunkPosition{X: pos.X, Z: pos.Z})
	}
	r.reg.Deliver(pod, &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldChunks{WorldChunks: batch}})
}

func at(u Update) string {
	out := ""
	for _, c := range u.Chunks {
		out += fmt.Sprintf("%d,%d ", c.GetX(), c.GetZ())
	}
	return out
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func area(w *agentpb.WatchWorld) string {
	return fmt.Sprintf("%d..%d %d..%d", w.GetMinX(), w.GetMaxX(), w.GetMinZ(), w.GetMaxZ())
}

func TestAWatchIsRepeatedAndStopsWithTheLastViewer(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, X: 3, Z: 4, Radius: 2})
	same(t, "area", area(r.last()), "1..5 2..6")
	b := r.open("pod", View{World: overworld, X: 3, Z: 4, Radius: 2})
	same(t, "a second viewer of the same area sends nothing", len(r.sent), 1)

	r.after(9 * time.Second)
	same(t, "watches after 9 s", len(r.sent), 1)
	r.after(time.Second)
	same(t, "watches after 10 s", len(r.sent), 2)
	same(t, "the number stays", r.sent[1].GetWatch(), r.sent[0].GetWatch())

	a.Close()
	a.Close()
	same(t, "stop with a viewer left", r.last().GetStop(), false)
	b.Close()
	same(t, "stop", r.last().GetStop(), true)
	same(t, "stopped watch", r.last().GetWatch(), r.sent[0].GetWatch())
	r.after(time.Minute)
	same(t, "after the stop", len(r.sent), 3)
	same(t, "servers kept", len(r.reg.servers), 0)
	same(t, "views", r.reg.views, 0)
}

func TestAViewWaitsAtTheSpawnUntilItIsKnown(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{AtSpawn: true, Radius: 1})
	same(t, "first area", area(r.last()), "-1..1 -1..1")
	r.info("pod", nil)
	r.after(sendEvery)
	same(t, "area at the spawn", area(r.last()), "9..11 -4..-2")
	same(t, "the watch stays", r.last().GetWatch(), r.sent[0].GetWatch())
	same(t, "world told", v.Take().Info.GetWorld(), overworld)
}

func TestChunksReachTheViewersThatSeeThemFromTheMiddle(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, Radius: 1})
	b := r.open("pod", View{World: overworld, X: 5, Radius: 1})
	r.after(sendEvery)
	same(t, "both views", area(r.last()), "-1..6 -1..1")
	if !a.Take().Reset || !b.Take().Reset {
		t.Error("a new view must start from nothing")
	}

	w := r.last().GetWatch()
	r.chunks("pod", w, nil, chunkAt(1, 1, 1), chunkAt(0, 0, 1), chunkAt(5, 0, 1), chunkAt(3, 0, 1))
	same(t, "a", at(a.Take()), "0,0 1,1 ")
	same(t, "b", at(b.Take()), "5,0 ")

	r.chunks("pod", w, nil, chunkAt(0, 0, 1))
	same(t, "an unchanged chunk", at(a.Take()), "")
	r.chunks("pod", w, nil, chunkAt(0, 0, 2))
	same(t, "a changed chunk", at(a.Take()), "0,0 ")
	r.chunks("pod", w, []Pos{{0, 0}, {5, 0}, {9, 9}})
	same(t, "gone for a", a.Take().Gone, []Pos{{0, 0}})
	same(t, "gone for b", b.Take().Gone, []Pos{{5, 0}})

	c := r.open("pod", View{World: overworld, X: 1, Z: 1, Radius: 1})
	same(t, "a later viewer gets what is kept at once", at(c.Take()), "1,1 ")
}

func TestWhatDoesNotBelongIsDropped(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	v.Take()
	w := r.last().GetWatch()
	short := chunkAt(0, 0, 1)
	short.Top = short.Top[1:]
	half := chunkAt(0, 1, 1)
	half.Leaves = make([]byte, 256)
	r.chunks("pod", w, nil, short, half, chunkAt(2, 0, 1))
	r.chunks("pod", w+1, nil, chunkAt(0, 0, 1))
	r.chunks("other", w, nil, chunkAt(0, 0, 1))
	r.reg.Deliver("pod", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldInfo{WorldInfo: &agentpb.WorldInfo{
		Watch: w, World: string(make([]byte, 300)),
	}}})
	u := v.Take()
	same(t, "chunks", at(u), "")
	same(t, "info", u.Info == nil, true)
	same(t, "kept", len(r.reg.servers["pod"].kept), 0)
}

func TestAMovedViewGetsTheNewAndLosesTheOld(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	w := r.last().GetWatch()
	r.chunks("pod", w, nil, chunkAt(-1, 0, 1), chunkAt(0, 0, 1))
	v.Take()
	v.Move(View{World: overworld, X: 1, Radius: 1})
	same(t, "a move waits for the tick", len(r.sent), 1)
	r.after(sendEvery)
	same(t, "area", area(r.last()), "0..2 -1..1")
	same(t, "watch", r.last().GetWatch(), w)
	r.chunks("pod", w, nil, chunkAt(2, 0, 1))
	u := v.Take()
	same(t, "reset", u.Reset, false)
	same(t, "gone", u.Gone, []Pos{{-1, 0}})
	same(t, "new", at(u), "2,0 ")
}

func TestViewersInDifferentWorldsFollowTheOneThatMovedLast(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, Radius: 1})
	r.info("pod", nil)
	w := r.last().GetWatch()
	r.chunks("pod", w, nil, chunkAt(0, 0, 1))
	a.Take()

	b := r.open("pod", View{World: nether, Radius: 1})
	r.after(sendEvery)
	same(t, "world", r.last().GetWorld(), nether)
	if r.last().GetWatch() == w {
		t.Error("another world needs another watch")
	}
	u := a.Take()
	if u.Elsewhere == nil || !*u.Elsewhere {
		t.Error("the first viewer was not told that the server reads another world")
	}
	same(t, "what the first viewer has stays", u.Reset || len(u.Gone) > 0, false)
	r.chunks("pod", w, nil, chunkAt(1, 0, 1))
	r.chunks("pod", r.last().GetWatch(), nil, chunkAt(0, 1, 1))
	same(t, "the nether for the first viewer", at(a.Take()), "")
	same(t, "the nether for the second", at(b.Take()), "0,1 ")

	b.Close()
	r.after(sendEvery)
	same(t, "back", r.last().GetWorld(), overworld)
	u = a.Take()
	if u.Elsewhere == nil || *u.Elsewhere || !u.Reset {
		t.Errorf("the first viewer must start again: %+v", u)
	}
}

func TestWhatWaitedForAViewerIsNotAnsweredFromAnotherWorld(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, Radius: 1})
	r.chunks("pod", r.last().GetWatch(), nil, chunkAt(0, 0, 1))
	r.open("pod", View{World: nether, Radius: 1})
	r.after(sendEvery)
	r.chunks("pod", r.last().GetWatch(), nil, chunkAt(0, 0, 9))
	same(t, "the first viewer's chunks", at(a.Take()), "")
}

func TestTheMainWorldByNameIsTheSameWorld(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{Radius: 1})
	r.info("pod", nil)
	w := r.last().GetWatch()
	r.chunks("pod", w, nil, chunkAt(0, 0, 1))
	v.Take()
	v.Move(View{World: overworld, Radius: 1})
	r.after(renewEvery)
	same(t, "watch", r.last().GetWatch(), w)
	same(t, "reset", v.Take().Reset, false)
}

func TestViewsTooFarApartFollowTheNewest(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, Radius: 3})
	b := r.open("pod", View{World: overworld, X: 100, Radius: 3})
	r.after(sendEvery)
	same(t, "area", area(r.last()), "84..116 -3..3")
	if u := a.Take(); u.Elsewhere == nil || !*u.Elsewhere {
		t.Error("the first viewer was not told")
	}
	a.Move(View{World: overworld, X: 10, Radius: 3})
	r.after(sendEvery)
	same(t, "area of the one that moved last", area(r.last()), "-6..26 -3..3")
	a.Take()
	b.Take()
	b.Move(View{World: overworld, X: 100, Radius: 3})
	a.Move(View{World: overworld, X: 90, Radius: 3})
	r.after(sendEvery)
	same(t, "area with both", area(r.last()), "87..103 -3..3")
	if u := a.Take(); u.Elsewhere != nil && *u.Elsewhere || !u.Reset {
		t.Errorf("the first viewer is back and must start again: %+v", u)
	}
}

func TestAViewMovesOntoWhatAnotherOneKeeps(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, Radius: 1})
	r.open("pod", View{World: overworld, X: 5, Radius: 1})
	r.after(sendEvery)
	r.chunks("pod", r.last().GetWatch(), nil, chunkAt(5, 0, 1), chunkAt(-1, 0, 1))
	a.Take()
	a.Move(View{World: overworld, X: 4, Radius: 1})
	same(t, "from what is kept", at(a.Take()), "5,0 ")
	r.after(sendEvery)
	same(t, "kept", len(r.reg.servers["pod"].kept), 1)
}

func TestAnAreaThatReturnsBeforeTheAgentHearsOfItLosesNothing(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: overworld, Radius: 1})
	w := r.last().GetWatch()
	r.chunks("pod", w, nil, chunkAt(0, 0, 1))
	a.Take()

	b := r.open("pod", View{World: overworld, X: 100, Radius: 1})
	r.chunks("pod", w, nil, chunkAt(1, 0, 1))
	b.Close()
	u := a.Take()
	same(t, "after a second viewer came and went", at(u), "0,0 1,0 ")
	same(t, "elsewhere", u.Elsewhere != nil && *u.Elsewhere, false)
	r.after(sendEvery)
	same(t, "watch", r.last().GetWatch(), w)
	same(t, "area", area(r.last()), "-1..1 -1..1")

	b = r.open("pod", View{World: overworld, X: 100, Radius: 1})
	r.after(sendEvery)
	r.chunks("pod", w, nil, chunkAt(100, 0, 1), chunkAt(101, 0, 1))
	b.Take()
	a.Move(View{World: overworld, X: 1, Radius: 1})
	b.Move(View{World: overworld, X: 101, Radius: 1})
	same(t, "after both moved", at(b.Take()), "101,0 100,0 ")
}

func TestAViewCanAskForEverythingAgain(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	r.chunks("pod", r.last().GetWatch(), nil, chunkAt(0, 0, 1))
	v.Take()
	v.Move(View{World: overworld, Radius: 1})
	same(t, "moved to where it was", at(v.Take()), "")
	v.Move(View{World: overworld, Radius: 1, Fresh: true})
	u := v.Take()
	same(t, "asked again", at(u), "0,0 ")
	same(t, "reset", u.Reset, true)
}

func TestEveryViewerIsToldItsOwnWorld(t *testing.T) {
	r := newRig(t)
	a := r.open("pod", View{World: nether, Radius: 1})
	r.info("pod", nil)
	b := r.open("pod", View{Radius: 1})
	same(t, "the first viewer's world", a.Take().World, nether)
	same(t, "the second viewer's world", b.Take().World, overworld)
}

func TestWhatAnAgentAddsToItsMessagesIsNotKept(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	w := r.last().GetWatch()
	extra := protowire.AppendBytes(protowire.AppendTag(nil, 900, protowire.BytesType), make([]byte, 1<<20))
	chunk := chunkAt(0, 0, 1)
	chunk.ProtoReflect().SetUnknown(extra)
	r.chunks("pod", w, nil, chunk)
	r.info("pod", func(i *agentpb.WorldInfo) {
		i.ProtoReflect().SetUnknown(extra)
		i.Worlds[0].ProtoReflect().SetUnknown(extra)
	})
	player := &agentpb.WorldPlayer{Uuid: "u"}
	player.ProtoReflect().SetUnknown(extra)
	r.reg.Deliver("pod", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldPlayers{WorldPlayers: &agentpb.WorldPlayers{
		Watch: w, Players: []*agentpb.WorldPlayer{player},
	}}})
	u := v.Take()
	if len(u.Chunks) != 1 || len(u.Players) != 1 || u.Info == nil {
		t.Fatalf("not taken: %+v", u)
	}
	if size := proto.Size(u.Chunks[0]) + proto.Size(u.Info) + proto.Size(u.Players[0]); size > 4096 {
		t.Errorf("%d bytes are kept", size)
	}
}

func TestAPlayerWithoutAPlaceIsLeftOut(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	r.reg.Deliver("pod", &agentpb.ServerMessage{Message: &agentpb.ServerMessage_WorldPlayers{WorldPlayers: &agentpb.WorldPlayers{
		Watch: r.last().GetWatch(),
		Players: []*agentpb.WorldPlayer{
			{Uuid: "a", X: math.NaN()}, {Uuid: "b", Z: math.Inf(1)}, {Uuid: "c", Yaw: float32(math.NaN())}, {Uuid: "d", X: 1},
		},
	}}})
	got := v.Take().Players
	if len(got) != 1 || got[0].GetUuid() != "d" {
		t.Errorf("players = %v", got)
	}
}

func TestARenewedStreamConfirmsWhatIsKept(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	w := r.last().GetWatch()
	r.chunks("pod", w, nil, chunkAt(0, 0, 1), chunkAt(1, 0, 1))
	v.Take()

	r.reg.Connected("pod")
	r.reg.Connected("other")
	renewed := r.last().GetWatch()
	if renewed == w {
		t.Fatal("a new stream needs a new watch")
	}
	r.chunks("pod", renewed, nil, chunkAt(0, 0, 1))
	u := v.Take()
	same(t, "before the time is over", fmt.Sprint(at(u), u.Gone, u.Reset), fmt.Sprint("", []Pos(nil), false))

	r.info("pod", func(i *agentpb.WorldInfo) { i.Paused = true })
	r.after(confirmWithin + time.Second)
	same(t, "while the server is too busy to answer", v.Take().Gone, []Pos(nil))
	r.info("pod", nil)
	r.after(confirmWithin + time.Second)
	same(t, "not sent again", v.Take().Gone, []Pos{{1, 0}})
}

func TestALostServerEndsItsViews(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 1})
	r.down = 9 * time.Second
	r.after(time.Second)
	select {
	case <-v.Done():
		t.Fatal("a short break ended the view")
	default:
	}
	r.down = 11 * time.Second
	r.after(time.Second)
	select {
	case <-v.Done():
	default:
		t.Fatal("the view outlived its server")
	}
	same(t, "lost", v.Lost(), true)
	v.Move(View{X: 1, Radius: 1})
	v.Close()
	same(t, "views", r.reg.views, 0)
}

func TestAWatchThatCouldNotBeSentIsSentAgain(t *testing.T) {
	r := newRig(t)
	r.refuse = true
	r.open("pod", View{World: overworld, Radius: 1})
	r.refuse = false
	r.after(sendEvery)
	same(t, "sent", len(r.sent), 1)
}

func TestTheLimits(t *testing.T) {
	r := newRig(t)
	for i := range MaxServers {
		r.open(fmt.Sprint(i), View{Radius: 1})
	}
	if _, err := r.reg.Open("one more", View{}); !errors.Is(err, ErrTooManyServers) {
		t.Errorf("one server too many: %v", err)
	}
	var last *Viewer
	for range MaxViews - MaxServers {
		last = r.open("0", View{Radius: 1})
	}
	if _, err := r.reg.Open("0", View{}); !errors.Is(err, ErrTooManyViews) {
		t.Errorf("one view too many: %v", err)
	}
	last.Close()
	r.open("0", View{Radius: 1})

	huge := View{X: -1 << 31, Z: 1<<31 - 1, Radius: 1 << 30}.bounded()
	if b := huge.box(); b.maxX-b.minX != 32 || b.minX > b.maxX || b.minZ > b.maxZ {
		t.Errorf("an absurd view became %+v", b)
	}
}

func TestALargeAreaComesInParts(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{World: overworld, Radius: 5})
	var all []*agentpb.WorldChunk
	for x := int32(-5); x <= 5; x++ {
		for z := int32(-5); z <= 5; z++ {
			all = append(all, chunkAt(x, z, 1))
		}
	}
	r.chunks("pod", r.last().GetWatch(), nil, all...)
	<-v.Wake()
	first := v.Take()
	same(t, "first part", len(first.Chunks), chunksAtOnce)
	same(t, "starts in the middle", fmt.Sprint(first.Chunks[0].GetX(), first.Chunks[0].GetZ()), "0 0")
	<-v.Wake()
	same(t, "second part", len(v.Take().Chunks), 121-chunksAtOnce)
	select {
	case <-v.Wake():
		t.Error("woken with nothing to give")
	default:
	}
}

func TestStoppingEndsEveryView(t *testing.T) {
	r := newRig(t)
	v := r.open("pod", View{Radius: 1})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- r.reg.Start(ctx) }()
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	<-v.Done()
	same(t, "lost", v.Lost(), false)
	if _, err := r.reg.Open("pod", View{}); !errors.Is(err, ErrStopped) {
		t.Errorf("a view opened after the stop: %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			v, err := r.reg.Open("pod", View{World: overworld, X: int32(i), Radius: 4})
			if err != nil {
				t.Error(err)
				return
			}
			for n := range int32(50) {
				v.Move(View{World: overworld, X: n, Radius: 4})
				v.Take()
				r.reg.Connected("pod")
				r.reg.tick()
			}
			v.Close()
		})
	}
	wg.Wait()
	same(t, "servers", len(r.reg.servers), 0)
}
