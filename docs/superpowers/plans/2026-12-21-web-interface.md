# Operator Web Interface Implementation Plan

**Goal:** Add an opt-in HTTP web interface served by the active `spawnery-operator` leader behind a ForwardAuth reverse proxy (Authentik defaults), showing live `ServerGroup`s, `ProxyGroup`s, `Server`s, proxy pods, matches, online players, and cloud events, with lifecycle controls (retire, unretire, scale/pin, on-demand start/stop/delete, match start/end, server and proxy force-stop) and a live console (`pods/log` + `pods/attach` to PID 1 stdin).

**Architecture:** `internal/webserver.Server` runs as a leader-only `manager.Runnable` alongside `agentserver.Server`, reading live state from `netstate.Source`, `netstatus.Source`, `agent.Registry`, and `match.Registry`, receiving live updates through `cloudevent` and `statepush`, and mutating through `agentserver.ClusterWriter` (`KubeWriter` with `leaseguard.Guard`) and exported `agentserver.Server` match methods. A second selectorless Service (`spawnery-operator-web`) is published to the leader by `agentendpoint.Publisher` with `PortName: "web"`. Pod logs stream via `pods/log` SSE; console commands write to PID 1's open stdin via an on-demand per-pod `io.Pipe` pool over `remotecommand.NewFallbackExecutor` (`WebSocket` `GET` primary, `SPDY` `POST` fallback). The frontend is vanilla ES modules and Zen-themed CSS embedded with `//go:embed`.

**Tech Stack:** Go 1.26 (`net/http` with `http.NewCrossOriginProtection`, `embed`, `k8s.io/client-go/tools/remotecommand`), controller-runtime v0.24.1, Helm chart + JSON Schema, vanilla HTML/CSS/ESM, envtest, kind.

**Spec:** `docs/superpowers/specs/2026-12-21-web-interface-design.md`

## Global Constraints

- Every build, generator, and test command runs in the Nix dev shell with the flake as an argument and never after a `cd`: `nix --extra-experimental-features 'nix-command flakes' develop /home/paul/git/spawnery -c <cmd>` (written `nix develop -c` below).
- On 12 GiB machines (`dev`, `devpod`), run multiple envtest packages with `-p 1`; on `paul-desktop`, run full parallel.
- Nix builds read the git index, not the working tree: `git add` every new file (including embedded assets under `internal/webserver/ui/`) before `nix build .#spawnery-operator --no-link`.
- `k8s.io/client-go/tools/remotecommand` comes from `k8s.io/client-go v0.36.0` and brings its transitive `k8s.io/streaming`, `github.com/gorilla/websocket`, and `github.com/moby/spdystream` indirect entries into `go.mod`/`go.sum` along with a `flake.nix` `vendorHash` update; do not add other direct dependencies or upgrade `k8s.io/client-go`.
- Do not change `agent.proto` or pod specs: `internal/agentpb/testdata/agent.wire.golden` and `internal/podspec/hash_golden_test.go` must stay untouched.
- Every new flag in `cmd/spawnery-operator/main.go` gets its `### \`--flag\`` section and matching `Default:` line in `docs/reference/operator-flags.md` in the same task (`cmd/spawnery-operator/flags_docs_test.go`).
- Any new envtest test in `cmd/spawnery-operator` must be added to `spawnery-operator`'s `checkFlags` `-skip=...` regex in `flake.nix`, or `nix build .#spawnery-operator` fails in the sandbox.
- Every new `+kubebuilder:rbac` marker gets its matching row in `internal/rbacaudit/required.go`, followed by `nix develop -c make manifests`, in the same commit.
- New comments follow the minimal-comment rule: none unless a reader cannot derive it from the code beside it. Everything committed is English, with no AI attribution of any kind and no private cluster or network names.
- Commits are Conventional Commits with a scope (`feat(webserver): …`), body wrapped at 72 columns, GPG-signed. On `dev`/`devpod`, probe with `echo probe | gpg --clearsign --pinentry-mode error -u "$(git config user.signingkey)" >/dev/null` before committing.
- Version numbers (`operatorVersion`, chart) move in a separate release PR after this branch merges; `imageVersion` does not move.

