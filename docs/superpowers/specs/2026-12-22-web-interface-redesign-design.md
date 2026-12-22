# Web interface redesign

**Status:** design, 2026-12-22
**Builds on:** `2026-12-21-web-interface-design.md`, `2026-08-08-agent-channel-design.md`

## 1. Why

The interface shipped in 0.43.0 is one long page of tables. It answers "what is the memory use of this pod" and makes an operator work for the questions that come first: is anything wrong, is there room for more players, and how do players get to a server. A server has no page of its own. The tables overflow at 1440 px, and every snapshot rebuilds the whole panel, so focus, hover and scroll position are lost every few seconds.

A clickable prototype settled the replacement. This spec carries it into the operator in two stages:

1. **The new interface:** a network overview, a topology, a page for every server, proxy and group, and the data they need from the operator.
2. **The world view:** a live 3D view of a running server's world with the players walking in it, opened from the topology.

Stage 1 ships on its own and does not wait for stage 2.

## 2. Goals and non-goals

### Goals

- The first page says whether the network needs someone, and how full each group is against its slots over the last hour.
- Every server, proxy and group has an address of its own (`#/server/<name>`) that survives a reload and can be sent to a colleague.
- Colour carries state only: green runs, yellow should be watched, red needs someone. Players are drawn in neutral grey, machine load in blue. The peach accent appears in the logo and the active tab.
- A snapshot updates the page in place. Focus, hover, scroll position, open dialogs and typed text survive it.
- Everything the 0.43.0 interface can do stays possible, under the same roles.
- Stage 2 costs a game server nothing while nobody is watching its world.

### Non-goals

- History that survives a change of leader, or reaches back further than an hour. Prometheus does that.
- A build step for the frontend. It stays plain ES modules embedded with `//go:embed`.
- Editing the world, moving players or seeing chat from the world view.
- Real player skins. A skin lives on Mojang's texture server, which neither the browser (`img-src 'self' data:`) nor every game pod can reach. Heads are drawn from the player's UUID.

## 3. Approaches

**Where history comes from.** Reading it from Prometheus would give any range, but the operator would depend on a Prometheus that many installations do not run. Recording it in the browser needs no server work, but a chart would start empty in every new tab. The operator therefore keeps a short history in the leader's memory, and a new leader starts with an empty one.

**How the world gets to the browser.** Rendering the map on the game server, as map plugins do, writes tiles to disk and costs CPU all day. Sending every block would let the browser show caves, at about a hundred times the data. The agent sends the surface: for each column a height, two colours and a light level. Caves and interiors stay invisible.

**Which connection carries it.** A third RPC beside `ProxySession` and `ServerSession` would keep bulk data away from player counts, at the price of a second authenticated stream with its own renewal. The agent uses the existing `ServerSession` and limits itself to 256 KiB/s of chunk data, so a player count waits for at most one 64 KiB message.

## 4. Stage 1: data from the operator

### 4.1 Snapshot

`PlayerView` gains `proxy`, the name of the proxy pod the player is connected through. `agent.Registry` already knows it, because every roster arrives from one proxy. It is resolved with the rule `Roster` uses, newest report wins. The browser counts players per proxy and server from this field, so the snapshot carries no separate table of links.

`ServerView` and `ProxyView` gain `silent`: the agent of a pod that is or was ready has not reported for two report intervals. The existing `stale` is something else, a pod from an earlier spec of its group. A new leader starts without any reports, so a pod it has not heard from yet counts as silent only after a minute.

`ServerView` also gains `lostReady`. A server whose agent goes silent falls back to the phase `Starting`, and so does one that stops being ready, which looks the same as a first start. `lostReady` tells them apart: the phase is `Starting` and `status.wasRegistered` is set. `ServerGroupView` gains `enforcePlayableSlots`, which the failure view needs to know when a server is full.

### 4.2 History

`webserver.History` is a leader-only runnable that takes one snapshot of every `Network` namespace each 15 seconds and keeps, in memory:

| Series | Step | Points | Values |
|---|---|---|---|
| per server group and proxy group | 60 s | 60 | players, slots, ready instances |
| per server and proxy | 15 s | 60 | players, TPS, MSPT, CPU, memory, heap |

