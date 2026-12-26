# What a plugin can do

The reads are covered in [Writing a plugin](index.md). These are the calls
that change something, and one that changes nothing in the cluster but tells
everybody else what this server is up to.

## Moving a player

```java
api.connect(player.getUniqueId(), Target.group("lobby"))
   .thenAccept(r -> getLogger().info("ordered: " + r.ordered() + " -> " + r.target()))
   .exceptionally(e -> { getLogger().warning("could not move them: " + e); return null; });
```

`Target.server(...)` says exactly where. `Target.group(...)` says "wherever
that group has room", and the group's `spec.routing.strategy` decides which
server: Spread picks the one with the most free playable seats, Fill the
fullest server below its playable slots. A server that has
[closed its door](#closing-this-server-to-new-players) is not picked unless the
player is already on it. The
operator makes the pick, which it can do better than you can: it compares
every backend's occupancy without racing the mirror. `Target.match(...)` and `Target.game(...)` send a player
into a match, see [Sending a player into a match](#sending-a-player-into-a-match).
They are the only way onto a server whose group hosts matches: a
`Target.server` naming such a server, or a `Target.group` naming its group, is
refused.

**It returns a `CompletionStage` on both platforms**, including the proxy where
it need not. Following the platform would make this synchronous on one side
and not the other, and moving a plugin between them would be a rewrite rather
than a recompile.

**`ordered` is not `moved`.** The proxy that carries the move does not wait on
Velocity's own future (blocking a network callback on a round trip to a
backend is a cost the agent cannot pay), so nothing in this system can tell you
the player arrived. If you need to know, read `player(uuid)` a moment later.

A failure is ordinary. A player who logged out between your call and the
operator reading it fails with `NOT_FOUND`; so does a target that is not
routable yet.

## Changing the fleet

Five calls write, and all are round trips through the operator on either
platform: nothing local can answer them. The first three are about the servers
a group already has and how many it tries for: `retire`, `boost` and
`stopBoosts`. The last two, further down, are about one player's private
server.

`retire(server)` asks one server to stop taking joins and empty out. **It is
not a stop.** Nobody is moved and nobody is kicked; the players on it finish in
their own time, and the server goes away once it is empty. Asking for a server
that is already retiring **fails**, on purpose: the operator distinguishes "you
retired it" from "somebody had already asked", and a caller that wants to treat
the second as success can do that far more safely than one that was never told.

On a server that holds a match when it is retired, the retirement waits for
the matches. The server stays `Ready` and in the proxies' table until its last
match has ended, or until the group's `spec.update.maxStaleSeconds` ends the
rest and drains it, and then empties like any other. Meanwhile it is given no new match, and
`Target.game(...)` passes over its open matches, but `Target.match(id)` still
seats players in them.

`unretire(server)` takes a retirement back while the server is still
retiring: it takes joins again and is held, so nothing automatic removes it
any more. It fails for a server that is already stopping or is not retiring.

`retire` also takes a proxy's name: the proxy is replaced, takes no new
connections and stops once empty.

`status()` and `status(target)` ask the operator how the network is doing and
answer with a `NetworkStatus`: CPU and memory per group against requests and
limits (`ResourceUsage`, which says how many pods it measured), each group's
lowest TPS (`GroupStatus`), and for a group or a single server or proxy its
members with TPS, MSPT, age and markers (`InstanceStatus`). TPS and MSPT are
`OptionalDouble`, empty where nothing was reported. `metricsAvailable()` is
false on a cluster without a metrics API. A target is looked up as a server
group, a proxy group, a server, then a proxy; an unknown one fails.
`InstanceStatus.matches()` counts a server's live matches, ordered ones
included, and `matchPlaces()` is its group's `perServer`; both are 0 for a
proxy and for a server whose group hosts no matches.

`ServerInfo.node()`, `ProxyInfo.node()` and `InstanceStatus.node()` name the
Kubernetes node the pod runs on, empty while it is not scheduled.
`ServerInfo.unschedulable()` says the scheduler has found no node for a
server's pod; [Waiting for room](../guides/on-demand-servers.md#waiting-for-room)
says what to do with that.

`boost(group, replicas, forHowLong)` adds capacity for a while, as a
`ScaleBoost` object rather than as an edit to the group. Pass `null` for the
operator's default of an hour.

**It adds to what a group tries for and never to what it may reach.** The
group's `maxReplicas` still binds, and a request for more than the ceiling
leaves is refused, not trimmed, so you get what you asked for or are told why
not. The operator also bounds how long you may ask for.
Boosts add rather than replace: two calls make two boosts, which is what makes
"somebody else already boosted this" a non-event rather than a race.

`stopBoosts(group)` ends all of them and reports how many there were. Zero is
an ordinary answer, not a failure.

**None of those can change what a group is.** A boost expires; a group that
needs to be permanently bigger needs its `ServerGroup` edited by a person, and
this API deliberately cannot do that: the operator holds no write on
`servergroups` at all. [Scaling and boosts](../guides/scaling-and-boosts.md)
is the same machinery seen from the cluster side.

`startServer(group, key)` asks for one player's private server: a member of a
group of type `OnDemand`, named `<group>-<key>`, whose world is a claim of its
own. It answers a `StartedServer`: the name, and whether it was already there
(a success, not a refusal). The stage completing says the server was
asked for and nothing about its being ready.
`startServer(group, key, options)` also chooses that member's memory, CPU and
heap through a `StartOptions`, within the bounds its group sets in
`spec.memberResources`; `StartedServer.resources()` and, on a proxy,
`ServerInfo.resources()` say what a member runs with
([choosing resources](../guides/on-demand-servers.md#choosing-resources-at-the-start)).

`stopServer(server)` **deletes a server.** The players on it are moved through
the proxies, the pod goes, and the world stays on its claim, where the next
`startServer` of the same key finds it. It is the only call here that deletes
a server, and what bounds it is the key check: a server that carries no key
(every one in an `Ephemeral` or `Persistent` group) is refused, so a mistyped
name cannot take down a lobby. Who may call is who may install a plugin in the
namespace, as for every call on this page; the group's `maxInstances` bounds how
many there can be.

`deleteServer(group, key)` **deletes a private server for good**: it stops the
member if it runs, as `stopServer` does, and deletes its world. It takes the
group and the key because a stopped member is nothing but its world. It reaches
on-demand members only, and the chart's admission policy holds the operator to
exactly those claims.

`restorePoints(group, key)` and `restoreWorld(group, key, generation)`
take a private server's world back to an older generation, for a group
whose worlds live in the object store and keep a history
([worlds in an object store](../guides/object-store-worlds.md#older-generations)).
The list is newest first, and its first entry is the world as it stands.
`settling()` says the world may still change, because the member runs, is
stopping, or its final upload has not finished: show it as being saved and
hold restores back until a later listing says false. `listRestorePoints`
returns the list alone. A
restore needs the member stopped and writes the old content as a new
generation, so it can itself be undone. Who may restore is your plugin's
decision; the operator asks nobody. Right after a stop the world's final
upload may still run, and the restore answers `UNAVAILABLE` until it is
done, so ask again a few seconds later. It answers the same while another
restore of that world runs, or while a restore whose operator died still holds
the world, which lasts until its lease goes stale after 10 minutes. Both
calls can take up to a minute to answer, so they time out after 75 seconds
instead of the usual ten. After a timeout you cannot tell whether the restore
happened. Asking again is safe: while the member has not run since, a
repeated restore answers with the generation the first one made.

Each fails with a reason. `startServer` says `REFUSED`, also for a group the
operator does not accept, `NOT_FOUND`, or `UNAVAILABLE` for a request that
succeeds once a server that is stopping has gone or the operator has judged a
group just created or edited. `stopServer` says `REFUSED` or `NOT_FOUND`, and `UNAVAILABLE` only when
the operator could not act at all just now. `restorePoints` and
`restoreWorld` say `NOT_FOUND`, `REFUSED`, or `UNAVAILABLE`, the last also
when the operator could not read the bucket just now. The
[private servers guide](../guides/on-demand-servers.md) has the table.

## Telling one run of a server from the next

`ServerInfo.incarnation()` is an opaque token that changes whenever the process
behind a name is replaced, and never otherwise. Compare it; never parse it.

The name cannot answer that on its own, and for one kind of server it never
will: an ephemeral server is named afresh every time, but a persistent one
keeps its name across every restart, because that name is the identity of its
world. Anything that remembers a server and later asks whether this is still
the one it meant (a rejoin, a queue, a scoreboard that outlives a
reconnect) compares this and not the name.

It is empty for a server whose pod the operator has not seen yet, which is a
server nobody is being sent to.

## Closing this server to new players

`acceptJoins(false)` stops the proxies sending anybody new here.
`acceptJoins(true)` undoes it.

The proxies pass over a closed server wherever they pick one themselves: at
login, when they rescue a player whose server dropped them, and when they move
players off a draining server. When every candidate is closed, that path ends
as it does with no server at all. A login is refused with Velocity's message
that there is no server available, or with the join-denied message when a join
permission turned the player away from the server they were headed for. A
dropped player is disconnected. A drained player stays on the draining server
until a target opens, which the proxy checks again at every resync (every 30
seconds), or until `spec.drain.timeoutSeconds` passes and the server stops with
them on it. The operator passes over it too when it picks a server of a group
for a plugin's `connect` to `Target.group`, unless the player is on it; with
every registered member closed and the player on none of them, that connect
fails with `UNAVAILABLE`, and the same request works once one of them opens
again. A
send that names this server, such as `Target.server` or a player's `/server`,
still lands here, which is how a spectator gets into a running round.

**It is not `retire`.** Retiring says the server is finished: it stops taking
joins, empties out, and is taken down once it is empty. This says only the
first of those, it says it for as long as you like, and you can take it back. A
round that has started is not a server that is going away, and asking for the
one when you mean the other reads as a decommissioning to everybody who looks
at it afterwards.

**Nobody is moved.** The players already here go on playing until they leave on
their own.

**The phase does not change.** A closed server is still `READY`, because the
phase is the operator's account of a server's lifecycle and shutting a door is
not a lifecycle event. `ServerInfo.registered()` stays true as well: the
server is still in the proxies' routing tables, which is what lets a send by
name reach it. The agents' network picture carries the closed door beside it,
and the proxies read it there; `ServerInfo` has no field for it, so a plugin
that picks a server itself does not see another server's door.

Your group notices: a closed server's empty seats stop counting as the group's
free capacity, so a group sized by spare slots builds a replacement rather than
sitting at its floor while every server in it has shut its door.

Refused on a proxy, which is not in anybody's routing table but is the routing
table. And like `announce`, it survives a reconnection without being called
again: the agent restates the last door state on every new session, because
the operator's default for a session it has never seen is open.

## Saying how many seats count

`playableSlots(n)` tells the operator how many of this server's seats count as
capacity, for as long as you do not change it. `playableSlots(0)` hands the
decision back to the group's `spec.playableSlots`.
When the group sets `enforcePlayableSlots`, the same number is also the door:
the server refuses logins past it, except for players with
`spawnery.join.full.<group>` (see
[scaling](../guides/scaling-and-boosts.md#making-the-playable-seats-a-door)).
The same permission lets a player into a full match by `Target.match(id)`,
read by the agent that sends the connect; see [sending a player into a
match](#sending-a-player-into-a-match).

```java
Spawnery.api().playableSlots(12);
```

**It asks nothing.** The value rides on the agent's periodic report, so there
is no stage to wait for and nothing to fail on the network; it reaches the
operator within one report interval and is restated on every new session.

**Nobody is turned away by it**, unless the group sets
`enforcePlayableSlots` (below). Players beyond the playable seats are still
admitted up to the server's limit. The server then counts as full: its group
builds another one, and a connect to the group prefers a server with room.

A figure above the server's slots counts as its slots. A negative one throws
`IllegalArgumentException`; on a proxy the call throws
`UnsupportedOperationException`. `ServerInfo.playableSlots()` reads back what
the operator resolved for any server.

## Saying what this server is doing

`announce(state, attributes)` publishes a short description of this server that
every other agent in the network reads back as `ServerInfo.state()` and
`ServerInfo.attributes()`.

**The cloud carries it and never reads it.** Nothing the operator decides looks
at a word of it: not where a player is sent, not when a server is replaced,
not how a group is sized. That is what makes it safe to put anything in, and
useless to put an instruction in.

**It is not `ServerInfo.phase()`.** The phase is the operator's account of a
server's lifecycle and no plugin can write it. This is the server's own account
of itself, and the two are meant to disagree: a server is `READY` from the
moment it can take players until it stops, and what is happening inside that
window is a question only the thing running there can answer. `/cloud info`
prints both, and prints yours after the word `says` so that an admin reading a
line where they disagree can tell which is which.

**Each call replaces the last one whole.** Attributes are not merged: publish
the whole description each time, which is also the only way an attribute can be
taken back. An empty announcement clears the description, and that is a
description like any other: a game that finished and said so does not come
back after a reconnect still claiming to be running.

The operator refuses rather than trims: at most 64 characters of state, at most
16 attributes, at most 64 and 256 characters of name and value. It refuses a
call from a proxy too, which has no per-instance record in the network picture
for a description to appear in. Each refusal says which.

You do not have to re-announce after a reconnection. The agent holds the last
description you published and re-publishes it on every new session, so an
operator that restarts does not leave a running game described as nothing.

### What a person wrote down about a group

`Group.attributes()` is the counterpart, and the difference is who writes it. A
server describes what it is doing right now; a group's attributes are written
by a person in the group's own definition (`spec.attributes` on a
`ServerGroup` or a `ProxyGroup`) and change when somebody edits that file.
Read them for what no server could tell you: which permission a group is
behind, which of several games it runs, whose it is.

The operator carries those too and reads none of them. They stop at the same
bounds, enforced by the API server rather than by the operator: sixteen
entries, names of at most 64 characters, values of at most 256.

### What a group is called

`Group.displayName()` is the one thing about a group that is written for a
person rather than for a plugin: what to print on a scoreboard, in a chat
message, as a key somebody will read later. A group's `name()` is a DNS label
(lowercase, no spaces), and a name people say out loud rarely is, so
`bingo-team` carries `Bingo-Team` here. It comes from `spec.displayName` on the
`ServerGroup` or `ProxyGroup`, at most 64 characters.

It is never empty. A group nobody has named is displayed by its own name, and
that substitution is the agent's, so you do not check which of the two you
got.

## Hearing what happened

`events()` hands back an `EventBus`, the same one every time, so a plugin may
hold it. `subscribe(listener)` returns an `AutoCloseable`. Close it on
disable, or the listener outlives your plugin in a classloader the platform is
trying to unload, which is the ordinary way a reload turns into a memory leak.
Closing twice is fine.

```java
try (AutoCloseable events = Spawnery.get().events().subscribe(e -> {
        if (e.warning()) {
            getLogger().warning(e.subject() + ": " + e.message());
        }
})) {
    // ...
}
```

**A feed and not a ledger.** An agent that was disconnected missed what
happened while it was gone, and nothing replays it: the network picture it
re-syncs on reconnect is the correction, and a better one than a replay would
be: it says what is true now rather than what was true in an order nobody was
watching. If you need a ledger, watch the objects.

**You get the facts, one per transition.** What a player sees in chat is a
collapsed summary (ten `Ready` transitions become one line), and you get the
ten. The `message` is the operator's own sentence, the same one `kubectl get
events` shows, so logging it puts you in agreement with whoever is reading the
cluster.

On a backend you get no events about on-demand groups or their members. Those
reach proxies only, as the network picture does.

**`kind` is a string and not an enum.** The operator's vocabulary gains values,
and an agent older than one has to show it rather than fail to parse the
message it arrived in. Match on the ones you know; pass the rest through.

A match's start and end arrive as `MatchStarted` and `MatchEnded`, one event
per match, and `warning()` is false for both. The `subject` is the match's
server, or its group when the server is gone. `match()` is the match's id, the
one `MatchInfo.id()` gives, and on `MatchEnded` `reason()` says why it ended:
`finished`, `ended by request`, `server lost`, `retired` or `surplus`.
`reason()` is empty on `MatchStarted`, and both are empty on every other kind
and on an event from an operator older than these fields. Each event prints a
line of its own in the chat feed of `/cloud events`, at `verbose` only. The
message reads `match skyduel-3 of skyduel started` and `match skyduel-3 of
skyduel ended: finished`. A match that was ordered and never
confirmed gets neither event, a match the operator took back after its own
restart gets no `MatchStarted`, and one that ended while no operator led gets
no `MatchEnded`. [Matches](../guides/matches.md#events) says
when each reason is given.

**Your listener runs on a network callback thread.** Do not block it and do not
touch the world from it. Hand the work to your platform's scheduler. A
listener that throws is dropped from the next dispatch rather than taking the
session down with it, but it is still your bug and nothing tells you twice.

## Running matches

A match is one game round that shares its server with others: a `skyduel`
round of eight players, say, on a server that carries four of them. A group
offers matches by listing games in `spec.matches`, and a plugin on either side
of the proxy can then ask for one.

```java
api.startMatch("skyduel", Map.of("map", "canyon"))
   .thenAccept(m -> getLogger().info("placed " + m.name() + " on " + m.server()));
```

`startMatch(game, attributes)` asks the operator to place a match on a server
of the group that lists the game. The stage completes with a `MatchInfo` in
`STARTING`, which nobody can join yet. It fails with `NOT_FOUND` for a game no
group lists, with `REFUSED` at the game's `maxMatches`, past the bounds
`announce` has for attributes, past 1024 bytes of attribute names and values
in all, or for an attribute name starting with `spawnery.cloud/`, which the
operator keeps for itself, and with `UNAVAILABLE` when no server can take a
match now. `endMatch(id)` ends a match wherever it runs; it takes the id, not
the name.

The operator can also start rounds itself, for a game whose `openMatches` is
above 0, which is the default. Such a round reaches `onStart` like one you
asked for and carries the attribute `spawnery.cloud/kept-open` with the value
`true`, which `match.info().attributes()` shows. Open it and call `running()`
as for any round.
[Rounds kept waiting](../guides/matches.md#rounds-kept-waiting) says when the
operator starts and ends them.

The operator sends the order to up to three servers of the group, passing over
one that filled up or lost its connection before its turn. Servers on the group's
current spec come before outdated ones, and within each the fullest comes
first, ties to the lowest server number, with a server that refused three
start orders in a row for heap last. A retiring server or one being deleted
is never asked. During a rolling update a start can therefore land on an
outdated server when no current one has room. That server then stays until
the match ends or the group's `spec.update.maxStaleSeconds` ends it.

The group keeps `spec.matches.spareMatches` match places free, one unless set,
and grows when they run out; it removes no server that runs a match for lack
of demand.
[Scaling on free slots](../guides/scaling-and-boosts.md#a-group-that-hosts-matches)
has the rules.

On the server, the plugin that runs the game registers with
`hostGame(game, host)`. Until one does, the server is given no match of that
game. Nor is it while another group owns the game, which `hostGame` does not
tell you: look for the `GameConflict` condition on your group.

```java
GameHosting hosting = Spawnery.api().hostGame("skyduel", new MatchHost() {
    public void onStart(Match match) { buildArena(match); match.open(); }
    public void onEnd(Match match) { tearDownArena(match); }
});
```

`onStart` and `onEnd` run on the global region, which on Paper is the main
thread. A match stays `STARTING` until the host calls `open()`, and the server ends one
that is still starting 60 seconds after it was ordered. It also ends every
match once the game's `maxSeconds` have passed, an hour unless the group says
otherwise. `running()` says the round has begun, and `end()` ends the match
from the host's side without a round trip. The operator learns of each from
the server's next report, and every agent's `matches()` shows it about a second
later.

**`onEnd` always follows `onStart`, except when the server stops.** A match
still live at shutdown gets no `onEnd`, so tear down what is left when your
plugin is disabled. A match that ends before the server gets to `onStart`, for
example one the operator gave up on, gets neither. Closing the handle
`hostGame` returned stops new matches of the game here; the ones already
running keep their host.

### Sending a player into a match

```java
api.connect(player.getUniqueId(), Target.game("skyduel"))
   .thenAccept(r -> getLogger().info("seated in " + r.match() + " on " + r.target()));
```

A player gets into a match through a **seat**, the record that they belong to
it. `connect` with `Target.match(id)` or `Target.game(name)` first asks the
match's server for a seat, and orders the move only after the server has
granted it, so nobody reaches the server ahead of their seat.
`ConnectResult.match()` says which match. As with every `connect`, `ordered`
does not mean the player has arrived. `connect` tells the player nothing, so
your plugin writes its own messages; the line a player reads after typing
`/cloud match join` is sent by the proxy, for that command only.

`Target.match(id)` joins that match while it is `OPEN` or `RUNNING`, which is
how a spectator or a returning player gets in. Asked again for a player who
holds a seat in it but is not on its server, it renews the wait: a seat whose
player left, or whose login the server has already let through, waits five
more minutes, and one whose player has not logged in yet 30 more seconds; a
seat keeps the rest of its time if that is longer.
`Target.game(name)` considers the game's `OPEN` matches with a free seat on a
server that is registered with the proxies, open to new players, and neither
retiring nor being deleted. It asks up to three of them, those with the most
players first and ties to the lowest match number, so rounds fill up one at a
time. A match whose server lost its connection before its turn is passed over
and not counted among the three. The operator starts no match for
a connect: with no open match that has room, the answer is `UNAVAILABLE`, and
starting one is your decision. A game with `openMatches` above 0 keeps rounds
waiting ahead of time, so a connect usually finds one; [Rounds kept
waiting](../guides/matches.md#rounds-kept-waiting) says when it does not.

A full match refuses `Target.match(id)` with `REFUSED`, except for a player
who holds `spawnery.join.full.<group>`, `<group>` being the group of the
match's server. The agent that sends the connect reads it, so a server
plugin's request carries it only for a player on that server and a proxy
plugin's only for a player on that proxy; grant it there. It must be set and
true for the player: on Paper an operator's default grant does not count.
Such a player is seated beyond the seats and takes none; see [who is in a
match](#who-is-in-a-match). `Target.game(name)` never applies it.

A player already on the match's server keeps their connection: the answer is
`ordered` all the same, and the proxy leaves the move undone. The operator's
picture of where a player is can be a few seconds old, so it never answers
`alreadyThere` for a match. When they are seated in another match there or in none, the
agent
[switches them inside the server](#switching-between-two-matches-on-one-server);
a seat in the match they already hold changes nothing.
A player has at most one seat on a server, so a seat in
another match there ends the first. A seat in a match on another server ends
once the player is seated: at once if they are away from that server, at their
quit if they are still on it.

A connect to a match fails with:

- `NOT_FOUND` for a player who is not on the network, a match the operator does
  not know or whose server no longer runs it, and a game no group lists. An
  operator older than these two targets answers them `NOT_FOUND` as well.
- `REFUSED` for a match named by id that is still starting, is full, or does
  not take players just now, and for one whose server is
  [closed to new players](#closing-this-server-to-new-players) with
  `acceptJoins(false)`, which gives no new seat.
- `UNAVAILABLE` when the match's server is not on the network just now or a
  new pod has replaced the one that ran it, has no agent connected, does not
  answer within 2.5 seconds, is shutting down, or refuses for a reason the
  operator does not know. For a game,
  `UNAVAILABLE` also means that no match meets the conditions above, that none
  of the up to three the operator asked could seat the player, or that the
  operator restarted less than 45 seconds ago and a server of the game's group
  has not reported its matches yet. Either target is `UNAVAILABLE` when the
  operator cannot read the network just now or runs no matches.

### Who is in a match

```java
GameHosting hosting = Spawnery.api().hostGame("skyduel", new MatchHost() {
    public void onStart(Match match) { buildArena(match); match.open(); }
    public void onEnd(Match match) { tearDownArena(match); }
    public void onJoin(Match match, UUID player) { putInArena(match, player); }
    public void onLeave(Match match, UUID player) { takeOutOfArena(match, player); }
});
```

`onJoin` comes once a seated player is on the server, after the platform's own
join. `onLeave` comes when they quit, before quit listeners at a higher
priority, and when they are
[switched to another match](#switching-between-two-matches-on-one-server) on
the same server. Both
run on the player's region. Players still in a match when it ends get no
`onLeave`; [when a match ends](#when-a-match-ends) says where they go.

Every login on a match host lands at the [holding world](#the-holding-world)'s
spawn, a player returning inside the rejoin time too, whatever position the
server saved for them. `onJoin` therefore puts every arrival where the match
wants them.

`Match.players()` names the players of the match who are on the server now.
`MatchInfo.players()`, in every agent's `matches()`, names every seat, also
one granted to a player who has not arrived yet and one whose player
disconnected inside the game's rejoin time. `matchOf(uuid)` on the server is
the match a player there is in, empty for one without a seat, one not on the
server and one whose match has ended, already while `onEnd` runs and
`players()` still lists them; it throws on a proxy.

A player let in by `spawnery.join.full.<group>` holds a seat marked beyond the
seats, whether or not the match had room: `Match.players()` names them once
they are on the server, `MatchInfo.players()` never does, and they count
against no `maxPlayers`. A plugin that builds teams or decides a start from
`info().players()` does not see them.

**A seat outlives a quit by the game's `rejoinSeconds`**, 60 unless the group
says otherwise. Inside that time the seat still counts against the game's
`maxPlayers`, the server lets the player in, and `onJoin` comes again. A player
whom a leaving proxy hands to another one comes back to the same match host on
their own, because the hand-off carries the server they were on, and the seat
check admits them. A client that reconnects by itself lands in the proxy's
fallback groups like any login, so send them back with `Target.match(id)`, which
also renews the waiting seat. With `rejoinSeconds: 0` the seat goes with the
quit, and the seat check turns away a player a leaving proxy hands over. A
seat granted to a player who is not on the server expires 30 seconds later
unless their login reaches the server by then; once the server has let the
login through, the seat waits five minutes from that moment for the join,
which a resource pack can stretch. It counts against `maxPlayers` until
then.

A plugin that sends a seated player back into the configuration phase with
`reenterConfiguration()` makes Paper fire a quit and then a join, so the host
hears `onLeave` and `onJoin` for a player who never left. Under
`rejoinSeconds: 0` that quit ends the seat, and the
[seat check](#the-seat-check) kicks the player when they come back.

### Switching between two matches on one server

A seat given to a player who is already on the server, in a match other than
the one they are in, is a switch: the client keeps its connection and sees a
teleport. A `connect` to such a match on the player's own server is one (its
move order the proxy leaves undone), and so is a seat for a player whose last match has
ended and who waits in the holding world. A seat in the match the player
already holds changes nothing.

Other plugins on the server keep state per player and drop it when the player
quits. The agent therefore replays the quit and the join that a move between
two servers would have caused. On the player's region, in this order:

1. `PlayerQuitEvent` goes to the listeners of every enabled plugin, in
   priority order, except the agent's own and those of the plugins named in
   `switchSkipPlugins`.
2. The host of the match the player leaves gets `onLeave`; from then on the
   player is in no match and sees nobody. A player whose last match has
   ended gets none.
3. The player is teleported to the holding world's spawn, unless they stand
   in the holding world already.
4. The seat changes, and the agent works out again who sees the player.
5. `PlayerJoinEvent` goes to the same listeners in the same way.
6. The new match's host gets `onJoin` and puts the player where the match
   wants them.

Steps 4 to 6 come once the teleport has completed. A teleport that fails, or
that another plugin cancels, is logged as a warning, and the switch goes on
from where the player stands.

`matchOf` answers the old match during the quit replay, or nothing if it has
ended, nothing from step 2 on, and the new match during the join replay. From
the order to step 4 the server and the network picture disagree:
`MatchInfo.players()` in every agent's `matches()` lists the player under the
new match from the order on, while `matchOf` and the old match's `players()`
name the old one until step 2 and neither match from then until step 4.

The replay differs from a real quit and join. The connection stays open, so a
plugin that reads it during the quit finds it live. The agent builds both
events and hands them to the listeners itself; they do not pass the server's
event bus, so the server sends no quit or join message and removes nobody from
the tab list. The quit carries the reason `DISCONNECTED` and no message, the
join no message, and a message a listener sets on either is never sent. Login
events are not replayed: `AsyncPlayerPreLoginEvent` carries a verdict nobody
could act on, and `PlayerLoginEvent` has been deprecated since Paper 1.21.7.
No other event of a real quit or join is replayed either,
`PlayerConnectionCloseEvent` for example. A plugin that loads a player's state
at login and drops it at quit therefore loses it at the replayed quit and does
not get it back; name it in `switchSkipPlugins`, or have it listen to the
match callbacks. A listener that throws is logged as a warning with its
plugin's name, and the listeners after it and the host still hear the switch.

The host plugin's own quit and join listeners hear the replay too. Nothing on
the event or in the agent's API marks it as replayed, so a listener cannot
tell it from a real quit or join. A host that eliminates a player or ends a
match from its quit listener does so at every switch; that work belongs in
`onLeave`. Other plugins can trip over the replay in three more ways:

- The quit and the join replay are a tick or two apart, with the teleport
  between them. A plugin that saves a player's data asynchronously at the quit
  and loads it at the join can read the data before its own save has written
  it. Name it in `switchSkipPlugins`, and it keeps what it holds through the
  switch.
- A join listener that teleports the player a tick later, to a spawn point for
  example, runs after the host's `onJoin` and takes the player away from where
  the match put them. Name it in `switchSkipPlugins`, and leave the placement
  to `onJoin`.
- A plugin that acts outward at a quit or a join, such as a chat bridge, a
  playtime counter or one that broadcasts its own join line, does so at every
  switch, and its broadcast reaches the players of every match on the server.
  Name it in `switchSkipPlugins`, or let the host do that work in `onLeave`
  and `onJoin`.

`spec.matches.switchSkipPlugins` names the plugins whose listeners hear
neither replay:

```yaml
spec:
  matches:
    games:
      - name: skyduel
        maxPlayers: 8
    switchSkipPlugins:
      - LuckPerms
      - ProtocolLib
```

It belongs to plugins that tie their state to the connection or set it up at
login: a permissions plugin, a protocol library, a version translator. A
name is what the server calls the plugin, `Plugin.getName()`: the `name` in
its `plugin.yml` with a space turned into `_` (read in the source of paper-api
26.3 build 271). Names are compared exactly, case included. When the list is
not empty, the agent logs it at startup, and once the server has loaded it
warns about every name that matches no loaded plugin. At that point a match
host also logs one line naming every enabled plugin other than the agent that
listens to `PlayerQuitEvent` or `PlayerJoinEvent` and is not on the list.
These are the plugins that hear the replay, and that line is the one to check
`switchSkipPlugins` against; with no such plugin there is no line. A plugin
that registers its listener after the server has loaded hears the replay too
and is not in that line. The
operator passes the list to the pods as `SPAWNERY_SWITCH_SKIP_PLUGINS`, so an
edit rolls the group.

LuckPerms needs the list. Measured on 2026-12-17 with LuckPerms 5.5.96 in
`make e2e-matches-luckperms`: without `switchSkipPlugins` a permission
granted through LuckPerms was gone right after a switch and still gone 5
seconds later, and another plugin's join listener that adds a permission
attachment failed, because LuckPerms' quit handler leaves the player a
placeholder permissible whose `addAttachment` returns null. With `LuckPerms`
on the list the permission
held right after the switch and 5 seconds later. No other third-party plugin
has heard a replay; see
[known issues](../reference/known-issues.md#the-switch-between-two-matches-has-run-with-luckperms-only).

The client sees the switch as a jump to the holding world and on into the new
match. `holdSwitches` gives any plugin on the server, not only the host, the
time to cover that with a screen of its own:

```java
SwitchHold holds = Spawnery.api().holdSwitches(player -> {
    showLoadingScreen(player);
    return Duration.ofMillis(500);
});
```

The function is called on the player's region before step 1 of every switch on
the server, also one out of the holding world after a match has ended, and not
for a player who arrives from another server. The switch then waits as long as
it answers, for the longest answer when several plugins hold, rounded up to a
tick and at most 5 seconds. Until then the player goes on playing in the old
match, and the seat in the new one is already taken. A longer answer is cut to
the 5 seconds with one warning, and a function that throws is logged as a
warning and not waited for. With no function registered, or for
`Duration.ZERO`, the switch does not wait. Close the handle when your plugin is
disabled.

After the hold the agent reads the seats again, so a held switch may not
happen: the player can quit or be seated back in the old match meanwhile, and
when the new match ends, they keep playing in the old one. If that one has
filled up by then, the hold ends at once and they go to the holding world.
Nothing tells the function, so let the screen end on its own as well as at the
replayed join. A switch ordered after the player was seated back calls the
function again.

A player who is dead when the seat is given is switched once they have
respawned; the agent looks once a second. Until then `matchOf` and the old
match's `players()` name the old match, while the network picture already
lists them under the new one, and the seat in the new match counts against
its `maxPlayers` with no bound: a player who stays on the death screen holds
it until they respawn or quit. A hold begins after the respawn. When
the new match has been torn down before the switch begins, and no hold was
running, nothing is replayed and the old match's host still hears `onLeave`; the player is then
taken to the holding world and sent on like any player without a seat, as step
4 of [when a match ends](#when-a-match-ends) describes. Every quit replay to
a player who stays is answered by a join replay:

- When the new match ends before step 6, the join replay still comes, without
  `onJoin`. The player holds no seat once the match is torn down and is then
  sent on like any player without one, as step 4 of
  [when a match ends](#when-a-match-ends) describes.
- A seat in a third match, ordered before the switch reaches step 4, changes
  where it ends. The other plugins hear one quit replay and one join replay,
  and only the third match's host gets `onJoin`.
- A seat back in the old match, ordered before the switch has begun, the wait
  for a dead player's respawn and a hold included, takes the move back: nothing is
  replayed, no callback comes, and the player is seated in the old match as
  before. When the old match has no free seat by then, the order is refused.
- A seat back in the old match, ordered once the switch has begun and before
  step 4, runs a full switch out of it and into it again: both replays,
  `onLeave` and then `onJoin` from the same host.

A player who disconnects in the middle of a switch, while the teleport is on
its way, hears no join replay and gets no `onJoin`. The other plugins then get
the real `PlayerQuitEvent` after the replayed one, and the seat in the new
match is kept for that match's rejoin time as after any quit.

### The seat check

A server whose group hosts matches refuses the login of a player without a
seat there. This seat check is separate from `acceptJoins`, which closes the
whole server to new players. The refusal is the translatable message `spawnery.join.seat`, with
the fallback text "This server is joined through a match." No permission
bypasses it: staff who want to watch a match join it by id like anybody else,
and the host plugin decides what they are. Another plugin on the server can
still override it, by allowing the login again at a later priority of the
pre-login event or by cancelling the kick at the join.

The seat check comes first, and a player with a seat must then still pass the
group's [join permission](../guides/join-permission.md). The proxies
never send anybody to such a group on their own. They pass over it in
`spec.routing.fallbackGroups`, at login and when they rescue a player, and in
the groups a drain names.

A second login of a player who is already on the server is let in. The first
session quits before the second joins, so the host hears `onLeave` and then
`onJoin`. Under `rejoinSeconds: 0` that quit ends the seat, and the second
login is turned away.

### The worlds of a match

```java
public void onStart(Match match) {
    World arena = new WorldCreator(match.worldName("arena"))
        .generator(new OneBlockGenerator())
        .createWorld();
    buildArena(arena);
    match.open();
}
```

`worldName(name)` returns the match's id, an underscore and `name`, for
example `6f1c…_arena`. The name is 1 to 32 characters of `a-z`, `0-9`, `_` and
`-`, starting with a letter or a digit, and the result is also the world's key
in the `minecraft` namespace. The world's folder is
`world/dimensions/minecraft/<name>`, inside the main world's folder, as for
every world on Minecraft 26.

The host plugin creates its worlds; the agent never does. Create them on the
global region, where `onStart` already runs: Canvas refuses `createWorld`
anywhere else ("Cannot create worlds off global tick"). Creating a world
blocks that thread while it generates. Measured on 2026-12-12/13 on an idle
server with view distance 4:

| World | Purpur 26.3 build 2661 | Canvas 26.3 build 991 |
|---|---|---|
| normal terrain | 0.66 to 1.08 s in a run of ten; the first one on the server 1.40 s | 0.71 to 1.26 s in a run of ten |
| nether | 0.37 s, once | 0.54 s, once |
| end | 0.17 s, once | 0.11 s, once |
| void generator | 31 to 44 ms in a run of ten | 20 to 44 ms in a run of ten |

A normal world with its nether and its end took 1.26 s on Purpur and 1.74 s on
Canvas, one set each. That stalls the server's main thread or global tick, so
a game that starts often uses void or pre-generated worlds.

`worldNames()` lists the match's worlds that are loaded now, sorted, from any
thread. `matchOfWorld(name)` on the server returns the live match a world
belongs to, empty for any other world and for one whose match has ended; it
throws on a proxy. It takes the name `worldName` gave. For a world created
under a key of your plugin's own namespace, pass `World.getKey().value()`; a
full key such as `minecraft:<id>_arena` finds nothing.

The agent turns a match world's autosave off as soon as the world exists.
That keeps chunks from being saved while the match runs. It does not keep the
folder unwritten: Purpur rewrites the world's small `data/*.dat` files, about
2 KB, at every autosave and at the unload, and Canvas writes some chunks when
it unloads the world, as [Canvas servers](../guides/canvas.md#match-worlds)
measures. The folder is deleted after the match all the same, and
a match host's working directory does not outlive its pod, so a game that
wants a result kept writes it elsewhere before the match ends.

**On a match host the prefix `<lowercase UUID>_` is reserved.** Every world
whose key value begins with a lowercase UUID and an underscore is taken for a
match world: its autosave goes off, and it is torn down by the sweep that runs
every 30 seconds once no match of that id is running. A folder named that way
that the server starts with, brought by the group's
[`extraFiles`](../guides/plugins-from-a-volume.md#files-from-a-volume) or by
the image, is deleted as the agent starts. Do not name a world of your own
that way, `<player uuid>_home` for example.

A host need not unload its worlds; the agent does it after `onEnd`.
`Bukkit.unloadWorld` works on Purpur and throws on Canvas, so a host that
unloads a world itself does so on Purpur only. A world-management plugin that
loads the worlds in its configuration at start creates a prefixed world listed
there on every start, and the sweep tears it down 30 seconds later, after the
generation has been paid; keep match worlds out of such a configuration. A
plugin that cancels `WorldUnloadEvent` for a match world keeps the agent
retrying: after 30 seconds of refusals it logs one warning ("could not unload
world … for 30 s") and from then on tries again every 30 seconds.

### Keeping a match's world

On a server whose group sets
[`spec.matches.attachWorldsOf`](../guides/matches.md#rounds-on-a-saved-world),
`attachWorld(key)` brings one saved world of that group to the server as a
directory. The server cannot load a world from there, so copy it into the
match's world before you create it, and back before you save:

```java
// executor is yours, for work that blocks.
api.attachWorld(key).thenAcceptAsync(saved -> {
    // A key nobody saved yet gives an empty directory.
    Path world = saved.directory().resolve("world");
    copyIfPresent(world, folderOf(match));
    onGlobalRegion(() -> startRound(match, saved));
}, executor);

// Later, with the match's worlds saved and nothing writing to them:
copy(folderOf(match), world);
saved.snapshot().thenRun(() -> logger.info("saved"));

// At the end, after the last snapshot:
saved.detach();
```

- **Nothing is saved without `snapshot()`**, not at `detach()` and not when
  the server stops or crashes. Only what the group's `storage.keep` lists is
  saved, in the layout of a member's `/data`.
- Write nothing below `directory()` until the snapshot's stage completes. By
  then the node has its own copy, and the upload outlives the server.
- Every stage completes on a thread of the agent, but a callback you add to a
  stage that is already complete runs on the thread that adds it, which may be
  the server's. Pass an executor to the `Async` methods for anything that
  blocks, and go back to the server's thread before touching the Bukkit API.
- `attachWorld` fails with an `IllegalStateException` starting with
  `UNAVAILABLE:` while a member or another server has the world, while an
  earlier upload of it still runs, and when the download failed; ask again
  later. The same goes for a server that has 8 worlds attached. `REFUSED:`
  means the key or the group's configuration is wrong, or that `storage.keep`
  leaves out [a file of the
  world](../guides/matches.md#rounds-on-a-saved-world).
- A failed `snapshot()` whose reason is a lost lease is final: somebody else
  has the world by now, so end the round.
- `detach()` completes when everything is uploaded and the world is free. With
  the bucket out of reach that takes until it is back, so do not hold up the
  match's end for it.
- After a restart of the server process every world it had attached is given
  back, and has to be attached again.

On a proxy `attachWorld` throws `UnsupportedOperationException`. Agents older
than 0.46.0 do not have it.

### When a match ends

Whoever ends a match, the server then works through these steps:

1. The match is `ENDED` and reported. It takes no new seat and leaves every
   agent's `matches()` about a second later.
2. `onEnd` runs on the global region. `players()` still lists the players
   present, they still see and hear each other, and `worldNames()` still lists
   the worlds. A teleport within one of the match's worlds still goes through.
3. The seats go. Everybody still seated, and everybody standing in one of the
   match's worlds, is sent to the holding world's spawn, except a player who
   by then holds a seat in another live match on this server: that match's
   host places them. No `onLeave` comes for them.
4. A player on the server without a seat is kicked with the translatable
   message `spawnery.match.ended`, fallback "Your match has ended.". The agent
   checks every player once a second and kicks no earlier than 5 seconds after
   it first saw them without a seat, then as soon as its own picture of the
   network shows, for every proxy group, a registered server with a free slot
   and an open door in a group without matches that the proxy group's
   `fallbackGroups` lists, and at the latest 30 seconds after it first saw
   them. A list that names no group of the server's picture is left out, and
   with none left room in any group without matches counts; [Matches: what
   the server keeps
   apart](../guides/matches.md#what-the-server-keeps-apart) has the rule. A
   player seated again in that time stays. The proxy turns the kick
   into a move to its `fallbackGroups`, passing over groups that host
   matches and servers whose door is closed, the way it rescues any kicked
   player; with nowhere to go it disconnects the player with "You were kicked
   from <server>: Your match has ended.".
5. The match's worlds are unloaded, the first attempt one to two seconds after
   step 3, and their folders deleted off the tick. An unload refused because
   somebody is still inside sends them out again and is retried every second;
   after 30 seconds of refusals the server logs a warning naming the world
   and the players inside, and tries again every 30 seconds. An unload whose
   answer has not come after 30 seconds is warned about once and tried again.

A host that wants its players somewhere else, in the next round or in another
group, sends them there before it ends the match or from `onEnd`. The 5
seconds of step 4 are for those sends: a `connect` that is still on its way
when the kick comes ends in a disconnect, so start none later than `onEnd`. A
seat in another match on this server, granted in that time, keeps the player
on the server. A teleport from another world into a world of a match that has
ended is cancelled. A world created under the match's name after the end goes
at the next 30-second sweep.

### The holding world

The server's main world is the holding world of a match host: the waiting room
between matches. Every login lands at its spawn, read at each login, so a
`/setworldspawn` on the running server moves it, and the respawn radius there
is 0. A player without a seat is checked
once a second and sent on by step 4 above. A seated player whom the host
leaves there stays there; that is the host's business.

In the holding world the agent cancels, at `LOWEST`, damage of every cause
(`/kill` included), hunger, breaking and placing blocks, buckets, breaking
hangings, interacting with blocks and items and with entities, dropping and
picking up items. A player who falls out of the world is put back at the spawn.
A portal there leads nowhere. A listener at a later priority may uncancel
any of these on purpose. A listener with `ignoreCancelled = true`, the usual
form for a hot-bar menu item, never sees a click in the holding world, because
`PlayerInteractEvent` counts as cancelled once its block use is denied; listen
without `ignoreCancelled` there, or uncancel first.

### What players of different matches see and hear

Two players see each other, in the world and in the tab list, only when both
are seated in the same match and present, and neither stands in the holding
world. The agent hides the others with `hidePlayer` under its own name, so a
`showPlayer` by another plugin does not lift its hide, and it shows again only
pairs it hid itself; a player another plugin made invisible by default stays
invisible. One call lifts every plugin's hide at once,
`Entity.setVisibleByDefault`: the agent hides such a pair again on the
viewer's next tick. Entering or leaving the holding world counts at once on
Purpur and within a second on Canvas. On Canvas two players of one match also
see each other only while they stand in the same world, in the tab list as
well, because Canvas cannot show a player across two worlds; see
[Canvas servers](../guides/canvas.md#match-worlds).

Chat reaches the sender's match only. The agent takes every player outside it
off the viewers of `AsyncChatEvent` and leaves the console and other audiences;
a player without a seat reaches only themselves. Seated players of one match
who wait in the holding world hear each other but do not see each other.
`/me` typed by a player, and `/minecraft:me`, is cancelled and sent by the
agent as the same emote line to the sender's match and the console.
`/teammsg` and `/tm` go only to the members of the sender's scoreboard team
who are in the sender's match, with the vanilla team lines. A player without
the command's permission and a team message from a player without a team are
left to the server, which refuses them. Death
and advancement messages go to the dying or advancing player's match, as far
as the world's game rules allow, and death messages follow the scoreboard
team's death message visibility within the match; the console gets one where
the server would have broadcast it. An empty death message is
sent to nobody. Join and quit messages are cleared. Purpur's
`death-message-only-broadcast-to-affected-player` and
`advancement-only-broadcast-to-affected-player` are not read. `/msg` to a
player of another match fails, because a player the sender cannot see is not
found; that is read from the server's code, not measured.

These are not filtered, and are yours to handle:

- `/say`, the console's `/me`, and a `/me` or team message run inside another
  command such as `execute … run me`; each needs operator rights. A `/me`
  reached through an alias in `commands.yml`. All of these reach every player
  on the server.
- A `me`, `teammsg` or `tm` command another plugin registers, which sends
  wherever that plugin sends.
- A plugin that uncancels the chat event at `MONITOR`, or adds viewers after
  `HIGHEST`. Viewers can be added but not replaced.
- A chat plugin that cancels the event and sends its own lines, and a plugin
  that broadcasts with `Bukkit.broadcast` or to every online player.
- An audience that forwards to several others is kept whole; one that wraps a
  single player is judged by that player.
- A `MONITOR` listener that sets a join, quit, death or advancement message
  again, which brings back the server-wide broadcast. Send such lines to
  `Match.players()` yourself.

### Respawn and portals

A player who dies in a world of their own match and would respawn outside the
match, in a bed elsewhere or in the holding world, respawns at the spawn of the
world they died in. Any respawn point inside the match is kept, one the host
set included, and every other death respawn is left alone. A player without a
seat whose bed lies in a running match's world respawns there and is sent on
by the way out. Leaving an end is a respawn as well, with a narrower rule
described below: it keeps a respawn point only inside the end's own set of
worlds, not anywhere in the match.

A seated player who quits while dead and returns inside the rejoin time joins
dead. `onJoin` comes, but a teleport does nothing for a dead player, and the
agent forgot the death at the quit, so the respawn that follows is left where
the server puts it, the holding world's spawn unless the player has a bed or
an anchor set, with the seat kept. A host therefore places its seated
players again when they respawn, in `PlayerPostRespawnEvent` for example.

A portal stays inside its match. In a world named `worldName(base)`, a nether
portal leads to `worldName(base + "_nether")` and back, an end portal to
`worldName(base + "_the_end")`. The end's exit keeps a respawn point in the
same set, a bed in the base world for example, and otherwise leads to the base
world's spawn, even from a bed in another set of the same match. A portal
whose target is not loaded, belongs to another set, is being torn down or
belongs to a match that is not live leads nowhere, and so do
a nether portal in the end and an end portal in the nether. Leaving an end
whose base world is not loaded respawns the player at the end's own spawn;
leaving one whose base world is being torn down or belongs to a match that is
not live keeps the respawn the server proposes, a bed or the holding world's
spawn. A match is live from the
moment its server accepts the start, before `onStart`, so portals built in
`onStart` work at once. A portal in a world outside every match that the
server or another plugin points into a match's world leads nowhere as well,
and on Paper and Purpur a plugin that redirects a match world's nether portal
after the agent, to anything but the sibling world, gets the traversal
cancelled. Mobs follow the same rule. End gateways stay in their world. Other portals in
worlds that belong to no match stay vanilla.

On Purpur the agent builds vanilla's end platform wherever something arrives
in a match's end through an end portal, because Paper builds it only in the
server's own end: obsidian at x 98 to 102, y 48, z −2 to 2, and air in the
three layers above. Whatever the game put there is overwritten on every
arrival. Measured on 2026-12-13 with Purpur 26.3 build 2661 and a void end,
running a line-for-line Java port of the agent's platform code inside the
measurement plugin, since the agent admits nobody without an operator: the
first arrival, a
player, changed 27 blocks, three of them blocks placed there beforehand, and a
pig arriving after it landed on the same platform. Canvas builds the platform
itself.

A few things follow from the rule. A match's end needs a spawn that stands on
something, since a player leaving it whose base world is gone respawns there,
and an entity sent into it without coordinates arrives there. A world named
`worldName("nether")` or `worldName("the_end")` is read as a sibling of a base
with no name, so its portals lead nowhere. A group that hosts matches keeps
`allow-end` and `allow-nether` on: with `allow-end` off a match's end portals
do nothing on either server, and with `allow-nether` off its nether portals do
nothing on Canvas. On Purpur the nether link may keep working without
`allow-nether`; that is read from the server's code and not measured. Also not
measured: where a mob leaving a match's end lands on Canvas, and portals taken
in a vehicle or with passengers.

### Worlds from a datapack

A world created at runtime takes its terrain from the world preset its
`WorldType` names. A datapack that overrides a preset therefore gives that
terrain to every world created with it: with `minecraft:amplified` overridden,
`new WorldCreator(name).type(WorldType.AMPLIFIED)` generates the datapack's
terrain, while `NORMAL` worlds on the same server stay vanilla. The datapack
has to be server-wide, in the main world's `datapacks/` through
[`extraFiles`](../guides/plugins-from-a-volume.md#files-from-a-volume); one in
a runtime world's own `datapacks/` folder is ignored. Every game on the
server then loses that preset's vanilla meaning, which is the reason to give a
game that needs such terrain a match group of its own. A dimension the
datapack defines exists once, as a world loaded at startup, and cannot be
created again per match. It is no match's world: it is not reset between the
matches a server hosts, and no portal of a match leads into it. Measured on
Purpur 26.3 build 2661 and Canvas 26.3 build 991 on 2026-12-12/13, with a
datapack that put solid ground below y 100.

### What the agent listens to for matches

On a server whose group lists no games none of these is registered. Besides
them the agent listens on every server to `ServerLoadEvent` at `MONITOR`, and,
in a group with a join permission or enforced playable slots, to the login
check's `PlayerLoginEvent`, `PlayerJoinEvent`, `PlayerQuitEvent` and
`PlayerConnectionCloseEvent`.

| Event | Priority | What the agent does |
|---|---|---|
| `AsyncPlayerPreLoginEvent` | `HIGH` | refuses a login without a seat (the seat check) |
| `AsyncPlayerSpawnLocationEvent` | `LOWEST` | sets the login position to the holding world's spawn |
| `AsyncPlayerSpawnLocationEvent` (Canvas) | `MONITOR` | leaves the event alone; moves Canvas's joining mark of the player to the world they spawn in, so that world can be unloaded later |
| `PlayerJoinEvent` | `LOWEST` | takes up the seat, or kicks a player whose seat has gone |
| `PlayerJoinEvent` | `HIGHEST` | clears the join message |
| `PlayerJoinEvent` | `MONITOR` | calls `onJoin`, starts the once-a-second check, works out who sees the player |
| `PlayerQuitEvent` | `LOWEST` | calls `onLeave` and keeps the seat for the rejoin time |
| `PlayerQuitEvent` | `HIGHEST` | clears the quit message |
| `PlayerQuitEvent` | `MONITOR` | reads only: forgets the player's checks |
| `EntityDamageEvent`, `FoodLevelChangeEvent`, `BlockBreakEvent`, `BlockPlaceEvent`, `PlayerBucketEmptyEvent`, `PlayerBucketFillEvent`, `HangingBreakByEntityEvent`, `PlayerInteractEvent`, `PlayerInteractEntityEvent`, `PlayerDropItemEvent`, `EntityPickupItemEvent` | `LOWEST` | cancels them in the holding world |
| `WorldInitEvent`, `WorldLoadEvent` | `MONITOR` | turns a match world's autosave off |
| `WorldUnloadEvent` (Paper, Purpur), `WorldUnloadAsyncEvent` (Canvas) | `MONITOR`, ignoring cancelled | reads only: drops the world from `worldNames()` |
| `PlayerTeleportEvent` (Paper, Purpur), `EntityTeleportAsyncEvent` (Canvas, players only) | `HIGHEST`, ignoring cancelled | cancels a teleport from another world into a world of a match that is not running |
| `PlayerChangedWorldEvent` | `MONITOR` | reads only: whether the player is in the holding world |
| `PlayerShowEntityEvent` | `MONITOR` | hides again, on the viewer's next tick, a pair it holds hidden |
| `AsyncChatEvent` | `HIGHEST`, ignoring cancelled | removes viewers outside the sender's match |
| `PlayerCommandPreprocessEvent` | `HIGHEST`, ignoring cancelled | cancels `/me` and a team message and sends them inside the sender's match |
| `PlayerDeathEvent` | `HIGHEST`, ignoring cancelled | takes the death message and sends it to the match; keeps it on the death screen |
| `PlayerDeathEvent` | `MONITOR`, ignoring cancelled | reads only: the world the player died in |
| `PlayerAdvancementDoneEvent` | `HIGHEST` | takes the message and sends it to the match |
| `PlayerRespawnEvent` (Paper, Purpur), `PlayerRespawnAsyncEvent` (Canvas) | `HIGHEST` | changes only a location that would leave the match after a death, or the set on leaving an end |
| `EntityPortalReadyEvent`, `PlayerPortalEvent`, `EntityPortalEvent` (Paper, Purpur) | `HIGHEST`, ignoring cancelled | sends the traversal to the sibling world or cancels it |
| `EntityPortalAsyncEvent` (Canvas) | `HIGHEST`, ignoring cancelled | the same |

Visibility changes fire `PlayerHideEntityEvent` and `PlayerShowEntityEvent`
for other plugins.

## What is not here yet

Methods will be **added** to `SpawneryApi`, never changed: plugins consume this
interface and do not implement it, so an addition breaks no caller.
