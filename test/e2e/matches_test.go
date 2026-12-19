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
	"cmp"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
)

const (
	// matchesGate keeps this out of hack/e2e.sh's run, whose images never
	// resolve; hack/e2e-matches.sh loads a real game image and the stand-in
	// plugin that hosts the game.
	matchesGate = "SPAWNERY_E2E_MATCHES"
	// hack/e2e-matches-canvas.sh names its own manifest, whose match group
	// runs the Canvas image, and the server that image carries.
	matchesManifestEnv = "SPAWNERY_E2E_MATCHES_MANIFEST"
	matchesServerEnv   = "SPAWNERY_E2E_MATCHES_SERVER"

	matchesGroup        = "duels"
	matchesLobbyGroup   = "lobby"
	matchesProxyGroup   = "caller"
	matchesGatewayGroup = "gateway"
	matchesGame         = "skyduel"

	// skyduel's rejoinSeconds in matches.yaml.
	matchesRejoin = 15 * time.Second

	matchOpenWithin = 10 * time.Second
	seatedWithin    = 30 * time.Second
	// A lost server's matches leave the picture when its Server object goes or
	// the orphan sweep forgets its pod, within a minute; the rest is the
	// replacement server's start, as in waitReady.
	serverReplacedWithin = 6 * time.Minute
)

var (
	matchesManifest = cmp.Or(os.Getenv(matchesManifestEnv), "test/e2e/manifests/matches.yaml")
	// The server the match group runs, purpur or canvas: the image's name.
	matchesServer = cmp.Or(os.Getenv(matchesServerEnv), "purpur")
)

func onCanvas() bool { return matchesServer == "canvas" }

// applyMatches applies the run's manifest and checks that its match group
// runs the server the run names.
func applyMatches(t *testing.T) {
	t.Helper()
	applyManifest(t, matchesManifest)
	var g spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
		t.Fatalf("get ServerGroup %s: %v", matchesGroup, err)
	}
	if want := "ghcr.io/spawnery/" + matchesServer + ":"; !strings.HasPrefix(g.Spec.Image, want) {
		t.Fatalf("ServerGroup %s runs %s, want %s<tag>: the manifest %s and %s=%q disagree",
			matchesGroup, g.Spec.Image, want, matchesManifest, matchesServerEnv, os.Getenv(matchesServerEnv))
	}
}

// TestMatchesStartAndEnd starts, numbers and ends matches of a game through a
// proxy's session, the way a plugin would, and reads each result back from the
// network picture that session is sent.
func TestMatchesStartAndEnd(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}

	applyMatches(t)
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

	lost, survivor, kept := third.GetServer(), first.GetServer(), []*agentpb.MatchState{second, again}
	if again.GetServer() == lost {
		lost, survivor, kept = first.GetServer(), third.GetServer(), []*agentpb.MatchState{third, again}
	}
	deleteServerPod(t, lost)
	eventually(t, serverReplacedWithin, lost+"'s match to be gone and "+lost+" replaced", func() (bool, string) {
		picture := networkPicture(t, proxy)
		// Stronger than comparing incarnations: an Ephemeral server's name is never reused.
		for _, m := range picture.GetMatches() {
			if m.GetServer() == lost {
				return false, fmt.Sprintf("%s (%s) is still listed on %s", m.GetName(), m.GetId(), lost)
			}
		}
		for _, k := range kept {
			if matchByID(picture, k.GetId()) == nil {
				t.Fatalf("%s on %s left the picture when the pod of %s was deleted",
					k.GetName(), k.GetServer(), lost)
			}
		}
		var replacements []string
		for _, srv := range picture.GetServers() {
			if srv.GetGroup() == matchesGroup && srv.GetPhase() == string(phase.Ready) &&
				srv.GetName() != survivor && srv.GetName() != lost {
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

// TestMatchesSeatAndDoor logs a client in through a real proxy, has the
// operator seat it in a match by game, and follows it onto the match's server,
// through that server's door, and off again.
func TestMatchesSeatAndDoor(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}
	joinPath, err := exec.LookPath("spawnery-join")
	if err != nil {
		t.Fatalf("spawnery-join not on PATH (%v); the dev shell carries it, run this through nix develop", err)
	}

	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)
	waitForTheWayIn(t)
	// The fullest open match takes a connect by game, so one left over from
	// another test would take the player instead of this test's.
	endEveryMatch(t, caller)

	const username = "seated"
	player := startHeldJoin(t, joinPath, username, 5*time.Minute)
	defer player.stop()
	gateway, landed := whereIs(t, player, gatewayPods)
	if group := groupOfServer(t, landed); group != matchesLobbyGroup {
		t.Fatalf("%s's login landed on %s of group %s, want group %s: the proxy passes over "+
			"%s, first in its fallbackGroups, because it hosts matches", username, landed, group,
			matchesLobbyGroup, matchesGroup)
	}
	for _, srv := range readyServersOf(t, matchesGroup) {
		if refused := doorRefusals(t, srv, username); len(refused) > 0 {
			t.Fatalf("%s reached the door of %s on its way in, which the proxy should never have "+
				"tried: %s", username, srv, strings.Join(refused, " | "))
		}
	}

	var uuid string
	eventually(t, 30*time.Second, username+" in the roster on "+landed, func() (bool, string) {
		p := rosterEntry(networkPicture(t, caller), username)
		if p == nil {
			return false, "not listed"
		}
		uuid = p.GetUuid()
		return p.GetServer() == landed, "on " + p.GetServer()
	})

	m := startMatch(t, caller)
	waitOpen(t, caller, m)
	if log, err := serverLog(t, m.GetServer()); err != nil || !strings.Contains(log,
		"a login without a seat is refused") {
		t.Fatalf("%s, which runs %s, never said it refuses a login without a seat (read error: %v), "+
			"so nothing here would tell a seat from an open door", m.GetServer(), m.GetName(), err)
	}

	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Game{Game: matchesGame},
	})
	got := resp.GetConnect()
	if !got.GetOrdered() || got.GetMatch() != m.GetId() || got.GetTarget() != m.GetServer() {
		t.Fatalf("connect(%s, game %s) was answered %v, want ordered into %s (%s) on %s",
			username, matchesGame, resp, m.GetName(), m.GetId(), m.GetServer())
	}

	joined := fmt.Sprintf("onJoin match=%s player=%s", m.GetId(), uuid)
	eventually(t, seatedWithin, username+" seated in "+m.GetName()+" and on "+m.GetServer(), func() (bool, string) {
		picture := networkPicture(t, caller)
		var on string
		if p := rosterEntry(picture, username); p != nil {
			on = p.GetServer()
		}
		var seats []string
		if listed := matchByID(picture, m.GetId()); listed != nil {
			seats = listed.GetPlayers()
		}
		connected := lastServerConnection(testNamespace, gateway, username)
		log, err := serverLog(t, m.GetServer())
		heard := err == nil && strings.Contains(log, joined)
		if on == m.GetServer() && slices.Contains(seats, uuid) && connected == m.GetServer() && heard {
			return true, ""
		}
		return false, fmt.Sprintf("roster: on %q; seats of %s: %v; the proxy last connected them to %q; "+
			"onJoin logged: %t; door refusals on %s: %v",
			on, m.GetName(), seats, connected, heard, m.GetServer(), doorRefusals(t, m.GetServer(), username))
	})

	for _, refused := range []struct {
		what   string
		target *agentpb.ConnectRequest
	}{
		{"group " + matchesGroup, &agentpb.ConnectRequest{
			PlayerUuid: uuid, Target: &agentpb.ConnectRequest_Group{Group: matchesGroup}}},
		{"server " + m.GetServer() + " by name", &agentpb.ConnectRequest{
			PlayerUuid: uuid, Target: &agentpb.ConnectRequest_Server{Server: m.GetServer()}}},
	} {
		resp := askToConnect(t, caller, refused.target)
		if resp.GetError().GetReason() != agentpb.RequestError_REFUSED {
			t.Fatalf("connect(%s, %s) was answered %v, want REFUSED: a match host is joined by "+
				"match or by game, never by its own or its group's name", username, refused.what, resp)
		}
	}

	player.stop()
	quit := time.Now()
	left := fmt.Sprintf("onLeave match=%s player=%s", m.GetId(), uuid)
	eventually(t, 30*time.Second, "the stand-in's onLeave for "+username, func() (bool, string) {
		log, err := serverLog(t, m.GetServer())
		if err != nil {
			return false, err.Error()
		}
		return strings.Contains(log, left), "not logged"
	})
	listed := matchByID(networkPicture(t, caller), m.GetId())
	if looked := time.Since(quit); looked >= matchesRejoin {
		t.Fatalf("the first look at %s after %s's onLeave came %s after the client went, past "+
			"skyduel's rejoinSeconds of %s, so it cannot show the seat outliving the quit",
			m.GetName(), username, looked.Round(100*time.Millisecond), matchesRejoin)
	}
	if listed == nil || !slices.Contains(listed.GetPlayers(), uuid) {
		t.Fatalf("%s no longer lists %s right after onLeave (listed: %v): a seat outlives a quit "+
			"by the game's rejoinSeconds of %s", m.GetName(), username, listed, matchesRejoin)
	}
	eventually(t, matchesRejoin+30*time.Second, m.GetName()+" to stop listing "+username, func() (bool, string) {
		listed := matchByID(networkPicture(t, caller), m.GetId())
		if listed == nil {
			t.Fatalf("%s left the picture while %s's seat was in its rejoin time", m.GetName(), username)
		}
		if slices.Contains(listed.GetPlayers(), uuid) {
			return false, "still listed"
		}
		if since := time.Since(quit); since < matchesRejoin {
			t.Fatalf("%s stopped listing %s %s after the client went, inside skyduel's rejoinSeconds "+
				"of %s: a seat outlives a quit by the game's rejoin time",
				m.GetName(), username, since.Round(100*time.Millisecond), matchesRejoin)
		}
		return true, ""
	})
}

