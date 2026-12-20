# Matches: several game rounds on one server

A match is one round of a game that shares its server with other rounds: a
`skyduel` round of eight players, say, on a server that carries four of them.
A group offers matches by listing games in `spec.matches`. A plugin on its
servers runs the game, and anything that can reach the plugin API, or a
moderator with `/cloud match`, starts matches and sends players into them.
The operator places each match on a server, keeps the group large enough for
the next ones, and records when each starts and ends.

This page is for whoever runs the network. What a game plugin has to do is in
[Running matches](../plugin-api/what-a-plugin-can-do.md#running-matches).

Here is a group that hosts two games. It joins the Network of
`config/samples/network.yaml`:

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: ServerGroup
metadata:
  name: arena
  namespace: minecraft
spec:
  networkRef:
    name: production
  type: Ephemeral
  software:
    type: purpur
    version: "26.3"
  maxPlayers: 32
  scaling:
    minReplicas: 1
    maxReplicas: 10
    spareSlots: 0
  update:
    maxStaleSeconds: 1800
  matches:
    perServer: 4
    spareMatches: 2
    minFreeHeap: 1Gi
    games:
      - name: skyduel
        maxPlayers: 8
        maxSeconds: 1200
      - name: tower
        maxPlayers: 4
        maxMatches: 20
    switchSkipPlugins:
      - LuckPerms
```

Each server carries up to four matches, and the group keeps two match places
free for the next starts. `spareSlots: 0` leaves the sizing to those places;
the free-slots rule still runs beside them, and the larger of the two wins.
`spec.maxPlayers` stays the limit of the whole server, so it must be at least
each game's `maxPlayers`. A match of `skyduel` ends after 20 minutes at the
latest, one of `tower` after the default hour, and no more than 20 matches of
`tower` run at once. A server refuses a new match while its free heap is
below `minFreeHeap`. `maxStaleSeconds` is there for rolling updates, below.

`spec.matches` is for ephemeral groups only, and it cannot be combined with
`playableSlots` or `enforcePlayableSlots`, because a match's seats are its
game's `maxPlayers`. A game belongs to one group of a network: when two
groups list it, the older keeps it and the younger shows the `GameConflict`
condition. Every field is in the
[custom resource reference](../reference/crds.md#servergroup).

The servers also need the plugin that runs the games, from
[a volume](plugins-from-a-volume.md) or in an image of your own. Until it calls `hostGame` for a game, the
server is given no match of it. While no `Ready`, registered server of the
group hosts a game it lists, the group's `GamesHosted` condition is `False`
and names that game, which is how a plugin that is missing or failed to load
shows.

## Sizing

Each server has `perServer` places, less the matches it runs or has been
ordered, and the group grows when fewer than `spareMatches` are free. It
removes no server that runs a match for lack of demand, and a server whose
last three start orders were refused for heap counts no place until it
accepts one. A server counts its places whether or not its plugin hosts the
group's games, so a group whose plugin failed to load stays sized while its
starts are refused, and `GamesHosted` says so. The `ServerCreated` event names
the rules each new server was created for, and `ScalingLimited` names each
rule the ceiling holds short. [A group that hosts
matches](scaling-and-boosts.md#a-group-that-hosts-matches) has the arithmetic,
the condition's states and the rules for pins and `maxReplicas`.

## Rolling and retiring

A server retired while it runs a match, by a rolling update, a pin or
`/cloud retire`, stays `Ready` and registered, takes no new match and enters
`Retiring` once its last match has ended. `spec.update.maxStaleSeconds`,
counted from the retirement, ends the matches still running and drains the
server. Without it a game with `maxSeconds: 0` keeps the server, and a rolling
update with it, waiting without bound. `WhenEmpty` reads empty as "no match".
A host the operator has no match report of, after an operator restart, is
held as holding matches for 45 seconds, and one whose agent connects later
than that until its match report or for one report interval after it
connected, so a retiring host is not taken down on its players alone.
[Rolling a group](updates-and-drain.md#retiring-is-not-draining-and-the-difference-is-the-whole-point)
says how the soft drain works.

## The switch and `switchSkipPlugins`

A player moved between two matches of one server keeps the connection, and
the agent replays the quit and the join that a move between two servers would
have caused, to every plugin's listeners. A plugin that sets up a player's
state at login and drops it at quit loses that state at the replay; permission
plugins, protocol libraries and version translators are the usual ones. Name
them in `switchSkipPlugins`, by the name the server gives the plugin, and
their listeners hear no replay. An edit rolls the group.

LuckPerms is one of them. Measured on 2026-12-17 with LuckPerms 5.5.96 in
`make e2e-matches-luckperms`: without `switchSkipPlugins` a player's
LuckPerms permissions were gone right after a switch and still gone 5
seconds later; with `LuckPerms` on the list they were kept. [Switching between
two matches](../plugin-api/what-a-plugin-can-do.md#switching-between-two-matches-on-one-server)
lists the six steps, and [known
issues](../reference/known-issues.md#the-switch-between-two-matches-has-run-with-luckperms-only)
what has not been tried.

A switch for a player who is dead waits until they respawn, checked once a
second. Until then the player holds the seat in the new match with no bound,
so a player who stays on the death screen keeps it counting against the
match's `maxPlayers` until they respawn or quit. A seat back in the match the
player is still in, ordered before the switch has begun, takes the move back:
no replay, no `onLeave` and no `onJoin`.

## What the server keeps apart

The agent on a match host keeps the matches of one server apart: players of
different matches do not see each other or each other's chat, death and
advancement messages, each match has worlds of its own, and every login waits
in a holding world, where nothing can be broken, until it has a seat. `/me`
typed by a player goes to the sender's match only, and `/teammsg` to the
members of the sender's team who play in the sender's match. On Canvas two
players of one match see each other only while they stand in the same world.
[What players of different matches see and
hear](../plugin-api/what-a-plugin-can-do.md#what-players-of-different-matches-see-and-hear)
has the full list, and [`/say` and a few other
paths](../reference/known-issues.md#say-and-a-few-other-paths-reach-players-of-every-match)
what still reaches every match.

A player whose match ends is kicked for the proxy to move them to its
`fallbackGroups`. The agent waits 5 seconds after it first sees the player
without a seat, then kicks as soon as its picture of the network shows room
for every proxy group with a proxy that is Ready, still holds players, or
has not reported to the operator lately, such as a starting one, in that
proxy group's own `fallbackGroups`: a registered server with a free slot and
an open door, in a listed group that hosts no matches. A
proxy group scaled to zero counts until its last proxy holds nobody. It does
not know which proxy the player is on, so a player can wait for room behind
another proxy group's list. After 30 seconds it kicks in any case, and a
proxy with nowhere to go then disconnects the player.
A list that names no group of the server's picture, such as one of on-demand
groups only, is left out of the judgement; with no list left, and from an
operator that sends no lists, room in any group without matches counts. The
proxies pass over a server whose door is closed whenever they pick a server
themselves, the move of a kicked player included; [Closing this server to new
players](../plugin-api/what-a-plugin-can-do.md#closing-this-server-to-new-players)
has the rule.

## The `/cloud match` commands

Servers and proxies both have them. Each node below is granted on its own,
like the [other `/cloud` nodes](cloud-command.md#the-nine-nodes), and any one
of them makes `/cloud` visible:

| Command | Node |
|---|---|
| `/cloud match list [game]` | `spawnery.cloud.read` |
| `/cloud match join <match\|game>` | `spawnery.cloud.match.join` |
| `/cloud match start <game>` | `spawnery.cloud.match.manage` |
| `/cloud match end <match>` | `spawnery.cloud.match.manage` |
| `/cloud match send <match> <players…>` | `spawnery.cloud.match.manage` |

`join` moves only the player who types it, so it can be given to every
player of a lobby, within the limit below. `manage` starts and ends matches
and moves other players.

A match is named by its name, such as `skyduel-3`, or by its id, and either
must be typed exactly: a prefix names nothing. `end` and `send` answer a
name that matches nothing with `no match named …` and send no request.

The agent lists and resolves names from its own picture of the network,
which follows the operator by a moment, so right after a start the new name
can be unknown for a second. In the first e2e run on 2026-12-13,
`cloud match list` typed in the same second as the answer to a start printed
`0 matches`. Names are reused: a new match of a game takes the lowest free
number, so `end skyduel-1` typed twice can end the next `skyduel-1`, and a
`send` to a name that has moved on seats players in another match. A plugin
that ends matches or seats players uses the id, which is never reused; once
the match is gone, `endMatch` and a connect to it fail with `NOT_FOUND`.

**`list`** shows every live match of the network, or those of one game: its
name, game, state, server and players against its seats. It reads the agent's
picture of the network and asks nobody.

**`start <game>`** asks the operator for a match of that game with no
attributes. The answer comes as soon as a server has taken the order, while
the match is still `starting`: `skyduel-3 is starting on arena-x7k2`. It can
be joined once the game plugin there opens it. A refusal names the reason,
such as the game's `maxMatches` or no server with room.

**`end <match>`** ends the match on its server and answers once the server has
done so.

**`join <match|game>`** seats the sender in that match, or in an open match of
that game with a free seat, and moves them to its server. A word that names
no live match is taken as a game, and one that names no game of the network
either is answered `no match or game named …` without a request. An agent
that has no picture of the network yet knows no games and sends the word as
a game. `join` starts no match: with no open match that has room, the answer
says so. It works for players only; from the console it answers that only a
player can join and points to `send`. Its completion offers match and game
names to a sender who holds only the `join` node. The answer `you are seated
in skyduel-3` comes from the proxy once the player is on the match's server,
and a move that fails is answered `could not join skyduel-3: the move to
arena-x7k2 did not happen`, often after Velocity's own line about the failed
connect. A player already on that server hears the same line from the proxy
at once, without being moved. While any proxy of the network runs an agent
that cannot send the line, the server the player typed on sends it when the
operator answers, and the line is lost when the move takes the player away
first. The player hears nothing when the proxy holding them is between two
streams to the operator as the move is ordered, or when its stream is
renewed with the move still queued: the move is lost with it.

**`send <match> <players…>`** seats each named player in the match and moves
them, at most eight names per command. A name typed twice counts once, a
player who is not online is named as such and skipped, and the answer says how
many names it left out past the eighth. Each player gets a line of their own
as their seat is granted or refused.

Each `join`, and each name a `send` seats, is one request on the budget of
the pod it is typed on, which that pod's plugins share: a server may make 8
requests back to back and gets one back each second, a proxy 32 and four a
second. A player typing `join` once a second would keep a lobby's queue
plugin from starting and filling matches, so the agent lets each player have
one `join` on its way at a time and none within 2 seconds of the last one
that went out. One typed sooner is answered `wait a moment before joining
again` and sends nothing; the answer is lost when the other join's move
closes the player's connection to the server first. A `send` with eight names spends all 8 of a
server's at once, so seating many players is better done from a proxy.

`/cloud status` shows a match host's matches against its places:
`matches 1/2` in the group's list, a bar and `1 / 2` on the server's own
page. Ordered matches are included.

## The group's status

A group with `spec.matches` carries two status fields; a group without it
carries neither:

```bash
kubectl -n minecraft get servergroup arena \
  -o jsonpath='{.status.matches} {.status.freeMatchPlaces}{"\n"}'
```

`status.matches` is the number of live matches on the group's servers,
ordered ones and those on outdated servers included.

`status.freeMatchPlaces` is how many more matches the group's servers could
start now, the figure the removal of a current server must leave at
`spareMatches`. It counts the free places of servers that are `Ready`,
registered, open to joins and reporting, and that have reported their matches
since the operator started. It counts nothing on a server that refused its
last three orders for heap, is retiring, is held after an `unretire`, is on a
departing node or is about to be removed. An outdated server counts only while the group waits for its turn
in the network's changeover budget. A server that is still starting counts
nowhere here, although the growth rule already credits it, so right after a
scale-up the figure can sit below `spareMatches` while the group is growing.

Removing an outdated server must leave `spareMatches` free places on the
servers of both specs, because a start falls back to an outdated server while
no current one has room. During a rolling update the last outdated server
with free places therefore stays until its replacement is `Ready`. At
`maxReplicas`, with every server outdated and every free place on the one
idle server, the update waits until a match ends somewhere and frees a place.

## Events

Every match the operator placed gets a `MatchStarted` event when its server
takes it and a `MatchEnded` event when it leaves the operator's records. Both
are recorded on the match's `Server`, or on the `ServerGroup` when the
`Server` is gone already, and both are Normal events:

```text
match skyduel-3 of skyduel started
match skyduel-3 of skyduel ended: finished
```

```bash
kubectl -n minecraft get events --field-selector reason=MatchEnded
```

The message of `MatchEnded` ends in one of four reasons, and each reason has
an event action of its own. `MatchStarted` has the action `StartMatch`.

| Reason | Action | Given when |
|---|---|---|
| `finished` | `EndMatchFinished` | the server's report no longer lists the match and nobody ordered its end: the game ended it, its `maxSeconds` ran out, or it was still starting 60 seconds after the order |
| `ended by request` | `EndMatchRequested` | an end ordered through `endMatch` or `/cloud match end` was done, or the server no longer knew the match. An order that could not be sent or that the server refused leaves no trace; [one it did not answer in time](../reference/known-issues.md#an-end-the-server-did-not-answer-in-time-can-read-ended-by-request) can leave this reason on an end the game made |
| `server lost` | `EndMatchServerLost` | the server's pod is gone while the match was live. The orphan sweep notices that, and it takes a pod being deleted as live until it is gone, so the event comes up to the pod's termination grace plus one sweep interval (`--orphan-interval`, a minute by default) after the pod was deleted. This reason wins over any end that was ordered |
| `retired` | `EndMatchRetired` | a retired server's `spec.update.maxStaleSeconds` ran out while it held the match, and the operator ended its matches before the drain |

A server that shuts down in order, a deleted pod with a termination grace,
may report its matches ended before it is gone, and they then read
`finished`, not `server lost`. Which of the two a game plugin that ends its
matches in `onDisable` gives has not been measured.

A match that was ordered and never confirmed, because its server refused,
did not answer in time or could not be reached, gets no event at all. After
an operator restart, the matches the servers report again are taken back
without a `MatchStarted`; they get their `MatchEnded` as usual. Which end was
ordered is held in memory, so an end ordered just before a restart or a
leader change reads `finished` afterwards. A match that ends while no
operator leads, or before the new leader has heard from its server, gets no
`MatchEnded` and is not counted. When both the `Server` and its group are
gone, nothing is recorded.

Each event names its match as the related object: kind `Match`, the match's
name, and its id as the UID. No `Match` object exists; the reference keeps
the events of two matches apart, since Kubernetes folds events with the same
object, related object, type, reason and action into one series. Every start
and every end is therefore an Event of its own, kept for the API server's
event TTL (`--event-ttl`, an hour by default). Measured on 2026-12-17 against
envtest's kube-apiserver: two ends recorded on one `Server` without a related
object came back as one Event with a series count of 2, and with the match as
related object as two Events, each with its own message. `kubectl get events`
does not show the related object in its default columns; the message names
the match.

Each event also goes to the agents as a cloud event of kind `MatchStarted` or
`MatchEnded`, so a plugin subscribed to `events()` hears every one, with the
match's id and, on `MatchEnded`, the end reason as fields of their own. In the
chat feed of `/cloud events` both kinds show at `verbose` only, each on a line
of its own, as `arena-x7k2: match skyduel-3 of skyduel ended: finished`. A
server that dies shows at lower levels through its own `PodLost` warning.

## Metrics and what to alert on

| Metric | Type | What it counts |
|---|---|---|
| `spawnery_matches{namespace,network,group,game,state}` | gauge | live matches, read at scrape time; `state` is `starting`, `open` or `running`, and an ordered match counts as `starting` |
| `spawnery_match_starts_refused_total{reason}` | counter | match starts the operator refused, one per request |
| `spawnery_match_orders_refused_total{reason}` | counter | start orders a single server did not take, one per order, whether or not another server then took the match |
| `spawnery_matches_ended_total{reason}` | counter | matches that ended, by the four reasons above |

No label names a match, a match id or a player. A group with no live match
has no `spawnery_matches` series, so sum it `or vector(0)` where a panel needs
a number. The counters are kept by the leader and start from zero in a new
leader. Every reason is present at 0 from the start, so a network without
matches gains seventeen series that read 0: four end reasons, seven refusal
reasons and six order refusal reasons.

A start is refused for one of seven reasons:

| `reason` | Why |
|---|---|
| `unknown_game` | no group of the network lists the game |
| `bad_attributes` | the attributes passed their bounds |
| `awaiting_reports` | the operator started moments ago and not every server of the group has reported its matches yet |
| `game_full` | the game has its `maxMatches` live matches |
| `no_server` | no server is `Ready`, registered, open to joins, neither retiring nor being deleted, hosting the game and short of `perServer` matches |
| `all_refused` | every server asked refused the order, did not answer in time or could not be reached |
| `unavailable` | the operator could not read the network, or runs without matches |

The operator sends one start to up to three servers; a server that filled up
or could not be reached before its turn is passed over and not counted
among the three. The request counts once
in `spawnery_match_starts_refused_total`, and only when it is refused. Each
server that did not take its order counts once in
`spawnery_match_orders_refused_total`, by one of six reasons:

| `reason` | Why |
|---|---|
| `low_heap` | the server's free heap was below `minFreeHeap` |
| `shutting_down` | the server was shutting down |
| `no_host` | no plugin on the server hosts the game |
| `no_answer` | the server did not answer in time; it is told to end the match should it have started it |
| `not_sent` | the order could not be sent, since the server has no agent connected |
| `other` | any other refusal |

None of these has an alert in the chart. Rules worth writing:

- Starts refused for `no_server` or `all_refused` over several minutes: players
  are waiting for rounds that do not come. Look at `status.freeMatchPlaces`,
  `maxReplicas` and whether the game plugin loaded. A server whose plugin
  never calls `hostGame` is never asked, so a missing plugin shows here as
  `no_server`, and on the group as `GamesHosted` `False`.
- `spawnery_match_orders_refused_total{reason="low_heap"}` rising while starts
  still succeed: servers are short of heap and the others take up their
  matches.
- `spawnery_matches_ended_total{reason="server lost"}` rising: servers die with
  rounds on them. Their `PodLost` events say which.
- `retired` rising during rolls: each one is a round `maxStaleSeconds` cut
  short, and many in one roll mean it is shorter than the games last.
- `spawnery_matches{state="starting"}` staying up: servers take matches that
  the game plugin never opens.

`awaiting_reports` after an operator restart, `game_full` at a ceiling you set,
and `unknown_game` or `bad_attributes` from a plugin's own mistakes need no
page.

## What has run

`make e2e-matches` runs two match servers and a lobby, all Purpur, with a
stand-in game plugin and test clients that read their tab list, the players
they are shown and their chat, and that speak, die, respawn and walk through
portals. All twenty-four of its tests passed on 2026-12-19. They start, list and
end matches over a proxy's agent session and through `/cloud match` on the
proxy's console, follow `status.matches`, `status.freeMatchPlaces` and
`GamesHosted`, see the `MatchStarted` and `MatchEnded` events for an end by
request and for a lost server, grow, shrink and retire the group, and follow
a match's worlds to their deleted folders. With clients they check who sees
and hears whom across two matches, chat, `/me` and a team message included,
a switch as both players see it, a dead player's switch and a rejoin,
`/cloud match join` and `send` typed by players, the way out with the lobby's
door closed, the teleport guard, and portals into a match's nether and end.
They also check `/cloud match` start, list, end and join by name and
`/cloud status` typed by players, a typed join whose move the match host
turns away and the lapse of its seat, a connect to a group whose doors are
closed, an advancement message, a dead player's switch taken back, the
plugin API's match events, ends by `maxSeconds` and by the game with
`maxMatches`, and the way out held to its bound by another proxy group's
fallback list. The rest cover `/cloud match send` with more than eight
names and a name typed twice, `/cloud match join` typed into the proxy's
console, tab completion of match and game names, a login that a join
permission turns away and a drain, both passing over a lobby server whose
door is closed, and a typed join while a proxy that does not confirm moves
is connected. `make e2e-matches-canvas` runs eleven of the twenty-four, and
one of its own, with the match group on Canvas, and all twelve passed on
2026-12-19. `make e2e-matches-luckperms` runs the switch with LuckPerms,
above, and passed on 2026-12-19. [Part of the match
isolation](../reference/known-issues.md#part-of-the-match-isolation-has-not-run)
lists what has never run anywhere.

The metrics are not in the runs; they have unit tests and have not yet run on
a cluster.

Every run used Minecraft 26.3. A match group on 1.21 has never run. Every
Paper API member the agent's own classes reference exists in Paper 1.21.11
(checked on 2026-12-18 against `paper-api` 1.21.11-R0.1-SNAPSHOT of
2026-12-12); Adventure was not checked.
