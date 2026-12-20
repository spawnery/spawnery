# Open Matches Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Per game, the operator keeps `openMatches` rounds waiting for players without any plugin calling `startMatch`, and ends the empty surplus rounds it started itself.

**Architecture:** A pure decision in a new package `internal/openmatches` takes one game's rounds, limits and remembered state and says whether to start a round, which rounds to end as surplus, and why a game is short. A leader-only runnable in `internal/agentserver` (`Keeper`) feeds it from the match registry and the network picture on every match change and on a 10 s tick, and starts rounds through the placement code `startMatch` already uses, split out of `answerStartMatch`. The ServerGroup reconciler reads what the keeper last saw for its status list and condition.

**Tech Stack:** Go (new `internal/openmatches`; `internal/match`, `internal/agentserver`, `internal/matchevents`, `internal/controller`, `api/v1alpha1`, `cmd/spawnery-operator`), Java javadoc in `agent/api`, the stand-in plugin under `hack/match-standin`, the kind e2e of `hack/e2e-matches.sh`.

**Spec:** `docs/superpowers/specs/2026-12-20-open-matches-design.md`, building on `docs/superpowers/specs/2026-12-11-matches-design.md`.

## Global Constraints

- `$NIX` below stands for `nix --extra-experimental-features 'nix-command flakes' develop <worktree> -c`, with the worktree's absolute path as an argument, never a `cd` before it.
- `games[].openMatches`: int32, default 1, minimum 0, maximum 16. 0 turns the feature off for that game. Editing it restarts no pod.
- Marker attribute, exactly: `spawnery.cloud/kept-open: "true"`. Reserved prefix, exactly: `spawnery.cloud/`; a `startMatch` naming a key with that prefix is refused as invalid. Reports are not held to the prefix.
- Tick 10 s. Placement backoff 10 s, doubling to 2 min, reset by a successful start or by more free places than at the last look. Host-not-opening backoff 1 min, doubling to 15 min, reset when a marked round is seen `OPEN` (or `RUNNING`).
- Restart grace: nothing starts and nothing is ended as surplus for a group while `awaitingReports` holds (at most `phase.ReconnectGrace`, 45 s).
- Surplus: only waiting rounds that carry the marker and have no seat, newest first, end reason exactly `surplus`. A seated or unmarked round is never ended for this.
- A game counts as short only after it has been below `openMatches` for over 60 s.
- At most one start per game in flight. The keeper runs only on the leader.
- The agent does not change in behaviour: no edit under `agent/paper` or `agent/common/src/main`. `agent/api` changes in javadoc only.
- Wire: `agent.proto` changes in one comment only (the reason list of `CloudEvent.reason`). `TestTheWireFormatMatchesTheGolden` stays green without `-update`; the golden does not move.
- The pod hash goldens (`internal/podspec/hash_golden_test.go`) do not move: `openMatches` must not feed `DesiredServerHash`.
- No `+kubebuilder:rbac` marker is added; `internal/rbacaudit` stays green untouched. The keeper reads with the cached client the agent server already uses.
- Generated files are committed by the task that changes their source: after API types or markers run `$NIX make manifests generate`, after a metric `$NIX make manifests` (it writes `docs/reference/metrics-and-alerts.md`), after the proto comment `$NIX make proto`. Commit `config/crd/bases/`, `charts/spawnery/templates/crds.yaml`, `zz_generated.deepcopy.go`, `docs/reference/*.md`, `internal/agentpb/`, `agent/common/src/proto/java/` as they move.
- envtest shares one control plane per test binary: a test that creates objects production code lists cluster-wide (the keeper lists ServerGroups in every namespace) deletes them in `t.Cleanup`.
- This machine has 12 GiB: envtest packages (`api/v1alpha1`, `cmd/spawnery-operator`, `internal/agentserver`, `internal/controller`, `internal/matchevents`, `internal/podspec`, `internal/rbacaudit`) run with `-p 1`. Large scratch data goes to `~/.cache/scratch/<topic>`, never `/tmp`.
- Nix builds read the git index: `git add` new files before `$NIX make agent` or any image build.
- No version bump, no release, no `imageVersion`/`operatorVersion`/chart change. Field docs name no version.
- Commits: Conventional Commits with a scope (`feat(match): …`, `test(e2e): …`, `docs(guides): …`), body wrapped at 72 columns, no attribution line of any kind and no mention of an AI tool anywhere. Commit with `git commit -- <paths>`.
- Public texts use invented examples only (game `skyduel`; "a network").
- Comments: none unless a reader could not derive it from the code beside it in ten seconds; one line then. No comment tells the story of a fix.
- Use `codegraph explore "<symbols or question>"` (on PATH; the index lives in `/home/paul/git/spawnery`) before grep or reading files.
- A gap you open yourself (a test that needs the new field, a doc line that now lies, a generated page) is closed in the same task, not reported as a side finding. Something that was wrong before this branch is named in the report and left alone.

## Review Focus

