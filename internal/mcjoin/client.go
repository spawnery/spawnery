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
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/spawnery/spawnery/internal/mcproto"
	"github.com/spawnery/spawnery/internal/slp"
)

// joinTimeout bounds each login after the first, when a transfer is followed.
const joinTimeout = 30 * time.Second

// maxChatLength is the server's limit on a chat message, in characters.
const maxChatLength = 256

// maxSuggestLength is the server's limit on the text of a suggestion request
// from a player who may not use command blocks; it skips a longer one unanswered.
const maxSuggestLength = 256

// confirmHold is two ticks: no teleport confirm leaves earlier after a Login.
// The server measures a confirm as a move from the player's position at the
// connection's last tick, the origin before its first, so an earlier confirm
// "moved too quickly".
const confirmHold = 100 * time.Millisecond

// standInterval is a quarter of the 80 ticks the server lets a player it
// judges floating stay up before it kicks them.
const standInterval = time.Second

var errClosed = errors.New("the client was closed")

type LineKind string

const (
	SystemLine    LineKind = "system"
	ChatLine      LineKind = "chat"
	ActionBarLine LineKind = "action bar"
)

// Line is one message the player was shown. A chat line reads "<name> text",
// with the name the server bound to it; the chat type's own decoration is
// not applied.
type Line struct {
	Kind LineKind
	// Sender is the UUID of the player who sent a player chat line, empty for
	// any other line.
	Sender string
	Text   string
}

// Client is a player that stays connected through server switches and
// transfers and keeps what it is shown: the tab list, the player entities
// around it, the messages, its health and its dimension. Every read returns a
// copy and may be polled from any goroutine.
type Client struct {
	username string

	closed    chan struct{}
	done      chan struct{}
	joined    chan struct{}
	closeOnce sync.Once
	joinOnce  sync.Once
	// life ends at Close and bounds the dial of every login after the first.
	life       context.Context
	cancelLife context.CancelFunc

	// result belongs to the goroutine running the connections.
	result *Result

	// rawMu is apart from mu, which a blocked write can hold, so that Close
	// can always reach the socket.
	rawMu sync.Mutex
	raw   net.Conn

	mu          sync.Mutex
	uuid        string
	conn        *framedConn
	play        bool
	err         error
	transfers   int
	logins      int
	tab         map[string]*tabEntry
	entities    map[int32]string
	lines       []Line
	health      float32
	healthKnown bool
	dimension   string
	position    [3]float64
	rotation    [2]float32
	loadPending bool
	// standing is set once the teleport confirm and Player Loaded after the
	// last Login or Respawn are written.
	standing bool
	// held collects the confirms written before confirmsAt, in order.
	confirmsAt time.Time
	held       []func() error
	lastChat   int64
	// asked holds, per request id, where Suggest waits for the answer.
	asked     map[int32]chan Suggestions
	lastAsked int32
}

// Suggestions is a server's answer to a suggestion request: Entries replace
// the Length characters of the asked text from Start, which counts the slash.
type Suggestions struct {
	Start, Length int
	Entries       []Suggestion
}

type Suggestion struct {
	Text string
	// Tooltip is the text of the entry's tooltip, empty without one.
	Tooltip string
}

// Texts lists the entries' texts in the server's order.
func (s Suggestions) Texts() []string {
	out := make([]string, 0, len(s.Entries))
	for _, e := range s.Entries {
		out = append(out, e.Text)
	}
	return out
}

type tabEntry struct {
	name   string
	listed bool
}

