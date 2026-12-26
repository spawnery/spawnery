# World View Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Clicking a server in the topology opens a live 3D view of its world with the players in it.

**Architecture:** The Paper agent reads loaded chunks of a watched area within a time budget and sends changed ones over the agent channel. A new operator package merges the areas of all viewers of a server into one watch with a lease and keeps the chunks in memory. The web server streams them to the browser, which draws them with WebGL 2.

**Tech Stack:** Protobuf and gRPC, Kotlin on the Paper API, Go, vanilla ES modules, WebGL 2.

**Spec:** `docs/superpowers/specs/2026-12-22-web-interface-redesign-design.md`, section 6. The branch builds on stage 1 (`feat/web-interface-redesign`).

## Global Constraints

- Nothing is read or sent while nobody has a world open.
- A chunk is never loaded or generated for a viewer.
- 1 ms per tick for unseen chunks, 0.25 ms per tick for reading again, pause above 45 ms per tick.
- The operator repeats a watch every 10 seconds; the agent stops 30 seconds after the last one.
- An area is at most 33 by 33 chunks. At most 8 servers are watched and 16 views are open at a time.
- Player positions are sent four times a second.
- Role `watch` implies `view`; no other role implies `watch`.
- No npm build, no `innerHTML`, no URL in an asset, and the content security policy stays as it is.
- An older agent keeps working with the new operator and the other way round.

## Review Focus

- A server with several worlds, such as one that hosts matches: the viewer picks the world and following a player changes it.
- A chunk that is unloaded while it is on screen leaves the picture.
- The agent's stream is renewed in the middle of a view: the picture stays and goes on.
- Two viewers of one server look at different places: both get their chunks, up to the size limit of the merged area.
- An agent that sends malformed or oversized chunks is not trusted: they are dropped and the operator's memory stays bounded.

## What was built differently

- **Task 2:** a fifth kind, `COVER`, stands for snow and carpets, which give a column its colour and not its height. The game has at most 64 map colours, so a palette never overflows and there is no nearest-colour case.
- **Task 3:** the interface is `ViewedWorlds` and its implementation `BukkitViewedWorlds`. The watch does not stop when the stream changes: a token renewal overlaps two streams, and the new watch may arrive before the old stream ends. There is no `streamChanged()`; after an error, `rest()` waits for the operator's next message and then sends everything again.
- **Task 4:** the package is one file. A slow viewer is not ended; it gets the newest state of each chunk instead of every change. Chunks are kept for the area the agent was last told, not for the one that is planned next: an area that returns before the next message would otherwise lose chunks the agent does not send twice.
- **Task 5:** the first event is `view`, because an `EventSource` fires `open` itself. `lost` tells a viewer that the agent is gone. `info` and `chunks` name the viewer's own world, and a move can ask for everything again with `fresh`. A browser that reads nothing for 20 seconds loses its view.
- **Task 6:** `camera`, `scene` and `stream` are files of their own. The small map on the server's page is the last picture taken in the tab, so it costs the server nothing. Players under a roof are drawn through it.
- **Task 7:** a changed block is checked by the agent's unit tests and was checked by hand on a cluster, not in `hack/agent-test.sh`.

---

### Task 1: Protocol

**Files:** `proto/spawnery/agent/v1alpha1/agent.proto`, the generated Go and Java, `internal/agentpb/testdata/agent.wire.golden`

**Produces:**

