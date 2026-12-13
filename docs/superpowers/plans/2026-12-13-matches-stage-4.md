# Matches, Stage 4 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** On a server that hosts matches, each match lives in its own worlds, which the agent keeps unsaved and deletes after the match; players see, hear and respawn only within their match; portals stay inside a match's set of worlds; and a player whose match ended under them is held safe and then sent to the proxy's fallback groups.

**Architecture:** `MatchHosts` stays the owner of seats and match state. It tells a new seam, `SeatChanges`, when a present player's seat changes and when an ended match has been torn down. Each rule of spec 5.7 is one small Kotlin class with injected platform calls and plain JUnit tests, plus one thin Bukkit listener: `MatchWorldKeeper` (worlds), `HoldingWorld` and `WayOut` (the holding world and the unseated player's way out), `Visibility`, `MatchChat`, `RespawnRule`, `PortalRule`. Unloading a world is the one call that differs between the images, so it joins `ServerPlatform`, which already has a Paper and a Canvas implementation. A player without a seat leaves through a kick that the proxy's existing rescue turns into a move to its fallback groups.

**Tech Stack:** Java (`agent/api`), Kotlin (`agent/common`, `agent/paper` with its `canvas` source set, JUnit), Go only for the e2e test. No proto, no CRD, no operator change.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`, stage 4 of its section 9: section 5.7 in full and the world part of 5.9 (`Match.worldName`, `Match.worldNames`, `SpawneryApi.matchOfWorld`). The measurements in `.superpowers/sdd/s4-measurements.md` (2026-12-12/13, Purpur 26.3 build 2661, Canvas 26.3 build 991) overrule the spec where they disagree. This plan builds on `feat/matches-stage-3`, which is not released.

## What this stage leaves out

- The in-process switch with replayed quit and join (5.8) and `switchSkipPlugins` are stage 5. A player seated in another match on the same server still changes seats in place, and only the two hosts hear it. What this stage adds around that: their visibility and their chat follow the new seat at once. Where they stand stays the host plugin's business.
- Commands, cloud events, status and metrics are stage 6.
- Datapack worldgen per match. The measurements show a runtime world takes a datapack's terrain only through a world preset override selected with `WorldType`, and a datapack's own dimension exists once. Nothing is built for it; the docs say what was measured and that a game needing datapack dimensions takes a match group of its own.

Decisions where the spec leaves a choice or the measurements overrule it (my calls, Paul has not been asked):

- Per-match worlds work on both images, so the spec's fallback (`hostGame` fails on a regionized server) is dropped. Cost if wrong: none known; upstream Folia is not one of our images and stays unmeasured.
- `Match.worldName(name)` returns `<match id>_<name>`, where `name` matches `[a-z0-9][a-z0-9_-]{0,31}` (else `IllegalArgumentException`). The plugin passes it to `new WorldCreator(String)`, which keys the world `minecraft:<that name>` and puts it in `world/dimensions/minecraft/<that name>` (measured). The nether and end of a set are `worldName(name + "_nether")` and `worldName(name + "_the_end")`. Cost if wrong: a name Paper would key differently is refused rather than mis-recognised.
- The agent recognises a match world by its key's value (`World.getKey().value()`), which starts with a lowercase UUID and `_`. A plugin that creates the world under its own namespace is still recognised; `matchOfWorld` applies the same parse to the string it is given. Cost if wrong: none, the two agree for every world made from `worldName`.
- `worldNames()` is the names of the match's worlds loaded on this server now, sorted; empty after the teardown.
- The holding world is the server's main overworld (`server.worlds[0]`), where every login lands. Cost if wrong: a game wanting another holding place needs a later field.
- Seats are dropped after `onEnd`, as the spec's teardown order says, not when the state becomes `ended` as stage 2 built it. During `onEnd` the players of the match still see and hear each other and `Match.players()` still lists them; the match is out of the report, takes no new seat and admits no login. Cost if wrong: a host that relied on an empty `players()` in `onEnd`; the behaviour is unreleased.
- The way out is a kick with the translatable `spawnery.match.ended`. The Velocity agent's existing `Rescue` catches every kick and sends the player to its `fallbackGroups`, skipping match groups and this server; with nothing to send them to, the proxy disconnects them with that message. Only the proxy knows its fallback groups and the operator's `MovePlayer` is a broadcast, so neither the server nor the operator can pick for it without a wire addition. The 30 seconds become: the agent kicks at once when its network picture shows a registered server with a free slot in a group without matches, and otherwise waits until one appears or 30 seconds have passed. No wire change. Cost if wrong: a player whose proxy's fallback groups are full while another group has room is disconnected at once instead of after 30 seconds; the remedy is an operator-side fallback move, which is a wire addition.
- Visibility is symmetric and keyed on the present seat: two players see each other only when both are seated present in the same match and neither is in the holding world. Hiding uses the plugin-keyed `hidePlayer(plugin, target)`, which another plugin's `showPlayer` cannot lift (Task 6 confirms this in both servers' bytecode), and the agent only ever shows a pair it hid itself.
- Whether a player is in the holding world is read every second on the player's region, and at once on `PlayerChangedWorldEvent` where it fires. `EntityPostTeleportAsyncEvent` is not used: it is unmeasured, and a one-second lag in the tab list costs nothing. Every other rule reads the world at the moment of its own event.
- An unseated player's chat reaches only themselves and the console.
- Unloads are retried every second while the world still has players or a refusal comes back, with one warning after 30 seconds, then every 30 seconds with the sweep. A teleport into a world whose match is not live is cancelled.
- "Unload without saving" cannot be had literally: Canvas writes the chunks at unload and Purpur the world's small `data/*.dat` files. Autosave off keeps chunks unwritten while the world lives; the folder is deleted once the unload has completed (asynchronously on Canvas) and the startup sweep removes leftovers.

## Global Constraints

- The isolation exists only on a server whose `SPAWNERY_GAMES` is non-empty (`MatchHosts.listsGames`). On every other server no listener is registered, no timer runs and nothing changes. Task 4, the first to register a listener, says so in its commit body.
- Everything runs on the region the player or the world belongs to, and the agent keeps `folia-supported: true`. World unloads, the sweeps and the teardown run on the global region (`globalRegionScheduler`; on Purpur the main thread). Per-player work (teleport, hide, show, kick, the one-second check) runs on the player's scheduler. Folder deletion runs on the async scheduler. No Bukkit call from the gRPC thread or from Canvas's `<world> shutdown thread`.
- The agent creates no world. The docs tell plugin authors to call `createWorld` on the global region (Canvas refuses it elsewhere) and that a normal world blocks that thread for 0.7 to 2.5 s (measured); void or pre-generated worlds avoid it.
- Events the agent listens to, and nothing else, so the docs can list them: `WorldInitEvent`, `WorldLoadEvent`, `WorldUnloadEvent` (MONITOR, read only); `PlayerTeleportEvent` (HIGHEST, cancels a teleport into a world of a match that is not live); in the holding world at LOWEST, cancelling, so a later listener may deliberately uncancel: `EntityDamageEvent`, `FoodLevelChangeEvent`, `BlockBreakEvent`, `BlockPlaceEvent`, `PlayerBucketEmptyEvent`, `PlayerBucketFillEvent`, `HangingBreakByEntityEvent`, `PlayerInteractEvent`, `PlayerInteractEntityEvent`, `PlayerDropItemEvent`, `EntityPickupItemEvent`; `AsyncChatEvent` (HIGHEST, ignoring cancelled, removes player viewers outside the sender's match); `PlayerDeathEvent` and `PlayerAdvancementDoneEvent` (HIGHEST, take the message and send it to the match); `PlayerJoinEvent` and `PlayerQuitEvent` (HIGHEST, clear the message); `PlayerRespawnEvent` (HIGHEST, rewrites only a location that would leave the match); `PlayerChangedWorldEvent` (MONITOR); the portal event Task 9 settles (HIGHEST). Visibility changes no event.
- Teardown of a match, in this order: state `ended` and reported; `onEnd` on the global region; seats dropped, visibility recomputed, every player still seated present in it and everybody in its worlds sent to the holding world; unseated players leave by the way out; its worlds unloaded and their folders deleted. Exactly-once `onEnd`, the outcome-before-report order and `onEnd` waiting for `onStart` stay as stages 1 and 2 built them.
- A match world never autosaves, is deleted after its match, and no folder whose name carries a match prefix survives a start. Every 30 seconds a loaded match world whose match is not live is torn down the same way.
- `spawnery-api`: additions only, with Javadoc that says the agent implements `Match`. A proxy's `matchOfWorld` throws `UnsupportedOperationException`, as `matchOf` does.
- No wire change: `internal/agentpb/testdata/agent.wire.golden` must not move. No pod change: `internal/podspec/hash_golden_test.go` must not move. `agent/deps.json` does not move.
- `make agent` builds both plugins through Nix, which reads the git index: `git add` new files first.
- Nothing in this repository names a network that uses it. Examples use the invented games `skyduel` and `tower`.
- Commits: Conventional Commits with a scope, body wrapped at 72. No version bump and no release here. No line anywhere names a tool or assistant as author.
- Docs record measurements with date, server build and what was run, as `docs/guides/canvas.md` does.
- The repo has a `.codegraph/` index: use `codegraph explore "<symbols>"` (or the `codegraph_explore` MCP tool) before grep/Read.
- Code comments follow the repo's rule: none unless a reader could not derive it from the code.

## Review Focus

- **A match that ends while a player is teleporting into its world.** On Purpur an unload succeeds while the player is still in flight. Task 5 tests `a teleport into a world of an ended match is cancelled` and `an unload is attempted no earlier than the tick after the teardown`.
- **An unload refused because somebody is still inside.** Task 5 tests `a refused unload sends the players to the holding world again and retries every second`, `a warning names the world once after 30 seconds of refusals`, and that the folder is deleted only after `UNLOADED`.
- **A plugin creating a prefixed world for a match that is not live.** Task 5 tests `such a world gets autosave off at init and is torn down by the next sweep, not at creation`.
- **A player in the holding world when the server shuts down.** Task 5 tests `after shutDown nothing is unloaded, teleported or scheduled` and `the startup sweep deletes a folder left by a stop`; Task 4 that the way out kicks nobody after shutdown, since the server's own stop does.
- **A sweep racing a match that has just started.** A match is live from the accepted start, before `onStart`. Task 5 tests `a world created in onStart is never swept`, with the sweep run between the start and `onStart`.

---

### Task 1: The world part of the API

**Files:**
- Modify: `agent/api/src/main/java/cloud/spawnery/agent/api/Match.java`, `MatchHost.java`, `SpawneryApi.java`, `agent/api/src/test/java/cloud/spawnery/agent/api/FakeApi.java` and any other test implementation of `SpawneryApi` or `Match` the build names
- Modify: `agent/common/src/main/kotlin/cloud/spawnery/agent/Matches.kt` (`MatchHosting`), `MirrorApi.kt`, their tests
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchWorlds.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/MatchWorldsTest.kt`
- Modify: `MatchHosts.kt`, `MatchHostsTest.kt`

**Interfaces:**
- Produces:
  - `Match`: `String worldName(String name);` and `List<String> worldNames();`.
  - `SpawneryApi`: `Optional<Match> matchOfWorld(String worldName);`.
  - `MatchHosting.matchOfWorld(worldName: String): Match?`; `MirrorApi.matchOfWorld` delegates and throws on a proxy.
  - `object MatchWorlds { val PREFIX: Regex; fun name(matchId: String, name: String): String; fun matchOf(keyValue: String): String?; fun setOf(keyValue: String): String?; const val NETHER = "_nether"; const val END = "_the_end" }`. `PREFIX` is `^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})_`. `setOf` strips one trailing `_nether` or `_the_end`.
  - `MatchHosts(..., worldsOf: (matchId: String) -> List<String> = { emptyList() })`; `Hosted.worldName` calls `MatchWorlds.name`, `worldNames()` is `worldsOf(id).sorted()`; `MatchHosts.matchOfWorld` parses and returns a live match only; `MatchHosts.isLive(matchId: String): Boolean`.
- Javadoc says: the name goes to `new WorldCreator(String)` on the global region; the plugin creates and populates the world, the agent turns its autosave off, moves anybody in it to the holding world after `onEnd`, unloads it and deletes its folder; sibling names for the nether and end; a portal leads only within a set; nothing of a match world is kept; `worldName` works after the end too, `worldNames` is empty then; `onEnd` now sees the match's players, who lose their seats after it returns and are sent to the holding world and on to the proxy's fallback groups; `Match.end()` loses the sentence that its players stay without a seat.

- [ ] **Step 1: Write failing tests.** `MatchWorldsTest`: `a world name is the id, an underscore and the name`; `a name outside the pattern is refused` (`""`, `"Arena"`, `"a/b"`, 33 characters); `a key value with a match prefix names its match`; `a world without the prefix, or with an uppercase id, names none`; `the nether and end of a set belong to the set`. `MatchHostsTest`: `matchOfWorld finds a live match by its world`; `matchOfWorld is empty for an ended match and a plain world`. Common: `matchOfWorld throws on a proxy`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(api): a match names its worlds`.

### Task 2: Teardown after `onEnd`

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/SeatChanges.kt`
- Modify: `MatchHosts.kt`, `MatchSeats.kt`, `MatchHostsTest.kt`

**Interfaces:**
- Produces:
  - `interface SeatChanges { fun seatsChanged(players: Collection<UUID>); fun matchGone(match: String, players: List<UUID>); companion object { val NONE: SeatChanges } }`. `seatsChanged` comes from any thread, never under the lock, after a present player's seat appears, moves or goes. `matchGone` comes once per ended match, on the global region, after `onEnd` returned (or at once for a match that ended before its `onStart`), after its seats were dropped; `players` are those who were seated present in it.
  - `MatchHosts(..., seatChanges: SeatChanges = SeatChanges.NONE)`. `finish` no longer drops seats. A new private `tearDown(match)` drops them and calls `seatsChanged` then `matchGone`. `admits`, `holdsSeat` and `arrived` count a seat only in a live match. `MatchHosts.seatOf(player: UUID): String?` is the match of a present seat, including a match ended and not yet torn down; `MatchHosts.presentIn(match: String): List<UUID>`.

- [ ] **Step 1: Write failing tests** in `MatchHostsTest.kt`: `a host sees its players in onEnd and they lose their seats after it`; `matchGone follows onEnd once, with the players who were present`; `a match ended before onStart is torn down without onEnd`; `a match whose onStart throws is torn down after its onEnd`; `a pending seat in an ended match admits no login`; `an ended match takes no seat and leaves the report before onEnd`; `seating a present player elsewhere tells seatsChanged`; `arrival and quit tell seatsChanged`; `no SeatChanges call happens under the lock` (the fake calls back into `report()` from inside each callback). The existing exactly-once and ordering tests stay green unchanged.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): a match's seats outlive its onEnd`.

### Task 3: Unloading a world on Paper and on Canvas

**Files:**
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/ServerPlatform.kt`, `agent/paper/src/canvas/kotlin/cloud/spawnery/agent/paper/canvas/CanvasPlatform.kt`
- Test: `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/PlatformsTest.kt`

**Interfaces:**
- Produces:
  - `enum class WorldUnload { UNLOADED, REFUSED, STOPPED }`. `STOPPED` means stop trying: the server is shutting down or cannot unload at all.
  - `ServerPlatform.unloadWorld(world: World, done: (WorldUnload) -> Unit)`, called on the global region. `done` may run on any thread.
  - `PaperPlatform`: `Bukkit.unloadWorld(world, false)`, `true` to `UNLOADED`, `false` to `REFUSED`, `UnsupportedOperationException` to `STOPPED` (logged once by the caller; upstream Folia).
  - `CanvasPlatform`: `server.unloadWorldAsync(world, false) { done(canvasUnload(it.name)) }`.
  - `fun canvasUnload(result: String): WorldUnload` in the main source set, so the mapping is tested without Canvas: `SUCCESS` to `UNLOADED`; `FAIL_IS_SHUTDOWN` and `FAIL_IS_OVERWORLD` to `STOPPED`; every other name, unknown ones included, to `REFUSED`.

- [ ] **Step 1: Write failing tests** in `PlatformsTest.kt`: `every Canvas unload result maps as measured` (each of the eight names in the report); `an unknown Canvas result is a refusal`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.** The canvas source set must compile (`compileCanvasKotlin` is part of `make agent`).
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): unload a world on Paper and on Canvas`.

### Task 4: The holding world and the way out

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/HoldingWorld.kt`, `HoldingWorldListener.kt`, `WayOut.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/WayOutTest.kt`, `HoldingWorldTest.kt`
- Modify: `AgentPlugin.kt`

**Interfaces:**
- Consumes: Task 2 (`seatOf`, `SeatChanges`).
- Produces:
  - `class HoldingWorld(val name: String)` with `fun protects(entityWorld: String): Boolean` and the spawn: on enable, the holding world's spawn radius game rule is set to 0 on the global region (read the 26.3 constant's name in `paper-repo` with `javap` first). `send(player)`: on the player's scheduler, `teleportAsync(holding.spawnLocation)` unless already there.
  - `HoldingWorldListener` cancels the events the Global Constraints list, at LOWEST, when the entity or player is in the holding world. `PlayerInteractEvent` is denied with `setUseInteractedBlock(DENY)` and `setUseItemInHand(DENY)`. Portals in the holding world are Task 9's.
  - `object MatchEnded { const val KEY = "spawnery.match.ended"; fun message(): Component }` with fallback text `Your match has ended.`, built like `SeatDoor.refusal`.
  - `class WayOut(clockMillis: () -> Long)` with `fun check(player: UUID, seated: Boolean, somewhereToGo: Boolean): Boolean` (true: kick now), `fun forget(player: UUID)` and `fun shutDown()`, which `onDisable` calls. Unseated and `somewhereToGo`: kick at once. Unseated without: kick once 30 000 ms have passed since the player was first seen unseated. Seated: forget. After `shutDown()` it never kicks.
  - `somewhereToGo` is `mirror.servers().any { it.registered && it.players < it.slots && !mirror.hostsMatches(it.group) }`.
  - A per-player check, started on `PlayerJoinEvent` (MONITOR) as `player.scheduler.runAtFixedRate(plugin, task, null, 20, 20)`: it reports the player's holding-world presence to `Visibility` (Task 6 wires it) and kicks with `MatchEnded.message()` when `WayOut.check` says so. `PlayerQuitEvent` calls `forget`.
  - `SeatChanges.matchGone` sends every listed player to the holding world; Task 5 adds the worlds' retirement after it.

- [ ] **Step 1: Write failing tests:** `WayOutTest`: `a seated player is never kicked`; `an unseated player with somewhere to go is kicked at once`; `an unseated player with nowhere to go is kicked after 30 seconds and not before`; `a player seated again inside the 30 seconds is not kicked`; `nobody is kicked after shutdown`. `HoldingWorldTest`: `the holding world is protected and a match world is not`; `the message is translatable under spawnery.match.ended`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.** Confirm in `RescueTest.kt` that a kick from a match host lands in the next fallback group (add `a kick from a match host goes to a fallback group that is not a match group` if no test says it already).
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): a holding world, and a way out of it`.

### Task 5: Match worlds

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchWorldKeeper.kt`, `MatchWorldListener.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/MatchWorldKeeperTest.kt`
- Modify: `AgentPlugin.kt`

**Interfaces:**
- Consumes: Tasks 1 to 4 (`HoldingWorld.send` is `toHolding`).
- Produces:
  - `interface WorldOps { fun loaded(): List<String>; fun folder(world: String): Path?; fun playersIn(world: String): List<UUID>; fun setAutoSave(world: String, on: Boolean); fun unload(world: String, done: (WorldUnload) -> Unit) }`, every method on the global region, keyed by key value. `BukkitWorldOps(server, platform)` implements it; `playersIn` filters `server.onlinePlayers` by world, so it never asks a world for its entity list.
  - `class MatchWorldKeeper(ops: WorldOps, isLive: (String) -> Boolean, toHolding: (UUID) -> Unit, offTick: (Runnable) -> Unit, deleteTree: (Path) -> Unit, clockMillis: () -> Long, warn: (String, Throwable?) -> Unit)` with `fun initialised(world: String)` (autosave off, tracked), `fun unloaded(world: String)`, `fun namesOf(match: String): List<String>` (thread-safe), `fun retire(match: String)`, `fun tick()`, `fun sweep()`, `fun sweepFolders(dimensions: Path)`, `fun refusesTeleportInto(world: String): Boolean`, `fun shutDown()`.
  - `retire` marks every loaded world of the match closing and sends `playersIn` of each to the holding world. `tick` makes one unload attempt per closing world, no earlier than the tick after it was marked: players still inside are sent again and the attempt waits; `REFUSED` retries next second; after 30 seconds of failed attempts it warns once naming the world and its players, then tries only at `sweep`; `UNLOADED` deletes the folder captured before the unload, through `offTick`; `STOPPED` gives up and leaves the folder to the startup sweep. A world that is no longer loaded when its turn comes is deleted straight away.
  - `sweep` (every 600 ticks) retires every loaded match world whose match is not live, and reconciles tracking against `ops.loaded()`.
  - `sweepFolders` deletes every directory `<dimensions>/<namespace>/<name>` whose name matches `MatchWorlds.PREFIX`; it runs in `onEnable` with `server.worlds[0].worldFolder.toPath().resolve("dimensions")`, before the session starts, so no match can be live.
  - `refusesTeleportInto` is true for a match world that is closing or whose match is not live. It is Purpur's guard; whether `PlayerTeleportEvent` fires for `teleportAsync` on Canvas is not measured, and there `unloadWorldAsync` refuses with `FAIL_PLAYERS_JOINING` instead.
  - `MatchWorldListener`: `WorldInitEvent` and `WorldLoadEvent` (MONITOR) call `initialised` for a match world; `WorldUnloadEvent` (MONITOR, not cancelled) calls `unloaded`; `PlayerTeleportEvent` (HIGHEST, ignoring cancelled) cancels when `refusesTeleportInto(to.world)`.
  - `AgentPlugin`, when `listsGames`: builds the keeper, passes `worldsOf = keeper::namesOf` to `MatchHosts`, makes its `SeatChanges.matchGone` call `retire` after the players were sent, adds `keeper.tick()` to the one-second global timer, schedules `sweep` every 600 ticks, calls `shutDown` in `onDisable` before `matchHosts.shutDown()`.

- [ ] **Step 1: Write failing tests** in `MatchWorldKeeperTest.kt` with a fake `WorldOps`: `a match world gets autosave off at init and a plain world does not`; `retire sends everybody in the match's worlds to the holding world`; `an unload is attempted no earlier than the tick after the teardown`; `the folder is deleted off the tick after UNLOADED and not before`; `a refused unload sends the players to the holding world again and retries every second`; `a warning names the world once after 30 seconds of refusals`; `STOPPED leaves the folder`; `a teleport into a world of an ended match is cancelled`; `such a world gets autosave off at init and is torn down by the next sweep, not at creation`; `a world created in onStart is never swept` (with a real `MatchHosts`: accepted start, sweep, then `onStart` creates the world, sweep again); `a world retired by its match and by the sweep is unloaded once`; `after shutDown nothing is unloaded, teleported or scheduled`; `the startup sweep deletes a folder left by a stop` (a temp directory with `minecraft/<uuid>_arena`, `other/<uuid>_x` and `minecraft/lobby`; the first two go, the third stays); `worldNames lists the loaded worlds of the match only`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): a match's worlds are not saved and go with it`.

### Task 6: Visibility

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/Visibility.kt`, `VisibilityListener.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/VisibilityTest.kt`
- Modify: `AgentPlugin.kt`

**Interfaces:**
- Consumes: Task 2, Task 4's per-player check.
- Produces:
  - `data class Place(val seat: String?, val holding: Boolean)` and `fun visible(viewer: Place, target: Place): Boolean`: both seats non-null and equal, neither holding.
  - `class Visibility(apply: (viewer: UUID, target: UUID, visible: Boolean) -> Unit)` with `fun placed(player: UUID, place: Place)`, `fun left(player: UUID)`. A change of one player's place applies every pair it changes, both directions. It tracks which pairs it hid and asks `apply(.., true)` only for those, so it never lifts a hide of another plugin.
  - `apply` runs on the viewer's scheduler: `hidePlayer(plugin, target)` or `showPlayer(plugin, target)`.
  - Places come from `SeatChanges.seatsChanged` (seat from `matchHosts.seatOf`, holding as last known), the per-player check (holding), `PlayerJoinEvent` (MONITOR, after the seat door's arrival), `PlayerChangedWorldEvent` (MONITOR) and `PlayerQuitEvent` (MONITOR, `left`).

- [ ] **Step 1: Read the platform.** In `paper-repo` and `canvas-repo`, `javap -c` on `CraftPlayer.showPlayer(Plugin, Player)` and `hidePlayer(Plugin, Player)`: confirm a show removes only the calling plugin's hide. Write the result into the task's report; if either server differs, add a `PlayerShowEntityEvent` (MONITOR) handler that re-applies the rule, and say so in Task 10's docs.
- [ ] **Step 2: Write failing tests** in `VisibilityTest.kt`: `players seated in one match see each other`; `players in two matches do not`; `a player in the holding world sees nobody and nobody sees them`; `an unseated player sees nobody`; `a seat changing in place hides the old match and shows the new one`; `a pair the agent never hid is never shown`; `a quit forgets the player and a rejoin recomputes`.
- [ ] **Step 3: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 6: Commit** `feat(paper): players see their own match only`.

### Task 7: Messages

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchChat.kt`, `MatchChatListener.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/MatchChatTest.kt`
- Modify: `AgentPlugin.kt`

**Interfaces:**
- Consumes: Task 2 (`seatOf`, `presentIn`).
- Produces:
  - `fun hears(senderSeat: String?, sender: UUID, viewerSeat: String?, viewer: UUID): Boolean`: the sender always, otherwise both seats non-null and equal.
  - `MatchChatListener`: `AsyncChatEvent` (HIGHEST, ignoring cancelled) removes from `viewers()` every `Player` for whom `hears` is false; non-player audiences, the console among them, stay. `PlayerDeathEvent` (HIGHEST) takes `deathMessage()`, sets it to null and, when the death world's `SHOW_DEATH_MESSAGES` rule allows, sends it to `presentIn(seat)` and the console; an unseated player's goes to the player and the console. `PlayerAdvancementDoneEvent` (HIGHEST) does the same with `message()` when it is not null. `PlayerJoinEvent` and `PlayerQuitEvent` (HIGHEST) set their message to null.

- [ ] **Step 1: Write failing tests:** `players of one match hear each other`; `a player of another match does not`; `an unseated sender reaches only themselves`; `a sender in a match that has ended and is not yet torn down still reaches its players` (through `MatchHosts.seatOf`).
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): chat, deaths and advancements stay in their match`.

### Task 8: Respawn

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/RespawnRule.kt`, `RespawnListener.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/RespawnRuleTest.kt`
- Modify: `AgentPlugin.kt`

**Interfaces:**
- Produces:
  - `fun respawnWorld(seat: String?, diedIn: String?, proposed: String): String?`: null leaves the location; otherwise the key value of the world whose spawn to use. It is `diedIn` when the player is seated, `proposed` does not belong to the seat's match, and `diedIn` does.
  - `RespawnListener`: `PlayerDeathEvent` (MONITOR) records the death world's key value per player; `PlayerRespawnEvent` (HIGHEST), reason `DEATH` only, consumes it and sets `respawnLocation` to that world's `spawnLocation` when `respawnWorld` says so. Leaving the end through its exit portal is Task 9's.

- [ ] **Step 1: Write failing tests:** `a respawn inside the match is left alone`; `a respawn that would leave the match lands in the world the player died in`; `an unseated player's respawn is left alone`; `a death outside the match's worlds is left alone`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): a respawn stays in its match`.

### Task 9: Portals

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/PortalRule.kt`, `PortalListener.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/PortalRuleTest.kt`
- Modify: `AgentPlugin.kt`

**Interfaces:**
- Produces:
  - `enum class PortalKind { NETHER, END, GATEWAY, OTHER }`, `sealed interface Route { object Unchanged; data class To(val world: String); object Nowhere }`, `fun route(from: String, kind: PortalKind, holding: String, loaded: (String) -> Boolean): Route`. From a match world: NETHER from `<set>` goes to `<set>_nether` and back; END from `<set>` to `<set>_the_end`, and from `<set>_the_end` (the exit) to `<set>`; GATEWAY and OTHER stay `Unchanged` when they stay in the world, else `Nowhere`; a target that is not loaded is `Nowhere`. From the holding world: `Nowhere`. From any other world: `Unchanged`.
  - `PortalListener`, at HIGHEST, on the event Step 1 settles; `To` sets the target world and lets the server place the arrival, `Nowhere` cancels. It covers entities as well as players.

- [ ] **Step 1: Measure,** on Purpur 2661 and Canvas 991 the way the report did (a test plugin with `folia-supported: true`, `spawnery-join` held on the backend, a set of three runtime worlds, portals built by the plugin, the player or a mob placed in them). Record per image: whether `EntityPortalReadyEvent` fires for nether and end portals and whether `setTargetWorld` to `<set>_nether` makes the server find or build the linked portal at scaled coordinates; whether `PlayerPortalEvent` and `EntityPortalEvent` fire, and what `to` holds for a runtime world unchanged; what leaving `<set>_the_end` through the exit portal fires (portal event, `PlayerRespawnEvent` with reason `END_PORTAL`, or both) and where it lands; whether the end platform is built in a runtime end. Prefer `EntityPortalReadyEvent`; use the other two only where it does not fire. If the exit is a respawn, `RespawnListener` gains reason `END_PORTAL` with `route(.., END, ..)`. Keep the logs out of the repository; the numbers go into Task 10's docs.
- [ ] **Step 2: Write failing tests** in `PortalRuleTest.kt`: `a nether portal links the two halves of a set`; `an end portal leads to the set's end and its exit back`; `a portal to a world that is not loaded leads nowhere`; `a portal never leads to another set or the server's own nether`; `a portal in the holding world leads nowhere`; `a portal in a plain world is left alone`.
- [ ] **Step 3: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 6: Commit** `feat(paper): a portal stays inside its match's worlds`, with the measurement in the body.

### Task 10: End to end, docs and known issues

**Files:**
- Modify: `test/e2e/matches_test.go`, `test/e2e/manifests/matches.yaml` if needed, `hack/match-standin/cloud/spawnery/standin/match/MatchStandIn.java` (and `nix/match-standin.nix` if a class is added), `docs/plugin-api/what-a-plugin-can-do.md`, `docs/guides/canvas.md`, `docs/reference/known-issues.md`

**Interfaces:**
- Consumes: everything above; `heldJoin`, `whereIs` and the stand-in log helpers stage 2's test uses.

- [ ] **Step 1: Teach the stand-in.** `onStart` creates `new WorldCreator(match.worldName("arena"))` with a void generator (one bedrock block at 0,64,0), logs `world=<name> folder=<getWorldFolder()> owner=<matchOfWorld(name) id>`, then opens the match. `onJoin` teleports the player to the arena's spawn with `teleportAsync`.
- [ ] **Step 2: Write `TestMatchesIsolateWorlds`.** Start `skyduel`, wait `OPEN`, read the stand-in's world line: the owner is the match's id and `kubectl exec` finds the folder `world/dimensions/minecraft/<id>_arena`. A held join (`--follow-transfers`) lands on `lobby`; `connect` by game seats it and the roster has it on the match's server. `endMatch`: within 30 seconds the roster has the player on a `lobby` server and the folder is gone, and the server's log names no refused unload. spawnery-join decodes neither the player list nor chat, so visibility, messages, respawn and portals are covered by unit tests only, and Canvas by the unit tests of its seam and the measurements; the suite runs on Purpur.
- [ ] **Step 3: Docs.** `what-a-plugin-can-do.md`, matches section: creating a match's worlds (the name, `new WorldCreator(String)` on the global region, 0.7 to 2.5 s for a normal world, void or pre-generated worlds); what the agent does to them and when; the holding world and the way out; every listener from the Global Constraints with its priority and what it cancels or rewrites; that hides are plugin-keyed; that commands which broadcast are not filtered; that a seated player left in the holding world is the host's concern; the datapack measurement (a preset override chosen with `WorldType`, a datapack's own dimension exists once) and that such a game takes a match group of its own. `canvas.md`: a section "Match worlds" with the measurements of 2026-12-12/13 on Canvas 991 and Purpur 2661 (create on the global tick only, `unloadWorldAsync` and its timings, the chunks it writes, `PlayerChangedWorldEvent` not firing, Task 6's reading and Task 9's measurement). `known-issues.md`: delete "A player whose match has ended stays on its server without a seat"; add one entry saying a Canvas unload writes several MB per world before the folder is deleted, and one saying a player whose proxy's fallback groups are full while another group has room is disconnected at once.
- [ ] **Step 4: Run** `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`, `nix develop -c hack/docs-length.sh`, `nix develop -c make test`. Expected: PASS, both goldens unchanged. The e2e cannot run on this machine: hand over `systemd-run --scope --user --property=Delegate=yes -- nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman make e2e-matches` for a machine with a container runtime, and for that run a throwaway worktree in which `MatchWorldKeeper.tick` never unloads, to record the test failing on the folder.
- [ ] **Step 5: Commit** `test(e2e): a match's world goes with it, and so do its players`.

### After this plan

Stage 5 is planned against the code as it stands after this one; its switch passes through the holding world with a seat, which no rule here kicks or hides wrongly. No release is cut between the stages unless Paul says so.
