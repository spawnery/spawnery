# A full match lets in the players a full server lets in: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `Target.match(id)` seats a player who holds `spawnery.join.full.<group of the match's server>` where the connect is made even in a full match, and that player takes no seat.

**Architecture:** The agent that builds a `ConnectRequest` for a match reads the permission and sets a flag; the operator copies it into `SeatPlayer`; the Paper host gives such an order a seat marked as beyond the seats, which neither the full check nor the report's `players` count and which the report lists separately as `beyond_seats`.

**Tech Stack:** Go (operator, `internal/agentserver`, `internal/match`, `internal/openmatches`), protobuf (`proto/spawnery/agent/v1alpha1/agent.proto`), Kotlin agents (`agent/common`, `agent/paper`, `agent/velocity`).

**Spec:** `docs/superpowers/specs/2026-12-23-match-seat-bypass-design.md`

## Global Constraints

- Permission string: `spawnery.join.full.<group>` exactly, `<group>` being the ServerGroup of the match's server.
- The permission counts only when **set and true**: Velocity `getPermissionValue(node) == Tristate.TRUE`; Paper `isPermissionSet(node) && hasPermission(node)`. `LoginGate`'s own check stays `hasPermission`.
- The flag is set only for `Target.Match`, only for a player connected to the requesting agent; never for `Target.Game`, `Target.Server`, `Target.Group`.
- A beyond-seat player is in neither `ReportedMatch.players` nor `MatchState.players` nor `MatchInfo.players`, and never counts against `maxPlayers`.
- Every other refusal stands: `STARTING`, closed door (except for a player the match already lists, beyond seats included), shutting down, unknown match, `MatchSeats.MAX_SEATS` (4096; beyond seats count toward it).
- The mark lives as long as the seat: an unflagged order renews a marked seat unchanged; a marked seat taken back from a move returns marked and needs no room. A flagged order for a player holding an ordinary seat in that match keeps the ordinary seat.
- A kept-open match whose only occupants hold beyond seats is not empty.
- Any old component in the chain (requesting agent, operator, host agent) gives today's `FULL`.
- Wire: new field numbers only. `ConnectRequest.beyond_seats = 7` (bool), `SeatPlayer.beyond_seats = 4` (bool), `ReportedMatch.beyond_seats = 8` (repeated string, UUIDs, sorted). After `make proto`: `go test ./internal/agentpb -run TestTheWireFormatMatchesTheGolden -update`.
- No version bump in this branch (`imageVersion`, `operatorVersion`, chart move at the release).
- Commits: Conventional Commits with the scope of the part touched; body wrapped at 72; no attribution lines.

## Review Focus

1. A match that is full of ordinary seats plus one beyond seat: the next ordinary player is still refused `FULL`, and an ordinary player leaving frees a seat for the next one (the beyond seat never fills it). Test in Task 3.
2. A beyond-seat player in a match whose server then closes its door asks again (rejoin within the away time): the operator does not refuse with the closed-door message. Test in Task 2.
3. An op on Paper with no explicit grant asks for a full match: no flag, refused as today. Test in Task 4.
4. A host report listing the same UUID in `players` of one match and `beyond_seats` of another, or twice in `beyond_seats`: the report is rejected as malformed, as a duplicate seat is today. Test in Task 1.
5. A kept-open round where staff is the only one present: not ended as surplus. Test in Task 2.

---

### Task 1: Wire fields and the operator's match record

**Files:**
- Modify: `proto/spawnery/agent/v1alpha1/agent.proto` (`ConnectRequest`, `SeatPlayer`, `ReportedMatch`), then `make proto` regenerates `internal/agentpb/` and `agent/common/src/proto/java/`
- Modify: `internal/agentpb/testdata/agent.wire.golden` (via `-update`)
- Modify: `internal/match/registry.go` (`Match`, `clone`, the change comparison near line 567)
- Modify: `internal/agentserver/matchreport.go` (`matchReportFrom`, `seatedPlayers`)
- Test: `internal/agentserver/matchreport_test.go`, `internal/match/registry_test.go`

