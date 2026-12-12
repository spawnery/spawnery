# Matches, Stage 2 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A plugin sends a player into a match with `connect(player, Target.match(id))` or `Target.game(name)`, the match's host is told who arrives and who leaves, and a match-hosting server takes no login without a seat.

**Architecture:** A seat lives on the match's server. The operator sends a `SeatPlayer` order, the server answers with a `SeatOutcome`, and only then does the operator order the proxies to move the player; the server's report lists each match's seated players, which is how the seat reaches every picture. On the Paper agent the seats sit beside the live matches under the same lock, and a pre-login listener admits only players with a seat. The proxy skips match-hosting groups wherever it picks a group on its own.

**Tech Stack:** Go (controller-runtime, envtest), protobuf (`make proto`), Java (`agent/api`), Kotlin (`agent/common`, `agent/paper`, `agent/velocity`, JUnit), kind e2e.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`, stage 2 of its section 9 (sections 5.5, the arrival and departure parts of 5.8, and 5.9). This plan builds on the branch of stage 1 (`feat/matches-stage-1`), which is not released.

## What this stage leaves out

- **Sizing, retiring and rolling by matches** is stage 3. A retiring match host still leaves the proxies' table as every server does, so a `Target.game` connect never picks a match there and a `Target.match` connect to it fails to move the player.
- **Isolation, the holding world and what happens to a player whose match ended** is stage 4. Until then a player whose match ends stays on the server, in whatever world they were, with no seat. A host that wants them elsewhere sends them there before it ends the match, as the spec says. `worldName`, `worldNames` and `matchOfWorld` come with it.
- **The replayed quit and join for other plugins** is stage 5. A player who is on a server and is seated in another match there changes seats in place: the old host hears `onLeave`, the new one `onJoin`, and no other plugin hears anything.
- `spareMatches` and `switchSkipPlugins` stay out of the CRD.

Decisions the spec leaves open (my calls, Paul has not been asked):

- The operator keeps no seat table of its own. The server is asked first, and its next report, sent right behind the outcome, is the record. Two connects racing for the last seat are settled by the server's own count.
- The door listens on `AsyncPlayerPreLoginEvent`, which knows the player's id and needs no permissions. The existing login gate's `PlayerLoginEvent` is not used: Paper switches its reconfiguration API off for every login while such a listener is registered (`LoginGateSwitch`).
- A `Target.game` connect tries up to three matches when the first refuses, the bound a start already has.
- A server holds at most 4096 seats in all. Both sides enforce the same number, so that no report the operator caused is one it discards.

## Global Constraints

- A seat is asked of the server and acknowledged before any move is ordered. The operator waits `MatchOrderWait` (2500 ms) on each order and tries at most three matches for a game, so a connect stays inside the agent's ten seconds.
- A match is joined by id while it is `open` or `running`, and by game only while it is `open` with a free seat. A `starting` match seats nobody.
- A seat that is not taken up expires on the server after 300 000 ms (the bound `PendingSeats` uses). A seat outlives a quit by the game's `rejoinSeconds` (default 60, 0: it goes with the quit). Pending seats and seats in their rejoin time count against `maxPlayers`.
- A player has at most one seat on a server. Seating them in another match there ends the first seat.
- The seat is the door: a server whose `SPAWNERY_GAMES` is non-empty refuses the login of a player without a seat, with the translatable key `spawnery.join.seat`. There is no bypass permission.
- `connect` to a match-hosting group, or to one of its servers by name, is `REFUSED`.
- The proxy never picks a match-hosting group on its own: not from `fallbackGroups` at login or at rescue, and not from the groups a drain names.
- A server reports at most `MaxSeatsPerServer = 4096` seats over all its matches, at most `max_players` per match, and no player twice. A report beyond that is discarded whole.
- Wire: additions only, with the numbers Task 2 names. An operator older than this refuses the new connect targets as it refuses any unknown request.
- A group without `spec.matches` behaves as before on every path: its servers register no door, its pods do not change (`internal/podspec/hash_golden_test.go` must not move), and connects to it resolve as today.
- Nothing in this repository names a network that uses it. Examples use the invented games `skyduel` and `tower`.
- Commits: Conventional Commits with a scope, body wrapped at 72. No version bump here.
- Every build and test command runs through `nix develop -c`. Envtest packages run with `-p 1`. `git add` new files before `make agent`: Nix reads the index.
- The repo has a `.codegraph/` index: use `codegraph explore "<symbols>"` (or the `codegraph_explore` MCP tool) before grep/Read.
- Code comments follow the repo's rule: none unless a reader could not derive it from the code.

## Review Focus

- **A player who arrives before their seat, or without one.** The order of seat and move is the whole design. Task 4 tests that no `MovePlayer` goes out before the `SeatOutcome` arrived, and Task 7 that a pre-login without a seat is refused while one with a pending seat is admitted.
- **A proxy rollout under running matches.** A transferred player comes back as a fresh login to the same server. Task 6 tests that a seat survives a quit for `rejoinSeconds`, that the login inside it is admitted and produces `onJoin` again, and that the seat is gone after it.
- **The last seat, asked for twice.** Task 6 tests that two orders for the last seat of a match give one `ok` and one `FULL`; Task 4 that a `FULL` answer to a game connect goes on to the next match.
- **A seat nobody takes up.** Task 6 tests that it counts against the match for 300 seconds and frees the place afterwards, so a failed move cannot hold a seat for the life of the match.
- **Bounds that both sides share.** Stage 1 shipped a report bound the operator's own placements could break. Task 3 and Task 6 test the same three numbers on each side (seats per match, no player twice, 4096 per server), and an agreement test reads the Kotlin constant against the Go one.

---

### Task 1: `rejoinSeconds` on a game

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (`GameSpec`)
- Generated: `zz_generated.deepcopy.go`, `config/crd/bases/`, `charts/spawnery/templates/crds.yaml`, `docs/reference/crds.md`
- Test: `api/v1alpha1/servergroup_envtest_test.go`

**Interfaces:**
- Produces: `GameSpec.RejoinSeconds *int32 \`json:"rejoinSeconds,omitempty"\`` with default 60, minimum 0, maximum 3600; `func (g *GameSpec) RejoinWindowSeconds() int32` (60 for nil).

