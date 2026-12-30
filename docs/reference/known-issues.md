# Known issues and carry-overs for later milestones

This file carries only problems that still exist. An entry that gets fixed is
deleted, and the account of what it was and how it was found lives in the
commit that removed it; `git log -p docs/reference/known-issues.md` is where to look
for one. A closed entry left standing with a note saying it is closed costs a
reader the same attention as a live one, which is the whole reason for the
rule.

Things that are not open problems live elsewhere, and on 2026-08-27 four of
them moved out of this file to where they belong.
[`upgrading.md`](../guides/upgrading.md) carries what rolls a fleet when an installation
crosses a release, and [`release-notes.md`](../archive/release-notes.md) carries what
strands an object, which is real work for whoever is upgrading one, and nothing at all
for anyone else.
[`ca-rotation.md`](../guides/rotating-the-ca.md) carries the CA rotation procedure, which is
a thing a human drives rather than a thing that is wrong. That includes that
nothing schedules one, which is a decision and not an omission, and where the
clock is published so that nobody has to remember.
[`persistent-storage.md`](../guides/persistent-worlds.md) carries what an operator owns
about a persistent group's claims: that this operator never deletes one, that
deleting one deletes a world, and how long a group whose storage is broken
takes to say so.
[`network-boundaries.md`](../explanation/network-boundaries.md) carries what the
`NetworkPolicy` objects buy and what they do not, and what bounds the number of
agents that may reach the operator, as measured scope rather than a list of
faults.
[Installing the operator](../getting-started/index.md) carries the manual grant
a chart cannot make for a namespace that does not exist yet, and [Chart
values](chart-values.md) why the digest checked in at any tag describes the
release before it.

Two of the things this file used to carry were facts about one cluster rather
than about this code, and they now live where that cluster is described: the
GitOps repository, beside the `HelmRelease` whose arguments they are about.
Anything here should be a claim about this repository; a claim about `paulwtf`
belongs to `paulwtf`.

Older documents in `docs/` name sections of this file that no longer exist.
That is the rule above working, not rot: a handover or a runbook records what
was open at its milestone, and rewriting one to match today would falsify a
record. `git log -p docs/reference/known-issues.md` is where a named section went.

The design decisions live in
`superpowers/specs/2026-08-07-minecraft-cloud-operator-design.md`, in
`superpowers/specs/2026-08-08-agent-channel-design.md`, in
`superpowers/specs/2026-08-09-paper-agent-design.md`, in
`superpowers/specs/2026-08-10-proxy-channel-design.md`, in
`superpowers/specs/2026-08-10-velocity-image-design.md` and in
`superpowers/specs/2026-08-11-velocity-agent-design.md`.

## `TestARecreatedOrdinalCreatesItsPodOnceThePredecessorIsGone` failed once and was never reproduced

The test (`internal/controller/server_controller_test.go`) recreates an
ordinal over a pod that is still terminating, lets the pod finish the way a
kubelet would, and expects the next pass to create the successor. It failed
one `make test` with `status.podName` empty, passed in isolation and on a
full rerun, and nothing was captured.

One thing is ruled out rather than assumed: it is not cache lag.
`internal/testenv`'s client is `client.New`, a direct client with no informer
behind it, so the hypothesis anyone reaches for first with envtest cannot be
the mechanism.

Measured 2026-09-19 on paul-desktop, with 16 to 24 test binaries running the
test in parallel beside full package runs: it did not recur in about 26,000
runs. The same runs found a sibling failure in the fixture, about once in
2,700: the API server decided the predecessor's delete on the pod as it was
before its binding and removed it outright, shown by an audit log of the
failing run. The fixture now holds the pod with a finalizer instead. If this
entry's failure is the same stale read in the other direction, the
controller reading the predecessor after the force delete, that would explain
an empty `status.podName` with `PodNameTerminating`; it is not shown.