**Interfaces:**
- Produces: `agentpb.ConnectRequest.GetBeyondSeats() bool`, `agentpb.SeatPlayer.BeyondSeats bool`, `agentpb.ReportedMatch.GetBeyondSeats() []string`; Java `ConnectRequest.Builder.setBeyondSeats(boolean)`, `SeatPlayer.getBeyondSeats()`, `ReportedMatch.Builder.addAllBeyondSeats(Iterable<String>)`; `match.Match.Beyond []string` (lowercase UUIDs, sorted).

- [ ] **Step 1: Proto.** Add the three fields with the numbers in Global Constraints. Comments: `ConnectRequest.beyond_seats`: the player holds `spawnery.join.full.<group>` for the target match's server's group where the request is made; only read with `target.match`; such a player is seated in a full match and takes no seat. `SeatPlayer.beyond_seats`: copied from the request. `ReportedMatch.beyond_seats`: players holding a place beyond the seats, never in `players`, not counted against `max_players`. Extend the `target.match` comment's REFUSED clause: "has no free seat, unless beyond_seats".
- [ ] **Step 2:** `nix develop -c make proto`, then `nix develop -c go test ./internal/agentpb -run TestTheWireFormatMatchesTheGolden -update`, then the same without `-update`. Expected: PASS.
- [ ] **Step 3: Failing tests** in `matchreport_test.go`:
  - `TestAReportCarriesBeyondSeatsApartFromPlayers`: a match with `max_players: 2`, `players: [a, b]`, `beyond_seats: [c]` is accepted; the `match.Match` has `Players == [a b]`, `Beyond == [c]`.
  - `TestBeyondSeatsDoNotCountAgainstMaxPlayers`: `max_players: 1`, `players: [a]`, `beyond_seats: [b, c]` is accepted.
  - `TestAPlayerBeyondTheSeatsAndSeatedIsRefused`: c in `players` of one match and `beyond_seats` of another → error containing `twice or one seated in another match`; c twice in one `beyond_seats` → same error.
  - `TestBeyondSeatsCountTowardTheServerCap`: players plus beyond seats over `MaxSeatsPerServer` → error.
  - `TestABeyondSeatThatIsNotAUUIDIsRefused`.
  In `registry_test.go`: `TestAReportThatOnlyChangesBeyondSeatsIsAChange` (the comparison near line 567 treats a different `Beyond` set as changed).
- [ ] **Step 4:** Run `nix develop -c go test ./internal/agentserver ./internal/match -run 'Beyond|BeyondSeats' -count=1`. Expected: FAIL (field unknown / not filled).
- [ ] **Step 5: Implement.** `Match.Beyond []string` with a doc line ("UUIDs holding a place beyond the seats: a player with spawnery.join.full.<group>; not counted against MaxPlayers"); `clone` copies it; the change comparison compares `sortedSet(Beyond)`. `matchReportFrom` counts `len(beyond_seats)` into `seats` for the cap, validates them through the same `seated` map as players (so a UUID can appear once per report across both lists), and fills `Beyond`, sorted. `max_players` is checked against `players` only.
- [ ] **Step 6:** Run the Step 4 command, then `nix develop -c go test ./internal/agentserver ./internal/match ./internal/agentpb -count=1`. Expected: PASS.
- [ ] **Step 7: Commit** `feat(agentpb): carry a seat beyond a match's seats on the wire`.

### Task 2: The operator forwards the flag and counts beyond seats as listed, not seated

**Files:**
- Modify: `internal/agentserver/seats.go` (`listsPlayer`, `seatInMatch`, `seatInGame`, `askSeat`)
- Modify: `internal/agentserver/keepopen.go` (`roundOf`, `stillEndable`)
- Modify: `internal/openmatches/decide.go` (`Round`, the empty checks at lines ~122 and ~147)
- Test: `internal/agentserver/seats_test.go`, `internal/agentserver/keepopen_test.go`, `internal/openmatches/decide_test.go`

