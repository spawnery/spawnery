# Open matches kept by the operator

**Status:** design, 2026-12-20
**Builds on:** `2026-12-11-matches-design.md` (released in 0.41.0)

## 1. Why

A group with `spec.matches` hosts several rounds of a game on one server, but
a round only exists once somebody asks for it: a plugin or a command calls
`startMatch(game)`, the operator places it, and the host plugin opens it.
`Target.game` then sends players into an `OPEN` round with a free seat, and
fails when there is none.

So every network that wants players to find a round waiting has to write the
same piece of logic: watch the rounds of a game, and start the next one when
the open one fills up or begins. That logic needs the whole network's picture
(which rounds are open, how many seats they have left, where there is room),
which the operator already holds and no single server does. A network asked
for spawnery to do it: when a round starts, the next one should come by
itself.

## 2. Goals

- Per game, the operator keeps a number of rounds waiting for players,
  `openMatches`, without any plugin calling `startMatch`.
- A round stops counting as waiting when it begins (`running()`) or has no
  free seat; the operator then starts the next one.
- The rounds it starts are ordinary matches: same placement, limits, events
  and host plugin callbacks as a `startMatch`.
- Group sizing keeps working as it does: the waiting rounds take match places,
  and `spareMatches` keeps free places on top of them.

### Non-goals

