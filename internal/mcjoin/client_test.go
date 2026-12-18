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

package mcjoin

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spawnery/spawnery/internal/mcproto"
)

// The packets below are built by hand from the stream codecs of the 26.3
// server jar, independent of the client's decoders.

// playServer logs a client in at protocol 777, takes it through the
// configuration state and hands the connection to a script.
type playServer struct {
	threshold int
	script    func(p *playConn) error
	// newest, when set, stands in for a proxy that also speaks a later
	// version: it is reported to a status request announcing anything but 777.
	newest int32

	mu       sync.Mutex
	errs     []error
	announce int32
}

// playConn is the server's side of one play-state connection.
type playConn struct {
	conn      net.Conn
	threshold int
	// seen holds every packet the client sent that expect skipped over.
	seen []int32
}

func (p *playConn) send(id int32, payload []byte) error {
	return writeFrame(p.conn, p.threshold, id, payload)
}

// expect returns the payload of the next packet with id want, passing over
// the others the client sends on its own (player loaded, chunk batch acks).
func (p *playConn) expect(want int32) ([]byte, error) {
	for {
		id, payload, err := readFrame(p.conn, p.threshold)
		if err != nil {
			return nil, fmt.Errorf("waiting for packet 0x%02x: %w", want, err)
		}
		if id == want {
			return payload, nil
		}
		p.seen = append(p.seen, id)
	}
}

func (s *playServer) record(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs = append(s.errs, err)
}

func (s *playServer) errors() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.errs...)
}

func startPlay(t *testing.T, s *playServer) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				s.record(s.serve(conn))
			}()
		}
	}()
	t.Cleanup(func() {
		for _, err := range s.errors() {
			t.Errorf("server: %v", err)
		}
	})
	return "127.0.0.1", ln.Addr().(*net.TCPAddr).Port
}

func (s *playServer) serve(conn net.Conn) error {
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, payload, err := readPlainPacket(conn)
	if err != nil {
		return err
	}
	fields, err := parseHandshake(payload)
	if err != nil {
		return err
	}
	if fields.nextState == 1 {
		if _, _, err := readPlainPacket(conn); err != nil {
			return err
		}
		reported := int32(777)
		if s.newest != 0 && fields.protocol != 777 {
			reported = s.newest
		}
		s.mu.Lock()
		s.announce = fields.protocol
		s.mu.Unlock()
		doc := fmt.Sprintf(`{"version":{"protocol":%d,"name":"fake"},"players":{"online":0,"max":4}}`, reported)
		return writeFrame(conn, -1, 0x00, mcproto.AppendString(nil, doc))
	}

	_, payload, err = readPlainPacket(conn)
	if err != nil {
		return err
	}
	r := bytes.NewReader(payload)
	name, err := readStringFrom(r)
	if err != nil {
		return err
	}
	var uuid [16]byte
	if _, err := io.ReadFull(r, uuid[:]); err != nil {
		return err
	}
	threshold := -1
	if s.threshold >= 0 {
		if err := writeFrame(conn, -1, 0x03, mcproto.AppendVarInt(nil, int32(s.threshold))); err != nil {
			return err
		}
		threshold = s.threshold
	}
	success := append(uuid[:0:0], uuid[:]...)
	success = mcproto.AppendString(success, name)
	success = mcproto.AppendVarInt(success, 0)
	if err := writeFrame(conn, threshold, 0x02, success); err != nil {
		return err
	}
	p := &playConn{conn: conn, threshold: threshold}
	if _, err := p.expect(0x03); err != nil {
		return err
	}
	if err := p.send(0x01, mcproto.AppendString(nil, "minecraft:brand")); err != nil {
		return err
	}
	if err := configure(p); err != nil {
		return err
	}
	if err := s.script(p); err != nil {
		return err
	}
	// Until the client hangs up.
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = io.Copy(io.Discard, conn)
	return nil
}

