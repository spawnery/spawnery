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

package agentserver

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/grpcauth"
)

type recordedViews struct{ calls []string }

func (v *recordedViews) Connected(podUID string) {
	v.calls = append(v.calls, "connected "+podUID)
}

func (v *recordedViews) Deliver(podUID string, msg *agentpb.ServerMessage) {
	v.calls = append(v.calls, fmt.Sprintf("%T %s", msg.GetMessage(), podUID))
}

func TestTheWorldMessagesReachTheViewsUnderTheStreamsIdentity(t *testing.T) {
	s, _ := historyServer(t, &fakeWorlds{}, &fakeHistory{}, objectStoreGroup())
	id := grpcauth.Identity{Namespace: "minecraft", PodName: "lobby-abcd", PodUID: "watched", Role: agent.RoleServer}
	s.opts.Agents = agent.New(time.Now, 5*time.Second)
	s.opts.Agents.Connect(id.PodUID, agent.RoleServer)
	messages := []*agentpb.ServerMessage{
		{Message: &agentpb.ServerMessage_Hello{Hello: &agentpb.Hello{WorldView: true}}},
		{Message: &agentpb.ServerMessage_WorldInfo{WorldInfo: &agentpb.WorldInfo{}}},
		{Message: &agentpb.ServerMessage_WorldChunks{WorldChunks: &agentpb.WorldChunks{}}},
		{Message: &agentpb.ServerMessage_WorldPlayers{WorldPlayers: &agentpb.WorldPlayers{}}},
	}
	handle := func() {
		for _, msg := range messages {
			if answer := s.handle(context.Background(), logr.Discard(), id, msg, newMailbox()); answer != nil {
				t.Errorf("%T was answered: %v", msg.GetMessage(), answer)
			}
		}
	}

	handle()
	if !s.opts.Agents.Lookup(id.PodUID).WorldView {
		t.Error("the registry does not know that the agent shows its worlds")
	}

	views := &recordedViews{}
	s.opts.WorldViews = views
	handle()
	want := []string{
		"connected watched",
		"*agentpb.ServerMessage_WorldInfo watched",
		"*agentpb.ServerMessage_WorldChunks watched",
		"*agentpb.ServerMessage_WorldPlayers watched",
	}
	if !slices.Equal(views.calls, want) {
		t.Errorf("calls = %q, want %q", views.calls, want)
	}

	messages[0].GetHello().WorldView = false
	handle()
	if s.opts.Agents.Lookup(id.PodUID).WorldView {
		t.Error("an agent that reconnected without the world view still counts as having it")
	}
}
