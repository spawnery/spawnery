# Matches Known Issues Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close the entries about matches in `docs/reference/known-issues.md` that code can close, before the six stages are released together.

**Architecture:** No new mechanism. Each task removes one or more entries by finishing what a stage left open: the registry's end marks become owned and a forgotten pod stays forgotten; the match events carry their reason and their match as fields; a group says when no server hosts a game it lists; the way out reads the proxies' fallback groups; the agent keeps `/me`, team messages and shutdown quit lines inside a match. Entries that need real clients, or that describe how Kubernetes or another plugin behaves, stay.

**Tech Stack:** Go (internal/match, agentserver, matchevents, controller, agent, netstate), protobuf, Kotlin (agent/api, agent/common, agent/paper), the kind e2e of `hack/e2e-matches.sh`.

**Spec:** `docs/superpowers/specs/2026-12-11-matches-design.md`. The entries themselves are the requirements: `docs/reference/known-issues.md`, the headings named in each task.

## Global Constraints

- Wire: additions only; no number reused, no type changed. The wire golden moves and is updated deliberately (`nix develop -c go test ./internal/agentpb -run TestTheWireFormatMatchesTheGolden -update`), and each commit that moves it says by which fields.
- Public records in `agent/api` keep their old constructors (`RecordCompatibilityTest`).
- The pod hash goldens do not move. A group without `spec.matches` behaves and reports as before.
- End reasons stay exactly `finished`, `ended by request`, `server lost`, `retired`; event kinds stay `MatchStarted` and `MatchEnded`; the message texts stay as they are.
- No version bump, no release. Field docs name no version.
- Code tasks do not edit `docs/reference/known-issues.md` or `docs/guides/matches.md`: they are built in parallel worktrees, and Task 6 rewrites both pages from the code. Generated pages (`docs/reference/crds.md`, `docs/reference/metrics-and-alerts.md`) are committed by the task that changes their source.
- Commits: Conventional Commits with a scope, body wrapped at 72 columns, no attribution line of any kind and no mention of an AI tool anywhere. Commit with `git commit -- <paths>`.
- Public texts use invented examples only (games `skyduel`, `tower`; "a network", "a consumer").
- Comments: none unless a reader could not derive it from the code beside it in ten seconds; one line then. No comment tells the story of a fix.
- Generated files are committed: after API types, markers, metrics or the proto change run `nix develop -c make manifests generate proto`.
- Nix builds read the git index: `git add` new files before `nix develop -c make agent`.
- On this machine envtest packages run with `-p 1`; large scratch data goes to `~/.cache/scratch/<topic>`, never `/tmp`.
- Use `codegraph explore "<symbols or question>"` (on PATH) before grep or reading files.

## Review Focus

1. Two end requests for one match in flight, the first fails to reach the server: the second's mark still stands, and the match that then ends reads `ended by request`. (Task 1)
2. A pod that is gone and forgotten sends one more report through a stream that outlived it: nothing is adopted, nothing ends twice, and its matches are told to end. A new pod of the same server name is not affected. (Task 1)
3. An agent of the previous release under this operator, and the reverse: events without the new fields still read, a picture without fallback groups keeps today's way out. (Tasks 2, 5)
4. A group whose host plugin failed to load on every server: the condition says which games nobody hosts, and it clears when one server hosts them; a group still starting, with no report yet, is not blamed. (Task 3)
5. `/me` typed by a player in the holding world, by a seated player, and from the console: nobody outside the sender's match reads it, and the console's `/say` is untouched. (Task 4)

---

### Task 1: the registry's end marks and a forgotten pod

Closes "An end that never reached the server can read `ended by request`", "`server lost` can be recorded twice for one match" and "A start one server refused is not counted when another takes it".

**Files:** `internal/match/registry.go` and tests; `internal/agentserver/{matches.go,retire.go,matchreport.go,metrics.go}` and tests; `internal/controller/orphan.go` only if a signature forces it. Generated: `docs/reference/metrics-and-alerts.md`.

