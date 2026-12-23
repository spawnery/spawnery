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
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spawnery/spawnery/internal/agentpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func TestMaterialiseWritesACaBundleAndTokenTheAgentCanRead(t *testing.T) {
	dir := t.TempDir()

	material, err := materialise(dir, []string{"stubop"})
	if err != nil {
		t.Fatalf("materialise: %v", err)
	}

	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatalf("ca.crt: %v", err)
	}
	if !strings.HasPrefix(string(ca), "-----BEGIN CERTIFICATE-----") {
		t.Errorf("ca.crt is not PEM: %q", ca[:min(40, len(ca))])
	}

	token, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if len(token) == 0 {
		t.Error("the token file is empty")
	}

	if got := material.Certificate.Leaf.DNSNames; len(got) != 1 || got[0] != "stubop" {
		t.Errorf("SANs = %v, want [stubop]", got)
	}
}

// TestMaterialiseRotatedSignsWithTheSecondCAOfTheBundle checks the fixture
// hack/agent-test.sh phase 6 relies on; whether a JVM accepts it is that
// phase's job.
func TestMaterialiseRotatedSignsWithTheSecondCAOfTheBundle(t *testing.T) {
	dir := t.TempDir()

	material, err := materialiseRotated(dir, []string{"stubop"})
	if err != nil {
		t.Fatalf("materialiseRotated: %v", err)
	}

	bundle, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatalf("ca.crt: %v", err)
	}
	var cas []*x509.Certificate
	rest := bundle
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatalf("ca.crt holds a block that does not parse: %v", err)
		}
		cas = append(cas, cert)
	}
	if len(cas) != 2 {
		t.Fatalf("ca.crt holds %d certificates, want 2", len(cas))
	}

	if material.Certificate.Leaf == nil {
		t.Fatal("the serving certificate has no parsed Leaf to check the chain against")
	}

	second := x509.NewCertPool()
	second.AddCert(cas[1])
	if _, err := material.Certificate.Leaf.Verify(x509.VerifyOptions{
		Roots:     second,
		DNSName:   "stubop",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Errorf("the serving certificate does not chain to ca.crt's second entry: %v", err)
	}

	first := x509.NewCertPool()
	first.AddCert(cas[0])
	if _, err := material.Certificate.Leaf.Verify(x509.VerifyOptions{
		Roots:     first,
		DNSName:   "stubop",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err == nil {
		t.Error("the serving certificate also chains to ca.crt's first entry, so mounting only it would not fail")
	}
}

func TestEventsAreOneJSONObjectPerLine(t *testing.T) {
	var out strings.Builder
	recorder := newRecorder(&out)

	recorder.record("hello", map[string]any{"version": "26.2-0.2.0", "ready": true})

	var event struct {
		Kind    string `json:"kind"`
		Version string `json:"version"`
		Ready   bool   `json:"ready"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &event); err != nil {
		t.Fatalf("not a JSON line: %v (%q)", err, out.String())
	}
	if event.Kind != "hello" || event.Version != "26.2-0.2.0" || !event.Ready {
		t.Errorf("event = %+v", event)
	}
}

// TestSeqIsUniqueUnderConcurrentRecorders: every ordering assertion in
// hack/agent-test.sh compares seq values across concurrent streams.
func TestSeqIsUniqueUnderConcurrentRecorders(t *testing.T) {
	var out lockedBuffer
	recorder := newRecorder(&out)

	const writers, each = 8, 50
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				recorder.record("player_count", map[string]any{"writer": w})
			}
		}(w)
	}
	wg.Wait()

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != writers*each {
		t.Fatalf("lines = %d, want %d: a concurrent write was lost or interleaved", len(lines), writers*each)
	}
	seen := make(map[int]bool, len(lines))
	for _, line := range lines {
		var event struct {
			Seq int `json:"seq"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("not a JSON line: %v (%q)", err, line)
		}
		if seen[event.Seq] {
			t.Fatalf("seq %d appears twice", event.Seq)
		}
		seen[event.Seq] = true
	}
	// Dense as well as unique.
	for i := 0; i < writers*each; i++ {
		if !seen[i] {
			t.Errorf("seq %d is missing from a run of %d events", i, writers*each)
		}
	}
}

// lockedBuffer keeps the test itself from being the race.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakeStream is a grpc.BidiStreamingServer whose Recv the test drives.
type fakeStream struct {
	grpc.ServerStream
	recv chan error
	sent int
}

func (f *fakeStream) Recv() (*agentpb.ServerMessage, error) {
	if err := <-f.recv; err != nil {
		return nil, err
	}
	return &agentpb.ServerMessage{}, nil
}

func (f *fakeStream) Send(*agentpb.OperatorToServer) error {
	f.sent++
	return nil
}

func (f *fakeStream) Context() context.Context { return context.Background() }

// TestTheStubNeverClosesAStreamOfItsOwnAccord: hack/agent-test.sh reads every
// stream_closed in the trace as the agent's doing.
func TestTheStubNeverClosesAStreamOfItsOwnAccord(t *testing.T) {
	var out lockedBuffer
	served := &stub{events: newRecorder(&out), reportInterval: 1, renewAfter: 5, hardDeadline: 20}
	stream := &fakeStream{recv: make(chan error)}

	done := make(chan error, 1)
	go func() {
		done <- serveSession[agentpb.ServerMessage, agentpb.OperatorToServer](
			served, stream, nil, nil,
			func(of func(map[string]any) map[string]any, _ *agentpb.ServerMessage) *agentpb.OperatorToServer {
				served.events.record("observed", of(map[string]any{}))
				return nil
			})
	}()

	for i := 0; i < 3; i++ {
		stream.recv <- nil
	}
	select {
	case err := <-done:
		t.Fatalf("the stub ended the stream on its own after %d messages: %v", 3, err)
	case <-time.After(200 * time.Millisecond):
	}
	if strings.Contains(out.String(), "stream_closed") {
		t.Fatalf("a stream_closed was recorded while the stream was open:\n%s", out.String())
	}

	stream.recv <- io.EOF
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveSession returned %v, want nil: the agent closing a renewed stream is the expected outcome", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveSession did not return after the agent closed the stream")
	}
	if !strings.Contains(out.String(), "stream_closed") {
		t.Errorf("no stream_closed was recorded after the agent closed:\n%s", out.String())
	}
}

