# Voice stays up on a proxy that is leaving

**Status:** implemented 2026-12-31
**Date:** 2026-12-30
**Changes:** [voice chat through the proxies](2026-10-12-voice-chat-relay-design.md), sections 4 and 5

## 1. What goes wrong today

A proxy group whose voice leaves by its own `NodePort`
(`spec.voice.expose.type: NodePort`) loses voice for every player on a proxy
that is retired, and it does not come back until the player changes proxy:

1. To retire a proxy the operator withdraws its readiness. That keeps new
   players away and leaves the ones it has.
2. The `<group>-voice` Service selects proxy pods, so the pod's endpoint turns
   `ready: false, serving: false` with it.
3. The Service has `externalTrafficPolicy: Local`. On a node without a ready
   endpoint kube-proxy drops the packets. It also deletes the UDP flows that
   led to the endpoint, because its conntrack cleanup keeps only `serving`
   endpoints.
4. After ten seconds without a keepalive Simple Voice Chat (SVC) sends the
   client a fresh secret. The retired proxy still carries the game connection,
   so it rewrites that secret, and it announces its own node again. The client
   tries to authenticate there forever.

If a ready proxy runs on the same node, the flow should move to it, and voice
returns after about ten seconds. The older design describes only that case ("the
UDP flow moves to another proxy").

This was read from kube-proxy 1.37.4 (`CategorizeEndpoints`,
`CleanStaleEntries`), from SVC's sources of 2026-12-24 (`sendKeepAlives`,
`ClientVoicechatConnection`) and from this repository. A live cluster showed the
endpoint of a retired proxy as described. It has not been reproduced with a
client; section 6 does the network half of that.

Readiness answers "may new players come here". Voice needs the answer to "does
the relay in this pod still run", and today it gets the first one.

## 2. The change

The operator writes the endpoints of `<group>-voice` itself. The Service loses
its selector, and the `ProxyGroup` controller keeps one `EndpointSlice` per IP
family in step with the relays that run. The agent Service already works this
way (`internal/agentendpoint`).

This covers every type of `spec.voice.expose` that has a Service: `NodePort`,
`LoadBalancer` and `ClusterIP`. `HostPort` has none and does not depend on
readiness.

No CRD field changes, the agent does not change, and no proxy pod rolls. A
proxy that is already retired when the operator is upgraded gets its voice back.

## 3. Which proxies are endpoints

A pod is an endpoint while it is not being deleted, has an IP, declares the
`voice` port, and either

- is `Ready`, or
- is not `Ready`, but was during the life of the container that runs now, and
  its node is `Ready`.

The second line is read from the pod alone: the container is running, and it
started before the `Ready` condition last changed. Both times come from the
same kubelet, except on a lost node, where the node controller changes the
condition; the node's own state covers that case.

| Proxy | Endpoint | Why |
|---|---|---|
| starting, never ready | no | its relay may not be bound yet |
| ready | yes | |
| retired, players still on it | yes | the case this is about |
| retirement taken back, probe not green yet | yes | the relay never stopped |
| fails its probe for another reason | yes | its players still dial this node |
| container crashed and restarted | not until ready again | the change to not ready is older than the container |
| node not ready | no | the node controller changed the condition, and the pod may be gone |
| being deleted | no | the agent closes the relay on shutdown |

The rule needs no memory in the operator, so a restart or a change of leader
decides the same way.

Every endpoint is written `ready: true, serving: true, terminating: false`. A
retired proxy therefore also gets new flows. That is wanted, since its own
players reconnect through its node, and harmless for others, since any relay
routes any player.

An alternative was to write a retired proxy as `ready: false, serving: true`
while a ready one shares its node, which would keep its old flows and send it no
new ones. kube-proxy behaves that way, but nothing obliges another dataplane to,
and one that drops the flow brings back the ten-second gap.

## 4. Taking over an existing Service

For a `<group>-voice` Service that still has a selector:

1. Write the operator's slices.
2. Remove the selector. The EndpointSlice controller stops maintaining its
   slices and leaves them in place.
3. Delete those slices and the `Endpoints` object of the same name. The
   mirroring controller would otherwise copy the latter into another slice.