// configure is the server's side of the configuration state as the pinned
// Purpur runs it: a ping, known packs, finish.
func configure(p *playConn) error {
	if err := p.send(0x05, []byte{0, 0, 0x30, 0x39}); err != nil {
		return err
	}
	pong, err := p.expect(0x05)
	if err != nil {
		return fmt.Errorf("configuration pong: %w", err)
	}
	if !bytes.Equal(pong, []byte{0, 0, 0x30, 0x39}) {
		return fmt.Errorf("configuration pong carries %x, want the ping's 00003039", pong)
	}
	knownPacks := mcproto.AppendVarInt(nil, 1)
	knownPacks = mcproto.AppendString(knownPacks, "minecraft")
	knownPacks = mcproto.AppendString(knownPacks, "core")
	knownPacks = mcproto.AppendString(knownPacks, "26.3")
	if err := p.send(0x0f, knownPacks); err != nil {
		return err
	}
	if _, err := p.expect(0x07); err != nil {
		return err
	}
	if err := p.send(0x03, nil); err != nil {
		return err
	}
	_, err = p.expect(0x03)
	return err
}

func appendUUID(b []byte, s string) []byte {
	s = strings.ReplaceAll(s, "-", "")
	for i := 0; i < 32; i += 2 {
		v, _ := strconv.ParseUint(s[i:i+2], 16, 8)
		b = append(b, byte(v))
	}
	return b
}

func appendF64(b []byte, v float64) []byte {
	return binary.BigEndian.AppendUint64(b, math.Float64bits(v))
}

func appendF32(b []byte, v float32) []byte {
	return binary.BigEndian.AppendUint32(b, math.Float32bits(v))
}

// loginPacket is Login (play) as CommonPlayerSpawnInfo frames it.
func loginPacket(entityID int32, dimension string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(entityID))
	b = append(b, 0) // hardcore
	b = mcproto.AppendVarInt(b, 1)
	b = mcproto.AppendString(b, dimension)
	b = mcproto.AppendVarInt(b, 20) // max players
	b = mcproto.AppendVarInt(b, 10) // chunk radius
	b = mcproto.AppendVarInt(b, 10) // simulation distance
	b = append(b, 0, 1, 0)          // reduced debug, death screen, limited crafting
	b = appendSpawnInfo(b, dimension)
	return append(b, 0, 0) // online mode, enforces secure chat
}

func appendSpawnInfo(b []byte, dimension string) []byte {
	b = mcproto.AppendVarInt(b, 0) // dimension type
	b = mcproto.AppendString(b, dimension)
	b = binary.BigEndian.AppendUint64(b, 0) // seed
	b = mcproto.AppendVarInt(b, 0)          // survival
	b = mcproto.AppendVarInt(b, 0)          // no previous game type
	b = append(b, 0, 0, 0)                  // debug, flat, no death location
	b = mcproto.AppendVarInt(b, 0)          // portal cooldown
	return mcproto.AppendVarInt(b, 63)      // sea level
}

func respawnPacket(dimension string) []byte {
	return append(appendSpawnInfo(nil, dimension), 0)
}

// nbtString is a network NBT root holding one string tag.
func nbtString(s string) []byte {
	b := []byte{0x08}
	b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
	return append(b, s...)
}

func nbtNamedString(name, value string) []byte {
	b := []byte{0x08}
	b = binary.BigEndian.AppendUint16(b, uint16(len(name)))
	b = append(b, name...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(value)))
	return append(b, value...)
}

// translatable is {translate: key, with: [{text: arg}...]} as a network NBT
// root.
func translatable(key string, args ...string) []byte {
	b := []byte{0x0a}
	b = append(b, nbtNamedString("translate", key)...)
	b = append(b, 0x09)
	b = binary.BigEndian.AppendUint16(b, 4)
	b = append(b, "with"...)
	b = append(b, 0x0a)
	b = binary.BigEndian.AppendUint32(b, uint32(len(args)))
	for _, a := range args {
		b = append(b, nbtNamedString("text", a)...)
		b = append(b, 0x00)
	}
	return append(b, 0x00)
}

const (
	uuidSkyduel = "0f2e9c1a-3b4d-3c5e-8f60-718293a4b5c6"
	uuidTower   = "1a2b3c4d-5e6f-3a7b-8c9d-0e1f2a3b4c5d"
)

func playerInfoAdd(uuid, name string, listed bool) []byte {
	b := []byte{0x01 | 0x08} // ADD_PLAYER, UPDATE_LISTED
	b = mcproto.AppendVarInt(b, 1)
	b = appendUUID(b, uuid)
	b = mcproto.AppendString(b, name)
	b = mcproto.AppendVarInt(b, 1) // one property
	b = mcproto.AppendString(b, "textures")
	b = mcproto.AppendString(b, "e30=")
	b = append(b, 1)
	b = mcproto.AppendString(b, "c2ln")
	if listed {
		return append(b, 1)
	}
	return append(b, 0)
}