- [ ] **Step 1: Write the failing envtests** `TestRejoinSecondsDefaultsToSixty` and `TestRejoinSecondsIsBounded` (-1 and 3601 refused, with the field path in the message).
- [ ] **Step 2: Run** `nix develop -c go test ./api/v1alpha1/ -run Rejoin -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** The field doc says what a seat is and that the time also covers a player a leaving proxy hands to another proxy.
- [ ] **Step 4: Regenerate** `nix develop -c make manifests generate`, rerun Step 2, and `nix develop -c go test ./internal/podspec/ -run Digest -count=1`. Expected: PASS, goldens unchanged.
- [ ] **Step 5: Commit** `feat(api): rejoinSeconds on a game`.

### Task 2: Wire

**Files:**
- Modify: `proto/spawnery/agent/v1alpha1/agent.proto`
- Generated: `internal/agentpb/`, `agent/common/src/proto/java/`, `internal/agentpb/testdata/agent.wire.golden`

**Interfaces:**
- Produces, with these numbers:
  - `ConnectRequest.target` gains `string match = 4;` (a match id) and `string game = 5;`.
  - `ConnectResult` gains `string match = 4;` (the id of the match the player was seated in; empty for a server or group target).
  - `message SeatPlayer { uint64 id = 1; string match_id = 2; string player_uuid = 3; }`
  - `message SeatOutcome { enum Refusal { REFUSAL_UNSPECIFIED = 0; UNKNOWN_MATCH = 1; NOT_JOINABLE = 2; FULL = 3; SHUTTING_DOWN = 4; } uint64 id = 1; bool ok = 2; Refusal refusal = 3; string message = 4; }`
  - `OperatorToServer`: `seat_player = 9`. `ServerMessage`: `seat_outcome = 9`.
  - `StartMatch` gains `int32 rejoin_seconds = 5;`.
  - `ReportedMatch` gains `repeated string players = 7;` (every seat: pending, present, and inside its rejoin time).
  - `GroupState` gains `bool hosts_matches = 18;` (the group sets `spec.matches`, whether or not it owns a game).
- Comments say: the seat is acknowledged before the move; `players` on `MatchState` is no longer always empty; an agent older than `SeatPlayer` ignores it and the connect is `UNAVAILABLE`.

- [ ] **Step 1: Edit the proto**, then `nix develop -c make proto`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/agentpb/ -count=1`. Expected: FAIL in the golden test.
- [ ] **Step 3: Update the golden** (`-run TestTheWireFormatMatchesTheGolden -update`), rerun. Expected: PASS.
- [ ] **Step 4: Commit** `feat(agentpb): seats on the agent channel`.

