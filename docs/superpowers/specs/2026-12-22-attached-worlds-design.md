# Saved worlds attached by match servers

**Status:** design, 2026-12-22
**Builds on:** `2026-10-06-object-store-worlds-design.md`, `2026-12-11-matches-design.md`

## 1. Why

A match's worlds are deleted when it ends, so a round that should go on
another day needs a server of its own: an on-demand member whose world lives
in the object store. A small round then takes a whole pod. With this, a
server of a match group can take such a world by its key, run it as a match
beside others, and save it back to where the member finds it.

## 2. Goals

- A plugin on a match server attaches the world of a key at runtime, saves it
  on request, and gives it back.
- One writer per key at any time, whether the writers are members or match
  servers, on one node or two.
- What is saved is what the plugin asked to save, whole.
- A pod reaches the worlds of the one group its own group names.

### Non-goals

- Loading worlds. The plugin copies files between the directory and its
  match's world.
- Attaching from a claim-backed or persistent group.
- A cache for attached worlds. Each attach downloads.

### Anti-goals

- A changed pod hash, or any other difference, for a group that does not set
  the field.
- A pod that makes the node agent, which runs as root, read or write outside
  the pod's own directories.

## 3. The field and the API

`spec.matches.attachWorldsOf` names an `OnDemand` group of the same network
with `storage.backend: ObjectStore`. The operator refuses anything else with
`Accepted=False`: `WorldSyncOff` without `--world-sync`, `AttachWorldsInvalid`
otherwise. An edit of the named group wakes the groups that attach from it,
because its `keep` list is part of their pods.

```java
CompletionStage<AttachedWorld> attachWorld(String key);

interface AttachedWorld {
    String key();
    Path directory();
    CompletionStage<Void> snapshot();
    CompletionStage<Void> detach();
}
```

`attachWorld` is a default method that throws, since the interface may be
implemented in a plugin's tests.

## 4. The volume

The pod gets one more inline volume of `worldsync.spawnery.cloud`, with the
attribute `attach: <namespace>/<group>` in place of `world`, and the group's
`keep`. The driver refuses a volume with both, and one whose namespace is not
the pod's. It is mounted at `/spawnery/worlds`, which `SPAWNERY_ATTACH_WORLDS`
names:

| Path | Written by | Content |
|---|---|---|
| `want/<key>` | the pod | a random id of this attempt |
| `worlds/<key>/` | both | the world, with the control directory a member has |
| `refused/<key>` | the node agent | the attempt's id, then the reason |

`ready` in the control directory carries the attempt's id, so what an earlier
attempt left there is not taken for the answer to a new one. The files are
the protocol; no call crosses from the pod to the node agent.

On the node the volume is `attach/<volume id>/`, with the state file and a
trash directory beside `mount/`, which alone is bound into the pod.

## 5. The node agent

It looks at every volume's `want/` with each poll, in a worker per volume, so
that a slow bucket holds up only the pod that waits for it.

**Attach.** Under the world's lock: refuse unless this node has no state for
the key, or only a cache; refuse a key marked for deletion; refuse when the
cache holds a world its `keep` does not list, which exists nowhere else; take
the lease, marked as a match server's; drop the cache; refuse a world that holds
a file outside the volume's `keep`; download. The mark lets `startServer` answer
`UNAVAILABLE` at once, instead of a pod that waits past its startup deadline. The local check is needed because the lease admits the node that
holds it. The `keep` check is needed because a snapshot lists only what `keep`
covers: a server that started before the list got longer would drop the added
paths from the next generation.

**Detach.** When `want/<key>` is gone or names another attempt. A snapshot
already requested is still taken, by the rules of a running world, deadline
included. Queued snapshots upload, the lease is released, and then the
directory goes, which is how the pod learns that the detach is done.

**The pod's end.** The same for every world of the volume. There is no final
snapshot as there is for a member: a member's server has stopped and saved,
while a plugin may have been in the middle of a copy.

**A restart of the node agent.** Volumes and worlds are read back. A download
that was cut off fails its attach; a world whose volume is gone is detached.
A lost world is not read back, but its directory still names the attempt it
was served to in `ready`, and an attempt is served once: it gets `failed`
again and a refusal. Its old handle would otherwise save the old copy over
what somebody else has saved since.

**A lost lease.** The snapshots still queued go to `orphans/`. The directory
stays in the pod, which sees `failed`, and every later snapshot fails; it is
deleted once the pod has given the world up, or at its end. The marker stays for two minutes after the
loss even when the pod is detaching, so that a loss in that moment is not
read as a finished detach.

A member's publish answers `Unavailable` while the key is attached or a
detached world still uploads. It never takes over, as it may from another
member's old pod: that would orphan the queued snapshots.

## 6. What a pod may do to the node agent

`want/` and everything below `worlds/<key>/` is the pod's to write, so it is
untrusted:

- Names are listed at most 256 at a time and must be DNS labels; keys are
  then held to the rule for a member's key.
- Files are read through descriptors that follow no symlink and are regular
  files, up to 128 bytes.
- A `want` file that cannot be read attaches nothing and detaches nothing.
- One world is attached per volume and poll, at most 8 at once, because the
  node agent keeps the file list of each in memory. At most 64 refusals are
  kept.
- `worlds/` and `refused/` belong to root and are not writable by the pod, so
  it cannot swap a world's directory for a link.
- A directory is renamed into the trash before it is deleted, and deleted
  without the world's lock: a pod that keeps writing into it delays nobody.

## 7. Failures

| What happens | What the plugin sees |
|---|---|
| A member or another server has the world | `UNAVAILABLE` |
| The bucket is out of reach at the attach | `UNAVAILABLE` |
| It is out of reach later | snapshots complete; `detach()` waits |
| The lease is lost | `snapshot()` and `detach()` fail; the snapshots not uploaded are in `orphans/` |
| The server crashes | the world is as of the last snapshot |
| The node dies | as of the last uploaded snapshot; free after 10 minutes |
| The world holds a file outside the server's `keep` | `REFUSED` |
| An agent older than this | `NoSuchMethodError` |
| A node agent older than this | nothing: the pod stays in `ContainerCreating` |

## 8. Tests

The node agent's tests run against the in-memory store: attach, save, detach
and attach again on another node; publish and attach against each other in
both orders; nothing uploaded without a request; restarts; the untrusted
names; bounds. Rendering is covered by the pod spec tests with the hash
goldens untouched, the conditions by envtest, the agent's side by JUnit, and
`hack/e2e-worldsync.sh` moves a member's world through a match server.