// waitForTheWayIn waits for what a client logs in through: a Ready pod of
// gateway and a Ready lobby server to land on.
func waitForTheWayIn(t *testing.T) {
	t.Helper()
	eventually(t, 6*time.Minute, "a Ready server in group "+matchesLobbyGroup, func() (bool, string) {
		return len(readyServersOf(t, matchesLobbyGroup)) > 0, "none yet"
	})
	eventually(t, 3*time.Minute, "a Ready pod of proxy group "+matchesGatewayGroup, func() (bool, string) {
		pods, err := gatewayPods()
		if err != nil {
			return false, err.Error()
		}
		for i := range pods {
			if podReady(&pods[i]) {
				return true, ""
			}
		}
		return false, fmt.Sprintf("%d pod(s), none Ready", len(pods))
	})
}

func gatewayPods() ([]corev1.Pod, error) {
	var list corev1.PodList
	err := k8s.List(ctx, &list, client.InNamespace(testNamespace),
		client.MatchingLabels{podspec.LabelGroup: matchesGatewayGroup, podspec.LabelRole: podspec.RoleProxy})
	return list.Items, err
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

func endEveryMatch(t *testing.T, caller *corev1.Pod) {
	t.Helper()
	for _, m := range networkPicture(t, caller).GetMatches() {
		endMatch(t, caller, m.GetId())
	}
	eventually(t, 30*time.Second, "every match to leave the picture", func() (bool, string) {
		left := networkPicture(t, caller).GetMatches()
		return len(left) == 0, fmt.Sprintf("%d still listed", len(left))
	})
}

func askToConnect(t *testing.T, caller *corev1.Pod, req *agentpb.ConnectRequest) *agentpb.CloudResponse {
	t.Helper()
	s := openProxySession(t, caller)
	defer s.close()
	return s.ask(t, &agentpb.CloudRequest{
		Request: &agentpb.CloudRequest_Connect{Connect: req},
	})
}

func rosterEntry(picture *agentpb.NetworkState, name string) *agentpb.RosterEntry {
	for _, p := range picture.GetPlayers() {
		if p.GetName() == name {
			return p
		}
	}
	return nil
}

func readyServersOf(t *testing.T, group string) []string {
	t.Helper()
	var names []string
	for _, srv := range serversInGroup(t, group) {
		if srv.Status.Phase == string(phase.Ready) {
			names = append(names, srv.Name)
		}
	}
	return names
}

func groupOfServer(t *testing.T, server string) string {
	t.Helper()
	var srv spawneryv1alpha1.Server
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: server}, &srv); err != nil {
		t.Fatalf("get server %s: %v", server, err)
	}
	return srv.Spec.GroupRef.Name
}

func serverLog(t *testing.T, server string) (string, error) {
	t.Helper()
	var srv spawneryv1alpha1.Server
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: server}, &srv); err != nil {
		return "", err
	}
	return readPodLog(testNamespace, srv.Status.PodName, &corev1.PodLogOptions{Container: podspec.ContainerName})
}

