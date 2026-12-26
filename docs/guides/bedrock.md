# Bedrock players through the proxies

A proxy that runs the [Geyser](https://geysermc.org) plugin lets Bedrock
Edition players join a Java network. They come in on a second port, 19132 by
default, and that port needs TCP and UDP: a client opens its connection over
TCP, is told an address, and sends the game to that address over UDP.

`spec.bedrock` on a `ProxyGroup` opens the port and tells Geyser that address:

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: ProxyGroup
metadata:
  name: gateway
  namespace: minecraft
spec:
  expose:
    type: LoadBalancer
    loadBalancer: {}
  bedrock:
    port: 19132          # where Geyser listens in the pod; this is the default
    expose:
      type: NodePort
      nodePort:
        port: 30132      # the same number for TCP and UDP
```

Without the block nothing is opened. Setting it rolls the group once.

## What you bring

- **Geyser itself**, through [`extraPlugins`](plugins-from-a-volume.md). It
  has to be a build that reads `GEYSER_*` environment variables; its log then
  says `set from environment variable GEYSER_BEDROCK_PORT`.
- **OpenSSL 3, if you set your own `spec.image`.** The `nethernet` transport
  loads a native library that needs `libssl.so.3` and `libcrypto.so.3`.
  Spawnery's proxy images have both. Where they are missing the proxy still
  turns `Ready` and nothing answers Bedrock players; only Geyser's log says
  that the library did not load.
- **One identity for all proxies.** Geyser creates
  `plugins/Geyser-Velocity/nethernet/identity.pem` on its first start and
  clients remember it. A proxy pod starts with an empty disk, so without a
  shared file every new proxy is a new server to them, and each player has to
  confirm it again. Take the file from one start and put it into the
  `extraPlugins` source as `Geyser-Velocity/nethernet/identity.pem`.
- **Floodgate and its `key.pem`**, if Bedrock players should join without a
  Java account. The key has to be the same everywhere for the same reason; it
  goes into the source as `floodgate/key.pem`.

Both files are private keys, so treat the image or claim that carries them
like a Secret. Do not mount them below `/data/plugins`: the container runtime
creates the missing parent directories owned by root, the entrypoint can then
not copy any plugin there, and the proxy does not start.

Leave Geyser's `transport` on `nethernet`, its default. `both` adds the older
protocol on a second UDP port, which `spec.bedrock` does not open.

## The four ways in

`bedrock.expose` takes the same block as [`spec.expose`](expose-strategies.md),
and always beside it: Bedrock never shares the game's Service or number.

| `type` | What is created | What Geyser tells clients |
|---|---|---|
| `HostPort` | a TCP and a UDP `hostPort` on the proxy container, no Service | the pod's own node, with your `port` |
| `NodePort` | a Service `<group>-bedrock` with one node port for both protocols | the pod's own node, with the node port |
| `ClusterIP` | a Service `<group>-bedrock` | `clusterIP.address`; without a port, 19132 |
| `LoadBalancer` | a Service `<group>-bedrock` with both protocols on `bedrock.port` | **nothing, you set it** |

The operator hands Geyser two variables: `GEYSER_BEDROCK_PORT` from
`bedrock.port`, and `GEYSER_BEDROCK_SIGNALING_ADVERTISE_ADDRESSES` as in the
table. A variable of the same name in `spec.env` wins, and the operator then
leaves its own out. To move the port, change `bedrock.port` rather than the
variable, or the Service points at a port nothing listens on.

**For `LoadBalancer`** the address exists only once the Service does, and
writing it on the pods would roll the group whenever it changed. Give Geyser a
name or address that leads to the load balancer:

```yaml
  env:
    - name: GEYSER_BEDROCK_SIGNALING_ADVERTISE_ADDRESSES
      value: bedrock.example.net:19132
```

Geyser looks a name up when it starts and does not start its Bedrock side if
the name does not resolve. That goes for `clusterIP.address` as well. Without
the variable it asks public STUN servers for its address, which the group's
network policy does not allow and which would find the way out of the cluster,
not the way in.

**The node's address** is `status.hostIP` of the pod, the one `ADDRESS` shows
for these two types. If players reach the nodes under another address, set the
variable yourself. It is one value for the whole group, so that fits one proxy.
A node whose address is IPv6 needs brackets, which the operator cannot add:
`value: "[$(SPAWNERY_HOST_IP)]:30132"`.

`HostPort` needs what it needs for the game: a namespace whose Pod Security
level allows it and a number inside the Network's
`spec.scheduling.hostPortRange`.

## More than one proxy

A client's TCP connection and its UDP packets have to reach the same proxy,
and a Service picks a proxy for each of them separately.

- With `HostPort` they always do: one proxy per node, and the UDP goes to the
  node that answered.
- With `NodePort` they do as long as each node runs at most one proxy of the
  group. Spread them with a pod anti-affinity in
  [`spec.scheduling`](scheduling.md).
- With `LoadBalancer` and `ClusterIP`, run one proxy in the group unless what
  stands in front sends one client's TCP and UDP to the same pod.

## Updates and drain

Bedrock players are left out of
[`spec.update.transfer`](updates-and-drain.md#moving-players-to-another-proxy).
Geyser answers a transfer by disconnecting the player, so the agent never sends
them one: they stay on a leaving proxy and change servers there. The agent
knows them by the brand Geyser sends, `Geyser`. An agent from an image without
this feature still transfers them, which disconnects them.

**Set `spec.update.maxStaleSeconds` on a group with `spec.bedrock`.** At its
default of 0 an ordinary update or scale-down waits until the last of these
players leaves by themselves, and with `HostPort` the old proxy keeps its node's
port that long. The drain deadline does not end that wait: it counts only while
the node is going away or the player count is unknown.

**That wait only holds with `HostPort`.** A leaving proxy turns NotReady at
once, and kube-proxy drops the UDP flows of a Service to a pod that is not
ready as soon as another one is (read in kube-proxy 1.34's `CleanStaleEntries`,
not measured here). Behind a `<group>-bedrock` Service, Bedrock players
therefore lose their connection when the proxy starts to leave, and have to
join again. Java players do not, because established TCP connections are kept.
Another Service implementation may behave differently.

`HostPort` in turn needs room to roll: the replacement starts before the old
proxy leaves and cannot share its node.

## Network policies

The operator's own policy for a proxy covers what the proxy opens, not what
reaches it, so it blocks neither protocol on this port, and the UDP replies
belong to the connection the client opened. A policy or host firewall of your
own has to admit TCP and UDP. Geyser's calls to outside services on 443 pass
for a group with `onlineMode: true`; an offline group needs a policy of its
own for them.

## Checking it

```bash
kubectl get proxygroup -n minecraft -o wide
```

The `BEDROCK` column shows `status.bedrockAddress`, which stays empty until a
proxy that has the port is ready. The `Bedrock` condition says whether the port
is open as asked:

| Reason | Meaning |
|---|---|
| `Exposed` | the Service is in place, or `HostPort` needs none (`True`) |
| `BedrockServiceNotOwnedByGroup` | something else holds the name `<group>-bedrock`; it is never touched |
| `BedrockServiceRejected` | the API server refused the Service, for example because the node port is taken |

While it is `False` the group's phase is `Degraded`, and Java players still
join. Neither the condition nor the address says that Geyser is running: the
operator does not look. Geyser's own log on the proxy does.

Every field is in the [custom resource reference](../reference/crds.md#proxygroup).
