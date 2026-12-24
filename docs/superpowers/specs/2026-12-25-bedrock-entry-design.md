# A Bedrock entry on the ProxyGroup

## Intent

A proxy running the Geyser plugin accepts Bedrock Edition players on a second
port. Without help from the operator a network writes a Service by hand beside
the group, and works out per node which address Geyser has to announce. Voice
chat had the same problem and got `spec.voice.expose`; Bedrock gets the same
shape.

## Goals

- `ProxyGroup.spec.bedrock` with `port` and an `ExposeSpec`; absent means off,
  and a group without it keeps its pod hash.
- TCP and UDP on one number, since Geyser's default transport signals over TCP
  and plays over UDP.
- Geyser is told its public address wherever the operator knows it.
- `status.bedrockAddress`, a `Bedrock` column and a `Bedrock` condition.
- `spec.update.transfer` never disconnects a Bedrock player.

## Non-goals

- Installing or configuring Geyser or Floodgate beyond the two variables.
- Geyser's older `both` transport, which needs a second UDP port.
- Detecting whether Geyser runs. The condition says what it does not check.

## Decisions

**`expose` is required and never shared with the game.** Voice follows the
game's way out because it needs only UDP on the game's number. Bedrock needs
TCP as well, which the game holds.

**The address comes through `$(SPAWNERY_HOST_IP)`** for NodePort and HostPort,
so the pod's own node is announced and the UDP reaches the proxy that answered
over TCP. ClusterIP announces the configured address. LoadBalancer announces
nothing: the address is known only after the Service exists, and on the pod it
would roll the group whenever it changed. `spec.env` wins over both variables.

**Bedrock players are left out of transfers.** Three ways were considered:

1. *Leave them out (chosen).* The agent knows them by the client brand Geyser
   sends, which Velocity already exposes. No new dependency, provable by a
   unit test.
2. *Listen to Geyser's `ServerTransferEvent`* and name the Bedrock address
   there. It needs Geyser's API as a compile-only dependency from a Maven
   repository `agent/deps.json` does not use yet, and the public Bedrock port
   as a new variable. The cookie does not reach the new connection, so the
   player lands in a fallback group unless the target travels another way.
   With `HostPort` the address is the leaving proxy's own node, so it would
   bring them back.
3. *Call that event by reflection.* No dependency, but nothing in this
   repository would notice when Geyser changes it.

The second can follow later without changing the resource.

**The Service code is shared.** `reconcileSideService` and `exposedAddress`
serve voice and Bedrock; voice's behaviour is unchanged.

## Known limits

kube-proxy drops UDP flows to a pod that is not ready once another is, so
behind a Service a Bedrock player loses the connection when the proxy starts
to leave. `publishNotReadyAddresses` would not help: it changes an endpoint's
`ready`, and the cleanup reads `serving`. Only `HostPort` keeps them. The
guide says so.