It goes through `SnapshotSource.Snapshot`, so an open browser and the recorder share one read of `metrics.k8s.io`. A value that was not measured is `null`, and the chart shows a gap. A series is dropped when its object has been gone for as long as the series reaches back. At 130 instances this is about 1 MB.

- `GET /api/v1/networks/{ns}/history` (`view`) returns every group's series.
- `GET /api/v1/networks/{ns}/instances/{name}/history` (`view`) returns one instance's readings, and `404` when nothing was recorded.

The recorder runs only while `--web-bind-address` is set. With it, the operator reads pod metrics every 15 seconds even when no browser is open.

### 4.3 Events

Today a cloud event reaches only the browsers that are open when it happens. The hub now keeps the last 500 events of each network in memory and sends them as `event: recent` when a stream opens, before any later `cloudevent`. A subscriber is registered and handed the list under one lock, so no event is missed or sent twice. The browser replaces its list on `recent`, which also covers a reconnect. Pages for a server, proxy or group filter this list by subject and group.

The Kubernetes `Event` objects are not read. That would need a new cluster-wide `list` permission for events which mostly repeat these.

## 5. Stage 1: the interface

### 5.1 Pages

| Address | Page |
|---|---|
| `#/<namespace>` | **Network.** Totals, a list of what needs attention, one row per group: players against slots over the last hour with its servers beside it. |
| `…/topology` | **Topology.** Address, proxies, groups and servers from left to right, joined by ribbons as wide as the players they carry. |
| `…/matches`, `…/players`, `…/events` | Live matches with start and end, the online roster with UUIDs, the event feed with a text filter. |
| `…/server/<name>`, `…/proxy/<name>` | One instance: state, console, 15 minutes of readings, where its players come from or go to, its players, matches, facts and events, and its actions. |
| `…/group/<name>`, `…/proxygroup/<name>` | One group: its hour, its instances, scaling, members and worlds for `OnDemand`, and its events. A `ServerGroup` and a `ProxyGroup` may share a name, so each kind has its own address. |

Every link carries the namespace (`#/<namespace>/server/<name>`), so it opens the same page for a colleague who sees other networks. An address without one still opens in the network used last. With access to more than one network, the top bar shows a selector.

Two buttons of the 0.43.0 interface are gone: `Clear feed` and `Clear console`. The feed now comes from the operator and would fill again on the next reconnect, and the console has a line filter.

### 5.2 State

One function decides the state of an instance, and every page uses it. The first matching rule wins:

| Condition | Level | Words |
|---|---|---|
| no node has room | red | No node fits |
| phase `Failed` | red | Failed |
| `silent` | yellow | No report |
| phase `Terminating` | neutral | Stopping |
| phase `Finished` | neutral | Finished |
| retiring or draining | neutral | Retiring |
| `lostReady` | yellow | Not ready |
| a proxy that is not ready | neutral | Not ready |
| a server that is not ready | neutral | Starting |
| TPS below 15 | red | the TPS |
| TPS below 18 | yellow | the TPS |
| heap at 90 % or more | yellow | Heap and the share |
| CPU at 97 % of its limit or more | yellow | CPU and the share |
| closed for joins | neutral | Closed |
| held | neutral | Held |
| `stale` | neutral | Outdated |

Conditions of a group or the network that report a problem join the attention list. Some report it with `True` (`Degraded`, `BackingOff`), others with `False` (`Accepted`, `SoftwareReady`), so the interface has a table of them, and a Go test compares it with the condition types in `api/v1alpha1`. Conditions that describe normal work, such as `Progressing`, stay off the list. The tab icon and title show the worst level and the number of issues.

### 5.3 Topology

