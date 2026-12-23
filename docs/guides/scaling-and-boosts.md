# Scaling on free slots, and boosting for an event

An ephemeral `ServerGroup` is sized by the free player slots it can offer, not
by CPU: the operator builds another server when the seats a proxy could send
somebody to fall below `spec.scaling.spareSlots`. A `ScaleBoost` raises that
group's floor for a while, which is how you put capacity in place before an
event instead of after it.

Here is a group whose three scaling numbers are chosen rather than inherited.
It joins the Network of `config/samples/network.yaml`; apply that first if the
namespace has none. Save this as `hub.yaml`:

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: ServerGroup
metadata:
  name: hub
  namespace: minecraft
spec:
  networkRef:
    name: production
  type: Ephemeral
  software:
    type: purpur
    version: "26.3"
  maxPlayers: 50
  drain:
    timeoutSeconds: 60
  scaling:
    minReplicas: 2
    maxReplicas: 8
    spareSlots: 30
    # The default, written out because this is the number that decides how
    # twitchy the group is on the way down.
    scaleDownStabilizationSeconds: 300
```

```bash
kubectl apply -f hub.yaml
kubectl get servergroup hub -n minecraft
```

The `PLAYERS`, `FREE SLOTS` and `BOOSTED` columns show the control loop:
`FREE SLOTS` is the number the scaler compares against `spareSlots`, and
`BOOSTED` is how much of the group's floor comes from boosts rather than from
`minReplicas`.

## Two more servers, until Friday night is over

A boost is its own object, applied and forgotten: it stops counting at the
instant it names. Save this as `boost.yaml`:

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: ScaleBoost
metadata:
  name: hub-friday
  namespace: minecraft
spec:
  groupRef:
    name: hub
  replicas: 2
  expiresAt: "2026-09-19T23:00:00Z"
```

```bash
kubectl apply -f boost.yaml
kubectl get boosts -n minecraft
kubectl get servergroup hub -n minecraft
```

`spec` has exactly those three fields and nothing else; a boost has no status
at all, because whether it is live is its expiry against the clock and what it
did is on the group, as `status.boostedReplicas`. The floor of `hub` is now 4
while the boost lasts, so the group builds up to it even with nobody online,
and `maxReplicas: 8` still binds: a boost adds to the floor and never to the
ceiling.

Timestamps are RFC 3339 and the operator's clock decides, not yours. A boost
with no `expiresAt` never expires, which is occasionally what you want and is
the one that is still running in March with nobody left who remembers why.

To take it back early, delete it:

```bash
kubectl delete boost hub-friday -n minecraft
```

The group returns to its declared floor on the next pass and sheds the extra
servers by the ordinary scale-down rule below, not by killing them.

## Seats that count, and seats that do not

A round-based game often wants its servers to admit more players than a round
takes, so that spectators can still join a full round. `maxPlayers` is the
limit a server enforces; `playableSlots` is how many of those seats count as
capacity:

```yaml
spec:
  maxPlayers: 100
  playableSlots: 12
  scaling:
    minReplicas: 1
    maxReplicas: 8
    spareSlots: 12
```

A server's free seats are then `max(0, playable − players)`, where `playable`
is the figure its plugin set with `Spawnery.api().playableSlots(n)`, else
`spec.playableSlots`, else its slots, and never more than its slots. A lobby with
twelve players is full, and `spareSlots` orders the next server while its
countdown runs, not after its round has started. Players beyond the twelve are
still let in up to `maxPlayers` (unless the group enforces its playable seats,
below), and make the server full rather than overfull. `status.freeSlots`,
`/cloud` and a connect to the group all count the same seats.

### Making the playable seats a door

`enforcePlayableSlots: true` turns the count into a limit. Once a server holds
as many players as its playable seats, a further login is refused, except
for a player with the permission `spawnery.join.full.<group>`, who is always
let in up to `maxPlayers` and never takes a seat at the door, so an admin
watching a round does not keep a player out. The operator still counts every
player: its free seats, the scaler and a connect to the group see the admin as
seated, so a group may order its next server one watcher early. The flag is
read at runtime and restarts nothing; a server registers the check only while
its group has it on, because a login listener switches off Paper's
reconfiguration API for every login made while it is registered.

