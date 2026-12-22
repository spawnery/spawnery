# Operator web interface

**Status:** design, 2026-12-21
**Builds on:** `2026-10-04-cloud-scale-forcestop-execute-design.md`, `2026-11-11-operator-standby-replicas-design.md`

## 1. Why

Today an administrator has two ways to inspect and steer a Spawnery network:

- **In game through `/cloud`**: needs a Minecraft client, gives at most 20 lines of synchronous feedback from `/cloud execute`, shows no container logs, and offers no console for proxies or for servers that are still starting or crashing.
- **Through `kubectl`**: needs cluster credentials and knowledge of pods and CRDs, and still cannot show what lives only in the operator's memory: live TPS and MSPT, JVM heap, online player usernames, active matches, and the cloud event stream.

A browser interface served by the operator lets operators and developers see the fleet, retire or stop instances, read logs, and use a console without holding a kubeconfig or opening the game.

## 2. Goals

- Serve an opt-in HTTP web interface directly from the active `spawnery-operator` leader (`--web-bind-address`, default empty = off).
- Show a live picture of every `Network` namespace the signed-in user is allowed to see: `ProxyGroup`s and proxy pods, `ServerGroup`s and `Server`s, phases and routing flags (`registered`, `retiring`, `draining`, `held`, `joinsClosed`, `stale`, `unschedulable`), TPS/MSPT, JVM heap, pod CPU and memory against requests and limits, online players, live matches, and the cloud event feed.
- Expose fleet controls matching `/cloud` plus proxy force-stop: retire (server or proxy), unretire (server), scale/pin and reset (`Ephemeral` group, `0..maxReplicas`, up to `7d`), start/stop/delete (`OnDemand` members and worlds), start/end matches, and force-stop (both `Server` and hung proxy pods, with a 1-second grace period).
- Provide a live console for both servers and proxies: stream container logs through `pods/log` (`Follow`, `TailLines`, and `Previous` for crashed containers) and write console commands to PID 1's open stdin through `pods/attach`, gated by `Network.spec.commands.execute: true`.
- Authenticate users through a ForwardAuth reverse proxy (Authentik defaults `X-authentik-username` and pipe-separated `X-authentik-groups`) and authorize them across four distinct roles (`view`, `logs`, `operate`, `console`), optionally scoped per `Network` namespace.
- Ship a self-contained frontend embedded into the operator binary (`//go:embed`) in the Spawnery Zen theme (Catppuccin Mocha/Latte, Peach accent, self-hosted JetBrains Mono and IBM Plex Sans), with no external CDN requests and no npm build toolchain.

### Non-goals

- Editing declarative `Network`, `ServerGroup`, or `ProxyGroup` specs from the browser. Manifests and GitOps remain the source of truth, as with `/cloud`.
- Built-in user accounts, password storage, or an OIDC session engine in the operator. Authentication belongs to the ForwardAuth proxy in front of the Service.
- Historical time-series charts or multi-day log retention. Prometheus/Grafana (`metrics.dashboard`) and cluster log shipping cover history; this interface shows live state and live container logs.
- Arbitrary container shell execution (`pods/exec`).

### Anti-goals

- Trusting ForwardAuth headers on an open cluster port. When `web.enabled` and `networkPolicy.enabled` are both true, the chart refuses to render unless `web.networkPolicy.from` names at least one peer (typically the ingress controller). The operator also supports `--web-trusted-proxy` CIDRs checked against the TCP peer address.
- Starting unconfigured. The operator refuses `--web-bind-address` when no `--web-role` is given, and the chart refuses `web.enabled: true` with an empty `web.auth.roles` list.
- Rolling game servers or proxies on upgrade. Nothing in `internal/podspec` or `agent.proto` changes, so `DesiredServerHash`, `DesiredProxyHash`, and `imageVersion` do not move.
- Exhausting operator memory from open browser tabs. Concurrent SSE clients, concurrent `pods/log` streams, line buffers, and `metrics.k8s.io` reads are bounded.

## 3. Serving from the leader and standby replicas

The live network picture (`agent.Registry`, `match.Registry`, online player usernames, `cloudevent` fan-out, and gRPC agent sessions) exists only in the active leader's memory. A separate `spawnery-web` Deployment reading CRDs from the API server would miss TPS, heap, player names, live events, and match orders unless the operator grew a second internal RPC surface just to proxy them. Serving HTTP from the operator leader avoids that extra hop, keeps one container image, and keeps UI and operator on the same version.