func doorRefusals(t *testing.T, server, username string) []string {
	t.Helper()
	log, _ := serverLog(t, server)
	return linesContaining(log, "refused '"+username+"': no seat in a match")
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

// TestMatchesSizeAndRetire sizes duels by its free match places, and retires a
// match host by its matches: one with a running match and nobody on it is not
// removed for lack of demand, neither while a new idle server stands beside it
// nor with no floor and no spare places asked for, and a retired one
// stays in the proxies' table until its last match has ended.
func TestMatchesSizeAndRetire(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}
	joinPath, err := exec.LookPath("spawnery-join")
	if err != nil {
		t.Fatalf("spawnery-join not on PATH (%v); the dev shell carries it, run this through nix develop", err)
	}

	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	waitForTheWayIn(t)
	endEveryMatch(t, caller)

	var saved *spawneryv1alpha1.ServerGroupSpec
	patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) {
		saved = spec.DeepCopy()
		spec.Scaling.MinReplicas = 1
		spec.Scaling.MaxReplicas = 3
		spec.Scaling.SpareSlots = 0
		spec.Scaling.ScaleDownStabilizationSeconds = 20
		spec.Matches.SpareMatches = ptr.To[int32](1)
	})
	// applyManifest only creates, so applying it again would leave these settings.
	t.Cleanup(func() {
		patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) {
			spec.Scaling, spec.Matches = saved.Scaling, saved.Matches
		})
	})

	var host string
	eventually(t, 6*time.Minute, matchesGroup+" to come down to one Ready server", func() (bool, string) {
		servers := nonFailedServersInGroup(t, matchesGroup)
		var seen []string
		for _, srv := range servers {
			seen = append(seen, fmt.Sprintf("%s %s, retire %t", srv.Name, srv.Status.Phase, srv.Spec.Retire))
		}
		if len(servers) != 1 || servers[0].Status.Phase != string(phase.Ready) || servers[0].Spec.Retire {
			return false, strings.Join(seen, " | ")
		}
		host = servers[0].Name
		return true, ""
	})

	var started []*agentpb.MatchState
	for range 2 {
		m := startMatch(t, caller)
		if m.GetServer() != host {
			t.Fatalf("%s went to %s, want %s, the group's one server", m.GetName(), m.GetServer(), host)
		}
		waitOpen(t, caller, m)
		started = append(started, m)
	}
	ended, kept := started[0], started[1]

	var spare string
	eventually(t, serverReplacedWithin, "a second Ready server beside "+host+
		", whose two matches leave the group no free place", func() (bool, string) {
		var seen []string
		for _, srv := range serversInGroup(t, matchesGroup) {
			if srv.Name != host && srv.Status.Phase == string(phase.Ready) && !srv.Spec.Retire {
				spare = srv.Name
				return true, ""
			}
			seen = append(seen, fmt.Sprintf("%s %s; %s", srv.Name, srv.Status.Phase,
				podTrouble(t, testNamespace, srv.Name)))
		}
		return false, strings.Join(seen, " | ")
	})

	endMatch(t, caller, ended.GetId())
	eventually(t, 2*time.Minute, spare+" to be removed once "+host+" has a free place again", func() (bool, string) {
		var hostServer spawneryv1alpha1.Server
		switch err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: host}, &hostServer); {
		case apierrors.IsNotFound(err):
			t.Fatalf("%s's Server went while %s still ran on it: a server with a live match is not "+
				"removed for lack of demand", host, kept.GetName())
		case err != nil:
			return false, err.Error()
		case hostServer.Status.Phase != string(phase.Ready):
			t.Fatalf("%s left Ready for %s while %s still ran on it: a server with a live match is not "+
				"removed for lack of demand", host, hostServer.Status.Phase, kept.GetName())
		}
		var srv spawneryv1alpha1.Server
		err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: spare}, &srv)
		if apierrors.IsNotFound(err) {
			return true, ""
		}
		if err != nil {
			return false, err.Error()
		}
		return false, "phase " + srv.Status.Phase
	})

	// With no floor and no spare places asked for, only the match keeps host.
	setFloorAndSpare(t, 0, 0)
	held := time.Now()
	for since := time.Duration(0); since < 20*time.Second+30*time.Second; since = time.Since(held) {
		picture := networkPicture(t, caller)
		if listed := serverState(picture, host); listed.GetPhase() != string(phase.Ready) || listed.GetPlayers() != 0 {
			t.Fatalf("%s into minReplicas 0 and spareMatches 0 the picture lists %s as %v, want it Ready "+
				"with nobody on it: a server with a live match is not removed for lack of demand",
				since.Round(time.Second), host, listed)
		}
		if m := matchByID(picture, kept.GetId()); m == nil || m.GetState() != agentpb.MatchState_OPEN {
			t.Fatalf("%s into minReplicas 0 and spareMatches 0 the picture lists %s as %v, want it OPEN on %s",
				since.Round(time.Second), kept.GetName(), m, host)
		}
		time.Sleep(2 * time.Second)
	}
	setFloorAndSpare(t, 1, 1)

	const username = "retiree"
	player := startHeldJoin(t, joinPath, username, 10*time.Minute)
	defer player.stop()
	_, landed := whereIs(t, player, gatewayPods)
	var uuid string
	eventually(t, 30*time.Second, username+" in the roster on "+landed, func() (bool, string) {
		p := rosterEntry(networkPicture(t, caller), username)
		if p == nil {
			return false, "not listed"
		}
		uuid = p.GetUuid()
		return p.GetServer() == landed, "on " + p.GetServer()
	})

	retireServer(t, caller, host)
	retired := time.Now()
	waited := false
	for since := time.Duration(0); since < 30*time.Second; since = time.Since(retired) {
		picture := networkPicture(t, caller)
		if listed := serverState(picture, host); listed.GetPhase() != string(phase.Ready) || !listed.GetRegistered() {
			t.Fatalf("%s after retire(%s) the picture lists it as %v, want it Ready and registered: "+
				"a retiring match host keeps serving until its last match has ended",
				since.Round(time.Second), host, listed)
		}
		if m := matchByID(picture, kept.GetId()); m == nil || m.GetState() != agentpb.MatchState_OPEN {
			t.Fatalf("%s after retire(%s) the picture lists %s as %v, want it OPEN",
				since.Round(time.Second), host, kept.GetName(), m)
		}
		waited = waited || readyReason(t, host) == phase.ReasonRetiringAfterMatches
		time.Sleep(2 * time.Second)
	}
	if !waited {
		t.Fatalf("in the 30 s after retire(%s) its Ready condition never gave the reason %s, so nothing "+
			"shows the operator held it for its match rather than not yet seeing the retirement",
			host, phase.ReasonRetiringAfterMatches)
	}

	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Game{Game: matchesGame},
	})
	if resp.GetError().GetReason() != agentpb.RequestError_UNAVAILABLE ||
		!strings.Contains(resp.GetError().GetMessage(), "free seat") {
		t.Fatalf("connect(%s, game %s), with %s on the retiring %s the only open match, was answered %v, "+
			"want UNAVAILABLE for want of a free seat: a connect by game passes over a retiring host",
			username, matchesGame, kept.GetName(), host, resp)
	}
	resp = askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Match{Match: kept.GetId()},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != kept.GetId() || got.GetTarget() != host {
		t.Fatalf("connect(%s, match %s) was answered %v, want ordered into it on %s: a retiring "+
			"host's match stays joinable by id", username, kept.GetId(), resp, host)
	}

	var replacement string
	eventually(t, serverReplacedWithin, "a Ready server to replace the retiring "+host, func() (bool, string) {
		var seen []string
		hostListed := false
		for _, srv := range serversInGroup(t, matchesGroup) {
			if srv.Name == host {
				hostListed = true
				if srv.Status.Phase != string(phase.Ready) {
					t.Fatalf("%s left Ready for %s while %s still ran on it", host, srv.Status.Phase, kept.GetName())
				}
				continue
			}
			if srv.Status.Phase == string(phase.Ready) && !srv.Spec.Retire {
				replacement = srv.Name
				return true, ""
			}
			seen = append(seen, fmt.Sprintf("%s %s; %s", srv.Name, srv.Status.Phase,
				podTrouble(t, testNamespace, srv.Name)))
		}
		if !hostListed {
			t.Fatalf("%s's Server went while %s still ran on it", host, kept.GetName())
		}
		return false, strings.Join(seen, " | ")
	})
	if m := startMatch(t, caller); m.GetServer() == host {
		t.Fatalf("a start after retire(%s) went to %s, while %s, which replaced it, was Ready: "+
			"a retiring server is given no new match", host, m.GetServer(), replacement)
	}

	player.stop()
	endMatch(t, caller, kept.GetId())
	eventually(t, 2*time.Minute, host+"'s Server to be gone once its last match has ended", func() (bool, string) {
		var srv spawneryv1alpha1.Server
		err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: host}, &srv)
		if apierrors.IsNotFound(err) {
			return true, ""
		}
		if err != nil {
			return false, err.Error()
		}
		return false, "phase " + srv.Status.Phase
	})
}