- `Hello.world_view = 7` (bool)
- `OperatorToServer.watch_world = 11`: `WatchWorld { uint64 watch = 1; string world = 2; int32 min_x = 3; int32 min_z = 4; int32 max_x = 5; int32 max_z = 6; bool stop = 7; }`. The same `watch` renews or moves the lease; a new one makes the agent forget what it has sent. An empty `world` means the main world. Coordinates are chunks, both ends inclusive.
- `ServerMessage.world_info = 10`: `WorldInfo { uint64 watch = 1; string world = 2; repeated WorldState worlds = 3; bool paused = 4; }` and `WorldState { string name = 1; int32 min_y = 2; int32 max_y = 3; int32 spawn_x = 4; int32 spawn_y = 5; int32 spawn_z = 6; int64 time = 7; bool sky = 8; int32 players = 9; }`
- `ServerMessage.world_chunks = 11`: `WorldChunks { uint64 watch = 1; string world = 2; repeated WorldChunk chunks = 3; repeated ChunkPosition gone = 4; }`
- `WorldChunk { int32 x = 1; int32 z = 2; bytes heights = 3; bytes top = 4; bytes side = 5; bytes light = 6; bytes palette = 7; bytes ground = 8; bytes ground_top = 9; bytes leaves = 10; }` with 512, 256, 256, 128, 3 per colour, and either 0 or 512, 256 and 256 bytes. Heights are big-endian `int16`; `-32768` is a column without blocks. A `leaves` byte is the thickness of the crown, 0 for a column without leaves. Columns run x first.
- `ServerMessage.world_players = 12`: `WorldPlayers { uint64 watch = 1; repeated WorldPlayer players = 2; }` and `WorldPlayer { string uuid = 1; string name = 2; string world = 3; double x = 4; double y = 5; double z = 6; float yaw = 7; }`. It carries the players of all worlds, so that a followed player can be found again.

- [x] Add the messages with comments that name the sizes, run `make proto`, update the golden with `-update`
- [x] `nix develop -c go test ./internal/agentpb/` passes and the golden's diff has only additions
- [x] Commit `feat(proto): add the world view messages`

### Task 2: Reading a chunk in the agent

**Files:** create `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/WorldColumns.kt` and its test

**Produces:** `interface BlockColumns { val minY: Int; val maxY: Int; fun top(x: Int, z: Int): Int; fun look(x: Int, y: Int, z: Int): BlockLook }`, `data class BlockLook(val color: Int, val light: Int, val kind: Kind)` with `Kind { AIR, LEAVES, TRUNK, CLEAR, SOLID }`, and `object WorldColumns { fun encode(x: Int, z: Int, blocks: BlockColumns, sky: Boolean): WorldChunk }`. A second file, `SnapshotColumns.kt`, adapts `ChunkSnapshot` and caches the look of a `BlockData`.

- [x] Tests: a flat chunk; a column without blocks; a tree over grass gives ground, ground colour and crown thickness; a trunk under leaves counts as leaves; glass and other clear blocks are passed over; a world without sky starts below the first air under the roof, and a column with no air at all is empty; the light of a lamp; more than 256 colours fall back to the nearest one in the palette; the byte lengths of every field
- [x] Implement, run the agent's tests through Gradle, commit `feat(agent): read the surface of a chunk`

### Task 3: The watch in the agent

**Files:** create `WorldWatch.kt` with its test and `BukkitWorldView.kt`; modify `SessionLoop.kt`, `ServerRole.kt`, `AgentPlugin.kt`

**Consumes:** the messages of Task 1 and `WorldColumns.encode`.

**Produces:** `class WorldWatch(ops: WorldOps, clockNanos: () -> Long, mspt: () -> Double, ready: () -> Boolean, send: (ServerMessage) -> Unit)` with `onWatch(WatchWorld)`, `tick()` and `streamChanged()`; `interface WorldOps` with `loaded(world, x, z)`, `read(world, x, z, done)`, `worlds()`, `players()` and `background(task)`; `SessionLoop.ready(): Boolean`, which asks the call's `isReady`.

- [x] Tests with a fake `WorldOps` and clock: nothing is read before a watch; the area is read from its middle outwards; 1 ms per tick for unseen chunks and 0.25 ms afterwards; an unchanged chunk is sent once; a changed one again; an unloaded one is reported as gone and never read; a pause above 45 ms per tick is reported once and ends below it; the lease ends after 30 seconds; a moved area keeps the hashes of the overlap; a new `watch` sends everything again; a stream change stops the watch; nothing is read while `ready` is false; a batch stays below 256 KB; an area above 33 by 33 is cut
- [x] `BukkitWorldView`: `RegionScheduler.execute` per chunk, so that Paper and Canvas need no difference; entity positions through each player's scheduler; one background thread that ends with the plugin
- [x] Wire it in under `Features.guard("the world view")`; `Hello.world_view` is true unless the guard has disabled it
- [x] Run the agents' tests, commit `feat(agent): send the watched part of a world`