### 3.1 Leader-bound runnable and Service

`internal/webserver.Server` implements `manager.Runnable` with `NeedLeaderElection() bool { return true }` and exposes `Serving() <-chan struct{}`, closed once its TCP listener is bound.

Because the chart runs `operator.replicas: 2` by default and every replica passes `/readyz`, a selector-based Service would send browser traffic to standbys that hold no agent streams. The web interface reuses the selectorless Service and `EndpointSlice` mechanism built for the agent endpoint (`2026-11-11-operator-standby-replicas-design.md`):

- A separate selectorless Service `spawnery-operator-web` (`podspec.WebServiceName`, port `web.port`, default `8082`, port name `web`) is rendered when `web.enabled: true`. Keeping it separate from `Service/spawnery-operator` (`9443`) leaves `NetworkPolicy/spawnery-operator-agent` untouched for managed pods while `NetworkPolicy/spawnery-operator-web` admits only `web.networkPolicy.from` to `web.port`.
- `internal/agentendpoint.Publisher` gains an optional `PortName string` field, defaulting to `"agent"` when empty. Slice names become `<service>-<portName>-<family>`, which leaves the existing `spawnery-operator-agent-ipv4`/`-ipv6` names unchanged. When `--publish-agent-endpoint` and `--web-bind-address` are both active, `cmd/spawnery-operator/main.go` registers a second `Publisher` for `spawnery-operator-web` (`PortName: "web"`), waiting on `webServer.Serving()`.
- No new RBAC permissions are needed in `RequiredNamespaced`: `endpointslices`, `endpoints`, and `services` `get` in the operator namespace are already granted.

### 3.2 Failover and lease safety

Every mutating HTTP handler and console command checks `leaseguard.Guard.Fresh()` (and calls `Confirm(ctx)` before `pods/attach` or `ForceStopProxy`), matching `KubeWriter`. A leader resuming after a freeze past its lease returns `503 Service Unavailable` instead of acting behind its successor.

On graceful shutdown (inside `gracefulShutdownTimeout = 7s`), the web server cancels open SSE, log, and attach contexts, drains in-flight requests, and its `Publisher` withdraws the `spawnery-operator-web` `EndpointSlice`. Open browser `EventSource` connections reconnect automatically and land on the new leader.

## 4. Authentication, roles, and CSRF

### 4.1 ForwardAuth headers and peer check

| Flag | Default | Meaning |
|---|---|---|
| `--web-bind-address` | empty (off) | Listen address for HTTP, e.g. `:8082`. |
| `--web-user-header` | `X-authentik-username` | Request header carrying the authenticated username. Refused if empty while `--web-bind-address` is set. |
| `--web-groups-header` | `X-authentik-groups` | Request header carrying the user's group memberships. Refused if empty while `--web-bind-address` is set. |
| `--web-groups-separator` | `\|` | Separator splitting `--web-groups-header` into group names. Authentik's ForwardAuth outpost joins groups with `\|`, so names with spaces or commas such as `authentik Admins` parse intact. Installations using `oauth2-proxy` set `,`. Empty means each header line is one group. |
| `--web-role` | none (repeatable) | `<role>[@<namespace>]:<group>`. At least one is required when `--web-bind-address` is set. |
| `--web-trusted-proxy` | none (repeatable) | Optional IP or CIDR (`netip.Prefix`) checked against `r.RemoteAddr`. When set, peers outside every prefix receive `403 Forbidden` before any auth header is read. |

All header lines for `--web-groups-header` are split on `--web-groups-separator`, whitespace-trimmed, and deduplicated.

- Missing or blank user header: `401 Unauthorized` (JSON on `/api/*`, minimal Zen status page on `/`).
- Present user header matching no configured role grant (or none in the target namespace): `403 Forbidden`, naming no network or server.

### 4.2 Role lattice

Grants follow `<role>[@<namespace>]:<group>`, where `<role>` is one of four values, optional `@<namespace>` restricts the grant to one DNS-1123 namespace label (omitted means every `Network` namespace the operator watches), and `<group>` is the exact text after the first `:`.

