# Web Interface Redesign, Stage 1 Implementation Plan

**Goal:** Replace the 0.43.0 web interface with the overview, topology and detail pages of the approved prototype, and give the operator the short history, event backlog and proxy per player they need.

**Architecture:** `webserver.History` samples `SnapshotSource` on the leader and serves two JSON endpoints. `webserver.Hub` keeps a bounded event backlog and hands it to each new subscriber. The frontend is a set of plain ES modules: pure rule modules without DOM access, tested with `node --test`, and page modules that build a node tree which is merged into the live DOM.

**Tech Stack:** Go (`net/http`, controller-runtime runnables), vanilla ES modules and CSS, `node --test`, kind and Playwright for the browser run.

**Spec:** `docs/superpowers/specs/2026-12-22-web-interface-redesign-design.md` (stage 1: §4, §5, §7, §8)

## Global Constraints

- Build, generator and test commands run in the Nix dev shell with the flake as an argument.
- `agent.proto`, `internal/podspec`, `agent/` and `image/` do not change. No new RBAC marker, flag or chart value.
- History: one snapshot per network each 15 s; groups 60 points at 60 s; instances 60 points at 15 s; unmeasured values are `null`.
- Event backlog: 500 per network, sent as `event: recent` before any later `cloudevent`.
- Failure view: at most 80 dots in flight, none with `prefers-reduced-motion`.
- State thresholds are those of spec §5.2: TPS 15 and 18, heap 90 %, CPU 97 %.
- No `innerHTML`, no external URL, no inline script or style attribute: the CSP is `default-src 'self'; style-src 'self'`. Styles set from script use `element.style`.
- Every action of the 0.43.0 interface stays: retire, unretire, stop, force stop, scale and reset, start member, delete world, start and end match, console, previous logs, network selector.
- Comments only where the code cannot say it. English throughout, no private names.
- Version numbers move in the release PR.

## Review Focus

1. **A snapshot arrives while the user types** in a filter, the console or the scale form: text, caret and focus stay.
2. **An instance disappears while its page is open:** the page says it is gone and links to its group; the console stops.
3. **Names that need escaping** in a group, key or player name: links, routes and API calls encode and decode them.
4. **No metrics server, or a pod not measured yet:** meters and charts show that nothing was measured, never 0 %.
5. **A user with `view` alone, or access to one of several networks:** no action is visible and none is requested, history of a foreign network is `403`.

---

### Task 1: Proxy per player

**Files:** Modify `internal/agent/registry.go`, `internal/webserver/snapshot.go`; tests beside them.

**Interfaces:** Produces `func (r *Registry) ProxyOf(namespace string) map[string]string` (player UUID to proxy pod UID, same freshness and newest-wins rule as `Roster`) and JSON field `players[].proxy` (pod name, omitted when unknown).

- [x] Write `TestProxyOfFollowsTheNewestRoster` (two proxies report one player, the later report wins; a stale and a disconnected proxy contribute nothing; another namespace is not seen) and `TestSnapshotNamesThePlayersProxy`. Run them, see them fail.
- [x] Share the walk over rosters between `Roster` and `ProxyOf`, map pod UIDs to names in `buildSnapshot`. Run both packages, commit `feat(webserver): name the proxy each player is on`.

### Task 2: History

**Files:** Create `internal/webserver/history.go`, `history_test.go`; modify `handlers.go`, `server.go` (`Options.History`), `cmd/spawnery-operator/main.go`.

**Interfaces:** Produces
`NewHistory(snapshots *SnapshotSource, reader client.Reader, watchNamespace string) *History` (`manager.Runnable`, leader only),
`(*History) Groups(ns string) GroupsHistory`, `(*History) Instance(ns, name string) (InstanceHistory, bool)`.
JSON: `{"stepSeconds":60,"groups":{"<name>":{"players":[…],"slots":[…],"ready":[…]}},"proxyGroups":{…}}` and `{"stepSeconds":15,"players":[…],"tps":[…],"mspt":[…],"cpuMillicores":[…],"memoryBytes":[…],"heapBytes":[…]}`, oldest first, last value newest.