### Task 3: Seats in the registry and the picture

**Files:**
- Modify: `internal/match/registry.go` (`Match.Players`), `internal/agentserver/matchreport.go` (`matchReportFrom`), `internal/agentserver/matches.go` (`orderMatch` sends `rejoin_seconds`), `internal/netstate/netstate.go` (`ToMatchState`, `GroupState.HostsMatches`)
- Test: the `_test.go` files beside them

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces:
  - `match.Match.Players []string`, copied in and out like `Attributes`; a change of players is a change for `Report`'s `changed` result.
  - `const MaxSeatsPerServer = 4096` in `internal/agentserver`. `matchReportFrom` discards a report with a player string that is not a UUID, more players in a match than its `max_players`, a player in two matches, or more than `MaxSeatsPerServer` players in all.
  - `ToMatchState` fills `players` sorted; `GroupState.HostsMatches` is `g.HostsMatches()`.
  - `StartMatch.rejoin_seconds` is the game's `RejoinWindowSeconds()`.

- [ ] **Step 1: Write failing tests:** `TestAReportsPlayersReachThePicture`, `TestAChangeOfPlayersIsAChange`, one table case per new discard reason, `TestAStartCarriesTheGamesRejoinTime`, `TestAMatchGroupSaysSoInItsState` (a group that lost every game to an older one still reads `hosts_matches`).
- [ ] **Step 2: Run** `nix develop -c go test ./internal/match/ ./internal/agentserver/ ./internal/netstate/ -run 'Players|Rejoin|MatchGroup|Report' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the three packages whole with `-p 1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agentserver): seated players in the match picture`.

### Task 4: `connect` to a match or a game

**Files:**
- Create: `internal/agentserver/seats.go`, `internal/agentserver/seats_test.go`, `internal/agentserver/seats_envtest_test.go`
- Modify: `internal/agentserver/requests.go` (`answerConnect`), `internal/agentserver/worldhistory.go` (`answersOffTheLoop` also true for a connect whose target is a match or a game), `internal/agentserver/server.go` (`ServerMessage_SeatOutcome` branch, a waiter for seat orders beside the one for match orders)

**Interfaces:**
- Consumes: Tasks 2 and 3; `orders[T]`, `await`, `MatchOrderWait`, `gameOwner` from stage 1.
- Produces:
  - `type seatCandidate struct { ID, PodUID, Server string; Number int32; Players, MaxPlayers int }` and `func seatOrder(cands []seatCandidate) []seatCandidate`: most players first, then the lowest number, then id; at most three.
  - `func (s *Server) answerSeatConnect(ctx, logger, id, reqID, player *agentpb.RosterEntry, req *agentpb.ConnectRequest) *agentpb.CloudResponse`, called by `answerConnect` after it has found the player in the roster and before anything resolves a server:
    - **Match target:** `Find` fails is `NOT_FOUND`; a `starting` match is `REFUSED`, saying it takes players once its host opens it.
    - **Game target:** no group owns the game is `NOT_FOUND`; candidates are the game's `open` matches with fewer players than `MaxPlayers` whose server is in the picture and `registered`; none is `UNAVAILABLE`, saying no match of the game has a free seat and that starting one is the caller's decision.
    - For each candidate (one for a match target, up to three from `seatOrder` for a game): send `SeatPlayer`, wait `MatchOrderWait`. `ok`: stop. `UNKNOWN_MATCH`: for a match target `NOT_FOUND`, for a game the next candidate. `FULL` or `NOT_JOINABLE`: for a match target `REFUSED` with the server's sentence, for a game the next candidate. `SHUTTING_DOWN`, not sent or no answer: for a match target `UNAVAILABLE`, for a game the next candidate. Nobody left: `UNAVAILABLE`.
    - After `ok`: if the roster has the player on the match's server, answer `already_there` and order nothing; otherwise `Proxies.Move` to that server and answer `ordered`. Both carry `target` (the server) and `match` (the id).
  - `answerConnect` refuses a `group` target that `HostsMatches()`, and a `server` target whose `Server` belongs to such a group, with `REFUSED`: a match host is joined by match or by game.
  - A `SeatOutcome` with an id nobody waits on, or from another pod than the one asked, is dropped.

- [ ] **Step 1: Write failing unit tests** in `seats_test.go`: `TestSeatOrderFillsTheFullestMatchFirst`, `TestSeatOrderOffersAtMostThree`; with the fake fan-out and fake fleet the connect tests use: `TestAConnectToAMatchSeatsThenMoves` (the fleet has no move before the outcome was delivered, and one after), `TestAPlayerAlreadyOnTheServerIsSeatedAndNotMoved`, `TestAConnectToAStartingMatchIsRefused`, `TestAConnectToAnUnknownMatchIsNotFound`, `TestAFullMatchRefusesByIdAndPassesOnByGame`, `TestAGameWithNoOpenSeatIsUnavailable`, `TestAGameConnectSkipsAMatchOnAnUnregisteredServer`, `TestASilentServerSeatsNobodyAndNothingMoves`, `TestOneServerCannotAnswerAnothersSeat`, `TestAConnectToAMatchGroupOrItsServerIsRefused`, `TestAConnectToAnOrdinaryGroupIsUnchanged`.
- [ ] **Step 2: Write the failing envtest** `TestAServerCanSeatAPlayerInItsOwnMatch`: the hosting pod's own session sends the connect, answers the `SeatPlayer` it receives, and gets the result within a second.
- [ ] **Step 3: Run** `nix develop -c go test ./internal/agentserver/ -run 'Seat|Connect' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** the package whole with `-race -p 1`. Expected: PASS.
- [ ] **Step 6: Commit** `feat(agentserver): connect a player to a match or a game`.

