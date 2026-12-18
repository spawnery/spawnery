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
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spawnery/spawnery/internal/mcproto"
)

// playerInfo is one player_info_update entry for uuid with the given action
// bits and the fields those actions carry, already encoded.
func playerInfo(actions byte, uuid string, fields []byte) []byte {
	b := []byte{actions}
	b = mcproto.AppendVarInt(b, 1)
	b = appendUUID(b, uuid)
	return append(b, fields...)
}

// sentinel is a system chat line a script sends after the packets under test,
// so that a test can tell they were all read.
func sentinel(p *playConn, text string) error {
	return p.send(idPlaySystemChat, append(nbtString(text), 0))
}

func waitHeard(t *testing.T, c *Client, text string) {
	t.Helper()
	waitFor(t, "the line "+text, func() (bool, string) { return c.Heard(text), fmt.Sprint(c.Lines()) })
}

func TestHeardSinceSeesOnlyLinesAfterTheMark(t *testing.T) {
	again := make(step)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := sentinel(p, "round one"); err != nil {
			return err
		}
		if err := again.wait(); err != nil {
			return err
		}
		if err := sentinel(p, "intermission"); err != nil {
			return err
		}
		return sentinel(p, "round one")
	}}
	c := connectTo(t, s, "listener")
	waitHeard(t, c, "round one")

	mark := c.Mark()
	if mark != 1 {
		t.Fatalf("Mark is %d after one line, want 1", mark)
	}
	if c.HeardSince(mark, "round one") || len(c.LinesSince(mark)) != 0 {
		t.Fatalf("HeardSince(%d) sees the line from before the mark: %v", mark, c.LinesSince(mark))
	}
	close(again)
	waitFor(t, "the second round one", func() (bool, string) {
		return c.HeardSince(mark, "round one"), fmt.Sprint(c.LinesSince(mark))
	})
	if got := c.LinesSince(mark); len(got) != 2 || got[0].Text != "intermission" {
		t.Errorf("LinesSince(%d) is %v, want intermission and round one", mark, got)
	}
	if got := len(c.Lines()); got != 3 {
		t.Errorf("Lines has %d entries, want all 3", got)
	}
}

func TestClientEndsOnAPacketItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		id     int32
		packet []byte
	}{
		{"player info update", idPlayPlayerInfoUpdate,
			append(playerInfoAdd(uuidSkyduel, "skyduel_fan", true), 0x00)},
		{"system chat", idPlaySystemChat, []byte{0x08, 0x00, 0x10, 'c', 'u', 't'}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &playServer{threshold: -1, script: func(p *playConn) error {
				if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
					return err
				}
				return p.send(tc.id, tc.packet)
			}}
			c := connectTo(t, s, "reader")
			select {
			case <-c.Done():
			case <-time.After(5 * time.Second):
				t.Fatalf("the client kept running after a %s it cannot read; tab %v", tc.name, c.TabList())
			}
			if err := c.Err(); err == nil || !strings.Contains(err.Error(), tc.name) {
				t.Errorf("Err is %v, want one naming the %s", err, tc.name)
			}
		})
	}
}