The check is the server's own: its agent counts its online players exactly,
plus those it admitted in the same moment who have not joined yet, so a rush
on the last seat does not overshoot. It runs on Bukkit's `PlayerLoginEvent`,
the only login event that knows the player's permissions; Paper has marked it
for removal, and when it goes the check moves to the proxy.

The refused player sees a translatable message, key `spawnery.join.full` with
the group's display name as its argument and `This round is full.` as the
fallback. A network with its own translations renders the key in the player's
language; one without shows the fallback. On a server switch the player stays
where they were; on the first join into the network the proxy sends them to the
next server, as for any failed connect.

The same permission lets a player into a full match of the group through a
connect by match id: `Target.match(id)`, `/cloud match join` with a match's
name, or `/cloud match send`. They take no seat there either;
[matches](matches.md) says what a host plugin sees of them. The agent that
sends the connect reads the permission. For a proxy plugin or a command the
proxy runs, that is the proxy; for a server plugin or a command typed on a
server, it is that server, and only for a player on it. A connect for a player
on another server or proxy is sent as for a player without the permission.
`/cloud match send` reads the permission of the player it sends, not of the
one who typed it, so a manager who types it on one server for a player on
another sends that player as one without it, and a full match refuses them.
Where it is read, the permission must be set for the player and true. At the
door an operator passes on Bukkit's default, which grants an operator every
node no plugin registered. The connect does not count that default, so an
operator who was never given the node is refused a full match on Paper, as on
Velocity, which grants nothing by default. Whether a permissions plugin's
wildcard, `*` or `spawnery.join.full.*`, counts depends on that plugin
reporting the node as set; no run has checked one. Only the server's reading
is in an end-to-end test, `TestMatchesFullMatchLetsInTheBypass`; the proxy's
is in none. Match groups cannot set `enforcePlayableSlots`, and the
permission applies to every match group without it.

The match's server still turns such a player away at its `maxPlayers`: Paper
refuses a login past it, and the server refuses the connect as full once its
online players, the players with a pending or away seat and the seats its
matches still have free reach that number, unless the player is already on
it. A match group whose staff should get into full matches needs room between
its matches' seats and `maxPlayers`, as `enforcePlayableSlots` needs room
below it; [matches](matches.md) has an example.

## The arithmetic, in the order the operator runs it

The operator runs this every five seconds for each group: capacity first, then
the ceiling, then demand. A group that is short of capacity never also shrinks in
the same pass.

**Capacity.** Each server contributes its free seats, and the group wants
enough servers to cover the gap:

```text
wanted = ceil((spareSlots - provisional) / capacity)     when provisional < spareSlots
floor  = minReplicas + live boosts
create = max(wanted, floor - alive)                      then capped at maxReplicas
```

`capacity` is `playableSlots` if the group sets it, else `maxPlayers`: what one
server brings before it has said anything.

With the group above and 75 players on it (one server full, one with 25 free
seats), `provisional` is 25, the gap to `spareSlots: 30` is 5, and
`ceil(5 / 50)` is one more server. Not two: `capacity` is the unit the gap is
divided by, so a group of large servers answers a small shortfall with one
server and a group of small ones with several.

`provisional` is deliberately not the `FREE SLOTS` column. It credits capacity
that has been *ordered* as well as capacity that has arrived, because a server
takes tens of seconds to become Ready and a scaler reading only arrived
capacity would order the same replacement on every pass until `maxReplicas`
stopped it. What it refuses to credit is capacity nobody can reach: a server
that has closed its door for a running round, one the proxies have dropped, one
whose counts are stale. Unknown counts as occupied everywhere in this
repository.

## The extra server you will see at the start

A freshly created server is credited **zero** for the pass or two in which its
`Server` object exists and the operator's pod cache has not caught up. So the
sum reads low, `wanted` reads high, and the group builds one more server than
it needs. That is why a brand-new group with `minReplicas: 1` comes up with two
servers, as the [tutorial](../tutorial/index.md) shows at its step 4.