func setFloorAndSpare(t *testing.T, minReplicas, spareMatches int32) {
	t.Helper()
	patchMatchGroup(t, func(spec *spawneryv1alpha1.ServerGroupSpec) {
		spec.Scaling.MinReplicas = minReplicas
		spec.Matches.SpareMatches = ptr.To(spareMatches)
	})
}

func patchMatchGroup(t *testing.T, mutate func(*spawneryv1alpha1.ServerGroupSpec)) {
	t.Helper()
	var g spawneryv1alpha1.ServerGroup
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
		t.Fatalf("get ServerGroup %s: %v", matchesGroup, err)
	}
	if g.Spec.Scaling == nil || g.Spec.Matches == nil {
		t.Fatalf("ServerGroup %s has no scaling or no matches block; this test edits both", matchesGroup)
	}
	patch := client.MergeFrom(g.DeepCopy())
	mutate(&g.Spec)
	if err := k8s.Patch(ctx, &g, patch); err != nil {
		t.Fatalf("patch ServerGroup %s: %v", matchesGroup, err)
	}
}

func retireServer(t *testing.T, caller *corev1.Pod, server string) {
	t.Helper()
	s := openProxySession(t, caller)
	defer s.close()
	resp := s.ask(t, &agentpb.CloudRequest{
		Request: &agentpb.CloudRequest_Retire{Retire: &agentpb.RetireRequest{Server: server}},
	})
	if resp.GetRetire() == nil {
		t.Fatalf("retire(%s) was answered %v, not with a retirement", server, resp.GetError())
	}
}

func serverState(picture *agentpb.NetworkState, name string) *agentpb.ServerState {
	for _, srv := range picture.GetServers() {
		if srv.GetName() == name {
			return srv
		}
	}
	return nil
}

func readyReason(t *testing.T, server string) string {
	t.Helper()
	var srv spawneryv1alpha1.Server
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: server}, &srv); err != nil {
		t.Fatalf("get server %s: %v", server, err)
	}
	if c := meta.FindStatusCondition(srv.Status.Conditions, spawneryv1alpha1.ConditionReady); c != nil {
		return c.Reason
	}
	return ""
}

const (
	// hack/e2e-matches.sh puts both into duels' extraFiles claim, so every
	// duels server starts with them beside its own worlds.
	leftoverWorld = "e2e00000-0000-4000-8000-000000000001_leftover"
	controlWorld  = "e2e-control"
	// MC 26 keeps a world created at runtime inside the main world's folder.
	matchWorldsDir = "/data/world/dimensions/minecraft"
	claimWorldsDir = podspec.FileSourceMountPath + "/world/dimensions/minecraft"
	standInArena   = "arena"

	tornDownWithin = 30 * time.Second
)

// TestMatchesIsolateWorlds follows a match's world and its player: the world
// carries the match's id and no autosave, every login on the match host
// lands at the holding world's spawn, a returning one too, and once the match
// ends its player is sent on to the lobby, the world unloaded and its folder
// deleted. A folder named like a match world that a server starts with is gone
// once it is up. Visibility, messages, respawn and portals are the tests' in
// matches_with_clients_test.go. Every log line it reads names this run's
// match, so it can run again on a kept cluster.
func TestMatchesIsolateWorlds(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}
	joinPath, err := exec.LookPath("spawnery-join")
	if err != nil {
		t.Fatalf("spawnery-join not on PATH (%v); the dev shell carries it, run this through nix develop", err)
	}

	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)
	waitForTheWayIn(t)
	endEveryMatch(t, caller)

	m := startMatch(t, caller)
	waitOpen(t, caller, m)
	host := m.GetServer()
	arena := m.GetId() + "_" + standInArena

	listed := listDirs(t, host, claimWorldsDir, matchWorldsDir)
	planted, folders := listed[0], listed[1]
	if !slices.Contains(planted, leftoverWorld) || !slices.Contains(planted, controlWorld) {
		t.Fatalf("%s's extraFiles claim, mounted at %s, holds %v, want %s and %s: without both nothing "+
			"shows that the server started with a leftover to delete", host, claimWorldsDir, planted,
			leftoverWorld, controlWorld)
	}
	if !slices.Contains(folders, controlWorld) {
		t.Fatalf("%s's %s holds %v, without %s, which the entrypoint copies from the claim before the "+
			"server starts: the copy did not happen, or the startup sweep took a folder it must leave",
			host, matchWorldsDir, folders, controlWorld)
	}
	if slices.Contains(folders, leftoverWorld) {
		t.Fatalf("%s started with %s in %s and still has it now that it is Ready: no folder named "+
			"like a match world survives a start (%v)", host, leftoverWorld, matchWorldsDir, folders)
	}

	created := standInLine(t, host, regexp.MustCompile(`world=`+regexp.QuoteMeta(arena)+
		` folder=(\S+) owner=(\S+) autosave=(\S+) worldNames=\[(.*)\]`))
	if folder, want := created[1], "world/dimensions/minecraft/"+arena; !strings.HasSuffix(folder, want) {
		t.Fatalf("the stand-in created %s in %s, want a folder ending in %s", arena, folder, want)
	}
	if owner := created[2]; owner != m.GetId() {
		t.Fatalf("matchOfWorld(%s) named %s, want %s, whose worldName gave the name", arena, owner, m.GetId())
	}
	if autosave := created[3]; autosave != "false" {
		t.Fatalf("%s's autosave was %s right after createWorld returned, want false: the agent turns it "+
			"off as the world is created", arena, autosave)
	}
	if names := created[4]; names != arena {
		t.Fatalf("worldNames() of %s was [%s] right after %s was created, want [%s]", m.GetName(), names, arena, arena)
	}
	if folders := listDirs(t, host, matchWorldsDir)[0]; !slices.Contains(folders, arena) {
		t.Fatalf("%s's %s holds %v while %s runs, without %s", host, matchWorldsDir, folders, m.GetName(), arena)
	}

	const username = "isolated"
	before := connectionCounts(t, username)
	player := startHeldJoin(t, joinPath, username, 5*time.Minute)
	defer player.stop()
	gateway, uuid := onALobbyServer(t, caller, player, before)

	seatByGame(t, caller, m, gateway, username, uuid, 1)
	landedAtTheSpawn(t, host, m.GetId(), uuid, 1)

	// The quit saves the player's position in the arena, which is still
	// loaded: only the agent puts the next login anywhere else.
	player.stop()
	eventually(t, matchesRejoin+30*time.Second, m.GetName()+" to stop listing "+username, func() (bool, string) {
		listed := matchByID(networkPicture(t, caller), m.GetId())
		if listed == nil {
			t.Fatalf("%s left the picture after %s quit", m.GetName(), username)
		}
		return !slices.Contains(listed.GetPlayers(), uuid), "still listed"
	})
	before = connectionCounts(t, username)
	again := startHeldJoin(t, joinPath, username, 5*time.Minute)
	defer again.stop()
	gateway, _ = onALobbyServer(t, caller, again, before)
	seatByGame(t, caller, m, gateway, username, uuid, 2)
	landedAtTheSpawn(t, host, m.GetId(), uuid, 2)

	endMatch(t, caller, m.GetId())
	unloadedAt := regexp.MustCompile(`unloaded world=` + regexp.QuoteMeta(arena) +
		` loaded=(\S+) owner=(\S+) worldNames=\[(.*)\]`)
	var unloaded []string
	eventually(t, tornDownWithin, username+" on a "+matchesLobbyGroup+" server and "+arena+" unloaded and its folder gone",
		func() (bool, string) {
			stillConnected(t, again)
			var on string
			if p := rosterEntry(networkPicture(t, caller), username); p != nil {
				on = p.GetServer()
			}
			connected := lastServerConnection(testNamespace, gateway, username)
			folders := listDirs(t, host, matchWorldsDir)[0]
			log, err := serverLog(t, host)
			if err == nil {
				unloaded = unloadedAt.FindStringSubmatch(log)
			}
			if on != "" && on != host && groupOfServer(t, on) == matchesLobbyGroup && connected == on &&
				unloaded != nil && !slices.Contains(folders, arena) {
				return true, ""
			}
			return false, fmt.Sprintf("roster: on %q; the proxy last connected them to %q; the stand-in saw "+
				"the unload: %t; %s holds %v", on, connected, unloaded != nil, matchWorldsDir, folders)
		})
	if loaded, owner, names := unloaded[1], unloaded[2], unloaded[3]; loaded != "false" || owner != "none" || names != "" {
		t.Fatalf("a tick after %s's unload the stand-in found it loaded=%s, matchOfWorld naming %s and "+
			"worldNames() [%s], want false, none and []", arena, loaded, owner, names)
	}

	log, err := serverLog(t, host)
	if err != nil {
		t.Fatalf("read %s's log: %v", host, err)
	}
	ended := regexp.MustCompile(`onEnd match=` + regexp.QuoteMeta(m.GetId()) + ` worldNames=\[(.*)\] players=\[(.*)\]`).
		FindStringSubmatch(log)
	if ended == nil || ended[1] != arena || ended[2] != uuid {
		t.Fatalf("the stand-in's onEnd line for %s is %q, want worldNames [%s] and players [%s]: the "+
			"players and the worlds are still there while onEnd runs", m.GetName(), ended, arena, uuid)
	}
	for _, refusal := range []string{"could not unload world", "has had no answer", "could not delete the folder",
		"could not schedule the deletion"} {
		if lines := linesContaining(strings.Join(linesContaining(log, arena), "\n"), refusal); len(lines) > 0 {
			t.Fatalf("%s's log says the teardown of %s failed: %s", host, m.GetName(), strings.Join(lines, " | "))
		}
	}
	left := fmt.Sprintf("onLeave match=%s player=%s", m.GetId(), uuid)
	if n := strings.Count(log, left); n != 1 {
		t.Fatalf("the stand-in logged onLeave for %s in %s %d times, want once, for the first quit: "+
			"no onLeave comes for a player still in a match that ends", username, m.GetName(), n)
	}
}

