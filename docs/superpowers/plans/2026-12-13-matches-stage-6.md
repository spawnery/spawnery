# Matches Stage 6 Implementation Plan: commands, events, status, metrics

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Matches can be listed, started, ended and joined from `/cloud`, and an observer sees them: cloud events for a match started and ended with its reason, two status fields on the group, metrics, and a server's matches in `/cloud status`.

**Architecture:** The operator's match registry learns why a match leaves it (a mark set before an end is ordered, and the path that removed it) and tells one observer of every start and end. The observer records a Kubernetes event that the existing recorder turns into a cloud event, and counts. Status and the live-match gauge are read from facts the group reconciler and the network collector already hold. `/cloud match` is a new branch of the shared command tree and calls the plugin API that stages 1 and 2 built; the only wire additions are two numbers on `InstanceStatus`.

**Tech Stack:** Go (internal/match, agentserver, controller, netstatus, a new internal/matchevents), Kotlin (agent/common, agent/api's `InstanceStatus`), protobuf, the kind e2e of `hack/e2e-matches.sh`.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`, §5.10 (and §6 for the wire rule).

## Global Constraints

- Commands: `/cloud match list [game]`, `start <game>`, `end <match>`, `join <match|game>`, `send <match> <players…>`, on servers and proxies. A match is named by its name or its id.
- Permissions, in the scheme of the existing nodes: `list` needs `spawnery.cloud.read`; `join` needs `spawnery.cloud.match.join` and moves only the sender; `start`, `end` and `send` need `spawnery.cloud.match.manage`. Each new node alone opens `/cloud`.
- End reasons, exactly these four strings: `finished`, `ended by request`, `server lost`, `retired`.
- Cloud event kinds `MatchStarted` and `MatchEnded`. The reason is the end of the message: `match <name> of <game> ended: <reason>`; a start reads `match <name> of <game> started`. `CloudEvent` and `CloudEventInfo` do not change. The events are recorded on the Server, or on the ServerGroup when the Server is gone, so the subject is a name `/cloud info` knows. The agents' level table is not changed: both kinds show at the verbose level only.
- `ServerGroupStatus` gains `matches` and `freeMatchPlaces`, both `*int32`, unset on a group without `spec.matches`.
- Metrics: `spawnery_matches{namespace,network,group,game,state}` (gauge, at scrape time), `spawnery_match_starts_refused_total{reason}`, `spawnery_matches_ended_total{reason}`. No label carries a match id, a match name or a player.
- Wire: additions only. `InstanceStatus` gains `matches = 17` and `match_places = 18` (`perServer`, 0 on a server that hosts none). The wire golden moves and is updated deliberately; no number is reused, no type changes. `InstanceStatus.java` keeps its old constructors (`RecordCompatibilityTest`).
- The pod hash goldens do not move. A group without `spec.matches` behaves and reports as before.
- No version bump, no release. Field docs name no version.
- Commits: Conventional Commits with a scope, body wrapped at 72 columns, no attribution line of any kind and no mention of an AI tool anywhere. Commit with `git commit -- <paths>`.
- Public texts use invented examples only (games `skyduel`, `tower`; "a network", "a consumer").
- Comments: none unless a reader could not derive it from the code beside it in ten seconds; one line then. No comment tells the story of a fix.
- Generated files are committed: after API types, markers, metrics or the proto change run `nix develop -c make manifests generate proto` and commit the whole diff; after the proto, `nix develop -c go test ./internal/agentpb -run TestTheWireFormatMatchesTheGolden -update`.
- Nix builds read the git index: `git add` new files before `nix develop -c make agent`.
- On this machine envtest packages run with `-p 1`; large scratch data goes to `~/.cache/scratch/<topic>`, never `/tmp`.
- Use `codegraph explore "<symbols or question>"` (on PATH) before grep or reading files.

## Review Focus

1. An end ordered by request whose match the server's next report already lacks: the event says `ended by request`, once. (Task 1)
2. A server that dies with two matches: two `MatchEnded` events with `server lost`, recorded on the group when the Server is gone, and no event for a match that was reserved and never confirmed. (Tasks 1, 2)
3. An operator restart: matches a server reports again are adopted without a `MatchStarted`, and a match the report no longer lists ends as `finished`. (Task 1)
4. `/cloud match join` from the console, `send` with a name that is not online, and `end` with a name that matches nothing: each answers with what was wrong and sends no request. (Task 5)
5. A group being rolled: `freeMatchPlaces` counts no place on a retiring, held, outdated, heap-exhausted or unknown host, so it is the number the sizing compares with `spareMatches`. (Task 3)

---

### Task 1: the registry knows why a match left, and tells an observer

**Files:**
- Modify: `internal/match/registry.go`, its tests
- Modify the callers: `internal/agentserver/{matches.go,retire.go,matchreport.go}`, `internal/controller/orphan.go` and whatever else calls `Reserve`, `Report`, `Release`, `Revoke`, `Forget`; their tests

**Interfaces:**
- Produces:

```go
type EndReason string

const (
	EndFinished  EndReason = "finished"
	EndRequested EndReason = "ended by request"
	EndServerLost EndReason = "server lost"
	EndRetired   EndReason = "retired"
)

// Observer hears of every match the registry confirms or loses. Calls come
// outside the registry's lock, in the order the changes were made.
type Observer interface {
	MatchStarted(m Match)
	MatchEnded(m Match, reason EndReason)
}

func (r *Registry) Observe(o Observer)            // one observer; nil removes it
func (r *Registry) Ending(id string, reason EndReason) // marks a live match; a second mark does not replace the first
```

- `Match` gains `Group string`. `Reserve` takes the owning group; `Report` takes the reporting server's group and sets it on matches it adopts.
- Rules: `Confirm` of a pending match calls `MatchStarted`. A match that `Report` adopts without having reserved it (an operator restart) starts no event. A confirmed match that leaves calls `MatchEnded` once: through `Report` with its mark, or `finished` without one; through `Release` with its mark, or `ended by request` without one; through `Forget` with `server lost` whatever its mark. A match that was reserved and never confirmed ends silently (`Release`, `Revoke`, `Forget`).
- `answerEndMatch` calls `Ending(id, EndRequested)` before it sends the order; `EndMatchesOn` calls `Ending(id, EndRetired)` for every match of the pod before it sends.

- [ ] **Step 1: Failing tests in `internal/match`**, with a recording observer: `a confirmed match starts once`; `an adopted match starts no event`; `a match missing from the next report ended as finished`; Review Focus 1 (`marked by request, gone with the report`, and the `Release` that follows says nothing more); `marked retired, gone with the report`; `a forgotten pod loses its matches as server lost` (Review Focus 2, two matches, plus one never confirmed that says nothing); `a second mark does not replace the first`; `the observer is called outside the lock` (the observer calls `Matches` and does not deadlock); `the group travels with the match`.
- [ ] **Step 2: Run, expect FAIL** (`nix develop -c go test ./internal/match/ -count=1`).
- [ ] **Step 3: Implement** the registry changes; update every caller and its tests (`nix develop -c go build ./...` names them).
- [ ] **Step 4: Run** `nix develop -c go test ./internal/match/ -count=1`, `nix develop -c go test -p 1 ./internal/agentserver/ ./internal/controller/ -count=1`, `nix develop -c make lint`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(match): the registry says why a match ended`).

### Task 2: events and counters for matches, and the live-match gauge

**Files:**
- Create: `internal/matchevents/{observer.go,observer_test.go,metrics.go}`
- Modify: `cmd/spawnery-operator/main.go` (wiring), `internal/agentserver/{matches.go,metrics.go}` (the refusal counter), `internal/controller/networkmetrics.go` and `setup.go` (`Bind` gains the registry), `internal/docsgen/metrics/main.go` if the new package must be imported for its `init`
- Generated: `docs/reference/metrics-and-alerts.md`

**Interfaces:**
- Consumes: `match.Observer`, `match.EndReason`, `Match.Group` (Task 1); `cloudevent.Recorder{Inner, Sink}`.
- Produces: `matchevents.Observer{Reader client.Reader; Recorder events.EventRecorder; Log logr.Logger}` implementing `match.Observer`; kinds `matchevents.ReasonMatchStarted = "MatchStarted"`, `ReasonMatchEnded = "MatchEnded"`; `matchevents.Ended *prometheus.CounterVec` (`spawnery_matches_ended_total{reason}`); `agentserver.MatchStartsRefused *prometheus.CounterVec` (`spawnery_match_starts_refused_total{reason}`).
- The observer looks the Server up by namespace and name and records on it; when it is gone it records on the ServerGroup named by `Match.Group`; when that is gone too it logs at V(1) and still counts. Event type Normal, except `MatchEnded` with `server lost`, which is a Warning. Action `StartMatch` / `EndMatch`. Notes exactly as the Global Constraints give them.
- `main.go` gives it `cloudevent.Recorder{Inner: mgr.GetEventRecorder("matches"), Sink: <the fanout the controllers use>}`; the agent server's own recorder stays as it is.
- Refusal reasons, one per refused `startMatch` request, at the sites in `answerStartMatch`: `unknown_game`, `bad_attributes`, `awaiting_reports`, `game_full`, `no_server` (no candidate), `all_refused` (every candidate refused, timed out or could not be sent to), `unavailable` (no registry, a failed read). Label values are created at `init` so `increase()` works from zero. Per-server outcomes are not counted.
- `spawnery_matches`: `NetworkCollector.Collect` emits one sample per namespace, network, group, game and state (`starting`, `open`, `running`) that has at least one match, from `Registry.Matches(namespace)`, with the group from `Match.Group` and the network from the group's `networkRef`; nothing for a match whose group is gone.

- [ ] **Step 1: Failing tests.** `observer_test.go` with a fake client and `events.FakeRecorder` (or the repo's own fake): a start records `MatchStarted` on the Server with the note `match skyduel-1 of skyduel started`; an end records `MatchEnded` with `match skyduel-1 of skyduel ended: finished`; `server lost` is a Warning; with the Server gone the event is on the ServerGroup; with both gone nothing is recorded and the counter still moves; `Ended` moves by reason. In agentserver: one test per refusal reason reading the counter with `testutil.ToFloat64`. In controller: `TestNetworkCollectorEmitsLiveMatches` (two games, two states, a group without matches emitting nothing).
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement**; wire in `main.go`; `nix develop -c make manifests`.
- [ ] **Step 4: Run** `nix develop -c go test ./internal/matchevents/ -count=1`, `nix develop -c go test -p 1 ./internal/agentserver/ ./internal/controller/ ./internal/docsgen/... ./cmd/... -count=1`, `nix develop -c make lint`, `nix develop -c make metrics-docs-test`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(operator): cloud events and metrics for matches`).

