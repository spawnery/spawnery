# Matches, Stage 1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A plugin can register as the host of a game, any plugin can start and end a match of it, the operator places the match on a server of the game's group, and every agent sees the network's matches in its picture.

**Architecture:** A group opts in with `spec.matches`. Servers report the games they host and the matches they run in a whole-picture `MatchReport`; the operator keeps them in a new in-memory registry (`internal/match`) and copies them into `NetworkState`. `startMatch` is a cloud request the operator answers off the session loop: it picks up to three servers, sends each a `StartMatch` order and waits for a `MatchOutcome`, the pattern `ExecuteCommand` uses. On the Paper agent a Bukkit-free `MatchHosts` holds the registered hosts and the live matches.

**Tech Stack:** Go (controller-runtime, envtest), protobuf (`make proto`), Java (`agent/api`), Kotlin (`agent/common`, `agent/paper`, JUnit), kind e2e.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`, stage 1 of its section 9. Stages 2 to 6 get their own plans when they are scheduled.

## What this stage leaves out

These belong to later stages and no task here builds them: seats, `Target.match` / `Target.game` and the login door (2); sizing, retiring and rolling by matches (3); worlds, visibility and messages (4); the in-process switch (5); `/cloud match`, cloud events, status fields, metrics and the guide (6).

Three decisions about the cut that the spec leaves open (my calls, Paul has not been asked):

- `spareMatches`, `rejoinSeconds` and `switchSkipPlugins` are **not** added to the CRD here. Each arrives with the stage that honours it (3, 2, 5), so that no release accepts a field it ignores. Cost if wrong: three later CRD edits instead of one now.
- The API gets `MatchHost.onStart` / `onEnd` and `Match.info` / `open` / `running` / `end` only. `onJoin`, `onLeave`, `players`, `worldName`, `worldNames`, `matchOf` and `matchOfWorld` come with stages 2 and 4. Handing out a world name before the agent deletes such worlds would break the spec's first failure criterion.
- `hostGame` learns the group's games from a new pod variable, `SPAWNERY_GAMES`, because a plugin calls it in `onEnable`, before the first `NetworkState` has arrived. Changing `spec.matches.games` therefore rolls the group, which the spec's section 7 already allows for.

## Global Constraints

- `spec.matches` is allowed for type `Ephemeral` only, and not together with `spec.playableSlots` or `spec.enforcePlayableSlots: true`.
- A game name is a DNS label of at most 40 characters. A match name is `<game>-<number>`; the number is the lowest one no live match of that game holds in the namespace. A match id is a UUID the operator mints, new for every order.
- Match states on the wire and in the API: `starting`, `open`, `running`, `ended`. An ended match is never in a picture.
- A start tries at most three servers and waits `MatchOrderWait = 2500 * time.Millisecond` on each, so the whole request stays inside `ExecuteWait`'s eight seconds and the agent's ten.
- The server ends a match that is still `starting` 60 seconds after the order, and any match `max_seconds` after the order (0: never).
- Match attributes obey the announcement bounds (`AnnounceMaxAttributes`, `AnnounceMaxKeyLength`, `AnnounceMaxValueLength`); a start beyond them is `REFUSED`.
- Wire: additions only, with the field numbers Task 2 names. An agent older than this never sends a `MatchReport` and so is never a candidate.
- A group without `spec.matches` renders the same pod as before: `internal/podspec/hash_golden_test.go` must not move, and its `GroupState.games` is empty.
- No RBAC marker is added. The operator writes no new kind of object.
- Nothing in this repository names a network that uses it. Examples use the invented games `skyduel` and `tower`.
- Commits: Conventional Commits with a scope, body wrapped at 72. No version bump here; the release is a separate step on Paul's instruction.
- Every build and test command runs through `nix develop -c`. Envtest packages run with `-p 1` on `dev` and `devpod`. `git add` new files before `make agent`: Nix reads the index.
- The repo has a `.codegraph/` index: use `codegraph explore "<symbols>"` (or the `codegraph_explore` MCP tool) before grep/Read.
- Code comments follow the repo's rule: none unless a reader could not derive it from the code.

## Review Focus

- **A server that answers after the operator stopped waiting.** The operator has moved on to the next candidate; the late server must not keep a match nobody asked for. Task 3 tests that a revoked id is handed back by `Report`, Task 5 that the operator then orders its end.
- **The asking server is the one chosen to host.** Its `MatchOutcome` arrives on the stream whose request is waiting. Task 5's envtest starts a match from the hosting pod's own session and expects the answer within a second.
- **An operator restart while matches run.** Task 5 tests that a start is `UNAVAILABLE` until every Ready server of the group has reported or `phase.ReconnectGrace` has passed, and Task 3 that a number already reported is not minted again.
- **A host callback that throws.** Task 10 tests that a throwing `onStart` ends that match and that the next order is still accepted.
- **A server reporting what is not its own.** A match id another pod holds, or a game its group does not own, is dropped from the report (Task 3, Task 4); a malformed report is discarded whole and the stream stays up.

---

### Task 1: `spec.matches` on ServerGroup

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (types, field on `ServerGroupSpec` next to `Routing`, three CEL rules on `ServerGroupSpec`)
- Generated: `zz_generated.deepcopy.go`, `config/crd/bases/`, `charts/spawnery/templates/crds.yaml`, `docs/reference/crds.md`
- Test: `api/v1alpha1/servergroup_envtest_test.go`

**Interfaces:**
- Produces:
  - `type MatchesSpec struct { PerServer int32 \`json:"perServer"\`; MinFreeHeap *resource.Quantity \`json:"minFreeHeap,omitempty"\`; Games []GameSpec \`json:"games"\` }`. `PerServer`: minimum 1, maximum 256. `Games`: `listType=map`, `listMapKey=name`, `MinItems=1`, `MaxItems=32`.
  - `type GameSpec struct { Name string; MaxPlayers int32; MaxMatches *int32; MaxSeconds *int32 }`. `Name`: pattern `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, `MaxLength=40`. `MaxPlayers`: required, minimum 1. `MaxMatches`: optional, minimum 1. `MaxSeconds`: default 3600, minimum 0.
  - `ServerGroupSpec.Matches *MatchesSpec \`json:"matches,omitempty"\``.
  - `func (g *ServerGroup) HostsMatches() bool` (type Ephemeral and `Matches != nil`), `func (g *GameSpec) LifetimeSeconds() int32` (3600 for nil).
  - CEL rules, with these messages: `spec.matches is only allowed for type Ephemeral`; `spec.playableSlots and spec.enforcePlayableSlots are not allowed with spec.matches: a match's seats are its game's maxPlayers`; `a game's maxPlayers must not exceed spec.maxPlayers`.

- [ ] **Step 1: Write the failing envtests** in the style of the CEL tests already there: `TestMatchesAreAcceptedOnAnEphemeralGroup` (the spec's example minus the three deferred fields; reads back `maxSeconds` 3600); `TestMatchesAreRefusedOutsideEphemeral` (Persistent and OnDemand); `TestMatchesRefusePlayableSlots`; `TestAGameNameMustBeAShortDNSLabel` (`Sky_Duel` and a 41-character name refused); `TestTwoGamesOfOneNameAreRefused`; `TestAGameCannotSeatMoreThanItsServer`.
- [ ] **Step 2: Run** `nix develop -c go test ./api/v1alpha1/ -run 'Matches|Game' -count=1`. Expected: FAIL (field unknown).
- [ ] **Step 3: Implement** the types, markers and helpers. Field docs say what each field does in one or two sentences, and that game servers need the image release that ships matches.
- [ ] **Step 4: Regenerate** `nix develop -c make manifests generate`.
- [ ] **Step 5: Run** Step 2 and `nix develop -c go test ./internal/podspec/ -run Digest -count=1`. Expected: PASS, goldens unchanged.
- [ ] **Step 6: Commit** `feat(api): spec.matches on ServerGroup` with the generated files.

### Task 2: Wire

**Files:**
- Modify: `proto/spawnery/agent/v1alpha1/agent.proto`
- Generated: `internal/agentpb/`, `agent/common/src/proto/java/`, `internal/agentpb/testdata/agent.wire.golden`

**Interfaces:**
- Produces, with these numbers:
  - `message MatchState { enum State { STATE_UNSPECIFIED = 0; STARTING = 1; OPEN = 2; RUNNING = 3; ENDED = 4; } string id = 1; string name = 2; string game = 3; int32 number = 4; string server = 5; State state = 6; repeated string players = 7; int32 max_players = 8; map<string, string> attributes = 9; }`
  - `message GameState { string name = 1; int32 max_players = 2; int32 max_matches = 3; }` (0: no ceiling)
  - `message ReportedMatch { string id = 1; string game = 2; int32 number = 3; MatchState.State state = 4; map<string, string> attributes = 5; int32 max_players = 6; }`
  - `message MatchReport { repeated string games = 1; repeated ReportedMatch matches = 2; }`
  - `message StartMatch { uint64 id = 1; ReportedMatch match = 2; int32 max_seconds = 3; int64 min_free_heap_bytes = 4; }`
  - `message EndMatch { uint64 id = 1; string match_id = 2; }`
  - `message MatchOutcome { enum Refusal { REFUSAL_UNSPECIFIED = 0; NO_HOST = 1; LOW_HEAP = 2; SHUTTING_DOWN = 3; UNKNOWN_MATCH = 4; } uint64 id = 1; bool ok = 2; Refusal refusal = 3; string message = 4; }`
  - `message StartMatchRequest { string game = 1; map<string, string> attributes = 2; }`, `message StartMatchResult { MatchState match = 1; }`, `message EndMatchRequest { string match_id = 1; }`, `message EndMatchResult {}`
  - `CloudRequest`: `start_match = 18`, `end_match = 19`. `CloudResponse`: `start_match = 19`, `end_match = 20`.
  - `ServerMessage`: `match_report = 7`, `match_outcome = 8`. `OperatorToServer`: `start_match = 7`, `end_match = 8`.
  - `NetworkState`: `repeated MatchState matches = 6` (sorted by name, then id). `GroupState`: `repeated GameState games = 17`.
- Comments say: a report carries the whole picture and a match absent from it has ended; `players` stays empty until seats exist; an agent that predates the orders ignores them and the operator reads that as no answer.

- [ ] **Step 1: Edit the proto**, then `nix develop -c make proto`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/agentpb/ -count=1`. Expected: FAIL in `TestTheWireFormatMatchesTheGolden`.
- [ ] **Step 3: Update the golden** with `nix develop -c go test ./internal/agentpb -run TestTheWireFormatMatchesTheGolden -update`, rerun Step 2. Expected: PASS.
- [ ] **Step 4: Commit** `feat(agentpb): matches on the agent channel`.

### Task 3: The match registry

**Files:**
- Create: `internal/match/owners.go`, `internal/match/registry.go`, and their `_test.go` files

**Interfaces:**
- Consumes: Task 1 types.
- Produces (package `match`, no client, no gRPC):
  - `func Owners(groups []spawneryv1alpha1.ServerGroup) map[string]string`: game name to the name of the group that owns it. Only groups with `HostsMatches()`. Two groups listing one game: the one with the earlier `CreationTimestamp` owns it, ties go to the lower name.
  - `func Conflicts(groups []spawneryv1alpha1.ServerGroup, group string) []string`: the games `group` lists and does not own, sorted.
  - `type State string` with `Starting`, `Open`, `Running`.
  - `type Match struct { ID, Game string; Number int32; Namespace, Server, PodUID string; State State; Attributes map[string]string; MaxPlayers int32 }` and `func (m Match) Name() string`.
  - `type Report struct { Games []string; Matches []Match }`.
  - `func New(clock func() time.Time) *Registry`
  - `func (r *Registry) Reserve(namespace, podUID, server, game string, attributes map[string]string, maxPlayers int32) Match`: mints a UUID and the lowest free number, stores the match as `Starting` and pending.
  - `func (r *Registry) Confirm(id string)`, `func (r *Registry) Release(id string)`, `func (r *Registry) Revoke(id string)` (release, and remember the id for `RevokedFor = 5 * time.Minute`).
  - `func (r *Registry) Report(namespace, podUID, server string, rep Report) (revoked []string)`: replaces the pod's matches and hosted games with the report. A pending match of that pod absent from the report is kept. An entry whose id another pod holds is dropped. Returns the reported ids that are revoked, and does not store those.
  - `func (r *Registry) Forget(podUID string)`, `func (r *Registry) Reported(podUID string) bool`, `func (r *Registry) Hosts(podUID, game string) bool`, `func (r *Registry) OnPod(podUID string) int`, `func (r *Registry) Live(namespace, game string) int`, `func (r *Registry) Find(namespace, id string) (Match, bool)`, `func (r *Registry) Matches(namespace string) []Match` (sorted by name, then id).

- [ ] **Step 1: Write failing tests** `TestTheOlderGroupOwnsAGameTwoGroupsList`, `TestAGroupThatDoesNotHostMatchesOwnsNothing`, `TestConflictsNameTheGamesAGroupLost`.
- [ ] **Step 2: Write failing registry tests:** `TestTheLowestFreeNumberIsMinted` (1, 2, release 1, next is 1); `TestANumberAServerReportedIsNotMintedAgain`; `TestAReportReplacesThePodsMatches`; `TestAPendingMatchSurvivesAReportThatPredatesIt` and is gone after `Confirm` plus a report without it; `TestAnIdAnotherPodHoldsIsDropped`; `TestARevokedIdIsHandedBackAndNotStored` (and stored again after `RevokedFor`); `TestForgettingAPodDropsItsMatchesAndItsReport`; `TestMatchesAreSortedByNameThenId`.
- [ ] **Step 3: Run** `nix develop -c go test ./internal/match/ -count=1`. Expected: FAIL (package missing).
- [ ] **Step 4: Implement** both files. One mutex; maps keyed by pod UID and by match id.
- [ ] **Step 5: Run** Step 3. Expected: PASS.
- [ ] **Step 6: Commit** `feat(match): the match registry and who owns a game`.

### Task 4: Reports reach the registry and the picture

**Files:**
- Modify: `internal/agentserver/server.go` (`Options.Matches *match.Registry`, the `handle` branch), `internal/netstate/netstate.go` (`Source.Matches`, `Build`), `internal/controller/orphan.go` (`OrphanReconciler.Matches`, forget beside `Agents.Forget`), `internal/controller/setup.go`, `cmd/spawnery-operator/main.go` (one registry for all three)
- Create: `internal/agentserver/matchreport.go`, `internal/agentserver/matchreport_test.go`
- Test: `internal/netstate/netstate_test.go`, `internal/controller/` orphan test file

**Interfaces:**
- Consumes: Task 2 messages, Task 3 `Registry`, `Owners`.
- Produces:
  - `func matchReportFrom(rep *agentpb.MatchReport, group *spawneryv1alpha1.ServerGroup, owned map[string]string) (match.Report, error)`. Error (report discarded whole, `RejectedReports` counted, stream kept): more matches than `perServer`, more than 32 games, an id that is not a UUID, a number below 1, a state outside starting/open/running, `max_players` below 1, attributes beyond the announcement bounds, an id twice. Dropped one by one: a game or match whose game `owned` does not give to this group. A group without `matches` yields an empty report.
  - In `handle`: `ServerMessage_MatchReport` reads the pod's group and the namespace's groups from `s.opts.State.Reader`, stores the report under `id.PodUID` and `id.PodName`, and sends `EndMatch` (id 0, no waiter) for every revoked id `Report` returns.
  - `netstate.Source.Matches *match.Registry`, nil-safe. `Build` sets `GroupState.Games` for a group with `HostsMatches()` to the games it owns, in spec order, and `NetworkState.Matches` to the registry's matches whose server is in `state.Servers` with `Incarnation == PodUID`. `Players` stays empty.
  - The orphan sweep calls `Matches.Forget(key)` wherever it calls `Agents.Forget(key)`.

- [ ] **Step 1: Write failing tests** in `matchreport_test.go`: one per discard reason as a table, `TestAForeignGameIsDroppedFromAReport`, `TestAGroupWithoutMatchesReportsNothing`.
- [ ] **Step 2: Write failing netstate tests:** `TestAGroupsOwnedGamesReachItsState` (the younger of two groups listing `skyduel` shows none), `TestMatchesReachBothAudiences`, `TestAMatchOfAReplacedPodIsLeftOut` (registry holds pod UID `a`, the Server carries `b`), `TestAStateWithoutMatchGroupsHasNoGames`.
- [ ] **Step 3: Write the failing orphan test** `TestAGonePodsMatchesAreForgotten` beside the existing test for `Agents.Forget`.
- [ ] **Step 4: Run** `nix develop -c go test ./internal/agentserver/ ./internal/netstate/ ./internal/controller/ -run 'Match|Game|Forgotten' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 5: Implement**, and wire one `match.New(time.Now)` in `main.go` into `netstate.Source`, `agentserver.Options` and the orphan reconciler.
- [ ] **Step 6: Run** Step 4, then the three packages whole with `-p 1`. Expected: PASS.
- [ ] **Step 7: Commit** `feat(agentserver): servers report their matches into the network picture`.

### Task 5: `startMatch` and `endMatch` in the operator

**Files:**
- Create: `internal/agentserver/matches.go` (verbs, placement order, the order waiter), `internal/agentserver/matches_test.go`, `internal/agentserver/matches_envtest_test.go`
- Modify: `internal/agentserver/requests.go` (`routeCloudRequest`), `internal/agentserver/worldhistory.go` (`answersOffTheLoop` also true for `start_match` and `end_match`), `internal/agentserver/server.go` (`ServerMessage_MatchOutcome` branch, `Options.MatchOrderWait`), `internal/agent/registry.go` (`ServingFor`)

**Interfaces:**
- Consumes: Tasks 2 to 4.
- Produces:
  - `func (r *agent.Registry) ServingFor() time.Duration`: time since `MarkServing`, zero before it.
  - `type placeCandidate struct { Name, PodUID string; Number int32; Matches int }` and `func placementOrder(cands []placeCandidate) []placeCandidate`: most matches first, then the lowest number with 0 after every numbered server, then name; at most three.
  - A waiter for match orders shaped like `executions` (`open(pod) (id, <-chan *agentpb.MatchOutcome, forget)`, `deliver(pod, outcome)`), keyed by pod UID and order id.
  - `func (s *Server) answerStartMatch(ctx, logger, id, reqID, req *agentpb.StartMatchRequest) *agentpb.CloudResponse`, in this order: `Options.Matches == nil` is `UNAVAILABLE`; no owner of the game is `NOT_FOUND`; attributes beyond the bounds are `REFUSED`; the registry is incomplete (a Ready server of the group with `!Reported(podUID)` while `ServingFor() < phase.ReconnectGrace`) is `UNAVAILABLE`; `Live(namespace, game) >= maxMatches` is `REFUSED`. Candidates are the group's servers from `State.Build(ctx, namespace, netstate.ForProxies)` with phase Ready, `registered`, not `stale`, not `joins_closed`, a non-empty incarnation, `Hosts(incarnation, game)` and `OnPod(incarnation) < perServer`, minus those whose `Server.Spec.Retire` is set. For each of `placementOrder`: `Reserve`, send `StartMatch` (the game's `maxPlayers`, `LifetimeSeconds()`, `minFreeHeap` in bytes or 0), wait `MatchOrderWait`. Accepted: `Confirm`, answer with the `MatchState` in `STARTING`. Refused or not sent: `Release`, next. No answer in time: `Revoke`, send `EndMatch` for that id without waiting, next. Nobody left: `UNAVAILABLE`, saying no server of the group could take a match now.
  - `func (s *Server) answerEndMatch(...)`: `Find` fails is `NOT_FOUND`; otherwise send `EndMatch` to the match's pod and wait `MatchOrderWait`. `ok`, or a refusal `UNKNOWN_MATCH`, is success. No answer or not sent is `UNAVAILABLE`.
  - Both verbs answer from any pod of the namespace, proxy or server.

- [ ] **Step 1: Write failing unit tests** in `matches_test.go`: `TestPlacementFillsTheFullestServerFirst`, `TestPlacementBreaksTiesByNumberThenName`, `TestPlacementOffersAtMostThree`; with the fake fanout `execute_test.go` already uses: `TestAStartIsPlacedAndAnsweredAsStarting`, `TestARefusingServerHandsTheStartToTheNext`, `TestASilentServerIsRevokedAndToldToEndTheMatch`, `TestAStartBeyondMaxMatchesIsRefused`, `TestAStartForAnUnknownGameIsNotFound`, `TestAStartWaitsForTheFleetToReportAfterARestart` (unreported Ready server: `UNAVAILABLE`; after the clock passes `phase.ReconnectGrace`: placed), `TestARetiringOrClosedOrStaleServerIsNoCandidate`, `TestAFullServerIsNoCandidate`, `TestOneServerCannotAnswerAnothersOrder`, `TestEndingAMatchReachesItsServer`, `TestEndingAnUnknownMatchIsNotFound`.
- [ ] **Step 2: Write the failing envtest** `TestAServerCanStartAMatchItHostsItself`: one server session reports hosting `skyduel`, sends `StartMatchRequest` on that same stream, answers the `StartMatch` order it receives, and gets the `StartMatchResult` within one second.
- [ ] **Step 3: Run** `nix develop -c go test ./internal/agentserver/ ./internal/agent/ -run 'Match|Placement|Start|Ending|Serving' -count=1 -p 1`. Expected: FAIL.
- [ ] **Step 4: Implement.** The refusals follow the wording style of `answerStartServer`.
- [ ] **Step 5: Run** Step 3, then `nix develop -c go test ./internal/agentserver/ -count=1 -p 1`. Expected: PASS.
- [ ] **Step 6: Commit** `feat(agentserver): start and end a match by request`.

### Task 6: `SPAWNERY_GAMES` in the pod

**Files:**
- Modify: `internal/podspec/server.go` (a `matchEnv(group)` in the container's env chain)
- Test: `internal/podspec/env_test.go`

**Interfaces:**
- Produces: `const EnvGames = "SPAWNERY_GAMES"`; for a group with `HostsMatches()` the server container carries it with the game names in spec order, joined by commas. No variable otherwise.

- [ ] **Step 1: Write failing tests** `TestAMatchGroupTellsItsServersTheirGames` and `TestAGroupWithoutMatchesCarriesNoGamesVariable`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/podspec/ -count=1 -p 1`. Expected: the first FAILS; the digest goldens pass.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2. Expected: PASS, `git diff internal/podspec/testdata` empty.
- [ ] **Step 5: Commit** `feat(podspec): a match group's servers are told their games`. The body says that adding or removing a game rolls the group.

### Task 7: The `GameConflict` condition

**Files:**
- Modify: `api/v1alpha1/common_types.go` (`ConditionGameConflict = "GameConflict"`), `internal/controller/servergroup_controller.go` (status, and a watch in `SetupWithManager`)
- Create: `internal/controller/gameconflict.go`, `internal/controller/gameconflict_test.go`

**Interfaces:**
- Consumes: Task 3 `Conflicts`.
- Produces: `func gameConflict(group *spawneryv1alpha1.ServerGroup, siblings []spawneryv1alpha1.ServerGroup) *metav1.Condition`: nil without a conflict; otherwise status True, reason `GameListedTwice`, message `<games> belong to an older group of this network; this group hosts no match of them`. The reconcile sets or removes the condition in the status it already writes. A change to one group's `spec.matches` enqueues the namespace's other groups that set `matches` (`handler.EnqueueRequestsFromMapFunc`).

- [ ] **Step 1: Write failing tests** `TestTheYoungerGroupCarriesGameConflict`, `TestTheConditionGoesWhenTheOlderGroupDropsTheGame` (envtest, in the style of the group's other condition tests), and the pure `TestGameConflictNamesEveryLostGame`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/controller/ -run GameConflict -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2, then `nix develop -c make manifests` (the condition list in `docs/reference/crds.md` may move). Expected: PASS.
- [ ] **Step 5: Commit** `feat(controller): GameConflict on a group that lists another group's game`.

### Task 8: API types

**Files:**
- Create: `agent/api/src/main/java/cloud/spawnery/agent/api/MatchInfo.java`, `MatchHost.java`, `Match.java`
- Modify: `agent/api/src/main/java/cloud/spawnery/agent/api/SpawneryApi.java`, `agent/api/src/test/java/cloud/spawnery/agent/api/FakeApi.java`
- Test: `agent/api/src/test/java/cloud/spawnery/agent/api/ValueTypesTest.java`

**Interfaces:**
- Produces:
  - `public record MatchInfo(String id, String name, String game, int number, String server, State state, List<UUID> players, int maxPlayers, Map<String, String> attributes)` with `enum State { STARTING, OPEN, RUNNING, ENDED, UNKNOWN }`. The compact constructor copies `players` and `attributes` the way `ServerInfo` copies its map, and reads null as empty.
  - `public interface MatchHost { void onStart(Match match); void onEnd(Match match); }`
  - `public interface Match { MatchInfo info(); void open(); void running(); void end(); }`. `open` and `running` throw `IllegalStateException` on an ended match; `end` on an ended match does nothing.
  - On `SpawneryApi`: `List<MatchInfo> matches();`, `Optional<MatchInfo> match(String id);`, `CompletionStage<MatchInfo> startMatch(String game, Map<String, String> attributes);`, `CompletionStage<Void> endMatch(String id);`, `AutoCloseable hostGame(String game, MatchHost host);`.
- Javadoc says: the answer of `startMatch` is the match in `STARTING`, and it becomes joinable when its host opens it; `hostGame` throws `UnsupportedOperationException` on a proxy, `IllegalArgumentException` for a game this server's group does not list and `IllegalStateException` for a game already hosted here; `onStart` and `onEnd` run on the global region; until seats exist `players` is empty and a player reaches a match's server with `Target.server`.

- [ ] **Step 1: Write failing tests** in `ValueTypesTest`: `aMatchInfoCopiesItsPlayersAndAttributes`, `aMatchInfoReadsNullCollectionsAsEmpty`.
- [ ] **Step 2: Run** `git add agent/api && nix develop -c make agent`. Expected: FAIL to compile.
- [ ] **Step 3: Implement** the types and the `FakeApi` methods. `PackagingInvariantTest` stays green: no type from outside `java.*` and this module.
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: FAIL only in `agent/common` and the platforms, which do not implement the new methods yet. Do Task 9 before committing.

### Task 9: Mirror, connector and API in `agent/common`

**Files:**
- Modify: `agent/common/src/main/kotlin/cloud/spawnery/agent/NetworkMirror.kt`, `CloudConnector.kt`, `MirrorApi.kt`
- Create: `agent/common/src/main/kotlin/cloud/spawnery/agent/Matches.kt` (`toMatchInfo`, `MatchHosting`)
- Test: `NetworkMirrorTest.kt`, `CloudConnectorTest.kt`, `MirrorApiTest.kt`

**Interfaces:**
- Consumes: Task 2 Java classes, Task 8 types.
- Produces:
  - `internal fun toMatchInfo(state: cloud.spawnery.agent.pb.MatchState): MatchInfo`: an unrecognised state reads as `UNKNOWN`, a player string that is not a UUID is skipped.
  - `NetworkMirror.matches(): List<MatchInfo>` (unmodifiable, built inside the `Snapshot` swap) and `fun match(id: String): MatchInfo?`.
  - `CloudConnector.startMatch(game: String, attributes: Map<String, String>): CompletionStage<MatchInfo>` and `endMatch(id: String): CompletionStage<Void>`; `answer` completes them from `start_match` and `end_match`.
  - `fun interface MatchHosting { fun host(game: String, host: MatchHost): AutoCloseable }`.
  - `MirrorApi(..., hosting: MatchHosting? = null)`: `hostGame` delegates, and with null throws `UnsupportedOperationException("this is a proxy; a proxy hosts no match")`.

- [ ] **Step 1: Write failing tests:** `the mirror lists the matches of the last state`; `a match of an unknown state reads as UNKNOWN`; `startMatch sends the game and attributes and completes with the placed match`; `a refused start fails the stage with the operator's reason`; `endMatch completes on the operator's answer`; `hostGame throws on a proxy`.
- [ ] **Step 2: Run** `nix develop -c make agent`. Expected: FAIL.
- [ ] **Step 3: Implement.** The Velocity plugin passes no `hosting`; nothing else changes there.
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS for `api`, `common` and `velocity`; `paper` passes with `hosting` still unset.
- [ ] **Step 5: Commit** Tasks 8 and 9 together: `feat(agent): matches in the plugin API and the network mirror`.

### Task 10: The Paper agent hosts matches

**Files:**
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchHosts.kt`, `agent/paper/src/test/kotlin/cloud/spawnery/agent/paper/MatchHostsTest.kt`
- Modify: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/ServerRole.kt`, `AgentPlugin.kt`, `agent/common/src/test/kotlin/cloud/spawnery/agent/FakeRole.kt` (its hand copy of `onMessage`)
- Test: `ServerRoleTest.kt`

**Interfaces:**
- Consumes: Task 2 Java classes, Task 8 types, Task 9 `MatchHosting`.
- Produces:
  - `class MatchHosts(games: Set<String>, server: String, clockMillis: () -> Long, freeHeapBytes: () -> Long, onGlobal: (Runnable) -> Unit, changed: () -> Unit, warn: (String, Throwable) -> Unit) : MatchHosting`. No Bukkit type. Every method is safe from any thread.
  - `override fun host(game, host)`: `IllegalArgumentException` for a game outside `games`, `IllegalStateException` for one already hosted. Closing the handle takes the game out of `report().gamesList`; its running matches keep their host.
  - `fun start(order: StartMatch): MatchOutcome`: refuses `SHUTTING_DOWN` after `shutDown()` or when `onGlobal` throws, `NO_HOST` without a host for the game, `LOW_HEAP` when `min_free_heap_bytes > 0` and `freeHeapBytes()` is below it. Otherwise it stores the match as `STARTING`, answers `ok`, and runs `host.onStart(match)` through `onGlobal`. An exception from `onStart` is passed to `warn` and ends the match.
  - `fun end(order: EndMatch): MatchOutcome`: `UNKNOWN_MATCH` for an id not live here; otherwise ends it and answers `ok`.
  - `fun tick()`: ends a match still `STARTING` 60 000 ms after its order, and any match `max_seconds` after its order when that is above 0.
  - `fun report(): MatchReport`: the hosted games sorted, and every live match.
  - `fun shutDown()`.
  - The `Match` handed to the host: `open` and `running` move between `STARTING`, `OPEN` and `RUNNING` in any order. `end` (from the host, an order or `tick`) takes the match out of the live set, then runs `host.onEnd(match)` through `onGlobal` once; `info().state()` is `ENDED` from then on. Every change of the live set, of a state or of the hosted games calls `changed()`.
  - `ServerRole(..., startMatch: (StartMatch) -> Unit = {}, endMatch: (EndMatch) -> Unit = {}, matchReport: () -> ServerMessage? = { null })`: `START_MATCH` and `END_MATCH` in `onMessage`; `extraReports()` returns the report when there is one.
  - In `AgentPlugin`: `MatchHosts` is built from `SPAWNERY_GAMES` (split on commas, empty: no games) with `onGlobal = { server.globalRegionScheduler.execute(this, it) }` and passed to `MirrorApi` as `hosting`. An order's outcome goes out with `loop?.send`, followed by the report. `changed` sends the report, the session's `onStreamChanged` sends it again, the one-second sampling task calls `tick()`, and `onDisable` calls `shutDown()`.

- [ ] **Step 1: Write failing tests** in `MatchHostsTest.kt`, with a queue standing in for `onGlobal` and a settable clock: `a start for a hosted game is accepted and the host hears onStart`; `a start without a host is refused NO_HOST`; `a start below the free heap line is refused LOW_HEAP`; `a start after shutDown is refused SHUTTING_DOWN`; `hosting a game the group does not list throws`; `hosting a game twice throws`; `the report lists hosted games and live matches with their states`; `an ended match leaves the report and the host hears onEnd once`; `a match nobody opens is ended after 60 seconds`; `an open match is ended after its max seconds and one with 0 never`; `closing the handle stops new matches and keeps the running one`; `an onStart that throws ends the match and the next order is accepted`; `ending an unknown match is refused UNKNOWN_MATCH`; `open on an ended match throws`; `every change calls changed`.
- [ ] **Step 2: Write failing role tests** in `ServerRoleTest.kt`: `a StartMatch order reaches the start callback`; `the match report rides on the periodic report`.
- [ ] **Step 3: Run** `git add agent && nix develop -c make agent`. Expected: FAIL in the new tests.
- [ ] **Step 4: Implement**, and bring `FakeRole.asServerRoleWould` in step with `ServerRole.onMessage`.
- [ ] **Step 5: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 6: Commit** `feat(paper): host matches and report them`.

### Task 11: End to end, and what is still open

**Files:**
- Create: `hack/match-standin/` (a Paper plugin of one class: `hostGame("skyduel", …)` whose `onStart` calls `match.open()`), `nix/match-standin.nix` on the model of `nix/luckperms-standin.nix`, `test/e2e/matches_test.go`
- Modify: `flake.nix` (the package), `hack/e2e.sh` or the script that fits (deliver the jar, run the test), `docs/reference/known-issues.md`

**Interfaces:**
- Consumes: everything above; the request helper `askToStart` in `test/e2e/ondemand_test.go` shows how a test sends a `CloudRequest` with a pod's token.

- [ ] **Step 1: Build the stand-in** and get its jar into the servers of one e2e group. Prefer the product's own path, `extraPlugins` from a claim with `--allow-plugin-volumes`; a derived test image is the fallback if the claim cannot be filled inside kind. Say in the commit which one it is and why.
- [ ] **Step 2: Write `TestMatchesStartAndEnd`:** a group `duels` with `matches: {perServer: 2, games: [{name: skyduel, maxPlayers: 4}]}` and `minReplicas: 2`. Wait until both servers are Ready. Start three matches through a proxy's token: the first two land on the same server and are named `skyduel-1` and `skyduel-2`, the third lands on the other. Each shows as `OPEN` in `NetworkState.matches` within ten seconds, read on a session opened the way `askToStart` opens one. End `skyduel-1`, start again: the new match is `skyduel-1` on the first server. Delete the second server's pod: its match is gone from the picture once the Server is replaced. A start for `tower` is `NOT_FOUND`.
- [ ] **Step 3: Run it** on `dev` (kind needs a container runtime; see the repo's notes on `XDG_RUNTIME_DIR` and `TMPDIR` there). Expected: PASS. Before that, in a throwaway worktree (`git worktree add --detach`), make `placementOrder` prefer the emptiest server, record the failure of the "same server" assertion, and remove the worktree.
- [ ] **Step 4: Add known issues**, one entry each, to be deleted by the stage that closes it: a match host is still sized, retired and rolled by its players alone, so an idle server with matches can be removed (stage 3); a player reaches a match only by its server's name and any player may log in there (stage 2); matches on one server share worlds, chat and visibility (stage 4).
- [ ] **Step 5: Run** `nix develop -c make test` and `nix develop -c make lint`. Expected: PASS, no generated diff.
- [ ] **Step 6: Commit** `test(e2e): matches are placed, numbered and ended`.

### After this plan

The release (a minor step for `operatorVersion`, `imageVersion` and the chart) is Paul's call and not a task here. Stage 2 is planned against the code as it stands after this one.