// seatByGame connects the player by game, which must seat them in m, and waits
// for the stand-in to have moved them into m's arena for the arrivals-th time.
func seatByGame(t *testing.T, caller *corev1.Pod, m *agentpb.MatchState, gateway, username, uuid string, arrivals int) {
	t.Helper()
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Game{Game: matchesGame},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != m.GetId() || got.GetTarget() != m.GetServer() {
		t.Fatalf("connect(%s, game %s) was answered %v, want ordered into %s (%s) on %s",
			username, matchesGame, resp, m.GetName(), m.GetId(), m.GetServer())
	}
	inTheArena(t, caller, m, gateway, username, uuid, arrivals)
}

// inTheArena waits for the player to be seated in m, connected to its server,
// and moved into its arena by the stand-in for the arrivals-th time.
func inTheArena(t *testing.T, caller *corev1.Pod, m *agentpb.MatchState, gateway, username, uuid string, arrivals int) {
	t.Helper()
	moved := fmt.Sprintf("teleported player=%s to=%s_%s ok=true", uuid, m.GetId(), standInArena)
	eventually(t, seatedWithin, username+" seated in "+m.GetName()+" and in its arena", func() (bool, string) {
		picture := networkPicture(t, caller)
		var on string
		if p := rosterEntry(picture, username); p != nil {
			on = p.GetServer()
		}
		var seats []string
		if listed := matchByID(picture, m.GetId()); listed != nil {
			seats = listed.GetPlayers()
		}
		connected := lastServerConnection(testNamespace, gateway, username)
		log, err := serverLog(t, m.GetServer())
		teleports := 0
		if err == nil {
			teleports = strings.Count(log, moved)
		}
		if on == m.GetServer() && slices.Contains(seats, uuid) && connected == m.GetServer() && teleports >= arrivals {
			return true, ""
		}
		return false, fmt.Sprintf("roster: on %q; seats of %s: %v; the proxy last connected them to %q; "+
			"moved into the arena %d time(s), want %d", on, m.GetName(), seats, connected, teleports, arrivals)
	})
}

// landedAtTheSpawn checks where the stand-in found the player at its
// login-th onJoin of them: at the holding world's spawn.
func landedAtTheSpawn(t *testing.T, server, matchID, uuid string, login int) {
	t.Helper()
	at := regexp.MustCompile(`landed match=` + regexp.QuoteMeta(matchID) + ` player=` + regexp.QuoteMeta(uuid) +
		` world=(\S+) block=(-?\d+),(-?\d+),(-?\d+) holding=(\S+) spawn=(-?\d+),(-?\d+),(-?\d+)`)
	log, err := serverLog(t, server)
	if err != nil {
		t.Fatalf("read %s's log: %v", server, err)
	}
	lines := at.FindAllStringSubmatch(log, -1)
	if len(lines) < login {
		t.Fatalf("the stand-in logged where it found %s %d time(s), want at least %d", uuid, len(lines), login)
	}
	l := lines[login-1]
	if l[1] != l[5] || l[2] != l[6] || l[4] != l[8] {
		t.Fatalf("login %d of %s landed in %s at %s,%s,%s, want the holding world %s at its spawn %s,%s,%s: "+
			"every login on a match host lands there, whatever position the server saved",
			login, uuid, l[1], l[2], l[3], l[4], l[5], l[6], l[7], l[8])
	}
}

// standInLine waits for a line of the stand-in's matching want and returns its
// submatches.
func standInLine(t *testing.T, server string, want *regexp.Regexp) []string {
	t.Helper()
	var found []string
	eventually(t, 30*time.Second, "the stand-in's line "+want.String()+" on "+server, func() (bool, string) {
		log, err := serverLog(t, server)
		if err != nil {
			return false, err.Error()
		}
		found = want.FindStringSubmatch(log)
		return found != nil, "not logged"
	})
	return found
}

func stillConnected(t *testing.T, j *heldJoin) {
	t.Helper()
	select {
	case err := <-j.done:
		j.done <- err
		t.Fatalf("spawnery-join as %s was disconnected (%v), want it moved on by the proxy:\n%s",
			j.username, err, j.out.String())
	default:
	}
}

// listDirs lists each of dirs in the server's game container, in one exec.
func listDirs(t *testing.T, server string, dirs ...string) [][]string {
	t.Helper()
	var srv spawneryv1alpha1.Server
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: server}, &srv); err != nil {
		t.Fatalf("get server %s: %v", server, err)
	}
	if srv.Status.PodName == "" {
		t.Fatalf("server %s names no pod", server)
	}
	const sep = "--spawnery-e2e--"
	script := `for d in "$@"; do ls -1 "$d" || exit 1; echo ` + sep + `; done`
	args := append([]string{"-n", testNamespace, "exec", srv.Status.PodName, "-c", podspec.ContainerName,
		"--", "sh", "-c", script, "sh"}, dirs...)
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("list %v in %s: %v\n%s", dirs, srv.Status.PodName, err, out)
	}
	parts := strings.Split(string(out), sep)
	if len(parts) != len(dirs)+1 {
		t.Fatalf("listing %v in %s gave %d parts, want %d:\n%s", dirs, srv.Status.PodName, len(parts)-1, len(dirs), out)
	}
	listed := make([][]string, len(dirs))
	for i := range dirs {
		listed[i] = strings.Fields(parts[i])
	}
	return listed
}

