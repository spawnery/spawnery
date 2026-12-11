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
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/phase"
)

const (
	// matchesGate keeps this out of hack/e2e.sh's run, whose images never
	// resolve; hack/e2e-matches.sh loads a real game image and the stand-in
	// plugin that hosts the game.
	matchesGate = "SPAWNERY_E2E_MATCHES"

	matchesManifest   = "test/e2e/manifests/matches.yaml"
	matchesGroup      = "duels"
	matchesProxyGroup = "gateway"
	matchesGame       = "skyduel"

	matchOpenWithin = 10 * time.Second
	// A lost server's matches leave the picture when its Server object goes or
	// the orphan sweep forgets its pod, within a minute; the rest is the
	// replacement server's start, as in waitReady.
	serverReplacedWithin = 6 * time.Minute
)

// TestMatchesStartAndEnd starts, numbers and ends matches of a game through a
// proxy's session, the way a plugin would, and reads each result back from the
// network picture that session is sent.
func TestMatchesStartAndEnd(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}

	applyManifest(t, matchesManifest)
	proxy := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)

	first := startMatch(t, proxy)
	wantMatch(t, "the first start", first, "skyduel-1", "")
	waitOpen(t, proxy, first)

	second := startMatch(t, proxy)
	wantMatch(t, "the second start", second, "skyduel-2", first.GetServer())
	waitOpen(t, proxy, second)

	third := startMatch(t, proxy)
	wantMatch(t, "the third start", third, "skyduel-3", "")
	if third.GetServer() == first.GetServer() {
		t.Fatalf("the third match went to %s, which already runs its perServer of 2",
			third.GetServer())
	}
	waitOpen(t, proxy, third)

	endMatch(t, proxy, first.GetId())
	eventually(t, 30*time.Second, "the ended skyduel-1 to leave the picture", func() (bool, string) {
		if m := matchByID(networkPicture(t, proxy), first.GetId()); m != nil {
			return false, fmt.Sprintf("still listed as %v on %s", m.GetState(), m.GetServer())
		}
		return true, ""
	})

	// Which server took skyduel-1 depends on which had reported the game by then,
	// so the expectation comes from the numbers of the two that now run one each.
	tied := placedFirst(t, networkPicture(t, proxy), first.GetServer(), third.GetServer())
	again := startMatch(t, proxy)
	wantMatch(t, "the start after skyduel-1 ended", again, "skyduel-1", "")
	if again.GetServer() != tied {
		t.Fatalf("the start after skyduel-1 ended put it on %s, want %s: %s and %s run one "+
			"match each, and a tie goes to the server with the lower number",
			again.GetServer(), tied, first.GetServer(), third.GetServer())
	}
	if again.GetId() == first.GetId() {
		t.Fatalf("the new skyduel-1 carries the id %s of the one that ended; an id is never reused",
			again.GetId())
	}
	waitOpen(t, proxy, again)

	lost := third.GetServer()
	deleteServerPod(t, lost)
	eventually(t, serverReplacedWithin, lost+"'s match to be gone and "+lost+" replaced", func() (bool, string) {
		picture := networkPicture(t, proxy)
		// Stronger than comparing incarnations: an Ephemeral server's name is never reused.
		for _, m := range picture.GetMatches() {
			if m.GetServer() == lost {
				return false, fmt.Sprintf("%s (%s) is still listed on %s", m.GetName(), m.GetId(), lost)
			}
		}
		for _, kept := range []*agentpb.MatchState{second, again} {
			if matchByID(picture, kept.GetId()) == nil {
				t.Fatalf("%s on %s left the picture when the pod of %s was deleted",
					kept.GetName(), kept.GetServer(), lost)
			}
		}
		var replacements []string
		for _, srv := range picture.GetServers() {
			if srv.GetGroup() == matchesGroup && srv.GetPhase() == string(phase.Ready) &&
				srv.GetName() != first.GetServer() && srv.GetName() != lost {
				replacements = append(replacements, srv.GetName())
			}
		}
		if len(replacements) == 0 {
			return false, "no Ready server has replaced " + lost + " yet"
		}
		return true, ""
	})

	resp := askToStartMatch(t, proxy, "tower")
	if resp.GetError().GetReason() != agentpb.RequestError_NOT_FOUND {
		t.Fatalf("a start of tower, which no group hosts, was answered %v, want NOT_FOUND", resp)
	}
}

func twoReadyServers(t *testing.T) {
	t.Helper()
	eventually(t, 6*time.Minute, "two Ready servers in group "+matchesGroup, func() (bool, string) {
		var ready int
		var seen []string
		for _, srv := range serversInGroup(t, matchesGroup) {
			if srv.Status.Phase == string(phase.Ready) {
				ready++
			}
			seen = append(seen, fmt.Sprintf("%s %s; %s", srv.Name, srv.Status.Phase,
				podTrouble(t, testNamespace, srv.Name)))
		}
		return ready >= 2, strings.Join(seen, " | ")
	})
}

