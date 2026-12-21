# Server software in the manifest

A group can name its server software instead of an image. The operator looks
the build up upstream, has it downloaded and prepared once per cluster into an
in-cluster store, the depot, and every pod copies it from there when it
starts. A new upstream build reaches a group without a spawnery release, and a
pod start never waits on an upstream download server.

```yaml
apiVersion: spawnery.cloud/v1alpha1
kind: ServerGroup
metadata:
  name: lobby
  namespace: minecraft
spec:
  networkRef:
    name: production
  type: Ephemeral
  software:
    type: purpur
    version: "26.3"
    build: latest
  maxPlayers: 20
  scaling:
    minReplicas: 1
    maxReplicas: 3
    spareSlots: 5
```

A ProxyGroup takes the same block with `type: velocity` and the Velocity
version, such as `4.3.2-SNAPSHOT`.

## The `software` block

| Field | Meaning |
|---|---|
| `type` | `paper`, `purpur`, `folia` or `canvas` on a ServerGroup; `velocity` on a ProxyGroup. Anything else is refused on apply. |
| `version` | The Minecraft version, or for `velocity` the Velocity version. Versions before 1.21 are refused (below), and `latest` is refused on apply: it belongs in `build`. |
| `build` | An upstream build number, or `latest` (the default). |
| `sha256` | Optional. The SHA-256 of the upstream jar this group accepts. A build with any other digest is not started. |