### Task 3: `matches` and `freeMatchPlaces` on the group's status

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (`ServerGroupStatus`), `internal/controller/candidates.go` (`GroupTotals`, `AggregateGroup`), `internal/controller/servergroup_controller.go` (where status is filled), tests `candidates_test.go`, `servergroup_controller_test.go`
- Generated: CRDs, chart, deepcopy, `docs/reference/crds.md`

**Interfaces:**
- Produces: `ServerGroupStatus.Matches *int32` (`json:"matches,omitempty"`), `FreeMatchPlaces *int32` (`json:"freeMatchPlaces,omitempty"`); `GroupTotals.Matches`, `GroupTotals.FreeMatchPlaces int32`.
- `Matches` is the sum of `ServerView.Matches` over the group's servers. `FreeMatchPlaces` is the sum of `readyPlaces(v, perServer)` over the servers the sizing counts free places on: those `deletable` keeps (not retired, not held) and current (not outdated). Read `DecideSize` and use the same set, so the figure is what it compares with `spareMatches`; say in the field's doc comment what is left out.
- Both fields are set only when the group hosts matches, and cleared when `spec.matches` is removed.

- [ ] **Step 1: Failing tests:** `TestAggregateGroupCountsMatchesAndFreePlaces` (a table: a ready host with one of two places used; a retiring host; a held host; an outdated host; a heap-exhausted host; a host whose matches are unknown; Review Focus 5), `TestGroupStatusCarriesMatches` in the controller test (a match group gets both fields, a plain group gets neither, and removing `spec.matches` clears them).
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement**; `nix develop -c make manifests generate`.
- [ ] **Step 4: Run** `nix develop -c go test -p 1 ./api/... ./internal/controller/ -count=1`, `nix develop -c make lint`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(api): a group's status counts its matches and free places`), generated files included.

