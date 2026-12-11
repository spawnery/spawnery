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

package agentserver_test

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/podspec"
)

// The real session code: the connect waits off the server's own loop, so the
// seat order it sends that same server can be answered on the stream it came
// in on.
func TestAServerCanSeatAPlayerInItsOwnMatch(t *testing.T) {
	const (
		matchID = "44444444-4444-4444-8444-444444444444"
		player  = "55555555-5555-4555-8555-555555555555"
	)
	f := newServerFixture(t)
	if err := f.c.Create(f.ctx, &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby", Namespace: f.ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
			Type:       spawneryv1alpha1.ServerGroupEphemeral,
			Image:      "example/paper:1",
			MaxPlayers: 100,
			Scaling:    &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 2, SpareSlots: 10},
			Matches: &spawneryv1alpha1.MatchesSpec{
				PerServer: 2,
				Games:     []spawneryv1alpha1.GameSpec{{Name: "skyduel", MaxPlayers: 12}},
			},
		},
	}); err != nil {
		t.Fatalf("create ServerGroup: %v", err)
	}
	pod := f.pod("lobby-aaaa")
	srv := &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "lobby-aaaa", Namespace: f.ns},
		Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "lobby"}},
	}
	if err := f.c.Create(f.ctx, srv); err != nil {
		t.Fatalf("create Server: %v", err)
	}
	srv.Status = spawneryv1alpha1.ServerStatus{
		Phase: "Ready", PodName: pod.Name, PodUID: string(pod.UID), Registered: true,
	}
	if err := f.c.Status().Update(f.ctx, srv); err != nil {
		t.Fatalf("Server status: %v", err)
	}
	f.agents.Connect("proxy-x", agent.RoleProxy)
	if err := f.agents.ReportRoster("proxy-x", f.ns, []agent.RosterEntry{
		{UUID: player, Name: "alice", Server: "elsewhere"},
	}); err != nil {
		t.Fatalf("ReportRoster: %v", err)
	}

	server, closeServer := dialAgent(t, f.ctx, f.addr, f.ca,
		f.token(podspec.ServerServiceAccountName, []string{podspec.AgentTokenAudience}, pod))
	defer closeServer()
	for {
		msg, err := server.Recv()
		if err != nil {
			t.Fatalf("server Recv: %v", err)
		}
		if msg.GetNetworkState() != nil {
			break
		}
	}

	for _, msg := range []*agentpb.ServerMessage{
		{Message: &agentpb.ServerMessage_MatchReport{MatchReport: &agentpb.MatchReport{
			Games: []string{"skyduel"},
			Matches: []*agentpb.ReportedMatch{{
				Id: matchID, Game: "skyduel", Number: 1, State: agentpb.MatchState_OPEN, MaxPlayers: 12,
			}},
		}}},
		{Message: &agentpb.ServerMessage_CloudRequest{CloudRequest: &agentpb.CloudRequest{
			Id: 9, Request: &agentpb.CloudRequest_Connect{Connect: &agentpb.ConnectRequest{
				PlayerUuid: player, Target: &agentpb.ConnectRequest_Match{Match: matchID},
			}},
		}}},
	} {
		if err := server.Send(msg); err != nil {
			t.Fatalf("server Send: %v", err)
		}
	}
	asked := time.Now()

	var (
		answer *agentpb.CloudResponse
		seated bool
	)
	for answer == nil {
		msg, err := server.Recv()
		if err != nil {
			t.Fatalf("server Recv: %v", err)
		}
		if order := msg.GetSeatPlayer(); order != nil {
			seated = order.GetMatchId() == matchID && order.GetPlayerUuid() == player
			if err := server.Send(&agentpb.ServerMessage{Message: &agentpb.ServerMessage_SeatOutcome{
				SeatOutcome: &agentpb.SeatOutcome{Id: order.GetId(), Ok: true},
			}}); err != nil {
				t.Fatalf("server Send: %v", err)
			}
		}
		answer = msg.GetCloudResponse()
	}

	if took := time.Since(asked); took > time.Second {
		t.Errorf("the answer took %s, want it within a second", took)
	}
	if !seated {
		t.Error("the server was not asked to seat the player in its match")
	}
	got := answer.GetConnect()
	if answer.GetId() != 9 || !got.GetOrdered() || got.GetTarget() != "lobby-aaaa" || got.GetMatch() != matchID {
		t.Errorf("answer = %v, want a move to lobby-aaaa ordered for match %s", answer, matchID)
	}
}