func addEntity(id int32, uuid string, entityType int32) []byte {
	b := mcproto.AppendVarInt(nil, id)
	b = appendUUID(b, uuid)
	b = mcproto.AppendVarInt(b, entityType)
	b = appendF64(b, 0.5)
	b = appendF64(b, 64)
	b = appendF64(b, 0.5)
	b = append(b, 0)       // movement, LpVec3 zero
	b = append(b, 0, 0, 0) // xRot, yRot, yHeadRot
	return mcproto.AppendVarInt(b, 0)
}

func connectTo(t *testing.T, s *playServer, username string) *Client {
	t.Helper()
	host, port := startPlay(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := Connect(ctx, host, port, username)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func waitFor(t *testing.T, what string, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		ok, detail := cond()
		if ok {
			return
		}
		last = detail
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; last seen: %s", what, last)
}

// step lets a test and the server script take turns.
type step chan struct{}

func (s step) wait() error {
	select {
	case <-s:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("the test never released the script")
	}
}

func TestClientKeepsTheTabList(t *testing.T) {
	removed := make(step)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		for _, pkt := range [][]byte{
			playerInfoAdd(uuidSkyduel, "skyduel_fan", true),
			playerInfoAdd(uuidTower, "tower_fan", true),
		} {
			if err := p.send(idPlayPlayerInfoUpdate, pkt); err != nil {
				return err
			}
		}
		if err := removed.wait(); err != nil {
			return err
		}
		remove := mcproto.AppendVarInt(nil, 1)
		remove = appendUUID(remove, uuidSkyduel)
		return p.send(idPlayPlayerInfoRemove, remove)
	}}
	c := connectTo(t, s, "watcher")

	waitFor(t, "both players listed", func() (bool, string) {
		tab := c.TabList()
		return len(tab) == 2 && tab[uuidSkyduel] == "skyduel_fan" && tab[uuidTower] == "tower_fan", fmt.Sprint(tab)
	})
	close(removed)
	waitFor(t, "skyduel_fan gone from the tab list", func() (bool, string) {
		tab := c.TabList()
		return len(tab) == 1 && tab[uuidTower] == "tower_fan", fmt.Sprint(tab)
	})
}

func TestClientListsOnlyListedEntries(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", false)); err != nil {
			return err
		}
		return p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidTower, "tower_fan", true))
	}}
	c := connectTo(t, s, "watcher")
	waitFor(t, "tower_fan listed and skyduel_fan not", func() (bool, string) {
		tab := c.TabList()
		return len(tab) == 1 && tab[uuidTower] == "tower_fan", fmt.Sprint(tab)
	})
}

func TestClientKeepsThePlayersItIsShown(t *testing.T) {
	removed := make(step)
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", true)); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidSkyduel, entityTypePlayer)); err != nil {
			return err
		}
		// A pig, type 0 standing in for any other entity.
		if err := p.send(idPlayAddEntity, addEntity(41, uuidTower, 0)); err != nil {
			return err
		}
		if err := removed.wait(); err != nil {
			return err
		}
		ids := mcproto.AppendVarInt(nil, 2)
		ids = mcproto.AppendVarInt(ids, 41)
		ids = mcproto.AppendVarInt(ids, 40)
		return p.send(idPlayRemoveEntities, ids)
	}}
	c := connectTo(t, s, "watcher")

	waitFor(t, "the player entity shown", func() (bool, string) {
		shown := c.PlayersShown()
		return slices.Equal(shown, []string{uuidSkyduel}), fmt.Sprint(shown)
	})
	close(removed)
	waitFor(t, "the player entity removed", func() (bool, string) {
		shown := c.PlayersShown()
		return len(shown) == 0, fmt.Sprint(shown)
	})
}