### Task 4: a server's matches in `/cloud status`, and the games in the mirror

**Files:**
- Modify: `proto/spawnery/agent/v1alpha1/agent.proto` (`InstanceStatus`), generated Go and Java, `internal/agentpb/testdata/agent.wire.golden`
- Modify: `internal/netstatus/status.go` (`Source` gains `Matches *match.Registry`), `cmd/spawnery-operator/main.go`, `internal/netstatus/status_test.go`
- Modify: `agent/api/src/main/java/cloud/spawnery/agent/api/InstanceStatus.java` and `RecordCompatibilityTest.java`, `agent/common/src/main/kotlin/cloud/spawnery/agent/{StatusConversion.kt,StatusLines.kt,NetworkMirror.kt}`, their tests

**Interfaces:**
- Produces: proto `InstanceStatus.matches = 17` (live matches on the server, ordered ones included), `match_places = 18` (`perServer` of its group, 0 when the group hosts no matches). Java `InstanceStatus` gains `int matches, int matchPlaces` as its last components, with the previous canonical constructor kept as an overload that passes 0, 0. `NetworkMirror.games(): List<String>`, the names of every game a group lists, sorted, each once (from `GroupState.games`, which the wire already carries); internal to the agent, not on `SpawneryApi`.
- `statusLines` shows, for a server with `matchPlaces > 0`, a field `matches` in the form the page uses for slots (`1 / 2`), and nothing for other servers.