| Role | Implies | Grants |
|---|---|---|
| `view` | — | Network snapshots, groups, servers, proxies, resource usage, players, matches, and the live SSE state and event stream. |
| `logs` | `view` | Streaming container logs (`pods/log`, current and previous container). |
| `operate` | `view` | Fleet lifecycle mutations: `retire`, `unretire`, `scale` pin and reset, on-demand `start`/`stop`/`delete`, `match start`/`end`. Does **not** imply `logs`, so moderators who retire or scale servers need not read raw logs that may contain player IP addresses. |
| `console` | `view`, `logs`, `operate` | Sending commands to container stdin (`pods/attach`, subject to `Network.spec.commands.execute`) and `forcestop` (servers and proxy pods). |

Effective capabilities for a user in namespace `N` are the union of every matching grant whose `<namespace>` is empty or `N`, intersected with the operator's `--namespace` flag when set. A developer in both a `logs` group and an `operate` group holds `{view, logs, operate}` without holding `console`.

### 4.3 CSRF and browser headers

Because ForwardAuth relies on cookies sent automatically by the browser, `/api/v1/` is wrapped with Go's standard `http.NewCrossOriginProtection()` and every non-`GET`/`HEAD` request must also carry `X-Spawnery-UI: 1`. When `Sec-Fetch-Site` is absent (for example over plain HTTP on a private network), `Origin` is matched against `X-Forwarded-Host` (plus `X-Forwarded-Port` when omitted) before falling back to `Host`. The server emits no `Access-Control-Allow-*` headers, so cross-origin `fetch` calls fail preflight and HTML `<form>` submissions cannot set the header.

