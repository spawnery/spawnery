# Server software chosen in the manifest

**Status:** design, approved 2026-12-12
**Date:** 2026-12-12

## 1. What this operator cannot do today

Every game image spawnery publishes carries exactly one upstream build. The
Purpur image `ghcr.io/spawnery/purpur:26.3-0.38.0` holds Purpur 26.3 build
2661 and nothing else, already patched by paperclip, with its class path read
out at build time (`nix/flat-launch.nix`), a JRE cut down by jlink to the
modules jdeps found on that class path (`nix/paper-jre.nix`), and a startup
cache image `purpur-aot:<tag>` that fits only that jar
(`internal/podspec/aotcache.go`). The agent inside is compiled against the
same build's libraries (`compileOnly(paperLibraries)` in
`agent/paper/build.gradle.kts`, `compileOnly(velocityJar)` for Velocity).

Three things that move at different speeds are tied together this way:

- **Upstream builds come weekly.** Each one reaches users only through a
  spawnery release: `pin-bump.yml` opens a PR, it is tested, merged, tagged
  and published. Someone has to carry it through every week, whether or not
  anything in spawnery changed.
- **Users cannot choose.** A network that needs an older build (the newest
  broke a plugin) or a newer one (a fix landed upstream yesterday), or another
  Minecraft version altogether, has no way to say so. The build is whatever
  the image tag carries.
- **The agent version is the build version.** Picking a newer agent means
  taking whatever build that release pinned, and the other way round.

The first design made the single-build image a deliberate choice: provisioning
only at image build time, hashes checked into the repository, no downloads at
runtime (`2026-08-07-minecraft-cloud-operator-design.md` §5, the Shulker
comparison). Operators that downloaded at pod start failed there again and
again. This design keeps one part of that promise: a pod never reaches the
internet to start. It gives up the other part, because a build is no longer
reviewed into the repository before anyone can run it.

## 2. Goals

- A ServerGroup and a ProxyGroup name their software, Minecraft (or Velocity)
  version and build in the manifest. `latest` is allowed for the build.
- A new upstream build reaches users without a spawnery release.
- spawnery publishes two generic images, one for servers and one for proxies,
  whose version moves only when spawnery's own code (agent, entrypoint,
  config renderer) changes.
- Any Minecraft version from 1.21 on may be chosen, and the agent actually
  loads and works on each of them. Two version lines are tested: 26.3 and
  1.21.x (§5.7). Choosing anything else produces a visible warning that
  nothing is guaranteed.
- A pod start never depends on an upstream download server. A build is
  fetched once per cluster and served from inside it.

## 3. Non-goals

- **Arbitrary jars from a URL.** The software types are a closed enum backed
  by known upstream APIs. A `url` + `sha256` type fits the same mechanism and
  can come later.
- **Minecraft versions before 1.21.** The agent's `api-version` is 1.21
  (§5.8), and Paper refuses to load a plugin whose api-version is newer than
  the server, so the agent would never register. `spawnery-prepare` refuses
  such a version with a clear reason rather than letting the group hang. The
  same goes for jars without the bundler format (`META-INF/versions.list`),
  and for any version that does not start on Java 25, the one JRE the server
  image carries (§5.5).
- **Plugin downloads.** `extraPlugins` stays as it is.
- **Clusters without internet egress.** The first fetch of a build needs it,
  as option A would. A way to load a build into the depot by hand can come
  later; until then such clusters keep using the single-build images (§5.9),
  which stay published until the operator drops support for them.
- **Removing `spec.image`.** It stays as the way to run a custom runtime image
  and, for a deprecation period, the old single-build images (§5.9).

## 4. Anti-goals

These would make the feature a failure even if it works:

- A pod whose start fails because `api.papermc.io`, `api.purpurmc.org` or
  Mojang is unreachable.
- Two servers of one group running different builds because `latest` moved
  between their starts.
- A group rolling without the user having asked for it, other than through
  `build: latest` they chose (§5.3) or an operator upgrade that brings a new
  default runtime image (§5.5), which the release notes announce.
- An untested version that fails silently. If it is not tested, the user is
  told, before and after applying.