func TestClientReadsEveryPlayerInfoAction(t *testing.T) {
	entry := func(uuid, name string) []byte {
		b := appendUUID(nil, uuid)
		b = mcproto.AppendString(b, name) // ADD_PLAYER
		b = mcproto.AppendVarInt(b, 0)    // no properties
		b = append(b, 1)                  // INITIALIZE_CHAT: a session
		b = appendUUID(b, "00000000-0000-4000-8000-000000000001")
		b = binary.BigEndian.AppendUint64(b, 1765000000000)
		b = mcproto.AppendVarInt(b, 4)
		b = append(b, 1, 2, 3, 4) // public key
		b = mcproto.AppendVarInt(b, 3)
		b = append(b, 5, 6, 7)           // key signature
		b = mcproto.AppendVarInt(b, 1)   // UPDATE_GAME_MODE: creative
		b = append(b, 1)                 // UPDATE_LISTED
		b = mcproto.AppendVarInt(b, 300) // UPDATE_LATENCY, two bytes
		b = append(b, 1)                 // UPDATE_DISPLAY_NAME: present
		b = append(b, 0x0a)
		b = append(b, nbtNamedString("text", "Fan of "+name)...)
		b = append(b, 0x00)
		b = mcproto.AppendVarInt(b, 5) // UPDATE_LIST_ORDER
		return append(b, 1)            // UPDATE_HAT
	}
	s := &playServer{threshold: 0, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		pkt := []byte{0xff}
		pkt = mcproto.AppendVarInt(pkt, 2)
		pkt = append(pkt, entry(uuidSkyduel, "skyduel_fan")...)
		pkt = append(pkt, entry(uuidTower, "tower_fan")...)
		return p.send(idPlayPlayerInfoUpdate, pkt)
	}}
	c := connectTo(t, s, "reader")
	waitFor(t, "both entries listed", func() (bool, string) {
		tab := c.TabList()
		return len(tab) == 2 && tab[uuidSkyduel] == "skyduel_fan" && tab[uuidTower] == "tower_fan",
			fmt.Sprint(tab, c.Err())
	})
}

func TestClientListsAnEntryOnALaterUpdate(t *testing.T) {
	listed := make(step)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		add := mcproto.AppendString(nil, "skyduel_fan")
		add = mcproto.AppendVarInt(add, 0)
		if err := p.send(idPlayPlayerInfoUpdate, playerInfo(0x01, uuidSkyduel, add)); err != nil {
			return err
		}
		if err := sentinel(p, "added"); err != nil {
			return err
		}
		if err := listed.wait(); err != nil {
			return err
		}
		return p.send(idPlayPlayerInfoUpdate, playerInfo(0x08, uuidSkyduel, []byte{1}))
	}}
	c := connectTo(t, s, "watcher")
	waitHeard(t, c, "added")
	if tab := c.TabList(); len(tab) != 0 {
		t.Fatalf("TabList after an add without UPDATE_LISTED is %v, want empty", tab)
	}
	close(listed)
	waitFor(t, "skyduel_fan listed by the lone UPDATE_LISTED", func() (bool, string) {
		tab := c.TabList()
		return tab[uuidSkyduel] == "skyduel_fan", fmt.Sprint(tab)
	})
}

func TestClientKeepsAKnownEntryOnASecondAdd(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", true)); err != nil {
			return err
		}
		add := mcproto.AppendString(nil, "renamed")
		add = mcproto.AppendVarInt(add, 0)
		if err := p.send(idPlayPlayerInfoUpdate, playerInfo(0x01, uuidSkyduel, add)); err != nil {
			return err
		}
		return sentinel(p, "re-added")
	}}
	c := connectTo(t, s, "watcher")
	waitHeard(t, c, "re-added")
	if tab := c.TabList(); len(tab) != 1 || tab[uuidSkyduel] != "skyduel_fan" {
		t.Errorf("TabList after a second add is %v, want the first entry, still listed", tab)
	}
}

func TestClientForgetsAPlayerEntityWhoseIdIsReused(t *testing.T) {
	reused := make(step)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", true)); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidSkyduel, entityTypePlayer)); err != nil {
			return err
		}
		if err := reused.wait(); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidTower, 0)); err != nil {
			return err
		}
		return sentinel(p, "reused")
	}}
	c := connectTo(t, s, "watcher")
	waitFor(t, "skyduel_fan shown", func() (bool, string) {
		return len(c.PlayersShown()) == 1, fmt.Sprint(c.PlayersShown())
	})
	close(reused)
	waitHeard(t, c, "reused")
	if shown := c.PlayersShown(); len(shown) != 0 {
		t.Errorf("PlayersShown after entity 40 became a pig is %v, want empty", shown)
	}
}