## Review Focus

1. **Header spoofing and unconfigured startup.** A cluster pod trying to send `X-authentik-username` directly to port `8082` must be blocked by `NetworkPolicy/spawnery-operator-web` (chart refuses `web.enabled=true` + `networkPolicy.enabled=true` with empty `web.networkPolicy.from`) and, when configured, by `--web-trusted-proxy`. Starting with `--web-bind-address` and zero `--web-role` flags must fail before binding. Covered in Tasks 3, 8, and 9.
2. **Deposed leader frozen past its lease.** A leader resumed from a pause must refuse mutations and console stdin writes with `503` once `Lease.Fresh()` is false or `Confirm(ctx)` fails. Covered in Tasks 2, 5, and 6.
3. **Command injection and the network switch.** A command carrying `\n`, `\r`, `\x00`, or exceeding 256 runes must be rejected with `400`; any console command when `Network.spec.commands.execute` is false must return `403` (`execute is not enabled on this network`). Covered in Task 5.
4. **`pods/attach` `io.Pipe` lifecycle.** `remotecommand` does not return on `attach` after local EOF; two consecutive commands to the same pod must both execute promptly over the pooled pipe, a broken pipe must reconnect once, a recreated pod (new `pod.UID`) must not reuse the old pipe, and idle detach must leave PID 1's stdin open. Covered in Tasks 5 and 10.
5. **XSS from hostile Minecraft chat in pod logs.** Log lines containing `<img src=x onerror=...>` or ANSI/`§` codes must render strictly via `textContent`, never `innerHTML`, under the strict `Content-Security-Policy`. Covered in Task 7.
6. **Memory bounds under many tabs.** `MaxSSEClients = 64`, `MaxLogStreams = 16`, 64 KiB scanner buffer with 4096-rune line clip, 2 s `singleflight` snapshot cache, and immediate upstream cancellation on client disconnect. Covered in Tasks 4 and 5.

---

### Task 1: RBAC permissions and `agentendpoint` port-name support

**Files:**
- Modify: `internal/podspec/agent.go` (add `WebServiceName = "spawnery-operator-web"` beside `AgentServiceName`)
- Modify: `internal/agentendpoint/publisher.go`, `internal/agentendpoint/publisher_envtest_test.go`
- Create: `internal/webserver/rbac.go` (package doc + `+kubebuilder:rbac` markers for `pods/log` `get` and `pods/attach` `get;create`)
- Modify: `internal/rbacaudit/required.go` (add the 3 rows to `RequiredCluster`)
- Regenerate: `config/rbac/role.yaml`, `charts/spawnery/templates/rbac.yaml`

**Interfaces:**
- `podspec.WebServiceName = "spawnery-operator-web"`.
- `agentendpoint.Publisher.PortName string` (empty defaults to `"agent"`).
- `agentendpoint.SliceNameFor(service, portName string, family discoveryv1.AddressType) string` (`"<service>-<portName>-<family>"`); existing `SliceName(service, family)` delegates to `SliceNameFor(service, "agent", family)`.

