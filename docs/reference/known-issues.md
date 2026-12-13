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

## A match group does not say which rule grew it, or that no plugin hosts its games

`status.matches` and `status.freeMatchPlaces` show a group's matches and free
places, but no condition says which rule grew a match group. A group that adds
a server while it has free slots to spare is keeping `spareMatches`.
`ScalingLimited` names `spareSlots` and `spareMatches` together in the
messages that report a shortfall, so it does not tell the two apart either. A
server whose plugin never calls `hostGame` still counts its `perServer` places
as free, in the sizing and in `status.freeMatchPlaces`, so a group whose host
plugin is missing or fails to load looks sized while every `startMatch` of its
games answers `UNAVAILABLE`. Nothing on the group says so; the refusals show
only in `spawnery_match_starts_refused_total{reason="no_server"}`.

## A match's end reason is text at the end of a message

`MatchEnded` carries why a match ended as the end of its message
(`match skyduel-3 of skyduel ended: server lost`). The Kubernetes event also
names it in its action (`EndMatchServerLost`), but `CloudEventInfo` has no
field for it, so a plugin that acts on the reason parses the text after the
last `: `.

## Match events show in chat at `verbose` only

The agents' feed levels do not know `MatchStarted` and `MatchEnded`, so
`/cloud events` shows them only at `verbose`, together with every other note
of the operator. At that level the feed merges the events of one kind and one
group that arrive within a second: two matches that end on one server in the
same second show as one line with the first one's note, and matches ending on
several servers as a count and the server names, without the reasons. A plugin
subscribed to `events()` gets each one.

## `kubectl get events` does not list matches