`spec.image` stays. Without `software` it works as it always has, with a
single-build image such as the ones under `ghcr.io/spawnery/purpur`. With
`software` it names the runtime image the pods run instead of the operator's
default; see [operator upgrades](#operator-upgrades-roll-these-groups). One of
the two must be set. Editing `software` rolls the group as an image change
does.

What the group runs is in its status, never in the spec. `status.software`
holds the resolved `build` (never `latest`), the upstream jar's `sha256`, the
`treeDigest` of the prepared files, the runtime `image` and whether the
version is `tested`. Each Server's `status.serverVersion` is the version string
its own agent reported; it is cleared when the server gets a new pod and set
again when that pod's agent says hello.

The agent declares `api-version: '1.21'`, and Paper does not load a plugin
whose api-version is newer than the server. A version before 1.21 is therefore
refused, with `SoftwareReady=False` and reason `VersionUnsupported`, before
anything is downloaded.

## Canvas and Folia configuration

For `canvas` and `folia` the operator sets `SPAWNERY_CONFIG_FLAVOR=canvas` on
the pod, so `spec.configOverlay` is checked against Canvas's keys rather than
Paper's and may carry a `threaded-regions` section; see
[Canvas servers](canvas.md#configuration). Paper and Purpur pods get no such
variable and render for Paper.

Folia adds `threaded-regions` (`threads`, `grid-exponent`, `scheduler`) to
Paper's `paper-global.yml` and nothing to its world defaults, as read from
Folia's source for 26.3 on 2026-12-20, and Canvas declares all of it. Canvas
declares more than Folia reads, though: three keys of
`paper-world-defaults.yml` (`chunks.min-chunk-unload-count`,
`chunks.min-chunk-unload-fraction` and
`entities.behavior.inactive-mob-goal-selector-throttle-rate`) are Canvas's
own, and so is the scheduler `AFFINITY`. A `folia` group's overlay is not
refused for them. Folia's schedulers are `EDF`, its default, and
`WORK_STEALING`.

## `latest`

The operator resolves `latest` when the group is created and asks upstream
again every hour (chart value `software.refresh`). When upstream has a newer
build, the operator has it prepared, and only once the depot holds it does
`status.software` move. The pods are built from the status, so that move rolls
the group through its normal rolling update, and every server of a group runs
the same build even while `latest` moves between their starts.

Write a build number to keep a group where it is. A failed lookup leaves the
status alone and the group keeps running its last build.

## Tested and untested versions

Each release lists the versions its CI ran the agent on:

| Type | Versions |
|---|---|
| `paper` | 26.3, 1.21.11 |
| `purpur` | 26.3, 1.21.11 |
| `canvas` | 26.3 |
| `velocity` | 4.3.2-SNAPSHOT |

Any build of a listed version counts as tested. `folia` is accepted but has no
tested version.

Everything else from 1.21 on is untested. `kubectl apply` prints a warning,
from a ValidatingAdmissionPolicy the chart installs. For a `folia 26.3` group
in the end-to-end run it read:

```
Warning: Validation failed for ValidatingAdmissionPolicy 'spawnery-untested-software' with binding 'spawnery-untested-software': spawnery tests no version of folia; this version is untested and nothing is guaranteed
```

After the apply, `status.software.tested` is `false`, the `SoftwareTested`
condition is `False` with reason `Untested` and names the tested versions, and
one Warning event `UntestedSoftware` is recorded per build the group resolves
to. The group is not held back, but the agent may not work on that version,
and nothing about the server is guaranteed.

## `SoftwareReady`

`SoftwareReady=True` means the operator may build pods for the group, from
`status.software`. It does not mean the newest build is in the depot. During a
`latest` refresh it can read `True` with reason `Preparing`,
`UpstreamUnreachable` or `DepotUnreachable` while the build in the status keeps
serving. Reason `InDepot` is the settled state.

While it is `False`, no server pod is created for the group, and the message
says why:

| Reason | What happened |
|---|---|
| `Preparing` | A preparation Job is fetching the build. |
| `PreparationFailed` | The Job failed. The message names it and when it is retried: ten minutes after the failure, the operator deletes it and prepares again. |
| `PreparationRefused` | The API server refused to create, read or delete the Job; the message quotes the error. It is retried every 10 s. |
| `UpstreamUnreachable` | The lookup failed; it is retried. |
| `BuildNotFound` | Upstream has no such version or build. |
| `DigestMismatch` | The upstream jar's digest is not `spec.software.sha256`. |
| `DepotUnreachable` | The operator could not read the depot. |
| `VersionUnsupported` | The version is before 1.21. |

A change of `type` or `version` creates no new pods until the new build is in
the depot: an `Ephemeral` group does not scale up during those minutes, and its
running servers keep the old build until the roll. On-demand groups refuse
starts in the same window; see [private servers](on-demand-servers.md).

## Operator upgrades roll these groups

A group with `software` and no `image` runs the operator's default runtime
images, `images.server` and `images.proxy` in the chart. They carry the agent,
the entrypoint and the Java runtime but no server software, and their version
moves when any of those change. The image is part of the pod, so an upgrade
that moves it rolls every such group through its normal rolling update and
the network's changeover budget. The release notes say when that happens.

A group that should not roll on upgrade names the runtime image itself and
moves it when it chooses:

```yaml
spec:
  image: ghcr.io/spawnery/server:0.42.0
  software:
    type: purpur
    version: "26.3"
    build: "2661"
```

## The depot

The chart installs the depot as a Deployment with one replica and one
PersistentVolumeClaim, `depot.storage` (default 20Gi; `depot.storageClassName`
picks the class). The claim is ReadWriteOnce, so an update replaces the pod
rather than rolling it. Each build is one directory of the prepared files and
a `manifest.json` listing every file with its SHA-256.

The depot is always installed, whether or not any group sets `software`, so
an upgrade to the release that brings it creates its claim. The cluster needs
a default StorageClass or `depot.storageClassName`; without one the claim
stays `Pending`, the depot never becomes ready, and `helm upgrade --wait`
fails.

Every ten minutes the operator tells the depot which builds are in use: the
one in each group's status and the one each running pod fetched. A build out
of that set for 7 days is deleted.

**The depot speaks plain HTTP inside the cluster.** Reading is unauthenticated
and the content is public upstream software. The chart's NetworkPolicy admits
only pods carrying spawnery's managed-by label (its game and proxy pods), the
operator and the preparation pods, and it exists only with
`networkPolicy.enabled` (the default) and protects only where the CNI enforces
NetworkPolicy. Integrity comes from the pod: its init container
`fetch-software` checks the manifest against `status.software.treeDigest` and
every file against the manifest, then copies the build into an `emptyDir` at
`/opt/server`. Only preparation Jobs may write, each with a pod-bound token
for its own build.

If the depot is down, `fetch-software` retries and the pod stays in `Init`
until the startup deadline fails it. Running servers are not affected.

`/opt/server`, anything inside it and every parent of it are refused as mount
paths for every group, with or without `software`; see
[mounts and files](mounts-and-files.md#reserved-paths).

## The preparation Job

When a group needs a build the depot does not hold, the operator creates one
Job for it in its own namespace, named `prepare-<type>-<version>-<build>-<hash>`.
Groups naming the same build share it. The Job runs `images.server` and:

1. downloads the jar from upstream,
2. checks it against the digest upstream publishes (SHA-256 for Paper, Folia
   and Velocity, MD5 for Purpur, none for Canvas) and against
   `spec.software.sha256` when a group sets one,
3. for Paper and its forks, runs the bundler, which downloads Mojang's server
   jar and checks it,
4. uploads the result to the depot.

It requests 500m CPU and 768Mi of memory, with a 1536Mi limit. Preparing
purpur 26.3 build 2661 peaked at 716 MiB of container memory over six runs
(measured on the development VM, 2026-12-12). The JVM sizes its heap from the
limit: under a 640Mi limit the same preparation failed with
`java.lang.OutOfMemoryError: Java heap space`, while 1Gi passed. A failed Job
is kept for its logs for ten minutes, then deleted and created again:

```bash
kubectl -n spawnery-system logs job/<name>
```

A Job that completed is deleted once the depot holds its build. A Job that
runs longer than 15 minutes, for instance on a stalled download, is stopped
and counts as failed.

In the end-to-end run on the development VM (one-node kind, 2026-12-13), the
Job for purpur 26.3 build 2661 ran 13 s and the one for Velocity
4.3.2-SNAPSHOT build 59 ran 3 s. The first lobby server was Ready 29 s after
its Server was created, 44 s after the manifest was applied.

The startup cache the single-build Purpur image ships cannot be built for a
build the release never saw, so a `software` group starts without one.

## Internet access

Two kinds of pod reach the internet, over HTTPS. Game and proxy pods never
do.

| Who | Host | For |
|---|---|---|
| Operator | `fill.papermc.io` | Build lookups for `paper`, `folia`, `velocity` |
| Operator | `api.purpurmc.org` | Build lookups for `purpur` |
| Operator | `canvasmc.io` | Build lookups for `canvas` |
| Preparation Job | `fill-data.papermc.io` | The `paper`, `folia` and `velocity` jars |
| Preparation Job | `api.purpurmc.org` | The `purpur` jar |
| Preparation Job | `jenkins.canvasmc.io` | The `canvas` jar, at the `downloadUrl` the Canvas API names |
| Preparation Job | `piston-data.mojang.com` | Mojang's server jar, fetched by the bundler for every type but `velocity` |

The download hosts are the ones upstream named on 2026-12-12; the Job follows
whatever URL the lookup returns. Behind a proxy, set the chart's `httpsProxy`
and `noProxy`; they reach the operator and every Job, and the Job hands them
to the bundler as Java's `https.proxyHost`, `https.proxyPort` and
`http.nonProxyHosts`. Java matches `noProxy` entries by host name only, so a
CIDR there has no effect on the bundler.

With `networkPolicy.enabled` (the default), the chart's `spawnery-prepare`
policy lets the preparation pods reach cluster DNS, the depot, and ports 443
and 80 on public addresses only: `10.0.0.0/8`, `172.16.0.0/12`,
`192.168.0.0/16`, `169.254.0.0/16`, `100.64.0.0/10`, `fc00::/7` and
`fe80::/10` are left out. A proxy inside one of those ranges, or one that
listens on a port other than 80 and 443 (3128 and 8080 are usual), is
therefore blocked. The chart cannot derive a rule from the `httpsProxy` URL,
so add one under `networkPolicy.prepareEgressExtra`, which takes NetworkPolicy
egress rules as they are:

```yaml
networkPolicy:
  prepareEgressExtra:
    - to:
        - ipBlock:
            cidr: 10.0.0.5/32
      ports:
        - protocol: TCP
          port: 3128
```

**Clusters without internet access are not supported yet.** There is no way
to load a build into the depot by hand. Keep such clusters on `spec.image`
with the single-build images, which stay published until the operator drops
support for them.