- [ ] **Step 1: Failing tests:** `status_test.go`: a server of a match group with one live match reports `matches=1, match_places=2`; a server of a plain group reports 0 and 0; a nil registry reports 0 matches and the group's places. `RecordCompatibilityTest`: the old constructor still exists. `CloudCommandTest`/`StatusLines` test: the `matches 1 / 2` field appears for a match host and not for another server. `NetworkMirrorTest`: `games()` after a state with two groups.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement**; `nix develop -c make proto`; update the golden with `-update`; `git add` generated files.
- [ ] **Step 4: Run** `nix develop -c go test ./internal/agentpb/ ./internal/netstatus/ -count=1`, `nix develop -c go test -p 1 ./internal/agentserver/ ./cmd/... -count=1`, `nix develop -c make agent`, `nix develop -c make lint`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(agent): /cloud status shows a server's matches`), saying in the body that the wire golden moved by two added fields.

### Task 5: `/cloud match`

**Files:**
- Modify: `agent/common/src/main/kotlin/cloud/spawnery/agent/CloudCommand.kt`
- Create: `agent/common/src/main/kotlin/cloud/spawnery/agent/MatchLines.kt`, `agent/common/src/test/kotlin/cloud/spawnery/agent/MatchLinesTest.kt`
- Test: `agent/common/src/test/kotlin/cloud/spawnery/agent/CloudCommandTest.kt`
- Modify only if the tree needs a new parameter: `agent/paper/.../AgentPlugin.kt`, `agent/velocity/.../AgentPlugin.kt` (how the mirror's games reach `cloudCommand`)

**Interfaces:**
- Consumes: `SpawneryApi.matches()`, `startMatch`, `endMatch`, `connect(UUID, Target)`, `players()`; `SourceAdapter.playerId`; `NetworkMirror.games()` (Task 4), handed to `cloudCommand` as `games: () -> List<String> = { emptyList() }`.
- Produces: `const val PERMISSION_MATCH_JOIN = "spawnery.cloud.match.join"`, `PERMISSION_MATCH_MANAGE = "spawnery.cloud.match.manage"`, both in `rootNodes`; `internal fun matchLines(matches: List<MatchInfo>, game: String?): List<String>`; `internal fun findMatch(matches: List<MatchInfo>, word: String): MatchInfo?` (exact name first, then exact id).
- Behaviour: `list [game]` prints a heading with the count and one line per match (name, game, state, server, players `n / max`), or says there are none; an unknown game is answered as such. `start <game>` answers with the started match's name and server, or the refusal. `end <match>` and `send <match> <players…>` resolve the match with `findMatch` and answer "no match named …" without a request when it finds none. `join <match|game>` is for a player (`playerId` null: "only a player can join a match"); the word is a match if `findMatch` finds one, otherwise a game name. `send` splits the rest on spaces, resolves each name against `players()` ignoring case, connects each found player and answers one line per name: moved, already there, refused with the reason, or not online. Results arrive as the other branches report theirs (`whenComplete`, `replyOk`/`replyFail`).
- Completion: games for `start`, `list`; match names and games for `join`; match names for `end` and the first word of `send`; for the later words of `send`, online player names not yet given, completing the last word only.

- [ ] **Step 1: Failing tests.** `MatchLinesTest`: the lines for two matches, the filter by game, the empty list, `findMatch` by name, by id, and a name that is also an id prefix of another match. `CloudCommandTest`: one test per verb for the request it sends and the answer it prints; Review Focus 4 as three tests; `list` needs only the read node; `join` and the manage verbs are invisible without their node; `holding only spawnery.cloud.match.join still opens the root`; the existing test that the tree asks for no undeclared permission, extended by the two nodes; completion for each argument, including the second name of `send`.
- [ ] **Step 2: Run, expect FAIL** (`git add` new files first).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS, `BrigadierCompatibilityTest` included.
- [ ] **Step 5: Commit** (`feat(agent): /cloud match lists, starts, ends and joins matches`).

### Task 6: the e2e sees commands, status and events

**Files:**
- Modify: `test/e2e/matches_test.go`, `hack/e2e-matches.sh` (the `-run` list and header)
- Modify if a helper has to be shared: `test/e2e/tutorial_test.go` (`velocityConsole`, today tied to the tutorial's namespace)

- [ ] **Step 1: `TestMatchesCommandsStatusAndEvents`.** On a clean state: type `cloud match start skyduel` into the gateway's console; the picture gains a match; the gateway's log holds the answer naming it. `cloud match list` logs a line with its name. The `duels` group's `status.matches` becomes 1 and `status.freeMatchPlaces` 3 (two servers of two places). A Kubernetes event `MatchStarted` exists in the namespace with the note `match <name> of skyduel started`. `cloud match end <name>`: the match leaves the picture, an event `MatchEnded` with a note ending in `ended by request` exists, `status.matches` returns to 0. Then start another match over the test's own session, delete its server's pod, and expect a `MatchEnded` whose note ends in `server lost`, within the orphan sweep's interval plus the run's margin. Events are read through the clientset, filtered by reason.
- [ ] **Step 2:** `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`. Expected: PASS. The e2e needs a container runtime and does not run on this machine: the report gives the command and the mutation for a throwaway worktree, the observer wired without its recorder's sink staying in place and `Registry.Ending` doing nothing, which must turn `ended by request` into `finished` and fail the test on that note. Do not claim a run that was not made.
- [ ] **Step 3: Commit** (`test(e2e): matches from the console, in the status and in events`).

### Task 7: documentation

**Files:**
- Create: `docs/guides/matches.md`, and its line in `mkdocs.yml`'s nav
- Modify: `docs/guides/cloud-command.md` (the nodes, the count in the heading and text, the branch list, `/cloud status`), `docs/plugin-api/what-a-plugin-can-do.md` ("Hearing what happened": the two kinds and the fixed end of the message; "What is not here yet"), `docs/guides/monitoring.md`, `docs/guides/scaling-and-boosts.md` (the two status fields where it explains match places), `docs/reference/known-issues.md`

- [ ] **Step 1: Write.** The guide is for whoever runs the network: what a group that hosts matches is and its YAML (`skyduel`), how it is sized and rolled (links to the pages that already say it), `switchSkipPlugins`, the `/cloud match` commands with their nodes, the status fields, the events with the four reasons and when each is given (including that a server found gone is noticed within the orphan sweep's interval, and that an end by request whose server never answers still reads `ended by request`), the metrics, and what a plugin has to do (a link to the plugin page). Known issues: the entry "A group shows nothing about its matches yet" keeps only what is still true; add what stage 6 leaves open as the code shows it (the reason travels in the event's message, not in a field; match events show in the chat feed at the verbose level only; refusals by a single server are not counted).
- [ ] **Step 2: Run** `nix develop -c hack/docs-length.sh`, `nix build .#docs-site --no-link`, `nix develop -c make manifests generate` leaving no diff. Expected: PASS.
- [ ] **Step 3: Commit** (`docs(matches): a guide, the commands, the events and what to watch`).
