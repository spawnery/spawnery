# Matches, Stage 3 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A group that hosts matches is sized by free match places as well as free slots, never removes a server for lack of demand while a match runs on it, and retires a match host by letting its matches finish while it stays Ready and registered.

**Architecture:** The match registry (`internal/match`) learns two more things per pod: how many start orders in a row it refused for heap, and how long it has had no match. A shared helper turns that, plus the reconnect gate, into match facts for one server; the ServerGroup controller copies them into `ServerView` and the Server controller into `phase.Inputs`. The pure cores decide: `decideSize` gains the free-places rule and the match-aware removal rules, `phase.Decide` keeps a retiring server with a live match in `Ready`. The agent server places around exhausted servers, keeps a retiring host's matches out of a connect by game, and ends a pod's matches by order when the Server controller asks.

**Tech Stack:** Go (controller-runtime, envtest), kind e2e. No proto, no Kotlin, no Java.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`, stage 3 of its section 9: section 5.6 in full, `spareMatches` from 5.1, the sizing half of 5.4 step 5, and the part of 5.3 that says a server whose pod is gone has no matches. This plan builds on `feat/matches-stage-2`, which is not released.

## What this stage leaves out

- `ServerGroupStatus.matches`, `freeMatchPlaces`, cloud events and metrics are stage 6. No status field is added: every rule here reads memory, and the tests read `SizeDecision` and `phase.Decision`. The `ScalingLimited` condition already says when `maxReplicas` holds a group back, the heap case included.
- The reason `retired` on a match that `maxStaleSeconds` ended reaches the operator log now and the cloud event in stage 6.
- What happens to the players of a match that has ended is stage 4.

Decisions the spec leaves open or where it and the code pull apart (my calls, Paul has not been asked):

- No wire change. Placement already passes over a server with `spec.retire`, so a server never needs to be told it is retiring. Cost if wrong: an agent-side guard later, which is a stage of its own.
- Three heap refusals: a per-pod count of `LOW_HEAP` answers to `StartMatch` since the last accepted one. An accepted order sets it to zero; other refusals and unanswered orders leave it as it is; a new pod starts at zero. Cost if wrong: an exhausted server is noticed one order sooner or later.
- An exhausted server is still placed on, but last, so that one accepted order can bring it back and three exhausted fullest servers cannot use up the three tries of a start.
- A retiring match host that stays `Ready` counts as leaving the group's size, as a `Retiring` server does today, so its replacement is ordered at once and its places count for nothing. Only match hosts read `spec.retire` this way; an ordinary server's brief `Ready`-with-`retire` window is untouched.
- Removal for lack of demand needs both: no player for the stabilization window (as today) and no match for the window, measured by the registry's idle time. Without the first half, a player left on a match host after its match ended would be removed with the server.
- A match host that has not reported to this operator process counts as holding matches for every removal and retirement rule until it reports or `phase.ReconnectGrace` has passed, and is credited its free places for growth, the way a server with no count yet is credited its slots. Otherwise every operator restart would grow every match group.
- Free places do not ask whether the server's report lists a game. Every server of a group runs the same plugins, so growing cannot cure a missing host.
- "A ceiling or a pin": today only a pin retires occupied servers; a lowered `maxReplicas` waits for empty ones. Match hosts follow the code, with "empty" read as "no match". Cost if wrong: a lowered `maxReplicas` waits up to the longest `maxSeconds`.
- The pod's `occupied` label, and with it the PodDisruptionBudget, counts a live match as occupancy, so the eviction API cannot take a match host the scaler would keep.
- `status.retiringSince` is stamped when a match host starts waiting for its matches, not when it enters `Retiring`, so `maxStaleSeconds` runs from the retirement taking effect.
- A `Retiring` server that turns out to hold a live match (one ordered in the instant it was retired, or a host retired by an operator older than this) goes back to `Ready` and is registered again.
- When `maxStaleSeconds` runs out, the operator sends `EndMatch` for every match the registry holds on the pod, ordered ones included, then drains as today. The drain does not wait for the ends: the matches end with the pod either way.
- The group sees a shortage at its next pass (`ResyncInterval`, 5 s). No new trigger from the agent server to the controllers.

## Global Constraints

- Pure cores, thin controllers. The free-places rule and the removal rules live in `internal/controller/scaling.go` and `candidates.go` as functions of `ScalingInputs` and `ServerView`; the retire rule lives in `phase.Decide` as the input `HoldsMatches`. Controllers only gather inputs, from the registries in memory; the CR status is for observers.
- A group without `spec.matches` decides exactly as before: `PerServer` is 0 so the second rule does not run, every view has `MatchHost` false, every server's `HoldsMatches` is false. Task 5 and Task 7 each carry a test that an ordinary group's decisions do not change.
- After an operator restart the registry is empty until servers report. No sizing or retiring decision treats "not yet reported" as "no match" (the rule above).
- `spareMatches`: default 1, minimum 0, maximum 1024. A heap-exhausted server is one with `match.HeapRefusalLimit = 3` refusals in a row.
- Free places of a server are `perServer` less its live matches, ordered ones included, never below 0.
- No wire change: `internal/agentpb/testdata/agent.wire.golden` must not move. `internal/podspec/hash_golden_test.go` must not move, and changing `perServer` or `spareMatches` must not roll a group.
- Generated files are committed: `make manifests generate` after any API change.
- Nothing in this repository names a network that uses it. Examples use the invented games `skyduel` and `tower`.
- Commits: Conventional Commits with a scope, body wrapped at 72. No version bump and no release here.
- Every build and test command runs through `nix develop -c`. Envtest packages run with `-p 1`. Nix reads the git index.
- The repo has a `.codegraph/` index: use `codegraph explore "<symbols>"` (or the `codegraph_explore` MCP tool) before grep/Read.
- Code comments follow the repo's rule: none unless a reader could not derive it from the code.

## Review Focus

- **An operator restart in the middle of a retirement.** A `Ready` host with `spec.retire` and a running match must neither enter `Retiring` nor be removed while the empty registry says nothing. Task 7 tests `TestAnUnreportedMatchHostKeepsItsRetirementWaitingThroughTheGrace`, Task 4 `TestAnUnreportedMatchHostIsNeverNominated`.
- **A match started in the instant a server is asked to retire.** The reservation is in the registry before the order is sent, so it holds the server; a server already in `Retiring` comes back. Task 6 tests `TestARetiringServerWithAMatchReturnsToReady`, Task 7 `TestAMatchOrderedBeforeTheRetirementHoldsIt`.
- **`maxStaleSeconds` running out while a match is `starting`.** Task 3 tests `TestEndMatchesOnIncludesAMatchStillStarting`; the end order follows the start order on the same stream.
- **A group at `maxReplicas` whose every server is heap-exhausted.** It must report `Limited`, create nothing beyond the ceiling and remove nothing, and a start must still reach a fourth server that is not exhausted. Task 5 tests `TestAGroupAtMaxReplicasWithEveryServerExhaustedIsLimitedAndKeepsItsServers`, Task 3 `TestThreeExhaustedServersDoNotHideAFourth`.
- **`perServer` or `spareMatches` changed on a live group.** No roll (Task 1, `TestTheMatchSizingFieldsDoNotMoveThePodHash`), and a server carrying more matches than the new `perServer` counts no places rather than negative ones (Task 5, `TestMoreMatchesThanPerServerCountNoPlaces`).

---

### Task 1: `spareMatches`

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (`MatchesSpec`)
- Generated: `zz_generated.deepcopy.go`, `config/crd/bases/`, `charts/spawnery/templates/crds.yaml`, `docs/reference/crds.md`
- Test: `api/v1alpha1/servergroup_envtest_test.go`, `internal/podspec/hash_golden_test.go` (a new test beside the goldens, the goldens unchanged)

**Interfaces:**
- Produces: `MatchesSpec.SpareMatches *int32 \`json:"spareMatches,omitempty"\`` (default 1, minimum 0, maximum 1024); `func (m *MatchesSpec) SpareMatchPlaces() int32` (1 for nil).