### Task 5: API, connector and mirror

**Files:**
- Modify: `agent/api/src/main/java/cloud/spawnery/agent/api/Target.java`, `ConnectResult.java`, `MatchHost.java`, `Match.java`, `SpawneryApi.java`, `agent/api/src/test/java/cloud/spawnery/agent/api/FakeApi.java`, `RecordCompatibilityTest.java`, `ValueTypesTest.java`
- Modify: `agent/common/src/main/kotlin/cloud/spawnery/agent/CloudConnector.kt`, `NetworkMirror.kt`, `MirrorApi.kt`, `Matches.kt`, and their tests

**Interfaces:**
- Produces:
  - `Target.match(String id)` and `Target.game(String name)` with records `Target.Match(String id)` and `Target.Game(String name)`.
  - `ConnectResult(boolean ordered, boolean alreadyThere, String target, String match)`; the three-argument constructor stays and reads `match` as `""`.
  - `MatchHost`: `default void onJoin(Match match, UUID player) {}` and `default void onLeave(Match match, UUID player) {}`.
  - `Match`: `List<UUID> players();` (the players seated in it and on this server now).
  - `SpawneryApi`: `Optional<Match> matchOf(UUID player);` (servers only; a proxy throws `UnsupportedOperationException`).
  - `MatchHosting` gains `fun matchOf(player: UUID): Match?`; `MirrorApi.matchOf` delegates.
  - `CloudConnector.connect` sends the two new targets; `NetworkMirror.hostsMatches(group: String): Boolean` from `GroupState.hosts_matches`.