This is deliberate: a server too many costs money, a server too few
costs joins. The correction is the scale-down rule, and it arrives once the
extra server has been reporting empty for `scaleDownStabilizationSeconds`,
five minutes by default, which is why a short demonstration never sees it.

## Coming back down

A server is removed for lack of demand only when all of this holds:

- the group has more servers than its floor (`minReplicas` **plus live
  boosts**), so a boost stops a scale-down as firmly as the spec does;
- no create is outstanding, because removing a server while capacity is on
  order is a decision made on two different readings of the same moment;
- the server reports zero players, its counts are fresh, and it has been empty
  for at least `scaleDownStabilizationSeconds`;
- removing it still leaves the group with `spareSlots` free seats. Each
  candidate is tested on its own, so an infeasible one does not hide a feasible
  one behind it.

One server per pass, never one that might be carrying players, and among the
eligible ones those that never took a player go first, then the youngest. A
server that had players on it is the last thing this group gives up.

## Letting a spare server empty

Under the default routing, a group that scaled up can stay up for hours. The
demand rule above removes a server only after it has been empty for
`scaleDownStabilizationSeconds` without a break, and every arrival goes to the
server with the fewest players, which is the spare one. Where visits are short,
as in a lobby that players pass through on the way to a game, somebody arrives
before the window ends, every time. Measured on one network over two weeks, a
lobby group of two servers stayed at two for up to three hours with one to six
players in total; the median visit lasted 52 s and 87 % lasted under five
minutes.

`spec.routing.strategy: Fill` changes where arrivals go. The default is
`Spread`, the behaviour described so far.

```yaml
spec:
  maxPlayers: 40
  playableSlots: 32
  routing:
    strategy: Fill
  scaling:
    spareSlots: 12
```

With `Fill`, an arriving player goes to the server with the most players among
those still below their playable slots. When every server is at or above that
line, the player goes to the server with the most room below `maxPlayers`, so a
full group spreads its overflow. The spare server stops receiving players, and
as the ones it has leave it reaches zero and the ordinary scale-down removes
it. The demand rule itself is unchanged. Players already on a server are never
moved to make this happen.

This applies wherever the operator or a proxy picks a server of the group: the
first join, the fallback after a kick, a drain or rescue, and a plugin's
`connect` to the group. Ties go to the lowest server number, so every proxy and
the operator make the same choice. In a persistent group, ordinal 0 carries
number 0 and ranks after every numbered server. During a rolling update, a server of the group's current
spec is preferred over a stale one, so fill does not keep feeding the servers a
`WhenEmpty` update is waiting to see empty.

Changing the strategy restarts nothing. `OnDemand` groups refuse `spec.routing`,
because players are never routed into their members.

### Why set `playableSlots`

Fill sends players to a server until it reaches its playable slots, which is
`maxPlayers` if you set no `playableSlots`. The proxies learn player counts up
to about 35 s late, and a party can arrive together or pick a server by name,
so a server will take a few players more than the line. The seats between
`playableSlots` and `maxPlayers` absorb them. A group that sets no
`playableSlots` fills to `maxPlayers` and has no such buffer, so set one.

Setting it also shrinks the capacity `spareSlots` counts in, so lower
`spareSlots` by the same amount to scale up at the same point. A group with
`maxPlayers: 40` and `spareSlots: 20` orders its next server once one server
holds 21 players. With `playableSlots: 32` and `spareSlots: 12` it orders it
at 21 as well.

### Counts and bursts

Each proxy adds the players it has just sent to a server's count until a state
arrives that was applied at least 10 s after the send, or for 2 minutes at
most. That way a burst of arrivals lands on several servers instead of reading
one stale count. The operator does the same for its own connects, for three
report intervals, 15 s by default. Several choosers acting at once can still overshoot the fill line by a
few players, which the buffer is there for.

### Versions

Fill needs operator and proxy images of 0.36.0 or later. An older proxy
ignores the field and spreads, and an older operator never sends it, so a new
proxy spreads too.

## Choosing the three numbers

`spareSlots` is a headroom in *seats*, so read it as: how many people may join
between two passes without anybody meeting a full network. A group whose
servers hold 50 and whose `spareSlots` is 30 keeps well over half a server free
at all times, which for a lobby is right and for a 20-slot minigame group would
be nearly two whole servers of idle capacity.

