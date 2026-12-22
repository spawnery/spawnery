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
	"net/http"
	"slices"
	"testing"
	"time"
)

func historySnapshot(players int32) map[string]*Snapshot {
	return map[string]*Snapshot{"net-a": {
		ServerGroups: []ServerGroupView{{Name: "lobby", OnlinePlayers: players}},
		ProxyGroups:  []ProxyGroupView{{Name: "edge", ConnectedPlayers: players}},
		Servers: []ServerView{
			{Name: "lobby-1", Group: "lobby", Ready: true, Players: players, Slots: 60, PlayableSlots: 50, TPS: 19.5, MSPT: 12, HeapUsedBytes: 7, reported: true,
				Usage: ResourceUsageView{PodsMeasured: 1, CPUUsedMillicores: 300, MemoryUsedBytes: 900}},
			{Name: "lobby-2", Group: "lobby", Ready: true, Retiring: true, Players: 3, Slots: 60, Silent: true},
			{Name: "lobby-3", Group: "lobby", Slots: 60},
		},
		Proxies: []ProxyView{{Name: "edge-1", Group: "edge", Ready: true, Players: players, Slots: 200, reported: true}},
	}}
}

func numbers[T int64 | float64](t *testing.T, points []*T) []T {
	t.Helper()
	out := make([]T, 0, len(points))
	for i, p := range points {
		if p == nil {
			t.Fatalf("point %d is null", i)
		}
		out = append(out, *p)
	}
	return out
}

func TestHistoryKeepsAnHourPerGroupAndAQuarterHourPerInstance(t *testing.T) {
	h := NewHistory(nil, nil, "")
	start := time.Unix(1000, 0)
	const samples = 61 * 4
	for i := range samples {
		drift := time.Duration(1-i%3) * 40 * time.Millisecond
		h.record(start.Add(time.Duration(i)*InstanceHistoryStep+drift), historySnapshot(int32(i)))
	}

	groups := h.Groups("net-a")
	if groups.StepSeconds != 60 {
		t.Errorf("group step = %d s, want 60", groups.StepSeconds)
	}
	players := numbers(t, groups.Groups["lobby"].Players)
	if len(players) != 60 || players[0] != 7 || players[59] != 243 {
		t.Errorf("lobby players = %v, want the last sample of each minute, from 7 to 243", players)
	}
	if got := numbers(t, groups.Groups["lobby"].Slots)[59]; got != 50 {
		t.Errorf("lobby slots = %d, want only the ready server that is staying, 50", got)
	}
	if got := numbers(t, groups.Groups["lobby"].Ready)[59]; got != 1 {
		t.Errorf("lobby ready = %d, want 1", got)
	}
	if got := numbers(t, groups.ProxyGroups["edge"].Slots)[59]; got != 200 {
		t.Errorf("edge slots = %d, want 200", got)
	}

	inst, ok := h.Instance("net-a", "lobby-1")
	if !ok {
		t.Fatal("nothing recorded for lobby-1")
	}
	if inst.StepSeconds != 15 {
		t.Errorf("instance step = %d s, want 15", inst.StepSeconds)
	}
	seen := numbers(t, inst.Players)
	if len(seen) != 60 || seen[0] != samples-60 || seen[59] != samples-1 {
		t.Errorf("lobby-1 players = %v, want the last 60 samples", seen)
	}
	if numbers(t, inst.TPS)[59] != 19.5 || numbers(t, inst.CPUMillicores)[59] != 300 || numbers(t, inst.MemoryBytes)[59] != 900 || numbers(t, inst.HeapBytes)[59] != 7 {
		t.Errorf("unexpected readings: %+v", inst)
	}
}