The assertion prints what a second occurrence needs and the first did not
have: the `Accepted` condition, every pod in the namespace with its deletion
timestamp and node, and whether the pod under the name is still the
predecessor by UID. A lingering predecessor says the force delete did not
take; a Server carrying `PodNameTerminating` with no such pod present says the
controller decided against a pod that is no longer there; an empty namespace
with a clean condition says something else refused the create. The second
occurrence should be a diagnosis, and this entry leaves with it.

## Voice relay: the first sender can still hold a player's reply path

The relay sends a player's voice replies to one UDP source per player. A UUID
is public, so anyone who can reach the relay's UDP port can send for a
player's UUID before that player starts voice, or right after a server switch
rebuilds the bridge, and receive the replies meant for the player, who then
hears nothing. The payload is encrypted, so nothing leaks; the damage is a
denial of service for chosen players. A source silent for 3 seconds loses the
path to any other.

Where the operator knows that both the game connection and the voice packets
reach a proxy with the client's own source address, it tells the proxy so, and
the relay then prefers a source on the game connection's host: that source
takes the replies at once, and a source elsewhere can take them back only after
15 seconds of silence from it. That holds for a LoadBalancer with
`externalTrafficPolicy` Local (the default), for NodePort and for HostPort, on
the game path and on a voice override alike. HostPort rests on the CNI keeping
the source address, which is not measured here. What remains:

- A sender behind the same public IP as the player (a household, a campus, a
  CGNAT or VPN exit) is on the game connection's host too, so both match and
  the first sender wins.
- Under a LoadBalancer with policy Cluster, behind a ClusterIP entry point, or
  behind anything else that rewrites source addresses, the operator does not
  tell the proxy, and the first sender wins.
- A player whose game connection sits on another proxy replica gives the
  relay no address to compare. No Service sets session affinity, so with N
  replicas behind a LoadBalancer or NodePort a player's voice reaches the
  replica holding the game connection roughly one time in N if flows spread
  evenly (not measured); in a three-replica group most players get no
  preference. A voice announcement of the pod's own node (HostPort or an
  own-node override) sends voice to the replica's own node and covers most
  of this.

## Voice on the game's own NodePort stops on a retired proxy

Without `spec.voice.expose`, voice on a `NodePort` group is a UDP port on the
game's Service. A retired proxy is not ready, so it leaves that Service's
endpoints. If no ready proxy runs on its node, the node drops the voice
packets, and the proxy keeps announcing that node: its players have no voice
until they change proxy. Beside a ready proxy, voice returns after about ten
seconds.

The operator cannot write these endpoints as it does for `<group>-voice`. The
game's half has to follow readiness, or a retired proxy would get new players,
and the two cannot be split, because the API server gives a node port number to
one Service only. A `spec.voice.expose` with a `NodePort` of its own avoids it.

## Bedrock players are not moved off a leaving proxy

`spec.update.transfer` skips players behind Geyser. On Java's transfer packet
Geyser disconnects the player unless a listener on its `ServerTransferEvent`
names a Bedrock host and port, and the cookie that carries the target server
does not reach the new connection. Moving them needs the agent to compile
against Geyser's API, a dependency it does not have, and a place other than
the cookie for the target. With `maxStaleSeconds` at 0 a leaving proxy
therefore waits for them without a limit.

Behind a `<group>-bedrock` Service they are also cut when the proxy starts to
leave, because kube-proxy drops UDP flows to a pod that is not ready once
another is. `HostPort` avoids that. Both are read from the sources of Geyser
and kube-proxy 1.34 and not measured on a cluster.

## Match events show in chat at `verbose` only

The agents' feed levels do not know `MatchStarted` and `MatchEnded`, so
`/cloud events` shows them only at `verbose`, together with every other note
of the operator. There each match prints a line of its own. A plugin
subscribed to `events()` gets each one at any level.

## An end the server did not answer in time can read `ended by request`

The operator marks a match as ended by request before it sends the end order,
and takes the mark back when the order cannot be sent or the server refuses
it. When the server does not answer within 2.5 seconds, the mark stays,
because the server may still act on the order, and it has no expiry. If the
match then ends by itself, its `MatchEnded` says `ended by request` and the
counter counts it under that reason. A retirement after that does not replace
the mark, since the reason marked first wins. Read from the code and not seen
happen.