- Matchmaking, queues, parties. Who plays with whom stays the caller's
  decision (the matches design's non-goal still holds); this only makes sure
  a round exists to be joined.
- Choosing a round's map or mode. A round the operator starts carries only
  the marker of §4.1; the host plugin decides what it hosts.
- Starting a round on demand when a `Target.game` connect finds none. With
  `openMatches` at least 1 there is one waiting; a burst larger than that
  waits for the next one like today.
- A separate idle timeout for waiting rounds. A waiting round with players
  lives until the game's `maxSeconds`, like any other.

### Anti-goals

- More rounds than asked for: a burst of reports, a slow server, an operator
  restart or a leader change must not leave a game with extra empty rounds
  for longer than it takes to notice them (§5.3).
- A host plugin that never opens its rounds must not make the operator start
  one round after another at full speed (§5.2).

## 3. The field

```yaml
spec:
  matches:
    perServer: 3
    spareMatches: 1
    games:
      - name: skyduel
        maxPlayers: 12
        maxSeconds: 6000
        openMatches: 1
```

`games[].openMatches` (int32, default 1, minimum 0, maximum 16): how many
rounds of this game the operator keeps waiting. 0 turns it off and leaves
starting to `startMatch`, as in 0.41.0.

The default is 1: a match group with no plugin that starts matches has no
round to join, which makes 0 a poor default. Release notes must say that a
group created on 0.41.x starts holding one waiting round per game after the
upgrade. A network whose plugin already starts rounds sets `openMatches: 0`,
or drops its own start logic. Its own open rounds do count, but the operator
sees a round go `RUNNING` or full within milliseconds and starts the next one
at once; a plugin starting its next round on the same signal comes right
after, so both are placed and the kept one ends as surplus: one wasted start
and end, with its world load, per round. With `maxMatches` the kept round also
takes a slot, so the plugin's own `startMatch` is refused at the ceiling, with
`maxMatches: 1` practically always.

Editing `openMatches` restarts no pod, like the other per-game fields
(`maxPlayers`, `maxMatches`, `maxSeconds`, `rejoinSeconds`). Lowering it, or
setting it to 0, ends the surplus rounds the operator itself started while
they are still empty (§5.3); rounds with players and rounds a plugin started
are never ended for this.

## 4. What counts as waiting

A match of the game counts as waiting when it is live in the operator's match
registry, its server is one `Target.game` could send a player to (registered
with the proxies, door open, not retiring or being deleted; an outdated
server counts, because `Target.game` picks it and placement uses it last
during a changeover), and either

- `STARTING`: placed or ordered, the host plugin has not opened it yet, or
- `OPEN` with at least one free seat: its seats, held ones included (the
  same count `Target.game` uses), are fewer than the match's own
  `maxPlayers`, which it took from the game when it started.

A `RUNNING` match and an `OPEN` match without a free seat do not count.
Neither does a match with an end order standing, whatever its reason:
`Target.game` passes over it, so it takes no player.

Two cases of an empty round the operator started (one with the marker and no
seat) are amended so that a roll is never held up by such a round:

- On a retiring, deleted or draining server it does not count, as above, and
  §5.3 ends it whatever the waiting count is. Without that it would hold its
  server until `maxSeconds`, or forever with `maxSeconds: 0`.
- On an outdated server it does not count towards starting while a current
  server of the group has a free match place. The operator then starts a
  replacement, which it places on current servers only, and §5.3 ends the
  outdated round once the replacement's server has taken it. Such a start
  may go one past `maxMatches`, since the round it replaces is still live
  until then; a start for a real shortfall keeps the ceiling. If no current
  server takes the
  replacement (no place, refused, unanswered), the placement wait of §5.1
  applies and nothing lands on an outdated server, so nothing is ended. With
  no free place on a current server the outdated round counts as before. The
  round still waits for players meanwhile, so it counts in the status and the
  game is not short for it.

A round with a seat, a round without the marker, and a `RUNNING` round are
never ended for either case.

### 4.1 The marker

A round the operator starts carries one attribute,
`spawnery.cloud/kept-open: "true"`. It travels in the start order and comes
back in every report, so the operator still knows its own rounds after a
restart, and the host plugin can read it from `MatchInfo.attributes` to tell
such a round from one it asked for. The `spawnery.cloud/` prefix becomes
reserved: a `startMatch` whose attributes name a key with that prefix is
refused as invalid. Nothing else about a round's attributes changes.

## 5. When the operator starts one

### 5.1 Topping up

For each game whose owning group (the one without `GameConflict`) sets
`openMatches > 0`, the operator compares the waiting count with
`openMatches` and starts the difference, one round at a time, through the
same path as a `startMatch` request: the same candidates and their order, up
to the same number of tries, `Reserve` with `perServer` and `maxMatches`.
It never exceeds `maxMatches`; a game at that ceiling simply has fewer
waiting rounds. The one exception is a round moved off an outdated server
(§4): during the move a game can briefly hold one round more than
`maxMatches`.

It looks again whenever the registry changes for that namespace (a report, a
start, an end; the existing matches-changed notification, which today goes
only to the state push and must reach this loop too) and on a periodic tick
as a safety net, every 10 s (builder's call within 5 to 30 s). The looks a
change sets off are at least 500 ms apart per namespace: changes inside that
gap are taken together in one look at its end, as the state push already
throttles the same notification. The 10 s tick looks at every namespace
regardless. It runs only on the leader, like the agent server.

At most one start per game is in flight at a time; the next comparison
happens after it is answered, refused, or timed out. This keeps a burst of
notifications from turning into several starts.

It does not start rounds for a group during the restart grace that already
holds back `startMatch` and `Target.game` (`awaitingReports`: until every
ready server of the group has reported, at most `phase.ReconnectGrace`,
45 s). A server that reports only after the grace can bring rounds the
operator did not know of; §5.3 ends the surplus.

When no server can take the round (no free place, every try refused), the
operator waits before trying that game again: 10 s, doubling up to 2 min,
reset by a successful start or by a registry change that frees a place.
Free places come from the group's normal sizing: with fewer than
`spareMatches` free places the group grows, and the new server's first
report is a registry change.

### 5.2 A host plugin that does not open

The agent ends a round that is still `STARTING` 60 s after its order
(`STARTING_LIMIT_MILLIS`, matches design §5.4); this design keeps that rule.
Without more, a host plugin that never opens would get a fresh round about
once a minute. So when a round carrying the marker leaves the registry while
still `STARTING`, the operator backs off that game: 1 min, doubling up to
15 min, reset as soon as one of its rounds reaches `OPEN`. Each such end is
an event (§7). Until that reset the condition keeps naming the host, also
while the next round is `STARTING` and so counts as waiting.

### 5.3 Surplus

When a game has more waiting rounds than `openMatches` (after a late report
following the restart grace, a leader change, or a lowered `openMatches`),
the operator ends the surplus among the rounds that carry the marker and have
no seat, with a new end reason `surplus`: rounds on outdated servers first,
then newest first. It never ends a round with a seat, or one without the
marker; if those alone exceed `openMatches`, the game stays above it until
they fill or start.

An empty marked round on a retiring, deleted or draining server (§4) is ended
the same way and for the same reason, whatever the waiting count, as long as
it is `STARTING` or `OPEN`.

A round whose start order is still unanswered is never picked, and it does
not count towards the surplus either: its start may still be given up, so a
replacement must be taken before the round it replaces can end. If such a
round would have been picked, the operator leaves the pick for a later look
and ends no older round in its place.

In normal operation `surplus` ends also come from a plugin that starts its
own rounds as well (§3), from a nearly full round whose last seat frees when
a held seat's rejoin window runs out after the next round was started, and
from a server whose door or registration flaps. In each of these the round
ended is one the operator has only just started.

## 6. Sizing

Nothing in the sizing rules changes. A waiting round takes a match place
like any other, so `spareMatches` free places are kept in addition to it.

Example: `perServer: 3`, `openMatches: 1`, `spareMatches: 1`, two rounds
running. Places taken: 2 running + 1 waiting = 3 of 3, free 0 < 1, so the
group grows to a second server, where the next waiting round can go when the
current one starts. With `spareMatches: 0` the group stays at one server
until a waiting round finds no place; the operator's start then fails, and
the next round waits for the group to grow by its slots or `minReplicas`.
The guide should show this trade-off.

An idle network keeps, per game with `openMatches: 1`, one empty round with
its worlds, and the servers `spareMatches` and `minReplicas` ask for. An
empty waiting round ends at `maxSeconds` like any other round, and the
operator starts the next.

## 7. What can be seen

- The Kubernetes Event of every start, on the match's Server as today, says
  when the operator started the round to keep one open.
- An event when a marked round ended while still `STARTING` (§5.2), and when
  a round is ended as surplus (§5.3).
- The group status gains a per-game list (it has only totals today):
  name, `openMatches`, waiting rounds. The builder decides how the agent-server
  loop hands its state to the ServerGroup reconciler.
- A condition when a game has been below `openMatches` for over 60 s, naming
  why: no free place, `maxMatches`, every try refused, or the host-not-opening
  backoff.
- A counter of rounds started this way per game; refusals stay in the
  existing `spawnery_match_orders_refused_total`; `surplus` joins the end
  reasons of the existing match metrics and events.
- `/cloud match list` needs no change; it may mark waiting rounds.

## 8. The host plugin

Nothing changes for the host plugin: a round the operator starts arrives
through `MatchHost.onStart` like any other, with the marker attribute, and is
expected to call `open()` once it can take players and `running()` when the
round begins. A plugin that never calls `running()` keeps its round counted
as waiting until it is full, and the operator starts the next one only then.
The guide must say this: a round that stays joinable all the way through is
how a network gets "the next round comes when this one is full" instead of
"when this one starts".

## 9. Wire and API

No change to the wire format: the operator starts rounds through the order
it already sends (`StartMatch`), the marker is an ordinary attribute, and the
end reason travels in `CloudEvent.reason`, a string. Only that field's
comment in `agent.proto`, which lists the end reasons, gains `surplus`; the
wire golden does not move. The Java API's documentation gains the reserved
prefix, the marker, and the `surplus` end reason where it lists end reasons.
Because that touches `agent/`, `imageVersion` moves with the release. The CRD
gains one optional field with a default and the group status a list, so this
is a minor release (0.42.0).

## 10. Tests

- The decision is a pure function (games, live matches with state, seats,
  marker and server eligibility, in-flight starts, backoff state, now →
  which game to start next, which rounds to end as surplus, and when to look
  again), with table tests for every rule in §4 and §5, the restart grace and
  both anti-goals.
- The agent-server side with fake server sessions: one start in flight per
  game, a refused start backs off, a report that frees a place resets the
  backoff, `maxMatches` caps, a `GameConflict` group starts nothing,
  `openMatches: 0` starts nothing and ends the marked empty rounds, a
  `startMatch` naming a `spawnery.cloud/` key is refused, a marked round
  ending in `STARTING` backs the game off.
- e2e (`make e2e-matches`): the stand-in host plugin gets a verb to set a
  round running. A group with `openMatches: 1` has a round without any
  `startMatch`; after it is set running a second one appears; a round filled
  with the plugin not calling running also leads to a second one; lowering
  to 0 ends the empty marked round.

## 11. Approaches considered

- **The operator keeps the rounds open (chosen).** It holds the registry
  with every round's state and seats, the placement, and the limits, and is
  the only place that sees the whole game across servers.
- **Each server's agent keeps its own rounds open.** No coordination across
  servers, so `openMatches` would mean per server and multiply with the
  group's size, and a server with no free place could not hand the round to
  another. Rejected.
- **A plugin on a lobby server does it.** This is what networks do today and
  what this design removes.

## 12. Left to the builder

- Where the loop lives (a runnable next to the agent server, using its
  placement code) and how the matches-changed notification reaches it.
- The exact tick, backoff steps and status field names within the bounds
  above.
- Whether waiting rounds are marked in `/cloud match list`.