func TestClientRecordsChatLines(t *testing.T) {
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		join := append(translatable("multiplayer.player.joined", "skyduel_fan"), 0)
		if err := p.send(idPlaySystemChat, join); err != nil {
			return err
		}
		if err := p.send(idPlaySystemChat, append(nbtString("round two"), 1)); err != nil {
			return err
		}
		if err := p.send(idPlayActionBar, nbtString("3 kills")); err != nil {
			return err
		}
		chat := mcproto.AppendVarInt(nil, 0) // global index
		chat = appendUUID(chat, uuidTower)
		chat = mcproto.AppendVarInt(chat, 0) // index
		chat = append(chat, 0)               // no signature
		chat = mcproto.AppendString(chat, "gg all")
		chat = binary.BigEndian.AppendUint64(chat, 1765000000000)
		chat = binary.BigEndian.AppendUint64(chat, 0)
		chat = mcproto.AppendVarInt(chat, 0) // last seen
		chat = append(chat, 0)               // no unsigned content
		chat = mcproto.AppendVarInt(chat, 0) // pass through
		chat = mcproto.AppendVarInt(chat, 1) // chat type minecraft:chat, registry id 0
		chat = append(chat, nbtString("tower_fan")...)
		chat = append(chat, 0) // no target
		if err := p.send(idPlayPlayerChat, chat); err != nil {
			return err
		}
		say := nbtString("restarting soon")
		say = mcproto.AppendVarInt(say, 2)
		say = append(say, nbtString("Server")...)
		say = append(say, 0)
		return p.send(idPlayDisguisedChat, say)
	}}
	c := connectTo(t, s, "watcher")

	want := []Line{
		{Kind: SystemLine, Text: "multiplayer.player.joined(skyduel_fan)"},
		{Kind: ActionBarLine, Text: "round two"},
		{Kind: ActionBarLine, Text: "3 kills"},
		{Kind: ChatLine, Sender: uuidTower, Text: "<tower_fan> gg all"},
		{Kind: ChatLine, Text: "<Server> restarting soon"},
	}
	waitFor(t, "five lines", func() (bool, string) {
		got := c.Lines()
		return slices.Equal(got, want), fmt.Sprintf("%+v", got)
	})
	if !c.Heard("skyduel_fan") || c.Heard("nobody") {
		t.Errorf("Heard does not search the lines: %+v", c.Lines())
	}
}

func TestClientSendsChatAndCommandsUnsigned(t *testing.T) {
	ready := make(step)
	got := make(chan [2][]byte, 1)
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		close(ready)
		chat, err := p.expect(idPlayChat)
		if err != nil {
			return err
		}
		command, err := p.expect(idPlayChatCommand)
		if err != nil {
			return err
		}
		got <- [2][]byte{chat, command}
		return nil
	}}
	c := connectTo(t, s, "speaker")
	if err := ready.wait(); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UnixMilli()
	if err := c.Chat("hello skyduel"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if err := c.Command("/kill speaker"); err != nil {
		t.Fatalf("Command: %v", err)
	}
	var sent [2][]byte
	select {
	case sent = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never received the chat and the command")
	}

	chat := sent[0]
	text := mcproto.AppendString(nil, "hello skyduel")
	if !bytes.HasPrefix(chat, text) {
		t.Fatalf("chat %x does not start with the message", chat)
	}
	rest := chat[len(text):]
	if len(rest) != 8+8+1+1+3+1 {
		t.Fatalf("chat carries %d bytes after the message (%x), want timestamp, salt, no signature "+
			"and an empty last-seen update: 22", len(rest), rest)
	}
	stamp := int64(binary.BigEndian.Uint64(rest[:8]))
	if stamp < before || stamp > time.Now().UnixMilli() {
		t.Errorf("chat timestamp %d is not the time of sending", stamp)
	}
	if tail := rest[16:]; !bytes.Equal(tail, []byte{0, 0, 0, 0, 0, 0}) {
		t.Errorf("chat ends in %x, want no signature, offset 0, nothing acknowledged, checksum 0", tail)
	}
	if want := mcproto.AppendString(nil, "kill speaker"); !bytes.Equal(sent[1], want) {
		t.Errorf("command is %x, want %x: the command without its slash", sent[1], want)
	}
}