// Connect logs in as username through an offline-mode server at protocol 777
// and returns once a backend has sent the player into the play state. ctx
// bounds that first join only; the client then stays connected, following
// transfers and answering what a vanilla client must answer, until Close or
// until the server ends the connection.
func Connect(ctx context.Context, host string, port int, username string) (*Client, error) {
	if !validUsername.MatchString(username) {
		return nil, fmt.Errorf("%q is not a valid Minecraft username: 1 to 16 characters of A-Z, a-z, 0-9 or _", username)
	}
	status, err := slp.PingVersion(ctx, host, port, announceUnsupported)
	if err != nil {
		return nil, fmt.Errorf("ask for the protocol version: %w", err)
	}
	if got := status.Version.Protocol; got != playProtocol {
		return nil, fmt.Errorf("this client knows the play state of protocol %d only; the server reported %d",
			playProtocol, got)
	}

	c := &Client{
		username: username,
		closed:   make(chan struct{}),
		done:     make(chan struct{}),
		joined:   make(chan struct{}),
		tab:      map[string]*tabEntry{},
		entities: map[int32]string{},
		asked:    map[int32]chan Suggestions{},
	}
	c.life, c.cancelLife = context.WithCancel(context.Background())
	s := newSession(playProtocol, username, Options{FollowTransfers: true})
	s.client = c
	go c.run(ctx, s, host, port)
	go c.stand()

	select {
	case <-c.joined:
		return c, nil
	case <-c.done:
		if err := c.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("the connection ended before the player reached the play state")
	case <-ctx.Done():
		c.Close()
		return nil, fmt.Errorf("join as %s: %w", username, ctx.Err())
	}
}

func (c *Client) run(ctx context.Context, s *session, host string, port int) {
	defer close(c.done)
	defer c.cancelLife()
	next := int32(nextStateLogin)
	for first := true; ; first = false {
		to, err := func() (*transfer, error) {
			join := ctx
			if !first {
				var cancel context.CancelFunc
				join, cancel = context.WithTimeout(c.life, joinTimeout)
				defer cancel()
			}
			c.result = &Result{Protocol: playProtocol}
			return s.visit(join, host, port, next, c.result)
		}()
		c.rawMu.Lock()
		c.raw = nil
		c.rawMu.Unlock()
		c.mu.Lock()
		c.conn, c.play = nil, false
		c.mu.Unlock()
		if c.isClosed() {
			return
		}
		if err == nil && to == nil {
			err = errors.New("the connection ended")
		}
		if err != nil {
			c.mu.Lock()
			c.err = err
			c.mu.Unlock()
			return
		}

		c.mu.Lock()
		c.transfers++
		c.resetWorld()
		c.mu.Unlock()
		host, port, next = to.host, to.port, nextStateTransfer
	}
}

func (c *Client) attach(raw net.Conn) bool {
	c.rawMu.Lock()
	defer c.rawMu.Unlock()
	if c.isClosed() {
		return false
	}
	c.raw = raw
	return true
}

// hold runs one connection from the packet after Login Acknowledged until it
// ends.
func (c *Client) hold(s *session, raw net.Conn, conn *framedConn, id int32, payload []byte) (*transfer, error) {
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("clear the login deadline: %w", err)
	}
	c.mu.Lock()
	c.conn = conn
	c.uuid = c.result.UUID
	c.mu.Unlock()

	to, err := s.holdOpen(conn, id, payload)
	if c.isClosed() {
		return nil, errClosed
	}
	return to, err
}

func (c *Client) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// Close disconnects and returns once the client has stopped.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.cancelLife()
		c.rawMu.Lock()
		defer c.rawMu.Unlock()
		if c.raw != nil {
			_ = c.raw.Close()
		}
	})
	<-c.done
}

// Done is closed once the client has stopped, by Close or by the server.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the server ended the connection, or nil while it lasts and after
// Close.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Client) Username() string { return c.username }

// UUID is the one the server answered the login with.
func (c *Client) UUID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.uuid
}

// InPlay reports whether the player is on a server now, rather than in the
// configuration state of a switch or reconnecting for a transfer.
func (c *Client) InPlay() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.play
}

func (c *Client) Transfers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.transfers
}

// Logins counts the Login packets received: one per server the player has
// joined, the first included. To wait for the picture of a new server, take
// Logins before the switch and wait for a higher count with InPlay true.
func (c *Client) Logins() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logins
}