// startMatch asks again while the answer is UNAVAILABLE, which a caller may
// repeat: the operator takes a start only once each server has reported the
// games it hosts.
func startMatch(t *testing.T, proxy *corev1.Pod) *agentpb.MatchState {
	t.Helper()
	var started *agentpb.MatchState
	eventually(t, 2*time.Minute, "a start of "+matchesGame+" to be taken", func() (bool, string) {
		resp := askToStartMatch(t, proxy, matchesGame)
		if m := resp.GetStartMatch().GetMatch(); m != nil {
			started = m
			return true, ""
		}
		if resp.GetError().GetReason() == agentpb.RequestError_UNAVAILABLE {
			return false, resp.GetError().GetMessage()
		}
		t.Fatalf("a start of %s was answered %v, not with a match", matchesGame, resp)
		return false, ""
	})
	return started
}

func askToStartMatch(t *testing.T, proxy *corev1.Pod, game string) *agentpb.CloudResponse {
	t.Helper()
	s := openProxySession(t, proxy)
	defer s.close()
	return s.ask(t, &agentpb.CloudRequest{
		Request: &agentpb.CloudRequest_StartMatch{
			StartMatch: &agentpb.StartMatchRequest{Game: game},
		},
	})
}

func endMatch(t *testing.T, proxy *corev1.Pod, id string) {
	t.Helper()
	s := openProxySession(t, proxy)
	defer s.close()
	resp := s.ask(t, &agentpb.CloudRequest{
		Request: &agentpb.CloudRequest_EndMatch{
			EndMatch: &agentpb.EndMatchRequest{MatchId: id},
		},
	})
	if resp.GetEndMatch() == nil {
		t.Fatalf("ending match %s was answered %v, not with an end", id, resp.GetError())
	}
}

// wantMatch checks a start's answer; an empty server accepts any.
func wantMatch(t *testing.T, which string, m *agentpb.MatchState, name, server string) {
	t.Helper()
	if m.GetName() != name || m.GetGame() != matchesGame {
		t.Fatalf("%s made %s of game %s, want %s of %s: a match takes the lowest number "+
			"no live match of its game holds", which, m.GetName(), m.GetGame(), name, matchesGame)
	}
	if server != "" && m.GetServer() != server {
		t.Fatalf("%s put %s on %s, want %s: a match goes to the server with the most "+
			"matches that still has room, so the emptier ones can go", which, name, m.GetServer(), server)
	}
	if m.GetId() == "" || m.GetServer() == "" {
		t.Fatalf("%s answered %v, without an id or a server", which, m)
	}
}

// waitOpen waits for the stand-in's onStart, which opens every match it is given.
func waitOpen(t *testing.T, proxy *corev1.Pod, want *agentpb.MatchState) {
	t.Helper()
	eventually(t, matchOpenWithin, want.GetName()+" to show as OPEN in the picture", func() (bool, string) {
		m := matchByID(networkPicture(t, proxy), want.GetId())
		if m == nil {
			return false, "not listed"
		}
		if m.GetName() != want.GetName() || m.GetServer() != want.GetServer() {
			t.Fatalf("the picture lists match %s as %s on %s, but its start answered %s on %s",
				want.GetId(), m.GetName(), m.GetServer(), want.GetName(), want.GetServer())
		}
		if m.GetState() != agentpb.MatchState_OPEN {
			return false, "state " + m.GetState().String()
		}
		return true, ""
	})
}

func matchByID(picture *agentpb.NetworkState, id string) *agentpb.MatchState {
	for _, m := range picture.GetMatches() {
		if m.GetId() == id {
			return m
		}
	}
	return nil
}

// placedFirst returns which of two servers holding as many matches the operator
// tries first: the lower number, an unnumbered one last, then the name.
func placedFirst(t *testing.T, picture *agentpb.NetworkState, a, b string) string {
	t.Helper()
	rank := map[string]int64{}
	for _, srv := range picture.GetServers() {
		rank[srv.GetName()] = int64(srv.GetNumber())
		if srv.GetNumber() == 0 {
			rank[srv.GetName()] = math.MaxInt64
		}
	}
	ra, okA := rank[a]
	rb, okB := rank[b]
	if !okA || !okB {
		t.Fatalf("the network picture lists %s: %t, %s: %t, want both", a, okA, b, okB)
	}
	if rb < ra || (rb == ra && b < a) {
		return b
	}
	return a
}

// networkPicture opens a session and returns the picture the operator sends a
// proxy as it joins, built at that moment.
func networkPicture(t *testing.T, proxy *corev1.Pod) *agentpb.NetworkState {
	t.Helper()
	s := openProxySession(t, proxy)
	defer s.close()
	deadline := time.Now().Add(30 * time.Second)
	for {
		msg, err := s.recv(t, time.Until(deadline))
		if err != nil {
			t.Fatalf("waiting for a network picture on %s's session: %v", proxy.Name, err)
		}
		if state := msg.GetNetworkState(); state != nil {
			return state
		}
	}
}

func deleteServerPod(t *testing.T, server string) {
	t.Helper()
	var srv spawneryv1alpha1.Server
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: server}, &srv); err != nil {
		t.Fatalf("get server %s: %v", server, err)
	}
	if srv.Status.PodName == "" {
		t.Fatalf("server %s names no pod", server)
	}
	pod := &corev1.Pod{}
	pod.Namespace, pod.Name = testNamespace, srv.Status.PodName
	if err := k8s.Delete(ctx, pod); err != nil {
		t.Fatalf("delete pod %s of server %s: %v", pod.Name, server, err)
	}
}