HTML and static responses carry:
- `Content-Security-Policy: default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'`
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: no-referrer`

## 5. HTTP API, live stream, and mutations

All JSON responses live under `/api/v1/`. Errors return `{"error": "<message>"}` with an appropriate HTTP status (`400`, `401`, `403`, `404`, `409`, `503`).

### 5.1 Read endpoints and SSE

- `GET /api/v1/me`: returns the authenticated `user`, `groups`, and accessible `networks` (`namespace`, `name`, `executeEnabled`, `capabilities`). Only namespaces that hold a `Network` object and grant the user at least `view` appear.
- `GET /api/v1/networks/{namespace}/snapshot` (`view`): returns the full picture of one `Network`, combining:
  - `netstate.Source` (`ForProxies` audience, so `OnDemand` groups and private servers are visible to authorized web users),
  - `netstatus.Source` (pod CPU/memory against requests/limits from `metrics.k8s.io`, TPS/MSPT, age, node),
  - `agent.Registry` (`heapUsedBytes`, `heapMaxBytes`, `serverVersion`),
  - `match.Registry` (live matches with player seats resolved against the online roster), and
  - CR fields (`Network` conditions and changeover budget, `ProxyGroup` and `ServerGroup` changeover stage, software/image, expose address, conditions, active `ScaleBoost` pins, `OnDemand` `memberResources` bounds).
  Snapshot assembly is coalesced and cached per namespace for 2 seconds (`singleflight`), so multiple open browser tabs share one `metrics.k8s.io` read.
- `GET /api/v1/networks/{namespace}/events` (`view`, `text/event-stream`): sends an initial `event: snapshot` immediately, forwards `event: cloudevent` from `cloudevent` fan-out (`webserver.Hub` registers as a sink beside `Backends` and `Proxies`), pushes `event: snapshot` when `statepush.Notifier` fires (throttled at 1 s), and sends a periodic 5-second `event: snapshot` while at least one client watches that namespace so `ageSeconds`, TPS/MSPT/heap, and metrics stay fresh without client polling. Concurrent SSE connections are capped at `MaxSSEClients = 64` across the operator (`503` when full); slow subscribers are dropped without blocking the hub.

### 5.2 Lifecycle mutations

Every mutation logs the action with `issuer` (the ForwardAuth username, clipped to 64 runes), checks `Lease.Fresh()`, and reuses the operator's existing write paths:

| Endpoint | Role | Action |
|---|---|---|
| `POST /api/v1/networks/{ns}/instances/{name}/retire` | `operate` | `Writer.Retire`: retires a `Server` (`spec.retire: true`) or a proxy pod (`spawnery.cloud/retire-requested`). |
| `POST /api/v1/networks/{ns}/servers/{name}/unretire` | `operate` | `Writer.Unretire`: clears `spec.retire` and sets `spec.hold: true`. |
| `POST /api/v1/networks/{ns}/servers/{name}/stop` | `operate` | `Writer.StopServer`: graceful drain and stop of an `OnDemand` member. |
| `POST /api/v1/networks/{ns}/instances/{name}/forcestop` | `console` | Kills a `Server` (`Writer.ForceStop` + Warning `ForceStopped` event on `Server`) or a hung proxy pod (`Writer.ForceStopProxy` + Warning `ForceStopped` event on the `Pod`). |
| `POST /api/v1/networks/{ns}/groups/{group}/scale` | `operate` | Body `{"replicas": N, "durationSeconds": D}` (`0..maxReplicas`, default `3600`, max `604800`) via `Writer.Headroom` + `Writer.Pin`. Pinning below `minReplicas` is allowed, matching proxy authority. |
| `DELETE /api/v1/networks/{ns}/groups/{group}/scale` | `operate` | `Writer.StopBoosts`: removes all pins and boosts on the group. |
| `POST /api/v1/networks/{ns}/groups/{group}/members` | `operate` | Body `{"key": "...", "resources": {...}}` via `Writer.StartServer`. |
| `DELETE /api/v1/networks/{ns}/groups/{group}/members/{key}` | `operate` | `Writer.DeleteServer`: deletes an `OnDemand` member and its world claim. |
| `POST /api/v1/networks/{ns}/matches` | `operate` | Body `{"game": "...", "attributes": {...}}` via exported `agentServer.StartMatch`. |
| `DELETE /api/v1/networks/{ns}/matches/{id}` | `operate` | Via exported `agentServer.EndMatch`. |

`KubeWriter.ForceStop` keeps returning `ErrNotAServer` for proxy names so `/cloud forcestop` stays unchanged. A new `KubeWriter.ForceStopProxy(ctx, namespace, name)` checks `Lease.Fresh()`, verifies the pod carries `spawnery.cloud/managed-by: spawnery-operator` and `spawnery.cloud/role: proxy`, deletes the pod with `GracePeriodSeconds(1)` (never 0, avoiding force-delete before kubelet stops the container), and lets `ProxyGroupReconciler` replace it to meet `spec.replicas`.

## 6. Console (`pods/log` and `pods/attach` stdin)

### 6.1 Pod eligibility

Both log streaming and stdin writes check the target pod first: it must live in `{namespace}`, carry `spawnery.cloud/managed-by: spawnery-operator`, carry `spawnery.cloud/role` equal to `server` or `proxy` (selecting container `minecraft` or `velocity`), and belong to that namespace's `Network`. Other pods in the same namespace (databases, sync jobs, preparation pods) are refused with `404`.

### 6.2 Log streaming (`pods/log`)

`GET /api/v1/networks/{namespace}/instances/{name}/logs?tail=200&previous=false` (`logs` or `console`, `text/event-stream`):

- Bounds `tail` to `1..2000` (default `200`).
- Opens `clientset.CoreV1().Pods(namespace).GetLogs(name, opts).Stream(ctx)` with `Follow: !previous`.
- Scans line by line with a 64 KiB buffer, clipping lines above 4096 runes, and emits `event: line` (`{"text": "..."}`) and `event: end` on EOF.
- Caps active log streams across the operator at `MaxLogStreams = 16` (~1 MiB worst-case scanner memory; `503` beyond the cap). Closing the browser tab cancels `r.Context()` and closes the upstream stream immediately.

### 6.3 Stdin command input (`pods/attach`)

`POST /api/v1/networks/{namespace}/instances/{name}/console` (`console`), body `{"command": "say hello"}`:

- Checks `Lease.Fresh()` and `Lease.Confirm(ctx)` so a deposed leader cannot write to a pod's stdin.
- Requires `Network.ExecuteEnabled()` (`spec.commands.execute: true`); otherwise returns `403` with `"execute is not enabled on this network"`. The doc comment on `NetworkCommands.Execute` in `api/v1alpha1/network_types.go` is updated to state that it governs web console input alongside `/cloud execute`.
- Sanitizes `command`: trims surrounding whitespace, strips at most one leading `/` (so typing `/say hi` out of chat habit still works on Paper and Velocity stdin, which expect no leading slash), rejects empty commands, rejects commands longer than 256 runes (`ExecuteMaxCommandLength`), and rejects any control character (`r < 0x20 || r == 0x7f`) so one request cannot inject a newline and smuggle a second command.
- Requires the target pod to be `Running` with zero `DeletionTimestamp`.

**Why an on-demand `io.Pipe` attach pool is required:** `BuildServerPod` and `BuildProxyPod` already set `Stdin: true` (`StdinOnce: false`, `TTY: false`), and both entrypoints run `exec java` as PID 1. However, in `k8s.io/client-go/tools/remotecommand`, `Executor.StreamWithContext` on `pods/attach` (`Stdin: true, Stdout: false, Stderr: false`) does not return when the local `Stdin` reader reaches `io.EOF`; it waits until the container exits or the context is cancelled. A one-shot `StreamWithContext(strings.NewReader(...))` per command would hang until its timeout or race context cancellation against kubelet flushing the bytes.

Instead, `StdinPool` keeps at most one attach session per `(namespace, podName, podUID)` backed by an `io.Pipe` and `remotecommand.NewFallbackExecutor` (`NewWebSocketExecutor` with `GET` primary, `NewSPDYExecutor` with `POST` fallback; both come from `k8s.io/client-go v0.36.0`, pulling in its transitive `k8s.io/streaming`, `github.com/gorilla/websocket`, and `github.com/moby/spdystream` indirect entries in `go.mod`/`go.sum` and updating `flake.nix`'s `vendorHash`):

1. A per-pod mutex serializes writes so concurrent commands never interleave bytes mid-line.
2. The first command opens the attach stream and writes `command + "\n"` to the `io.PipeWriter` (with a 5-second write deadline); later commands reuse the open stream immediately.
3. Keying sessions by `pod.UID` keeps a recreated persistent pod from reusing a dead pipe.
4. An idle timer (2 minutes without a command) or server shutdown cancels the session context. Because `StdinOnce` is `false`, containerd detaches the client while keeping PID 1's stdin open. If a cached write hits a broken pipe, the pool drops that session and reconnects once.

Every accepted command is logged (`"running a web console command"`, with `network`, `namespace`, `target`, `role`, `issuer`, `command`) and recorded as a `Normal` `CommandExecuted` event on the `Server` object (for servers) or the proxy `Pod` (for proxies): `"<issuer> ran <command> from the web console"`. Command output is never written to events.

## 7. RBAC

Three permissions are added to `RequiredCluster` in `internal/rbacaudit/required.go` and via `+kubebuilder:rbac` markers in `internal/webserver/`:

| Group | Resource | Subresource | Verb | Why |
|---|---|---|---|---|
| `""` | `pods` | `log` | `get` | Stream container logs of managed server and proxy pods. |
| `""` | `pods` | `attach` | `get` | `remotecommand.NewWebSocketExecutor` opens `pods/attach` with `GET`. |
| `""` | `pods` | `attach` | `create` | `remotecommand.NewSPDYExecutor` fallback opens `pods/attach` with `POST`. |

`rbacaudit.Checker` checks all three at startup and on its periodic interval. No `pods/exec` permission is granted.

## 8. Helm chart

`charts/spawnery/values.yaml` gains a `web` block (off by default) validated by `charts/spawnery/values.schema.json`:

```yaml
web:
  enabled: false
  port: 8082
  auth:
    userHeader: X-authentik-username
    groupsHeader: X-authentik-groups
    groupsSeparator: "|"
    trustedProxies: []
    roles: []
    # - role: console
    #   groups: ["admins"]
    #   namespaces: []
  networkPolicy:
    from: []
    # - namespaceSelector:
    #     matchLabels:
    #       kubernetes.io/metadata.name: traefik
  ingress:
    enabled: false
    className: ""
    annotations: {}
    hosts: []
    tls: []