- [ ] **Step 1: Write failing envtest test** in `internal/agentendpoint/publisher_envtest_test.go`:
  - `TestPublisherWithCustomPortNameWritesMatchingSlice`: Service `spawnery-operator-web`, `PortName: "web"`, `Port: 8082` → slice `spawnery-operator-web-web-ipv4` carries port name `"web"` and port `8082`, and `Withdraw` empties it without touching `spawnery-operator-agent-ipv4`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/agentendpoint -run TestPublisherWithCustomPortName -count=1`. Expected: FAIL (compile error, `PortName` unknown).
- [ ] **Step 3: Implement** `WebServiceName`, `Publisher.PortName`, and `SliceNameFor`.
- [ ] **Step 4: Add RBAC markers and audit rows.** Put `// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get` and `// +kubebuilder:rbac:groups="",resources=pods/attach,verbs=get;create` in `internal/webserver/rbac.go`, add the three matching entries to `RequiredCluster` in `internal/rbacaudit/required.go`, and run `nix develop -c make manifests`.
- [ ] **Step 5: Verify** `nix develop -c go test -p 1 ./internal/agentendpoint ./internal/rbacaudit -count=1`. Expected: PASS; `git diff config/rbac/role.yaml charts/spawnery/templates/rbac.yaml` shows only `pods/log` (`get`) and `pods/attach` (`get`, `create`).
- [ ] **Step 6: Commit** `feat(rbac): allow pods/log and pods/attach and support named endpoints`.

---

### Task 2: `ForceStopProxy`, operator-side match entrypoints, and `NetworkCommands` doc

**Files:**
- Modify: `internal/agentserver/writer.go`, `internal/agentserver/writer_test.go` (or `requests_test.go`)
- Modify: `internal/agentserver/matches.go`, `internal/agentserver/matches_test.go`
- Modify: `api/v1alpha1/network_types.go` (`NetworkCommands.Execute` doc comment)
- Regenerate: `config/crd/bases/spawnery.cloud_networks.yaml`, `charts/spawnery/templates/crds.yaml`, `docs/reference/crds.md`

**Interfaces:**
- `agentserver.ErrNoSuchProxy` and `agentserver.ErrNotLeader`.
- `ClusterWriter.ForceStopProxy(ctx context.Context, namespace, name string) error` implemented on `KubeWriter`: checks `w.Lease == nil || w.Lease.Fresh()` (else `ErrNotLeader`), fetches `Pod`, verifies `managed-by: spawnery-operator` and `role: proxy` (else `ErrNoSuchProxy`), deletes the `Pod` with `client.GracePeriodSeconds(1)`.
- `(s *agentserver.Server) StartMatch(ctx context.Context, namespace, game string, attrs map[string]string) (*agentpb.MatchState, error)` and `(s *agentserver.Server) EndMatch(ctx context.Context, namespace, matchID string) error`, returning typed errors (`ErrMatchNotFound`, `ErrMatchRefused`, `ErrMatchUnavailable`) shared with `answerStartMatch` and `answerEndMatch`.

- [ ] **Step 1: Write failing tests** in `internal/agentserver/`:
  - `TestForceStopProxyDeletesManagedProxyWithOneSecondGrace`: deletes a managed proxy pod with grace 1 s; refuses a game pod, a foreign pod, and an unknown name with `ErrNoSuchProxy`; refuses when `Lease.Fresh()` is false with `ErrNotLeader`.
  - `TestForceStopStillRefusesProxies`: keeps `/cloud forcestop` behaviour unchanged (`ErrNotAServer`).
  - `TestServerStartAndEndMatchFromOperator`: starts a match on a connected host and ends it without a proxy stream; verifies `keeper` and `MatchesChanged` are notified.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/agentserver -run 'TestForceStopProxy|TestServerStartAndEndMatch' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `ForceStopProxy`, extract shared `startMatch`/`endMatch` helpers behind `StartMatch`/`EndMatch` and `answerStartMatch`/`answerEndMatch`, and update `NetworkCommands.Execute` doc comment.
- [ ] **Step 4: Run** `nix develop -c make manifests generate` and `nix develop -c go test ./internal/agentserver ./api/v1alpha1 -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(agentserver): add proxy force-stop and operator match entrypoints`.

---

### Task 3: ForwardAuth, role lattice, trusted proxies, and CSRF middleware

**Files:**
- Create: `internal/webserver/auth.go`, `internal/webserver/auth_test.go`