`minReplicas` is what stands ready before anyone arrives; the join at 03:00
lands on it. `maxReplicas` binds
against demand and against boosts alike, and a group at its ceiling that needs
more says so on itself.

```bash
kubectl get servergroup hub -n minecraft \
  -o jsonpath='{.status.conditions[?(@.type=="ScalingLimited")]}'
```

`True` with reason `MaxReplicasReached` means the ceiling is holding capacity
back, and the message names how many servers the group wanted against what the
ceiling allows. The same condition also covers the one case where the ceiling
blocks a rolling update rather than a rush: a changeover needs room for one new
server before anything old can retire, so a group sitting exactly at
`maxReplicas` stalls until it is raised by one. The message says which of the
two is happening.

## Holding a group at a size

An `Add` boost raises a floor. To hold an ephemeral group at an exact size,
including 0, a `ScaleBoost` takes `mode: Exact`:

```yaml
kind: ScaleBoost
spec:
  groupRef: {name: lobby}
  mode: Exact
  replicas: 0
  expiresAt: "2026-10-04T18:00:00Z"
```

While it lives, the group's floor and its ceiling are both `replicas`, and
`Add` boosts pause. Of several live `Exact` boosts only the newest counts.
Empty servers above the number are deleted. Occupied ones are retired:
the proxies stop sending anyone there, the players stay until they leave, and
the server goes once it is empty. A pin to 0 therefore admits nobody new
without ending a running round, except on a match host, which keeps seating
players by match id until its last match has ended (see
[A group that hosts matches](#a-group-that-hosts-matches)). A group with
`spec.update.maxStaleSeconds` also bounds these retirements: after that
window the server is drained.
A rolling update cannot surge above the pin, as at `maxReplicas`.

`status.pinnedReplicas` and `status.pinnedUntil` show the pin on the group.
`/cloud scale` creates exactly this object, owned by the group.

## A group that hosts matches

A group with `spec.matches` is sized by a second rule beside free slots. Each
server has `perServer` match places, less the matches it runs or has been
ordered, and the group keeps `spareMatches` of them free, one unless set:

```text
wanted = ceil((spareMatches - places) / perServer)       when places < spareMatches
```

The larger of the two `wanted` wins. Like `provisional`, `places` credits a
server that is still starting. It credits nothing for a server whose door is
closed, whose counts are stale or whose spec is outdated, or for one that
refused three start orders in a row for lack of heap (`minFreeHeap`). A
heap-exhausted server is still asked for a match, but last, and counts again
once it accepts one. A round the operator keeps waiting for a game takes a
place like any other, so with `openMatches: 1` the group keeps `spareMatches`
places free on top of it; [Rounds kept
waiting](matches.md#sizing-with-waiting-rounds) has an example.

The group's status shows both sides. `status.matches` counts the live matches
on its servers, ordered and outdated ones included. `status.freeMatchPlaces`
is the free places the removal of a current server is weighed against: it
counts only servers that have arrived, are `Ready`, registered and open, and
are neither retiring, held, heap-exhausted nor unheard from since the operator
started, so it leaves out the starting servers that `places` credits. Right
after a scale-up it can sit below `spareMatches` while the group grows. Both
fields are absent on a group without `spec.matches`.

A start goes to a server on the current spec first and falls back to an
outdated one only when no current server has room, so during a rolling update
the group builds its free places on current servers. Two rollout rules hold
those places back. While the group waits for its turn in a network
changeover, it does not order them, as it does not build its cold start; its
outdated servers keep taking matches meanwhile. At `maxReplicas` they do not
count as a shortfall, so the rollout can still retire an outdated server to
make room. A shortage that remains when the outdated servers' places are
counted is demand, and the group answers it like a shortage of slots.

A server counts its `perServer` places whether or not a plugin on it hosts
the group's games. A group whose game plugin is missing or failed to load
therefore looks sized while every start of its games is refused. Counting no
places there would grow it to `maxReplicas` instead, so the sizing stays, and
the `GamesHosted` condition says it: `False` with reason `NoHost` names,
sorted, every game no `Ready`, registered server of the group on the current
spec hosts, among the servers that have reported their games, and a
`GamesNotHosted` warning event comes as it turns `False`. It is `True` with
reason `Hosted` once each game has a host, `Unknown` with reason
`AwaitingReports` while no such server has reported, and absent on a group
without `spec.matches`. A game the group lost to an older group shows under
`GameConflict` instead.

```bash
kubectl get servergroup arena -n minecraft \
  -o jsonpath='{.status.conditions[?(@.type=="GamesHosted")]}'
```

The `ServerCreated` event of a match group names the rules a new server was
created for: `created server arena-x7k2 for spareMatches`, or `spareSlots`,
`minReplicas`, `a ScaleBoost`, `the changeover` or `minAvailable`, several
separated by commas. At the ceiling, `ScalingLimited` names each rule that is
short with its own number, for example `2 more server(s) needed to cover
spareMatches 2; maxReplicas 10 allows 0 now`.

A server is removed for lack of demand only once it has had neither a player
nor a match for `scaleDownStabilizationSeconds`, and only if the others still
leave `spareMatches` places. For an outdated server those are the places
that have arrived on servers of both specs, since starts fall back to outdated
servers: a rolling update keeps the last outdated server with free places
until its replacement is `Ready`, and at `maxReplicas` with every server
outdated the cold start waits until a match ends and frees a place elsewhere.
A lowered `maxReplicas` likewise waits for a
server without a match, while a pin retires the occupied servers with the
fewest matches first.

A match host retired while it holds a match, whether a pin, a rolling update
or `retire` retired it, stays `Ready` and registered with the proxies until
its last match has ended.
It is given no new match, and a connect by game passes over its matches, but a
connect by match id still seats players there. It no longer counts toward the
group's size, so whatever the group's rules want in its place is ordered at
once: nothing for a server a pin retired as surplus, a new server after
`retire` only if the floor or a spare rule asks for one.
`spec.update.maxStaleSeconds`, counted from the retirement, ends its remaining
matches and drains it. Without it, the wait lasts as long as the games'
`maxSeconds`, and a game with `maxSeconds: 0` makes it unbounded: the host and
a rolling update's `maxUnavailable` place then wait until something ends the
match. Set one of the two. A lowered `maxReplicas` retires nothing:
`maxSeconds` bounds each match, and the wait lasts until demand leaves a
server without one. Once its last match has ended the host goes like
any retired server: when its players have left.

`WhenEmpty` reads "empty" as "no match" in such a group. A server with a live
match counts as occupied for the PodDisruptionBudget, so the eviction API
leaves it alone. After an operator restart, a match host counts as holding
matches until it has reported them or 45 seconds have passed. A host whose
agent connects later than that is held the same way until its match report
or for one report interval (`--report-interval`, 5 seconds by default) after
it connected: an agent sends its match report as a message of its own after
its player report, so a retiring host is not judged empty on its players
alone.

## Two things a boost is not

**It is not an edit to the group.** The operator has no write access to a
`ServerGroup`'s spec, and on a GitOps-managed cluster that spec belongs to a
file, and a floor raised there would be reverted at the next reconciliation. The
boost is a separate object, which is what lets somebody raise capacity on a
cluster whose manifests are owned elsewhere.

A boost raised from in-game rather than from a terminal is created by the
operator, which gives it an owner reference to the group, so deleting the group
takes that boost with it. One you apply yourself carries whatever you wrote and
nothing adds the reference for you. If you delete the group, delete the
boost too, or it sits in the namespace naming a group that is gone.

**It is not a setting with one value.** Boosts add. Two on one group are two
boosts and the second does not replace the first, which makes "somebody else
already boosted this" a non-event rather than a race between two people typing.
Expiry is read from the clock, so a boost stops counting the moment it says it
will; the sweep that deletes the object afterwards only tidies up.

A boost on a **persistent** group is accepted by the API, shows up in
`BOOSTED`, and changes nothing: such a group is sized by `spec.replicas` and
its floor is not what a boost moves.

Every field of both objects is in the generated
[custom resource reference](../reference/crds.md#servergroup), including the
[`ScaleBoost`](../reference/crds.md#scaleboost) spec and the status fields the
columns above are rendered from.