// connectionCounts counts, per gateway pod, the backends it has connected
// username to so far.
func connectionCounts(t *testing.T, username string) map[string]int {
	t.Helper()
	pods, err := gatewayPods()
	if err != nil {
		t.Fatalf("list the pods of %s: %v", matchesGatewayGroup, err)
	}
	counts := map[string]int{}
	for _, p := range pods {
		counts[p.Name] = len(serverConnections(testNamespace, p.Name, username))
	}
	return counts
}

// onALobbyServer waits for the held join's first connection after before to
// a backend, which must be a lobby server, and for the roster to show it
// there. It returns the gateway pod and the player's UUID.
func onALobbyServer(t *testing.T, caller *corev1.Pod, j *heldJoin, before map[string]int) (string, string) {
	t.Helper()
	var gateway, uuid string
	eventually(t, 30*time.Second, j.username+" on a "+matchesLobbyGroup+" server", func() (bool, string) {
		stillConnected(t, j)
		pods, err := gatewayPods()
		if err != nil {
			return false, err.Error()
		}
		for _, p := range pods {
			servers := serverConnections(testNamespace, p.Name, j.username)
			if len(servers) <= before[p.Name] {
				continue
			}
			landed := servers[before[p.Name]]
			if group := groupOfServer(t, landed); group != matchesLobbyGroup {
				t.Fatalf("%s's login landed on %s of group %s, want group %s",
					j.username, landed, group, matchesLobbyGroup)
			}
			entry := rosterEntry(networkPicture(t, caller), j.username)
			if entry == nil || entry.GetServer() != landed {
				return false, "connected to " + landed + ", not in the roster there yet"
			}
			gateway, uuid = p.Name, entry.GetUuid()
			return true, ""
		}
		return false, "no new connection on any gateway pod"
	})
	return gateway, uuid
}

// TestMatchesSwitchInProcess seats a client in one match and connects it to
// another match on the same server: the agent switches it inside the process,
// the other plugins hear its quit and join replayed, and the client keeps the
// connection it logged in with.
func TestMatchesSwitchInProcess(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}
	joinPath, err := exec.LookPath("spawnery-join")
	if err != nil {
		t.Fatalf("spawnery-join not on PATH (%v); the dev shell carries it, run this through nix develop", err)
	}

	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)
	waitForTheWayIn(t)
	endEveryMatch(t, caller)

	a, b := twoMatchesOnOneServer(t, caller)
	host := a.GetServer()

	const username = "switcher"
	before := connectionCounts(t, username)
	player := startHeldJoin(t, joinPath, username, 5*time.Minute)
	defer player.stop()
	gateway, uuid := onALobbyServer(t, caller, player, before)

	seatedFrom := len(serverLogOrFail(t, host))
	resp := askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Match{Match: a.GetId()},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != a.GetId() || got.GetTarget() != host {
		t.Fatalf("connect(%s, match %s) was answered %v, want ordered into %s on %s",
			username, a.GetId(), resp, a.GetName(), host)
	}
	inTheArena(t, caller, a, gateway, username, uuid, 1)
	connections := serverConnections(testNamespace, gateway, username)

	intoA := fmt.Sprintf("teleported player=%s to=%s_%s ok=true", uuid, a.GetId(), standInArena)
	log := serverLogOrFail(t, host)
	switchFrom := strings.LastIndex(log, intoA)
	if switchFrom < 0 {
		t.Fatalf("%s's log lost the line %q it showed a moment ago", host, intoA)
	}
	switchFrom += len(intoA)

	resp = askToConnect(t, caller, &agentpb.ConnectRequest{
		PlayerUuid: uuid,
		Target:     &agentpb.ConnectRequest_Match{Match: b.GetId()},
	})
	if got := resp.GetConnect(); !got.GetOrdered() || got.GetMatch() != b.GetId() || got.GetTarget() != host {
		t.Fatalf("connect(%s, match %s), with %s on %s in %s, was answered %v, want a move to %s ordered for %s, "+
			"which the proxy leaves undone", username, b.GetId(), username, host, a.GetName(), resp, host, b.GetName())
	}

	want := []string{
		fmt.Sprintf("heard quit player=%s match=%s", uuid, a.GetId()),
		fmt.Sprintf("onLeave match=%s player=%s", a.GetId(), uuid),
		fmt.Sprintf("heard join player=%s match=%s", uuid, b.GetId()),
		fmt.Sprintf("onJoin match=%s player=%s", b.GetId(), uuid),
		fmt.Sprintf("teleported player=%s to=%s_%s ok=true", uuid, b.GetId(), standInArena),
	}
	eventually(t, seatedWithin, "the switch of "+username+" from "+a.GetName()+" to "+b.GetName()+
		" in "+host+"'s log", func() (bool, string) {
		stillConnected(t, player)
		log, err := serverLog(t, host)
		if err != nil {
			return false, err.Error()
		}
		if len(log) < switchFrom {
			t.Fatalf("%s's log is shorter than when %s was moved into %s's arena: its container restarted",
				host, username, a.GetName())
		}
		if missing := firstMissingInOrder(log[switchFrom:], want); missing != "" {
			since := log[switchFrom:]
			var about []string
			for _, line := range strings.Split(since, "\n") {
				if strings.Contains(line, uuid) || strings.Contains(line, username) {
					about = append(about, line)
				}
			}
			return false, fmt.Sprintf("after the connect to %s, %s's log lacks %q (in this order: %s); its lines "+
				"since then naming %s or %s:\n%s", b.GetName(), host, missing, strings.Join(want, " | "),
				username, uuid, strings.Join(about, "\n"))
		}
		return true, ""
	})
	landedAtTheSpawn(t, host, b.GetId(), uuid, 1)

	log = serverLogOrFail(t, host)
	if len(log) < seatedFrom {
		t.Fatalf("%s's log is shorter than before %s was seated in %s: its container restarted",
			host, username, a.GetName())
	}
	logins := regexp.MustCompile(regexp.QuoteMeta(username)+`\[[^\]]*\] logged in with entity id`).
		FindAllString(log[seatedFrom:], -1)
	if len(logins) != 1 {
		t.Fatalf("%s logged %d login(s) of %s since the seat in %s, want 1: a switch between two matches "+
			"of one server keeps the player on it: %v", host, len(logins), username, a.GetName(), logins)
	}
	if now := serverConnections(testNamespace, gateway, username); !slices.Equal(now, connections) {
		t.Fatalf("%s connected %s to %v by the end of the switch, against %v once seated in %s: a switch "+
			"needs no new connection", gateway, username, now, connections, a.GetName())
	}
	eventually(t, seatedWithin, "the picture to seat "+username+" in "+b.GetName()+" and not in "+a.GetName(),
		func() (bool, string) {
			stillConnected(t, player)
			picture := networkPicture(t, caller)
			inA, inB := matchByID(picture, a.GetId()), matchByID(picture, b.GetId())
			if inA == nil || inB == nil {
				t.Fatalf("after the switch the picture lists %s as %v and %s as %v, want both listed",
					a.GetName(), inA, b.GetName(), inB)
			}
			if !slices.Contains(inA.GetPlayers(), uuid) && slices.Contains(inB.GetPlayers(), uuid) {
				return true, ""
			}
			return false, fmt.Sprintf("seats of %s: %v; seats of %s: %v", a.GetName(), inA.GetPlayers(),
				b.GetName(), inB.GetPlayers())
		})
}