- [ ] **Step 1: Write the failing tests:** envtests `TestSpareMatchesDefaultsToOne` and `TestSpareMatchesIsBounded` (-1 and 1025 refused, the field path in the message); `TestTheMatchSizingFieldsDoNotMoveThePodHash`: a group with `matches`, `DesiredServerHash` before and after `perServer` 2 to 3 and `spareMatches` 1 to 4, equal.
- [ ] **Step 2: Run** `nix develop -c go test ./api/v1alpha1/ ./internal/podspec/ -run 'SpareMatches|MatchSizing' -count=1 -p 1`. Expected: FAIL (does not compile).
- [ ] **Step 3: Implement.** The field doc says: free match places the group keeps on servers that could take a match now; a server whose last three orders were refused for heap has none; 0 keeps none, and the group then grows by its slots and `minReplicas` only.
- [ ] **Step 4: Regenerate** `nix develop -c make manifests generate`, rerun Step 2 and `nix develop -c go test ./internal/podspec/ -run Golden -count=1`. Expected: PASS, goldens unchanged.
- [ ] **Step 5: Commit** `feat(api): spareMatches on a match group`.

### Task 2: Heap refusals and idle time in the registry

**Files:**
- Modify: `internal/match/registry.go`
- Test: `internal/match/registry_test.go`