// TabList maps the UUID of each player the tab list shows to their name. As in
// the vanilla client, an entry the server added without listing it is left
// out, and a second add of a known UUID changes nothing.
//
// The list is empty from the start of a switch or transfer until the new
// server sends its entries, while InPlay is false and shortly after: an
// absence means something only once a presence on the same server was seen.
func (c *Client) TabList() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]string{}
	for uuid, e := range c.tab {
		if e.listed {
			out[uuid] = e.name
		}
	}
	return out
}

// PlayersShown lists, sorted, the UUIDs of the player entities the server
// has spawned around this player. As in the vanilla client, a player entity
// whose UUID the tab list does not hold, listed or not, is not spawned.
//
// Like TabList, it is empty from the start of a switch or transfer until the
// new server spawns the players around the player.
func (c *Client) PlayersShown() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.entities))
	for _, uuid := range c.entities {
		out = append(out, uuid)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Lines returns every message received since Connect, oldest first. The
// history is never trimmed.
func (c *Client) Lines() []Line {
	return c.LinesSince(0)
}

// Heard reports whether any line received since Connect contains text.
func (c *Client) Heard(text string) bool {
	return c.HeardSince(0, text)
}

// Mark is the number of lines received so far. LinesSince and HeardSince with
// it see only what arrives afterwards, so a step can wait for its own line
// and assert that a line did not come.
func (c *Client) Mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.lines)
}

// LinesSince returns the lines received after mark, oldest first.
func (c *Client) LinesSince(mark int) []Line {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.lines[min(max(mark, 0), len(c.lines)):])
}

// HeardSince reports whether a line received after mark contains text.
func (c *Client) HeardSince(mark int, text string) bool {
	return slices.ContainsFunc(c.LinesSince(mark), func(l Line) bool { return strings.Contains(l.Text, text) })
}

// Health is the last health the server sent, and whether it has sent one on
// this server and since the last respawn.
func (c *Client) Health() (float32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.health, c.healthKnown
}

// Dead reports a known health of zero or less.
func (c *Client) Dead() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.healthKnown && c.health <= 0
}

// Dimension is the world the last Login or Respawn named, such as
// "minecraft:overworld".
func (c *Client) Dimension() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dimension
}

// Chat sends message as chat without a signature, as a client without a chat
// session does, and acknowledges no signed message. A server with
// enforce-secure-profile on, which takes effect in online mode only, refuses
// it; behind an offline-mode proxy it is shown as "[Not Secure]".
func (c *Client) Chat(message string) error {
	if n := utf8.RuneCountInString(message); n == 0 || n > maxChatLength {
		return fmt.Errorf("a chat message has 1 to %d characters, this one %d", maxChatLength, n)
	}
	c.mu.Lock()
	stamp := max(time.Now().UnixMilli(), c.lastChat+1)
	c.lastChat = stamp
	c.mu.Unlock()

	b := mcproto.AppendString(nil, message)
	b = binary.BigEndian.AppendUint64(b, uint64(stamp))
	b = binary.BigEndian.AppendUint64(b, 0) // salt
	b = append(b, 0)                        // no signature
	// Last seen: offset 0, nothing acknowledged, checksum 0, which the
	// server takes as "not checked".
	b = mcproto.AppendVarInt(b, 0)
	b = append(b, 0, 0, 0, 0)
	return c.send(idPlayChat, b)
}

// Command sends command, with or without its leading slash, as an unsigned
// command. A server with enforce-secure-profile on, which takes effect in
// online mode only, refuses one with signable arguments such as /me, /say or
// /msg; behind an offline-mode proxy every command runs.
func (c *Client) Command(command string) error {
	command = strings.TrimPrefix(command, "/")
	if command == "" {
		return errors.New("an empty command")
	}
	return c.send(idPlayChatCommand, mcproto.AppendString(nil, command))
}

// Respawn asks to respawn, as the death screen's button does.
func (c *Client) Respawn() error {
	return c.send(idPlayClientCommand, mcproto.AppendVarInt(nil, 0))
}

