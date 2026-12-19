# Canvas servers

[Canvas](https://canvasmc.io) is a fork of Folia: one Minecraft server whose
worlds are cut into regions that tick on several threads. A group runs it
with `software` and `type: canvas`, like any other
[server software](server-software.md), or from the single-build image
`ghcr.io/spawnery/canvas`. The pod contract, the agent, the join permission
and world sync are the same as on Purpur. What follows was measured on the
development VM on 2026-10-26 and 2026-10-27 with Canvas 26.3 build 991, or
read from Canvas's committed defaults and source.

For now, a group that sets Canvas's own configuration keys, or Folia's, needs
the single-build image. Only that image tells the renderer that the server is
Canvas. On the generic server image a `canvas` or `folia` group is rendered as
Paper, the renderer refuses an overlay carrying the keys under
[Configuration](#configuration), and the server does not start. A group that
leaves those keys alone runs on either. The example sets them, so it names the
image:

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: ServerGroup
metadata:
  name: survival
  namespace: minecraft
spec:
  networkRef:
    name: production
  type: Persistent
  image: ghcr.io/spawnery/canvas:26.3-0.41.0
  maxPlayers: 100
  configOverlay:
    name: survival-config
```

The tag is the Minecraft version and spawnery's image version, as for Purpur.
The operator does not know which of the two images a group runs.

## Plugins must declare Folia support

Canvas loads a plugin only if its `plugin.yml` or `paper-plugin.yml` says
`folia-supported: true`. It skips every other plugin at startup and logs one
line for each:

```
Could not load plugin 'Example' as it is not marked as supporting Folia!
```

The flag is the plugin author's statement that the plugin schedules through
the region schedulers. A plugin written for Paper
and Purpur usually makes no such statement and does not run on Canvas. The
spawnery agent declares it, and so can a plugin of yours that uses
`GlobalRegionScheduler`, `RegionScheduler` and `AsyncScheduler` instead of
`BukkitScheduler`. The [plugin API](../plugin-api/index.md) is unchanged.

## Configuration

The image sets `SPAWNERY_CONFIG_FLAVOR=canvas`, and for a group with
[`software`](server-software.md) of type `canvas` the operator sets it on the
pod. `spawnery-config` then renders the same files as for Purpur and also
declares Canvas's own keys, which matters for `spec.configOverlay` in two
places.

`paper-global.yml` accepts a `threaded-regions` section, which Canvas adds to
Paper's file:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: survival-config
  namespace: minecraft
data:
  paper-global.yml: |
    threaded-regions:
      threads: 8
      grid-exponent: 4
      scheduler: AFFINITY
```

`grid-exponent: 4` and `scheduler: AFFINITY` are Canvas's defaults. The
default for `threads` is `-1`, which leaves the count to Canvas.
`paper-world-defaults.yml` takes Canvas's own keys too. A Purpur group that
sets any of these is refused, like any key its server does not declare.

Canvas writes two more files on its first start, `config/canvas-server.yml`
and `config/canvas-worlds.yml`. The renderer does not write them, so an
overlay cannot reach them. They come in through
[`extraFiles`](plugins-from-a-volume.md#files-from-a-volume) like any other
file, at those paths in the claim or image.

## What the tick numbers mean

A Canvas server has no single tick. `/cloud info` and the metrics report the
worst live region: the lowest TPS and the highest MSPT among the regions of
all worlds. One region at 8 TPS shows as 8 TPS however many idle regions
surround it, and that is the figure its players feel. The windows are Paper's,
so the numbers compare with a Purpur server's: TPS over one minute, capped at
20, and MSPT over five seconds. With no live region, on an empty server, the
global tick's figures stand in, so the report is not zero.

## Commands

`/cloud execute` runs a command the way Canvas's console does, on the global
region thread. A command that needs a position's region is refused there:
`setblock` and `execute if block` answer "That position is not loaded" or
throw. The outcome still comes back with `ok: true` and Canvas's refusal in its
output, because `ok` means the command is known, as on Purpur. `say` and
`list` work. The agent does not route a command to a region, since a command
line names no position.

## World sync

[Worlds in an object store](object-store-worlds.md) work on Canvas. A snapshot
waits for every region to save before the world is flushed, so it holds every
chunk that was dirty when the snapshot was asked for.

Global data (scoreboards, maps, command storage) has its own autosave on
Canvas. The snapshot's autosave freeze does not stop it, so those files can
change while a snapshot is copied.

## Match worlds

A Canvas group can host [matches](../plugin-api/what-a-plugin-can-do.md#running-matches),
each in worlds of its own, as a Purpur group can. The agent finds Canvas's own
calls and events at runtime; what differs was measured on the development VM
on 2026-12-12 and 2026-12-13 with Canvas 26.3 build 991 beside Purpur 26.3
build 2661, both started as plain `java` processes with a test plugin and a
client that holds a connection but never moves. The test plugin created,
entered, unloaded and deleted worlds, ten cycles of each kind.
`make e2e-matches-canvas` runs the agent's match code on two Canvas servers
with the stand-in game plugin and test clients: a match's worlds from their
creation to their deleted folders, the seat check, the
[switch between two matches on one
server](../plugin-api/what-a-plugin-can-do.md#switching-between-two-matches-on-one-server),
who sees and hears whom, the way out, the teleport guard and portals. All
eleven of its tests passed on 2026-12-17 with Canvas 26.3 build 991.

- Creating a world works only on the global tick. From any other thread
  Canvas throws `IllegalStateException: Cannot create worlds off global tick`.
  In a run of ten each, a void world took 20 to 44 ms and a normal one 0.71
  to 1.26 s; Purpur's run of ten normal worlds took 0.66 to 1.08 s.
  [The worlds of a match](../plugin-api/what-a-plugin-can-do.md#the-worlds-of-a-match)
  has the full table.
- Unloading through `Bukkit.unloadWorld` always throws
  `UnsupportedOperationException: Unsupported in region threading`. Canvas has
  its own `Server.unloadWorldAsync(world, save, callback)`, which the agent
  calls. It returns at once, and the callback runs 0.4 to 1.7 s later on a
  thread of its own named `<world> shutdown thread`. With a player inside it
  answers `FAIL_PLAYERS_PRESENT` and throws nothing. Ten cycles left no world
  object reachable and the heap no higher than before.
- Canvas never reads the `save` argument: its unload writes every chunk not
  marked saved. Before the unload the agent therefore discards every level
  chunk the world still holds on its region, with `unloadChunk(x, z, false)`
  while it is loaded and by clearing its unsaved flag once it has left full
  status, clears the flag of the chunks below that, then unloads on the next
  global tick. Measured on 2026-12-17 on a plain Canvas process with view
  distance 10 and a client in the world for 10 seconds: a void world wrote
  9.1 MB of region files before this and about 2.6 KB of data files after it,
  a normal world 13.4 MB before and 0.6 to 0.7 MB after. A client that went
  from a normal world into an end world, sat through the credits and quit
  left 368 chunks (4.6 MB) and 643 chunks (2.9 MB) written before the level
  chunks past full status were discarded too, and 57 chunks (0.9 MB) and none
  (0.15 MB) after. What is still written is listed in
  [known issues](../reference/known-issues.md#on-canvas-a-match-worlds-unload-still-writes-some-chunks).
  The agent deletes the folder in the callback, so nothing stays. Purpur
  writes no chunks at its unload.
- `unloadWorldAsync` fires Canvas's `WorldUnloadAsyncEvent` and never
  `WorldUnloadEvent`. The agent listens to both, so a match world that a game
  plugin unloads itself leaves the match's `worldNames()` at once.
- Canvas marks a joining player in the world their saved data names and
  clears the mark in the world they spawn in. The holding world's spawn moves
  a login to another world, which left the mark behind, and Canvas then
  answered every unload of that world with `FAIL_PLAYERS_JOINING`; seen on a
  local Canvas process on 2026-12-17. The agent moves the mark to the world
  the player spawns in.
- `teleportAsync` fires Canvas's `EntityTeleportAsyncEvent` and never
  `PlayerTeleportEvent`. The agent listens to both, so the teleport guard
  that keeps players out of an ended match's worlds holds on Canvas too.
- `PlayerChangedWorldEvent` does not fire for `teleportAsync` into or out
  of a world; on Purpur it does. The agent's once-a-second check per player
  notices a player entering or leaving the holding world instead, so on Canvas
  that takes up to a second to change who sees whom.
- `showPlayer` between two players in different worlds throws
  `IllegalStateException: World mismatch` after it has sent the target's
  player entity, so the viewer sees a body that is not there. In an e2e run
  on 2026-12-17 the viewer was shown it in 116 of 202 samples, about 2.3
  seconds. On Canvas the agent therefore shows two players of one match to
  each other only while they stand in one world, and they are missing from
  each other's tab list while they stand in two. Within one world they see
  each other as on Purpur.
- Canvas sends the respawn packet after a dimension change before it places
  the player in the new world. A command the client sends in that moment is
  refused with `chat.disabled.options`; seen in an e2e run on 2026-12-17.
- Portals fire none of Paper's portal events and no `PlayerTeleportEvent`.
  Every traversal, a player's or a mob's, nether or end, fires Canvas's
  `EntityPortalAsyncEvent` on the entity's region thread, which the agent
  answers. Setting its target to `null` throws in the entity tick and
  disconnects the player, so the agent cancels instead. Canvas builds the end
  platform in the target world itself. On the way back from a match's nether
  Canvas built a new portal rather than finding the one the player came
  through; Purpur found it. Leaving an end is a respawn through
  `PlayerRespawnAsyncEvent`. Canvas shows the end credits the first time a
  player leaves any world of the end type, where Paper and Purpur show them
  only for the server's own end, and the player stays in the end until the
  client says the credits are over. The agent denies
  `PlayerViewEndCreditsEvent` for a match's end, so the player leaves it at
  once, as on Purpur.
- A respawn after death fires only `PlayerRespawnAsyncEvent`, never
  `PlayerRespawnEvent`. Read from the server's code, not measured.

Also read from the server's code and not measured: that a login fires
`AsyncPlayerSpawnLocationEvent`, which puts every login at the holding world's
spawn; that `PlayerJoinEvent` fires on the newcomer's region, so the hides a
login decides for the newcomer run before the server sends the tab list; that
`Player.getWorld` still names the world a player died in or leaves while
`PlayerRespawnAsyncEvent` runs, which the respawn rule reads; and that
looking a world up by its key is safe on a region thread, which the portal
rule does to find a sibling world. The agent hides and shows a player on the
viewer's region. A viewer on another region can see a newcomer's tab entry
for up to one tick, and a hide or show between two regions touches the other
player's tracker from the viewer's thread, which may race; see
[known issues](../reference/known-issues.md#on-canvas-a-hide-across-regions-touches-another-regions-tracker).

`unloadWorldAsync`'s answers are an enum the agent maps by name. When the
Canvas pin moves, measure them again.

## What is not there

- No startup cache. `--aot-cache` is Purpur's: a Canvas group starts as it does
  with the flag off, and the `purpur-aot` images are not pulled for it.

The login gate works as on Purpur. A group that enforces playable slots or a
[join permission](join-permission.md) refuses and admits players on Canvas.