## 5. Design

### 5.1 The approaches considered

| | How a build reaches a pod | Trade-off |
|---|---|---|
| A | The pod downloads and patches it at every start | Simplest; brings back the outage-at-start failure, repeats every download, impossible without internet access |
| **B (chosen)** | The operator fetches each build once into an in-cluster depot; pods copy from there | One new component and storage; pod starts stay independent of upstream |
| C | spawnery CI publishes every upstream build as an OCI artifact, mounted as an image volume | Keeps reviewed hashes and the AOT cache; spawnery still runs a pipeline per build, old Minecraft versions need backfilling, and image volumes become mandatory (Kubernetes ≥1.31 with the feature gate, containerd ≥2.1, while the chart asks for 1.30) |

B was chosen on 2026-12-12: it gives A's freedom without A's failure mode, and
unlike C it needs nothing from spawnery's CI for a build to become available.

### 5.2 The API

`ServerGroupSpec` and `ProxyGroupSpec` gain `software`. `image` becomes
optional.

```yaml
spec:
  software:
    type: purpur          # paper | purpur | folia | canvas  (ProxyGroup: velocity)
    version: "26.3"       # Minecraft version; for velocity the Velocity version
    build: latest         # a build number, or "latest"
    sha256: ""            # optional: refuse anything else
```

- Exactly one of `software` and a single-build `image` decides what runs. With
  `software` set, `image` (if set) names the runtime image to use instead of
  the operator's default (§5.5); without `software`, `image` behaves as today.
  Neither set is refused by a CEL rule.
- `type` is an enum per kind. A server type on a ProxyGroup and `velocity` on
  a ServerGroup are refused by the enum itself.
- `sha256` lets a user pin a build the way the repository used to. The
  operator compares it with the upstream digest in the depot's manifest for
  that build (one build may serve several groups, so the check is per group,
  not in the Job); on a mismatch `SoftwareReady` stays false and the group
  does not start. It is the only way back to a reviewed hash, and it is
  optional.
- Editing `software` rolls the group like an image change does today.

Status gains:

```yaml
status:
  software:
    type: purpur
    version: "26.3"
    build: "2661"          # resolved, never "latest"
    sha256: "24…"          # of the upstream jar as fetched
    tested: false
  conditions:
    - type: SoftwareReady      # the build is in the depot
    - type: SoftwareTested     # False, reason Untested, names the tested versions
```

### 5.3 Resolving `latest`

The operator resolves `latest` against the upstream API and writes the result
into `status.software`. Pods are built from the status, never from the spec,
so every server of a group runs the same build.

`latest` follows upstream: the operator checks every hour (operator flag
`--software-refresh`, default `1h`), and a newer build moves the status, which
moves the pod hash and starts the group's normal rolling update after the
depot has the build (§5.4). A user who wants a group to stay put names a
number. Apart from an operator upgrade (§5.5), this is the only roll that
does not follow an edit of the group, and the user opted into it by writing
`latest`.

A failed lookup leaves the status where it was and sets a condition reason;
the group keeps running its last resolved build.

The lookups (resolving `latest`, and finding a numbered build's download URL
and digest) run in the operator, which therefore reaches the upstream APIs.
The chart's operator NetworkPolicy restricts ingress only, so this needs no
policy change. Standard `HTTPS_PROXY`/`NO_PROXY` settings, set through chart
values, apply to the operator and are passed to preparation Jobs.

### 5.4 The depot

`spawnery-depot` is a new binary and a new Deployment in the chart: one
replica, one PersistentVolumeClaim (`depot.storage`, default 20Gi), an HTTP
server inside the cluster.

- **Layout:** one directory per build, keyed by
  `<type>/<version>/<build>`, holding the patched tree (`versions/`,
  `libraries/`, `cache/` for paperclip types; the jar alone for Velocity),
  `launch.classpath`, `launch.main`, and a `manifest.json` listing every file
  with its SHA-256 and the upstream jar's digest.
- **Reading** is unauthenticated within the cluster and limited by
  NetworkPolicy to pods spawnery created. The content is public upstream
  software; the manifest's digests are what the pod checks.