## Some seats outlive a connect because the operator cannot give them back

The operator waits 2.5 seconds for a server to grant a seat and gives back one
granted later, as it gives back a player's seats on other servers once they are
seated. A seat whose player has not logged in lapses after 30 seconds on its
own, so most seats the operator cannot give back wait that long and no
longer: after an operator restart between the seat and the move, when a
server's stream is renewed while the operator waits and the release arrives
before the seat, and when a server leaves the proxies' table between the seat
and the move. The rest:

- An agent older than the release ignores it and keeps a seat for 300
  seconds, and a seat on another server whose player was seated elsewhere
  stays for the game's `rejoinSeconds` after they leave.
- A late grant to a player who is already on that server switches them into
  the match. The release takes the move back: before the switch has begun
  without a trace, and once it has begun by a second switch back with the
  replayed quit and join, `onLeave` and `onJoin`. When the old match has
  ended or has no free seat by then, the player is left without a seat and
  sent on through the way out. A release that comes once the switch has
  changed the seat, its fourth step, does not take the player out, because a
  seat whose player is on the server ends only when they leave it. The
  caller was told
  `UNAVAILABLE`, or the operator went on to another match and moved them
  there.
- The proxy holds a move behind an earlier connect of the same player that
  has not finished, a configuration phase included. A first seat whose move is
  held longer than 30 seconds has lapsed when the login arrives, and the seat
  check turns the player away. A seat the player held before and is asked for
  again keeps the five-minute bound. Read from the code and not seen happen.