// Suggest asks for the completions of a partly typed command, with or without
// its leading slash, as the chat box does while a player types one, and waits
// for the answer or for ctx. The text is sent with the slash.
func (c *Client) Suggest(ctx context.Context, command string) (Suggestions, error) {
	text := "/" + strings.TrimPrefix(command, "/")
	if n := utf8.RuneCountInString(text); n > maxSuggestLength {
		return Suggestions{}, fmt.Errorf("a suggestion request has at most %d characters, this one %d",
			maxSuggestLength, n)
	}
	answer := make(chan Suggestions, 1)
	c.mu.Lock()
	c.lastAsked++
	id := c.lastAsked
	c.asked[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.asked, id)
		c.mu.Unlock()
	}()

	if err := c.send(idPlayCommandSuggestion, mcproto.AppendString(mcproto.AppendVarInt(nil, id), text)); err != nil {
		return Suggestions{}, err
	}
	select {
	case s := <-answer:
		return s, nil
	case <-c.done:
		return Suggestions{}, fmt.Errorf("the connection ended before the suggestions for %q: %v", text, c.Err())
	case <-ctx.Done():
		return Suggestions{}, fmt.Errorf("the suggestions for %q: %w", text, ctx.Err())
	}
}

// send writes a play packet from outside the reader. It holds mu through the
// write: leavePlay takes mu before the reader acknowledges a configuration,
// and a play packet after that acknowledgement makes the proxy drop the
// player.
func (c *Client) send(id int32, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil || !c.play {
		return errors.New("the player is not on a server")
	}
	return c.conn.writePacket(id, payload)
}

// stand tells the server every standInterval that the player stands on the
// ground: the server judges floating on each move, a teleport confirm
// included, and only the next move revises that.
func (c *Client) stand() {
	tick := time.NewTicker(standInterval)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-tick.C:
		}
		c.mu.Lock()
		if c.conn != nil && c.play && c.standing {
			// On ground, no horizontal collision. A failed write shows up as
			// the reader's next error.
			_ = c.conn.writePacket(idPlayMoveStatusOnly, []byte{0x01})
		}
		c.mu.Unlock()
	}
}

// resetWorld forgets what belonged to the server just left. Must hold mu.
func (c *Client) resetWorld() {
	c.play = false
	c.standing = false
	c.tab = map[string]*tabEntry{}
	c.entities = map[int32]string{}
	c.healthKnown = false
}

// leavePlay is Start Configuration: the vanilla client builds a new world and
// a new tab list when the configuration ends.
func (c *Client) leavePlay() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetWorld()
}

// holdConfirm queues send while confirms are held after a Login, or behind
// confirms still queued, and reports whether it did.
func (c *Client) holdConfirm(send func() error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	wait := time.Until(c.confirmsAt)
	if wait <= 0 && len(c.held) == 0 {
		return false
	}
	c.held = append(c.held, send)
	if len(c.held) == 1 {
		login := c.logins
		time.AfterFunc(max(wait, 0), func() { c.releaseConfirms(login) })
	}
	return true
}

// releaseConfirms holds mu through the writes, for the reason send gives.
func (c *Client) releaseConfirms(login int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.logins != login || !c.play {
		return
	}
	held := c.held
	c.held = nil
	for _, send := range held {
		// A failed write shows up as the reader's next error.
		if send() != nil {
			return
		}
	}
}

func (c *Client) addLine(l Line) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, l)
}