**Interfaces:**
- Produces:
  - `const HeapRefusalLimit = 3`.
  - `func (r *Registry) RefusedForHeap(podUID string)` adds one to the pod's count; `Confirm(id)` sets the count of the match's pod to zero; `func (r *Registry) HeapExhausted(podUID string) bool` is count >= `HeapRefusalLimit`.
  - `func (r *Registry) IdleFor(podUID string) (time.Duration, bool)`: how long the pod has had no match, ordered ones included, counted from its first report to this registry or from the moment its last match left (by report, `Release`, `Revoke`); false while it has one and before its first report.
  - `Forget(podUID)` drops the count and the idle time.

- [ ] **Step 1: Write failing tests:** `TestThreeHeapRefusalsExhaustAServer`, `TestTwoHeapRefusalsAreNotYetExhaustion`, `TestAnAcceptedOrderEndsTheExhaustion`, `TestAForgottenPodStartsWithNoRefusals`, `TestIdleForIsFalseBeforeTheFirstReport`, `TestIdleForCountsFromTheFirstReport`, `TestIdleForCountsFromTheLastMatchLeaving` (a report drops the match at t; at t+30s `IdleFor` is 30 s), `TestIdleForIsFalseWhileAnOrderedMatchIsPending` (a `Reserve` on a pod that reported nothing else), `TestAReleasedOrderRestartsTheIdleTime`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/match/ -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**, under the registry's one lock.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/match/ -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(match): count heap refusals and idle time per pod`.

### Task 3: Placement, connects and ending a pod's matches

**Files:**
- Modify: `internal/agentserver/matches.go` (`orderMatch`, `placeCandidate`, `placementOrder`, `answerStartMatch`), `internal/agentserver/seats.go` (`seatInGame`)
- Create: `internal/agentserver/retire.go` (`retiringServers`, `EndMatchesOn`)
- Test: `internal/agentserver/matches_test.go`, `internal/agentserver/seats_test.go`, `internal/agentserver/retire_test.go`