func TestClientConfirmsTeleports(t *testing.T) {
	got := make(chan []string, 1)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		var confirms []string
		for _, tp := range []struct {
			id        int32
			x, y, z   float64
			yaw, pitc float32
			relative  uint32
		}{
			{3, 8.5, 70, -4.5, 90, 10, 0},
			// X and Y relative, yaw relative.
			{4, 1, -2, 100.5, 45, 0, 0b01011},
		} {
			pkt := mcproto.AppendVarInt(nil, tp.id)
			pkt = appendF64(pkt, tp.x)
			pkt = appendF64(pkt, tp.y)
			pkt = appendF64(pkt, tp.z)
			pkt = appendF64(pkt, 0)
			pkt = appendF64(pkt, 0)
			pkt = appendF64(pkt, 0)
			pkt = appendF32(pkt, tp.yaw)
			pkt = appendF32(pkt, tp.pitc)
			pkt = binary.BigEndian.AppendUint32(pkt, tp.relative)
			if err := p.send(idPlayPlayerPosition, pkt); err != nil {
				return err
			}
			confirm, err := p.expect(idPlayAcceptTeleport)
			if err != nil {
				return err
			}
			r := bytes.NewReader(confirm)
			id, err := mcproto.ReadVarInt(r)
			if err != nil {
				return err
			}
			var f struct {
				X, Y, Z    float64
				Yaw, Pitch float32
			}
			if err := binary.Read(r, binary.BigEndian, &f); err != nil {
				return err
			}
			confirms = append(confirms, fmt.Sprintf("%d %g %g %g %g %g", id, f.X, f.Y, f.Z, f.Yaw, f.Pitch))
		}
		loaded := slices.Contains(p.seen, idPlayPlayerLoaded)
		if !loaded {
			if _, err := p.expect(idPlayPlayerLoaded); err != nil {
				return fmt.Errorf("player loaded never came: %w", err)
			}
		}
		got <- confirms
		return nil
	}}
	connectTo(t, s, "walker")

	select {
	case confirms := <-got:
		want := []string{"3 8.5 70 -4.5 90 10", "4 9.5 68 100.5 135 0"}
		if !slices.Equal(confirms, want) {
			t.Errorf("teleport confirms are %q, want %q", confirms, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the script never finished; see the server errors")
	}
}

func TestClientDiesAndRespawns(t *testing.T) {
	respawned := make(chan struct{})
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		health := func(v float32) []byte {
			b := appendF32(nil, v)
			b = mcproto.AppendVarInt(b, 20)
			return appendF32(b, 5)
		}
		if err := p.send(idPlaySetHealth, health(20)); err != nil {
			return err
		}
		if err := p.send(idPlaySetHealth, health(0)); err != nil {
			return err
		}
		command, err := p.expect(idPlayClientCommand)
		if err != nil {
			return err
		}
		if !bytes.Equal(command, []byte{0}) {
			return fmt.Errorf("client command is %x, want 00, perform respawn", command)
		}
		if err := p.send(idPlayRespawn, respawnPacket("minecraft:the_nether")); err != nil {
			return err
		}
		if err := p.send(idPlaySetHealth, health(20)); err != nil {
			return err
		}
		close(respawned)
		return nil
	}}
	c := connectTo(t, s, "mortal")

	if got := c.Dimension(); got != "minecraft:overworld" {
		t.Errorf("Dimension after login is %q, want minecraft:overworld", got)
	}
	waitFor(t, "death", func() (bool, string) {
		h, known := c.Health()
		return c.Dead(), fmt.Sprintf("health %v, known %t", h, known)
	})
	if err := c.Respawn(); err != nil {
		t.Fatalf("Respawn: %v", err)
	}
	select {
	case <-respawned:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never saw the respawn request")
	}
	waitFor(t, "alive in the nether", func() (bool, string) {
		h, _ := c.Health()
		return !c.Dead() && h == 20 && c.Dimension() == "minecraft:the_nether",
			fmt.Sprintf("dead %t, health %v, dimension %s", c.Dead(), h, c.Dimension())
	})
}