// playPacket keeps what a play packet shows and answers what needs an answer.
// Keep alives, cookies, transfers and disconnects are the session's.
func (c *Client) playPacket(conn *framedConn, id int32, payload []byte) error {
	p := &packetReader{r: bytes.NewReader(payload)}
	var answer []func() error
	switch id {
	case idPlayLogin:
		p.i32() // entity id
		p.bool()
		for range p.count() {
			p.str()
		}
		p.varint()
		p.varint()
		p.varint()
		p.bool()
		p.bool()
		p.bool()
		dimension := p.spawnInfo()
		p.bool()
		p.bool()
		if err := p.done("login"); err != nil {
			return err
		}
		// The tab list stays: the vanilla client starts a new one when a
		// configuration ends, and at protocol 777 every Login follows one.
		c.mu.Lock()
		c.play = true
		c.logins++
		c.dimension = dimension
		c.entities = map[int32]string{}
		c.healthKnown = false
		c.loadPending = true
		c.standing = false
		c.confirmsAt = time.Now().Add(confirmHold)
		c.held = nil
		c.mu.Unlock()
		c.joinOnce.Do(func() { close(c.joined) })

	case idPlayRespawn:
		dimension := p.spawnInfo()
		p.u8()
		if err := p.done("respawn"); err != nil {
			return err
		}
		c.mu.Lock()
		// As in the vanilla client, only a new dimension starts a new level.
		if dimension != c.dimension {
			c.entities = map[int32]string{}
		}
		c.dimension = dimension
		c.healthKnown = false
		c.loadPending = true
		c.standing = false
		c.mu.Unlock()

	case idPlayPlayerPosition:
		teleport := p.varint()
		var pos [3]float64
		for i := range pos {
			pos[i] = p.f64()
		}
		p.f64()
		p.f64()
		p.f64()
		rot := [2]float32{p.f32(), p.f32()}
		relative := p.i32()
		if err := p.done("player position"); err != nil {
			return err
		}
		c.mu.Lock()
		// Relative flags, in Relative's order: X, Y, Z, Y_ROT, X_ROT.
		for i := range pos {
			if relative&(1<<i) != 0 {
				pos[i] += c.position[i]
			}
		}
		for i := range rot {
			if relative&(1<<(3+i)) != 0 {
				rot[i] += c.rotation[i]
			}
		}
		c.position, c.rotation = pos, rot
		loaded := c.loadPending
		c.loadPending = false
		c.mu.Unlock()

		confirm := mcproto.AppendVarInt(nil, teleport)
		for _, v := range pos {
			confirm = binary.BigEndian.AppendUint64(confirm, math.Float64bits(v))
		}
		for _, v := range rot {
			confirm = binary.BigEndian.AppendUint32(confirm, math.Float32bits(v))
		}
		// send runs with mu held.
		send := func() error {
			if err := conn.writePacket(idPlayAcceptTeleport, confirm); err != nil {
				return err
			}
			if !loaded {
				return nil
			}
			if err := conn.writePacket(idPlayPlayerLoaded, nil); err != nil {
				return err
			}
			c.standing = true
			return nil
		}
		if !c.holdConfirm(send) {
			answer = append(answer, func() error {
				c.mu.Lock()
				defer c.mu.Unlock()
				return send()
			})
		}

	case idPlayPing:
		answer = append(answer, func() error { return conn.writePacket(idPlayPong, payload) })

	case idPlayChunkBatchFinished:
		// The most chunks per tick the server accepts.
		rate := binary.BigEndian.AppendUint32(nil, math.Float32bits(64))
		answer = append(answer, func() error { return conn.writePacket(idPlayChunkBatchReceived, rate) })

	case idPlayPlayerInfoUpdate:
		return c.playerInfoUpdate(p)

	case idPlayPlayerInfoRemove:
		var gone []string
		for range p.count() {
			gone = append(gone, p.uuid())
		}
		if err := p.done("player info remove"); err != nil {
			return err
		}
		c.mu.Lock()
		for _, uuid := range gone {
			delete(c.tab, uuid)
		}
		c.mu.Unlock()

	case idPlayAddEntity:
		entity, uuid, kind := p.varint(), p.uuid(), p.varint()
		if p.err != nil {
			return fmt.Errorf("read add entity: %w", p.err)
		}
		c.mu.Lock()
		if _, known := c.tab[uuid]; kind == entityTypePlayer && known {
			c.entities[entity] = uuid
		} else {
			delete(c.entities, entity)
		}
		c.mu.Unlock()

	case idPlayRemoveEntities:
		var gone []int32
		for range p.count() {
			gone = append(gone, p.varint())
		}
		if err := p.done("remove entities"); err != nil {
			return err
		}
		c.mu.Lock()
		for _, entity := range gone {
			delete(c.entities, entity)
		}
		c.mu.Unlock()

	case idPlaySystemChat:
		text := componentText(p.nbt())
		kind := SystemLine
		if p.bool() {
			kind = ActionBarLine
		}
		if err := p.done("system chat"); err != nil {
			return err
		}
		c.addLine(Line{Kind: kind, Text: text})

	case idPlayActionBar:
		text := componentText(p.nbt())
		if err := p.done("action bar text"); err != nil {
			return err
		}
		c.addLine(Line{Kind: ActionBarLine, Text: text})

	case idPlayCommandSuggestions:
		id := p.varint()
		s := Suggestions{Start: int(p.varint()), Length: int(p.varint())}
		for range p.count() {
			e := Suggestion{Text: p.str()}
			if p.bool() {
				e.Tooltip = componentText(p.nbt())
			}
			s.Entries = append(s.Entries, e)
		}
		if err := p.done("command suggestions"); err != nil {
			return err
		}
		c.mu.Lock()
		if answer, ok := c.asked[id]; ok {
			answer <- s
			delete(c.asked, id)
		}
		c.mu.Unlock()

	case idPlayPlayerChat:
		p.varint() // global index
		sender := p.uuid()
		p.varint() // index
		if p.bool() {
			p.skip(256) // signature
		}
		text := p.str()
		p.i64() // timestamp
		p.i64() // salt
		for range p.count() {
			if p.varint() == 0 {
				p.skip(256)
			}
		}
		if p.bool() {
			text = componentText(p.nbt())
		}
		// Filter mask; 2 is PARTIALLY_FILTERED, which carries a bit set.
		if p.varint() == 2 {
			for range p.count() {
				p.i64()
			}
		}
		name := p.boundName()
		if err := p.done("player chat"); err != nil {
			return err
		}
		c.addLine(Line{Kind: ChatLine, Sender: sender, Text: "<" + name + "> " + text})

	case idPlayDisguisedChat:
		text := componentText(p.nbt())
		name := p.boundName()
		if err := p.done("disguised chat"); err != nil {
			return err
		}
		c.addLine(Line{Kind: ChatLine, Text: "<" + name + "> " + text})

	case idPlaySetHealth:
		health := p.f32()
		p.varint()
		p.f32()
		if err := p.done("set health"); err != nil {
			return err
		}
		c.mu.Lock()
		c.health, c.healthKnown = health, true
		c.mu.Unlock()
	}

	for _, a := range answer {
		if err := a(); err != nil {
			return fmt.Errorf("answer packet 0x%02x: %w", id, err)
		}
	}
	return nil
}