func TestClientIgnoresAPlayerEntityWithoutATabEntry(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(41, uuidTower, entityTypePlayer)); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", false)); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidSkyduel, entityTypePlayer)); err != nil {
			return err
		}
		return sentinel(p, "spawned")
	}}
	c := connectTo(t, s, "watcher")
	waitHeard(t, c, "spawned")
	if shown := c.PlayersShown(); !slices.Equal(shown, []string{uuidSkyduel}) {
		t.Errorf("PlayersShown is %v, want only skyduel_fan, whose unlisted entry exists", shown)
	}
}

func healthPacket(v float32) []byte {
	b := appendF32(nil, v)
	b = mcproto.AppendVarInt(b, 20)
	return appendF32(b, 5)
}

func TestClientRespawnInAnotherDimensionClearsEntitiesAndKeepsTheTabList(t *testing.T) {
	moved := make(step)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", true)); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidSkyduel, entityTypePlayer)); err != nil {
			return err
		}
		if err := moved.wait(); err != nil {
			return err
		}
		if err := p.send(idPlayRespawn, respawnPacket("minecraft:the_nether")); err != nil {
			return err
		}
		return sentinel(p, "moved")
	}}
	c := connectTo(t, s, "traveller")
	waitFor(t, "skyduel_fan shown", func() (bool, string) {
		return len(c.PlayersShown()) == 1, fmt.Sprint(c.PlayersShown())
	})
	close(moved)
	waitHeard(t, c, "moved")
	if shown, tab := c.PlayersShown(), c.TabList(); len(shown) != 0 || tab[uuidSkyduel] != "skyduel_fan" {
		t.Errorf("after a respawn into the nether: shown %v, tab %v; want nobody shown and skyduel_fan listed", shown, tab)
	}
}

func TestClientRespawnInPlaceKeepsTheLevel(t *testing.T) {
	respawned := make(chan struct{})
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerInfoUpdate, playerInfoAdd(uuidSkyduel, "skyduel_fan", true)); err != nil {
			return err
		}
		if err := p.send(idPlayAddEntity, addEntity(40, uuidSkyduel, entityTypePlayer)); err != nil {
			return err
		}
		if err := p.send(idPlaySetHealth, healthPacket(0)); err != nil {
			return err
		}
		if _, err := p.expect(idPlayClientCommand); err != nil {
			return err
		}
		if err := p.send(idPlayRespawn, respawnPacket("minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlaySetHealth, healthPacket(20)); err != nil {
			return err
		}
		close(respawned)
		return nil
	}}
	c := connectTo(t, s, "mortal")
	waitFor(t, "death", func() (bool, string) { return c.Dead(), fmt.Sprint(c.Health()) })
	if err := c.Respawn(); err != nil {
		t.Fatalf("Respawn: %v", err)
	}
	select {
	case <-respawned:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never saw the respawn request")
	}
	waitFor(t, "alive in the overworld, skyduel_fan still shown and listed", func() (bool, string) {
		h, _ := c.Health()
		return h == 20 && !c.Dead() && c.Dimension() == "minecraft:overworld" &&
				slices.Equal(c.PlayersShown(), []string{uuidSkyduel}) && c.TabList()[uuidSkyduel] == "skyduel_fan",
			fmt.Sprintf("health %v, dimension %s, shown %v, tab %v", h, c.Dimension(), c.PlayersShown(), c.TabList())
	})
}