**Interfaces:**
- `type Role string` (`RoleView = "view"`, `RoleLogs = "logs"`, `RoleOperate = "operate"`, `RoleConsole = "console"`).
- `type Grant struct { Role Role; Namespace string; Group string }` and `func ParseGrant(s string) (Grant, error)` (`<role>[@<namespace>]:<group>`).
- `type AuthConfig struct { UserHeader, GroupsHeader, GroupsSeparator string; Grants []Grant; TrustedProxies []netip.Prefix; WatchNamespace string }` with `Validate() error`.
- `type Principal struct { User string; Groups []string }` with `Capabilities(namespace string, cfg AuthConfig) CapSet` (`Has(Role) bool`, `List() []Role`).
- `func (c AuthConfig) Middleware(next http.Handler) http.Handler`: checks `TrustedProxies` against `r.RemoteAddr`, extracts `Principal` (`401` if user header empty, `403` if user matches zero grants across any watched namespace), attaches `Principal` to `r.Context()`, sets security headers (`CSP`, `nosniff`, `Referrer-Policy`), and enforces `http.NewCrossOriginProtection()` + `X-Spawnery-UI: 1` on non-`GET`/`HEAD` requests.

- [ ] **Step 1: Write failing unit tests** in `internal/webserver/auth_test.go`:
  - `ParseGrant` valid (`"console:authentik Admins"`, `"logs@minecraft-staging:MC Devs / Ops"`) and invalid (unknown role, bad namespace label, missing colon, empty group).
  - Authentik `|` group splitting across multi-word groups, multiple `X-authentik-groups` header lines, custom `,` separator, and empty separator.
  - Role lattice: `operate` does NOT grant `logs`; `logs` does NOT grant `operate`; `console` grants all four; union of `logs` + `operate` grants `{view, logs, operate}` without `console`; namespace-scoped grant applies only to that namespace and respects `WatchNamespace`.
  - `TrustedProxies`: allows peer inside CIDR, rejects outside CIDR with `403` even when valid auth headers are sent.
  - Missing user header → `401`; unmapped user → `403`.
  - Mutating `POST` without `X-Spawnery-UI: 1` or with cross-site `Sec-Fetch-Site: cross-site` → `403`; `GET` SSE without `X-Spawnery-UI` → allowed.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/webserver -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `internal/webserver/auth.go`.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/webserver -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(webserver): add ForwardAuth, role grants, and CSRF middleware`.

---

### Task 4: Live snapshot builder, 2-second cache, and SSE hub

**Files:**
- Create: `internal/webserver/snapshot.go`, `internal/webserver/hub.go`, `internal/webserver/snapshot_test.go`, `internal/webserver/hub_test.go`

**Interfaces:**
- `type Snapshot struct { ... }` (JSON-tagged structs for `NetworkSummary`, `ProxyGroupView`, `ProxyView`, `ServerGroupView`, `ServerView`, `MatchView`, `PlayerView`, `ResourceUsageView`).
- `type SnapshotSource struct { Reader client.Reader; Agents *agent.Registry; Matches *match.Registry; Status netstatus.Source; Clock func() time.Time; TTL time.Duration }` with `Snapshot(ctx context.Context, namespace string) (*Snapshot, error)` (coalesced via `golang.org/x/sync/singleflight` and cached for `TTL`, default `2 * time.Second`) and `AccessibleNetworks(ctx context.Context, p Principal, auth AuthConfig) ([]NetworkAccess, error)`.
- `type Hub struct { ... }` with `MaxSSEClients = 64`, `Subscribe(namespace string) (<-chan Event, func(), error)`, `PublishEvent(namespace string, ev *agentpb.CloudEvent)` (satisfies `cloudevent.Publisher`), `SendState(ctx context.Context, namespace string)` (satisfies `statepush.Target`), and `Start(ctx context.Context) error` (5 s refresh ticker for namespaces with at least one subscriber; closes all subscribers on `ctx.Done()`).

- [ ] **Step 1: Write failing tests** in `snapshot_test.go` and `hub_test.go`:
  - `SnapshotSource` merges `ServerGroup` (`Ephemeral`/`Persistent`/`OnDemand`), `ProxyGroup`, `Server` phases/flags, `agent.Registry` heap/TPS/MSPT/version, `netstatus` CPU/RAM, matches, and players.
  - Concurrent calls within 2 s invoke `MetricsReader.PodUsage` once; after 2 s it refreshes.
  - `Hub` forwards `CloudEvent`s and `SendState` snapshots only to clients subscribed to that namespace, enforces `MaxSSEClients`, drops a blocked slow client without stalling other subscribers, and closes channels on context cancellation.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/webserver -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `snapshot.go` and `hub.go`.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/webserver -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(webserver): add cached network snapshots and SSE hub`.