- Javadoc says: `onJoin` and `onLeave` run on the player's region; `onJoin` follows the real join of a player who arrives and comes again for one who returns inside the rejoin time; `onLeave` comes before the quit; a player seated in another match on the same server changes seats in place and no other plugin is told; what `MatchInfo.players` now holds; that a host wanting its players elsewhere after a match sends them before it ends the match.

- [ ] **Step 1: Write failing tests:** `theThreeArgumentConnectResultStillBuildsAndNamesNoMatch`; `connect to a match sends its id`; `connect to a game sends its name`; `the answer carries the match the player was seated in`; `the mirror knows a match group`; `matchOf throws on a proxy`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.** `MatchHosts` gets a `matchOf` that returns null for now, so the build is whole; Task 6 fills it.
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agent): connect to a match, and the host hears who joins`.

### Task 6: Seats on the Paper agent

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchSeats.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/MatchSeatsTest.kt`
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchHosts.kt`, `MatchMessages.kt`, `ServerRole.kt`, `agent/common/src/test/kotlin/cloud/spawnery/agent/FakeRole.kt`, `internal/podspec/kotlin_agreement_test.go`
- Test: `MatchHostsTest.kt`, `MatchMessagesTest.kt`, `ServerRoleTest.kt`

**Interfaces:**
- Consumes: Task 2 Java classes, Task 5 API.
- Produces:
  - `internal class MatchSeats(private val clockMillis: () -> Long)`: plain data, not thread-safe, used by `MatchHosts` under its lock. A seat is `PENDING` (ordered, player not here), `PRESENT`, or `AWAY` (quit, inside its rejoin time). `fun seated(match: String): List<UUID>`, `fun present(match: String): List<UUID>`, `fun of(player: UUID): String?`, `fun total(): Int`, `fun put(match: String, player: UUID, present: Boolean)`, `fun arrived(player: UUID): String?`, `fun left(player: UUID, rejoinMillis: Long): String?`, `fun drop(match: String)`, `fun expire(): Boolean` (pending seats older than `PENDING_MILLIS = 300_000`, away seats past their time). `const val MAX_SEATS = 4096`.
  - `MatchHosts.seat(order: SeatPlayer, online: Boolean): SeatOutcome`: `UNKNOWN_MATCH` for a match not live here; `SHUTTING_DOWN` after `shutDown()`; `NOT_JOINABLE` while it is `STARTING`; `ok` and nothing else for a player already seated in it; `FULL` when the match's seats equal `max_players` or the server's reach `MAX_SEATS`. Otherwise the player's seat in another match here ends, the new seat is stored (`PRESENT` when `online`, else `PENDING`), and for an online player the old host's `onLeave` and then the new host's `onJoin` run through `onPlayer`.
  - `MatchHosts.admits(player: UUID): Boolean`: the player holds a `PENDING` or `AWAY` seat in a live match.
  - `MatchHosts.arrived(player: UUID): Match?` (the seat becomes `PRESENT`), `MatchHosts.joined(player: UUID)` (the host's `onJoin`), `MatchHosts.leaving(player: UUID)` (the host's `onLeave`; the seat becomes `AWAY` for the match's `rejoin_seconds`, or is removed when that is 0).
  - `MatchHosts.matchOf(player: UUID): Match?` for a `PRESENT` seat; `Match.players()` is the match's `PRESENT` seats; `Match.info().players()` and the report carry all of its seats.
  - Ending a match drops its seats. `tick()` calls `expire()`. Every change of seats calls `changed()`.
  - The constructor gains `onPlayer: (UUID, Runnable) -> Unit` (the player's region; a no-op for a player who has gone). No host code runs under the lock.
  - `MatchMessages.seat(order: SeatPlayer, online: Boolean)`: the outcome and then the report, under the lock every outcome uses.
  - `ServerRole(..., seatPlayer: (SeatPlayer) -> Unit = {})` and `SEAT_PLAYER` in `onMessage`; `FakeRole` in step.
  - A Go agreement test: `MatchSeats.MAX_SEATS` equals `agentserver.MaxSeatsPerServer`.

- [ ] **Step 1: Write failing tests** in `MatchSeatsTest.kt`: `a pending seat counts and expires after 300 seconds`; `an away seat counts for its rejoin time and is gone after it`; `a rejoin time of zero removes the seat at the quit`; `dropping a match drops its seats`.
- [ ] **Step 2: Write failing tests** in `MatchHostsTest.kt`: `a seat in an open match is granted and reported`; `a starting match seats nobody`; `an unknown match seats nobody`; `two orders for the last seat give one ok and one FULL`; `a seat nobody takes up frees its place after 300 seconds`; `a player seated twice in one match is seated once`; `an arriving player turns present and the host hears onJoin`; `a leaving player is away and the host hears onLeave`; `a player who returns inside the rejoin time is admitted and joins again`; `after the rejoin time the player is not admitted`; `an online player seated in another match leaves one and joins the other`; `ending a match drops its seats and admits none of them`; `the server refuses a seat beyond 4096`; `a host that throws in onJoin is logged and the seat stays`; a threaded test that seats, joins and quits concurrently and ends with every `onJoin` matched by an `onLeave` or a present seat.
- [ ] **Step 3: Write failing tests** in `MatchMessagesTest.kt` and `ServerRoleTest.kt`: `a seat's outcome precedes a report that lists the player`; `a SeatPlayer order reaches the seat callback`.
- [ ] **Step 4: Run** `git add agent && nix develop -c make agent`. Expected: FAIL in the new tests.
- [ ] **Step 5: Implement.**
- [ ] **Step 6: Run** `nix develop -c make agent` and `nix develop -c go test ./internal/podspec/ -run Agree -count=1 -p 1`. Expected: PASS.
- [ ] **Step 7: Commit** `feat(paper): seats in a match`.

