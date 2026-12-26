# Matches: several game rounds on one server

A match is one round of a game that shares its server with other rounds: a
`skyduel` round of eight players, say, on a server that carries four of them.
A group offers matches by listing games in `spec.matches`. A plugin on its
servers runs the game, and anything that can reach the plugin API, or a
moderator with `/cloud match`, starts matches and sends players into them.
The operator places each match on a server, keeps the group large enough for
the next ones, and records when each starts and ends. It can also keep rounds
of a game waiting for players on its own, as [Rounds kept
waiting](#rounds-kept-waiting) says.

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
`tower` run at once. A server refuses a new match while the heap left
free by its latest garbage collection is below `minFreeHeap`. That collection
has not seen what matches loaded after it, so each match that was not open by
then takes another `minFreeHeap` off. Those that have opened meanwhile take off
at most what the server has allocated since, all of them together. `maxStaleSeconds` is there for rolling updates, below.
Neither game sets `openMatches`, so each keeps one round waiting for players.

`spec.matches` is for ephemeral groups only, and it cannot be combined with
`playableSlots` or `enforcePlayableSlots`, because a match's seats are its
game's `maxPlayers`. A game belongs to one group of a network: when two
groups list it, the older keeps it and the younger shows the `GameConflict`
condition. Every field is in the
[custom resource reference](../reference/crds.md#servergroup).

A full match still lets in a player who holds `spawnery.join.full.<group>`,
`<group>` being the match's group: the same permission that lets a player
past a full server's door. It applies to a connect by match id, that is
`Target.match(id)`, `/cloud match join` with a match's name, and
`/cloud match send`. A join by game still looks for a match with a free seat.
The permission is read where the connect is made and must be set there for
the player; [making the playable seats a
door](scaling-and-boosts.md#making-the-playable-seats-a-door) says where that
is. For `/cloud match send` the sent player's permission counts, not the
sender's, and only when that player is on the server or proxy where the
command was typed: a manager who types it on one server for a player on
another sends that player as one without the permission, and a full match
refuses them. Such a player takes no seat. They count against no game's
`maxPlayers`, neither for their own connect nor for anyone's after them, and
are left out of `MatchInfo.players`, the match's players in the network
picture and in the web interface, and the count `/cloud match list` shows.
`Match#players()` on the host names them once they are on its server, so a
host plugin that builds teams or decides a start from `info().players` does
not see them, even when the match had room and they came to play.

The server's own `spec.maxPlayers` still holds for them. Paper turns away a
login past it whatever seat the player holds, so the match's server refuses
such a connect as full once its online players, the players with a pending
seat (seated, not yet arrived) or an away seat (left, inside their rejoin
time) and the seats its matches still have free reach `spec.maxPlayers`; the
free seats stay held back for ordinary players, who would otherwise be turned
away at login. A player already on that server, moving from one of its
matches to another, needs no login and is not refused. A group whose staff
should get into full matches needs room between `spec.maxPlayers` and the
seats its matches can fill at once, as `enforcePlayableSlots` needs room below
`maxPlayers`. In the group above, four full `skyduel` matches fill all 32
places and leave none for staff; `maxPlayers: 34` would leave room for two.
The check counts only the matches that run when the order comes. A match
opened later on that server brings seats nothing held back, so the room
between `spec.maxPlayers` and the group's seats should cover every match
place, not only the running ones.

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

## Rounds kept waiting

`openMatches` makes the operator keep that many rounds of a game waiting for
players, so a connect finds one to join and no plugin has to call
`startMatch` for it:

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

`openMatches` is set per game and takes 0 to 16. It defaults to 1, and 0
leaves starting to the plugin. Editing it restarts no pod. When fewer rounds
wait than it asks for, the operator starts one the way it starts a
`startMatch`: the same servers in the same order, the same `perServer` and
`maxMatches` limits, the same events, and the host plugin gets the round
through `onStart` like any other. It never goes past `maxMatches`; a game at
that ceiling simply has fewer rounds waiting. The one exception is a round
moved off an outdated server ([What counts as waiting](#what-counts-as-waiting)):
during the move a game can briefly hold one round more than `maxMatches`.

Because the default is 1, a group that lists games and has no plugin starting
rounds now holds one waiting round per game. A group that existed before the
field did starts holding them after the upgrade, and `openMatches: 0` on each
game keeps the old behaviour.

A network whose plugin starts its own rounds sets `openMatches: 0` on the
upgrade, or drops its own start logic and leaves starting to the operator.
Running both wastes work on every round. The operator sees the plugin's round
turn `RUNNING` or full within milliseconds and starts the next one; the
plugin, starting its next round on the same signal, follows right after, so
both are placed and the operator's ends as surplus: one wasted start and end,
with its world load, per round. With `maxMatches` the operator's round also
takes a slot, so the plugin's own `startMatch` is refused at the ceiling, and
with `maxMatches: 1` almost every time.

The operator does not start a round for a connect that finds none, and it does
not decide who plays with whom. A burst of players larger than `openMatches`
waits for the next round, as before.

### What counts as waiting

A round waits when its server is one `Target.game` could send a player to, and
the round is either `STARTING` or `OPEN` with a free seat. Such a server is
registered with the proxies, has its door open, and is not retiring, being
deleted or draining; an outdated server counts. Seats held for players who have
not arrived count as taken, as they do for `Target.game`. A `RUNNING` round, a
full `OPEN` round and a round whose end is ordered do not wait. A `STARTING`
round counts even though nobody can join it before its host opens it.

One exception keeps a rolling update from waiting on an empty round. When a
round the operator started has no seat and sits on an outdated server, and a
current server of the group has a free match place, the operator starts a
replacement on a current server, and [Surplus](#surplus) ends the outdated
round once the replacement's server has taken it. The replacement goes to
current servers only, and it may go one past `maxMatches`, because the round
it replaces is still live until then. If no current server takes it, the
operator waits as for any failed start and leaves the outdated round in
place. The outdated round keeps taking players meanwhile, so `status.games`
counts it and the game is not short for it.

Rounds a plugin started count in the same way. A plugin that keeps its own
open round gets no second one from the operator while that round waits, and
the operator never ends it.

### The marker

A round the operator starts carries the attribute `spawnery.cloud/kept-open`
with the value `true`. It comes back in every report of the round, so the
operator still knows its rounds after a restart, and the host plugin can read
it from `MatchInfo.attributes()` to tell such a round from one it asked for.
Attribute names starting with `spawnery.cloud/` are reserved: `startMatch`
refuses it with `REFUSED`, and the refusal counts as `bad_attributes`. The marker
is also what separates a round the operator may end from one it may not.

### When it looks

The operator looks at each game every 10 seconds, and again when the match
picture of its namespace changes. The looks a change sets off are at least half
a second apart per namespace, and changes in between are taken together in the
next one; the 10-second look covers every namespace regardless. It has at most
one start per game under way, and only the leader looks. After an operator
restart it starts nothing and ends nothing for a group until the group's
servers have reported their matches, 45 seconds at most.

Two waits keep it from pressing on a game that cannot take a round:

- When no server can take a round, because none has a free place or every try
  was refused or unanswered, the operator waits 10 seconds before it tries the
  game again, then 20, doubling up to 2 minutes. The wait ends when a start
  succeeds, and when the group has more free places than at the last look, for
  instance because a match ended or a new server reported.
- The agent ends a round that is still `STARTING` 60 seconds after its order.
  When a round the operator started ends that way, the operator waits 1 minute
  before it starts the game's next one, then 2, doubling up to 15 minutes. The
  wait goes back to 1 minute when a round it started is first seen `OPEN` or
  `RUNNING`. Each such end is a `MatchNotOpened` event. Without this wait, a
  host plugin that never calls `open()` would be handed a fresh round every
  minute.

### Surplus

A game can hold more waiting rounds than `openMatches`: a server reports late
after the restart grace, the leader changes, or `openMatches` goes down. The
operator then ends the surplus among the rounds that carry the marker and have
no seat, those on outdated servers first, then the newest. The end reason is
`surplus`. It never ends a round without the marker, a `RUNNING` round, or a
round with a player seated. A round whose seat is still being granted when the
operator decides counts as seated, and stays, and so does a round whose start
its server has not yet answered. Such a round does not count towards the
surplus either, so a replacement has to be taken by its server before the
round it replaces is ended. If the rounds it may not end already exceed
`openMatches`, the game stays above it until they fill or begin. So lowering
`openMatches`, or setting it to 0, ends the empty, marked, waiting rounds and
nothing else.

A round the operator started that is still empty when its server retires, is
deleted or drains is ended as `surplus` too, whatever the count, while it is
`STARTING` or `OPEN`. Nobody can join it there, and it would hold the server
until `maxSeconds`.

Surplus ends are part of normal operation as well. Each of these ends a round
the operator had only just started:

- a plugin that starts its own rounds next to `openMatches` (see above);
- a nearly full round whose seat frees when a held seat's rejoin window of 60
  seconds runs out, after the operator already started the next round;
- a server whose door or registration flaps, so its round stops waiting for a
  moment and the operator starts another.

An empty waiting round is not ended for being idle. It lives until the game's
`maxSeconds`, like any round, and the operator then starts the next.

A round whose end is ordered takes no player: a connect by match id is refused
while an end of that match stands, whatever its reason, and a connect by game
passes over it. When a surplus end does not land, because the order was not
sent, not answered or refused, the round stays marked as ending, and the
operator sends its end order again at each look until the round is gone or its
server is lost.

### Sizing with waiting rounds

A waiting round takes a match place like any other, and `spareMatches` free
places are kept on top of it. Take `perServer: 3`, `openMatches: 1`,
`spareMatches: 1` and two running rounds. Two running and one waiting take 3 of
3 places, so none is free, which is fewer than `spareMatches`, and the group
grows to a second server that stands ready. The next waiting round can go there
once the current one starts. With `spareMatches: 0` the group stays at one
server, and gaps follow: when the waiting round starts, the operator's next
start finds no place and fails, and no round waits until a match ends or the
group grows for another reason, `minReplicas` or its slots. The group's
`MatchesWaiting` condition names `NoFreePlace` after a minute.

An idle network keeps, for each game with `openMatches: 1`, one empty round
with its worlds, and the servers `spareMatches` and `minReplicas` ask for.

### What the host plugin does

The round arrives through `onStart` like any other, with the marker among its
attributes. The plugin calls `open()` once it can
take players and `running()` when the round begins. The operator starts the
next round when the waiting one begins or fills. A plugin that never calls
`running()` keeps its round waiting until it is full, and the next one comes
only then. A network that wants the next round when this one is full, and not
when it starts, keeps the round joinable to the end.
[Running matches](../plugin-api/what-a-plugin-can-do.md#running-matches) has
the plugin's side.

## Rolling and retiring

A server retired while it runs a match, by a rolling update, a pin or
`/cloud retire`, stays `Ready` and registered, takes no new match and enters
`Retiring` once its last match has ended. `spec.update.maxStaleSeconds`,
counted from the retirement, ends the matches still running and drains the
server. Without it a game with `maxSeconds: 0` keeps the server, and a rolling
update with it, waiting without bound. `WhenEmpty` reads empty as "no match".
An empty round the operator started to keep one waiting holds up neither: on a
retiring server it is ended, and on an outdated one it is replaced on a current
server and then ended, as [Surplus](#surplus) describes.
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
no replay, no `onLeave` and no `onJoin`. A plugin can also hold each switch for
up to 5 seconds, to show a loading screen first; [Switching between two
matches](../plugin-api/what-a-plugin-can-do.md#switching-between-two-matches-on-one-server)
has the call.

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

## Rounds on a saved world

A match's worlds are deleted when it ends. For rounds that go on another day,
let the group attach the saved worlds of an on-demand group that keeps them
[in an object store](object-store-worlds.md):

```yaml
spec:
  matches:
    perServer: 4
    attachWorldsOf: saved-rounds
    games:
      - name: skyduel
        maxPlayers: 8
        openMatches: 0
```

`saved-rounds` is a group of the same network, of `type: OnDemand` with
`storage.backend: ObjectStore`. The host plugin then calls
[`attachWorld(key)`](../plugin-api/what-a-plugin-can-do.md#keeping-a-matchs-world)
and gets the files the member `saved-rounds-<key>` would start on. The same
world can so be played as a match today and as a server of its own tomorrow,
one of them at a time: whoever comes second is refused.

The group's servers reach the worlds of that one group and no other. Without
world sync, the group is `Accepted=False` with reason `WorldSyncOff`; when
`attachWorldsOf` names no such group, or one of the group's own mounts lies at
`/spawnery/worlds`, with reason `AttachWorldsInvalid`. It then creates no
server until that is fixed; servers that run stay. Setting or changing the
field, and editing `storage.keep` of the named group, restarts the match
servers through a rolling update. Their image has to be 0.46.0 or later, and
so does the node agent's: update both before setting the field.

A server attaches at most 8 worlds at a time.

A server knows the `storage.keep` it started with, and a snapshot holds only
what that list covers. So that no file is dropped unseen, the attach of a world
that holds any other file fails with `REFUSED:` and names the first one:

- After `keep` got longer, this happens on servers the rolling update has not
  replaced yet. New servers attach the world.
- After `keep` got shorter, it happens on every server, for each world saved
  with a path that is no longer listed. List the path again, or start the
  member once: its start deletes what `keep` leaves out, and its next save goes
  without those files. A path that holds a world [stops the member's
  start](object-store-worlds.md#what-the-group-needs) instead.

The attach is also refused on a node where the member left a world that `keep`
does not list, because that copy is the only one.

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

A group with `spec.matches` carries three status fields; a group without it
carries none of them:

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

`status.games` lists the games of `spec.matches.games` in their order, each
with its `name`, its `openMatches` with the default applied, and how many
rounds are `waiting` now:

```bash
kubectl -n minecraft get servergroup arena -o jsonpath='{.status.games}'
```

`waiting` is 0 for a game the operator has not looked at yet, and for one that
an older group of the namespace owns. The group's reconcile writes the list
every 5 seconds from the operator's view in memory, so it trails a change by a
few seconds.

The condition `MatchesWaiting` is `True` with reason `AsAsked` until a game
has been short of its `openMatches` for over 60 seconds. It then turns
`False`, which shows about 60 to 75 seconds after the shortfall began. The
reason says why the game is short:

| Reason | Why |
|---|---|
| `NoFreePlace` | no server has a free match place; a game that no server hosts lands here too, and `GamesHosted` names that cause |
| `MaxMatchesReached` | the game has its `maxMatches` live matches |
| `AllRefused` | every server asked refused the start or did not answer |
| `HostNotOpening` | a round the operator started ended before its plugin opened it, and the next start waits |

The message names each short game, such as `skyduel has 0 of 1 waiting: no
server has a free match place`; with several short games the reason is the
first one's in list order. The condition is absent on a group where no game has
`openMatches` above 0. A group whose only kept game belongs to an older group
shows `True` with `AsAsked`, because it keeps nothing; its `GameConflict`
condition says why.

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

A round the operator started to keep one waiting says so in its start event:
`match skyduel-3 of skyduel started to keep a round waiting`.

The message of `MatchEnded` ends in one of five reasons, and each reason has
an event action of its own. `MatchStarted` has the action `StartMatch`.

| Reason | Action | Given when |
|---|---|---|
| `finished` | `EndMatchFinished` | the server's report no longer lists the match and nobody ordered its end: the game ended it, its `maxSeconds` ran out, or it was still starting 60 seconds after the order |
| `ended by request` | `EndMatchRequested` | an end ordered through `endMatch` or `/cloud match end` was done, or the server no longer knew the match. An order that could not be sent or that the server refused leaves no trace; [one it did not answer in time](../reference/known-issues.md#an-end-the-server-did-not-answer-in-time-can-read-ended-by-request) can leave this reason on an end the game made |
| `server lost` | `EndMatchServerLost` | the server's pod is gone while the match was live. The orphan sweep notices that, and it takes a pod being deleted as live until it is gone, so the event comes up to the pod's termination grace plus one sweep interval (`--orphan-interval`, a minute by default) after the pod was deleted. This reason wins over any end that was ordered |
| `retired` | `EndMatchRetired` | a retired server's `spec.update.maxStaleSeconds` ran out while it held the match, and the operator ended its matches before the drain |
| `surplus` | `EndMatchSurplus` | the operator ended an empty round it had started, because the game had more waiting rounds than `openMatches` or the round's server was leaving; [Surplus](#surplus) says which rounds it may end |

A round the operator started that ends while still starting also gets a
`MatchNotOpened` event, a Warning with the action `KeepOpen`, recorded on the
`ServerGroup`. It reads `match skyduel-3 was still starting when its server
ended it; the operator starts the next round of skyduel in 1m0s`, and the
match's own `MatchEnded` says `finished`.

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
| `spawnery_matches_ended_total{reason}` | counter | matches that ended, by the five reasons above |
| `spawnery_matches_kept_open_total{namespace,game}` | counter | rounds the operator started to keep `openMatches` of a game waiting, one per start a server took; a `startMatch` of a plugin does not count |

No label names a match, a match id or a player. A group with no live match
has no `spawnery_matches` series, so sum it `or vector(0)` where a panel needs
a number. The counters are kept by the leader and start from zero in a new
leader. Every reason is present at 0 from the start, so a network without
matches gains eighteen series that read 0: five end reasons, seven refusal
reasons and six order refusal reasons. `spawnery_matches_kept_open_total` is
not among them: its series for a namespace and game appears at that game's
first increment.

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
| `low_heap` | the heap left free by the server's latest garbage collection, less what matches loaded since, was below `minFreeHeap` |
| `shutting_down` | the server was shutting down |
| `no_host` | no plugin on the server hosts the game |
| `no_answer` | the server did not answer in time; it is told to end the match should it have started it |
| `not_sent` | the order could not be sent, since the server has no agent connected |
| `other` | any other refusal |

The operator's own starts do not count in
`spawnery_match_starts_refused_total`; a server that refuses one counts in
`spawnery_match_orders_refused_total`, as for any start.

None of these has an alert in the chart. Rules worth writing:

- `MatchesWaiting` `False` on a group, or `MatchNotOpened` events: players have
  no round to join. The reason names the cause; `HostNotOpening` means the
  game plugin never calls `open()` on the rounds it is given.
- `spawnery_matches_ended_total{reason="surplus"}` is no alert by itself. It
  rises after an operator restart or a leader change, during rolls and
  retirements, when a held seat's rejoin window runs out, and when a server's
  door flaps ([Surplus](#surplus) lists these). A rate close to the rate of
  `spawnery_matches_kept_open_total` for a game means nearly every round the
  operator starts is ended again; the usual cause is a plugin starting its own
  rounds as well, which wants `openMatches: 0`.
- An alert on `increase(spawnery_matches_kept_open_total[…])` misses the first
  round of each game, because the series does not exist until then; the
  condition is the better signal for a game that has not started yet.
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
portals. Twenty-five of its tests passed on 2026-12-20 and the twenty-sixth,
`TestMatchesFullMatchLetsInTheBypass`, on 2026-12-23. With the connect's
bypass flag forced off, that test failed and left the player on the lobby. They
start, list and end matches over a proxy's agent session and through
`/cloud match` on the proxy's console, follow `status.matches`,
`status.freeMatchPlaces` and `GamesHosted`, see the `MatchStarted` and
`MatchEnded` events for an end by request and for a lost server, grow, shrink
and retire the group, and follow a match's worlds to their deleted folders.
With clients they check who sees and hears whom across two matches, chat,
`/me` and a team message included, a switch as both players see it, a dead
player's switch and a rejoin, `/cloud match join` and `send` typed by players,
a player with `spawnery.join.full.<group>` let into a full match without
taking a seat while one without it is refused, the way out with the lobby's door closed, the teleport guard, and portals
into a match's nether and end. They also check `/cloud match` start, list,
end and join by name and `/cloud status` typed by players, a typed join whose
move the match host turns away and the lapse of its seat, a connect to a
group whose doors are closed, an advancement message, a dead player's switch
taken back, the plugin API's match events, ends by `maxSeconds` and by the
game with `maxMatches`, and the way out held to its bound by another proxy
group's fallback list. The rest cover `/cloud match send` with more than
eight names and a name typed twice, `/cloud match join` typed into the
proxy's console, tab completion of match and game names, a login that a join
permission turns away and a drain, both passing over a lobby server whose
door is closed, and a typed join while a proxy that does not confirm moves
is connected. `make e2e-matches-canvas` runs eleven of them, and
one of its own, with the match group on Canvas, and all twelve passed on
2026-12-19. `make e2e-matches-luckperms` runs the switch with LuckPerms,
above, and passed on 2026-12-19. [Part of the match
isolation](../reference/known-issues.md#part-of-the-match-isolation-has-not-run)
lists what has never run anywhere.

`TestMatchesFullMatchLetsInTheBypass` sends its connect with
`/cloud match join` typed on the lobby, so the Paper agent reads the
permission. The Velocity agent's reading of it, for a proxy plugin or a
command the proxy runs, is in no test; it has only been compiled.

The keeper's decision has unit tests, and the operator side has tests against
fake server sessions. On a cluster, `TestMatchesKeptOpen`, one of the
twenty-five above, follows a round through start, running, full and surplus.

The metrics are not in the runs; they have unit tests and have not yet run on
a cluster.

Every run used Minecraft 26.3. A match group on 1.21 has never run. Every
Paper API member the agent's own classes reference exists in Paper 1.21.11
(checked on 2026-12-18 against `paper-api` 1.21.11-R0.1-SNAPSHOT of
2026-12-12); Adventure was not checked.