---

### Task 5: Pod log streamer and `io.Pipe` stdin attach pool

**Files:**
- Create: `internal/webserver/console.go`, `internal/webserver/console_test.go`

**Interfaces:**
- `func SanitizeCommand(raw string) (string, error)` (trim, strip at most one `/`, reject empty, `> 256` runes, or any `r < 0x20 || r == 0x7f`).
- `type ManagedPod struct { Pod *corev1.Pod; Role, Container string }` and `ResolveManagedPod(ctx context.Context, r client.Reader, namespace, name string) (ManagedPod, error)` (verifies `managed-by: spawnery-operator`, `role in {server, proxy}`, and namespace has a `Network`).
- `type LogOpener interface { Open(ctx context.Context, namespace, pod, container string, tail int64, previous bool) (io.ReadCloser, error) }` with real `KubeLogOpener` using `clientset.CoreV1().Pods(ns).GetLogs(...)`.
- `type LogLimiter` enforcing `MaxLogStreams = 16`, 64 KiB scanner buffer, 4096-rune line clip.
- `type StreamAttacher interface { Attach(ctx context.Context, namespace, pod, container string, stdin io.Reader) error }` with real `KubeAttacher` using `remotecommand.NewFallbackExecutor(NewWebSocketExecutor(..., "GET", ...), NewSPDYExecutor(..., "POST", ...), ...)`.
- `type StdinPool` with `Send(ctx context.Context, pod ManagedPod, command string) error` (per-pod mutex, keyed by `pod.Pod.UID`, `io.Pipe`, 5 s write deadline, 2 min idle detach, 1 retry on broken pipe) and `Close()`.