func TestTheMutingAndSupersedingGatesAreOffByDefault(t *testing.T) {
	// -1 is the flag's default.
	served := &stub{muteAfter: -1}
	for _, index := range []int64{0, 1, 7, 1 << 20} {
		if served.muted(index) {
			t.Errorf("muted(%d) = true with muteAfter -1", index)
		}
	}
	if served.supersede {
		t.Error("supersede is set on a zero-valued stub")
	}
	served = &stub{muteAfter: 2}
	if served.muted(1) || !served.muted(2) || !served.muted(3) {
		t.Error("muteAfter 2 does not mute from the third stream onward")
	}
}

const voicePlayer = "0f8fad5b-d9cb-469f-a165-70867728950e"

// serving runs the stub in-process on loopback and returns the address it
// serves AgentService on; it is stopped when the test ends.
func serving(t *testing.T, args ...string) (dir, addr string) {
	t.Helper()
	dir, addr, _ = servingWithEvents(t, args...)
	return dir, addr
}

// servingWithEvents is serving plus the event trace the stub writes.
func servingWithEvents(t *testing.T, args ...string) (dir, addr string, events *lockedBuffer) {
	t.Helper()
	dir = t.TempDir()
	stop := make(chan os.Signal, 1)
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	var code int
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		code = run(append([]string{"--dir", dir, "--listen", "127.0.0.1:0"}, args...), stdout, stderr, stop)
	}()
	t.Cleanup(func() {
		stop <- syscall.SIGTERM
		<-exited
	})

	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-exited:
			t.Fatalf("the stub exited with %d before serving: %s", code, stderr.String())
		default:
		}
		if _, rest, ok := strings.Cut(stderr.String(), "serving AgentService on "); ok {
			addr, _, _ = strings.Cut(rest, " ")
			return dir, addr, stdout
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stub never started serving: %s", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// proxyStream opens a ProxySession against a stub started by serving, over the
// TLS the agent uses, and returns what the stub sends until want reports done.
func proxyStream(t *testing.T, dir, addr string, want func(*agentpb.OperatorToProxy) bool) []*agentpb.OperatorToProxy {
	t.Helper()
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatalf("ca.crt: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("ca.crt holds no certificate")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs:    pool,
		ServerName: "stubop",
		MinVersion: tls.VersionTLS13,
	})))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	stream, err := agentpb.NewAgentServiceClient(conn).ProxySession(ctx)
	if err != nil {
		t.Fatalf("ProxySession: %v", err)
	}
	var got []*agentpb.OperatorToProxy
	for {
		message, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv after %d messages: %v", len(got), err)
		}
		got = append(got, message)
		if want(message) {
			return got
		}
	}
}