**Interfaces:**
- Consumes: Task 1's `GetBeyondSeats()`, `SeatPlayer.BeyondSeats`, `match.Match.Beyond`.
- Produces: `func (s *Server) askSeat(ctx context.Context, c seatCandidate, player string, beyond bool) (*agentpb.SeatOutcome, bool)`; `openmatches.Round.Beyond int`.

- [ ] **Step 1: Failing tests** in `seats_test.go` (use the existing `askSeat` test helper and fake server stream):
  - `TestAMatchConnectForwardsBeyondSeats`: a `ConnectRequest{Match: id, BeyondSeats: true}` makes the operator send a `SeatPlayer` with `BeyondSeats: true`; without it, `false`.
  - `TestAGameConnectNeverForwardsBeyondSeats`: `ConnectRequest{Game: g, BeyondSeats: true}` sends `SeatPlayer{BeyondSeats: false}`.
  - `TestAPlayerBeyondTheSeatsPassesAClosedDoor`: the match's server has `joins_closed`, the player is in `Match.Beyond`: the request reaches `SeatPlayer` (not the closed-door refusal), and the candidate's `HeldBefore` is true.
  - `TestBeyondSeatsLeaveAGameCandidateOpen`: a match with `MaxPlayers: 2`, `Players: [a]`, `Beyond: [b, c]` is still a `seatInGame` candidate with `Players: 1`.
  In `decide_test.go`: `TestAKeptRoundWithOnlyBeyondSeatsIsNotSurplus` (`Marked`, `Seats: 0`, `Beyond: 1` is not ended; same round with `Beyond: 0` is) and the same for the outdated branch near line 147. In `keepopen_test.go`: `TestStillEndableKeepsARoundWithBeyondSeats`.
