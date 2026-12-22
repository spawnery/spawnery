# Web interface

The operator can serve a browser interface for inspecting networks, reading
container logs, running console commands, and retiring, scaling, or stopping
instances. It is off by default.

Only the active leader serves it. The chart creates a selectorless Service
named `spawnery-operator-web` (port `8082` by default), and the leader writes
its own pod address into the `EndpointSlice`, the same way the agent Service
works. When leadership moves, the slice follows the new leader and open browser
tabs reconnect on their own.

## Turning it on

The operator does not store passwords or run its own login flow. Put it behind
a ForwardAuth reverse proxy that sets a username header and a groups header on
each request, and tell the chart which groups get which roles.

With `networkPolicy.enabled: true` (the default), the chart refuses to render
unless `web.networkPolicy.from` names the pods allowed to reach port `8082`.
It also refuses an empty `web.auth.roles` list, and an enabled Ingress with no
hosts.

```yaml
web:
  enabled: true
  auth:
    roles:
      - role: view
        groups: ["minecraft-viewers"]
      - role: logs
        groups: ["minecraft-developers"]
      - role: operate
        groups: ["minecraft-moderators"]
      - role: console
        groups: ["minecraft-admins"]
  networkPolicy:
    from:
      - namespaceSelector:
          matchLabels:
            kubernetes.io/metadata.name: traefik
  ingress:
    enabled: true
    className: traefik
    annotations:
      traefik.ingress.kubernetes.io/router.entrypoints: websecure
      traefik.ingress.kubernetes.io/router.middlewares: traefik-authentik@kubernetescrd
    hosts:
      - panel.example.com
    tls:
      - secretName: panel-example-com-tls
        hosts:
          - panel.example.com
```

The default header names match Authentik's ForwardAuth outpost:
`X-authentik-username`, `X-authentik-groups`, and `|` as the group separator
(so group names with spaces or commas parse intact). For `oauth2-proxy` or
another proxy, override `web.auth.userHeader`, `web.auth.groupsHeader`, and
`web.auth.groupsSeparator` (for example `,`). Setting `groupsSeparator` to an
empty string treats each header line as one group. When `Sec-Fetch-Site` is
absent (for example over plain HTTP on a private network), cross-origin checks
match `Origin` against `X-Forwarded-Host` (plus `X-Forwarded-Port` when
omitted) before falling back to `Host`.

### Traefik and Authentik ForwardAuth

Create a Traefik `Middleware` in the `traefik` namespace pointing at your
Authentik outpost, and forward the username and groups headers to the backend:

```yaml
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata:
  name: authentik
  namespace: traefik
spec:
  forwardAuth:
    address: http://authentik-outpost.authentik.svc.cluster.local:9000/outpost.goauthentik.io/auth/traefik
    trustForwardHeader: true
    authResponseHeaders:
      - X-authentik-username
      - X-authentik-groups
```

In Authentik, create a Proxy Provider in *Forward auth (single application)*
mode for `https://panel.example.com` and attach it to the outpost. If your
cluster does not enforce `NetworkPolicy`, also set `web.auth.trustedProxies` to
the ingress controller's pod CIDR so the operator checks the TCP peer address
before reading any auth header. See
[Network boundaries](../explanation/network-boundaries.md#the-web-interface-trust-boundary).

## Roles and namespace scoping

Four roles control what a signed-in user can see and do:

| Role | Implies | Access |
|---|---|---|
| `view` | — | Live fleet state: groups, servers, proxies, TPS, MSPT, heap, pod CPU and memory, matches, online players, and the cloud event stream. |
| `logs` | `view` | Live and previous-crash container logs (`pods/log`). |
| `operate` | `view` | Fleet actions: retire, unretire, scale pin and reset, on-demand start/stop/delete, and match start/end. |
| `console` | `view`, `logs`, `operate` | Container stdin commands (`pods/attach`) and force-stop for both servers and proxies. |

`operate` does not imply `logs`, and `logs` does not imply `operate`. Moderators
who retire or scale servers do not automatically see raw logs (which often carry
player IP addresses), and developers reading logs cannot mutate the fleet unless
they also belong to an `operate` group. A user in several groups gets the union
of their capabilities.

Each role entry can list `namespaces` to restrict the grant to specific
`Network` namespaces:

```yaml
web:
  auth:
    roles:
      - role: console
        groups: ["minecraft-admins"]
      - role: logs
        groups: ["minecraft-developers"]
        namespaces: ["minecraft-staging"]
      - role: operate
        groups: ["minecraft-developers"]
        namespaces: ["minecraft-staging"]
```

An empty `namespaces` list applies to every `Network` namespace the operator
watches. Requests without a user header get `401 Unauthorized`; signed-in users
who match no role get `403 Forbidden`.

## Console input

Reading container logs works as soon as a user has `logs` or `console`. Sending
commands to a server or proxy's stdin is off until the `Network` opts in:

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: Network
metadata:
  name: production
  namespace: minecraft
spec:
  commands:
    execute: true
```

This is the same switch that gates `/cloud execute`. Leaving it off keeps the
console read-only for every role; turning it on lets any user with `console`
in that network run arbitrary console commands on its servers and proxies, with
no command allowlist.

Console commands are written directly to the `minecraft` or `velocity`
container's stdin over `pods/attach`, so they work on proxies as well as game
servers and without waiting for an agent plugin. A single leading `/` is
stripped automatically. Control characters (including newlines) and commands
longer than 256 characters are refused. Every accepted command is logged by the
operator and recorded as a `CommandExecuted` event on the `Server` (or on the
proxy `Pod`), naming the ForwardAuth user and the command, never the output.

## What the controls do

- **Fleet**: shows `ProxyGroup`s and `ServerGroup`s with status flags
  (`Ready`, `Retiring`, `Draining`, `Held`, `Joins closed`, `Stale`,
  `Unschedulable`), player counts, TPS/MSPT, JVM heap, and pod CPU/memory
  against requests and limits.
- **Retire and unretire**: matches `/cloud retire` and `/cloud unretire`.
  Retiring stops new joins and drains players out; unretiring a server brings
  it back into rotation and sets `spec.hold: true`.
- **Scale and reset**: pins an `Ephemeral` group to an exact replica count
  (`0` up to `maxReplicas`, up to 7 days) using an `Exact` `ScaleBoost`, or
  clears all pins and boosts on the group.
- **On-demand members**: starts a member by key (with optional resource
  overrides within the group's bounds), stops it gracefully, or deletes it
  along with its world claim.
- **Force stop** (`console`): kills a server pod or a hung proxy pod with a
  1-second grace period and records a `ForceStopped` warning event naming the
  issuer. Unsaved world state is lost.
- **Matches and players**: lists live matches with `Start match` and `End`
  actions, and shows online players with a jump link to their server.
- **Events**: streams cloud events live, filterable by group or warnings only.
- **Console drawer**: streams `pods/log` for any managed server or proxy pod,
  with a toggle for the previous crashed container (`previous=true`) and a
  command bar at the bottom. Other pods in the namespace are never exposed.

For the full list of chart keys and CLI flags, see
[Chart values](../reference/chart-values.md) and
[Operator flags](../reference/operator-flags.md).