### Task 7: The door

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/SeatDoor.kt`, `SeatDoorListener.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/SeatDoorTest.kt`
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/AgentPlugin.kt`

**Interfaces:**
- Consumes: Task 6.
- Produces:
  - `object SeatDoor { const val KEY = "spawnery.join.seat"; fun refusal(): Component }` with the fallback text `This server is joined through a match.`, built like `LoginGate.refusal`.
  - `class SeatDoorListener(private val hosts: MatchHosts, private val log: (String) -> Unit) : Listener`: `AsyncPlayerPreLoginEvent` at `HIGH`, only when the event is still allowed, disallows with `KICK_OTHER` and `SeatDoor.refusal()` unless `hosts.admits(uniqueId)`; `PlayerJoinEvent` at `LOWEST` calls `hosts.arrived`, and a player for whom it returns null is kicked with the same message; `PlayerJoinEvent` at `MONITOR` calls `hosts.joined`; `PlayerQuitEvent` at `LOWEST` calls `hosts.leaving`.
  - `AgentPlugin` registers the listener once, in `onEnable`, when `hosts.listsGames`, and logs one line saying so. It wires `seatPlayer` to `messages.seat(order, online = server.getPlayer(uuid) != null)` and `onPlayer` to the player's entity scheduler.
  - The decision itself is a pure function `SeatDoor.admits(alreadyRefused: Boolean, hasSeat: Boolean): Boolean`, so that the tests need no server.