**Interfaces:**
- `Ending(id, reason)` counts its callers: a mark holds a reason and how many orders stand behind it; a second `Ending` with the same reason adds one, with another reason it changes nothing (the first reason wins, as now). New `func (r *Registry) Unmark(id string, reason EndReason)` takes one away when the reason matches and removes the mark at zero.
- `answerEndMatch` calls `Unmark(id, EndRequested)` when the order could not be sent and when the server refuses for anything but an unknown match. A timeout keeps the mark: the server may still act on the order. `EndMatchesOn` does the same with `EndRetired` for an order that could not be sent.
- A forgotten pod stays forgotten: `Forget(podUID)` remembers the UID, and a later `Report` of that UID adopts nothing and returns every match it lists as to be ended. A pod UID never comes back, so the memory is bounded by time (an hour) and by count (4096, oldest first), both as named constants with a one-line reason. `recordMatchReport`'s own `Forget` after the report stays as the second line of defence. `Reported` keeps its meaning for a pod that was never forgotten.
- New counter `agentserver.MatchOrdersRefused` (`spawnery_match_orders_refused_total{reason}`), one per start order a single server did not take, with reasons `low_heap`, `shutting_down`, `no_host`, `no_answer`, `not_sent`, and `other`; series created at init. It counts whether or not another server then takes the match.

- [ ] **Step 1: Failing tests.** `internal/match`: `two marks by request, one withdrawn, still by request` (Review Focus 1); `a withdrawn mark leaves the next end finished`; `a mark of another reason is not withdrawn by the wrong reason`; `a forgotten pod's report adopts nothing and is told to end what it lists` (Review Focus 2); `a new pod of the same server name reports normally`; `the forgotten pods are bounded`. `internal/agentserver`: an end order that cannot be sent leaves the match's later end `finished`; a refused end likewise; a timed-out end keeps `ended by request`; one test per order refusal reason reading the counter; the init series pinned in `TestMain` as the other two counters are.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement;** `nix develop -c make manifests`.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/match/ -count=1`, `nix develop -c go test -p 1 ./internal/agentserver/ ./internal/controller/ ./internal/netstatus/ -count=1`, `nix develop -c go vet ./...`, `nix develop -c make lint`, `nix develop -c make metrics-docs-test`. Expected: PASS.
- [ ] **Step 5: Commit** (`fix(match): end marks are owned, and a forgotten pod stays forgotten`).

### Task 2: the reason and the match as fields of a cloud event

Closes "A match's end reason is text at the end of a message", the merging half of "Match events show in chat at `verbose` only" and "`kubectl get events` does not list matches".

**Files:** `proto/spawnery/agent/v1alpha1/agent.proto` (`CloudEvent`), generated Go and Java, the wire golden; `internal/matchevents/{observer.go,observer_test.go}`; `cmd/spawnery-operator/main.go`; `agent/api/src/main/java/cloud/spawnery/agent/api/CloudEventInfo.java` and `RecordCompatibilityTest.java`; `agent/common/src/main/kotlin/cloud/spawnery/agent/{CloudEvents.kt,CloudFeed.kt}` and tests; `docs/plugin-api/what-a-plugin-can-do.md` ("Hearing what happened" and "What is not here yet" only).