func TestClientAnswersKeepAlivesAndPingsInPlay(t *testing.T) {
	finished := make(step)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		defer close(finished)
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayKeepAlive, []byte{1, 2, 3, 4, 5, 6, 7, 8}); err != nil {
			return err
		}
		if got, err := p.expect(idPlayKeepAliveAnswer); err != nil || !bytes.Equal(got, []byte{1, 2, 3, 4, 5, 6, 7, 8}) {
			return fmt.Errorf("keep alive answered %x (%v)", got, err)
		}
		if err := p.send(idPlayPing, []byte{0, 0, 0, 9}); err != nil {
			return err
		}
		if got, err := p.expect(idPlayPong); err != nil || !bytes.Equal(got, []byte{0, 0, 0, 9}) {
			return fmt.Errorf("ping answered %x (%v)", got, err)
		}
		if err := p.send(idPlayChunkBatchFinished, mcproto.AppendVarInt(nil, 9)); err != nil {
			return err
		}
		got, err := p.expect(idPlayChunkBatchReceived)
		if err != nil {
			return err
		}
		if len(got) != 4 || math.Float32frombits(binary.BigEndian.Uint32(got)) <= 0 {
			return fmt.Errorf("chunk batch acknowledged with %x, want a positive float", got)
		}
		return nil
	}}
	connectTo(t, s, "pinger")
	if err := finished.wait(); err != nil {
		t.Fatal(err)
	}
}

func TestClientSurvivesAServerSwitch(t *testing.T) {
	switched := make(step)
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", true)); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidSkyduel, entityTypePlayer)); err != nil {
			return err
		}
		if err := switched.wait(); err != nil {
			return err
		}
		if err := p.send(idPlayStartConfiguration, nil); err != nil {
			return err
		}
		if _, err := p.expect(idPlayAcknowledgeConfig); err != nil {
			return err
		}
		if err := configure(p); err != nil {
			return err
		}
		if err := p.send(idPlayLogin, loginPacket(12, "minecraft:skyduel_arena")); err != nil {
			return err
		}
		return p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidTower, "tower_fan", true))
	}}
	c := connectTo(t, s, "switcher")
	waitFor(t, "skyduel_fan listed and shown", func() (bool, string) {
		return len(c.TabList()) == 1 && len(c.PlayersShown()) == 1, fmt.Sprint(c.TabList(), c.PlayersShown())
	})
	if got := c.Logins(); got != 1 {
		t.Fatalf("Logins before the switch is %d, want 1", got)
	}
	close(switched)
	waitFor(t, "the new server's picture only", func() (bool, string) {
		tab := c.TabList()
		return c.Logins() == 2 && c.InPlay() && c.Dimension() == "minecraft:skyduel_arena" && len(tab) == 1 &&
				tab[uuidTower] == "tower_fan" && len(c.PlayersShown()) == 0,
			fmt.Sprintf("logins %d, dimension %s, tab %v, shown %v", c.Logins(), c.Dimension(), tab, c.PlayersShown())
	})
	if c.Err() != nil {
		t.Errorf("Err after a switch is %v", c.Err())
	}
}

func TestClientReportsADisconnect(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		return p.send(idPlayDisconnect, nbtString("kicked for testing"))
	}}
	c := connectTo(t, s, "kicked")
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the client did not end after a disconnect")
	}
	if err := c.Err(); err == nil || !strings.Contains(err.Error(), "kicked for testing") {
		t.Errorf("Err is %v, want the disconnect reason", err)
	}
	if err := c.Chat("anyone?"); err == nil {
		t.Error("Chat after a disconnect succeeded")
	}
}

func TestCloseEndsTheClientWithoutAnError(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		return p.send(idPlayLogin, loginPacket(7, "minecraft:overworld"))
	}}
	c := connectTo(t, s, "leaver")
	c.Close()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end the client")
	}
	if err := c.Err(); err != nil {
		t.Errorf("Err after Close is %v, want nil", err)
	}
}