func TestClientHoldsTeleportConfirmsForTwoTicksAfterLogin(t *testing.T) {
	type confirm struct {
		id    int32
		after time.Duration
	}
	got := make(chan []confirm, 1)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		position := func(id int32) []byte {
			b := mcproto.AppendVarInt(nil, id)
			for range 6 {
				b = appendF64(b, 0)
			}
			b = appendF32(b, 0)
			b = appendF32(b, 0)
			return binary.BigEndian.AppendUint32(b, 0)
		}
		read := func(since time.Time) (confirm, error) {
			payload, err := p.expect(idPlayAcceptTeleport)
			if err != nil {
				return confirm{}, err
			}
			id, err := mcproto.ReadVarInt(bytes.NewReader(payload))
			return confirm{id, time.Since(since)}, err
		}
		login := time.Now()
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerPosition, position(3)); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
		if err := p.send(idPlayPlayerPosition, position(4)); err != nil {
			return err
		}
		var confirms []confirm
		for range 2 {
			c, err := read(login)
			if err != nil {
				return err
			}
			confirms = append(confirms, c)
		}
		time.Sleep(time.Until(login.Add(2 * confirmHold)))
		sent := time.Now()
		if err := p.send(idPlayPlayerPosition, position(5)); err != nil {
			return err
		}
		c, err := read(sent)
		if err != nil {
			return err
		}
		got <- append(confirms, c)
		return nil
	}}
	connectTo(t, s, "walker")

	var confirms []confirm
	select {
	case confirms = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the script never finished; see the server errors")
	}
	for i, c := range confirms[:2] {
		if c.id != int32(3+i) || c.after < confirmHold {
			t.Errorf("confirm %d is id %d, %s after the Login; want id %d no earlier than %s",
				i, c.id, c.after, 3+i, confirmHold)
		}
	}
	if c := confirms[2]; c.id != 5 || c.after >= confirmHold {
		t.Errorf("the confirm of a teleport %s after the Login is id %d and took %s; want id 5 at once",
			2*confirmHold, c.id, c.after)
	}
}

func TestClientDropsHeldConfirmsWhenASwitchBegins(t *testing.T) {
	stray := make(chan []int32, 1)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		pos := mcproto.AppendVarInt(nil, 3)
		for range 6 {
			pos = appendF64(pos, 0)
		}
		pos = appendF32(pos, 0)
		pos = appendF32(pos, 0)
		pos = binary.BigEndian.AppendUint32(pos, 0)
		if err := p.send(idPlayPlayerPosition, pos); err != nil {
			return err
		}
		if err := p.send(idPlayStartConfiguration, nil); err != nil {
			return err
		}
		if _, err := p.expect(idPlayAcknowledgeConfig); err != nil {
			return err
		}
		// Past the hold, then whatever the client sent in the configuration
		// state lands in seen while configure waits for its answers.
		time.Sleep(2 * confirmHold)
		p.seen = nil
		if err := configure(p); err != nil {
			return err
		}
		stray <- p.seen
		return nil
	}}
	connectTo(t, s, "switcher")
	select {
	case seen := <-stray:
		if len(seen) > 0 {
			t.Errorf("after acknowledging the configuration the client sent packets %x; a held teleport "+
				"confirm there makes a proxy drop the player", seen)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the script never finished; see the server errors")
	}
}

// floatingLimit is the 80 ticks after which the server kicks a player whose
// last move left them floating.
const floatingLimit = 80 * 50 * time.Millisecond

func positionPacket(id int32) []byte {
	b := mcproto.AppendVarInt(nil, id)
	for range 6 {
		b = appendF64(b, 0)
	}
	b = appendF32(b, 0)
	b = appendF32(b, 0)
	return binary.BigEndian.AppendUint32(b, 0)
}

// quiet returns the ids of the packets the client sends within d.
func (p *playConn) quiet(d time.Duration) ([]int32, error) {
	if err := p.conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		return nil, err
	}
	defer func() { _ = p.conn.SetReadDeadline(time.Now().Add(20 * time.Second)) }()
	var ids []int32
	for {
		id, _, err := readFrame(p.conn, p.threshold)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return ids, nil
		}
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
}