// twoMatchesOnOneServer starts matches until two share a server and returns
// those two; every match it starts is ended when the test is.
func twoMatchesOnOneServer(t *testing.T, caller *corev1.Pod) (*agentpb.MatchState, *agentpb.MatchState) {
	t.Helper()
	byServer := map[string][]*agentpb.MatchState{}
	var placed []string
	for range 3 {
		m := startMatch(t, caller)
		t.Cleanup(func() { endMatchIfLive(t, caller, m.GetId()) })
		waitOpen(t, caller, m)
		placed = append(placed, m.GetName()+" on "+m.GetServer())
		byServer[m.GetServer()] = append(byServer[m.GetServer()], m)
		if on := byServer[m.GetServer()]; len(on) == 2 {
			return on[0], on[1]
		}
	}
	t.Fatalf("three starts of %s on two servers with a perServer of 2 placed %s, no two on one server",
		matchesGame, strings.Join(placed, ", "))
	return nil, nil
}

func firstMissingInOrder(log string, want []string) string {
	for _, line := range want {
		i := strings.Index(log, line)
		if i < 0 {
			return line
		}
		log = log[i+len(line):]
	}
	return ""
}

func serverLogOrFail(t *testing.T, server string) string {
	t.Helper()
	log, err := serverLog(t, server)
	if err != nil {
		t.Fatalf("read %s's log: %v", server, err)
	}
	return log
}

const (
	// The orphan sweep, once a minute, takes a pod's matches only after its 60 s termination grace.
	matchLostWithin   = 3 * time.Minute
	matchStatusWithin = time.Minute
	consoleWithin     = 30 * time.Second
)

// TestMatchesCommandsStatusAndEvents starts, lists and ends a match from the
// console of a real proxy and follows it into the group's status and into
// Kubernetes events, then loses a match with its server's pod.
func TestMatchesCommandsStatusAndEvents(t *testing.T) {
	if os.Getenv(matchesGate) != "1" {
		t.Skipf("set %s=1 to run the matches path; hack/e2e-matches.sh does, "+
			"hack/e2e.sh does not -- its images never resolve and this needs a real one",
			matchesGate)
	}

	applyMatches(t)
	caller := aProxyPodOf(t, testNamespace, matchesProxyGroup)
	twoReadyServers(t)
	waitForTheWayIn(t)
	endEveryMatch(t, caller)
	t.Cleanup(func() {
		endEveryMatch(t, caller)
		matchGroupSettled(t)
	})
	free := matchGroupSettled(t)
	eventually(t, matchStatusWithin, matchesGroup+"'s GamesHosted condition to be True", func() (bool, string) {
		var g spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
			return false, err.Error()
		}
		c := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionGamesHosted)
		if c == nil {
			return false, "no GamesHosted condition"
		}
		return c.Status == metav1.ConditionTrue, fmt.Sprintf("%s %s: %s", c.Status, c.Reason, c.Message)
	})
	gateway := readyGatewayPod(t)

	since := time.Now()
	m, from := consoleStart(t, caller, gateway)
	if m.GetGame() != matchesGame || !strings.HasPrefix(m.GetName(), matchesGame+"-") || m.GetServer() == "" {
		t.Fatalf("cloud match start %s put %v in the picture, want a match of %s named %s-<number> on a server",
			matchesGame, m, matchesGame, matchesGame)
	}
	waitOpen(t, caller, m)
	gatewaySaid(t, gateway, from, "the answer to cloud match start "+matchesGame,
		m.GetName(), "is starting", m.GetServer())

	from = gatewayLogLen(t, gateway)
	// The gateway lists from its own picture, which the operator's push reaches a moment after the caller's fresh session.
	var typed time.Time
	eventually(t, consoleWithin, "cloud match list's line for "+m.GetName()+" in "+gateway+"'s log", func() (bool, string) {
		if time.Since(typed) > 5*time.Second {
			velocityConsoleIn(t, testNamespace, gateway, "cloud match list")
			typed = time.Now()
		}
		since := gatewayLogSince(t, gateway, from)
		for _, line := range strings.Split(since, "\n") {
			if strings.Contains(line, m.GetName()) && strings.Contains(line, m.GetServer()) && strings.Contains(line, "players") {
				return true, ""
			}
		}
		return false, "no line naming the match, its server and its players; the log since the first list:\n" + tailLines(since, 20)
	})

	waitMatchStatus(t, 1, free-1)
	matchEvent(t, since, consoleWithin, "MatchStarted", "StartMatch", m.GetName(),
		fmt.Sprintf("match %s of %s started", m.GetName(), matchesGame), "Server/"+m.GetServer())

	since = time.Now()
	from = gatewayLogLen(t, gateway)
	velocityConsoleIn(t, testNamespace, gateway, "cloud match end "+m.GetName())
	eventually(t, consoleWithin, m.GetName()+" to leave the picture after cloud match end", func() (bool, string) {
		if listed := matchByID(networkPicture(t, caller), m.GetId()); listed != nil {
			return false, fmt.Sprintf("still listed as %v on %s; the gateway's log since the command:\n%s",
				listed.GetState(), listed.GetServer(), tailLines(gatewayLogSince(t, gateway, from), 20))
		}
		return true, ""
	})
	gatewaySaid(t, gateway, from, "the answer to cloud match end "+m.GetName(), m.GetName(), "has ended")
	matchEvent(t, since, consoleWithin, "MatchEnded", "EndMatchRequested", m.GetName(),
		fmt.Sprintf("match %s of %s ended: ended by request", m.GetName(), matchesGame), "Server/"+m.GetServer())
	waitMatchStatus(t, 0, free)

	lost := startMatch(t, caller)
	waitOpen(t, caller, lost)
	since = time.Now()
	deleteServerPod(t, lost.GetServer())
	matchEvent(t, since, matchLostWithin, "MatchEnded", "EndMatchServerLost", lost.GetName(),
		fmt.Sprintf("match %s of %s ended: server lost", lost.GetName(), matchesGame),
		"Server/"+lost.GetServer(), "ServerGroup/"+matchesGroup)
}

// matchGroupSettled waits until duels has no live match and every server it
// keeps is Ready, registered and staying, its status saying so, and returns
// its free match places.
func matchGroupSettled(t *testing.T) int32 {
	t.Helper()
	var free int32
	eventually(t, serverReplacedWithin, matchesGroup+" whole and without a live match", func() (bool, string) {
		var g spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
			return false, err.Error()
		}
		if g.Spec.Matches == nil {
			t.Fatalf("ServerGroup %s has no matches block", matchesGroup)
		}
		var hosts int32
		staying := true
		var seen []string
		for _, srv := range nonFailedServersInGroup(t, matchesGroup) {
			if srv.Status.Phase == string(phase.Ready) && srv.Status.Registered && !srv.Spec.Retire {
				hosts++
			} else {
				staying = false
			}
			seen = append(seen, fmt.Sprintf("%s %s, registered %t, retire %t", srv.Name, srv.Status.Phase,
				srv.Status.Registered, srv.Spec.Retire))
		}
		detail := fmt.Sprintf("status.matches %s, status.freeMatchPlaces %s, observedGeneration %d of %d; %s",
			pinnedString(g.Status.Matches), pinnedString(g.Status.FreeMatchPlaces), g.Status.ObservedGeneration,
			g.Generation, strings.Join(seen, " | "))
		if !staying || hosts < 2 || g.Status.ObservedGeneration != g.Generation ||
			g.Status.Matches == nil || *g.Status.Matches != 0 ||
			g.Status.FreeMatchPlaces == nil || *g.Status.FreeMatchPlaces != hosts*g.Spec.Matches.PerServer {
			return false, detail
		}
		free = *g.Status.FreeMatchPlaces
		return true, ""
	})
	return free
}