- **Writing** is only by preparation Jobs, authenticated the same way agents
  are: a pod-bound ServiceAccount token checked by TokenReview
  (`internal/grpcauth`'s approach), bound to the Job's pod.
- **Garbage:** the operator sends the depot the set of builds any group's
  status or running pod references; the depot deletes builds outside that set
  for longer than 7 days.

A build gets into the depot through a **preparation Job** the operator creates
when a group's resolved build is not there yet. The Job runs the generic
server image (it has the JRE) with `spawnery-prepare`:

1. Download the jar from upstream. Besides the operator's metadata lookups
   (§5.3), this is the only egress to the internet in this design; the Job's
   NetworkPolicy allows it, game pods' do not.
2. Check it against the upstream digest where upstream publishes one (Fill
   API: SHA-256; Purpur API: MD5 only; Canvas Jenkins: none), and against
   `spec.software.sha256` when set.
3. For paperclip types, run the patch-only bootstrap (as `nix/purpur.nix`
   does at build time today); paperclip fetches and checks Mojang's jar
   against its own `download-context`.
4. Write `launch.classpath` and `launch.main` from the bundler's manifests
   (a Go port of `nix/flat-launch.nix`).
5. Upload the tree to the depot.

The operator creates at most one Job per build, keeps a failed Job's pods for
their logs for ten minutes before it deletes the Job and tries again, and
reports the failure on every group waiting for that build. A Job that
completed is deleted once the depot holds its build. A Job runs at most 15
minutes.

### 5.5 The two images

- `ghcr.io/spawnery/server:<imageVersion>` holds a full JRE 25 (not jlinked,
  because the module set must cover any build), bash, coreutils, findutils,
  unzip, `spawnery-entrypoint`, `spawnery-slp`, `spawnery-config`,
  `spawnery-prepare` and the Paper agent. It holds no server software.
- `ghcr.io/spawnery/proxy:<imageVersion>` is the same without unzip and
  `spawnery-prepare`, with the Velocity agent and `velocity-entrypoint`.

The operator's default for each comes from the chart
(`images.server`, `images.proxy`), pinned to the release the operator ships
with, so a manifest with `software` needs no image at all.

That default image is part of the rendered pod and so of its hash. An
operator upgrade that moves `imageVersion` therefore rolls every `software`
group without an `image` of its own, through the normal rolling update and
the network's changeover budget (decided 2026-12-12), so the agent never runs
far behind the operator. A group that should not roll on upgrade names
its runtime image in `image:` and moves it when it chooses. Release notes for
a release that moves `imageVersion` say that such groups will roll.

### 5.6 How a pod starts

The pod gains an init container `fetch-software` running the same image. It
reads the depot's `manifest.json` for the resolved build, copies the tree into
an `emptyDir` (disk-backed, not memory) mounted at `/opt/server`, and checks
every file against the manifest. The main container's entrypoint runs with
`SPAWNERY_PAPER_HOME=/opt/server` (or `SPAWNERY_VELOCITY_HOME`) and is
otherwise unchanged: it already reads `launch.classpath` and `launch.main`
from that directory, so the paths `spawnery-prepare` writes into
`launch.classpath` must be under `/opt/server`. `velocity-entrypoint.sh`
starts `-jar velocity.jar` and needs only the jar there. The agent jar stays
in the image, outside the `emptyDir`.

The operator creates no server pod for a group until `SoftwareReady` is
true.

The resolved software (`type`, `version`, `build`, upstream `sha256`) enters
the pod as the init container's arguments, so it feeds
`DesiredServerHash`/`DesiredProxyHash` through the rendered pod like every
other input. A group without `software` renders exactly the pod it renders
today, so its hash does not move on upgrade.

If the depot is down, the init container retries with backoff; the pod stays
`Init`, which the existing startup-failure handling already treats as not
ready. Running servers are unaffected.

### 5.7 Tested and untested versions

The operator carries a list of tested (type, version) pairs, set at release
time. At the first release it is `paper` and `purpur` on 26.3 and on one
1.21.x release (the newest 1.21.x that Paper and Purpur both publish builds
for when the plan is written), `canvas` on 26.3, and `velocity` on the version
`nix/velocity.nix` pins. Builds are not part of the list: within a tested
version any build counts as tested. Both Minecraft lines run through CI
(image test and agent test) on every change to the agent or the images.

- **Before applying:** a `ValidatingAdmissionPolicy` with
  `validationActions: [Warn]` (the chart already ships one, for world deletion)
  returns a warning for a `software` outside the list, so `kubectl apply`
  prints it. The policy's list is generated from the operator's, by the same
  `make manifests` step that writes the chart today.
- **After applying:** `status.software.tested` is false, condition
  `SoftwareTested` is False with reason `Untested` and a message naming the
  tested versions, and one Warning event is recorded per resolved build.

The warning says that spawnery does not test this version, that the agent may
not work on it, and that there is no guarantee it behaves as expected.

### 5.8 The agent on versions it was not built against

Older versions are supported for real (decided 2026-12-12), so the agent
changes in three ways:

- **`api-version` drops from `'26.3'` to `'1.21'`** in
  `agent/paper/src/main/resources/paper-plugin.yml`, so Paper loads it on
  every version from 1.21 on.
- **It is compiled against 26.3 and checked against 1.21.x.** It stays
  compiled against the newest tested line (`compileOnly(paperLibraries)`),
  with bytecode for Java 21 (already the case). Every call into the server API
  that does not exist on 1.21.x goes through a small compatibility layer that
  picks the available form at startup. Which calls those are is found by
  running the agent test on 1.21.x, not by reading API diffs.
- **The Canvas source set** is unaffected: Canvas is tested on 26.3 only.

Two rules hold for every version, tested or not:

- The agent must never take the server down with it. A `LinkageError` at a
  feature's entry point disables that feature and is logged once by name.
  Whether a feature that the operator depends on (readiness, player counts)
  can be disabled this way or must fail the start is decided per feature in
  the plan; the session loop and readiness must fail loudly, not silently.
- The agent reports the server's version string over the channel, so the
  operator can compare what runs with what was asked for.

### 5.9 Migration and releases

- The release after this lands publishes the `server` and `proxy` images and,
  one last time, the single-build `purpur`, `canvas` and `velocity` images one last time. The
  latter are then deprecated; `image:` with them keeps working as long as the
  operator supports images without `software`.
- `imageVersion` in `flake.nix` keeps its meaning: agent, entrypoint, renderer,
  JRE. It no longer moves with upstream builds.
- `pin-bump.yml` stops opening release PRs. Its replacement runs weekly
  against the newest build of each tested version, through the depot path,
  and opens an issue only when that build fails. The pins under `nix/` stay
  for the image tests and the agent's compile classpath.
- The AOT cache is per build and cannot be published with the image anymore.
  The preparation Job can run the training start the entrypoint already
  supports (`SPAWNERY_AOT_OUTPUT`) and upload `server.aot` beside the tree.
  That is a second milestone; the first ships without a startup cache for
  `software` groups.

### 5.10 Generated files and checks this touches

- CRD changes: `make manifests generate`, generated reference docs.
- New RBAC for Jobs and the depot: `+kubebuilder:rbac` markers and
  `internal/rbacaudit`'s table.
- New NetworkPolicies: game and proxy pods to the depot; Jobs to the depot and
  the internet.
- Hash goldens move only for the new path; the golden for a group without
  `software` must stay put.
- A second Paper/Purpur pin pair for 1.21.x under `nix/`, a 1.21.x image test
  and agent test phase, and `hack/toolchain-pins-agree.sh` or a sibling
  covering it.

## 6. Left to the builder

- The depot's HTTP API shape and its storage layout below the build key.
- How the init container copies: tar stream or per-file; the check against
  `manifest.json` is required either way.
- The backoff for the init container and the Job's retry limit.
- Upstream API clients per type (Fill v3 for paper, folia and velocity;
  Purpur v2; Canvas Jenkins).
- The order of milestones, as long as the first one leaves the old `image:`
  path untouched.