1. A player is seated in a waiting round while the keeper decides to end it as surplus: the round is kept. (Task 5: the mark comes before a fresh seat check, and `Target.game` passes over a round with an end standing.)
2. An operator restart with three marked empty rounds and `openMatches: 1`, one server reporting late: within one look after the grace two rounds end as `surplus`, none starts. (Task 5)
3. A host plugin that never calls `open()`: starts come at 1, 2, 4 … 15 min apart, each end is a Warning event, and a round that opens resets the next wait to 1 min. (Task 5)
4. Every server full (`perServer` reached) and `spareMatches: 0`: the keeper backs off 10 s → 2 min instead of placing at full speed, starts at once when a match ends, and the group's condition names `NoFreePlace` after 60 s. (Tasks 3, 6)
5. A plugin that already starts its own rounds (unmarked, open with free seats) under the new default 1: the keeper starts nothing while one of them waits, and never ends one. (Tasks 3, 5)

---

### Task 1: the decision, pure

**Files:**
- Create: `internal/openmatches/decide.go`, `internal/openmatches/decide_test.go`

**Interfaces:**
- Produces (all in package `openmatches`):

```go
const (
	Marker         = "spawnery.cloud/kept-open"
	MarkerValue    = "true"
	ReservedPrefix = "spawnery.cloud/"
	Tick           = 10 * time.Second
	ShortAfter     = 60 * time.Second
)

type Why string

const (
	WhyNoFreePlace    Why = "NoFreePlace"
	WhyMaxMatches     Why = "MaxMatchesReached"
	WhyAllRefused     Why = "AllRefused"
	WhyHostNotOpening Why = "HostNotOpening"
)

type Round struct {
	ID         string
	Number     int32
	State      match.State
	Seats      int // len(Players), held seats included
	MaxPlayers int // the match's own MaxPlayers, as Target.game reads it
	Marked     bool
	Joinable   bool // its server is one Target.game could send a player to
	Since      time.Time
	Ending     bool // a surplus end of it is in flight
}

type Game struct {
	OpenMatches     int
	MaxMatches      int // 0: no ceiling
	Live            int // live matches of the game in the namespace, ordered ones included
	FreePlaces      int // places left on the servers a start could be placed on
	AwaitingReports bool
}

type Backoff struct {
	Step  time.Duration
	Until time.Time
}

type State struct {
	InFlight    bool
	Place, Host Backoff
	LastFailure Why
	BelowSince  time.Time
	FreePlaces  int
}

type Decision struct {
	Start   bool
	Surplus []string // round ids, newest first
	Waiting int
	Short   Why           // non-empty only once below OpenMatches for over ShortAfter
	Again   time.Duration // when to look again, at most Tick
}

type Outcome int

const (
	Started Outcome = iota
	NoServer   // no candidate had a free place
	AllRefused // every try was refused or unanswered
	GameFull   // Reserve said ErrGameFull
	Held       // awaiting reports or an unreadable network: no backoff change
)

func (r Round) Waiting() bool
func Decide(g Game, rounds []Round, st State, now time.Time) (Decision, State)
func Answered(st State, o Outcome, now time.Time) State
func NotOpened(st State, now time.Time) State
```

Rules `Decide` implements (spec §4, §5):
- `Waiting()`: `Joinable` and (`Starting`, or `Open` with `Seats < MaxPlayers`). A round with `Ending` still counts as waiting until it leaves.
- Seeing a marked round `Open` or `Running` resets `Host`. `g.FreePlaces > st.FreePlaces` resets `Place`; `st.FreePlaces` is set to `g.FreePlaces`.
- With `AwaitingReports`: no start, no surplus, `BelowSince` untouched.
- `Start` when `Waiting < OpenMatches`, not `InFlight`, `MaxMatches == 0 || Live < MaxMatches`, `now` not before `Place.Until` nor `Host.Until`. `Start` sets `InFlight`.
- `Surplus`: when `Waiting > OpenMatches`, up to `Waiting - OpenMatches` waiting rounds with `Marked`, `Seats == 0`, not `Ending`, ordered by `Since` descending, then `Number` descending, then `ID`.
- `BelowSince` is set at the first look below `OpenMatches` and cleared at the first look at or above it. `Short` once `now - BelowSince > ShortAfter`: `WhyHostNotOpening` while `Host` holds, else `WhyMaxMatches` at the ceiling, else `LastFailure`, else `WhyNoFreePlace`.
- `Again`: the nearest of `Place.Until`, `Host.Until` still ahead, capped at `Tick`.
- `Answered` clears `InFlight`. `Started` resets `Place` and `LastFailure`. `NoServer` and `AllRefused` step `Place` (10 s, doubling, 2 min cap) and set `LastFailure` to `WhyNoFreePlace` or `WhyAllRefused`. `GameFull` sets `LastFailure` to `WhyMaxMatches`, no backoff. `Held` changes nothing else.
- `NotOpened` steps `Host` (1 min, doubling, 15 min cap).

- [ ] **Step 1: Write the failing table test** `TestDecide` in `decide_test.go`, one row per rule, each row naming the input and asserting the whole `Decision` and the fields of `State` it touches. Rows, at least:

```go
{name: "no round, openMatches 1: start one"},
{name: "a starting round waits: no start"},
{name: "an open round with a free seat waits; held seats count"},       // Seats 11 of 12 -> no start; 12 of 12 -> start
{name: "a running round does not wait: start the next"},
{name: "a round on a server that is not joinable does not wait"},
{name: "an unmarked open round of a plugin counts: no start"},          // Review Focus 5
{name: "openMatches 0: nothing starts"},
{name: "a start in flight: no second start"},
{name: "at maxMatches: no start, short reason MaxMatchesReached after 60 s"},
{name: "placement backoff holds until its end"},
{name: "more free places than last look end the placement backoff"},
{name: "host backoff holds; a marked open round ends it"},
{name: "awaiting reports: neither start nor surplus"},                    // Review Focus 2's first half
{name: "surplus: the newest empty marked rounds, as many as above"},     // three marked empty, openMatches 1 -> two ids, newest first
{name: "surplus never takes a seated or unmarked round"},                // only those above -> Surplus empty
{name: "openMatches lowered to 0 ends every empty marked waiting round"},
{name: "an ending round still counts as waiting and is not picked again"},
{name: "below for 60 s is not short; for 61 s it is"},
{name: "again is the nearest backoff end, at most the tick"},
```

and `TestAnswered` (`Started` resets; `NoServer` gives 10 s, 20 s, 40 s, 80 s, 120 s, 120 s; `AllRefused` likewise with its `LastFailure`; `GameFull` sets no backoff) and `TestNotOpened` (1, 2, 4, 8, 15, 15 min). Anti-goals as rows: a burst of five `Decide` calls with nothing answered starts once; five `NotOpened` in a row never yield a wait under the step before.

- [ ] **Step 2: Run, expect FAIL** (package does not compile): `$NIX go test ./internal/openmatches/ -count=1`
- [ ] **Step 3: Implement** `decide.go` with the signatures above; no clock, no I/O, no imports beyond `internal/match`, `cmp`, `slices`, `time`.
- [ ] **Step 4: Run, expect PASS:** `$NIX go test -race ./internal/openmatches/ -count=1` and `$NIX go vet ./internal/openmatches/`
- [ ] **Step 5: Commit** `feat(match): the decision that keeps rounds of a game waiting`

### Task 2: the `openMatches` field

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (`GameSpec`, its helpers next to `LifetimeSeconds`; the `MatchesSpec.Games` doc that lists the fields which restart nothing)
- Test: `api/v1alpha1/servergroup_envtest_test.go` (beside `TestRejoinSecondsDefaultsToSixty`)
- Generated: `config/crd/bases/spawnery.cloud_servergroups.yaml`, `charts/spawnery/templates/crds.yaml`, `api/v1alpha1/zz_generated.deepcopy.go`, `docs/reference/crds.md`

**Interfaces:**
- Produces: `GameSpec.OpenMatches *int32` (`json:"openMatches,omitempty"`, `+kubebuilder:default=1`, `Minimum=0`, `Maximum=16`, `+optional`), doc saying how many rounds of the game the operator keeps waiting for players, that 0 leaves starting to `startMatch`, and that lowering it ends only empty rounds the operator started. `func (g *GameSpec) WaitingMatches() int32` (1 when nil). `openMatches` joins `maxPlayers, maxMatches, maxSeconds, rejoinSeconds` in the `Games` doc as a change that restarts nothing.

- [ ] **Step 1: Failing tests.** `TestOpenMatchesDefaultsToOne` (a group created without it reads back 1), `TestOpenMatchesIsBounded` (-1 and 17 refused, 0 and 16 accepted), and a plain unit test `TestWaitingMatchesAppliesTheDefault` (nil → 1, 0 → 0).
- [ ] **Step 2: Run, expect FAIL:** `$NIX go test -p 1 ./api/... -run 'OpenMatches|WaitingMatches' -count=1`
- [ ] **Step 3: Implement;** `$NIX make manifests generate`.
- [ ] **Step 4: Run, expect PASS:** the same command; then `$NIX go test -p 1 ./internal/podspec/ -run Golden -count=1` (hash goldens unchanged, no `-update`) and `$NIX go vet ./...`.
- [ ] **Step 5: Commit** `feat(api): games[].openMatches, rounds kept waiting per game`

### Task 3: the keeper starts rounds

**Files:**
- Create: `internal/agentserver/keepopen.go`, `internal/agentserver/keepopen_test.go`
- Modify: `internal/agentserver/matches.go` (split placement out of `answerStartMatch`), `internal/agentserver/seats.go` (the server filter of `seatInGame` becomes a shared predicate), `internal/agentserver/matchreport.go` (`recordMatchReport` calls `s.matchesChanged`, not `s.opts.MatchesChanged`), `internal/agentserver/server.go` (`New` builds the keeper), `cmd/spawnery-operator/main.go`

**Interfaces:**
- Consumes: Task 1's `openmatches` API; Task 2's `GameSpec.WaitingMatches()`.
- Produces:

```go
type placeResult int // placed, placeAwaitingReports, placeGameFull, placeNoServer, placeAllRefused, placeUnreadable

// The body of answerStartMatch from netstate.Build to the end of the tries loop.
func (s *Server) placeMatch(ctx context.Context, logger logr.Logger, namespace string,
	group *spawneryv1alpha1.ServerGroup, game *spawneryv1alpha1.GameSpec,
	attributes map[string]string) (match.Match, placeResult)

// The candidate filter of answerStartMatch; free places are the sum of perServer minus Matches.
func (s *Server) placeCandidates(state *agentpb.NetworkState, leaving map[string]bool,
	group *spawneryv1alpha1.ServerGroup, game *spawneryv1alpha1.GameSpec) []placeCandidate

// seatInGame's server check: the picture's server with this pod, registered, door open, not leaving.
func joinable(state *agentpb.NetworkState, leaving map[string]bool, m match.Match) bool

type Keeper struct{ /* *Server, mutex, per-(namespace, game) openmatches.State and Seen, dirty namespaces, wake channel, WaitGroup */ }

func (s *Server) Keeper() *Keeper
func (k *Keeper) Start(ctx context.Context) error
func (k *Keeper) NeedLeaderElection() bool // true
func (k *Keeper) Seen(namespace, game string) (openmatches.Seen, bool)
func (k *Keeper) poke(namespace string)            // never blocks
func (k *Keeper) look(ctx context.Context, namespace string)
func (k *Keeper) wait()                            // tests: until every start look began has returned
```

`openmatches.Seen` is added to `internal/openmatches` in this task: `type Seen struct { Group string; OpenMatches, Waiting int32; Short Why }`.

Behaviour:
- `answerStartMatch` keeps its request checks (registry nil, group list, `gameOwner`, attributes) and maps each `placeResult` to exactly today's refusal, counter label and message. Every existing test in `matches_test.go` passes unchanged: that is the refactor's proof.
- `s.matchesChanged(ns)` calls `opts.MatchesChanged` (as now) and `k.poke(ns)`.
- `Start` runs one goroutine: on a poke it looks at the dirty namespaces; on a timer it lists every `ServerGroup` in the cluster (cached reader, no namespace), looks at each namespace holding a group with `spec.matches`, and drops remembered state of games no longer owned. The timer is `Tick`, or the smallest `Decision.Again` of the last looks if sooner.
- `look(ns)`: list the namespace's groups; `match.Owners`; build the picture with `netstate.ForProxies` and `leavingServers` once; for each owned game build `[]openmatches.Round` from `Matches.Matches(ns)` (Since zero until Task 5) and `openmatches.Game` (`OpenMatches` from `WaitingMatches()`, `MaxMatches`, `Live`, `FreePlaces` from `placeCandidates`, `AwaitingReports` from `s.awaitingReports`), call `Decide` under the keeper's mutex, store `Seen`, and on `Start` run `placeMatch(…, map[string]string{openmatches.Marker: openmatches.MarkerValue})` in a goroutine whose result goes through `Answered` (`placed`→`Started`, `placeNoServer`→`NoServer`, `placeAllRefused`→`AllRefused`, `placeGameFull`→`GameFull`, the rest→`Held`) and then `poke(ns)`. A failed list or picture skips the namespace until the next poke or tick.
- `main.go`: `mgr.Add(agentServer.Keeper())` after `mgr.Add(agentServer)`. `MatchesChanged` stays `statePush.MatchesChanged`.

- [ ] **Step 1: Failing tests** in `keepopen_test.go`, on `newStartRig` (its `answer`, `sentTo`, `host`, `clock`), calling `look` and `wait` directly. Each asserts the `StartMatch` orders sent and their `Attributes`:
  - `TestAKeptGameGetsARoundWithoutAStartMatch`: one hosting server, `openMatches` unset → one order whose attributes are exactly `{"spawnery.cloud/kept-open": "true"}`; the registry holds one `skyduel` match.
  - `TestAWaitingRoundBringsNoSecond`: a second `look` after the first was accepted sends nothing.
  - `TestARunningRoundBringsTheNext` and `TestAFullOpenRoundBringsTheNext` (Open with 12 of 12 players).
  - `TestAPluginsOwnOpenRoundCounts` (Review Focus 5): an unmarked Open round with a free seat → nothing sent.
  - `TestOneStartPerGameInFlight`: replies withheld; three looks → one order.
  - `TestARefusedStartBacksTheGameOff`: every server answers `NO_HOST`; a look at +5 s sends nothing, at +10 s one round of orders, refused again, next at +20 s.
  - `TestAFreedPlaceEndsTheBackoff` (Review Focus 4): `perServer: 1`, the server holds a running match → no candidate, backoff; a report without that match → the next look orders at once.
  - `TestMaxMatchesCapsTheKeptRounds`, `TestOpenMatchesZeroStartsNothing`, `TestAConflictingGroupStartsNothing` (the older group owns `skyduel` with `openMatches: 0`, the younger lists it with 2 → no order to anyone).
  - `TestNoStartDuringTheRestartGrace`: agents serving under `ReconnectGrace`, one Ready server unreported → nothing; after its report → one order.
  - `TestARoundOnAClosedOrLeavingServerIsNotWaiting`: the round's server closes its door → the next order goes to the other server. `TestAnOutdatedServersRoundCountsAsWaiting`.
  - `TestAReportWakesTheKeeper`: `Start` with a cancelable context; after the first round is accepted, a match report setting it `RUNNING` through `recordMatchReport` → a second order within 2 s (well under `Tick`).
  - `TestTheKeeperRunsOnlyOnTheLeader`: `NeedLeaderElection()` is true.
  - `TestSeenCountsTheWaitingRounds`: `Seen("ns", "skyduel")` gives the group, `OpenMatches` 1 and `Waiting` 1.