- [ ] **Step 1: Write failing tests** in `SeatDoorTest.kt`: `a login with a seat is admitted`; `a login without a seat is refused`; `a login another plugin refused stays refused`; `the refusal is translatable under spawnery.join.seat`.
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.** A server without games registers nothing; say that in the commit body, since it is what keeps every other installation untouched. The door relies on the pre-login event carrying the id the proxy forwarded, not an offline one; Task 9's end-to-end run is where that is seen, so write the assumption into the report.
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(paper): a match host takes no login without a seat`.

### Task 8: The proxy skips match groups

**Files:**
- Modify: `agent/velocity/src/main/kotlin/cloud/spawnery/agent/velocity/Router.kt`, `AgentPlugin.kt`
- Test: `agent/velocity/src/test/kotlin/cloud/spawnery/agent/velocity/RouterTest.kt`, `RescueTest.kt`, `DrainTest.kt`

**Interfaces:**
- Consumes: Task 5 `NetworkMirror.hostsMatches`.
- Produces: `Router(directory, fill, skip: (group: String) -> Boolean = { false })`; `choose` passes over every group for which `skip` is true, before it looks at candidates. `AgentPlugin` passes `mirror::hostsMatches`. A move the operator orders (`MovePlayer`) names a server and does not go through `choose`, so it still reaches a match host.

- [ ] **Step 1: Write failing tests:** `a match group in the try list is passed over` (login); `a rescue never lands on a match group`; `a drain never sends anybody to a match group`; `a group that is not a match group is chosen exactly as before`; `a move ordered by the operator still reaches a match host` (in `ProxyRoleTest.kt` if that is where moves are tested).
- [ ] **Step 2: Run** `git add agent && nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(velocity): never pick a match host unasked`.

### Task 9: End to end, docs and known issues

**Files:**
- Modify: `test/e2e/matches_test.go` and its manifests under `test/e2e/manifests/`, `hack/match-standin/` (the stand-in logs `onJoin` and `onLeave` with the player's id), `docs/plugin-api/what-a-plugin-can-do.md`, `docs/reference/known-issues.md`

**Interfaces:**
- Consumes: everything above; the held-join helpers in `test/e2e/tutorial_test.go` (`heldJoin`, `whereIs`), which log a real client in through a proxy.

- [ ] **Step 1: Write `TestMatchesSeatAndDoor`.** The suite gets a proxy that takes a client, an ordinary group `lobby`, and `fallbackGroups: [duels, lobby]` on the proxy group, with `duels` first on purpose. A held join lands on `lobby`, never on `duels`. A start of `skyduel` shows `OPEN`. `connect(player, game skyduel)` is answered `ordered` with the match's id; within thirty seconds the roster has the player on the match's server and `NetworkState.matches` lists them in that match, and the stand-in's log has its `onJoin`. A `connect` of the same player to group `duels`, and one to the match's server by name, are `REFUSED`. The first client disconnects: the stand-in logs `onLeave`, and the match lists the player until `rejoinSeconds` (set to 5 in the manifest) has passed.
- [ ] **Step 2: Docs.** `what-a-plugin-can-do.md` gains the two targets, the callbacks, `matchOf`, the rejoin time and the door, and loses the sentences that said the operator sends nobody into a match. `known-issues.md`: delete the entry about players reaching a match host without the operator; add one saying a player whose match has ended stays on the server without a seat until a plugin sends them on, and one saying a match host that is retiring or being replaced takes no new player.
- [ ] **Step 3: Run** `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`, `nix develop -c hack/docs-length.sh`. Expected: PASS. Run `make e2e-matches` on a machine with a container runtime; in a throwaway worktree first let the operator order the move before it sends the seat, record the door refusing the player, and remove the worktree.
- [ ] **Step 4: Commit** `test(e2e): a player is seated, moved and admitted`.

### After this plan

Stage 3 is planned against the code as it stands after this one. No release is cut between the stages unless Paul says so.
