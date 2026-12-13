# Matches Stage 5 Implementation Plan: switching matches without reconnecting

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A player on a match host who is seated in another match on the same server is switched inside the process, in the six steps of spec §5.8, with `PlayerQuitEvent` and `PlayerJoinEvent` replayed to the other plugins' listeners.

**Architecture:** The operator already answers such a connect with `alreadyThere` and the agent already seats the player at once; neither changes on the wire. What changes is inside the Paper agent: a seat given to a player who is on the server becomes a *moving* seat, reported under the new match from the order on (as today) but read as the old one until the switch reaches step 4. `MatchHosts` runs the six steps on the player's region through a small seam (`Switching`), whose Bukkit side builds the two events and hands them to the registered listeners directly. `spec.matches.switchSkipPlugins` reaches the agent as an environment variable.

**Tech Stack:** Go (API type, podspec), Kotlin (agent/paper, both source sets), JUnit, the kind e2e of `hack/e2e-matches.sh`.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`, §5.8 (and §5.1 for the field, §10 for the env choice).

## Global Constraints

- The six steps of §5.8, in that order, on the player's region: quit replay; old host `onLeave`; teleport to the holding world; the seat changes and visibility is recomputed; join replay; new host `onJoin`.
- The replay reaches the listeners of every enabled plugin in priority order, except the agent's own and those of plugins named in `switchSkipPlugins`. The events do not pass through the server's event bus.
- Login events are not replayed (`AsyncPlayerPreLoginEvent`, `PlayerLoginEvent`).
- `switchSkipPlugins` is a list of plugin names as `plugin.yml` declares them; the operator carries it in the pod's environment as `SPAWNERY_SWITCH_SKIP_PLUGINS` (comma separated), and an edit rolls the group. The variable is set only when the list is not empty, so a match group that does not use the field keeps its pod hash: the hash goldens do not move.
- Nothing changes on the wire: `agent.proto`, the wire golden and the operator's registries stay as they are. A moving seat is reported under its new match from the order on, exactly as stage 4 reports it.
- A group without `spec.matches` behaves as before. `spawnery-api` gains no method and no platform type.
- No version bump, no release. Field docs name no version.
- Commits: Conventional Commits with a scope, body wrapped at 72 columns, no attribution line of any kind and no mention of an AI tool anywhere (commit, code, docs). Commit with `git commit -- <paths>`.
- Public texts use invented examples only (games `skyduel`, `tower`; "a network", "a consumer").
- Comments: none unless a reader could not derive it from the code beside it in ten seconds; one line then. No comment tells the story of a fix.
- Generated files are committed: after the API type changes run `nix develop -c make manifests generate` and commit its whole diff.
- Nix builds read the git index: `git add` new files before `nix develop -c make agent`.
- On this machine envtest packages run with `-p 1`; large scratch data goes to `~/.cache/scratch/<topic>`, never `/tmp`.
- The repo has a CodeGraph index: use `codegraph explore "<symbols or question>"` before grep or reading files.

## Review Focus

1. The player quits while the teleport to the holding world is in flight: `onLeave` was delivered once, no join replay and no `onJoin` follow, and the seat ends as a quit ends it. (Task 2)
2. The new match ends between the order and step 4: the join replay is still delivered (every quit replay to a player who stays is answered by a join replay), no `onJoin`, and the player holds no seat. (Task 2)
3. A second order for a third match arrives while a switch is in flight: one quit replay, one join replay, `onJoin` for the third match only. (Task 2)
4. A replayed listener throws: the remaining listeners and both host callbacks still run, and the failure is logged with the plugin's name. (Task 3)
5. A player without a present seat who is being seated (their last match ended, they stand in the holding world) is not kicked by the way out while the switch waits, for example for their respawn. (Task 2)

---

### Task 1: `switchSkipPlugins` from the API to the pod

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (`MatchesSpec`)
- Modify: `internal/podspec/server.go` (`matchEnv`), the file that declares `EnvGames`
- Test: `internal/podspec/server_test.go` (or the file that tests `matchEnv` today), `internal/podspec/hash_golden_test.go`, `internal/podspec/env_test.go` if it lists the reserved names, `api/v1alpha1` validation test beside the existing ones for `matches`
- Generated: `config/crd/bases/`, `charts/spawnery/templates/crds.yaml`, `zz_generated.deepcopy.go`, `docs/reference/crds.md`

**Interfaces:**
- Produces: `MatchesSpec.SwitchSkipPlugins []string` (`json:"switchSkipPlugins,omitempty"`), `podspec.EnvSwitchSkipPlugins = "SPAWNERY_SWITCH_SKIP_PLUGINS"`, whose value is the names joined by `,` in the order given.

- [ ] **Step 1: Failing tests.** `matchEnv` for a match group with `SwitchSkipPlugins: ["LuckPerms", "ViaVersion"]` yields `SPAWNERY_GAMES` and `SPAWNERY_SWITCH_SKIP_PLUGINS=LuckPerms,ViaVersion`; with the field empty or nil it yields `SPAWNERY_GAMES` only. `DesiredServerHash` of a match group differs once the field is set and differs again when a name is added; the existing goldens are untouched. envtest validation: a name with a space or a comma is rejected, 65 names are rejected, the same name twice is rejected, `["LuckPerms"]` is accepted.
- [ ] **Step 2: Run them, expect FAIL** (`nix develop -c go test ./internal/podspec/ -run 'MatchEnv|Hash' -count=1`, `nix develop -c go test -p 1 ./api/v1alpha1/ -count=1`).
- [ ] **Step 3: The field.** In `MatchesSpec`, after `Games`:

```go
// SwitchSkipPlugins names plugins whose listeners do not hear the
// PlayerQuitEvent and PlayerJoinEvent the agent replays when it switches
// a player between two matches on one server; see the plugin API guide.
// Typically plugins that tie state to the connection: a permissions
// plugin, a protocol library, a version translator. A name is what the
// plugin's plugin.yml declares. The operator passes the list to the pods
// as SPAWNERY_SWITCH_SKIP_PLUGINS, so an edit restarts the group's
// servers through a rolling update.
// +listType=set
// +kubebuilder:validation:MaxItems=64
// +kubebuilder:validation:items:MaxLength=64
// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9_.-]+$`
// +optional
SwitchSkipPlugins []string `json:"switchSkipPlugins,omitempty"`
```

- [ ] **Step 4: `matchEnv`** appends the variable when the list is not empty.
- [ ] **Step 5:** `nix develop -c make manifests generate`; run the tests of step 1, `nix develop -c go test -p 1 ./api/... ./internal/podspec/... ./internal/rbacaudit/...`, `nix develop -c make lint`. Expected: PASS, hash goldens unchanged.
- [ ] **Step 6: Commit** (`feat(api): switchSkipPlugins names plugins the switch replay skips`), generated files included.

### Task 2: the moving seat and the six steps in `MatchHosts`

**Files:**
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchSeats.kt`, `MatchHosts.kt`
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/Switching.kt`
- Modify: `AgentPlugin.kt` only as far as the constructor needs (pass a `Switching` that does nothing but run `then`; Task 3 replaces it), and the way out's `seated`
- Test: `MatchSeatsTest.kt`, `MatchHostsTest.kt`

**Interfaces:**
- Produces:

```kotlin
/** What a switch needs of the server for one player; every call is on that player's region. */
interface Switching {
    fun replayQuit(player: UUID)
    /** Runs [then] on the player's region once they stand in the holding world, at once if they already do, and also when the teleport failed. Never for a player who has left. */
    fun toHolding(player: UUID, then: Runnable)
    fun replayJoin(player: UUID)
}
```

- `MatchHosts(…, switching: Switching)`; `MatchHosts.seatOf(player)` keeps its meaning (the match the player is *present* in: the old match of a moving seat, null when there was none); new `MatchHosts.seatedHere(player): Boolean`, true for a present or a moving seat, which `AgentPlugin` hands to `HoldingWorldListener` as `seated`.
- `MatchSeats`: a third way to hold a seat. `put(match, player, present)` is replaced for players on the server by `move(match: String, player: UUID)`: the seat is listed under `match` at once (`seated(match)`, `of(player)`, the report), `presentIn(player)` and `present(old)` keep answering with the old match (null if the player had no present seat), `present(match)` does not list the player. `moved(player): String?` makes it the present seat and returns its match; null when no moving seat is left. `drop(old)` leaves the moving seat with no old match; `drop(match)` removes it. `left(player, rejoinMillis)` treats a moving seat as a present seat of the new match. A moving seat never expires. `move` to the match the player is present in, with no moving seat, is not called (the caller renews); `move` while a seat is already moving replaces its target and keeps the old match.

**The sequence** (`MatchHosts`, replacing what `seat()` does for a player in `here`, and the switch part of `settle`): `seat()` calls `seats.move`, reports (`changed()`), and hands `switch(player)` to `onPlayer`. It no longer tells `seatsChanged` at the order. `switch(player)`, under the lock, returns when the player has no moving seat or a switch for them is already in flight; otherwise it marks one in flight and then, outside the lock:

1. `switching.replayQuit(player)`
2. `onLeave` of the match in `heardJoin`, if any (as `settle` does it; `heardJoin` is cleared)
3. `switching.toHolding(player) { … }`, and in it:
4. under the lock: clear the in-flight mark; if the player is no longer in `here`, stop; `seats.moved(player)`. Then `tell { seatsChanged(listOf(player)) }`.
5. `switching.replayJoin(player)`, also when step 4 found no seat
6. `onJoin` of the new match when it is live and not `ENDED`, recorded in `heardJoin`

A real quit (`leaving`) during step 3 clears the in-flight mark. `joined`, `leaving` and the non-switch part of `settle` stay as they are.

Ruling to keep in the KDoc of `switch`: every seat given to a player who is on the server is a switch, also when their previous match has ended and they stand in the holding world, because the other plugins still hold that player's state from the match before.

- [ ] **Step 1: Failing tests in `MatchSeatsTest`:** `a moving seat is listed under the new match and read as the old one`; `moved makes it present`; `the old match ending leaves the move standing`; `the new match ending removes the seat`; `a quit during the move leaves an away seat in the new match`; `a second move replaces the target and keeps the old match`; `a moving seat does not expire`.
- [ ] **Step 2: Failing tests in `MatchHostsTest`** with a recording fake `Switching` whose `toHolding` stores `then` so the test decides when it runs. `a seat for a player on the server runs the six steps in order` (asserts the recorded order `replayQuit, onLeave A, toHolding, seatsChanged, replayJoin, onJoin B`, and `seatOf` = A before `then`, B after); `matchOf during the quit replay is the old match`; Review Focus 1, 2 and 3 as three tests with those names in words; `a player whose match has ended is switched with both replays and no onLeave`; `seatedHere is true while a seat moves` (Review Focus 5); `a repeated order for the moving seat's match is granted and starts no second switch`.
- [ ] **Step 3: Run, expect FAIL:** `git add -A agent && nix develop -c make agent`.
- [ ] **Step 4: Implement** `Switching.kt`, `MatchSeats`, `MatchHosts`; wire a pass-through `Switching` and `seatedHere` in `AgentPlugin`.
- [ ] **Step 5: Run** `nix develop -c make agent`. Expected: PASS, all earlier tests of both files unchanged in meaning (a test that asserted `seatsChanged` at the order now asserts it at step 4; say so in the report).
- [ ] **Step 6: Commit** (`feat(paper): a seat for a player on the server moves in six steps`).

