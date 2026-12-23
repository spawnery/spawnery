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
	"encoding/binary"
	"fmt"

	"github.com/spawnery/spawnery/internal/agentpb"
)

// watch asks for the largest area there is, 33 by 33 chunks around chunk 0,0.
func (s *stub) watch(hello *agentpb.Hello) *agentpb.OperatorToServer {
	if !s.watchWorld || !hello.GetWorldView() {
		return nil
	}
	return &agentpb.OperatorToServer{Message: &agentpb.OperatorToServer_WatchWorld{
		WatchWorld: &agentpb.WatchWorld{
			Watch: uint64(s.watches.Add(1)),
			MinX:  -16, MinZ: -16, MaxX: 16, MaxZ: 16,
		},
	}}
}

func (s *stub) worldInfo(of func(map[string]any) map[string]any, info *agentpb.WorldInfo) {
	names := make([]string, 0, len(info.GetWorlds()))
	for _, world := range info.GetWorlds() {
		names = append(names, world.GetName())
	}
	s.events.record("world_info", of(map[string]any{
		"watch": info.GetWatch(), "world": info.GetWorld(), "worlds": names, "paused": info.GetPaused(),
	}))
}

func (s *stub) worldChunks(of func(map[string]any) map[string]any, batch *agentpb.WorldChunks) {
	chunks := make([]map[string]any, 0, len(batch.GetChunks()))
	for _, chunk := range batch.GetChunks() {
		seen := map[string]any{"x": chunk.GetX(), "z": chunk.GetZ(), "colors": len(chunk.GetPalette()) / 3}
		if bad := malformed(chunk); bad != "" {
			seen["malformed"] = bad
		} else {
			seen["low"], seen["high"] = heightRange(chunk.GetHeights())
		}
		chunks = append(chunks, seen)
	}
	s.events.record("world_chunks", of(map[string]any{
		"watch": batch.GetWatch(), "world": batch.GetWorld(), "chunks": chunks, "gone": len(batch.GetGone()),
	}))
}

func malformed(chunk *agentpb.WorldChunk) string {
	fields := []struct {
		name string
		got  int
		want int
	}{
		{"heights", len(chunk.GetHeights()), 512},
		{"top", len(chunk.GetTop()), 256},
		{"side", len(chunk.GetSide()), 256},
		{"light", len(chunk.GetLight()), 128},
	}
	if len(chunk.GetLeaves()) > 0 {
		fields = append(fields, []struct {
			name string
			got  int
			want int
		}{
			{"ground", len(chunk.GetGround()), 512},
			{"ground_top", len(chunk.GetGroundTop()), 256},
			{"leaves", len(chunk.GetLeaves()), 256},
		}...)
	}
	for _, field := range fields {
		if field.got != field.want {
			return fmt.Sprintf("%s has %d bytes, want %d", field.name, field.got, field.want)
		}
	}
	colors := len(chunk.GetPalette()) / 3
	for _, places := range [][]byte{chunk.GetTop(), chunk.GetSide(), chunk.GetGroundTop()} {
		for _, place := range places {
			if int(place) >= colors && colors > 0 {
				return fmt.Sprintf("place %d in a palette of %d", place, colors)
			}
		}
	}
	return ""
}

func heightRange(heights []byte) (low, high int16) {
	low, high = 32767, -32768
	for i := 0; i+1 < len(heights); i += 2 {
		h := int16(binary.BigEndian.Uint16(heights[i:]))
		low, high = min(low, h), max(high, h)
	}
	return low, high
}