// serverStream opens a ServerSession against a stub started by serving.
func serverStream(t *testing.T, dir, addr string) grpc.BidiStreamingClient[agentpb.ServerMessage, agentpb.OperatorToServer] {
	t.Helper()
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatalf("ca.crt: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("ca.crt holds no certificate")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs:    pool,
		ServerName: "stubop",
		MinVersion: tls.VersionTLS13,
	})))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	stream, err := agentpb.NewAgentServiceClient(conn).ServerSession(ctx)
	if err != nil {
		t.Fatalf("ServerSession: %v", err)
	}
	return stream
}

// receiveServer forwards what the stub sends on stream until it ends.
func receiveServer(stream grpc.BidiStreamingClient[agentpb.ServerMessage, agentpb.OperatorToServer]) <-chan *agentpb.OperatorToServer {
	received := make(chan *agentpb.OperatorToServer, 16)
	go func() {
		defer close(received)
		for {
			message, err := stream.Recv()
			if err != nil {
				return
			}
			received <- message
		}
	}()
	return received
}

func TestExecuteSendsCommandsInOrderAfterReady(t *testing.T) {
	dir, addr, events := servingWithEvents(t, "--execute", "a", "--execute", "b")
	stream := serverStream(t, dir, addr)
	received := receiveServer(stream)

	// ReportInterval, SessionDeadline and NetworkState open the stream.
	for i := 0; i < 3; i++ {
		select {
		case m := <-received:
			if m.GetExecuteCommand() != nil {
				t.Fatalf("a command arrived before Ready: %v", m)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("opening message %d never arrived", i)
		}
	}
	select {
	case m := <-received:
		t.Fatalf("the stub sent %v before Ready", m)
	case <-time.After(200 * time.Millisecond):
	}

	next := func(want *agentpb.ExecuteCommand) {
		t.Helper()
		select {
		case m := <-received:
			got := m.GetExecuteCommand()
			if got.GetId() != want.GetId() || got.GetCommand() != want.GetCommand() {
				t.Fatalf("received %v, want %v", m, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%v never arrived", want)
		}
	}

	if err := stream.Send(&agentpb.ServerMessage{Message: &agentpb.ServerMessage_Ready{Ready: &agentpb.Ready{}}}); err != nil {
		t.Fatalf("send Ready: %v", err)
	}
	next(&agentpb.ExecuteCommand{Id: 1, Command: "a"})

	select {
	case m := <-received:
		t.Fatalf("the stub sent %v before the first outcome", m)
	case <-time.After(200 * time.Millisecond):
	}

	if err := stream.Send(&agentpb.ServerMessage{Message: &agentpb.ServerMessage_ExecuteOutcome{
		ExecuteOutcome: &agentpb.ExecuteOutcome{Id: 1, Ok: true},
	}}); err != nil {
		t.Fatalf("send ExecuteOutcome: %v", err)
	}
	next(&agentpb.ExecuteCommand{Id: 2, Command: "b"})

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(events.String(), `"kind":"execute_outcome"`) {
		if time.Now().After(deadline) {
			t.Fatalf("no execute_outcome event:\n%s", events.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{`"id":1`, `"ok":true`} {
		if !strings.Contains(events.String(), want) {
			t.Errorf("the events lack %s:\n%s", want, events.String())
		}
	}
}

func TestPlayerCountRecordsTicks(t *testing.T) {
	var out lockedBuffer
	served := &stub{events: newRecorder(&out)}
	served.observeServer(func(f map[string]any) map[string]any { return f }, &agentpb.ServerMessage{
		Message: &agentpb.ServerMessage_PlayerCount{PlayerCount: &agentpb.PlayerCount{Tps: 19.5, Mspt: 12.25}},
	})
	for _, want := range []string{`"tps":19.5`, `"mspt":12.25`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the player_count event lacks %s:\n%s", want, out.String())
		}
	}
}

func TestWatchWorldAsksEveryStreamOfAnAgentThatCan(t *testing.T) {
	var out lockedBuffer
	served := &stub{events: newRecorder(&out), watchWorld: true}
	hello := func(worldView bool) *agentpb.WatchWorld {
		return served.observeServer(func(f map[string]any) map[string]any { return f }, &agentpb.ServerMessage{
			Message: &agentpb.ServerMessage_Hello{Hello: &agentpb.Hello{WorldView: worldView}},
		}).GetWatchWorld()
	}
	if got := hello(false); got != nil {
		t.Errorf("an agent that cannot show its worlds was asked for %v", got)
	}
	first, second := hello(true), hello(true)
	if first.GetWatch() == 0 || first.GetWatch() == second.GetWatch() {
		t.Errorf("watches %d and %d, want two different ones", first.GetWatch(), second.GetWatch())
	}
	served.watchWorld = false
	if got := hello(true); got != nil {
		t.Errorf("without --watch-world the stub sent %v", got)
	}
}

func TestWorldChunksAreRecordedWithTheirHeightsAndDefects(t *testing.T) {
	var out lockedBuffer
	served := &stub{events: newRecorder(&out)}
	heights := make([]byte, 512)
	heights[0], heights[1] = 0xFF, 0xC0
	heights[3] = 70
	good := &agentpb.WorldChunk{
		X: 3, Heights: heights, Top: make([]byte, 256), Side: make([]byte, 256),
		Light: make([]byte, 128), Palette: []byte{1, 2, 3},
	}
	served.observeServer(func(f map[string]any) map[string]any { return f }, &agentpb.ServerMessage{
		Message: &agentpb.ServerMessage_WorldChunks{WorldChunks: &agentpb.WorldChunks{
			Chunks: []*agentpb.WorldChunk{good, {X: 4, Heights: []byte{1}}},
		}},
	})
	for _, want := range []string{`"low":-64`, `"high":70`, `"malformed":"heights has 1 bytes, want 512"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the world_chunks event lacks %s:\n%s", want, out.String())
		}
	}
}

func TestVoiceFlagsAddAVoiceConfigARosterEntryAndAReachableBackend(t *testing.T) {
	dir, addr := serving(t, "--proxy", "--voice-echo", "127.0.0.1:0", "--voice-player", voicePlayer)

	got := proxyStream(t, dir, addr, func(m *agentpb.OperatorToProxy) bool { return m.GetVoiceConfig() != nil })

	var state *agentpb.NetworkState
	var sync *agentpb.FullSync
	syncedAt := -1
	for i, m := range got {
		if m.GetNetworkState() != nil {
			state = m.GetNetworkState()
		}
		if m.GetFullSync() != nil {
			sync, syncedAt = m.GetFullSync(), i
		}
	}
	voice := got[len(got)-1].GetVoiceConfig()

	if syncedAt < 0 {
		t.Fatal("the VoiceConfig arrived without a FullSync before it")
	}
	if len(sync.GetServers()) != 1 || sync.GetServers()[0].GetName() != syncedName ||
		sync.GetServers()[0].GetAddress() != "stubop:25565" {
		t.Errorf("FullSync servers = %v, want %s at stubop:25565", sync.GetServers(), syncedName)
	}

	if state == nil {
		t.Fatal("no NetworkState was sent")
	}
	roster := state.GetPlayers()
	if len(roster) != 1 || roster[0].GetUuid() != voicePlayer || roster[0].GetName() != "voiceprobe" ||
		roster[0].GetServer() != syncedName {
		t.Errorf("roster = %v, want {%s voiceprobe %s}", roster, voicePlayer, syncedName)
	}

	if !voice.GetEnabled() || voice.GetAnnouncePort() != 25565 || voice.GetBackendPort() == 0 {
		t.Fatalf("VoiceConfig = %v, want enabled, announce_port 25565 and the echo's port", voice)
	}

	echo, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(voice.GetBackendPort()))))
	if err != nil {
		t.Fatalf("dial the echo: %v", err)
	}
	defer func() { _ = echo.Close() }()
	_ = echo.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := echo.Write([]byte("frame")); err != nil {
		t.Fatalf("write to the echo: %v", err)
	}
	buf := make([]byte, 64)
	n, err := echo.Read(buf)
	if err != nil {
		t.Fatalf("the echo at backend_port %d did not answer: %v", voice.GetBackendPort(), err)
	}
	if string(buf[:n]) != "echo:frame" {
		t.Errorf("the echo answered %q, want %q", buf[:n], "echo:frame")
	}
}

func TestWithoutVoiceFlagsTheBackendStaysUnroutableAndTheRosterEmpty(t *testing.T) {
	dir, addr := serving(t, "--proxy")

	got := proxyStream(t, dir, addr, func(m *agentpb.OperatorToProxy) bool { return m.GetFullSync() != nil })

	for _, m := range got {
		if len(m.GetNetworkState().GetPlayers()) != 0 {
			t.Errorf("roster = %v, want empty", m.GetNetworkState().GetPlayers())
		}
		if m.GetVoiceConfig() != nil {
			t.Errorf("a VoiceConfig was sent without --voice-echo: %v", m.GetVoiceConfig())
		}
	}
	if servers := got[len(got)-1].GetFullSync().GetServers(); len(servers) != 1 || servers[0].GetAddress() != syncedAddress {
		t.Errorf("FullSync servers = %v, want %s at %s", servers, syncedName, syncedAddress)
	}
}

func TestVoiceFlagsAreRefusedIncomplete(t *testing.T) {
	for name, args := range map[string][]string{
		"echo without a player": {"--proxy", "--voice-echo", "127.0.0.1:0"},
		"player without echo":   {"--proxy", "--voice-player", voicePlayer},
		"without --proxy":       {"--voice-echo", "127.0.0.1:0", "--voice-player", voicePlayer},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr lockedBuffer
			stop := make(chan os.Signal, 1)
			stop <- syscall.SIGTERM
			code := run(append([]string{"--dir", t.TempDir(), "--listen", "127.0.0.1:0"}, args...), &stdout, &stderr, stop)
			if code != 1 || strings.Contains(stderr.String(), "serving AgentService") {
				t.Errorf("exit %d, want 1 before serving: %s", code, stderr.String())
			}
		})
	}
}

func TestAProxysVoiceReportIsRecordedWithItsRelayState(t *testing.T) {
	var out lockedBuffer
	served := &stub{events: newRecorder(&out)}
	served.observeProxy(func(f map[string]any) map[string]any { return f }, &agentpb.ProxyMessage{
		Message: &agentpb.ProxyMessage_VoiceCounters{VoiceCounters: &agentpb.VoiceCounters{
			RelayState: agentpb.VoiceRelayState_VOICE_RELAY_STATE_RUNNING,
		}},
	})
	for _, want := range []string{`"kind":"voice_counters"`, `"relayState":"VOICE_RELAY_STATE_RUNNING"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the voice_counters event lacks %s:\n%s", want, out.String())
		}
	}
}