func TestComponentTextWalksTheTree(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   any
		want string
	}{
		{"plain string", "hi", "hi"},
		{"text with extra", map[string]any{"text": "a", "extra": []any{map[string]any{"text": "b"}, "c"}}, "abc"},
		{"translate with a number", map[string]any{"translate": "k", "with": []any{"x", int64(3)}}, "k(x, 3)"},
		{"wrapped list element", []any{map[string]any{"": "x"}, map[string]any{"text": "y"}}, "xy"},
	} {
		if got := componentText(tc.in); got != tc.want {
			t.Errorf("%s: componentText = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestReadNBTDecodesModifiedUTF8(t *testing.T) {
	// "a", NUL as Java writes it, and U+1F600 as a surrogate pair.
	raw := []byte{0x08, 0x00, 0x09, 'a', 0xc0, 0x80, 0xed, 0xa0, 0xbd, 0xed, 0xb8, 0x80}
	v, err := readNBT(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("readNBT: %v", err)
	}
	if v != "a\x00\U0001F600" {
		t.Errorf("readNBT = %q", v)
	}
}

// suggestionsPacket is Command Suggestions as its stream codec writes it:
// id, start and length as VarInts, then each entry's text and optional
// tooltip, here a plain string component.
func suggestionsPacket(id int32, start, length int, entries ...Suggestion) []byte {
	b := mcproto.AppendVarInt(nil, id)
	b = mcproto.AppendVarInt(b, int32(start))
	b = mcproto.AppendVarInt(b, int32(length))
	b = mcproto.AppendVarInt(b, int32(len(entries)))
	for _, e := range entries {
		b = mcproto.AppendString(b, e.Text)
		if e.Tooltip == "" {
			b = append(b, 0)
			continue
		}
		b = append(b, 1)
		b = append(b, nbtString(e.Tooltip)...)
	}
	return b
}

func TestClientAsksForSuggestionsAndReadsTheAnswer(t *testing.T) {
	ready := make(step)
	asked := make(chan string, 1)
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		close(ready)
		payload, err := p.expect(idPlayCommandSuggestion)
		if err != nil {
			return err
		}
		r := bytes.NewReader(payload)
		id, err := mcproto.ReadVarInt(r)
		if err != nil {
			return fmt.Errorf("read the request's id: %w", err)
		}
		text, err := readStringFrom(r)
		if err != nil {
			return fmt.Errorf("read the request's text: %w", err)
		}
		if r.Len() != 0 {
			return fmt.Errorf("the request carries %d bytes after its text", r.Len())
		}
		asked <- text
		if err := p.send(idPlayCommandSuggestions, suggestionsPacket(id+7, 0, 0, Suggestion{Text: "decoy"})); err != nil {
			return err
		}
		return p.send(idPlayCommandSuggestions, suggestionsPacket(id, len(text), 0,
			Suggestion{Text: "skyduel-3"}, Suggestion{Text: "skyduel", Tooltip: "a game"}))
	}}
	c := connectTo(t, s, "completer")
	if err := ready.wait(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := c.Suggest(ctx, "cloud match join ")
	if err != nil {
		t.Fatalf("Suggest: %v", err)
	}
	if text := <-asked; text != "/cloud match join " {
		t.Errorf("the request carries %q, want the command with its slash, as the chat box sends it", text)
	}
	want := Suggestions{Start: len("/cloud match join "), Entries: []Suggestion{
		{Text: "skyduel-3"}, {Text: "skyduel", Tooltip: "a game"},
	}}
	if got.Start != want.Start || got.Length != want.Length || !slices.Equal(got.Entries, want.Entries) {
		t.Errorf("Suggest = %+v, want %+v: the answer that carries the request's id, not the one before it", got, want)
	}
	if texts := got.Texts(); !slices.Equal(texts, []string{"skyduel-3", "skyduel"}) {
		t.Errorf("Texts = %v", texts)
	}
}

func TestSuggestRefusesATextTheServerWouldSkip(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		return p.send(idPlayLogin, loginPacket(7, "minecraft:overworld"))
	}}
	c := connectTo(t, s, "completer")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Suggest(ctx, strings.Repeat("a", maxSuggestLength)); err == nil ||
		!strings.Contains(err.Error(), "at most 256") {
		t.Errorf("Suggest with %d characters and the slash returned %v, want a refusal naming the limit",
			maxSuggestLength, err)
	}
}

func TestConnectJoinsAProxyWhoseNewestVersionIsLater(t *testing.T) {
	s := &playServer{threshold: -1, newest: 778, script: func(p *playConn) error {
		return p.send(idPlayLogin, loginPacket(7, "minecraft:overworld"))
	}}
	connectTo(t, s, "later")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.announce != 777 {
		t.Errorf("the status handshake announced protocol %d, want 777", s.announce)
	}
}

func TestConnectRefusesAnotherProtocol(t *testing.T) {
	f := &fake{protocol: 776}
	host, port := start(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Connect(ctx, host, port, "early"); err == nil || !strings.Contains(err.Error(), "777") {
		t.Errorf("Connect at protocol 776 returned %v, want a refusal naming 777", err)
	}
}