- [ ] **Step 2:** Run `nix develop -c go test ./internal/agentserver ./internal/openmatches -run 'Beyond' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** `listsPlayer` also searches `m.Beyond`. `seatInMatch` passes `req.GetBeyondSeats()` (thread `req` or the bool through `answerSeatConnect`); `seatInGame` passes `false`. `askSeat` sets `SeatPlayer.BeyondSeats`. `seatInGame`'s candidate filter and `seatCandidate.Players` keep using `len(m.Players)`. `roundOf` sets `Beyond: len(m.Beyond)`; the two empty checks in `decide.go` add `&& r.Beyond == 0`; the `Round` field comment says what it counts. `stillEndable` returns false when `len(m.Beyond) > 0`.
- [ ] **Step 4:** Run the Step 2 command, then `nix develop -c go test ./internal/agentserver ./internal/openmatches ./internal/match -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agentserver): seat a player beyond a full match's seats on the agent's word`.

### Task 3: The Paper host gives marked seats

**Files:**
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchSeats.kt`
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchHosts.kt` (`seat`, `takeBack`, `hasRoom` callers, `report`)
- Test: `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/MatchSeatsTest.kt`, `MatchHostsTest.kt`

**Interfaces:**
- Consumes: Task 1's `SeatPlayer.getBeyondSeats()`, `ReportedMatch.Builder.addAllBeyondSeats`.
- Produces: in `MatchSeats`: `fun put(match: String, player: UUID, beyond: Boolean = false)`, `fun move(match: String, player: UUID, beyond: Boolean = false)`, `fun beyond(match: String): List<UUID>`, `fun isBeyond(player: UUID): Boolean`; `seated(match)` leaves marked seats out.

- [ ] **Step 1: Failing tests** in `MatchHostsTest.kt` (existing helpers build `SeatPlayer` orders; add `beyondSeats = true`):
  - `a flagged order seats a player in a full match`: match with `maxPlayers = 2`, two seated; flagged order for c → ok; `report()` lists `players == [a, b]` and `beyond_seats == [c]`.
  - `a beyond seat leaves the next ordinary order full`: after the above, an unflagged order for d → `FULL`.
  - `a beyond seat never fills a freed seat`: after a releases, an unflagged order for d → ok; `players == [b, d]`, `beyond_seats == [c]`.
  - `a flagged order takes no seat in a match with room`: `maxPlayers = 4`, one seated, flagged order for c → `players` has one, `beyond_seats == [c]`.
  - `a flagged order keeps an ordinary seat as it is`: a seated, flagged order for a → still in `players`, not in `beyond_seats`.
  - `an unflagged order renews a marked seat as marked`.
  - `a marked seat taken back from a move returns marked into a full match`: c marked in full match A, order seats c in match B (move begins), order back to A before the switch → granted, c still in A's `beyond_seats`, A's `players` unchanged.
  - `a flagged order is still refused while starting, behind a closed door, and shutting down` (three cases, existing refusals).
  - `beyond seats count toward the server cap` (a flagged order at `MAX_SEATS` total → `FULL`).
  In `MatchSeatsTest.kt`: pending lapse and away time apply to a marked seat as to any other.
- [ ] **Step 2:** Run `nix develop -c make agent` (or the paper module's test task through the Nix build). Expected: the new tests FAIL. `git add` new files first; Nix builds read the index.
- [ ] **Step 3: Implement.** `Seat` carries `beyond: Boolean`; `byMatch` keeps all seats for lookups, `seated(match)` filters out marked ones, `beyond(match)` returns the marked ones; the leaving seat of a move keeps its mark so `back` restores it. In `MatchHosts.seat`: when `order.beyondSeats` and the player holds no seat in the match, skip the `maxPlayers` check (keep the `MAX_SEATS` check) and `put`/`move` with `beyond = true`; the `held == order.matchId` branch renews whatever is held. `takeBack`'s room test passes for a seat that was marked in the match it returns to. `report()` adds `addAllBeyondSeats(seats.beyond(id).map(UUID::toString).sorted())`.
- [ ] **Step 4:** Run `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agent): a match seats a player beyond its seats when the operator says so`.

### Task 4: The requesting agent reads the permission

**Files:**
- Create: `agent/common/src/main/kotlin/cloud/spawnery/agent/FullBypass.kt`
- Modify: `agent/common/src/main/kotlin/cloud/spawnery/agent/CloudConnector.kt` (constructor, `askConnect`)
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/LoginGate.kt` (`permission` delegates to `FullBypass.permission`)
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/AgentPlugin.kt`, `agent/velocity/src/main/kotlin/cloud/spawnery/agent/velocity/AgentPlugin.kt` (pass the platform check)
- Modify: `agent/api/src/main/java/cloud/spawnery/agent/api/Target.java` (`match` javadoc), `MatchInfo.java` (`players` javadoc)
- Test: `agent/common/src/test/kotlin/cloud/spawnery/agent/FullBypassTest.kt`, `CloudConnectorTest.kt`

**Interfaces:**
- Consumes: Task 1's `ConnectRequest.Builder.setBeyondSeats`.
- Produces:
  ```kotlin
  class FullBypass(private val mirror: NetworkMirror, private val holds: (UUID, String) -> Boolean) {
      fun appliesTo(player: UUID, matchId: String): Boolean
      companion object { fun permission(group: String): String }   // "spawnery.join.full.$group"
  }
  ```
  `CloudConnector(requests, sendRequest, bypass: (UUID, String) -> Boolean = { _, _ -> false })`, called only for `Target.Match` with the match id. `holds(player, node)` is false for a player not connected to this agent.

- [ ] **Step 1: Failing tests.** `FullBypassTest.kt`:
  - `the permission names the group`: `FullBypass.permission("duels") == "spawnery.join.full.duels"`.
  - `it asks for the group of the match's server`: mirror with match m on server s of group g; `holds` records its argument; `appliesTo(p, m)` asks `spawnery.join.full.g` and returns its answer.
  - `an unknown match or server applies no bypass` (no `holds` call).
  `CloudConnectorTest.kt`:
  - `a match connect carries beyond seats when the bypass applies` (`bypass` returns true → sent `ConnectRequest.beyondSeats == true`; false → false).
  - `a game, server or group connect never asks the bypass` (`bypass` not called, field false).
  - `a typed join carries it too` (`join(...)` path).
  The Paper check is a small top-level function so it can be tested: `fun explicitlyGranted(isSet: Boolean, has: Boolean): Boolean` in `LoginGate.kt` or beside the Paper wiring, with a test `an op without an explicit grant gets no bypass` (`isSet = false, has = true` → false) in `LoginGateTest.kt`.