**Interfaces:**
- Consumes: Task 2.
- Produces:
  - `orderMatch` calls `Matches.RefusedForHeap(c.PodUID)` on a `MatchOutcome` refused with `LOW_HEAP`, and nothing else on any other refusal or on no answer.
  - `placeCandidate.HeapExhausted bool`, filled from `Matches.HeapExhausted`; `placementOrder` puts every exhausted candidate after every other one, and within each part keeps today's order.
  - `func (s *Server) retiringServers(ctx context.Context, namespace string) (map[string]bool, error)`: the Servers with `spec.retire`, read from the cache. `answerStartMatch` uses it in place of its own loop; `seatInGame` passes over a match whose server is in it. `seatInMatch` does not look at it: a retiring host's match stays joinable by id.
  - `func (s *Server) EndMatchesOn(namespace, podUID string) int`: sends `EndMatch{Id: 0, MatchId: m.ID}` for every match the registry holds on the pod in that namespace, ordered ones included, logs each with `reason=retired`, and returns how many it sent.

- [ ] **Step 1: Write failing tests** with the fake fan-out the stage 1 and 2 tests use: `TestALowHeapRefusalIsCounted`, `TestANoHostRefusalIsNotCounted`, `TestAnUnansweredOrderIsNotCounted`, `TestAnExhaustedServerIsAskedLast` (`placementOrder` over an exhausted server with 3 matches and a fresh one with 1: the fresh one first), `TestThreeExhaustedServersDoNotHideAFourth` (three exhausted servers with more matches each refuse `LOW_HEAP` if asked; the start lands on the fourth and the three are never sent an order), `TestAConnectByGamePassesOverARetiringServer` (the only open match is on a server with `spec.retire`: `UNAVAILABLE`, no `SeatPlayer` sent), `TestAConnectByIdStillReachesARetiringServer` (same server: `SeatPlayer` sent, answered `ordered`), `TestEndMatchesOnEndsEveryMatchOfThePod` (two matches on the pod, one on another: two orders, both to the pod), `TestEndMatchesOnIncludesAMatchStillStarting` (a `Reserve` not yet confirmed gets its order too).
- [ ] **Step 2: Run** `nix develop -c go test ./internal/agentserver/ -run 'Heap|Exhausted|Retiring|EndMatchesOn|Refusal|Unanswered' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the package whole with `-race -p 1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agentserver): place around exhausted servers, keep retiring hosts out of games`.

### Task 4: What a server view knows about its matches

**Files:**
- Create: `internal/controller/matchview.go`, `internal/controller/matchview_test.go`
- Modify: `internal/controller/candidates.go` (`ServerView`, `knownEmpty`, `mayHavePlayers`, `leaving`, `isOccupied`, `Occupied`), `internal/controller/servergroup_controller.go` (`ServerGroupReconciler.Matches`, `collectViews`), `internal/controller/server_controller.go` (`ServerReconciler.Matches`, `syncOccupiedLabel`), `internal/controller/setup.go` (both reconcilers get `opts.Matches`)
- Test: `internal/controller/candidates_test.go`, `internal/controller/servergroup_controller_test.go`, `internal/controller/server_controller_test.go`

**Interfaces:**
- Consumes: Task 2.
- Produces:
  - `type matchFacts struct { Live int32; Unknown bool; IdleFor time.Duration; HeapExhausted bool }` and `func (f matchFacts) holds() bool` (`Live > 0 || Unknown`).
  - `func readMatches(matches *match.Registry, agents *agent.Registry, group *spawneryv1alpha1.ServerGroup, podUID string, wasRegistered, gone bool) matchFacts`: zero when the group does not host matches, the registry is nil, `podUID` is empty, or `gone` (the pod is gone or terminal: spec 5.3, before the orphan sweep forgets it). `Live` is `OnPod`. `Unknown` is `wasRegistered && !Reported(podUID) && agents.ServingFor() < phase.ReconnectGrace`. `IdleFor` is zero while `holds()`.
  - `ServerView` gains `MatchHost bool`, `Matches int32`, `MatchesUnknown bool`, `MatchlessFor time.Duration`, `HeapExhausted bool`, and `func (v ServerView) holdsMatches() bool` (`MatchHost && (Matches > 0 || MatchesUnknown)`).
  - `knownEmpty()` for a match host is `!holdsMatches() && !Stale`; `mayHavePlayers()` is also true when `holdsMatches()`; `leaving()` is also true for `MatchHost && Retire`.
  - `isOccupied(players int32, stale, wasRegistered, sessionsGone, holdsMatches bool) bool`; `ServerView.Occupied` and `syncOccupiedLabel` both pass the same fact.
  - `collectViews` fills the five fields through `readMatches`, with `gone` equal to `SessionsGone`.

- [ ] **Step 1: Write failing tests:** in `matchview_test.go`: `TestReadMatchesIsZeroForAGroupWithoutMatches` (a registry holding a match on the pod regardless), `TestReadMatchesCountsAnUnreportedHostDuringTheGrace` and `TestReadMatchesForgetsTheGraceAfterFortyFiveSeconds`, `TestANeverRegisteredServerIsNotUnknown`, `TestAGoneMatchHostHoldsNoMatches`. In `candidates_test.go`: `TestAServerWithAMatchIsNeverNominatedForDeletion`, `TestAnUnreportedMatchHostIsNeverNominated`, `TestARetiringMatchHostDoesNotCountTowardSize` (`Ready`, `Retire`, `MatchHost`), `TestAReadyServerWithRetireStillCountsInAnOrdinaryGroup`, `TestAMatchHostWithAMatchAndNobodyOnIsOccupied`, `TestAMatchHostWithoutAMatchIsKnownEmptyWithPlayersOn`. In `servergroup_controller_test.go`: `TestCollectViewsReadsTheMatchRegistry`. In `server_controller_test.go`: `TestTheOccupiedLabelFollowsALiveMatch`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/controller/ -run 'ReadMatches|Unknown|GoneMatchHost|Nominated|RetiringMatchHost|InAnOrdinaryGroup|Occupied|KnownEmpty|CollectViewsReads' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c go test ./internal/controller/ -count=1 -p 1`. Expected: PASS; every existing candidates and scaling test unchanged.
- [ ] **Step 5: Commit** `feat(controller): a server view knows its matches`.