**Interfaces:**
- Proto: `CloudEvent` gains `string reason = 6` (for `MatchEnded` one of the four end reasons; empty for every other event) and `string match = 7` (the match's id for `MatchStarted` and `MatchEnded`; empty otherwise).
- `CloudEventInfo` gains `String reason, String match` as its last components, never null, with the five-argument constructor kept as an overload passing two empty strings.
- The observer no longer relies on `cloudevent.Recorder` to derive the cloud event, because the recorder's path carries only kind and note. It takes `Recorder events.EventRecorder` (plain: the Kubernetes event as today, same object, type, reason, action and note) and `Sink` (the fanout's publish function or interface, as `cloudevent.Recorder` uses it) and publishes the cloud event itself with kind, subject, group, message exactly as `cloudevent.Derive` would give them for that object, plus the two fields. Privacy for an on-demand group follows `cloudevent.Private`. `main.go` passes `mgr.GetEventRecorder("matches")` and the fanout.
- Feed: at the verbose level, events of kind `MatchStarted` and `MatchEnded` are not merged with one another; each prints its own line with its message. Their level stays verbose.
- One Kubernetes event per match (closes "`kubectl get events` does not list matches"): the event names the match as its `related` object, a `corev1.ObjectReference{Kind: "Match", Namespace, Name: <match name>, UID: <match id>}`, which is part of the key client-go folds on, so a start and an end of two matches no longer share a series. Check in client-go's `reference.GetReference` that a reference is taken as it is, and in the events API that a related object need not exist. Actions, reasons, type and notes stay. A test pins that two ends on one server carry two different related references.

- [ ] **Step 1: Failing tests.** Observer: the published cloud event for a start and for each end reason has kind, subject, group, message, `reason` and `match` as specified, on the Server and, with the Server gone, on the ServerGroup; the Kubernetes event is unchanged; with both objects gone nothing is published and the counter moves; a private group's event is published as private. Kotlin: `CloudEvents` maps both fields; an event from an operator that does not send them reads empty strings; `RecordCompatibilityTest` keeps the five-argument constructor; `CloudFeedTest`: two `MatchEnded` of one server in one second are two lines with their own messages, and other kinds merge as before.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement;** `nix develop -c make proto`; update the golden; `git add` generated files.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/matchevents/ ./internal/cloudevent/ ./internal/agentpb/ -count=1`, `nix develop -c go test -p 1 ./cmd/... -count=1`, `nix develop -c go vet ./...`, `nix develop -c make agent`, `nix develop -c make lint`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(agent): a match event carries its reason and its match`), saying the golden moved by two added fields.

### Task 3: a group says when nobody hosts its games, and a reconnecting host is not judged early

Closes "A match group does not say which rule grew it, or that no plugin hosts its games" and "A match host can be judged on its player report before its match report".

**Files:** `api/v1alpha1/servergroup_types.go` (a condition type constant and its doc), `internal/controller/{servergroup_controller.go,matchview.go,scaling.go}` and tests, `internal/agent` (the registry of sessions) and tests, `internal/agentserver` only where a session's start is recorded. Generated: CRDs, chart, `docs/reference/crds.md` if a doc comment changes.

**Interfaces:**
- New condition on a group that hosts matches, `GamesHosted`: `False` with reason `NoHost` and a message naming, sorted, every game of `spec.matches.games` that no Ready, registered server of the group lists in its last match report, counted only over servers that have reported; `True` with reason `Hosted` otherwise; absent on a group without `spec.matches`, and `Unknown` with reason `AwaitingReports` while no Ready server has reported yet. A Warning event `GamesNotHosted` on the transition to `False`, once, in the pattern the reconciler uses for `ScalingLimited`. The sizing does not change.
- `ScalingLimited`'s messages name the rule that is short: slots (`spareSlots`), match places (`spareMatches`), or both, each with its own number. The condition's type and reasons stay.
- Which rule grew the group: when a scale-up is decided, the existing scale event's note says which rule asked for it (slots, match places, the floor), from the facts `DecideSize` already has.
- The agent registry records when a pod's current session began. `readMatches` holds a host as unreported (its matches unknown) until it has sent a match report in its current session or one report interval has passed since that session began, in addition to today's wait after an operator start. The interval is the constant the agents report on; name it once.

- [ ] **Step 1: Failing tests.** Controller: Review Focus 4 as four cases (nobody hosts `tower`; one server hosts it; no report yet; a plain group has no such condition); `ScalingLimited`'s three messages; the scale event's note for each rule; a retiring host whose agent reconnected and has sent only its player report is held (`Retiring`, not `Terminating`) for the interval and released after it or at its match report.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement;** `nix develop -c make manifests generate`.
- [ ] **Step 4: Run** `nix develop -c go test -p 1 ./api/... ./internal/agent/ ./internal/controller/ ./internal/agentserver/ -count=1`, `nix develop -c go vet ./...`, `nix develop -c make lint`. Expected: PASS, the sizing table tests unchanged.
- [ ] **Step 5: Commit** (`feat(controller): a match group says when nobody hosts its games`), and a second commit for the reconnect hold if it reads better apart.