If step 1 fails, for example because the ClusterRole is older than the
operator, the selector stays and voice works as it did before. Step 3 runs on
every pass, because the EndpointSlice controller may be in the middle of a
sync when the selector goes.

The slices belong to the Service, so deleting the Service removes them. A
Service the group does not control is not touched, as today. An error in any
step sets `Voice=False` with reason `VoiceServiceRejected` and the API server's
message, and the game is unaffected.

## 5. What it costs

**Permissions.** The operator may today write `EndpointSlices` in its own
namespace only. It now needs that, and `get` and `delete` on `Endpoints`,
wherever a `ProxyGroup` lives, so the rules move from the Role to the
ClusterRole. Whoever holds the operator's token could then point any Service in
the cluster at any address. The same token can already create pods and rewrite
Services in every namespace.

**The operator has to run.** While no leader runs, a new proxy that turns ready
gets no voice endpoint, and one that dies keeps its own. No proxies are created
in that state, so this matters for proxies that were starting or that crash
meanwhile. A group the operator refuses, or whose game Service the API server
rejects, still gets its endpoints updated, because its proxies go on turning
ready, and the operator goes on deleting those on departing nodes.

**Memory.** The slices are read without the cache. A cached read would hold
every `EndpointSlice` of the cluster in the operator.

**Rollback.** An older operator puts the selector back and leaves the new
slices, which then name proxies that no longer exist. They have to be deleted
by hand; `docs/guides/upgrading.md` gets the command.

## 6. Testing

**Unit tests** cover the table in section 3 and the slices built from it: one
per family of the Service, ordered endpoints, and the node name, which `Local`
needs.

**envtest** covers the takeover, the failing first step, the retired proxy that
stays and the deleted one that goes, an operator restart in between, and that an
unchanged pass writes nothing. The RBAC audit covers the moved permissions.

**`make e2e-voice`** is a new kind run with a real Velocity proxy, a real client
and kube-proxy on two worker nodes. It is not part of CI, like `e2e-matches`.
It sends SVC ping frames from the control plane node to one worker's voice port.
The test's own host will not do: under rootless podman, kind's port mapping
delivers its packets with the worker's own address, and kube-proxy routes such
local traffic to every node in spite of `Local`.

- *Retired alone on its node:* the replacement runs on the other node, the
  client stays connected, and the ping frames sent to the old node still reach
  a relay. This run has to fail with the operator from before the change.
- *Retired beside its replacement:* the conntrack entry of a flow opened before
  the roll still leads to the retired pod once the replacement is ready.
- *Afterwards:* the client leaves, the proxy goes, and so does its endpoint.

Measured on 2026-12-31 with Kubernetes 1.36.1 and eight flows held through the
roll:

| Situation | Operator 0.46.1 | With this change |
|---|---|---|
| beside its replacement | all 8 flows moved to the replacement | all 8 stayed on the retired proxy |
| alone on its node | 0 of 10 pings reached a relay | all 10 did |

What it cannot show is a player who hears another one. That takes two SVC
clients and a roll on a real network: voice has to continue without a break
while the old proxy still has players.

## 7. Not in scope

- **Voice on the game's own `NodePort`** (no `spec.voice.expose`). Both ports
  sit on one Service, because the allocator gives a node port number to one
  Service only, and the game's half has to follow readiness. The gap of section
  1 remains there. It goes into `docs/reference/known-issues.md` with
  `spec.voice.expose` as the way around it.
- **The end of a retired proxy.** Players whose voice runs through it at that
  moment, including players on another proxy, lose voice for about ten seconds.
- **Bedrock.** Its Service drops flows to a leaving proxy for the same reason.
  Unlike voice, a leaving proxy must get no new Bedrock players, so it needs a
  rule of its own.

## 8. Docs and release

`docs/guides/voice-chat.md` gets a short section on rolls,
`docs/guides/upgrading.md` the rollback command, and the older voice spec an
amendment where it describes a rolling proxy.

This changes what the operator does, so the release is a **minor** step.
`operatorVersion` and the chart move, and `imageVersion` does not. Operator and
chart have to be upgraded together, because the chart carries the ClusterRole.