### Task 4: The operator's side

**Files:** create `internal/worldview/{worldview,area,chunk}.go` with tests; modify `internal/agentserver/server.go`, `internal/agent/registry.go`, `cmd/spawnery-operator/main.go`

**Produces:** `worldview.New(sender Sender, clock) *Registry` as a leader-only runnable; `Open(namespace, server, podUID string, v View) (*Viewer, error)` with `ErrTooManyViews` and `ErrTooManyServers`; `(*Viewer).Move(View)`, `Events() <-chan Event`, `Close()`; `(*Registry).Deliver(podUID string, msg *agentpb.ServerMessage)`, `Connected(podUID string)`; `agent.Registry.SetWorldView(podUID string, supported bool)` and the flag in its snapshot.

- [x] Tests: the area is the union of the views in one world and is cut to 33 by 33 around the newest view; two views in different worlds are served by the newest one and the other is told so; the watch is repeated every 10 seconds and stopped after the last viewer; a second viewer gets the kept chunks at once; the memory of a server is freed with its last viewer; chunks outside the area, of a wrong length or of another watch are dropped; a slow viewer is ended rather than waited for; a reconnected agent gets the watch with a new number while the kept chunks stay; the limits of 8 and 16
- [x] Implement, run with `-race`, commit `feat(worldview): share one watch between the viewers of a server`

### Task 5: The web server

**Files:** modify `internal/webserver/{auth,handlers,server,snapshot}.go` with tests; create `world.go` with its test

**Produces:** role `watch`; `worldView` on a server in the snapshot; `GET /api/v1/networks/{ns}/servers/{name}/world?world=&x=&z=&radius=` with the events `open` (`{view}`), `info`, `chunks`, `players` and `state`; `POST .../world/view` with `{view, world, x, z, radius}`, accepted only from the user who opened the view.

- [x] Tests: 403 without `watch` for each other role; 404 for an unknown server; 409 for a server that is not ready or whose agent is too old; 429 at the limits; another user cannot move a view; closing the stream frees the view; opening one is logged with the user's name; chunk bytes arrive as base64
- [x] Implement, commit `feat(webserver): stream a server's world to the browser`

### Task 6: The view in the browser

**Files:** create `ui/assets/world/{data,mesh,look,camera,view}.js`; modify `api.js`, `app.js`, `routes.js`, `topology.js`, `instance.js`, `app.css`, `ui/test/rules.test.mjs`

**Consumes:** the prototype's `world.js` as the reference for look and handling. Simulated positions, matches on the map and the generated worlds are not taken over.

**Produces:** the address `#/<ns>/world/<server>`; chunks in a sparse map with one mesh and one light texture each; positions interpolated between two messages; world picker, player list, follow, small map on the server's page.

- [x] Rule tests: decoding a chunk; its mesh hides faces between equal columns and closes the seam to a neighbour that is not loaded; the area asked for follows the camera and never exceeds a radius of 16; interpolation takes the short way around for the yaw
- [x] Build it; without the role, without support or without WebGL 2 a click opens the server's page or says what is missing
- [x] Check in a browser against the mock with recorded chunks: enter from the topology, zoom, drag, follow a player to another server, pick a world, paused state, lost server, keyboard, reduced motion, 390, 910 and 1440 px, both themes
- [x] Commit `feat(webserver): show a server's world in 3D`

### Task 7: Real servers, docs and review

- [x] A world phase in `hack/agent-test.sh` and `cmd/spawnery-stubop`: a watch on the real server gives chunks, a block changed over the console arrives, the number of loaded chunks does not grow, and nothing comes after the watch ends. Run it on Paper, Purpur and Canvas
- [x] `TestWebInterface` opens a world on the cluster and gets chunks
- [x] Repeat the measurement of §6.6 with the real agent and add the numbers to the spec
- [x] Guide, chart values, `make manifests`, and the note on `watch` in the role table
- [x] Look at the view against the real operator with bots in the world, on Paper and on Canvas
- [x] Independent review, Gemini review, full checks, pull request