### Task 4: what the agent still lets through on a match host

Closes "`/me` and a few other paths reach players of every match" (for `/me` and team messages), "Quit messages reach every match while a match host shuts down" and "The holding world's spawn is read once".

**Files:** `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/{MatchChat.kt,MatchChatListener.kt,HoldingWorld.kt,AgentPlugin.kt}` and tests; the `canvas` source set only if an event differs there.

**Interfaces:**
- `/me <text>` (and `/minecraft:me`) typed by a player on a match host is cancelled and sent by the agent as the same emote line (`chat.type.emote`) to the players `MatchChat` lets hear that sender's chat, and to the console. `/teammsg` and `/tm` (and their `minecraft:` forms) likewise go only to the members of the sender's scoreboard team who are in the sender's match, with the vanilla team line (`chat.type.team.text` for receivers, `chat.type.team.sent` for the sender); a sender without a team gets the vanilla refusal untouched. The permission check stays the server's: a player who may not use the command is not served by the agent. `/say` and the console are untouched. The choice of receivers is a pure function in `MatchChat` with tests.
- Shutdown: while the server stops, no quit line of a player reaches a player of another match. Find where the order of events allows it (the agent's `onDisable` runs before the server disconnects its players, and its listeners are unregistered after `onDisable` returns): disconnect every player from `onDisable` with the server's own shutdown message while the quit listener that clears the message is still registered. On Canvas do it only if `onDisable`'s thread may disconnect players there; otherwise leave Canvas as it is and say so in the report.
- `HoldingWorld.spawnAt()` reads the main world's spawn when it is asked, so a `/setworldspawn` on a running server moves where logins land.

- [ ] **Step 1: Failing tests.** `MatchChatTest`: Review Focus 5 as cases of the receiver function (a seated sender, a sender in the holding world, two matches, team members across two matches, a sender without a team); `HoldingWorldTest`: the spawn follows a change. The command interception and the shutdown path are Bukkit glue: keep them thin and say in the report what no unit test covers.
- [ ] **Step 2: Run, expect FAIL** (`git add` first).
- [ ] **Step 3: Implement.** Check every event and method against the Paper API on the compile classpath and, for Canvas, against its jar; say which you read.
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** (`fix(paper): /me, team messages and shutdown quits stay inside a match`), the spawn in a commit of its own.

### Task 5: the way out reads the proxies' fallback groups

Closes "A player whose match ends can be disconnected although another group has room". Runs after Tasks 2 and 4 are on the branch (it touches the proto and `agent/paper`).

**Files:** `proto/spawnery/agent/v1alpha1/agent.proto` (`NetworkState`), generated code, the wire golden; `internal/netstate` (the picture's builder) and tests; `agent/common/src/main/kotlin/cloud/spawnery/agent/NetworkMirror.kt` and tests; `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/{WayOut.kt,AgentPlugin.kt}` and `WayOutTest.kt`.

**Interfaces:**
- Proto: `NetworkState` gains `repeated string fallback_groups` (the next free number), the union of `spec.routing.fallbackGroups` over the namespace's proxy groups of that network, sorted, each once, in the backends' and the proxies' picture alike.
- `NetworkMirror.fallbackGroups(): List<String>`, internal to the agent.
- `WayOut.somewhereToGo(servers, closedDoors, hostsMatches, fallbackGroups)`: with a non-empty list, room counts only on a registered server with a free slot and an open door in a group the list names and that hosts no matches; with an empty list (an operator older than this, or no proxy lists any) today's rule stands. The 5 and 30 seconds stay.

- [ ] **Step 1: Failing tests.** `internal/netstate`: two proxy groups with overlapping lists give the sorted union; a network without proxies gives none. `NetworkMirrorTest`. `WayOutTest`: room only in a group no proxy falls back to is no room; room in a fallback group is room; an empty list keeps today's answer (Review Focus 3); a fallback group that hosts matches is no room.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement;** `nix develop -c make proto`; update the golden.
- [ ] **Step 4: Run** `nix develop -c go test ./internal/agentpb/ ./internal/netstate/ -count=1`, `nix develop -c go test -p 1 ./internal/serverreg/ ./internal/proxyreg/ ./internal/agentserver/ -count=1`, `nix develop -c go vet ./...`, `nix develop -c make agent`, `nix develop -c make lint`. Expected: PASS.
- [ ] **Step 5: Commit** (`fix(paper): the way out waits for room where the proxies fall back to`), saying the golden moved by one added field.

### Task 6: the pages, from the code

**Files:** `docs/reference/known-issues.md`, `docs/guides/matches.md`, `docs/guides/monitoring.md`, `docs/plugin-api/what-a-plugin-can-do.md` (what Tasks 4 and 5 changed for a plugin author), `docs/guides/scaling-and-boosts.md` (the condition), `test/e2e/matches_test.go` only for one assertion named below.

- [ ] **Step 1: Write.** Delete every known-issues entry a task closed, and only those; shorten an entry that is half closed to what is still true (`/say`, chat plugins that send their own lines; match events show at verbose only; Canvas at shutdown if Task 4 left it). The guide and the other pages say what the code now does: the two fields of a match event, the new counter, the condition `GamesHosted` and the reworded `ScalingLimited`, the reconnect hold, `/me` and team messages, the way out and the fallback groups. Check each sentence against the code as committed.
- [ ] **Step 2: e2e.** In `TestMatchesCommandsStatusAndEvents`, after the group has settled, assert that the `duels` group's `GamesHosted` condition is `True`. Nothing else in the e2e changes.
- [ ] **Step 3: Run** `nix develop -c hack/docs-length.sh`, `nix build .#docs-site --no-link`, `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make manifests generate` leaving no diff. Expected: PASS.
- [ ] **Step 4: Commit** (`docs(matches): the known issues that are closed, and what closed them`).

### Task 7: seats that wait for nobody

Closes most of "Some seats outlive a connect because the operator cannot give them back". Agent only, no wire change.

**Files:** `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/{MatchSeats.kt,MatchHosts.kt}` and whatever calls `admits` at the login (the seat door / login gate); tests `MatchSeatsTest.kt`, `MatchHostsTest.kt`.

**Interfaces:**
- A pending seat has two bounds. Until the player's login has been seen it lasts `UNSEEN_MILLIS = 30_000`: the move is ordered right after the grant, and a login that has not begun by then is not coming. Once `admits` has let that player's login through, the seat lasts the existing `PENDING_MILLIS` from that moment, which covers a slow configuration phase. A repeated order for the same seat renews the bound of the state the seat is in. An away seat is unchanged (the game's rejoin time).
- `release` of a moving seat whose switch has not reached step 4 takes the move back: the seat returns to the match the player is present in when that match is live (through `move` back to it if the switch is already in flight, so the six steps bring them back in; without any callback or replay if the switch had not begun), and is dropped when there is none. A release of a present seat is as before.
- Constants with a one-line reason each.

- [ ] **Step 1: Failing tests.** `MatchSeatsTest`: `a pending seat nobody logs in for lapses after 30 seconds`; `a login seen keeps the seat for the long bound`; `a repeated order renews the short bound before the login and the long one after`. `MatchHostsTest`: `a release before the switch began takes the move back without a callback`; `a release while the switch is in flight brings the player back to the old match` (one quit replay, one join replay, onLeave and onJoin of the old match); `a release of a moving seat whose old match has ended leaves the player without a seat and in the holding world`; `a release after the switch completed ends the seat at the quit, as before`.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `nix develop -c make agent`. Expected: PASS.
- [ ] **Step 5: Commit** (`fix(paper): a seat nobody logs in for lapses in 30 seconds, and a release takes a move back`).

### Task 8: a test client that sees and acts

The base for Tasks 9 to 11, which turn the checks by hand into runs. `cmd/spawnery-join` logs in and holds a connection; it neither reads what a player would see nor does anything.

**Files:** `cmd/spawnery-join/` (a package the e2e can import, or the binary plus a line protocol on its stdin and stdout, whichever fits how `test/e2e` drives it today), its tests, `flake.nix` only if the package layout changes (`vendorHash` unchanged: no new dependency).

**Interfaces:** the client, for Minecraft 26.3 as the pinned Purpur and Canvas speak it:
- keeps the tab list (player info update and remove) as a set of names and UUIDs;
- keeps the player entities it is shown (add entity of type player, remove entities) as a set of UUIDs;
- records every system and player chat line and action bar text it receives, as plain text good enough to find a name or a phrase in (walk the text component for its strings; translation keys and their arguments both count);
- can send a chat message and a command as an unsigned client does;
- confirms teleports and answers keep-alives, pings and configuration as a client must, so it survives a world change and a switch;
- knows its health and can ask to respawn after a death, and knows the dimension it is in (login, respawn);
- exposes all of that to the e2e as calls a test can wait on (`eventually`-friendly reads).
Packet ids and layouts are read from the pinned server (its data generator's packet report, run on this machine as a plain `java` process, or the jar's registries), not from memory; the report says how each was established. Unknown packets are skipped by length, as now.

- [ ] **Step 1: Failing tests** against recorded or hand-built packets for each capability (tab list add and remove, player entity add and remove, a system chat line with a translatable component, a chat send's bytes, a teleport confirm, health zero then respawn).
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement.** Then prove it against a real server on this machine: start the pinned Purpur as a plain `java` process (offline mode, in `~/.cache/scratch/`), log two clients in, and show that each lists the other in its tab list, sees the other's chat line, sees the other's entity when close, survives a `/kill` typed on the console and respawns. Put the transcript in the report. Stop the server afterwards.
- [ ] **Step 4: Run** `nix develop -c go test ./cmd/spawnery-join/... -count=1`, `nix develop -c go vet ./... && nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`, `nix build .#spawnery-join --no-link`. Expected: PASS.
- [ ] **Step 5: Commit** (`feat(join): the test client reads the tab list, chat and players, and can speak, die and respawn`).

### Task 9: the checks by hand, as a run on Purpur

Closes the Purpur half of "Part of the match isolation is checked only by hand, and part not at all", items 1, 3 and 4 of "The switch between two matches has run with no third-party plugin", and `join` and `send` being outside the run. After Tasks 1 to 8 are on the branch.

**Files:** `test/e2e/matches_test.go` (or a second file beside it), `test/e2e/manifests/matches.yaml`, `hack/match-standin/…/MatchStandIn.java`, `hack/e2e-matches.sh`.

**Interfaces:** the stand-in gains test-only commands a client can type (`/standin die`, `/standin to <world name of my match>`, `/standin portal nether|end`, `/standin stay` to not be moved at `onEnd`), gives every player `spawnery.cloud.match.join` and one named test player `spawnery.cloud.match.manage` through a permission attachment, creates a nether and an end sibling for a match when the match's attributes ask for it, and logs what it does. Nothing the five existing tests read changes.

Tests, each naming in its failure what was seen instead:
- `TestMatchesKeepPlayersApart`: three clients, two matches on one server. Tab lists and player entities: the two in one match see each other and not the third, both ways, at join, after the host placed them, and in the holding world nobody sees anybody. Chat: a line from one reaches its match and not the other. `/me` and a team message likewise (Task 4). A death: its message reaches the match only, and the respawn lands in the match's world.
- `TestMatchesSwitchAsPlayersSeeIt`: two clients in one match, one switches: the one who stays loses the other from tab list and sight, the switched one sees the new match's player; a client that dies, is seated in the other match while dead and respawns ten seconds later is switched after the respawn; a client that disconnects right after the connect and rejoins within the rejoin time gets a real join with `onJoin`.
- `TestMatchesJoinAndSendFromAClient`: `/cloud match join <game>` typed by a client in the lobby seats and moves it; a second join inside two seconds is answered with the wait; the test player's `/cloud match send <match> <name>` moves another client.
- `TestMatchesWayOutAndGuards`: with the lobby closed to joins, a player of an ended match is disconnected at the 30-second bound and not before; a player who stays in a match world at its end is taken out and the world is then unloaded; the teleport guard keeps a player out of another match's world; a nether portal leads into the match's own nether and back; an end exit lands inside the match.

- [ ] **Step 1: Write** the stand-in commands and the tests.
- [ ] **Step 2:** `nix develop -c go vet -tags e2e ./test/e2e/`, `nix develop -c make lint`, `nix build .#match-standin --no-link`. The run itself happens on the machine with a container runtime; the report names for each test one mutation that must make it fail.
- [ ] **Step 3: Commit** (`test(e2e): what players of two matches see, hear and can do`).

### Task 10: the same on Canvas, and what Canvas writes at an unload

Closes "On Canvas none of the agent's match code has run" as far as a run can, measures "On Canvas, a hide across regions touches another region's tracker", and looks into "On Canvas, a match world is written to disk before its folder is deleted".

**Files:** a manifest and a script (or a mode of `hack/e2e-matches.sh`) for a network whose match group runs the Canvas image; the tests of Task 9 parameterised by group where they can run on Canvas unchanged; `agent/paper/src/canvas/…` only if the unload can be made not to write.

- A run `make e2e-matches-canvas`: start and end, seat and door, world isolation, the switch, `TestMatchesKeepPlayersApart` and `TestMatchesSwitchAsPlayersSeeIt` on one Canvas match group (two servers), a lobby and a gateway. It is a second cluster run after the Purpur one, so the machine's memory holds.
- The cross-region case as a test that records what happens and fails only on a ghost: two clients of one match, one in the arena and one in its nether at the same x and z; each must not have the other's player entity while they are in different worlds, and must have it again when they stand together.
- The unload: read in the pinned Canvas jar what `unloadWorldAsync` does with its save argument and whether a world setting or another call unloads without writing; if one does, use it and measure the folder size before the delete on a real Canvas process; if none does, say what was read. The entry stays or goes on that.

- [ ] **Step 1: Write.** **Step 2:** vet, lint, build. **Step 3: Commit** (`test(e2e): matches on Canvas`), and a separate commit if the unload changes.

### Task 11: a real permissions plugin through a switch

Closes item 2 of "The switch between two matches has run with no third-party plugin".

**Files:** `nix/` (a pinned download of the LuckPerms Bukkit jar, by URL and hash, test-only and in no image), `flake.nix`, a manifest and script mode that puts it beside the stand-in, one test.

- `TestMatchesSwitchWithLuckPerms`: a permission given through LuckPerms' console command to a test player holds before a switch; after a switch on a group without `switchSkipPlugins` the test records whether it still holds (the known issue predicts it does not, from reading the source); with `LuckPerms` on the list it holds. The line the agent logs at load names LuckPerms only in the first case. Whatever the run shows is written into the docs as measured, with the LuckPerms version.

- [ ] **Step 1: Write.** **Step 2:** vet, lint, build. **Step 3: Commit** (`test(e2e): LuckPerms through a switch, with and without the skip list`).

## Left open on purpose

- "A player of another match can be visible for a tick": another plugin's `setVisibleByDefault` clears every hide before the agent hears of it, and on Canvas a newcomer's hide for a viewer on another region can only run on that viewer's region; hiding from the newcomer's thread would write another region's player state.
- Of "Some seats outlive a connect", what Task 7 cannot reach: a late grant that arrives after the switch it caused has completed.
- Items 5 (an economy plugin with a database) of the switch entry: needs a plugin and a database nobody here runs.
- Whatever Tasks 9 to 11 measure and cannot fix is written down as measured.