func TestHistorySaysNullForWhatWasNotMeasured(t *testing.T) {
	h := NewHistory(nil, nil, "")
	h.record(time.Unix(1000, 0), historySnapshot(1))
	inst, ok := h.Instance("net-a", "lobby-2")
	if !ok {
		t.Fatal("nothing recorded for lobby-2")
	}
	data, err := json.Marshal(inst)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"stepSeconds":15,"players":[null],"tps":[null],"mspt":[null],"cpuMillicores":[null],"memoryBytes":[null],"heapBytes":[null]}`
	if string(data) != want {
		t.Errorf("history = %s\nwant %s", data, want)
	}
}

func TestHistoryCountsNoPlayersWhereNoAgentReports(t *testing.T) {
	h := NewHistory(nil, nil, "")
	snap := historySnapshot(0)
	snap["net-a"].Servers[0].reported = false
	snap["net-a"].Servers[0].Ready = false
	snap["net-a"].Servers[0].LostReady = true
	snap["net-a"].Proxies[0].reported = false
	snap["net-a"].ServerGroups = append(snap["net-a"].ServerGroups, ServerGroupView{Name: "empty"})
	h.record(time.Unix(1000, 0), snap)

	groups := h.Groups("net-a")
	if got := groups.Groups["lobby"].Players[0]; got != nil {
		t.Errorf("lobby players = %d, want null while its agents are silent", *got)
	}
	if got := groups.ProxyGroups["edge"].Players[0]; got != nil {
		t.Errorf("edge players = %d, want null while its agents are silent", *got)
	}
	if got := numbers(t, groups.Groups["empty"].Players)[0]; got != 0 {
		t.Errorf("players of a group without servers = %d, want 0", got)
	}
}

func TestHistoryLeavesAGapWhereASampleIsMissing(t *testing.T) {
	h := NewHistory(nil, nil, "")
	start := time.Unix(1000, 0)
	h.record(start, historySnapshot(1))
	h.record(start.Add(15*time.Second), nil)
	h.record(start.Add(45*time.Second), historySnapshot(4))

	inst, _ := h.Instance("net-a", "lobby-1")
	if len(inst.Players) != 4 || inst.Players[1] != nil || inst.Players[2] != nil || *inst.Players[0] != 1 || *inst.Players[3] != 4 {
		t.Errorf("players = %v, want 1, null, null, 4", inst.Players)
	}
}

func TestHistoryReplacesASampleThatFallsIntoTheSameStep(t *testing.T) {
	h := NewHistory(nil, nil, "")
	start := time.Unix(1000, 0)
	h.record(start, historySnapshot(1))
	h.record(start.Add(29*time.Second), historySnapshot(2))
	h.record(start.Add(31*time.Second), historySnapshot(3))

	inst, _ := h.Instance("net-a", "lobby-1")
	if len(inst.Players) != 3 || *inst.Players[0] != 1 || inst.Players[1] != nil || *inst.Players[2] != 3 {
		t.Errorf("players = %v, want 1, null, 3", inst.Players)
	}
	if got := numbers(t, h.Groups("net-a").Groups["lobby"].Players); !slices.Equal(got, []int64{3}) {
		t.Errorf("lobby players = %v, want [3]", got)
	}
}

func TestHistoryDropsAnInstanceOnceItsLineHasRunOut(t *testing.T) {
	h := NewHistory(nil, nil, "")
	start := time.Unix(1000, 0)
	h.record(start, historySnapshot(1))
	without := historySnapshot(1)
	without["net-a"].Servers = slices.DeleteFunc(without["net-a"].Servers, func(s ServerView) bool { return s.Name == "lobby-1" })

	for i := 1; i < 60; i++ {
		h.record(start.Add(time.Duration(i)*InstanceHistoryStep), without)
	}
	inst, ok := h.Instance("net-a", "lobby-1")
	if !ok || len(inst.Players) != 60 || inst.Players[0] == nil || inst.Players[59] != nil {
		t.Fatalf("after 59 samples without it: ok=%v, %d points, want its one reading at the far end", ok, len(inst.Players))
	}
	h.record(start.Add(60*InstanceHistoryStep), without)
	if _, ok := h.Instance("net-a", "lobby-1"); ok {
		t.Error("lobby-1 is still kept with nothing but gaps")
	}

	for i := 61; i < 61+60*4; i++ {
		h.record(start.Add(time.Duration(i)*InstanceHistoryStep), nil)
	}
	if len(h.nets) != 0 {
		t.Errorf("a network gone for an hour is still kept: %v", h.nets)
	}
}

func TestHistorySamplesEveryNetworkItWatches(t *testing.T) {
	src, _ := newTestSnapshotSource(t, "ns-a", "ns-b")
	all := NewHistory(src, src.Reader, "")
	all.sample(context.Background())
	if len(all.nets) != 0 {
		t.Errorf("empty networks are kept: %v", all.nets)
	}

	f := newTestFixture(t, makeNetwork("net-a", "alpha", false), makeNetwork("net-b", "beta", false),
		makeServer("net-a", "lobby-1"), makeServer("net-b", "lobby-9"))
	one := NewHistory(f.srv.opts.Snapshots, f.srv.reader, "net-a")
	one.sample(context.Background())
	if _, ok := one.Instance("net-a", "lobby-1"); !ok {
		t.Error("the watched network was not sampled")
	}
	if _, ok := one.Instance("net-b", "lobby-9"); ok {
		t.Error("a network outside --namespace was sampled")
	}
}

func TestHistoryEndpoints(t *testing.T) {
	f := newTestFixture(t, makeNetwork("net-a", "alpha", false), makeNetwork("net-b", "beta", false))
	f.srv.opts.History.record(f.now, historySnapshot(5))
	handler := f.srv.Handler()

	rr := doReq(t, handler, http.MethodGet, "/api/v1/networks/net-a/history", "alice", "net-a-only", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("history = %d %s", rr.Code, rr.Body)
	}
	var groups GroupsHistory
	if err := json.Unmarshal(rr.Body.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	if got := numbers(t, groups.Groups["lobby"].Players); !slices.Equal(got, []int64{5}) {
		t.Errorf("lobby players = %v, want [5]", got)
	}

	for path, want := range map[string]int{
		"/api/v1/networks/net-a/instances/lobby-1/history": http.StatusOK,
		"/api/v1/networks/net-a/instances/nobody/history":  http.StatusNotFound,
		"/api/v1/networks/net-b/history":                   http.StatusForbidden,
		"/api/v1/networks/net-b/instances/lobby-1/history": http.StatusForbidden,
	} {
		if rr := doReq(t, handler, http.MethodGet, path, "alice", "net-a-only", ""); rr.Code != want {
			t.Errorf("GET %s = %d, want %d", path, rr.Code, want)
		}
	}
}