func TestClientTellsTheServerItStandsOnTheGround(t *testing.T) {
	type stand struct {
		flags  []byte
		after  time.Duration
		loaded bool
	}
	got := make(chan []stand, 1)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerPosition, positionPacket(3)); err != nil {
			return err
		}
		if _, err := p.expect(idPlayAcceptTeleport); err != nil {
			return err
		}
		if slices.Contains(p.seen, idPlayMoveStatusOnly) {
			return errors.New("the client sent move player status only before the teleport confirm of its login")
		}
		var stands []stand
		since := time.Now()
		for range 2 {
			flags, err := p.expect(idPlayMoveStatusOnly)
			if err != nil {
				return err
			}
			stands = append(stands, stand{flags, time.Since(since), slices.Contains(p.seen, idPlayPlayerLoaded)})
			since = time.Now()
		}
		got <- stands
		return nil
	}}
	connectTo(t, s, "stander")

	var stands []stand
	select {
	case stands = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the script never finished; see the server errors")
	}
	for i, s := range stands {
		// Bit 0 is on ground, bit 1 horizontal collision.
		if !bytes.Equal(s.flags, []byte{0x01}) {
			t.Errorf("move player status only %d carries flags %x, want 01: on the ground, no collision", i, s.flags)
		}
		if s.after >= floatingLimit/2 {
			t.Errorf("move player status only %d came %s after the one before it, want within half the server's "+
				"floating limit of %s", i, s.after, floatingLimit)
		}
		if !s.loaded {
			t.Errorf("move player status only %d came before Player Loaded; the server ignores moves until then", i)
		}
	}
}

func TestClientSaysWhereItStandsOnlyAfterTheConfirmOfItsLogin(t *testing.T) {
	type window struct {
		name string
		ids  []int32
	}
	got := make(chan []window, 1)
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		if err := p.send(idPlayPlayerPosition, positionPacket(3)); err != nil {
			return err
		}
		if _, err := p.expect(idPlayAcceptTeleport); err != nil {
			return err
		}
		if _, err := p.expect(idPlayMoveStatusOnly); err != nil {
			return err
		}
		if err := p.send(idPlayStartConfiguration, nil); err != nil {
			return err
		}
		if _, err := p.expect(idPlayAcknowledgeConfig); err != nil {
			return err
		}
		var windows []window
		ids, err := p.quiet(standInterval + 250*time.Millisecond)
		if err != nil {
			return err
		}
		windows = append(windows, window{"in the configuration state", ids})
		p.seen = nil
		if err := configure(p); err != nil {
			return err
		}
		windows = append(windows, window{"while the configuration ended", p.seen})
		if err := p.send(idPlayLogin, loginPacket(8, "minecraft:overworld")); err != nil {
			return err
		}
		ids, err = p.quiet(standInterval + 250*time.Millisecond)
		if err != nil {
			return err
		}
		windows = append(windows, window{"after the next Login, before its teleport", ids})
		if err := p.send(idPlayPlayerPosition, positionPacket(4)); err != nil {
			return err
		}
		if _, err := p.expect(idPlayAcceptTeleport); err != nil {
			return err
		}
		if _, err := p.expect(idPlayMoveStatusOnly); err != nil {
			return fmt.Errorf("after the confirm of the next login: %w", err)
		}
		got <- windows
		return nil
	}}
	connectTo(t, s, "switcher")

	select {
	case windows := <-got:
		for _, w := range windows {
			if len(w.ids) > 0 {
				t.Errorf("%s the client sent packets %x unasked; move player status only is %x",
					w.name, w.ids, idPlayMoveStatusOnly)
			}
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the script never finished; see the server errors")
	}
}

func TestCloseCancelsTheDialOfATransfer(t *testing.T) {
	s := &playServer{threshold: -1, script: func(p *playConn) error {
		if err := p.send(idPlayLogin, loginPacket(7, "minecraft:overworld")); err != nil {
			return err
		}
		// TEST-NET-1: a dial there gets no answer.
		to := mcproto.AppendString(nil, "192.0.2.1")
		to = mcproto.AppendVarInt(to, 25565)
		return p.send(idPlayTransfer, to)
	}}
	c := connectTo(t, s, "traveller")
	waitFor(t, "the transfer followed", func() (bool, string) { return c.Transfers() == 1, fmt.Sprint(c.Transfers()) })
	time.Sleep(200 * time.Millisecond)

	began := time.Now()
	c.Close()
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("Close took %s while a transfer was being dialled", took)
	}
	if err := c.Err(); err != nil {
		t.Errorf("Err after Close is %v, want nil", err)
	}
}