- Pointing at a proxy, group or server highlights the paths through it and says in a sentence what they carry. The sentence has a fixed height so that the map does not move under the pointer.
- When a player's server changes between two snapshots, a dot travels along the path. At most 80 dots are in flight, and none with `prefers-reduced-motion`.
- "What if it fails?" lets the user mark nodes, groups, proxies and servers as failed and shows where their players would end up. It changes nothing in the cluster. The rules are the velocity agent's (`Router.kt`, `Rescue.kt`, `Fill.kt`):
  - A failed proxy disconnects its players. Only proxies of the same group can take them back, because they share its address.
  - Players of a failed server go down `fallbackGroups`, past match groups and closed doors, to servers in the proxies' list. A full server refuses a player, and the search goes on to the next server and the next group. Whoever finds no place is disconnected.
  - A server is full at `slots`, or at `playableSlots` where the group sets `enforcePlayableSlots`. A server that reports no slots has no limit.
  - A `Spread` group takes the server with the fewest players of the same proxy. A `Fill` group takes current servers before outdated ones, and among them the fullest below its line, then the one with the most free places, then the lowest number.
  - The page says that join permissions are not considered.
- Large groups collapse into tiles. Every map stays usable at 130 servers and 910 px width.

### 5.4 Permissions

Actions the user's roles do not allow are hidden. The console shows logs to `logs`, and explains why its input is disabled when the user lacks `console` or `spec.commands.execute` is off. Destructive actions ask first and name the target and the players on it.

### 5.5 Code

`internal/webserver/ui/assets/` is split by page and concern. Pure rules (state, failure outcome, formatting, routes) live in modules without DOM access and are tested with `node --test`. `nodejs` joins the development shell for these tests alone; nothing from npm is installed and nothing Node produces is shipped.

All text from players, servers and events enters the page through `textContent`. The Content-Security-Policy does not change.

## 6. Stage 2: the world view

### 6.1 Use

Clicking a ready server in the topology flies into its world. Far away the view is a map from above, and it tilts as the user zooms in. Clicking a player follows them, also to another server. Zooming all the way out or pressing Escape returns to the topology. The server's page shows the last picture taken in this browser tab as a small map, with the same entry; it does not open a view of its own. A player under a roof or in a cave is drawn through it. Without the `watch` role, or when the agent does not support it, the click opens the server's page.

### 6.2 Permission

A new role `watch` implies `view` and grants the world view. No other role implies it, `console` included: seeing where every player stands is a decision of its own.

### 6.3 Protocol

`Hello` gains `world_view`, so an older agent is recognised. `OperatorToServer` gains `WatchWorld`, which names a world and an area of chunks, or none to stop. `ServerMessage` gains `WorldInfo` (worlds, time, spawn), `WorldChunks` and `WorldPlayers`.

A watch is a lease. The operator repeats it every 10 seconds and the agent stops 30 seconds after the last one, so a lost operator cannot leave a server working. Every watch has a number that is never used again. When the agent's stream changes, the operator asks again under a new number, and the agent then sends the whole area once more. The agent does not stop on its own when the stream changes, because a token renewal overlaps two streams and the new watch may arrive before the old stream ends.

A chunk is 256 columns of surface height (2 bytes), top colour and side colour (1 byte each, into a palette sent with the chunk) and light (4 bits). Columns under leaves add the ground's height and colour and the lower edge of the leaves. That is about 1.1 KB for a bare chunk and up to 2.3 KB under a forest, before protobuf.

### 6.4 In the game server

- Only chunks that are already loaded are read. A chunk is never loaded or generated for a viewer.
- `Chunk.getChunkSnapshot` runs on the thread that owns the chunk. Everything after it (finding surfaces, colours, leaves, light) runs on one background thread.
- Copying is limited to 1 ms per tick for chunks the viewer has not seen yet, and to 0.25 ms per tick for reading the area again. It pauses while the server is above 45 ms per tick, and the interface says so.
- After the first pass the agent keeps reading the watched area in turn and sends a chunk only when its hash has changed. This also finds changes that fire no block event, such as a world edit. A change shows up within about 6 seconds in the largest area and within half a second in one of 9 by 9 chunks.
- The agent reads no further chunk while the stream to the operator has not taken what was sent before.
- In a world with a ceiling the surface is searched from the first air below the roof.
- Player positions are sent four times a second.
- All of it is wrapped in the agent's `Features` guard: a failure ends the world view and leaves the agent running.

### 6.5 In the operator

`GET /api/v1/networks/{ns}/servers/{name}/world` (`watch`, `text/event-stream`) opens a view, and `POST .../world/view` moves it. An area is at most 33 by 33 chunks. Viewers of one server share one watch over the area that covers them all. If they are too far apart for that, or in different worlds, the server follows the one that opened or moved last, and the others are told that somebody else is looking elsewhere. The operator keeps the chunks of a watched server in memory so that a second viewer starts at once, and drops them with the last viewer. At most 8 servers are watched at a time and 16 views open, which bounds this at about 20 MB.