- [ ] **Step 1: Write failing unit tests** in `console_test.go` (using fake `LogOpener` and fake `StreamAttacher` that blocks until `ctx.Done()` like real kubelet `attach`):
  - `SanitizeCommand`: strips one leading `/`, leaves `//` second slash intact or rejects empty, rejects `\n`, `\r`, `\x00`, `\x1b`, and 257-rune input.
  - `ResolveManagedPod`: accepts managed server (`container="server"`) and managed proxy (`container="proxy"`); rejects foreign pod in same namespace and pod in namespace without a `Network`.
  - `LogLimiter`: streams lines, clips 5000-rune line to 4096, rejects the 17th concurrent stream with `ErrTooManyStreams`, releases slot when context cancels.
  - `StdinPool`: sends two consecutive commands over **one** `Attach` call (both arrive with `\n`, neither blocks); reconnects once if the first pipe closes; opens a new session when `pod.UID` changes for the same pod name; detaches after idle timeout; `Close()` cancels all active attaches.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/webserver -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `internal/webserver/console.go`.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/webserver -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(webserver): add pod log streaming and pooled stdin attach`.

---

### Task 6: HTTP server, REST handlers, and leader lifecycle

**Files:**
- Create: `internal/webserver/server.go`, `internal/webserver/handlers.go`, `internal/webserver/server_test.go`

**Interfaces:**
- `type Options struct { Addr string; Auth AuthConfig; Snapshots *SnapshotSource; Hub *Hub; Writer agentserver.ClusterWriter; Matches MatchController; Logs LogOpener; Stdin *StdinPool; Lease LeaseChecker; Recorder events.EventRecorder; StaticFS fs.FS; Clock func() time.Time }`
- `type Server struct { ... }` implementing `manager.Runnable`: `NeedLeaderElection() bool { return true }`, `Start(ctx context.Context) error`, `Serving() <-chan struct{}`, `Addr() string`.
- All routes from Spec §5 and §6 registered on a `http.ServeMux` using Go 1.22+ method+path patterns (`POST /api/v1/networks/{namespace}/instances/{name}/retire`, etc.).

- [ ] **Step 1: Write failing tests** in `server_test.go` (using `httptest` and a fake `ClusterWriter` / `MatchController` / `LeaseChecker`):
  - `/api/v1/me` returns only namespaces where the user has `view` and includes accurate `capabilities` and `executeEnabled`.
  - Every mutating endpoint enforces its required role (`view` and `logs` get `403` on `retire`/`scale`; `operate` gets `403` on `forcestop`/`console`/`logs`; `console` passes all).
  - Deposed leader (`Lease.Fresh() == false`) returns `503` on every mutation and `/console`.
  - `/console` returns `403` (`execute is not enabled on this network`) when `Network.spec.commands.execute` is false, and records a `CommandExecuted` event on `Server` (server target) or `Pod` (proxy target) when enabled.
  - `/forcestop` routes servers to `Writer.ForceStop` and proxies to `Writer.ForceStopProxy`, recording `ForceStopped` Warning events naming `<issuer> from the web console`.
  - `Start` closes `Serving()` once bound and shuts down cleanly when `ctx` cancels, closing active SSE streams and `StdinPool`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/webserver -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** `server.go` and `handlers.go`.
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/webserver -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(webserver): add HTTP API handlers and leader-bound server`.

---

### Task 7: Embedded Spawnery Zen frontend

**Files:**
- Create: `internal/webserver/ui/embed.go` (`//go:embed all:assets` exporting `FS() fs.FS`)
- Create: `internal/webserver/ui/assets/index.html`, `zen.css`, `api.js`, `app.js`, `console.js`
- Copy: `docs/assets/favicon.svg`, `docs/assets/fonts/jetbrains-mono-latin-wght-normal.woff2`, `docs/assets/fonts/ibm-plex-sans-latin-{400,500,600}-normal.woff2` into `internal/webserver/ui/assets/`
- Create: `internal/webserver/ui/ui_test.go`

- [ ] **Step 1: Write failing test** in `internal/webserver/ui/ui_test.go`:
  - `TestEmbeddedAssetsAreSelfContained`: verifies `index.html`, `zen.css`, `api.js`, `app.js`, `console.js`, `favicon.svg`, and all four `.woff2` fonts exist in `ui.FS()`, that no HTML/CSS/JS file references an external `http://` or `https://` URL, and that neither `app.js` nor `console.js` calls `.innerHTML` or `insertAdjacentHTML`.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/webserver/ui -count=1`. Expected: FAIL.
- [ ] **Step 3: Build the Zen UI assets**:
  - Adopt the Mocha/Latte `--zen-*` palette and Peach accent (`#fab387` / `#fe640b` / `#b44201`) from `docs/assets/stylesheets/zen.css`.
  - `api.js`: wrapper attaching `X-Spawnery-UI: 1` on `POST`/`DELETE`, JSON error extraction, SSE `EventSource` client with backoff reconnect and live connection status badge.
  - `app.js`: top bar (network switcher, totals, Mocha/Latte toggle, user & capability chips), numbered Zen tabs (`1 Fleet`, `2 Matches & Players`, `3 Events`), `ProxyGroup` and `ServerGroup` cards with status pills, TPS/MSPT/CPU/RAM/heap bars, capability-gated action buttons, and confirmation modals for `Force stop`, `Scale to 0`, and `Delete world`.
  - `console.js`: console drawer for any server or proxy with `Current` / `Previous crash` toggle, safe `textContent`-only log lines with ANSI/`§` stripping, auto-scroll lock + "Jump to bottom" button, and command input bar with up/down history (disabled with explanation when lacking `console` role or when `executeEnabled` is false).