Kubernetes keeps one event series per key, and the key of a match event is
the `Server` with its resourceVersion, the type, the reason and the action,
one of `StartMatch`, `EndMatchFinished`, `EndMatchRequested`,
`EndMatchServerLost` and `EndMatchRetired`; the message is not in it. That
makes one series per server, kind and end reason while the `Server`'s
resourceVersion holds, and it moves whenever the `Server`'s status is
written. A further event with the same key joins the series when it comes
within six minutes of the last one, or up to twelve minutes, depending on
when the recorder sweeps its cache. The series shows the first match's
message and a count that is written at 2, then every 30 minutes and when the
series ends. So the events say whether a server starts and ends matches and
why they end, and on a busy match host they name only the first match.
Measured on 2026-12-13 against client-go's fake clientset: two events on one
object gave one Event with `series.count` 2; the minute figures are read in
client-go v0.36.0's `tools/events/event_broadcaster.go`. The cloud event feed
gets one event per match, and `spawnery_matches_ended_total` counts each.
[Events](../guides/matches.md#events) has the reasons.

## A start one server refused is not counted when another takes it

`spawnery_match_starts_refused_total` counts a start request once, and only
when the whole request is refused. A server that refuses order after order,
for heap or because it is shutting down, while another server takes each
match, leaves no trace in the metrics. The operator logs each refusal at debug
level (`--zap-log-level=debug`) as "a server refused a match".

## An end that never reached the server can read `ended by request`

The operator marks a match as ended by request before it sends the end order.
When the order cannot be sent, the server does not answer in time, or it
refuses, the mark stays, and when the match later ends by itself, its
`MatchEnded` says `ended by request` and the counter counts it under that
reason. A later retirement does not replace the mark either. Read from the
code and not seen happen.

## `server lost` can be recorded twice for one match

The orphan sweep forgets a pod that is gone and ends its matches as
`server lost`. A match report of that pod which the operator was still
admitting when the sweep ran puts the matches back, and the operator, finding
the agent forgotten, ends them again: a second `MatchEnded` with
`server lost`, counted twice. The window is the time between reading a report
and storing it. Read from the code and not seen happen.

## A match host can be judged on its player report before its match report

The operator holds a match host as holding matches until it has reported them
or 45 seconds have passed since the operator started. An agent sends its match
report as a separate message right after its player report. A host whose agent
reconnects later than those 45 seconds is therefore judged for a moment on its
players alone. If it is retiring with nobody on it, two reconciles inside that
gap could take it from `Retiring` to `Terminating` and end its matches with the
pod. This is read from the code and has not been seen happen. Closing it needs
the agent registry to know when a session began, so that a host can be held as
unreported for one report interval of its new session.

## Some seats outlive a connect because the operator cannot give them back

The operator waits 2.5 seconds for a server to grant a seat and gives back one
granted later, as it gives back a player's seats on other servers once they are
seated. These cases are out of its reach:

- An operator that restarts between the seat and the move forgets the seat it
  asked for, which then waits 300 seconds for a player who never comes.
- A server whose stream is renewed while the operator waits may get the
  release before the seat it gives back, and the late seat then waits 300
  seconds. This is read from the code and has not been seen happen.
- A server that leaves the proxies' table between the seat and the move,
  because its `maxStaleSeconds` ran out, it is being deleted or it lost
  readiness, fails the move at the proxy, and the seat waits 300 seconds too.
- An agent older than the release ignores it. A late seat then waits 300
  seconds as well, and a seat on another server whose player was seated
  elsewhere stays for the game's `rejoinSeconds` after they leave.
- A late grant to a player who is already on that server switches them into
  the match, with the replayed quit and join of a
  [switch](../plugin-api/what-a-plugin-can-do.md#switching-between-two-matches-on-one-server),
  and the host of the match they were in hears `onLeave`.
  The caller was told `UNAVAILABLE`, or the operator went on to another match
  and moved them there. The release does not take them out, because a seat
  whose player is on the server ends only when they leave it, and then without
  the rejoin time.

Until such a seat lapses it counts against `maxPlayers`, is listed in
`MatchInfo.players()`, and lets the player through the
[seat check](../plugin-api/what-a-plugin-can-do.md#the-seat-check), so a small
match can read as full with nobody on it.

## A player whose match ends can be disconnected although another group has room

When a match ends, the agent kicks each of its players with
`spawnery.match.ended` for the proxy to move them to its `fallbackGroups`. The
agent decides whether there is somewhere to go from its picture of the whole
network: a registered server with a free slot in any group without matches.
Only the proxy knows its own fallback groups. If those are full while another
group has room, the agent kicks once its 5 seconds of grace are over, and the
proxy, with nowhere to send the player, disconnects them. A host that sends
its players on itself in `onEnd` avoids this.

## Part of the match isolation is checked only by hand, and part not at all

`make e2e-matches` runs two match servers and a lobby, all Purpur, with a
stand-in game plugin and a test client that neither moves, dies nor reads chat
or the tab list. It shows a match's world created, kept from autosave,
unloaded and deleted, the startup sweep, every login landing at the holding
world's spawn, a player of an ended match reaching the lobby through the kick
and the proxy's rescue,
and a client switched between two matches of one server without a new login.
It also starts, lists and ends a match through `/cloud match` on the proxy's
console, follows `status.matches` and `status.freeMatchPlaces`, and sees the
`MatchStarted` and `MatchEnded` events for an end by request and for a lost
server. All six of its tests passed on 2026-12-14. `join` and `send` are not
in the run.

The rest ran by hand on 2026-12-13 with two real clients, on the network
`hack/matches-playground.sh` brings up: on Purpur, two matches on one server,
who sees whom in the world and the tab list, chat and death messages staying
inside a match, a respawn inside the match, a switch between the two matches
as it was before it replayed quit and join, the kick after the end, and a host
that connects its players to the lobby from `onEnd`; on Canvas, one match
cycle with a nether portal, a death and the kick. No automated run repeats any
of that, so a change to the listeners needs the same checks by hand.

Never run anywhere: the end exit and the end platform (the platform ran only
as a port in a test plugin), the teleport guard, the 30-second way out when
no group has room, an unload refused because somebody is inside, and two
players on different regions of a Canvas server.

## The switch between two matches has run with no third-party plugin

At a [switch between two matches on one
server](../plugin-api/what-a-plugin-can-do.md#switching-between-two-matches-on-one-server)
the agent replays `PlayerQuitEvent` and `PlayerJoinEvent` to the listeners of
every plugin but its own. Unit tests cover the six steps and the choice of
listeners, and `make e2e-matches` switches a client between two matches of one
Purpur server and checks that the stand-in game plugin hears both replays. No
other plugin has heard one. The ones likely to need `switchSkipPlugins` set up
a player's state at login, which is not replayed, or tie it to the connection,
and drop it at quit: permissions plugins, protocol libraries and version
translators. What a given plugin does with the replay has to be tried on a
group before players rely on it.

LuckPerms is one of them as far as its source reads; this was read and not
run. Its quit handler removes what it injected into the player at login, so a
switched player would be without any LuckPerms permission until they
reconnect, unless `LuckPerms` is in `switchSkipPlugins`.

None of the following has been checked by hand since the switch replays quit
and join. Each item says what a run should show, with two matches on one
server of `hack/matches-playground.sh`, on Purpur unless it says otherwise:

1. Two clients in one match, one of them switched to the other match: the one
   who stays loses sight of the switched player and drops them from the tab
   list once they reach the holding world, the switched player sees nobody
   there and the new match's players in its arena, and their chat reaches the
   old match until the seat changes.
2. LuckPerms with a permission that a command needs: the command is refused
   after a switch without the skip list and still works with `LuckPerms` on
   it, the line logged at load names it only in the first case, and a
   misspelt name draws the warning.
3. A player who dies, is seated in the other match on the death screen and
   respawns ten seconds later is switched after the respawn. With the new
   match ended while they are dead and a respawn point inside the old match's
   arena, they reach the holding world.
4. A player who disconnects right after the connect and rejoins within the
   new game's `rejoinSeconds` gets a real join into the new match with
   `onJoin`, after a replayed and a real quit.
5. An economy or stats plugin with a database keeps a balance changed in one
   match through a switch and through a reconnect.
6. On Canvas, where nothing of the switch has run: one switch with one
   client completes the teleport to the holding world, runs steps 4 to 6 on
   the player's region, and shows the new match's players within a second of
   arriving in its arena.

## `/me` and a few other paths reach players of every match

`/me` sends to every player on the server and fires no chat event, so the
agent cannot keep it inside a match. A group that hosts matches should deny
`minecraft.command.me`. The same holds for `/say`, which needs operator
rights, for `/teammsg` with a scoreboard team whose members play in several
matches, and for chat plugins that cancel the chat event and send their own
lines. [What players of different matches see and
hear](../plugin-api/what-a-plugin-can-do.md#what-players-of-different-matches-see-and-hear)
lists every path.

## Quit messages reach every match while a match host shuts down

A server disables its plugins before it disconnects its players. While it
stops, the agent no longer clears quit messages, so the players still
connected see "X left the game" for players of every match. Read from the
server's code (Purpur 26.3 build 2661), not seen in a run.

## The holding world's spawn is read once

The agent reads the main world's spawn when it is enabled, and every login
lands there. A `/setworldspawn` while the server runs moves where vanilla
spawns respawning players but not where the agent puts a login, for as long
as that server runs.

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
tracker from the viewer's thread. Read from the bytecode of Canvas 26.3 build
991 and not measured: two players of one match standing in two of its worlds
at nearby x and z, for example the arena and its nether, could race on that
tracker or leave a ghost body of one in the other's world. Nobody has run
that case yet.

## On Canvas, a match world is written to disk before its folder is deleted

Canvas's `unloadWorldAsync` saves the world's chunks although the agent asks
it not to: a void world measured several MB of region files on 2026-12-12,
written in the 0.4 to 1.7 s the unload takes, and deleted by the agent right
after. Every match on a Canvas server pays those writes for each of its
worlds. Whether a Canvas setting or another call avoids them was not
investigated. See [Canvas servers](../guides/canvas.md#match-worlds).