func waitMatchStatus(t *testing.T, matches, free int32) {
	t.Helper()
	eventually(t, matchStatusWithin, fmt.Sprintf("%s's status to show %d live match(es) and %d free match place(s)",
		matchesGroup, matches, free), func() (bool, string) {
		var g spawneryv1alpha1.ServerGroup
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: matchesGroup}, &g); err != nil {
			return false, err.Error()
		}
		if g.Status.Matches != nil && *g.Status.Matches == matches &&
			g.Status.FreeMatchPlaces != nil && *g.Status.FreeMatchPlaces == free {
			return true, ""
		}
		return false, fmt.Sprintf("status.matches %s, status.freeMatchPlaces %s",
			pinnedString(g.Status.Matches), pinnedString(g.Status.FreeMatchPlaces))
	})
}

// consoleStart types cloud match start into the gateway's console, again after
// a refusal as startMatch asks again, and returns the match the picture then
// lists and where in the gateway's log the taken command's answer begins.
func consoleStart(t *testing.T, caller *corev1.Pod, gateway string) (*agentpb.MatchState, int) {
	t.Helper()
	line := "cloud match start " + matchesGame
	from := gatewayLogLen(t, gateway)
	velocityConsoleIn(t, testNamespace, gateway, line)
	typed := time.Now()
	var started *agentpb.MatchState
	eventually(t, 2*time.Minute, "the console's "+line+" to put a match in the picture", func() (bool, string) {
		switch listed := networkPicture(t, caller).GetMatches(); len(listed) {
		case 0:
		case 1:
			started = listed[0]
			return true, ""
		default:
			t.Fatalf("one %s put %d matches in the picture: %v", line, len(listed), listed)
		}
		since := gatewayLogSince(t, gateway, from)
		refused := linesContaining(since, "could not start a match of")
		if len(refused) == 0 {
			return false, "no match listed; the gateway's log since the command:\n" + tailLines(since, 20)
		}
		if time.Since(typed) >= 5*time.Second {
			from = gatewayLogLen(t, gateway)
			velocityConsoleIn(t, testNamespace, gateway, line)
			typed = time.Now()
		}
		return false, "refused: " + refused[len(refused)-1]
	})
	return started, from
}

func readyGatewayPod(t *testing.T) string {
	t.Helper()
	pods, err := gatewayPods()
	if err != nil {
		t.Fatalf("list the pods of %s: %v", matchesGatewayGroup, err)
	}
	for i := range pods {
		if podReady(&pods[i]) && pods[i].DeletionTimestamp.IsZero() {
			return pods[i].Name
		}
	}
	t.Fatalf("no Ready pod of proxy group %s among %d", matchesGatewayGroup, len(pods))
	return ""
}

func gatewayLogLen(t *testing.T, gateway string) int {
	t.Helper()
	return len(gatewayLogSince(t, gateway, 0))
}

func gatewayLogSince(t *testing.T, gateway string, from int) string {
	t.Helper()
	log, err := readPodLog(testNamespace, gateway, &corev1.PodLogOptions{Container: podspec.ProxyContainerName})
	if err != nil {
		t.Fatalf("read %s's log: %v", gateway, err)
	}
	if len(log) < from {
		t.Fatalf("%s's log is shorter than when this test typed into its console: its container restarted", gateway)
	}
	return log[from:]
}

// gatewaySaid waits for a line of the gateway's log after from that names
// every one of parts.
func gatewaySaid(t *testing.T, gateway string, from int, what string, parts ...string) {
	t.Helper()
	eventually(t, consoleWithin, what+" in "+gateway+"'s log", func() (bool, string) {
		since := gatewayLogSince(t, gateway, from)
		for _, line := range strings.Split(since, "\n") {
			if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) }) {
				return true, ""
			}
		}
		return false, fmt.Sprintf("no line naming all of %q; the log since the command:\n%s",
			parts, tailLines(since, 20))
	})
}

// matchEvent waits for an event of reason and action on one of subjects
// ("Kind/name") that records this match: one created at or after since with
// exactly note, or a series observed again at or after since. client-go folds
// events that differ only in their note into a series that keeps the first
// one, so a series's note names an earlier match and is not compared. A
// fresh event of reason for the same match with another note or action fails
// the test at once.
func matchEvent(t *testing.T, since time.Time, within time.Duration, reason, action, name, note string,
	subjects ...string) {
	t.Helper()
	sameMatch := "match " + name + " of "
	eventually(t, within, fmt.Sprintf("a %s event %s %q", reason, action, note), func() (bool, string) {
		list, err := clientset.CoreV1().Events(testNamespace).List(ctx, metav1.ListOptions{
			FieldSelector: "reason=" + reason,
		})
		if err != nil {
			return false, err.Error()
		}
		found := false
		var seen []string
		for _, e := range list.Items {
			subject := e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name
			fresh := !eventCreated(e).Before(since)
			seen = append(seen, describeEvent(e))
			switch {
			case fresh && e.Message == note && !slices.Contains(subjects, subject):
				t.Fatalf("the %s event %q was recorded on %s, want one of %v", reason, note, subject, subjects)
			case fresh && e.Message == note && e.Action != action:
				t.Fatalf("the %s event %q has action %s, want %s", reason, note, e.Action, action)
			case fresh && strings.HasPrefix(e.Message, sameMatch) && e.Message != note:
				t.Fatalf("a %s event on %s reads %q, want %q", reason, subject, e.Message, note)
			}
			observedAgain := e.Series != nil && !e.Series.LastObservedTime.Time.Before(since)
			if e.Action == action && slices.Contains(subjects, subject) && (fresh && e.Message == note || observedAgain) {
				found = true
			}
		}
		if found {
			return true, ""
		}
		return false, fmt.Sprintf("none since %s among the %d %s events:\n%s", since.Format(time.RFC3339Nano),
			len(seen), reason, strings.Join(seen, "\n"))
	})
}

func describeEvent(e corev1.Event) string {
	series := "no series"
	if e.Series != nil {
		series = fmt.Sprintf("series of %d, last observed %s", e.Series.Count,
			e.Series.LastObservedTime.Format(time.RFC3339Nano))
	}
	return fmt.Sprintf("%s/%s %s, created %s, %s: %q", e.InvolvedObject.Kind, e.InvolvedObject.Name, e.Action,
		eventCreated(e).Format(time.RFC3339Nano), series, e.Message)
}

// eventCreated is when an event was first recorded: the events.k8s.io API
// sets eventTime, the core one firstTimestamp.
func eventCreated(e corev1.Event) time.Time {
	if !e.EventTime.IsZero() {
		return e.EventTime.Time
	}
	return e.FirstTimestamp.Time
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