### Task 3: the replay and the Bukkit side

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/SwitchReplay.kt`, `BukkitSwitching.kt`
- Modify: `AgentPlugin.kt` (build them where the holding world is set up; `MatchHosts` reaches them through a `@Volatile` holder as it reaches `sight`), `HoldingWorld.kt` if `toHolding` needs a helper
- Test: `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/SwitchReplayTest.kt`

**Interfaces:**
- Consumes: `Switching` (Task 2), `HoldingWorld.protects/spawnAt`, `AgentPlugin.onRegionOf(player, task)` (offers a task again each second while the player is dead), `VisibilityListener.check(player)`.
- Produces:

```kotlin
/** One registered listener of an event, in the server's order. */
class Heard(val plugin: String, val enabled: () -> Boolean, val call: () -> Unit)

class SwitchReplay(private val own: String, private val skip: Set<String>, private val warn: (String, Throwable) -> Unit) {
    fun deliver(event: String, listeners: List<Heard>)
    companion object {
        const val ENV_SKIP = "SPAWNERY_SWITCH_SKIP_PLUGINS"
        fun skipFrom(env: String?): Set<String>
    }
}
```

`deliver` calls each listener whose plugin is enabled, is not `own` and is not in `skip` (names compared exactly), in list order; a throwable from one is passed to `warn` with the event's and the plugin's name and the rest still run. `skipFrom` splits on commas, trims, drops empties; null gives the empty set.

`BukkitSwitching(plugin, holding, replay, sight, onRegionOf)`: `replayQuit` builds `PlayerQuitEvent(player, null as Component?, PlayerQuitEvent.QuitReason.DISCONNECTED)`, `replayJoin` builds `PlayerJoinEvent(player, null as Component?)`; both map `Event.getHandlerList().registeredListeners` (already in priority order) to `Heard(it.plugin.name, it.plugin::isEnabled) { it.callEvent(event) }` and call `deliver`. Check both constructors against the Paper API on the compile classpath before writing them; if one differs, use the non-deprecated one that takes a `Component` and say so in the report. `toHolding`: a player not online gets nothing; one already in the holding world gets `then` at once; otherwise `player.teleportAsync(holding.spawnAt())` and, when it completes, `onRegionOf(player)` runs `sight.check(player)` and `then` (a failed teleport is logged as a warning and `then` still runs).

At startup, when the skip set is not empty, one info line lists it. At `ServerLoadEvent` one warning names every entry that matches no loaded plugin.

- [ ] **Step 1: Failing tests in `SwitchReplayTest`:** `listeners are called in the order given`; `the agent's own listeners are skipped`; `a plugin on the skip list is skipped, and a name differing in case is not`; `a disabled plugin is skipped`; `a listener that throws is warned about and the rest still run` (Review Focus 4); `skipFrom splits, trims and drops empties`, with `" LuckPerms, ,ViaVersion "` giving `{LuckPerms, ViaVersion}` and null giving the empty set.
- [ ] **Step 2: Run, expect FAIL** (`git add` the new files first).
- [ ] **Step 3: Implement** both classes and the wiring; replace Task 2's pass-through.
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(paper): the switch replays quit and join to the other plugins`).

### Task 4: the stand-in hears the replay, and the e2e shows a switch

**Files:**
- Modify: `hack/match-standin/cloud/spawnery/standin/match/MatchStandIn.java`, `hack/match-playground/cloud/spawnery/playground/match/MatchPlayground.java`
- Modify: `test/e2e/matches_test.go`, `hack/e2e-matches.sh` (the `-run` list and the header comment)

**Interfaces:**
- Consumes: the log lines the stand-in already writes (`onJoin match=… player=…`, `onLeave …`, `teleported …`) and the helpers `matches_test.go` uses to read a server's log and to seat a client.
- Produces: stand-in log lines `heard quit player=<uuid> match=<id or none>` and `heard join player=<uuid> match=<id or none>` from two `@EventHandler`s at `MONITOR`, where match is `Spawnery.api().matchOf(player)`; the playground logs the same two lines.

- [ ] **Step 1: `TestMatchesSwitchInProcess`.** Start matches of `skyduel` until two are on the same server (three starts suffice with two servers); call them A and B. Seat the client in A through the gateway and wait for `teleported … <A>_arena`. Connect the client to B and expect `alreadyThere`. Then, in that server's log after the connect, in this order: `heard quit player=P match=<A>`, `onLeave match=<A> player=P`, `heard join player=P match=<B>`, `onJoin match=<B> player=P`, `teleported player=P to=<B>_arena`. The log holds exactly one `logged in with entity id` line for the client since it was seated in A, and the client's connection is the one it logged in with. End both matches in `t.Cleanup`.
- [ ] **Step 2:** `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`, `nix build .#match-standin .#match-playground --no-link`. Expected: PASS. The e2e itself needs a container runtime and does not run on this machine: the report gives the command (`make e2e-matches` under the delegated scope) and the mutation for a throwaway worktree, `SwitchReplay.deliver` returning at once, which must make this test fail on the `heard quit` line. Do not claim a run that was not made.
- [ ] **Step 3: Commit** (`test(e2e): a client switches between two matches of one server`).