```

Template guards in `charts/spawnery/templates/web.yaml`:
- `web.enabled` with empty `web.auth.roles` fails rendering and names `web.auth.roles`.
- `web.enabled` and `networkPolicy.enabled` with empty `web.networkPolicy.from` fails rendering and names `web.networkPolicy.from`.
- `web.enabled` and `web.ingress.enabled` with empty `web.ingress.hosts` fails rendering and names `web.ingress.hosts`.

When `web.enabled` is true, the chart adds port `web` (`web.port`) and the `--web-*` flags to `Deployment/spawnery-operator`, renders selectorless `Service/spawnery-operator-web`, renders `NetworkPolicy/spawnery-operator-web` (when `networkPolicy.enabled` is true), and optionally renders `Ingress/spawnery-operator-web`.

## 9. Frontend

Embedded from `internal/webserver/ui/` via `//go:embed`: plain HTML, CSS, and vanilla ES modules (`index.html`, `zen.css`, `api.js`, `app.js`, `console.js`, `favicon.svg`, and self-hosted woff2 subsets of JetBrains Mono and IBM Plex Sans). No Node.js or npm toolchain enters `flake.nix`.

The UI adopts the Spawnery Zen theme (`docs/assets/stylesheets/zen.css`): Catppuccin Mocha default with a Latte light toggle stored in `localStorage`, Peach accent (`#fab387` on Mocha, `#fe640b` / `#b44201` on Latte), no decorative borders, `16px`/`10px`/`8px` radii, JetBrains Mono for the top bar, identifiers, metrics, badges, and console, and IBM Plex Sans for dialog text.

