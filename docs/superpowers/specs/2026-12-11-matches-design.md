# Many matches on one server

**Status:** design, approved 2026-12-11
**Date:** 2026-12-11

## 1. What this operator cannot do today

A round of a small game lasts a few minutes and holds a dozen players. Today
every such round needs a server of its own: a pod, a JVM, a start that takes
longer than some rounds do. A network that runs many short rounds pays for
that in memory and in waiting.

The alternative is to run many rounds inside one Paper process, each in its
own worlds, with its own players, invisible to the others. Networks that do
this today run a second control plane beside their cloud: a service that hands
rounds to servers, a proxy plugin that sends players to a round, a server
plugin that keeps rounds apart, and a library games compile against. This
design moves all four roles into spawnery, so that such a network needs
nothing beside it.

Three things stand in the way today:

- **The server is the smallest thing the operator knows.** Scaling counts
  seats, routing picks a server, a drain empties a server. None of them can
  see that one server holds eight rounds, three of which are full.
- **A player is sent to a server, never to a place on it.** `connect` takes a
  server or a group. Which round a player belongs to once they arrive is
  nobody's knowledge.
- **Nothing keeps two rounds in one process apart.** Players see each other,
  chat reaches everybody, and worlds share one namespace.

## 2. Goals

- A plugin registers as the host of a game and is told when to set up and
  tear down a match of it.
- Any plugin, on a proxy or a server, can ask for a match of a game, list
  the matches of the network, and send a player into one.
- The operator decides which server hosts a match, and sizes a group by free
  match places as well as by free seats.
- A server on its way out takes no new match and waits for the ones it has.
- Inside a server, a match has its own worlds, and its players neither see
  nor hear the players of other matches.
- A player moving between two matches on the same server stays connected.

### Non-goals

- Matchmaking, queues and parties. Who plays with whom is the caller's
  decision; this design carries it out.
- Keeping a match's worlds after it ends. A match is thrown away.
- Moving a running match to another server.
- A Kubernetes object per match (§4).

### What would make this a failure

- A match's world surviving its match, on any path, including a crash.
- A player ending up in a match nobody sent them to.
- An installation without match groups noticing any of this.

## 3. Words

**Instance** already means a server or a proxy in this API
(`InstanceStatus`), and **lease** means the operator's leader lease. Neither
is used here.

- A **game** is a name, such as `skyduel`. It is what a plugin registers as
  host of, and what a group lists.
- A **match** is one run of a game: on one server, with its own worlds and
  players, from its start to its end.
- A **match place** is room for one match on a server.
- A **seat** is the operator's record that a player belongs to a match.
- The **holding world** is the server's own default world. Nobody plays
  there; a player is in it only between matches.

## 4. Approaches

**A. The match is state in the operator, with no object in etcd (chosen).**
A group says it hosts matches. A match is asked for over the agent channel
the way an on-demand server is, the operator places it and sends the order
down, and the server reports what it is running. What matches exist is held
in memory and rebuilt from the servers' reports, the way player counts are.

