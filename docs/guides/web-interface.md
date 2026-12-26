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

Five roles control what a signed-in user can see and do:

| Role | Implies | Access |
|---|---|---|
| `view` | — | Live fleet state: groups, servers, proxies, TPS, MSPT, heap, pod CPU and memory, matches, online players, and the cloud event stream. |
| `logs` | `view` | Live and previous-crash container logs (`pods/log`). |
| `operate` | `view` | Fleet actions: retire, unretire, scale pin and reset, on-demand start/stop/delete, and match start/end. |
| `console` | `view`, `logs`, `operate` | Container stdin commands (`pods/attach`) and force-stop for both servers and proxies. |
| `watch` | `view` | The live 3D view of a server's worlds, with the position of every player in them. |

No other role includes `watch`, not even `console`: seeing where each player
stands and what they have built is a grant of its own. Add the group to a
`watch` entry as well if its members should have it.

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

## The pages

**Network** lists every group with its servers, how full each one is, and the
last hour of players and slots. What needs attention stands above the list, in
words, and links to the place. The number on the tab, the page title and the
browser tab's icon carry the same signal, so a tab in the background shows it
too.

**A server, proxy or group** has a page of its own. Its address names the
network's namespace, can be shared and survives a reload. The page of a server
or proxy shows the console next to the last 15 minutes of players, TPS, CPU,
memory and heap, and below them who is online, how players reached it, its
matches and its events. The console reads `pods/log` of managed servers and
proxies only. It can filter lines and show the log from before the last
restart. The page of a group holds the controls for its size, its on-demand
members and its games.

**Topology** draws how players get from the entry address through the proxies
to the servers. Thicker lines carry more players, and a player who changes
servers crosses the page as a dot. Pointing at a card, or picking a node at the
top, highlights what hangs on it.

`What if it fails?` on that page takes out the nodes, proxies, groups or
servers you click, on the page alone, and says how many players would be moved,
could rejoin or would be disconnected. It follows the proxies' fallback rules
and the free slots of the moment. Join permissions are not part of it, so a
fallback group that turns some players away takes fewer than it says.

**Matches**, **Players** and **Events** list the whole network. Events can be
filtered by text and narrowed to one group or to warnings.

`Ctrl+K` or `/` searches servers, proxies, groups and players, and the keys `1`
to `5` switch pages. `Escape` shrinks an enlarged console, and otherwise goes
from the page of a server, proxy or group to **Network**.

### Inside a world

With the `watch` role, clicking a ready server in **Topology** flies into its
world, and the server's page has a `Fly in` button. Scroll or pinch to zoom, drag
to move, and click a player to follow them, also to another world or server. The
server's other worlds are in the list at the top left. `Escape` leads back.

The view shows the surface of the chunks the server has loaded, and it never
loads or generates one. Around players there is something to see; an empty
server may show nothing at all. A player inside a house or a cave shines
through it.

The view costs the server nothing until somebody opens it. While it is open, the
agent spends at most 1 ms of each tick on it, and it pauses while ticks take
longer than 45 ms. It stops when the last viewer leaves. If the operator goes
away without saying so, the agent stops 30 seconds after it last heard from it.

At most 8 servers can be watched at once, by at most 16 viewers together.
Viewers of the same server share one watched area of up to 33 × 33 chunks. If
two of them look at places too far apart, the server follows whoever moved last
and the other is told so.

The view needs a browser with WebGL 2 and a server whose agent is new enough to
send its world. A server running an older image opens its page instead.

### What the colours mean

| Colour | Meaning |
|---|---|
| green | runs as it should |
| yellow | worth watching: below 18 TPS, heap at 90 % or more, CPU at 97 % of its limit or more, an agent that stopped reporting, a server that was ready and no longer is, or a condition that reports a problem which does not stop the group |
| red | needs someone: below 15 TPS, no node has room, a failed server, a group that is `Degraded` or not accepted, or a forwarding secret that cannot be read (`ForwardingSecretResolved` is `False`) |
| grey | neither good nor bad: starting, stopping, finished, retiring, held, closed to joins, or `Outdated`, a pod from before the last change to its group |

### What it remembers

The leader keeps the last hour per group, the last 15 minutes per instance and
the last 500 events per network, all in memory. After a restart or a change of
leader the charts start empty and fill up again, and a stretch without a
measurement stays a gap. CPU and memory need a metrics server; without one the
page says that they are not measured.

## What the controls do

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
- **Start and end matches**: matches `/cloud match start` and `/cloud match end`.
  A start takes optional attributes, for example `map=desert`.

A button is only there for users whose role allows it. Anything that cannot be
undone, or that players would notice, asks first.

For the full list of chart keys and CLI flags, see
[Chart values](../reference/chart-values.md) and
[Operator flags](../reference/operator-flags.md).