The stream's events are `view` (the number that `POST .../world/view` names), `info` (worlds, time, spawn, paused), `state` (looking elsewhere), `chunks`, `players` and `lost` (the agent is gone). `info` and `chunks` name the world of the viewer they go to, which need not be the one the server is reading for somebody else. A move with `fresh` set gives the viewer every chunk again; the browser sets it when another world is entered, because it has thrown its chunks away by then. A viewer that reads slowly gets the newest state of each chunk instead of every change, so it does not hold up the others. One that reads nothing for 20 seconds is cut off.

A view that follows a player moves by itself. It stops asking once somebody else has taken the server elsewhere, and asks again when its user does something. Otherwise two such views would take the server from each other with every step.

Opening a world view is logged with the user's name.

### 6.6 Measurement before building

Stage 2 started with a measurement of what reading a world costs. The limit was 0.5 ms for one `getChunkSnapshot` on the tick thread; above it, the reading in turn of §6.4 would have given way to reading only chunks marked by block events.

Measured on 2026-12-22 on `dev` (6 CPUs, 3 GB heap, G1) with a throwaway plugin: 30 bots moving in 33 by 33 loaded chunks, 45 seconds per phase, 1 ms per tick for reading, a phase without reading before and after each phase with it. On Canvas one region held the whole area.

| | Paper 26.3 build 271 | Canvas 26.3 build 991 |
|---|---|---|
| `getChunkSnapshot` with heightmap, mean | 24 µs | 25 µs |
| the same, 99th percentile | 53 µs | 53 µs |
| background work per chunk, mean | 33 µs | 33 µs |
| one pass over 1089 chunks | 1.3 s | 1.4 s |
| average tick without reading, three phases | 23.6, 21.0, 20.0 ms | 22.3, 20.1, 20.7 ms |
| average tick with reading | 21.2 ms | 21.5 ms |
| garbage collection in 45 s without reading | 35 to 65 ms | 26 to 75 ms |
| garbage collection in 45 s with reading | 114 ms | 167 ms |

A chunk came to 1.8 KB on average and 2.2 KB at most, or 0.3 KB deflated. Reading the blocks directly on the tick thread without a snapshot took 47 µs per chunk, twice as long.

A snapshot is 20 times below the limit, so the reading in turn stays. The garbage it makes is why the limit drops to a quarter after the first pass.

The finished view was measured the same day on the same machine, on a kind cluster: a Purpur 26.3 build 2661 server with 18 bots, and in every other minute one viewer who opened the largest area.

| | tick, average over the minute | CPU |
|---|---|---|
| nobody | 15.6, 17.6, 13.3 ms | 0.40, 0.46, 0.34 cores |
| one viewer | 20.0, 15.3 ms | 0.56, 0.43 cores |

That is about 0.1 cores for a viewer, no more than the minutes without one differ among themselves. The tick time shows no clear effect. The browser got 1089 chunks (2.5 MB before compression) on opening and less than 0.5 KB of chunks per second after that.

## 7. Testing

- **Go:** proxy per player including a handover between two proxies; history steps, gaps, expiry and roles; recent events in order, bounded, and neither lost nor doubled around a subscribe; embedded assets.
- **JavaScript:** `node --test` over state rules, failure outcomes, routes and formatting.
- **Browser:** a scripted run against a real operator in kind with real Paper and Velocity pods. It visits every page at 390, 910 and 1440 px in both themes, checks for horizontal overflow and script errors, and uses the console, scaling, retiring and the failure view.
- **e2e:** `test/e2e/web_test.go` gains the history endpoints and the proxy of a joined player.
- **Stage 2:** surface extraction against built chunks, the lease running out, an old agent, and an agent test on Paper and Canvas.

## 8. Versions

Stage 1 changes the operator and the chart (minor). Nothing in `internal/podspec`, `agent.proto` or the images changes, so no server rolls. Stage 2 changes the agents as well and moves `imageVersion`.