func (c *Client) playerInfoUpdate(p *packetReader) error {
	type update struct {
		uuid, name       string
		added, listedSet bool
		listed           bool
	}
	// One bit per action, in the order of the actions' enum, which is also
	// the order of their fields in each entry.
	actions := p.u8()
	var updates []update
	for range p.count() {
		u := update{uuid: p.uuid()}
		if actions&0x01 != 0 { // ADD_PLAYER
			u.added = true
			u.name = p.str()
			for range p.count() {
				p.str()
				p.str()
				if p.bool() {
					p.str()
				}
			}
		}
		if actions&0x02 != 0 && p.bool() { // INITIALIZE_CHAT
			p.skip(16)
			p.i64()
			p.bytes()
			p.bytes()
		}
		if actions&0x04 != 0 { // UPDATE_GAME_MODE
			p.varint()
		}
		if actions&0x08 != 0 { // UPDATE_LISTED
			u.listedSet = true
			u.listed = p.bool()
		}
		if actions&0x10 != 0 { // UPDATE_LATENCY
			p.varint()
		}
		if actions&0x20 != 0 && p.bool() { // UPDATE_DISPLAY_NAME
			p.nbt()
		}
		if actions&0x40 != 0 { // UPDATE_LIST_ORDER
			p.varint()
		}
		if actions&0x80 != 0 { // UPDATE_HAT
			p.bool()
		}
		updates = append(updates, u)
	}
	if err := p.done("player info update"); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range updates {
		if _, known := c.tab[u.uuid]; u.added && !known {
			c.tab[u.uuid] = &tabEntry{name: u.name}
		}
		// The vanilla client ignores an update for an entry it never added.
		if e := c.tab[u.uuid]; e != nil && u.listedSet {
			e.listed = u.listed
		}
	}
	return nil
}