### Task 5: Sizing by free match places

**Files:**
- Modify: `internal/controller/scaling.go` (`ScalingInputs`, `decideSize`, `shedSurplus`, `selectRetirement`), `internal/controller/candidates.go` (`freePlaces`), `internal/controller/servergroup_controller.go` (`size` fills the inputs)
- Test: `internal/controller/scaling_test.go`

**Interfaces:**
- Consumes: Tasks 1 and 4.
- Produces:
  - `ScalingInputs.PerServer int32` (0: the group hosts no matches and nothing below runs) and `ScalingInputs.SpareMatches int32`; `size` sets them from `group.Spec.Matches` when `group.HostsMatches()`.
  - `func (v ServerView) freePlaces(perServer int32) int32`: `perServer - Matches`, never below 0.
  - `func provisionalPlaces(v ServerView, perServer int32) int32`, the analogue of `provisionalCapacity`: 0 when the server does not count toward size, its door is closed, it is heap-exhausted, its sessions are gone, or it was dropped from the tables with a fresh count; `freePlaces` when `MatchesUnknown` or not yet `Ready`; 0 for a stale count; `freePlaces` otherwise.
  - `func readyPlaces(v ServerView, perServer int32) int32`, the analogue of `readyContribution`: `freePlaces` for a server `Ready`, registered, door open, fresh, not exhausted and not unknown; 0 otherwise.
  - `decideSize`: with `PerServer > 0`, places are the sum of `provisionalPlaces` plus `PendingCreates * PerServer`; below `SpareMatches` the rule wants `ceil(gap / PerServer)` servers. `wanted` is the larger of the two rules, then floor and ceiling as today; `SizeDecision.Wanted` carries it.
  - Demand removal also skips a server for which `holdsMatches()` or `MatchHost && MatchlessFor < Stabilization`, and one whose `readyPlaces` the group cannot spare (`sum(readyPlaces over the pool) - readyPlaces(v) < SpareMatches`).
  - `shedSurplus` sorts the occupied servers a pin retires by `Matches` first, then by players as today.
  - `selectRetirement` under `WhenEmpty` takes only `knownEmpty()` servers, which Task 4 made "no match" for a match host.