- [ ] **Step 4: Run** `nix develop -c go test -race ./internal/webserver/... -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(webserver): embed Zen web UI`.

---

### Task 8: Wire flags and runnables in `cmd/spawnery-operator` and reference docs

**Files:**
- Modify: `cmd/spawnery-operator/main.go`
- Modify: `internal/cloudevent/fanout.go` (allow an optional `Extra []Publisher` or `Web Publisher` alongside `Backends` and `Proxies`, receiving both public and private events)
- Modify: `internal/statepush/notifier.go` (allow an optional `Web Target` notified on both lifecycle and match changes)
- Modify: `docs/reference/operator-flags.md` (add `## Web interface` with all 6 `### \`--web-*\`` sections and exact `Default:` lines)
- Create: `cmd/spawnery-operator/web_envtest_test.go`
- Modify: `flake.nix` (add the new envtest test name(s) in `cmd/spawnery-operator` to `spawnery-operator`'s `checkFlags` `-skip=...`)

- [ ] **Step 1: Write failing tests**:
  - Unit tests in `cmd/spawnery-operator/main_test.go`: `validateWebFlags` refuses `--web-bind-address=:8082` without `--web-role`, refuses empty `--web-user-header` or `--web-groups-header`, accepts empty `--web-bind-address` with no roles.
  - Envtest in `cmd/spawnery-operator/web_envtest_test.go`: `TestWebEndpointFollowsTheLeader` verifies that when the leader starts with `--web-bind-address`, `spawnery-operator-web-web-ipv4` is published and `/api/v1/me` answers with ForwardAuth headers.
- [ ] **Step 2: Run** `nix develop -c go test ./cmd/spawnery-operator -run 'TestValidateWebFlags|TestFlagsAreDocumented|TestFlagDefaultsAreDocumented' -count=1`. Expected: FAIL.
- [ ] **Step 3: Wire `main.go`**, `cloudevent`, `statepush`, `docs/reference/operator-flags.md`, and `flake.nix`.
- [ ] **Step 4: Verify**:
  - `git add` all new files so Nix sees them.
  - `nix develop -c go test -p 1 ./cmd/spawnery-operator ./internal/cloudevent ./internal/statepush ./internal/webserver/... -count=1`. Expected: PASS.
  - `nix --extra-experimental-features 'nix-command flakes' build /home/paul/git/spawnery#spawnery-operator --no-link`. Expected: PASS (proves embedded UI compiles cleanly and `checkFlags` skips the new envtest).
- [ ] **Step 5: Commit** `feat(operator): wire web interface flags, server, and leader endpoint`.

---

### Task 9: Helm chart (`charts/spawnery/`) and generated docs

**Files:**
- Modify: `charts/spawnery/values.yaml`, `charts/spawnery/values.schema.json`, `charts/spawnery/templates/deployment.yaml`
- Create: `charts/spawnery/templates/web.yaml` (fail guards, selectorless `Service/spawnery-operator-web`, `NetworkPolicy/spawnery-operator-web`, optional `Ingress/spawnery-operator-web`)
- Regenerate: `docs/reference/chart-values.md` via `make manifests`
- Modify: `internal/rbacaudit/values_schema_test.go`, `internal/rbacaudit/deploy_envtest_test.go`

- [ ] **Step 1: Write failing tests** in `internal/rbacaudit/values_schema_test.go`:
  - `web.enabled=true` with empty `web.auth.roles` fails and names `web.auth.roles`.
  - `web.enabled=true` with `networkPolicy.enabled=true` and empty `web.networkPolicy.from` fails and names `web.networkPolicy.from`.
  - `web.enabled=true` with `web.ingress.enabled=true` and empty `web.ingress.hosts` fails and names `web.ingress.hosts`.
  - `web.enabled=true` with valid `roles` and `networkPolicy.from` renders `Service/spawnery-operator-web` (selectorless), `NetworkPolicy/spawnery-operator-web`, and `--web-bind-address=:8082` + `--web-role=...` on `Deployment/spawnery-operator`.
  - Default values (`web.enabled=false`) render none of the web objects.
- [ ] **Step 2: Run** `nix develop -c go test ./internal/rbacaudit -run 'TestTheValuesSchema|TestTheChart' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** chart values, JSON schema, `templates/web.yaml`, and `templates/deployment.yaml` additions; run `nix develop -c make manifests`.
- [ ] **Step 4: Verify** `nix develop -c make chart-lint chart-values-docs-test` and `nix develop -c go test ./internal/rbacaudit -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(chart): add opt-in web interface service, network policy, and ingress`.

---

### Task 10: User guide, security docs, and kind end-to-end test

**Files:**
- Create: `docs/guides/web-interface.md` (enabling `web`, Traefik + Authentik ForwardAuth setup, the four roles, enabling `spec.commands.execute` for console input)
- Modify: `mkdocs.yml` (add `Web interface: guides/web-interface.md` under `Guides:`)
- Modify: `docs/explanation/network-boundaries.md` (document the web port trust boundary; keep total word count below `hack/docs-length.sh`'s 3900-word ceiling)
- Create: `test/e2e/web_test.go` (`//go:build e2e`)

- [ ] **Step 1: Write `docs/guides/web-interface.md`** and update `mkdocs.yml` and `docs/explanation/network-boundaries.md`. Pass prose through `humanizer`.
- [ ] **Step 2: Run** `nix develop -c sh -c 'hack/docs-length.sh && mkdocs build --strict -d ~/.cache/scratch/mkdocs-web && rm -rf ~/.cache/scratch/mkdocs-web'`. Expected: PASS with zero warnings.
- [ ] **Step 3: Write `test/e2e/web_test.go`** (`//go:build e2e`) exercising the real operator + Paper + Velocity pods in `kind`:
  - Installs chart with `web.enabled=true` and four role groups (`viewers`, `loggers`, `operators`, `consolers`).
  - Missing header → `401`; unmapped group → `403`.
  - `view` user fetches `/api/v1/me`, `/snapshot` (sees running lobby server and gateway proxy with TPS/players/group), and receives SSE `snapshot` + `cloudevent`.
  - `logs` user streams real Paper and Velocity pod logs via `/logs`, while `view` and `operate` users get `403`.
  - `console` user gets `403` (`execute is not enabled on this network`) while `spec.commands.execute` is off; once enabled, sends two consecutive commands to Paper stdin (`say web-one`, `say web-two`) and two to Velocity stdin (`velocity info`, `cloud list`) via `POST .../console`, verifying both outputs appear in `pods/log` within 5 s and `CommandExecuted` events are recorded on the `Server` and proxy `Pod`.
  - `operate` user retires a server via `POST .../retire` and sees `retiring: true` in `/snapshot`; `console` user force-stops a server and sees a replacement start.
- [ ] **Step 4: Run full verification**:
  - `nix develop -c make test lint` (check `internal/podspec/hash_golden_test.go` and `internal/agentpb/contract_test.go` pass untouched).
  - Run `make e2e` on a machine with a container runtime (`paul-desktop` or `dev`, using `systemd-run --scope --user --property=Delegate=yes` under rootless Podman) and confirm `TestWebInterface` passes.
- [ ] **Step 5: Commit** `docs(guides): add web interface guide` and `test(e2e): verify web interface, logs, and stdin console`.