// packetReader reads a play packet's fields; the first error sticks and every
// later read returns a zero value.
type packetReader struct {
	r   *bytes.Reader
	err error
}

func (p *packetReader) fail(err error) {
	if p.err == nil {
		p.err = err
	}
}

// done reports a read error, or bytes left over, which mean the layout read
// here is not the server's.
func (p *packetReader) done(name string) error {
	if p.err != nil {
		return fmt.Errorf("read %s: %w", name, p.err)
	}
	if n := p.r.Len(); n > 0 {
		return fmt.Errorf("read %s: %d bytes left over", name, n)
	}
	return nil
}

func (p *packetReader) varint() int32 {
	if p.err != nil {
		return 0
	}
	v, err := mcproto.ReadVarInt(p.r)
	p.fail(err)
	return v
}

// count reads a collection's length; every element takes at least one byte.
func (p *packetReader) count() int {
	n := p.varint()
	if n < 0 || int(n) > p.r.Len() {
		p.fail(fmt.Errorf("a count of %d with %d bytes left", n, p.r.Len()))
		return 0
	}
	return int(n)
}

func (p *packetReader) skip(n int) {
	if p.err != nil {
		return
	}
	if n > p.r.Len() {
		p.fail(io.ErrUnexpectedEOF)
		return
	}
	_, err := p.r.Seek(int64(n), io.SeekCurrent)
	p.fail(err)
}

func (p *packetReader) fixed(n int) []byte {
	if p.err != nil {
		return make([]byte, n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(p.r, b)
	p.fail(err)
	return b
}

func (p *packetReader) u8() byte     { return p.fixed(1)[0] }
func (p *packetReader) bool() bool   { return p.u8() != 0 }
func (p *packetReader) i32() int32   { return int32(binary.BigEndian.Uint32(p.fixed(4))) }
func (p *packetReader) i64() int64   { return int64(binary.BigEndian.Uint64(p.fixed(8))) }
func (p *packetReader) uuid() string { return formatUUID(p.fixed(16)) }

func (p *packetReader) f32() float32 {
	return math.Float32frombits(binary.BigEndian.Uint32(p.fixed(4)))
}

func (p *packetReader) f64() float64 {
	return math.Float64frombits(binary.BigEndian.Uint64(p.fixed(8)))
}

func (p *packetReader) bytes() []byte {
	if p.err != nil {
		return nil
	}
	b, err := nextBytes(p.r)
	p.fail(err)
	return b
}

func (p *packetReader) str() string { return string(p.bytes()) }

func (p *packetReader) nbt() any {
	if p.err != nil {
		return nil
	}
	v, err := readNBT(p.r)
	p.fail(err)
	return v
}

// spawnInfo reads CommonPlayerSpawnInfo and returns its dimension.
func (p *packetReader) spawnInfo() string {
	p.varint() // dimension type
	dimension := p.str()
	p.i64()    // hashed seed
	p.varint() // game type
	p.varint() // previous game type, plus one
	p.bool()   // debug
	p.bool()   // flat
	if p.bool() {
		p.str() // last death: dimension
		p.i64() // and block position
	}
	p.varint() // portal cooldown
	p.varint() // sea level
	return dimension
}

// boundName reads a ChatType.Bound and returns the sender's name.
func (p *packetReader) boundName() string {
	if p.varint() == 0 {
		// A chat type sent inline: chat and narration decorations, each a
		// translation key, its parameters and a style.
		for range 2 {
			p.str()
			for range p.count() {
				p.varint()
			}
			p.nbt()
		}
	}
	name := componentText(p.nbt())
	if p.bool() {
		p.nbt() // target
	}
	return name
}