- [ ] **Step 2:** Run `nix develop -c make agent`. Expected: the new tests FAIL.
- [ ] **Step 3: Implement.** `FullBypass.appliesTo`: `mirror.match(matchId)?.server()` → the `ServerInfo` of that name → its group → `holds(player, permission(group))`; false at any missing step. `askConnect` sets `setBeyondSeats(bypass(player, to.id()))` in the `Target.Match` branch only. `LoginGate.permission` returns `FullBypass.permission(group)`. Paper wiring: `holds = { id, node -> Bukkit.getPlayer(id)?.let { explicitlyGranted(it.isPermissionSet(node), it.hasPermission(node)) } ?: false }`. Velocity wiring: `holds = { id, node -> server.getPlayer(id).map { it.getPermissionValue(node) == Tristate.TRUE }.orElse(false) }`. Javadoc: `Target.match` names the exception and where the permission is read (the server or proxy that sends the connect, explicitly set); `MatchInfo.players` says such players are not listed and `Match#players()` names them.
- [ ] **Step 4:** Run `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agent): a connect into a match says when the player may pass a full one`.

### Task 5: End to end, and the guides

**Files:**
- Modify: `test/e2e/matches_with_clients_test.go` (new test), and the stand-in under `hack/match-standin` if it needs to grant the node
- Modify: `docs/guides/matches.md`, `docs/guides/scaling-and-boosts.md`, `docs/plugin-api/what-a-plugin-can-do.md`

**Interfaces:**
- Consumes: everything above.

- [ ] **Step 1: E2E test** `TestMatchesFullMatchLetsInTheBypass`: fill a match of the matches group to its `maxPlayers` with clients; a further client on the lobby, given `spawnery.join.full.<matchesGroup>` as an explicitly set permission the way `hack/match-standin` gives `spawnery.cloud.match.join` (an attachment), types `/cloud match join <name>`; it lands in the match (as the existing join tests read it), and the match's `MatchState.players` still has `maxPlayers` entries. A client without the node typing the same is refused.
- [ ] **Step 2:** Run it through `make e2e-matches` (on a machine with a container runtime; see CLAUDE.md for rootless Podman). Expected: PASS. If the run cannot happen in this task, say so in the report with what was run instead; do not mark the step done.
- [ ] **Step 3: Guides.** `matches.md`, where seats are explained: a player with `spawnery.join.full.<group>` set explicitly where the connect is made enters a full match by `Target.match` (and `/cloud match join`/`send`) and takes no seat, is not in `MatchInfo.players`, and appears in `Match#players()`; a host plugin that sizes teams from `info().players` does not see them. `scaling-and-boosts.md` and `what-a-plugin-can-do.md`, where the permission is explained: it applies to a match too, read where the request is made (the proxy, for a proxy plugin; the server, for a server plugin and only for a player on it), and must be set explicitly there, an op's implicit grant does not count. Record measurements, not assumptions, per the repository's docs convention.
- [ ] **Step 4:** `nix develop -c make test`. Expected: PASS, generated files unchanged.
- [ ] **Step 5: Commit** `test(e2e): a full match lets in a player with the full bypass` and `docs(guides): the full bypass reaches into matches` (two commits).