Layout:
- **Top bar:** Network selector (hidden when only one namespace is accessible), fleet totals (players, ready servers, ready proxies, CPU and memory bars), Mocha/Latte toggle, signed-in username and capability badges.
- **Numbered workspace tabs:**
  1. `Fleet`: `ProxyGroup` cards with each proxy pod (`Ready`/`Draining`/`Retiring`, players/slots, CPU/RAM/heap, node, age, **Console**, **Retire**, **Force stop**) and `ServerGroup` cards (kind, replicas, free slots, lowest TPS, active pin banner with **Scale / Reset**, or **Start member** for `OnDemand`, and each `Server` row with phase and routing pills, players/playableSlots, TPS/MSPT, CPU/RAM/heap, matches `used/places`, node, age, **Console**, **Retire / Unretire**, **Stop**, **Force stop**). Filter bar by name, group, phase, or node.
  2. `Matches & Players`: live matches table (`Start match` / `End`) and searchable online player roster (clicking a player's server jumps to it).
  3. `Events`: live cloud event feed (`Normal` and `Warning`, filterable by group or warnings only).
- **Console drawer:** Opens for any server or proxy. Streams `pods/log` into safe `textContent`-only DOM nodes (stripping ANSI CSI sequences and Minecraft `§` colour codes so hostile player chat can never inject HTML), pauses auto-scroll when scrolled up with a "Jump to bottom" pill, switches between `Current` and `Previous crash` logs, and has a command input with up/down history at the bottom (disabled with a clear reason if the user only holds `logs` or if `Network.spec.commands.execute` is off).
- Buttons for capabilities the user lacks are hidden; destructive actions (`Force stop`, `Scale to 0`, `Delete world`) require an inline confirmation naming the affected server/group and current player count.

## 10. Testing and rollout

- **Unit tests (`internal/webserver`):** ForwardAuth header parsing (Authentik `|` separator, multi-word groups, multiple header lines, custom separator), `trustedProxies` CIDR enforcement, role lattice and namespace scoping, CSRF (`CrossOriginProtection` + `X-Spawnery-UI`), snapshot 2 s cache coalescing, SSE fan-out and slow-client eviction, `ManagedPod` guard refusing foreign pods, command sanitization (control chars, leading `/`, length limit), `StdinPool` reuse across commands, reconnect on broken pipe, `pod.UID` invalidation, and idle detach.
- **Envtest (`internal/agentendpoint`, `internal/agentserver`, `internal/rbacaudit`, `cmd/spawnery-operator`):** `Publisher` with `PortName: "web"`, `ForceStopProxy`, RBAC audit with the three new subresource grants, Helm values schema and fail-guard tests, operator startup refusal without `--web-role`, and flag documentation sync (`flags_docs_test.go`).
- **End-to-end (`test/e2e/web_test.go`, `kind`):** installs chart with `web.enabled=true`, checks `401`/`403`, reads live server and proxy snapshots + SSE events as `view`, streams real Paper and Velocity logs as `logs`, sends two consecutive commands to Paper stdin and two to Velocity stdin via `pods/attach` as `console` and verifies their output in `pods/log` plus `CommandExecuted` events, retires a server as `operate`, and verifies `DesiredServerHash`/`DesiredProxyHash` goldens are unchanged.
- **Versions:** Minor bump for `operatorVersion` and chart version in the release PR after merge; `imageVersion` stays unchanged.