**B. A `Match` custom resource.** Visible to `kubectl`, declarable in git.
But a match lives for minutes and changes state several times, so every
round is a handful of etcd writes, for an object nobody will ever write by
hand. This operator keeps short-lived state out of etcd on purpose ("the CR
status is for observers, not for the control loop"), and a game pod cannot
create the object anyway: it would still ask over the agent channel.

**C. Building blocks only.** The operator learns nothing but "this server
also answers to these names", and the agents work out placement among
themselves. It is the smallest change to the operator, and it leaves out the
part that is hard to build elsewhere: sizing a group by matches and holding a
server until its matches are over.

A was chosen on 2026-12-11. It fits how this operator is built: registries in
memory, status for observers, requests over the channel.

## 5. The shape

### 5.1 A group that hosts matches

`ServerGroupSpec` gains `matches`, allowed for type `Ephemeral` only:

```yaml
spec:
  type: Ephemeral
  maxPlayers: 120
  scaling:
    minReplicas: 1
    maxReplicas: 10
    spareSlots: 20
  matches:
    perServer: 8
    spareMatches: 3
    minFreeHeap: 512Mi
    games:
      - name: skyduel
        maxPlayers: 12
      - name: tower
        maxPlayers: 16
        maxMatches: 20
    switchSkipPlugins:
      - LuckPerms
```

- `perServer` (required, minimum 1): how many matches one server carries at
  once.
- `spareMatches` (default 1, minimum 0): how many free match places the
  group keeps on servers that can take a match.
- `minFreeHeap` (optional quantity): a server whose reported free heap is
  below it refuses a new match (§5.4).
- `games` (required, at least one, names unique): what this group may host.
  `maxPlayers` (required) is the seats of one match. `maxMatches` (optional)
  is a ceiling on live matches of that game. `maxSeconds` (default 3600, 0
  for none) is how long a match may live before its server ends it.
  `rejoinSeconds` (default 60, 0 for none) is how long a seat outlives a
  quit (§5.5).
- `switchSkipPlugins` (optional): §5.8.

A game name is a DNS label of at most 40 characters, so that
`<game>-<number>` is a readable name everywhere a server name is. One group
may list several games. **A game belongs to one group of a network.** No
admission rule can compare two objects, so the operator enforces it: when
two groups list the same game, the older group keeps it, and the younger one
carries a `GameConflict` condition naming the game and hosts no match of it.
That keeps a game's seats and ceilings in one place.

`maxSeconds` exists because a match that never ends would hold its server
through every rollout and every scale-down (§5.6). A game that really runs
longer raises it.

`spec.maxPlayers` keeps its meaning: the most players the server takes, over
all its matches. `spec.playableSlots` and `spec.enforcePlayableSlots` are not
allowed together with `matches`, because the door of such a server is the
seat (§5.5) and the seats that count are the matches'.

### 5.2 What a match is

A match has:

- an **id**, a UUID the operator mints. It is what requests name, and what
  prefixes the match's worlds;
- a **name**, `<game>-<number>`. The number is the lowest one no live match
  of that game holds, the rule server numbers already follow. A name is
  reused after its match is gone; an id never is;
- its **game**, its **server**, and **attributes** the caller set at the
  start (a map, for a map name, a mode, an owner);
- a **state**: `starting`, `open`, `running`, `ended`;
- its **players** and the game's `maxPlayers`.

The states mean what they mean for routing:

| State | Who sets it | Joined by game | Joined by match |
| --- | --- | --- | --- |
| `starting` | the operator, at placement | no | no |
| `open` | the host plugin | yes, while seats are free | yes |
| `running` | the host plugin | no | yes |
| `ended` | the host plugin, an end request, or the loss of the server | no | no |

Joining a `running` match by its id is allowed on purpose: that is how a
spectator or a returning player gets in. The host plugin is told about every
arrival and decides what the player is. The owner has not decided this; it
is the designer's call. Closing it later means refusing seats for `running`
matches in one place (§5.5).

A match never leaves `ended`, and nothing about it is kept afterwards except
a cloud event.

### 5.3 Who knows what

The server is the truth about its matches. It reports, in one message that
carries the whole picture every time:

- the games its plugins have registered as host of;
- every match it runs: id, name, game, state, attributes, and the players
  seated in it.

It sends this when anything in it changes and with every periodic report,
and restates it on every new session.

The operator holds a registry of matches per namespace in memory, next to
the player counts in `internal/agent`. After an operator restart the registry
is empty until the servers report, and then it is whole again. A start or a
connect for a game is `UNAVAILABLE` until every server of the game's group
that is Ready, Retiring or Draining has reported once to this operator
process (a server on its way out takes no new match but may still run
some), or until the reconnect
grace (`phase.ReconnectGrace`) has passed since it started, whichever comes
first. A server that reports later than that may hold a name the operator
has handed out again in the meantime. That is tolerated: the id is the
identity, and the name is for people.

A server whose pod is gone has no matches. They leave the registry when the
operator learns of the loss, and each produces an `ended` event with the
reason `server lost`. A server whose session is merely interrupted keeps its
matches in the registry until the session's own deadline declares it gone.

Both agent kinds see matches in their network picture: `NetworkState` gains
the list. A lobby needs it to show what can be joined, and a proxy to route.
Matches on servers a backend's picture leaves out are left out with them.

### 5.4 Starting and placing a match

`startMatch(game, attributes)` is a round trip on the agent channel, from
either agent kind. The operator:

1. refuses a game no group lists (`NOT_FOUND`), and a start beyond the
   game's `maxMatches` (`REFUSED`);
2. picks a server of the game's group: Ready, registered, not asked to
   retire, not stale, door open, hosting the game according to its own
   report, with a free match place.
   Among those it takes the one with the most matches, then the lowest
   number, so that servers fill up one after another and the rest can empty;
3. mints the id and the number and sends the order down;
4. waits for the server's answer. The server accepts, or refuses with a
   reason: the game's host is not registered after all, free heap is below
   `minFreeHeap`, or the server is shutting down;
5. on a refusal tries the next candidate, at most three in one request. With
   no candidate left the answer is `UNAVAILABLE`, which a caller may repeat,
   and the group's sizing has by then seen the shortage (§5.6).

The answer carries the match as the operator placed it, in state `starting`.
The match becomes joinable when the host plugin says `open`, which the caller
sees in its network picture. A start that the caller never sees answered
(stream renewal) is not repeated by the agent; an orphan `starting` match
that nobody opens is ended by the server after 60 seconds.

Free heap is `heap_max - heap_used` as the server measures it at the moment
of the order. The figure moves with every garbage collection, so the guard
catches a server that is plainly out of memory and little else. The server
applies it, because only the server has a current figure.

`endMatch(id)` works from anywhere. The operator sends the order to the
match's server; the server runs the teardown (§5.7). The host plugin ends
its own match locally, without a round trip.

### 5.5 Sending a player to a match

`Target` gains two forms: `Target.match(id)` and `Target.game(name)`.
`connect(player, Target.game(...))` lets the operator pick: the `open` match
of that game with free seats and the most players, so matches fill up. With
none, the answer is `UNAVAILABLE`; starting one is the caller's decision.

A connect to a match is two steps, in this order:

1. The operator records the **seat** and sends it to the match's server. The
   server answers: seated, or refused (the match is gone, ended, or full by
   the server's own count).
2. If the player is not on that server, the operator orders the proxies to
   move them there, the way `connect` to a server does today. If they are,
   nothing is ordered: the server has already switched them (§5.8).

Because the seat is acknowledged before the move is ordered, a player never
arrives ahead of it. A seat that nobody takes up expires on the server after
five minutes, the bound `PendingSeats` already uses, and counts against the
match's seats until then.

**A seat outlives a quit by `rejoinSeconds`.** A client that drops, and a
player whom a leaving proxy transfers to another proxy, both come back as a
fresh login to the same server. If the seat went with the quit, every proxy
rollout would empty the running matches. So the host is told `onLeave` at
the quit, the seat stays for `rejoinSeconds` and still counts against the
match, and a login inside that time is admitted and produces `onJoin` again.
After it the seat is gone. A seat also ends when its player is seated
elsewhere, and when the match ends.

**The seat is the door.** A match-hosting server refuses the login of a
player it holds no seat for, with a translatable message, the way the login
gate refuses a full server. That is what keeps a player who types `/server`
or falls back through the proxy out of the holding world. For the same
reason:

- `connect` to the *group* of a match host, or to one of its servers by
  name, is `REFUSED`, with a sentence saying it is joined by match or game;
- the Velocity agent skips a match-hosting group wherever it picks a group
  unasked: in a `ProxyGroup`'s `fallbackGroups` at login and at rescue, and
  in the groups a drain names. It knows the group from its network picture.
  Nothing is filtered in the proxy's pod, so listing such a group rolls no
  proxy, and a proxy older than this still meets the door on the server.

There is no bypass. Staff who want to watch a match join it by id like
anybody else, and the host plugin decides what they are.

### 5.6 Sizing, retiring and rolling a match host

**Sizing.** The slot rule stays as it is. A second rule runs beside it: the
group wants `spareMatches` free match places on servers that could take a
match now. The group's size is the larger of what the two rules ask for,
inside `minReplicas` and `maxReplicas`. A server whose last three orders
were refused for heap counts as having no free place until one is accepted,
so a group of exhausted servers grows instead of sitting still.

**Surplus.** For lack of demand, only a server without a live match is
removed, after the stabilization window, as only an empty server is today.
A server with matches is retired for the reasons an occupied server is
retired today, a ceiling or a pin below the current size, and then the one
with the fewest matches goes first.

**Retiring.** Today a server asked to retire leaves the proxies' table at
once, and a match that still needs players would be stranded. For a match
host the rule in `internal/phase` changes: while it has a live match it
stays Ready and registered, takes no new match, and its `open` matches are
no longer offered by game but stay joinable by id. When its last match has
ended it retires the way an empty server does. `registered` keeps its
meaning for plugins: the proxies can send somebody there.

What bounds the wait is the matches' own `maxSeconds`, since every match
ends by then. `spec.update.maxStaleSeconds`, where set, is the shorter
leash it already is: when it runs out, the operator ends the remaining
matches by order, their players go to the fallback groups, and the server
retires.

**Rolling.** A stale match host is retired by the same rule. `WhenEmpty`
reads "empty" as "no match", not "no player".

**`endRound` and `acceptJoins`** keep working for the server as a whole. A
closed door means no new match and no new seat.

### 5.7 Inside the server: what a match isolates

The Paper agent does this for every match-hosting server, so that no game
plugin has to.

- **Worlds.** A match's worlds are named `<match id>_<name>`. The API hands
  out the name; the plugin creates the world with the platform's own calls.
  The agent recognises the prefix and, for such a world, turns autosave off.
  When the match ends, the agent moves anybody still in its worlds to the
  holding world, unloads the worlds without saving and deletes their
  folders. At startup it deletes every folder that carries a match prefix,
  because no match outlives its process. Every 30 seconds it does the same
  for a loaded world whose match is not live.
- **Portals.** `<id>_<name>`, `<id>_<name>_nether` and `<id>_<name>_the_end`
  are one set. A portal leads only to a world of the same set that already
  exists; otherwise it leads nowhere.
- **Players.** Two players see each other only when they are seated in the
  same match. The agent enforces that whenever a seat changes and whenever
  another plugin shows a player. Players in the holding world see nobody.
- **Messages.** Chat, death messages and advancement messages reach the
  sender's match only. Join and quit messages are suppressed.
- **Respawn.** A respawn that would leave the player's match lands at the
  spawn of the match world they died in.
- **The holding world.** No damage, no building, no interaction, a fixed
  spawn. A player seated in a live match who is found there for longer than
  the switch takes is the host plugin's concern; a player with no seat, which
  happens only after a match ended under them, is moved to the fallback
  groups and, failing that for 30 seconds, kicked.

The agent declares Folia support, and all of this runs on the region the
player or the world belongs to. **Whether a regionized server can load and
unload a world at runtime is not known here and has to be measured** on the
Canvas image before stage 4 is planned in detail; upstream Folia is not
expected to. If it cannot, a match group needs a Paper or Purpur image, the
guide says so, and `hostGame` fails on such a server with that sentence.

**Teardown** of a match, in order: the state becomes `ended` and is
reported; the host plugin's `onEnd` runs; players still seated lose their
seat and go to the holding world, from where the operator moves them to the
fallback groups; worlds are unloaded and deleted. A plugin that wants its
players somewhere specific sends them there before it ends the match.

### 5.8 Switching matches without reconnecting

A player who is on server S and is seated in another match on S is switched
inside the process. The client keeps its connection and sees a teleport.

Other plugins on the server keep state per player and clear it when the
player quits. For them the agent replays the two events a real switch would
have produced. On the player's region, in order:

1. `PlayerQuitEvent` is delivered to the listeners of every enabled plugin,
   in priority order, except the agent's own and those of the plugins named
   in `switchSkipPlugins`;
2. the old match's host gets `onLeave`;
3. the player is teleported to the holding world;
4. the seat changes and visibility is recomputed;
5. `PlayerJoinEvent` is delivered the same way;
6. the new match's host gets `onJoin`, and puts the player where they
   belong.

The events are constructed by the agent and handed to the listeners
directly; they do not pass through the server's event bus, so the server
itself does not act on them.

This is a replay, and it differs from a real quit in two ways. The
connection stays open, so a plugin that reads the connection during quit
sees a live one. Login events are not
replayed: `AsyncPlayerPreLoginEvent` carries a verdict nobody could honour,
and `PlayerLoginEvent` has been deprecated since Paper 1.21.7. A plugin that
keys on either has to listen for the match callbacks instead.

`switchSkipPlugins` names plugins whose listeners must not see the replay,
typically those that tie state to the connection itself: a permissions
plugin, a protocol library, a version translator. It is a list of plugin
names as `plugin.yml` declares them. The operator carries it to the agent in
the server's environment; like every change to the pod, an edit rolls the
group.

A player arriving from another server joins for real, and the agent seats
them from the acknowledged seat before `PlayerJoinEvent` fires, so `onJoin`
follows the real join. Leaving the server is a real quit, with `onLeave`
before it; what becomes of the seat is §5.5.

### 5.9 The plugin API

`spawnery-api` has no platform types and gains none: a world is handed out
as a name, a player as a UUID.

Everywhere:

```java
List<MatchInfo> matches();
Optional<MatchInfo> match(String id);
CompletionStage<MatchInfo> startMatch(String game, Map<String, String> attributes);
CompletionStage<Void> endMatch(String id);
// Target.match(id), Target.game(name) for connect
```

`MatchInfo` is a record: id, name, game, number, server, state, players,
maxPlayers, attributes.

On a server:

```java
AutoCloseable hostGame(String game, MatchHost host);
Optional<Match> matchOf(UUID player);
Optional<Match> matchOfWorld(String worldName);

interface MatchHost {
    void onStart(Match match);
    void onEnd(Match match);
    default void onJoin(Match match, UUID player) {}
    default void onLeave(Match match, UUID player) {}
}

interface Match {
    MatchInfo info();
    void open();
    void running();
    void end();
    String worldName(String name);
    List<String> worldNames();
    List<UUID> players();
}
```

`hostGame` throws on a proxy and on a server whose group does not list the
game. `onStart` and `onEnd` run on the global region, `onJoin` and `onLeave`
on the player's. Closing the handle stops new matches of that game from
being accepted here; running ones go on.

For developing a game without a cluster, the existing unavailable-API path
stays as it is; a local stand-in host is not part of this design.

### 5.10 Commands, events, observability

- `/cloud match list [game]`, `start <game>`, `end <match>`,
  `join <match|game>`, `send <match> <players…>`, beside the existing
  `/cloud` commands and under the same permission scheme. A match is named
  by its name or its id.
- Cloud events for a match started and a match ended, with the reason
  (`finished`, `ended by request`, `server lost`, `retired`).
- `ServerGroupStatus` gains `matches` and `freeMatchPlaces`, for observers.
- Metrics: live matches by group, game and state; starts refused, by reason.
  No label carries a match id or a player.
- `/cloud status` shows a server's matches against `perServer`.

## 6. On the wire

All additions; no number is reused and no type changes. The golden wire file
moves.

- `ServerMessage` gains `MatchReport` (hosted games, every match with its
  seated players) and `MatchOutcome` / `SeatOutcome` (answers to orders).
- `OperatorToServer` gains `StartMatch`, `EndMatch` and `SeatPlayer`, each
  with an id the answer echoes, the pattern `ExecuteCommand` uses.
- `CloudRequest` / `CloudResponse` gain `StartMatchRequest` and
  `EndMatchRequest` and their results.
- `ConnectRequest.target` gains `match` and `game`.
- `NetworkState` gains `matches`, and `GroupState` the games a group lists
  with their seats.

An agent older than this ignores the orders, and a server that never sends a
`MatchReport` hosts nothing, so it is never a candidate. An operator older
than this answers the new requests as unknown, which the agent turns into a
failed stage.

## 7. What does not change

- A group without `spec.matches` behaves exactly as before, and its servers
  take logins as before.
- No RBAC grant is added. The operator writes no new kind of object.
- A game pod still holds no Kubernetes credentials.
- The pod hash moves only for groups that set `matches`, and no proxy rolls.
- A server that hosts no match retires exactly as before; the changed rule
  in `internal/phase` asks first whether the server has a live match.

## 8. Version

A minor step: new CRD fields, new requests, new API methods, and a decision
the operator makes differently for groups that opt in. `operatorVersion`,
`imageVersion` and the chart move together.

## 9. Order of work

The plan should cut this into stages that can each be released:

1. The CRD fields, the wire, the registry, `startMatch` / `endMatch`, the
   network picture and the read side of the API, with a host that does
   nothing but report.
2. Seats, `connect` to a match or game, the login door.
3. Sizing, surplus, retiring and rolling by matches.
4. Isolation in the Paper agent (§5.7).
5. The in-process switch (§5.8).
6. Commands, events, status, metrics, documentation.

## 10. Left to the builder

- Where the match registry lives among the `internal` packages, and whether
  it shares a type with the player-count registry.
- The exact messages and field numbers.
- How "three refused orders" is counted and reset.
- The text and keys of the translatable refusals.
- Whether `switchSkipPlugins` reaches the agent as an environment variable
  or through the group's ConfigMap; the first is assumed above.

## 11. Out of scope

- Keeping or snapshotting match worlds.
- Weights per game (a match of one game costing more places than another).
- Matchmaking, queues, parties, statistics.
- Moving a network off a system it runs today. That belongs to the network.