### Task 5: documentation

**Files:**
- Modify: `docs/plugin-api/what-a-plugin-can-do.md` (the matches part: a section "Switching between two matches on one server"), `docs/reference/known-issues.md`, `docs/guides/canvas.md` (one sentence: the switch is unmeasured on Canvas), `agent/api/src/main/java/cloud/spawnery/agent/api/MatchHost.java` (`onJoin`/`onLeave` Javadoc: what precedes them at a switch) and `SpawneryApi.java` (`connect` to a match on the player's own server)

- [ ] **Step 1: Write.** The section says, as coded: when a switch happens (any seat for a player already on the server); the six steps; that `matchOf` answers the old match during the quit replay and the new one during the join replay; what the replay is not (the connection stays open, the events do not pass the event bus so the server sends no quit or join message and removes nobody from the tab list, login events are not replayed, a listener's changes to the event's message are ignored); `switchSkipPlugins` with a YAML example on a group hosting `skyduel`, what belongs on it, and that an edit rolls the group; that a player who is dead is switched when they have respawned; that a player who disconnects in the middle hears no join replay and the plugins then get the real quit after the replayed one. Known issues gains one entry: the replay has run with no third-party plugin, what kind of plugin is likely to need the skip list, and that nothing of the switch has run on Canvas.
- [ ] **Step 2: Run** `nix develop -c hack/docs-length.sh`, `nix build .#docs-site --no-link`, `nix develop -c make agent`, `nix develop -c make manifests generate` leaving no diff. Expected: PASS.
- [ ] **Step 3: Commit** (`docs(matches): switching between two matches on one server`).