- [x] Write tests with a fake clock: 61 minutes keep 60 group points; a skipped sample leaves `null` at its place; an unmeasured CPU is `null`; an instance gone for 15 minutes is dropped and one that returns before that keeps its line; the endpoints answer `403` without `view`, `404` for an unknown instance. See them fail.
- [x] Implement, wire into `main.go`, run `./internal/webserver ./cmd/spawnery-operator`, commit `feat(webserver): keep an hour of players and slots per group`.

### Task 3: Event backlog

**Files:** Modify `internal/webserver/hub.go`, `handlers.go`; tests beside them.

**Interfaces:** `(*Hub) Subscribe(namespace string) (recent []CloudEventPayload, ch <-chan Event, unsub func(), err error)`; SSE frame `event: recent` with a JSON array, oldest first, sent after the initial `snapshot`.

- [x] Write tests: events published with no subscriber are in the next subscriber's `recent`; 501 events keep the newest 500; under concurrent publish and subscribe each event is in exactly one of `recent` and `ch`; another namespace is not seen. See them fail, implement, commit `feat(webserver): send recent events to a new browser`.

### Task 4: Pure frontend modules and their tests

**Files:** Create in `internal/webserver/ui/assets/`: `format.js`, `state.js`, `failure.js`, `routes.js`; create `internal/webserver/ui/test/*.test.mjs`; modify `flake.nix` (`nodejs` in the dev shell), `Makefile` (`ui-test`, part of `test`).

**Interfaces:** Produces
`state.js`: `health(instance) → {level, word, say}`, `issuesOf(snapshot) → [{level, subject, href, text}]`, `worst(issues)`;
`failure.js`: `aftermath(snapshot, Set<name>) → {disconnected, moved: Map<"from>to", n>, arrivals: Map<server, n>, reasons}`;
`routes.js`: `parse(hash, namespaces)`, `href(route)`;
`format.js`: `age, clock, cores, gib, pct, plural, shortName`.

- [x] Write one test per row of the §5.2 table including the order of precedence; failure tests for a proxy, a server with room in the fallback, one with no room, a match group and a closed door in `fallbackGroups`, and proxy plus server at once; route round trips with `/`, `%`, spaces and umlauts, with one and with several networks. See them fail, port the prototype's rules, commit `feat(webserver): add the rules of the new interface`.

### Task 5: Shell, network page and detail pages

**Files:** Create `dom.js`, `charts.js`, `network.js`, `instance.js`, `group.js`, `lists.js`, `actions.js`, `search.js`, `app.css`, `favicon-warn.svg`, `favicon-bad.svg`; rewrite `app.js`, `console.js`, `index.html`; extend `api.js`; delete `zen.css`; modify `ui_test.go`.

**Interfaces:** A page module exports `view(ctx) → Node[]`, where `ctx` holds `{snap, history, events, me, network, can(role), go(route), act}`. `dom.js` exports `h`, `svg`, `icon`, `merge(parent, nodes)`.

- [x] Extend `ui_test.go`: every `import` and every asset named in `index.html` exists, no `innerHTML`, no `style=` attribute, no URL. See it fail.
- [x] Port the prototype's shell and pages onto the real API with every action of the constraints list, commit `feat(webserver): new overview and a page for every instance`.

### Task 6: Topology and failure view

**Files:** Create `topology.js`; modify `app.js`, `app.css`.

- [x] Port the topology, dots and failure view on top of `failure.js` and `players[].proxy`, commit `feat(webserver): add the topology and the failure view`.

### Task 7: Run it, document it

**Files:** Modify `docs/guides/web-interface.md`, `test/e2e/web_test.go`.

- [x] Extend the e2e test with both history endpoints and `event: recent`.
- [x] Run the operator in kind on `dev` with real Paper and Velocity pods and drive every page and action with Playwright, at 390, 910 and 1440 px in both themes, including the five lines of the review focus.
- [x] Rewrite the guide's description of the pages, run `make test lint` and `make e2e`, commit, request a whole-branch review, fix what it finds, open the PR.