Until such a seat lapses it counts against `maxPlayers`, is listed in
`MatchInfo.players()`, and lets the player through the
[seat check](../plugin-api/what-a-plugin-can-do.md#the-seat-check), so a small
match can read as full with nobody on it.

## The way out can misjudge where a proxy has room

When a match ends, the agent kicks each of its players for the proxy to move
them to its `fallbackGroups`, and it waits up to 30 seconds for room where
every proxy group with a proxy that is Ready, still holds players, or has
not reported to the operator lately falls back to ([What the server keeps
apart](../guides/matches.md#what-the-server-keeps-apart)). Its judgement and
the proxy's differ in four ways:

- A server the player's [join permission](../guides/join-permission.md)
  turns away counts as room for the agent. If it is the only room, the proxy
  disconnects the player.
- While a proxy group rolls out a changed `fallbackGroups`, its old proxies
  still use the old list and the picture names only the new one.
- The agent does not know which proxy the player is on, so a player whose
  proxy group has room can wait up to 30 seconds for another proxy group's
  list to have room too.
- A list that names only groups the server's picture leaves out, such as
  on-demand groups, cannot be judged. With no list left, room in any group
  without matches counts, and a proxy whose own list has none disconnects the
  player.

A host that sends its players on itself in `onEnd` avoids all four.

## A player who is dead when their match ends stays on the death screen

When a match ends, the agent sends each of its players to the holding world
once, as a task on the player's region (`matchGone` in the Paper agent's
`AgentPlugin`). A player who is dead then is not moved: during the death
animation the server refuses the teleport, as seen for a switch in `make
e2e-matches` on 2026-12-17, and after it the server drops a task that comes
due while its player is out of the world until the respawn. The way out's
check each second is dropped the same way, so the player is not kicked
either and stays on the death screen until they respawn. Without a seat the
agent's respawn rule does not apply, and the server puts them at their
respawn point, or at the main world's spawn without one. A respawn point in
the ended match's world, while it is still loaded, puts them back there until
the world keeper's next unload attempt sends them to the holding world: once
a second for the first 30 seconds of failed attempts, then every 30 seconds.
Read from the code and not seen happen beyond the refused teleport.

## An ended match's world stays loaded while a player of another match is in it

When a match ends, the world keeper sends everybody in its worlds to the
holding world, except a player whose present seat is in another live match
on this server: that match's host is taken to be placing them
(`placedElsewhere` in `MatchWorldKeeper`). The unload waits while anyone is
inside, so while such a player stays, the world stays loaded and its folder
stays on disk. That happens when the other match's host does not move them
out of the old world after a switch, or when a teleport took them into the
ended match's world while it was still live, which the teleport guard
allows. The keeper tries again once a second, after 30 seconds logs that it
could not unload the world with the players inside, and then tries every 30
seconds until they leave. Read from the code and not seen happen.

## Part of the match isolation has not run

`make e2e-matches` runs two match servers and a lobby, all Purpur, with a
stand-in game plugin and test clients that read the tab list, the player
entities they are shown and chat, and that speak, die, respawn and walk
through portals. [What has run](../guides/matches.md#what-has-run) lists
what its tests cover and when they passed. `make e2e-matches-canvas` runs
most of them, and one of its own, with the match group on Canvas.

Never run anywhere: an unload refused because a player is still inside the
world, two players of one match on different regions of one Canvas world,
and mobs and vehicles through a match's portals.

## The switch between two matches has run with LuckPerms only

At a [switch between two matches on one
server](../plugin-api/what-a-plugin-can-do.md#switching-between-two-matches-on-one-server)
the agent replays `PlayerQuitEvent` and `PlayerJoinEvent` to the listeners of
every plugin but its own and those `switchSkipPlugins` names. The e2e runs
switch clients with the stand-in game plugin, and `make
e2e-matches-luckperms` with LuckPerms 5.5.96, which loses a player's
permissions at the replay unless it is on the list (measured on 2026-12-17;
[The switch and
`switchSkipPlugins`](../guides/matches.md#the-switch-and-switchskipplugins)
has the result). No other third-party plugin has heard a replay. Protocol
libraries, version translators, and economy or stats plugins that save a
player's data at quit and load it at join are the likely ones; what a given
plugin does with the replay has to be tried on a group before players rely
on it. An economy plugin with a database, keeping a balance through a switch
and through a reconnect, is the case nobody has run.

## `/say` and a few other paths reach players of every match

The agent keeps chat, `/me` and team messages typed by a player inside the
sender's match. These still reach every player on the server: `/say`, `/me`
from the console, a `/me` or team message run inside another command such as
`execute as @s run me`, which all need operator rights, a `/me` reached
through an alias in `commands.yml`, a `me` or `teammsg` command another
plugin registers, and chat plugins that cancel the chat event and send their
own lines. [What players of different matches see and
hear](../plugin-api/what-a-plugin-can-do.md#what-players-of-different-matches-see-and-hear)
lists every path.

## A player of another match can be visible for a tick

Another plugin's `Entity.setVisibleByDefault` lifts every plugin's hide of
that player at once. The agent hides each pair again on the viewer's next
tick, so for one tick players of other matches see each other, on Purpur and
Canvas alike. On Canvas a viewer on another region than a newcomer also sees
the newcomer's tab entry for up to one tick after the login, until the hide
runs on the viewer's region.

## On Canvas, a hide across regions touches another region's tracker

The agent hides and shows a player on the viewer's region. When two players
stand on different regions, the call reaches the other player's entity
tracker from the viewer's thread. Between two worlds the agent gives no show
on Canvas, which [Canvas servers](../guides/canvas.md#match-worlds) explains,
but it still hides across worlds, and it hides and shows between two regions
of one world. Read from the bytecode of Canvas 26.3 build 991 and not
measured: such a call could race on the other region's tracker.

## On Canvas, a match world's unload still writes some chunks

Canvas's `unloadWorldAsync` writes every chunk not marked saved, whatever the
agent asks. The agent discards every level chunk the world holds and clears
the unsaved flag of unfinished ones first, which leaves chunks marked unsaved
again between the discard and the unload (probably by scheduled block or
fluid ticks; not checked), entity and point-of-interest chunks, and chunks that unloaded on their own
before the match ended: on 2026-12-17 a normal world with a player in it for
10 seconds still wrote 0.6 to 0.7 MB, and one a player had left for an end
world wrote 57 chunks (0.9 MB), deleted with the folder right after. See
[Canvas servers](../guides/canvas.md#match-worlds).