- [ ] **Step 1: Write failing tests** with `perServer: 2`, `spareMatches: 1`, `spareSlots: 0`, `maxPlayers: 120` unless the test says otherwise:
  - `TestSpareMatchesGrowsAGroupWhosePlacesAreTaken`: one `Ready` server with `Matches: 2` and no player. `Create == 1`, `Wanted == 1`.
  - `TestTheLargerOfTheTwoRulesWins`: the slot rule asks one server, the places rule two. `Create == 2`.
  - `TestAStartingServerCountsItsPlaces`: as the first, plus one `PendingCreates`. `Create == 0`.
  - `TestAnExhaustedServerHasNoFreePlace`: `Matches: 0`, `HeapExhausted: true`. `Create == 1`.
  - `TestAClosedDoorHasNoFreePlace`.
  - `TestAnUnreportedMatchHostIsCreditedItsPlaces`: `MatchesUnknown: true`, `Stale: true`. `Create == 0`.
  - `TestAGroupAtMaxReplicasWithEveryServerExhaustedIsLimitedAndKeepsItsServers`: three servers, `maxReplicas: 3`, all exhausted, one with no match. `Create == 0`, `Limited`, `Delete` and `Retire` empty.
  - `TestAMatchHostWithAMatchAndNoPlayerIsNotRemoved`: two servers above a floor of 1, the one with `Matches: 1` has no player and a long `EmptyFor`. It is not in `Delete`.
  - `TestAMatchHostIsRemovedOnlyAfterStabilizationWithoutAMatch`: `MatchlessFor` one second short of `Stabilization`: nothing; equal: `Delete` names it.
  - `TestRemovingAnIdleMatchHostMustLeaveSpareMatches`: removing the idle server would leave 0 places. `Delete` empty.
  - `TestAPinRetiresTheMatchHostWithFewestMatchesFirst`: pin 1, server A with `Matches: 2, Players: 0`, B with `Matches: 1, Players: 5`. `Retire == [B]`.
  - `TestALoweredMaxReplicasWaitsForAServerWithoutAMatch`: no pin, every server holds a match. `Surplus > 0`, `Delete` and `Retire` empty.
  - `TestWhenEmptyRetiresAStaleMatchHostOnlyWithoutAMatch`: a stale host with `Players: 4, Matches: 0` is retired, one with `Players: 0, Matches: 1` is not.
  - `TestMoreMatchesThanPerServerCountNoPlaces`: `Matches: 5` on `perServer: 2` gives 0, and a second server's 2 places still count.
  - `TestAGroupWithoutMatchesDecidesAsBefore`: for at least six existing `ScalingInputs` fixtures (growth, demand removal, ceiling, pin, rolling, `WhenEmpty`), the decision with every view given `Matches: 3, HeapExhausted: true, MatchlessFor: 0` and `MatchHost: false`, `PerServer: 0`, is `reflect.DeepEqual` to the decision without.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/controller/ -run 'SpareMatches|Places|Exhausted|MatchHost|Stabilization|FewestMatches|LoweredMaxReplicas|WhenEmptyRetiresAStaleMatch|PerServer|WithoutMatchesDecides|TwoRules' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c go test ./internal/controller/ -count=1 -p 1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(controller): size a match group by free match places`.

### Task 6: The retire rule in `phase`

**Files:**
- Modify: `internal/phase/phase.go`
- Test: `internal/phase/phase_test.go`

**Interfaces:**
- Produces:
  - `Inputs.HoldsMatches bool`: the server has a live match, an ordered one included, or hosts matches and has not reported them to this operator process while `ReconnectGrace` runs. False for every server of a group without `spec.matches`.
  - `Decision.EndMatches bool`: the operator orders the end of every match on the server before the drain.
  - `ReasonRetiringAfterMatches = "RetiringAfterMatches"`.
  - `Ready`, after the readiness check, with `RetirementRequested`: `HoldsMatches && MaxStaleReached` goes to `Draining` with `Deregister: Registered`, `StartDrain`, `EndMatches`, `ReasonMaxStaleElapsed`; `!HoldsMatches` goes to `Retiring` as today; otherwise the server stays `Ready` and falls through to the round-end and registration rules, and the closing decision carries `ReasonRetiringAfterMatches` with the message "retiring once its last match has ended".
  - `Retiring`: `!Occupied() && !HoldsMatches` is `Drained`; `MaxStaleReached` sets `EndMatches` when `HoldsMatches`; after the deletion, withdrawal and deadline rules, `HoldsMatches` with both ready signals goes to `Ready` with `Register` and `ReasonRetiringAfterMatches`. Everything else is unchanged; `Draining` does not wait for matches.

- [ ] **Step 1: Write failing tests:** `TestARetiringMatchHostWithAMatchStaysReadyAndRegistered` (`Next == Ready`, no `Deregister`, `Reason == ReasonRetiringAfterMatches`), `TestARetiringMatchHostRetiresOnceItsLastMatchEnded` (`Next == Retiring`, `Deregister`), `TestEndRoundStillDeregistersARetiringMatchHost`, `TestMaxStaleEndsTheMatchesOfAReadyRetiringHost` (`Draining`, `StartDrain`, `EndMatches`), `TestARetiringServerWithAMatchReturnsToReady`, `TestARetiringServerWithAMatchAndNobodyOnIsNotDeleted` (signals down: `Next == Retiring`, `DeletePod` false), `TestMaxStaleInRetiringEndsTheMatches`, `TestADeletionStillDrainsAMatchHost` (`EndMatches` false), `TestHoldsMatchesChangesNothingWithoutRetirement` (every phase, with and without, same decision).
- [ ] **Step 2: Run** `nix develop -c go test ./internal/phase/ -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c go test ./internal/phase/ -count=1`. Expected: PASS, every existing case unchanged.
- [ ] **Step 5: Commit** `feat(phase): a retiring match host stays until its last match ends`.

### Task 7: The Server controller retires by matches

**Files:**
- Modify: `internal/controller/server_controller.go` (`ServerReconciler.MatchEnder`, `collectInputs`, `applyDecision`), `internal/controller/setup.go` (`Options.MatchEnder`), `cmd/spawnery-operator/main.go` (passes the agent server)
- Test: `internal/controller/server_controller_test.go`

**Interfaces:**
- Consumes: Task 3 `EndMatchesOn`, Task 4 `readMatches` and `ServerReconciler.Matches`, Task 6.
- Produces:
  - `type MatchEnder interface { EndMatchesOn(namespace, podUID string) int }`; `Options.MatchEnder` and `ServerReconciler.MatchEnder`, nil-safe.
  - `collectInputs` sets `HoldsMatches` from `readMatches(...).holds()`, with `gone` true for a lost or terminal pod.
  - `applyDecision`, `case phase.Ready`: stamps `status.retiringSince` when it is nil and the reason is `ReasonRetiringAfterMatches`, keeps it then, and clears it otherwise as today.
  - `applyDecision`: `EndMatches` calls `MatchEnder.EndMatchesOn` before the drain and logs the count with `reason=retired`. No Kubernetes event: match events are stage 6.

- [ ] **Step 1: Write failing tests** with the rig the `TestMaxStale*` tests use: `TestARetiringMatchHostKeepsItsRegistrationWhileAMatchRuns` (no `Deregister` on the fake registrar, phase `Ready`, `retiringSince` set), `TestARetiringMatchHostGoesOnceItsMatchEnded` (a report without the match, then `Retiring`, then the pod deleted with nobody on), `TestMaxStaleRunsFromTheRetirementOfAMatchHost` (`maxStaleSeconds: 60`; at 59 s still `Ready`; at 60 s `Draining`, the fake ender called once with the pod's uid, before the fake registrar's `Drain`), `TestAnUnreportedMatchHostKeepsItsRetirementWaitingThroughTheGrace` (`ServingFor` 10 s, no report: `Ready`; at 45 s: `Retiring`), `TestAMatchOrderedBeforeTheRetirementHoldsIt` (a `Reserve` on the pod, then `spec.retire`: `Ready`), `TestAnOrdinaryServerRetiresAsBefore` (a group without `matches`, a match forced into the registry for its pod: `Retiring` at once).
- [ ] **Step 2: Run** `nix develop -c go test ./internal/controller/ -run 'RetiringMatchHost|RetirementOfAMatchHost|UnreportedMatchHost|OrderedBeforeTheRetirement|OrdinaryServerRetires' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make test`. Expected: PASS, no generated diff, wire and hash goldens unchanged.
- [ ] **Step 5: Commit** `feat(controller): retire a match host by its matches`.

### Task 8: End to end, docs and known issues

**Files:**
- Modify: `test/e2e/matches_test.go`, `test/e2e/manifests/matches.yaml` only if the test needs a field the patch cannot set, `docs/reference/known-issues.md`, `docs/plugin-api/what-a-plugin-can-do.md`, `api/v1alpha1/servergroup_types.go` (field docs of `ScaleDownStabilizationSeconds`, `UpdateSpec.Strategy`, `UpdateSpec.MaxStaleSeconds`, `MatchesSpec`), and what `make manifests` regenerates from them

**Interfaces:**
- Consumes: everything above; the helpers in `test/e2e/matches_test.go` (`startMatch`, `endMatch`, `endEveryMatch`, `networkPicture`, `askToConnect`, `readyServersOf`) and the held join stage 2 uses.

- [ ] **Step 1: Write `TestMatchesSizeAndRetire`**, last in the file. It ends every match and patches `duels` to `minReplicas: 1, maxReplicas: 3, spareSlots: 0, scaleDownStabilizationSeconds: 20` and `spareMatches: 1`; `t.Cleanup` applies the manifest again. Then:
  1. The group comes down to one `Ready` server A.
  2. Two starts land on A. Within `serverReplacedWithin` a second server B is `Ready`.
  3. One match on A ends. Within two minutes B is gone; A, with one match and nobody on it, is still `Ready` and its match still `OPEN` in the picture.
  4. `spec.retire` is set on A. For thirty seconds A stays `Ready` and `registered` in the picture, and its match stays listed. A held join's `connect` to game `skyduel` is `UNAVAILABLE`; the same player's `connect` to A's match by id is `ordered`. A replacement server comes up, and a start lands there, not on A.
  5. The held client disconnects and A's match is ended. Within a minute A's Server is gone.
- [ ] **Step 2: Docs.** `known-issues.md`: delete "A match host is sized, retired and rolled by its players alone" and "A match host that is retiring or being replaced takes no new player", and every link to either (`grep -rn 'retiring-or-being-replaced\|sized-retired-and-rolled' docs`). `what-a-plugin-can-do.md`: `retire(server)` on a match host keeps it in the table until its last match has ended or `maxStaleSeconds` ends them; a retiring host's open matches are not offered by game and stay joinable by id; delete the sentence that a retiring match host answers `UNAVAILABLE`. Field docs: stabilization also means no match for a match group; `WhenEmpty` reads "empty" as "no match"; `maxStaleSeconds` also ends a match host's remaining matches. Run `nix develop -c make manifests`.
- [ ] **Step 3: Run** `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`, `nix develop -c hack/docs-length.sh`. Expected: PASS. The e2e needs a container runtime and cannot run where this plan is executed. The report gives the command for a machine that has one, `nix develop -c make e2e-matches`, and the check that the test can fail: in a throwaway worktree (`git worktree add --detach`), let `holdsMatches` return false, record step 3 removing A, and remove the worktree. Do not claim a pass that was not run.
- [ ] **Step 4: Commit** `test(e2e): a match host is sized and retired by its matches`.

### After this plan

Stage 4 is planned against the code as it stands after this one. No release is cut between the stages unless Paul says so.
