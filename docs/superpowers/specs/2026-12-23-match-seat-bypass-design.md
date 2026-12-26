# A full match lets in the players a full server lets in

## Intent

A player with `spawnery.join.full.<group>` gets onto a server of that group
even when `enforcePlayableSlots` has made it full, and never takes a seat
there (`ServerGroup.spec.enforcePlayableSlots`, `LoginGate`). A match has no
such exception: `MatchHosts.seat` answers `FULL` once the match holds
`maxPlayers` seats, whoever asks. A consumer whose staff move into a player's
match to moderate it (a "jump to player" command, a report's "go to") finds
staff refused from exactly the rounds that are full. On a server that hosts
one round at a time, the same staff got in.

This design gives a match the server's rule: the same permission, for the
group of the match's server, lets the player into a full match, and the
player takes no seat in it.

## Goals

- `Target.match(id)` seats a player who holds
  `spawnery.join.full.<group of the match's server>` where the request is made
  even when the match has no free seat.
- Such a player takes no seat: they are not in `MatchInfo.players`, and they
  do not count against `maxPlayers`, for this request or anyone else's.
- A consumer changes nothing: the permission is read by the agent that sends
  the connect, as `LoginGate` reads it at the login.
- Every other refusal stands: a match that is `STARTING`, a server whose door
  is closed, a server shutting down, an unknown match, the server-wide cap of
  `MatchSeats.MAX_SEATS`.

## Non-goals

- `Target.game(name)`. It picks among open matches with a free seat; a player
  who never takes a seat has no reason to use it, and changing the pick is a
  separate decision.
- Whether the player plays or watches. The host plugin decides that, as it
  does for anyone who joins a `RUNNING` match.
- A new permission or a new API method. The permission and its meaning are
  the ones `enforcePlayableSlots` documents.
- Listing these players in `MatchInfo`. `Match#players()` on the host already
  names everyone on the server in the match.

## Anti-goals

- A player with the permission must never take the last seat of a match that
  still had one, nor make a match look full to the selector or to
  `Target.game`.
- An agent, operator or host older than this change must behave as today:
  the player is refused `FULL`, not seated half-way.

## Constraints

- Where the permission can be read: only where the player is connected. The
  host is not that place: a `SeatPlayer` arrives before the player does, and
  the operator has no permissions. The agent sending `ConnectRequest` is: a
  proxy agent always holds the player, a server agent holds them when the
  player is on that server.
- The agent channel's wire format is pinned by
  `internal/agentpb/testdata/agent.wire.golden`; added fields move the golden
  and take new numbers.
- Trust: the operator already lets any authenticated agent of the network move
  any player of it. A field in `ConnectRequest` that an agent sets is the same
  trust; the operator forwards it and does not check it.

## Approaches

**A. The requesting agent reads the permission and says so in the request
(chosen by Paul, 2026-12-23).** The agent that builds a `ConnectRequest` for
`Target.match` looks up the match's server in its mirror, takes that server's
group, and sets a flag when the player connected to it holds
`spawnery.join.full.<group>`. The operator copies the flag into the
`SeatPlayer` it sends; the host seats the player beyond the match's seats.
No consumer code changes, and the permission means what it means on a server.
It applies only where the agent holds the player, which for a proxy agent is
always.

**B. A switch in the Java API** (`Target.match(id)` with an "over full"
variant) that a plugin sets after its own check. More flexible, but adds API
surface and needs every consumer to change, and two permissions would decide
the same question.

## Decided

- **Approach A** (Paul, 2026-12-23).
- **The player takes no seat** (Paul, 2026-12-23), as on a server: they are
  absent from `MatchInfo.players` and do not count against `maxPlayers`,
  whether or not the match had room.

## Design

### Wire

- `ConnectRequest` gains a bool (working name `beyond_seats`): the player
  holds the full-bypass permission for the group of the target match's server.
  Meaningful only with `target.match`; the operator ignores it for every
  other target.
- `SeatPlayer` gains the same bool. The operator sets it from the request.
- `ReportedMatch` gains `repeated string beyond_seats`: the players holding
  such a place in the match, as UUID strings, sorted. `ReportedMatch.players`
  and `MatchState.players` keep meaning seats and never list them.

New field numbers; nothing renumbered or retyped. The golden moves.

### Requesting agent (common, both platforms)

`CloudConnector.askConnect` (or the `MirrorApi.connect` path before it) sets
the request flag for a `Target.Match` when:

1. the mirror knows the match and its server, and the server's group, and
2. a platform check says the player is connected here and holds
   `spawnery.join.full.<group>`.

The check is a function the platform passes in, false for a player not
connected to this agent. It asks whether the permission is **set and true**
for the player (Velocity: `getPermissionValue(node) == Tristate.TRUE`; Paper:
`isPermissionSet(node) && hasPermission(node)`), not plain `hasPermission`
(decided in writing this design). The agent registers no such node, so on Paper plain
`hasPermission` is true for every op, and on Velocity it is false; the strict
check gives both platforms one answer and keeps ops who never asked for it
seated. Whether a wildcard grant through a permissions plugin (`*`,
`spawnery.join.full.*`) sets it depends on that plugin reporting the node as
set; no run has checked one. `LoginGate` keeps its own check;
aligning it is a separate change. The permission string comes from
`LoginGate.permission(group)` or an equivalent moved to common, so the two
cannot drift.

A request for a player this agent does not hold carries no flag: a server
plugin asking for a player elsewhere, or a proxy plugin asking for a player
on another proxy, gets `FULL` for a full match as today (decided in writing this design).
Asking the proxy that holds the player would need a new round trip and is not
worth it while a consumer moves a player from where the player is. The docs
say where the permission is read.

### Operator

`seatInMatch` passes the flag into `askSeat` and on into `SeatPlayer`. The
match store keeps a match's `beyond_seats` beside its players. Wherever the
operator asks whether a match lists a player (`listsPlayer`: the closed-door
exemption, `HeldBefore`, a late grant), a player in `beyond_seats` counts as
listed. Wherever it counts seats (`len(m.Players)` against `MaxPlayers` in
`seatInGame`, the free-seat figures the open-matches decisions and the web
interface use), they do not count. One exception: a kept-open match that
holds only such players is not empty, so the open-matches decisions do not
end it as surplus under them (decided in writing this design).

Match groups cannot set `enforcePlayableSlots` (the CRD rejects it with
`spec.matches`), so today nothing reads the permission for a match group.
After this change it applies to every match group, with no per-group switch
(decided in writing this design; a switch would be a CRD field, and nothing asks for one).

### Host (Paper agent)

`MatchSeats` marks a seat as beyond the seats. A marked seat behaves as any
other in every respect but two: `seated(match)`, which the full check and the
report's `players` read, leaves it out, and the report lists it under
`beyond_seats`. Its pending lapse, the away time, rejoin, moves between
matches and release are unchanged.

In `MatchHosts.seat`, a flagged order skips the `maxPlayers` check and creates
or renews a marked seat. A player who already holds an ordinary seat in the
match keeps it as it is. A marked seat counts toward `MAX_SEATS`, which guards
the server's memory, not the match's size.

A marked seat still needs a login, and the server's `max-players`
(`spec.maxPlayers`) stays a hard limit: Paper refuses a login past it with
`KICK_FULL`, and no agent listener overrides that (`LoginGateListener` acts
only on a login Paper has allowed). A flagged order for a player not on this
server is therefore refused `FULL` once the players on the server, the
pending and away seats of other players and the ordinary seats the server's
live matches still have free reach `Bukkit.getMaxPlayers()`. An away seat is
a seated player who left and may rejoin inside the rejoin time; without it a
flagged player could take the last slot and the seated player coming back
would be refused as full. Likewise a free ordinary seat is bounded only by
its match's `maxPlayers`, so without counting it staff could take login
slots the match still needs, and the ordinary player granted that seat
would be kicked at login. A starting match counts too, as it will open its
seats. The check counts only the matches that run when the order comes: a
match opened later on that server brings seats nothing held back, so the room
a group leaves between `spec.maxPlayers` and its seats should cover every
match place, not only the running ones. A player already on the server
switches between its matches without a login and is not affected. Ordinary
orders are unchanged.

The mark is fixed for the life of the seat (decided in writing this design): an order
without the flag for a match where the player holds a marked seat renews it
and leaves it marked, and a marked seat taken back from a move returns marked
and needs no room, the way the move carries its other state. A player who
wants an ordinary seat leaves the match first.

Because the mark does not depend on room, a player with the permission who
joins a match to play is not in `MatchInfo.players` either. A host plugin
that builds teams or decides a start from `info().players` sees them only
through `Match#players()`. This is the consequence of the decision that they
take no seat, and the docs name it.

### Compatibility

| Requesting agent | Operator | Host agent | Result for a full match |
|---|---|---|---|
| old | any | any | `FULL`, as today |
| new | old | any | flag dropped by the old operator: `FULL` |
| new | new | old | `SeatPlayer` flag ignored: `FULL` |
| new | new | new | seated beyond the seats |

An old host never reports `beyond_seats`, so the new operator's counts are
today's.

## Release

A change in behaviour and in the wire format: a minor step of the release
number. `imageVersion` and `operatorVersion` both move; the chart follows the
operator.

## Docs

- `Target.match` javadoc and `ConnectRequest` comments: the exception.
- `MatchInfo.players` javadoc: players with the bypass are not listed.
- `docs/guides/scaling-and-boosts.md` and `docs/plugin-api/what-a-plugin-can-do.md`,
  where `spawnery.join.full.<group>` is explained: it now applies to a match
  joined by `Target.match` too, and must be granted where the request is made
  (on the proxy, for a request a proxy plugin sends).
- The matches guide, where it explains seats.

## Left to the builder

- Field names and numbers.
- Whether the permission helper moves to common or is duplicated with a
  source-reading agreement test.
- Where exactly in the operator the free-seat counts live and which of them
  need the new list.
- Test shape. Expected at least: the host seats a flagged player into a full
  match and leaves the report's `players` and the next unflagged order's
  fullness unchanged; the operator forwards the flag and treats
  `beyond_seats` as listed but not counted; the agent sets the flag only for a
  `Target.Match` and only with the permission for the match server's group;
  the e2e matches suite seats a player with the permission into a full match.