- [ ] **Step 2: Run, expect FAIL:** `$NIX go test -p 1 ./internal/agentserver/ -run 'Keep|Kept|Waiting|Wakes|Leader|Seen|Backs|Freed|Caps|Conflicting|Grace|Outdated|Plugins|Brings|InFlight' -count=1`
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS:** `$NIX go test -race -p 1 ./internal/agentserver/ ./internal/openmatches/ -count=1`, `$NIX go test -p 1 ./cmd/... -count=1`, `$NIX go vet ./...`, `$NIX make lint`.
- [ ] **Step 5: Commit** `feat(match): the operator keeps rounds of a game waiting`

### Task 4: the reserved prefix

**Files:**
- Modify: `internal/agentserver/matches.go` (`answerStartMatch`), `internal/agentserver/matches_test.go`, `internal/agentserver/matchreport_test.go`
- Modify (javadoc only): `agent/api/src/main/java/cloud/spawnery/agent/api/SpawneryApi.java` (`startMatch`'s refusal list and `@param attributes`), `agent/api/src/main/java/cloud/spawnery/agent/api/MatchInfo.java` (`@param attributes`: the marker on a round the operator started)

**Interfaces:**
- Consumes: `openmatches.ReservedPrefix`, `openmatches.Marker`.
- Produces: `func reservedAttributeRefusal(attributes map[string]string) (string, bool)` in `matches.go`, called by `answerStartMatch` right after `matchAttributesRefusal`, never by `matchReportFrom` (the two share `matchAttributesRefusal`, and every report of a kept round carries the marker). A key starting with `spawnery.cloud/` (case as written) is refused with `RequestError_REFUSED`, counter label `bad_attributes`, and a message naming the key and saying the prefix is the operator's.

- [ ] **Step 1: Failing tests.** `TestAStartNamingAReservedKeyIsRefused` (both `spawnery.cloud/kept-open` and `spawnery.cloud/x`; no order sent; `spawnery_match_starts_refused_total{reason="bad_attributes"}` up by one each); `TestAStartWithAKeyThatOnlyLooksAlikeIsPlaced` (`spawnery.cloudy/x`, `x/spawnery.cloud/`); `TestAReportCarryingTheMarkerIsStored` in `matchreport_test.go`.
- [ ] **Step 2: Run, expect FAIL:** `$NIX go test -p 1 ./internal/agentserver/ -run 'Reserved|LooksAlike|CarryingTheMarker' -count=1`
- [ ] **Step 3: Implement;** write the javadoc.
- [ ] **Step 4: Run, expect PASS:** the same, then `$NIX go test -race -p 1 ./internal/agentserver/ -count=1`, `$NIX make agent` (javadoc compiles, JUnit suites green), `$NIX make lint`.
- [ ] **Step 5: Commit** `feat(match): spawnery.cloud/ attributes are the operator's`

### Task 5: surplus and a host that does not open

**Files:**
- Modify: `internal/match/registry.go` and `registry_test.go` (`Match.Since`, `EndSurplus`, `EndStanding`, `Observers`), `internal/agentserver/keepopen.go` and `keepopen_test.go`, `internal/agentserver/matches.go` (split `answerEndMatch`), `internal/agentserver/seats.go` (`seatInGame` passes over a match with an end standing), `internal/matchevents/observer.go`, `internal/matchevents/metrics.go` and their tests, `cmd/spawnery-operator/main.go`, `proto/spawnery/agent/v1alpha1/agent.proto` (the comment on `CloudEvent.reason`), `agent/api/src/main/java/cloud/spawnery/agent/api/CloudEventInfo.java` (javadoc), generated `internal/agentpb/`, `agent/common/src/proto/java/`, `docs/reference/metrics-and-alerts.md`

**Interfaces:**
- Produces in `internal/match`:
  - `EndSurplus EndReason = "surplus"`.
  - `Match.Since time.Time`: when this registry first held the match, its `Reserve` or the report that brought it. `Report` keeps a held match's `Since`; `equals` ignores it.
  - `func (r *Registry) EndStanding(id string) bool`: an end mark of any reason stands.
  - `type Observers []Observer`, an `Observer` that hands each call to every element in order.
- Produces in `internal/agentserver`:

```go
type endResult int // ended, endUnknown, endNotSent, endNoAnswer, endRefused
// answerEndMatch from Ending to the outcome switch; the mark, Release, Revoke and Unmark as today, for reason.
func (s *Server) endMatch(ctx context.Context, logger logr.Logger, m match.Match, reason match.EndReason) (endResult, *agentpb.MatchOutcome)
func (k *Keeper) MatchStarted(m match.Match)
func (k *Keeper) MatchEnded(m match.Match, reason match.EndReason)
```

Behaviour:
- `answerEndMatch` maps `endResult` to exactly today's answers; its tests pass unchanged.
- `look` fills `Round.Since` and `Round.Ending` (ids whose surplus end is in flight). For each id in `Decision.Surplus` a goroutine: `Ending(id, EndSurplus)` first, then `Find`; if the round now has a seat, is no longer waiting, or is gone, `Unmark(id, EndSurplus)` and stop; else `endMatch(…, EndSurplus)` without a second mark. Its id stays in the in-flight set until `endMatch` returns.
- `seatInGame` skips a match for which `EndStanding` is true.
- `MatchEnded` with `reason == EndFinished`, `m.State == match.Starting` and the marker: under the keeper's mutex `NotOpened` on that game's state, queue a Warning event for the next look, `poke`. Every other reason (surplus, by request, retired, server lost) leaves the backoff alone. `MatchStarted` does nothing.
- The next `look` records the queued event on the owning `ServerGroup` with `s.opts.Recorder` (nil records nothing): type Warning, reason `MatchNotOpened`, action `KeepOpen`, note `match skyduel-3 was still starting when its server ended it; the operator starts the next round of skyduel in 2m0s` (the name, game and wait filled in).
- `main.go`: `matches.Observe(match.Observers{matchevents.Observer{…}, agentServer.Keeper()})`, moved after `agentserver.New`.
- `matchevents`: `endActions[match.EndSurplus] = "EndMatchSurplus"`; `Ended`'s help lists `surplus`, and its series is created at init with the other four.
- `agent.proto`: the `CloudEvent.reason` comment lists `finished, ended by request, server lost, retired or surplus`; `$NIX make proto`. `CloudEventInfo`'s javadoc of `reason` gains `{@code surplus}`.

- [ ] **Step 1: Failing tests.**
  - `internal/match`: `TestSinceIsWhenTheRegistryFirstHeldIt` (a reservation at t0 confirmed and reported at t1 keeps t0; a match adopted by a report at t2 has t2); `TestEndStandingSeesAnyMark`; `TestObserversHearEveryCallInOrder`; `TestASurplusMarkEndsAsSurplus` (`Ending(id, EndSurplus)`, then a report without it → `MatchEnded` with `surplus`).
  - `internal/agentserver`: `TestLoweringOpenMatchesEndsTheEmptyMarkedRounds` (two marked empty waiting rounds, `openMatches: 0` → two `EndMatch` orders; once answered, the observer heard `surplus` twice); `TestASurplusEndsTheNewestFirst`; `TestASeatedOrUnmarkedRoundIsNeverSurplus`; `TestARoundSeatedBeforeItsEndIsKept` (Review Focus 1: the round's `Players` gain one between `Decide` and the goroutine → no `EndMatch`, mark gone); `TestTargetGamePassesOverARoundBeingEnded`; `TestALateReportAfterTheGraceEndsTheSurplus` (Review Focus 2: three marked empty rounds after a restart, `openMatches: 1` → no `EndMatch` during the grace, two after, no `StartMatch`); `TestAMarkedRoundEndedStillStartingBacksTheGameOff` (Review Focus 3: marked `STARTING` round, report without it → no order at +30 s, one at +60 s; again → the next only after 2 min; one Warning `MatchNotOpened` per end on the group in the rig's recorder); `TestAnOpenedMarkedRoundResetsTheHostBackoff`; `TestOnlyAFinishedStartingRoundBacksOff` (surplus, by request, retired, server lost → no backoff). The existing `answerEndMatch` tests pass unchanged.
  - `internal/matchevents`: `TestEveryEndIsNormalWithAnActionForItsReason` gains `surplus: "EndMatchSurplus"`; the init series test lists five reasons.
- [ ] **Step 2: Run, expect FAIL:** `$NIX go test -race ./internal/match/ -count=1` and `$NIX go test -p 1 ./internal/agentserver/ ./internal/matchevents/ -run 'Surplus|Since|Standing|Observers|Seated|BeingEnded|LateReport|StillStarting|HostBackoff|FinishedStarting|EveryEnd' -count=1`
- [ ] **Step 3: Implement;** `$NIX make proto`, `$NIX make manifests`.
- [ ] **Step 4: Run, expect PASS:** `$NIX go test -race ./internal/match/ ./internal/openmatches/ -count=1`, `$NIX go test -p 1 ./internal/agentserver/ ./internal/matchevents/ ./internal/controller/ ./cmd/... -count=1`, `$NIX go test ./internal/agentpb/ -run TestTheWireFormatMatchesTheGolden -count=1` (green without `-update`), `$NIX make agent`, `$NIX make metrics-docs-test`, `$NIX go vet ./...`, `$NIX make lint`.
- [ ] **Step 5: Commit** `feat(match): surplus rounds end, and a host that never opens is waited for`; the body says the proto moved by a comment only and the golden did not.

### Task 6: what can be seen

**Files:**
- Modify: `api/v1alpha1/servergroup_types.go` (`ServerGroupStatus.Games`, `GameStatus`), `api/v1alpha1/common_types.go` (condition and reasons), `internal/controller/matchview.go` and `matchview_test.go`, `internal/controller/servergroup_controller.go` (status write, beside `reportGamesHosted`), `internal/controller/setup.go` (`Options.OpenMatches`, passed to `ServerGroupReconciler`), `internal/agentserver/metrics.go`, `internal/agentserver/keepopen.go`, `internal/matchevents/observer.go`, `cmd/spawnery-operator/main.go`, and tests
- Generated: CRDs, chart, deepcopy, `docs/reference/crds.md`, `docs/reference/metrics-and-alerts.md`

**Interfaces:**
- Consumes: `Keeper.Seen`, `openmatches.Seen`, `openmatches.Why`.
- Produces:
  - `type GameStatus struct { Name string; OpenMatches int32; Waiting int32 }` (`name`, `openMatches`, `waiting`), `ServerGroupStatus.Games []GameStatus` (`+listType=map`, `+listMapKey=name`, `+optional`): one entry per game of `spec.matches.games`, in spec order; `waiting` from the keeper, 0 for a game it has not seen or that another group owns; absent on a group without `spec.matches`.
  - `ConditionMatchesWaiting = "MatchesWaiting"`; reasons `ReasonWaitingAsAsked = "AsAsked"`, `ReasonNoFreePlace = "NoFreePlace"`, `ReasonMaxMatchesReached = "MaxMatchesReached"`, `ReasonAllRefused = "AllRefused"`, `ReasonHostNotOpening = "HostNotOpening"` (the `openmatches.Why` strings). `False` while a game of the group has a non-empty `Seen.Short`, with the reason of the first such game in spec order and a message naming each, sorted, as `skyduel has 0 of 1 waiting: no server has a free match place`; `True` with `AsAsked` otherwise; absent when the group has no `spec.matches` or no game with `openMatches > 0`.
  - `controller.Options.OpenMatches OpenMatchesView` with `type OpenMatchesView interface { Seen(namespace, game string) (openmatches.Seen, bool) }`; nil gives `waiting` 0 and no condition. `main.go` passes `agentServer.Keeper()`.
  - `agentserver.MatchesKeptOpen`: counter `spawnery_matches_kept_open_total{namespace,game}`, one per round the keeper started (a `placed` result), registered through `leaderonly.Wrap` with the others; `startMatch` requests do not move it.
  - `matchevents.Observer.MatchStarted`: a match carrying the marker gets the note `match skyduel-2 of skyduel started to keep a round waiting`; an unmarked one keeps `match skyduel-2 of skyduel started`.

- [ ] **Step 1: Failing tests.** `matchview_test.go`: `TestTheGroupListsEachGameWithItsWaitingRounds` (a fake view; two games; a lost game reads 0; a plain group has no list); `TestMatchesWaitingFollowsTheKeepersShortReason` (no short game → True; `skyduel` short with `HostNotOpening` → False, that reason, the message; two short games → the first in spec order, both named); `TestMatchesWaitingIsAbsentWithoutAGameKeptOpen`. `keepopen_test.go`: `TestAKeptStartIsCounted` (counter for `ns`/`skyduel` up by one per keeper start, unchanged by `askStartMatch`); `TestSeenTurnsShortAfterSixtySeconds` (Review Focus 4: every server at `perServer`, `Short` empty at +60 s and `NoFreePlace` at +61 s; every try refused, `AllRefused` at +61 s). `observer_test.go`: `TestAKeptRoundsStartSaysSo`.
- [ ] **Step 2: Run, expect FAIL:** `$NIX go test -p 1 ./internal/controller/ ./internal/agentserver/ ./internal/matchevents/ -run 'GamesWith|MatchesWaiting|KeptStart|TurnsShort|KeptRounds' -count=1`
- [ ] **Step 3: Implement;** `$NIX make manifests generate`.
- [ ] **Step 4: Run, expect PASS:** `$NIX go test -p 1 ./api/... ./internal/controller/ ./internal/agentserver/ ./internal/matchevents/ ./cmd/... -count=1`, `$NIX go test -p 1 ./internal/podspec/ -run Golden -count=1`, `$NIX go test -p 1 ./internal/rbacaudit/ -count=1`, `$NIX make metrics-docs-test`, `$NIX go vet ./...`, `$NIX make lint`.
- [ ] **Step 5: Commit** `feat(controller): a match group shows the rounds kept waiting per game`

### Task 7: the stand-in sets a round running, and the e2e

**Files:**
- Modify: `hack/match-standin/cloud/spawnery/standin/match/MatchStandIn.java` (a verb `running <match id>` and the description line), `test/e2e/manifests/matches.yaml`, `test/e2e/manifests/matches-canvas.yaml`, `test/e2e/manifests/matches-luckperms.yaml`, `hack/e2e-matches.sh` (`MATCHES_TESTS`)
- Create: `test/e2e/matches_kept_open_test.go`

**Interfaces:**
- Consumes: the marker, `status.games`, the `surplus` reason; e2e helpers `applyMatches`, `patchMatchGroup`, `networkPicture`, `serverConsoleIn`, `seatByGame`/held joins as `TestMatchesIsolateWorlds` uses them, `matchEvent`, `endEveryMatch`, `eventually`.
- Produces: stand-in verb `standin running <id>`: finds the `Match` in `arenas` whose `info().id()` is the argument, calls `running()`, logs `running match=<id>`, or `running match=<id> unknown`.

Every game in the three manifests gets `openMatches: 0`: each existing test counts matches exactly (`consoleStart` fails on two matches in the picture), and the stand-in hosts `skyduel` and `sprint` everywhere.

- [ ] **Step 1: Write `TestMatchesKeptOpen`.** Patch `skyduel` to `openMatches: 1` and `maxPlayers: 1`; `t.Cleanup` sets both back (0 and 4) and calls `endEveryMatch`. Then:
  1. Within 2 min the picture holds exactly one `skyduel` match, its attributes include `spawnery.cloud/kept-open: "true"`, it reaches `OPEN`, and the group's `status.games` lists `skyduel` with `openMatches` 1, `waiting` 1. A `MatchStarted` event with the note `… started to keep a round waiting` exists.
  2. `serverConsoleIn(<its server>, "standin running <id>")` → the picture shows it `RUNNING` and a second marked `skyduel` match appears.
  3. Seat one held join by game into the second (it is full at 1 of 1, the plugin does not call `running`) → a third marked match appears; still exactly one waiting.
  4. Patch `openMatches: 0` → the third, empty, ends; a `MatchEnded` event whose note ends in `ended: surplus` names it; the running and the full round stay listed.
- [ ] **Step 2: Add it to `MATCHES_TESTS` in `hack/e2e-matches.sh`;** the canvas and luckperms lists stay as they are.
- [ ] **Step 3: Run** `$NIX go vet -tags e2e ./test/e2e/` and `$NIX make lint` (PASS); then run on `dev` via `make e2e-matches`. Expected: `TestMatchesKeptOpen` and every test already in the list PASS. Do not claim a run that was not made: the report shows the `--- PASS` lines, or says what failed.
- [ ] **Step 4: Commit** `test(e2e): rounds the operator keeps waiting` (manifests, script, test and stand-in together).

### Task 8: the pages

**Files:**
- Modify: `docs/guides/matches.md`, `docs/guides/monitoring.md` (only if it lists match metrics or conditions), `docs/guides/scaling-and-boosts.md` (one sentence at the `spareMatches` formula: a waiting round takes a place), `docs/plugin-api/what-a-plugin-can-do.md` (the end reasons list near "Hearing what happened", `startMatch`'s attributes, the marker on `MatchInfo.attributes()`), `docs/reference/known-issues.md` only for a gap a task could not close

- [ ] **Step 1: Write**, each sentence checked against the code as committed:
  - In `matches.md`, a section "Rounds kept waiting" after "Sizing": the field with the spec's YAML (`skyduel`, `openMatches: 1`); what counts as waiting (§4); that the default is 1 and a group without a plugin that starts rounds now holds one per game; that a plugin's own open rounds count; the marker and the reserved prefix; the 10 s look, the two backoffs and the restart grace; surplus and what is never ended; the sizing example of spec §6 with `spareMatches: 1` against `0`, the trade-off stated; the host plugin's part (spec §8): `open()` when it can take players, `running()` when the round begins, and that a round kept joinable to the end gets "the next round when this one is full".
  - Update "The group's status" (the `games` list, `MatchesWaiting` and its reasons), "Events" (`surplus` / `EndMatchSurplus` in the reasons table, the start note of a kept round, `MatchNotOpened`), "Metrics and what to alert on" (`spawnery_matches_kept_open_total`, `surplus` in `spawnery_matches_ended_total`; an alert idea: `MatchesWaiting` False, or `MatchNotOpened` events).
- [ ] **Step 2: Run** `$NIX hack/docs-length.sh`, `nix --extra-experimental-features 'nix-command flakes' build <worktree>#docs-site --no-link -L`, and `$NIX make manifests generate` leaving no diff. Expected: PASS.
- [ ] **Step 3: Commit** `docs(guides): rounds the operator keeps waiting`

The final report also lists the release-note points for 0.42.0 (minor), which the release task writes: `games[].openMatches` (default 1) and what it does; a group created on 0.41.x starts holding one waiting round per game after the upgrade, and `openMatches: 0` keeps the old behaviour; `startMatch` refuses attribute keys starting with `spawnery.cloud/`; the end reason `surplus`; `status.games`, the condition `MatchesWaiting`, the event `MatchNotOpened`, the counter `spawnery_matches_kept_open_total`; no wire change (one proto comment), and `agent/api` changed in javadoc only.
