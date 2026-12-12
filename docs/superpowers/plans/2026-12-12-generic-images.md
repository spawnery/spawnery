# Server Software Chosen in the Manifest Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A ServerGroup or ProxyGroup names its server software, version and
build in `spec.software`; the operator fetches each build once into an
in-cluster depot, and pods built from two generic images copy it from there.

**Architecture:** Pure pieces first: `internal/software` (types, tested list,
upstream lookups, the bundler launch files), `internal/depot` (store, HTTP
server, client). Then binaries and images (`spawnery-depot`,
`spawnery-software`, `server` and `proxy` images), then the API, the pod
builders, and a `SoftwareResolver` the ServerGroup and ProxyGroup reconcilers
call before they create pods. The agent learns to run on 1.21.x last, tested
through the generic image.

**Tech Stack:** Go 1.x with controller-runtime and envtest, Nix
(`buildLayeredImage` via `nix/oci-common.nix`), Helm chart, Kotlin agents with
Gradle, bash image tests with podman/docker.

**Spec:** `docs/superpowers/specs/2026-12-12-generic-images-design.md`. Read
it before any task. Section numbers below (§5.4 etc.) refer to it.

**Not in this plan:** the startup cache for `software` groups (§5.9, second
milestone). Groups with `software` start without one until a later plan.

## Global Constraints

- Every command runs in the dev shell:
  `nix --extra-experimental-features 'nix-command flakes' develop <repo> -c <command>`,
  with the repository path as `<repo>` and no `cd` before it.
- New Go, Kotlin, shell and Nix files carry the Apache header with
  `Copyright paul_wtf.` (copy it from `internal/podspec/hash.go`).
- Code comments: the default is none. A comment stays only for behaviour of a
  foreign system, a deliberate absence, a number that looks arbitrary, or why
  the obvious way was not taken. One line.
- Commits: Conventional Commits with a scope naming the part touched
  (`feat(api): …`, `feat(depot): …`, `fix(podspec): …`), body wrapped at 72
  columns, no `Co-Authored-By`, no mention of Claude, Anthropic or AI.
- Generated files are committed: after API, marker or `.proto` changes run
  `make manifests generate proto` and commit what moves (see CLAUDE.md
  "Things that bite").
- `go.mod` changes need the five `vendorHash` copies in `flake.nix` updated.
- Software types: `paper`, `purpur`, `folia`, `canvas` (ServerGroup);
  `velocity` (ProxyGroup).
- Minimum Minecraft version for server types: `1.21`. Velocity has no floor.
- Tested pairs and the builds CI pins for them:
  `paper 26.3` build `271`, `purpur 26.3` build `2661`, `paper 1.21.11` build
  `132`, `purpur 1.21.11` build `2568`, `canvas 26.3` build `991`,
  `velocity 4.3.2-SNAPSHOT` build `59` (what `nix/velocity.nix` pins on master).
- `latest` refresh: operator flag `--software-refresh`, default `1h`.
- Depot: Deployment `spawnery-depot`, one replica, PVC `depot.storage` default
  `20Gi`, Service port `8080`, garbage grace `7 * 24h`.
- Token audience for the depot: `spawnery-depot`. Writer ServiceAccount:
  `spawnery-prepare`. Retain caller ServiceAccount: `spawnery-operator`.
- Path the build lives at in a pod: `/opt/server`. Agent jar in the generic
  images: `/opt/spawnery/agent/spawnery-agent.jar`.
- Images: `ghcr.io/spawnery/server:<imageVersion>`,
  `ghcr.io/spawnery/proxy:<imageVersion>`,
  `ghcr.io/spawnery/spawnery-depot:<operatorVersion>`.
- A group without `spec.software` must render byte-for-byte the pod it
  renders today: no hash golden for such a group moves.

### Calls made while planning (not in the spec)

- The binary in the generic images is `spawnery-software` with subcommands
  `prepare` (the Job) and `fetch` (the init container). The spec calls the Job
  command `spawnery-prepare`; one binary with two subcommands keeps both on
  one code path.
- The depot speaks plain HTTP inside the cluster. To keep a pod from running a
  swapped tree, the operator records the SHA-256 of the build's
  `manifest.json` in `status.software.treeDigest`, the pod's init container
  receives it as an argument and refuses a manifest with another digest, and
  checks every file against the manifest. TLS for the depot is left for later.
- The generic images set `SPAWNERY_PAPER_HOME=/opt/server` (or
  `SPAWNERY_VELOCITY_HOME`) and `SPAWNERY_AGENT_JAR` in their image config, so
  the pod spec does not have to.
- Preparation Jobs run in the operator's namespace with the operator's default
  server image, whatever image a group names.
- A failed Job is kept and not recreated. The group reports it; deleting the
  Job retries.

## Review Focus

1. **First resolution while upstream is unreachable.** A new group with
   `build: latest` and no status yet must get `SoftwareReady=False`, reason
   `UpstreamUnreachable`, no pods, and a requeue; a group that already has a
   resolved build keeps running it. Tests in Task 11.
2. **Two groups asking for one build at once.** Exactly one Job; the second
   reconcile takes `AlreadyExists` as success. Test in Task 11.
3. **Version strings outside the plain pattern** (`1.21.11-rc3`, `26.4`,
   `4.2.0-SNAPSHOT`): depot keys and Job names stay DNS-safe and distinct.
   Tests in Task 1.
4. **A depot restart in the middle of an upload.** No half tree is ever served;
   the next Job finds no manifest and uploads again. Test in Task 3.
5. **A group switching from `image:` to `software:` and back.** Each switch
   rolls the group once and only once; switching back restores the old hash
   exactly. Test in Task 9.

---

### Task 1: `internal/software` types, version floor and tested list

**Files:**
- Create: `internal/software/software.go`, `internal/software/tested.go`,
  `internal/software/tested.json`
- Test: `internal/software/software_test.go`, `internal/software/tested_test.go`

**Interfaces:**
- Produces:
  ```go
  package software
  type Type string
  const (Paper Type = "paper"; Purpur Type = "purpur"; Folia Type = "folia"; Canvas Type = "canvas"; Velocity Type = "velocity")
  const Latest = "latest"
  type Ref struct { Type Type; Version string; Build string }
  func (r Ref) Resolved() bool                 // Build is all digits
  func (r Ref) Key() string                    // "<type>/<version>/<build>"; panics unless Resolved
  func (r Ref) JobName() string                // "prepare-" + DNS-1123 label, ≤63 chars
  func (t Type) Proxy() bool                   // true only for Velocity
  func CheckSupported(r Ref) error             // ErrUnsupported wrapped with the reason
  var ErrUnsupported = errors.New("unsupported software version")
  type Pin struct { Type Type `json:"type"`; Version string `json:"version"`; Build string `json:"build"`; SHA256 string `json:"sha256"` }
  func Pins() []Pin                            // tested.json, embedded
  func Tested(t Type, version string) bool
  func TestedSummary(t Type) string            // e.g. "26.3, 1.21.11"
  ```

- [ ] **Step 1: Write the failing tests**

  `TestKeyAndJobNameAreDNSSafeAndDistinct`: for refs
  `{paper,26.3,271}`, `{paper,1.21.11-rc3,5}`, `{velocity,4.2.0-SNAPSHOT,30}`,
  `{purpur,26.4,1}` assert `Key()` equals `"paper/26.3/271"` etc., every
  `JobName()` matches `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, is at most 63 chars,
  and all four differ; `{paper,26.3,271}` and `{paper,26-3,271}` must give
  different Job names (the name ends in 8 hex chars of `sha256(Key())`).

  `TestCheckSupported`: `nil` for `{paper,1.21,1}`, `{purpur,1.21.11,1}`,
  `{paper,26.3,1}`, `{velocity,3.4.0,1}`; `errors.Is(err, ErrUnsupported)`
  for `{paper,1.20.6,1}`, `{purpur,1.8.8,1}`, `{paper,banana,1}`. The message
  for `1.20.6` contains `"1.21"`.

  `TestThePinsAreTheTestedList`: `Pins()` holds exactly the six pairs and
  builds from Global Constraints, each `SHA256` is 64 lowercase hex chars;
  `Tested(Paper,"1.21.11")` true, `Tested(Paper,"1.21.10")` false,
  `Tested(Folia,"26.3")` false; `TestedSummary(Paper) == "26.3, 1.21.11"`.

- [ ] **Step 2: Run, expect FAIL** (`package software` missing)

  Run: `go test ./internal/software/ -count=1`

- [ ] **Step 3: Implement.** Version comparison parses the leading
  dot-separated integers (`1.21.11-rc3` → `[1 21 11]`) and compares with
  `[1 21]`. `tested.json` holds the six pins; take `sha256` for paper and
  velocity from the Fill API's `checksums.sha256` and for purpur and canvas by
  downloading the jar once and hashing it (`nix/purpur.nix` and
  `nix/canvas.nix` already hold the 26.3 ones in SRI form; convert with
  `nix hash convert --to base16`).

- [ ] **Step 4: Run, expect PASS**

- [ ] **Step 5: Commit** `feat(software): types, version floor and tested list`

---

### Task 2: Upstream lookups

**Files:**
- Create: `internal/software/upstream.go`, `internal/software/fill.go`,
  `internal/software/purpur.go`, `internal/software/canvas.go`
- Test: `internal/software/upstream_test.go`,
  `internal/software/testdata/{fill-builds.json,fill-latest.json,purpur-version.json,purpur-build.json,canvas-builds.json}`

**Interfaces:**
- Consumes: Task 1 `Ref`, `Type`, `Latest`.
- Produces:
  ```go
  type Release struct { Ref Ref; URL string; SHA256 string; MD5 string }
  type Upstream interface { Lookup(ctx context.Context, r Ref) (Release, error) }
  var ErrBuildNotFound = errors.New("no such build upstream")
  type Endpoints struct { Fill, Purpur, Canvas string; HTTP *http.Client }
  func DefaultEndpoints() Endpoints   // https://fill.papermc.io/v3, https://api.purpurmc.org/v2, https://canvasmc.io/api/v2
  func NewUpstream(e Endpoints) Upstream
  ```
  `Release.Ref.Build` is always resolved. A network or 5xx failure is returned
  unwrapped from `ErrBuildNotFound` so callers can tell the two apart.

- [ ] **Step 1: Write the failing tests** against an `httptest.Server` serving
  the testdata files (trimmed real answers: Fill v3
  `/projects/paper/versions/1.21.11/builds` and `/builds/latest`, Purpur
  `/purpur/1.21.11` and `/purpur/26.3/2661`, Canvas `/builds?project=canvas`).
  - `TestFillLatestPrefersStableThenBeta`: a listing with STABLE 131 and BETA
    133 resolves to 131; a listing with only BETA resolves to the highest BETA
    (the rule in `hack/paper-pin.sh`). `SHA256` and `URL` come from
    `downloads["server:default"]`.
  - `TestFillNumberedBuild`: build `132` returns its URL and SHA-256; build
    `999` returns `ErrBuildNotFound`.
  - `TestPurpurLatestAndNumbered`: `latest` takes `builds.latest`; a build
    whose `result` is not `SUCCESS` is `ErrBuildNotFound`; `MD5` is filled,
    `SHA256` empty, `URL` is `<base>/purpur/<v>/<b>/download`.
  - `TestCanvasLatestIsTheNewestSuccessfulStableNonExperimental` with the
    filter from `hack/canvas-pin.sh`; `SHA256` and `MD5` empty.
  - `TestVelocityGoesThroughFill`: type `velocity` queries
    `/projects/velocity/...`; `folia` queries `/projects/folia/...`.
  - `TestAnUnreachableUpstreamIsNotBuildNotFound`: closed server gives an
    error with `!errors.Is(err, ErrBuildNotFound)`.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement.** Send `User-Agent: spawnery-operator`. Time out each
  request after 30 s via the passed client.

- [ ] **Step 4: Run, expect PASS**

- [ ] **Step 5: Commit** `feat(software): look builds up at PaperMC, Purpur and Canvas`

---

### Task 3: The depot store and HTTP server

**Files:**
- Create: `internal/depot/manifest.go`, `internal/depot/store.go`,
  `internal/depot/server.go`, `internal/depot/client.go`
- Test: `internal/depot/store_test.go`, `internal/depot/server_test.go`

**Interfaces:**
- Consumes: `grpcauth.TokenReviewer` (`internal/grpcauth/identity.go:61`).
- Produces:
  ```go
  package depot
  type File struct { Path string `json:"path"`; SHA256 string `json:"sha256"`; Size int64 `json:"size"` }
  type Manifest struct { Type, Version, Build string; UpstreamSHA256 string `json:"upstreamSHA256"`; Files []File `json:"files"` }
  func (m Manifest) Digest() (string, error)          // hex sha256 of json.Marshal(m) with Files sorted by Path
  type Store struct { Root string; Clock func() time.Time }
  func (s *Store) Manifest(key string) (Manifest, bool, error)
  func (s *Store) Put(key string, tarStream io.Reader) (Manifest, error)   // tmp dir, verify, rename
  func (s *Store) WriteTree(key string, w io.Writer) error                 // tar of every manifest file
  func (s *Store) Retain(keys []string) error
  func (s *Store) CollectGarbage(grace time.Duration) ([]string, error)    // removed keys
  type Server struct { Store *Store; Reviews grpcauth.TokenReviewer; Namespace, Audience string }
  func (s *Server) Handler() http.Handler
  type Client struct { Base string; HTTP *http.Client; Token func() (string, error) }
  func (c *Client) Manifest(ctx context.Context, key string) (Manifest, bool, error)
  func (c *Client) Upload(ctx context.Context, key, dir string) error       // tars dir; manifest.json must be in it
  func (c *Client) Fetch(ctx context.Context, key, treeDigest, dest string) error
  func (c *Client) Retain(ctx context.Context, keys []string) error
  ```
  Routes: `GET /v1/builds/{key}/manifest.json`, `GET /v1/builds/{key}/tree.tar`,
  `PUT /v1/builds/{key}` (writer), `POST /v1/retain` body `{"keys":[…]}`
  (operator). `{key}` is `<type>/<version>/<build>`.

- [ ] **Step 1: Write the failing tests**
  - `TestPutVerifiesEveryFileAgainstTheManifest`: a tar whose file differs
    from its manifest entry returns an error and leaves no key behind.
  - `TestAPutKilledHalfwayLeavesNothingVisible` (Review Focus 4): feed `Put`
    a reader that fails after the first file; `Manifest(key)` reports not
    found and no directory but `Root/.tmp` exists; a later complete `Put`
    succeeds.
  - `TestPathsCannotLeaveTheBuild`: a tar entry `../x` or `/etc/x` is
    refused.
  - `TestGarbageKeepsWhatWasRetainedWithinTheGrace`: with a fake clock, a key
    uploaded at t0 and never retained is removed at t0+7d+1s and kept at
    t0+7d−1s; a key in the last `Retain` set at t0+6d survives t0+8d.
  - `TestWritesNeedThePrepareAccount`: `PUT` with a token the fake reviewer
    maps to `system:serviceaccount:spawnery-system:spawnery-prepare` and a pod
    extra is 201; the same account without the pod-name extra is 403;
    `spawnery-operator` is 403 on `PUT` and 204 on `/v1/retain`; no token is
    401; reads need no token.
  - `TestFetchRefusesAnotherTreeDigest`: `Client.Fetch` with a digest that is
    not `Manifest.Digest()` errors before writing into `dest`.
  - `TestFetchRefusesAFileThatChangedInTransit`: a handler that serves a
    tampered `tree.tar` makes `Fetch` fail and leaves `dest` without that
    file.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement.** Layout under `Root`:
  `builds/<type>/<version>/<build>/{manifest.json,tree/…}`,
  `builds/<key>/retained` (mtime is the last retain or the upload),
  `.tmp/` for uploads. Review results reuse the audience check from
  `grpcauth.Authenticator.reviewToken` (copy the logic; it is unexported).

- [ ] **Step 4: Run, expect PASS** `go test ./internal/depot/ -race -count=1`

- [ ] **Step 5: Commit** `feat(depot): an in-cluster store for prepared server builds`

---

### Task 4: `spawnery-depot` binary, image and chart

**Files:**
- Create: `cmd/spawnery-depot/main.go`, `nix/depot-image.nix`,
  `charts/spawnery/templates/depot.yaml`
- Modify: `flake.nix` (package `spawnery-depot`, `depot-image`, `vendorHash`
  untouched), `Makefile` (`depot-image`, `depot-image-load`),
  `charts/spawnery/values.yaml` (`depot:` block),
  `.github/workflows/release.yml` (publish `depot-image` beside `worldsync-image`)
- Test: `cmd/spawnery-depot/main_test.go`, a `helm template` assertion in the
  existing chart test (find it with `grep -rln "helm template" hack internal`)

**Interfaces:**
- Consumes: Task 3 `Store`, `Server`.
- Produces: Service `spawnery-depot.<release ns>.svc:8080`; labels
  `app.kubernetes.io/name: spawnery`, `app.kubernetes.io/component: depot`;
  ServiceAccounts `spawnery-depot` (bound to `system:auth-delegator` for
  TokenReview, and a Role granting `get` on pods in the release namespace,
  which the depot uses to bind a write to its key) and `spawnery-prepare`;
  values
  `depot.storage` (`20Gi`), `depot.storageClassName` (`""`),
  `depot.image.{repository,tag,digest}`.

- [ ] **Step 1: Write the failing test** `TestFlagsBuildAWorkingServer`:
  `run([]string{"--root", t.TempDir(), "--listen", "127.0.0.1:0"}, fakeReviewer)`
  serves `GET /v1/builds/paper/26.3/271/manifest.json` with 404 and stops on
  context cancel.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement** flags `--root` (default `/var/lib/spawnery-depot`),
  `--listen` (`:8080`), `--namespace` (from `POD_NAMESPACE`),
  `--gc-interval` (`1h`), `--gc-grace` (`168h`). The chart's depot Deployment
  uses `strategy: Recreate` (RWO claim), `readOnlyRootFilesystem`, non-root,
  and a NetworkPolicy admitting TCP 8080 from any namespace's pods labelled
  `spawnery.cloud/managed-by: spawnery-operator`, from the operator pods, and
  from pods labelled `app.kubernetes.io/component: prepare`.

- [ ] **Step 4: Verify**
  Run: `go test ./cmd/spawnery-depot/ -count=1` → PASS;
  `nix build .#depot-image -L` → builds;
  `helm template charts/spawnery | grep -c 'name: spawnery-depot'` → ≥ 3.

- [ ] **Step 5: Commit** `feat(depot): binary, image and chart`

---

### Task 5: Preparing a build (`internal/software/prepare`)

**Files:**
- Create: `internal/software/prepare/prepare.go`,
  `internal/software/prepare/launch.go`
- Test: `internal/software/prepare/launch_test.go`,
  `internal/software/prepare/prepare_test.go`,
  `hack/launch-parity-test.sh`
- Modify: `Makefile` (`launch-parity-test` in the `image-test` prerequisites)

**Interfaces:**
- Consumes: Task 1 `Ref`, Task 2 `Release`, Task 3 `Manifest`, `File`.
- Produces:
  ```go
  package prepare
  func Download(ctx context.Context, rel software.Release, pinnedSHA256 string, dest string) (sha256 string, err error)
  func Patch(ctx context.Context, java, jar, workDir string) error          // paperclip patch-only
  func WriteLaunch(jar, workDir, home string) error                          // launch.classpath, launch.main
  func Assemble(rel software.Release, jarSHA256, workDir string) (depot.Manifest, error) // writes manifest.json
  var ErrNotBundler = errors.New("jar has no bundler manifests")
  ```
  For Velocity `Assemble` expects only `velocity.jar` in `workDir`.

- [ ] **Step 1: Write the failing tests**
  - `TestWriteLaunchMatchesTheNixDerivation`: a fixture zip with
    `META-INF/versions.list` (`hash\tid\tpaper-26.3.jar`),
    `META-INF/libraries.list` (two entries) and `META-INF/main-class` plus the
    matching files under `workDir/{versions,libraries}` produces
    `launch.classpath` =
    `/opt/server/versions/paper-26.3.jar:/opt/server/libraries/a.jar:/opt/server/libraries/b.jar`
    (versions first, then libraries, list order kept) and `launch.main` equal
    to the main-class content.
  - `TestWriteLaunchRefusesAMissingLibrary` names the missing path.
  - `TestAJarWithoutBundlerManifestsIsNotBundler`: `errors.Is(err, ErrNotBundler)`.
  - `TestDownloadChecksEveryDigestItHas`: a served jar with a wrong SHA-256
    (Fill), wrong MD5 (Purpur), or not matching `pinnedSHA256` fails; Canvas
    with no digest and no pin succeeds.
  - `hack/launch-parity-test.sh`: builds `.#purpur-repo` and `.#paper-jar`,
    runs `WriteLaunch` through a tiny `go run` against the repo copy with home
    `/opt/purpur`, and diffs against the `launch.classpath`/`launch.main` that
    `nix/flat-launch.nix` produced for the Purpur image.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement.** `Patch` runs
  `java -Dpaperclip.patchonly=true -DbundlerRepoDir=. -jar <jar>` in `workDir`
  with `cmd.Dir = workDir`, as `nix/purpur.nix` does; paperclip downloads
  Mojang's jar itself and checks it against its own `download-context`.

- [ ] **Step 4: Run, expect PASS**; `make launch-parity-test` → no diff.

- [ ] **Step 5: Commit** `feat(software): prepare a build for the depot`

---

### Task 6: `spawnery-software prepare` and `spawnery-software fetch`

**Files:**
- Create: `cmd/spawnery-software/main.go`
- Test: `cmd/spawnery-software/main_test.go`
- Modify: `flake.nix` (package `spawnery-software`, static like
  `spawnery-config`)

**Interfaces:**
- Consumes: Tasks 2, 3, 5.
- Produces the command lines the operator writes (Tasks 9 and 10):
  - `spawnery-software prepare --type T --version V --build B --url U [--sha256 S] [--md5 M] [--pin P] (--out DIR | --upload URL)`;
    `--upload` reads the token from
    `/var/run/spawnery/depot/token`.
  - `spawnery-software fetch --key K --tree-digest D --dest /opt/server`,
    depot base URL from env `SPAWNERY_DEPOT`; retries with backoff from 1 s
    doubling to 30 s, forever, logging one line per attempt.

- [ ] **Step 1: Write the failing tests**
  - `TestPrepareToADirectoryForVelocity`: a served fake jar, `--out dir`
    leaves `dir/velocity.jar` and `dir/manifest.json`.
  - `TestFetchRetriesUntilTheDepotAnswers`: depot handler answers 503 twice,
    then serves; fetch completes and `dest` holds the files.
  - `TestFetchStopsOnADigestMismatch` exits non-zero without retrying.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement.** `prepare` = `software.CheckSupported` → Download → (Patch + WriteLaunch for
  paper, purpur, folia, canvas; rename to `velocity.jar` for velocity) →
  Assemble → `--out` copies / `--upload` calls `Client.Upload`. `ErrNotBundler`
  and `ErrUnsupported` print a one-line reason and exit 2.

- [ ] **Step 4: Run, expect PASS**

- [ ] **Step 5: Commit** `feat(software): the prepare and fetch commands`

---

### Task 7: The generic images

**Files:**
- Create: `nix/server-image.nix`, `nix/proxy-image.nix`,
  `hack/generic-image-test.sh`
- Modify: `image/entrypoint.sh`, `image/velocity-entrypoint.sh`
  (agent path from `SPAWNERY_AGENT_JAR`, default
  `$PAPER_HOME/agent/spawnery-agent.jar` / `$VELOCITY_HOME/agent/…`),
  `image/entrypoint_test.go`, `image/velocity_entrypoint_test.go`,
  `flake.nix` (`server-image`, `proxy-image`, `imageTag` attrs like the
  others), `Makefile` (`server-image{,-load,-test}`, `proxy-image{,-load,-test}`)

**Interfaces:**
- Consumes: Task 6 binary.
- Produces: image config `Env` with `SPAWNERY_PAPER_HOME=/opt/server` (server)
  or `SPAWNERY_VELOCITY_HOME=/opt/server` (proxy),
  `SPAWNERY_AGENT_JAR=/opt/spawnery/agent/spawnery-agent.jar`,
  `/usr/local/bin/spawnery-software`. The server image's JRE is the full
  `jdk25_headless`'s JRE (no jlink module list); the proxy keeps
  `nix/velocity-jre.nix`.

- [ ] **Step 1: Write the failing tests**
  - `TestTheAgentJarComesFromSpawneryAgentJar` in both entrypoint tests: with
    `SPAWNERY_AGENT_JAR` pointing at a fixture, `plugins/spawnery-agent.jar`
    is that file; without it, the old path still wins (old images keep
    working).
  - `hack/generic-image-test.sh`: for each pinned server pair in
    `tested.json` and for velocity, run
    `spawnery-software prepare --out` in a container with network, then start
    the generic image with `--network none`, `-v out:/opt/server:ro`, the
    podspec's constraints (as `hack/image-test.sh` does), and wait for the
    readiness probe (`spawnery-slp`); grep the log for `downloading` as the
    existing image test does.

- [ ] **Step 2: Run, expect FAIL** (`go test ./image/ -count=1`, image test missing)

- [ ] **Step 3: Implement**

- [ ] **Step 4: Verify**
  Run: `go test ./image/ -count=1` → PASS;
  `env TMPDIR="$HOME/.cache/spawnery-tmp" make server-image-test proxy-image-test CONTAINER=podman`
  → both pinned server pairs on 26.3 and 1.21.11 become ready, velocity
  ready, `no download attempted`. On 1.21.11 the agent is expected to fail
  until Task 14; the test here asserts the server answers SLP, not agent
  registration.

- [ ] **Step 5: Commit** `feat(images): generic server and proxy images`
  (body: `imageVersion` must move with the next release, `image/` changed)

---

### Task 8: API fields

**Files:**
- Modify: `api/v1alpha1/common_types.go` (types, conditions, reasons),
  `api/v1alpha1/servergroup_types.go`, `api/v1alpha1/proxygroup_types.go`,
  generated files
- Test: `api/v1alpha1/servergroup_envtest_test.go`,
  `api/v1alpha1/proxygroup_envtest_test.go`

**Interfaces:**
- Produces:
  ```go
  // +kubebuilder:validation:Enum=paper;purpur;folia;canvas;velocity
  type SoftwareType string
  type SoftwareSpec struct {
      Type SoftwareType `json:"type"`
      // +kubebuilder:validation:MinLength=1
      Version string `json:"version"`
      // +kubebuilder:default=latest
      // +kubebuilder:validation:Pattern=`^(latest|[0-9]+)$`
      Build string `json:"build,omitempty"`
      // +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
      SHA256 string `json:"sha256,omitempty"`
  }
  type SoftwareStatus struct {
      Type SoftwareType `json:"type"`; Version string `json:"version"`; Build string `json:"build"`
      SHA256 string `json:"sha256,omitempty"`; TreeDigest string `json:"treeDigest,omitempty"`
      Image string `json:"image"`; Tested bool `json:"tested"`
      ResolvedAt *metav1.Time `json:"resolvedAt,omitempty"`
  }
  const ConditionSoftwareReady = "SoftwareReady"; ConditionSoftwareTested = "SoftwareTested"
  const ReasonSoftwareInDepot = "InDepot"; ReasonSoftwarePreparing = "Preparing"
  const ReasonPreparationFailed = "PreparationFailed"; ReasonUpstreamUnreachable = "UpstreamUnreachable"
  const ReasonBuildNotFound = "BuildNotFound"; ReasonDigestMismatch = "DigestMismatch"
  const ReasonVersionUnsupported = "VersionUnsupported"; ReasonTested = "Tested"; ReasonUntested = "Untested"
  ```
  `ServerGroupSpec.Software *SoftwareSpec` and `ProxyGroupSpec.Software`,
  `Status.Software *SoftwareStatus` on both. `Image` loses `MinLength=1`,
  gains `omitempty`, and the doc comment says what it means with and without
  `software` (§5.2).

- [ ] **Step 1: Write the failing envtest tests**
  - `TestAServerGroupNeedsSoftwareOrAnImage`: neither → refused with
    message `"one of spec.software and spec.image must be set"`; only
    `software` → accepted; only `image` → accepted.
  - `TestAServerGroupRefusesVelocity`, `TestAProxyGroupTakesOnlyVelocity`.
  - `TestBuildDefaultsToLatestAndTakesOnlyDigits`: `"2661"` ok, `"v2"`
    refused, unset → stored `"latest"`.

- [ ] **Step 2: Run, expect FAIL** `go test ./api/v1alpha1/ -run 'Software|Velocity|Latest' -count=1`

- [ ] **Step 3: Implement** with CEL rules on the spec structs:
  `has(self.software) || (has(self.image) && size(self.image) > 0)`;
  ServerGroup `!has(self.software) || self.software.type != 'velocity'`;
  ProxyGroup `!has(self.software) || self.software.type == 'velocity'`.
  Run `make manifests generate`.

- [ ] **Step 4: Run, expect PASS**; `make test` → PASS.

- [ ] **Step 5: Commit** `feat(api): spec.software and status.software` with
  the generated CRDs, chart CRDs and `docs/reference/crds.md`.

---

### Task 9: Pods with software, and the NetworkPolicies

**Files:**
- Create: `internal/podspec/software.go`
- Modify: `internal/podspec/server.go` (`BuildServerPod`),
  `internal/podspec/proxy.go` (`renderProxyPod`, `BuildProxyPod`),
  `internal/podspec/netpol.go`, `internal/podspec/server.go`
  (`reservedVolumeNames`, `checkMountCollision`),
  `internal/controller/server_controller.go:349` and
  `internal/controller/proxygroup_controller.go:612` (call `WithDepot`)
- Test: `internal/podspec/software_test.go`,
  `internal/podspec/hash_golden_test.go`, `internal/podspec/netpol_test.go`

**Interfaces:**
- Consumes: Task 8 types.
- Produces:
  ```go
  const SoftwareVolumeName = "software"; SoftwareMountPath = "/opt/server"
  const FetchContainerName = "fetch-software"; EnvDepotEndpoint = "SPAWNERY_DEPOT"
  const DepotPort int32 = 8080
  var ErrSoftwareUnresolved = errors.New("software not resolved yet")
  func DepotPodLabels() map[string]string   // name: spawnery, component: depot
  func WithDepot(pod *corev1.Pod, endpoint string)
  ```
  With `spec.software` set, the main container's image is
  `status.software.image`, it mounts `software` read-only at `/opt/server`,
  and an init container `fetch-software` (same image, same security context)
  runs `/usr/local/bin/spawnery-software fetch --key <key> --tree-digest <d> --dest /opt/server`
  with the volume writable. The volume is a disk `emptyDir`. Without
  `status.software` (or empty `treeDigest`) both builders return
  `ErrSoftwareUnresolved`.

- [ ] **Step 1: Write the failing tests**
  - `TestASoftwareGroupGetsTheFetchContainer` (server and proxy).
  - `TestTheDepotEndpointStaysOutOfTheHash`: two `WithDepot` endpoints, one
    `DesiredServerHash`.
  - `TestAGroupWithoutSoftwareKeepsItsGolden`: existing goldens unchanged
    (run the golden test without `-update`).
  - `TestSwitchingToSoftwareAndBackRestoresTheHash` (Review Focus 5): hash
    with `image: X`, then with software, then with `image: X` again; first and
    third equal, second differs.
  - New golden case `software purpur 26.3 2661` in `hash_golden_test.go`.
  - `TestAUserMountAtOptServerIsRefused`.
  - `TestBackendsAndProxiesMayReachTheDepot`: both policies carry an egress
    rule to namespace `operatorNamespace` AND pods `DepotPodLabels()` on TCP
    8080 (one peer, both selectors, as the agent rule does).

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement.** Add `DepotEndpoint string` to `Options` in
  `internal/controller/setup.go` and to the Server and ProxyGroup
  reconcilers, wired in `SetupAll`; the controllers call
  `podspec.WithDepot(built, r.DepotEndpoint)` after building, beside
  `WithAOTCache`. Task 11 adds the flag that fills it.

- [ ] **Step 4: Run, expect PASS** `go test ./internal/podspec/ -count=1`; then
  `go test ./internal/controller/ -count=1` still PASS.

- [ ] **Step 5: Commit** `feat(podspec): pods fetch their build from the depot`
  (body states that hash goldens of groups without `software` did not move).

---

### Task 10: The preparation Job

**Files:**
- Create: `internal/podspec/prepare.go`
- Test: `internal/podspec/prepare_test.go`

**Interfaces:**
- Consumes: Task 1 `Ref.JobName`, Task 2 `Release`, Task 6 command line.
- Produces:
  ```go
  const PrepareServiceAccountName = "spawnery-prepare"; DepotTokenAudience = "spawnery-depot"
  func BuildPrepareJob(rel software.Release, pin, image, namespace, depotEndpoint string,
      pullSecrets []corev1.LocalObjectReference, proxyEnv []corev1.EnvVar) *batchv1.Job
  ```
  `proxyEnv` carries the operator's `HTTPS_PROXY`/`NO_PROXY` (§5.3) into the
  container unchanged; nil adds nothing.
  Name `rel.Ref.JobName()`, labels `app.kubernetes.io/name: spawnery`,
  `app.kubernetes.io/component: prepare` on the Job and its pod template,
  `spawnery.cloud/software-key` annotation = `rel.Ref.Key()` on the Job and
  on the pod template (the depot refuses an upload whose pod lacks it or
  names another key); `backoffLimit: 2`; no TTL; pod
  `restartPolicy: Never`, `automountServiceAccountToken: false`, projected
  token (audience `spawnery-depot`, 600 s) at
  `/var/run/spawnery/depot/token`, `emptyDir` work dir at `/work`, `/tmp`
  emptyDir, read-only root, non-root, `RuntimeDefault` seccomp. Memory request
  and limit are measured in Step 4 and written down with the measurement.

- [ ] **Step 1: Write the failing test** `TestThePrepareJobRunsTheCommandWithEveryDigest`
  asserting name, labels, args (`--sha256`, `--md5` only when non-empty,
  `--pin` only when set, `--upload` = endpoint), token projection, that no
  container mounts a service account token, and that a `proxyEnv` of
  `HTTPS_PROXY=http://proxy:3128` reaches the container's env.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement**

- [ ] **Step 4: Measure and verify.** Run the Job's command once in the
  server image for purpur 26.3 with `/usr/bin/time -v` and record the
  maximum resident size; set the request to that rounded up and the limit to
  twice it, with a one-line comment naming the measurement and date. Test
  PASS.

- [ ] **Step 5: Commit** `feat(podspec): the job that prepares a build`

---

### Task 11: `SoftwareResolver` and the reconcilers

**Files:**
- Create: `internal/controller/software.go`
- Modify: `internal/controller/setup.go` (`Options`: `Upstream`,
  `Depot`, `DepotEndpoint`, `ServerImage`, `ProxyImage`, `SoftwareRefresh`),
  `internal/controller/servergroup_controller.go` (gate in the switch at
  `:174` and `mayResize` at `:262`), `internal/controller/proxygroup_controller.go`
  (gate before pod creation near `:612`), `cmd/spawnery-operator/main.go`
  (flags), `charts/spawnery/templates/deployment.yaml` and `values.yaml`
  (`images.server`, `images.proxy`, `software.refresh`, `httpsProxy`,
  `noProxy`, depot token projection for the operator), `internal/rbacaudit/required.go`
- Test: `internal/controller/software_test.go` (envtest)

**Interfaces:**
- Consumes: Tasks 1, 2, 3 (`depot.Client.Manifest`), 8, 9, 10.
- Produces:
  ```go
  type DepotReader interface { Manifest(ctx context.Context, key string) (depot.Manifest, bool, error) }
  type SoftwareResolver struct {
      Client client.Client; Upstream software.Upstream; Depot DepotReader; Recorder events.EventRecorder
      OperatorNamespace, DepotEndpoint, ServerImage, ProxyImage string
      Refresh time.Duration; Clock func() time.Time
  }
  // Reconcile updates *status and *conds in place; ready means pods may be built.
  func (s *SoftwareResolver) Reconcile(ctx context.Context, owner client.Object, spec *v1alpha1.SoftwareSpec,
      image string, status **v1alpha1.SoftwareStatus, conds *[]metav1.Condition) (ready bool, requeue time.Duration, err error)
  ```
  RBAC: `+kubebuilder:rbac:groups=batch,namespace=spawnery-system,resources=jobs,verbs=get;list;watch;create;delete`
  on a non-doc-comment line (see CLAUDE.md), plus the matching entry in
  `internal/rbacaudit/required.go`.

  Order inside `Reconcile` (one pass):
  1. `spec == nil`: clear `*status`, remove both conditions, return ready.
  2. `CheckSupported` fails → `SoftwareReady=False/VersionUnsupported`, not ready.
  3. Lookup when the build is `latest` and `ResolvedAt` is older than
     `Refresh` or `*status` is nil or names another type/version; or when the
     build is a number not yet in `*status`. Errors: `ErrBuildNotFound` →
     `BuildNotFound`; anything else → `UpstreamUnreachable`, keep `*status`,
     ready only if `*status` already has a `treeDigest` for this spec.
  4. `spec.sha256` set and lookup's `SHA256` non-empty and different →
     `DigestMismatch`.
  5. Depot has the manifest → if `spec.sha256` set, compare with
     `UpstreamSHA256` (mismatch → `DigestMismatch`); write `*status` with
     `Image` = `image` or the role's default, `TreeDigest`, `Tested`,
     `ResolvedAt`; `SoftwareReady=True/InDepot`; ready.
  6. Depot lacks it → get the Job by name. None: create `BuildPrepareJob`
     (an `AlreadyExists` is success), `Preparing`. Failed: `PreparationFailed`
     with `kubectl logs -n <ns> job/<name>` in the message, no recreate.
     Succeeded but manifest absent (garbage): delete the Job, `Preparing`.
     Requeue 10 s while preparing.
  7. `SoftwareTested` True/`Tested` or False/`Untested` with
     `"spawnery tests <type> on " + TestedSummary(type) + "; this version is untested and nothing is guaranteed"`;
     one Warning event `UntestedSoftware` per resolved build (on the
     transition, as the volume branch at `servergroup_controller.go:200` does).

  While a resolved build moves to a new one, `*status` keeps the old build
  until the new one is in the depot, so pods keep their hash until then.
  `ServerGroup`: not ready → `Accepted` stays as it is, `mayResize` false;
  `ProxyGroup`: no new proxy pods.

- [ ] **Step 1: Write the failing envtest tests**, each with a fake
  `Upstream` and fake `DepotReader`:
  - `TestALatestGroupResolvesPreparesAndBecomesReady`: first pass creates Job
    `prepare-…`, condition `Preparing`, no Server objects; depot reports the
    manifest; next pass sets `status.software.build == "2661"`,
    `treeDigest`, `SoftwareReady=True`, and Servers appear.
  - `TestUpstreamDownBeforeTheFirstResolution` (Review Focus 1): no Job, no
    Server, `UpstreamUnreachable`, requeue > 0.
  - `TestUpstreamDownLaterKeepsTheBuild`: resolved group, lookup fails after
    `Refresh`: status unchanged, still ready.
  - `TestTwoGroupsOneJob` (Review Focus 2).
  - `TestAFailedJobIsReportedAndNotRecreated`.
  - `TestLatestMovesOnlyOnceTheNewBuildIsInTheDepot`: refresh returns 2662;
    while the depot lacks it, `status.software.build` stays `2661`.
  - `TestAPinnedDigestThatDoesNotMatchStopsTheGroup`.
  - `TestAnUntestedVersionWarnsOnce`: `folia 26.3` gets `SoftwareTested=False`
    and one `UntestedSoftware` event over two passes.
  - `TestAnOperatorUpgradeMovesTheDefaultImage`: change `ServerImage`,
    reconcile, `status.software.image` follows; with `spec.image` set it does
    not.
  - `TestAGroupWithoutSoftwareGetsNoSoftwareConditions`.

- [ ] **Step 2: Run, expect FAIL** `go test ./internal/controller/ -run Software -count=1`

- [ ] **Step 3: Implement**, flags `--server-image`, `--proxy-image`,
  `--depot-endpoint` (default `http://spawnery-depot.<operator-namespace>.svc:8080`),
  `--software-refresh` (`1h`), `--upstream-fill`, `--upstream-purpur`,
  `--upstream-canvas` (defaults from `software.DefaultEndpoints()`). The chart
  passes the image flags from `images.server`/`images.proxy`, whose tags move
  with `imageVersion`; extend `hack/image-tag-pins-agree.sh` to check them.

- [ ] **Step 4: Run, expect PASS**; `make test` PASS (rbacaudit included).

- [ ] **Step 5: Commit** `feat(controller): resolve, prepare and gate on server software`

---

### Task 12: Retaining builds in use

**Files:**
- Create: `internal/controller/retain.go`
- Modify: `internal/controller/setup.go` (add the runnable, leader-only)
- Test: `internal/controller/retain_test.go`

**Interfaces:**
- Consumes: Task 3 `Client.Retain`, Task 9 init container args.
- Produces: `type Retainer struct { Client client.Client; Depot interface{ Retain(context.Context, []string) error }; Interval time.Duration }`
  implementing `manager.Runnable` and `NeedLeaderElection() bool { return true }`.
  Interval `10m`.

- [ ] **Step 1: Write the failing test** `TestRetainSendsEveryKeyInUse`: two
  groups with `status.software`, one pod whose `fetch-software` args name a
  third key; one `Retain` call with all three, sorted, deduplicated.

- [ ] **Step 2: Run, expect FAIL**  **Step 3: Implement**  **Step 4: PASS**

- [ ] **Step 5: Commit** `feat(controller): keep the builds groups still use`

---

### Task 13: The warning before applying

**Files:**
- Create: `hack/software-policy.sh`, `hack/software-policy-test.sh`,
  `charts/spawnery/templates/software-warning-policy.yaml` (generated)
- Modify: `Makefile` (`manifests` runs the script, `test` runs its test)

**Interfaces:**
- Consumes: `internal/software/tested.json`.
- Produces: a `ValidatingAdmissionPolicy` `spawnery-untested-software` with
  `validationActions: [Warn]` bound to ServerGroups and ProxyGroups, one
  validation whose expression is
  `!has(object.spec.software) || [<pairs>].exists(p, p == object.spec.software.type + ' ' + object.spec.software.version)`
  and whose message is the condition text from Task 11.

- [ ] **Step 1: Write the failing test** `hack/software-policy-test.sh`: the
  generated file lists exactly the six pairs; after editing `tested.json` in a
  temp copy, rerunning the script changes the file.

- [ ] **Step 2: FAIL**  **Step 3: Implement**  **Step 4: PASS** and
  `make manifests` leaves the tree clean.

- [ ] **Step 5: Commit** `feat(chart): warn on untested server software before applying`

---

### Task 14: The agent on 1.21.x

**Files:**
- Modify: `agent/paper/src/main/resources/paper-plugin.yml` (`api-version: '1.21'`),
  `proto/spawnery/agent/v1alpha1/agent.proto` (`Hello.server_version = 5`),
  generated proto code, `internal/agentpb/testdata/agent.wire.golden`,
  `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/ServerRole.kt`
  (send `Bukkit.getVersion()`), the Velocity role (send
  `proxy.version.version`), `internal/agent/registry.go` (keep it),
  `api/v1alpha1/server_types.go` (`status.serverVersion`),
  `internal/controller/server_controller.go` (write it),
  `hack/agent-test.sh` (`SOFTWARE_DIR`, `VELOCITY_SOFTWARE_DIR`),
  `Makefile` (`generic-agent-test`)
- Create: `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/Compat.kt`
  (only if Step 4 finds calls to shim), `agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/Features.kt`
- Test: `agent/paper/src/test/kotlin/…/FeaturesTest.kt`,
  `internal/controller/server_controller_test.go`

**Interfaces:**
- Produces: `Features.guard(name: String, block: () -> Unit)`: runs `block`,
  catches `LinkageError`, logs once `"spawnery: <name> is unavailable on this server version (<error>)"`,
  and returns. The session loop, readiness and player counts are not guarded:
  a `LinkageError` there propagates and the plugin fails to enable.

- [ ] **Step 1: Write the failing tests**
  - `FeaturesTest`: a block throwing `NoSuchMethodError` is logged once over
    two calls and does not propagate.
  - `TestTheServerStatusCarriesTheReportedVersion` (Go).
  - Wire golden: `go test ./internal/agentpb -run TestTheWireFormatMatchesTheGolden`
    fails after the proto change; then `-update` and commit.

- [ ] **Step 2: Run, expect FAIL**

- [ ] **Step 3: Implement** the guard around every feature registration in
  `AgentPlugin.kt` except the session loop, readiness and player reports;
  `make proto`; `start_agent` in `hack/agent-test.sh` adds
  `-v "$SOFTWARE_DIR:/opt/server:ro"` when the image is `$IMAGE` and
  `SOFTWARE_DIR` is set (`VELOCITY_SOFTWARE_DIR` likewise).

- [ ] **Step 4: Find the calls 1.21.11 lacks.** Prepare
  `purpur 1.21.11 2568` with `spawnery-software prepare --out`, run
  `make generic-agent-test` against it, and for each `NoSuchMethodError` or
  `NoClassDefFoundError` in the log add a branch in `Compat.kt` chosen once at
  startup. Repeat until every phase passes on 1.21.11 and on 26.3.

- [ ] **Step 5: Verify**
  Run: `make agent` → PASS; `make generic-agent-test` for both pinned Purpur
  pairs → every phase PASS; `make agent-test` (old image) → PASS.

- [ ] **Step 6: Commit** `feat(agent): run on Minecraft 1.21 and report the server version`

---

### Task 15: CI, release and the weekly check

**Files:**
- Create: `.github/workflows/software-check.yml`
- Delete: `.github/workflows/pin-bump.yml`
- Modify: `.github/workflows/ci.yml` (`images` job: `server-image-test`,
  `proxy-image-test`, `generic-agent-test` for both lines),
  `.github/workflows/release.yml` (publish `server-image`, `proxy-image`,
  `depot-image`; the old `purpur`, `canvas`, `velocity` images stay in the
  loop for this release),
  `docs/contributing/development.md`

**Interfaces:**
- Produces: `software-check.yml`, weekly (`cron: "23 4 * * 1"`) and on
  dispatch: for each pair in `tested.json`, resolve `latest`, run
  `generic-image-test` and `generic-agent-test` with it, and on failure open
  (or comment on) one issue titled `Upstream build fails: <type> <version> <build>`
  with the failing step's last 100 log lines. No branch, no PR, no release.
  It reuses the `PIN_BOT_*` app token only for the issue.

- [ ] **Step 1: Verify the workflow syntax**
  Run: `actionlint .github/workflows/software-check.yml .github/workflows/ci.yml .github/workflows/release.yml`
  (from the dev shell if present; otherwise note it) → no findings.

- [ ] **Step 2: Dry-run the check locally** with the resolution step's
  output piped into the test targets for `purpur 26.3`; expect PASS.

- [ ] **Step 3: Commit** `chore(ci): test the generic images, check upstream weekly instead of bumping pins`

---

### Task 16: End to end in kind, and the docs

**Files:**
- Create: `test/e2e/software_test.go`, `test/e2e/manifests/software.yaml`,
  `docs/guides/server-software.md`
- Modify: `hack/e2e.sh` (load `server-image`, `proxy-image`, `depot-image`),
  `docs/` navigation, `README.md` (the quick-start manifest gains the
  `software` form beside `image`)

**Interfaces:**
- Consumes: everything above.

- [ ] **Step 1: Write the e2e test** `TestASoftwareGroupComesUpFromTheDepot`:
  apply a Network, a ProxyGroup `velocity 4.3.2-SNAPSHOT build 59` and an ephemeral
  ServerGroup `purpur 26.3 build 2661` with `sha256` from `tested.json`;
  expect one Job per build to succeed, both groups `SoftwareReady=True`, a
  server `Running` and registered with the proxy; then
  `kubectl apply` a `folia 26.3` group and assert stderr contains
  `Warning: ` and `untested`.

- [ ] **Step 2: Run**
  `systemd-run --scope --user --property=Delegate=yes -- nix develop <repo> -c env KIND_EXPERIMENTAL_PROVIDER=podman TMPDIR="$HOME/.cache/spawnery-tmp" make e2e`
  (on `dev`, export `XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS` first) →
  PASS, including every existing subtest.

- [ ] **Step 3: Write `docs/guides/server-software.md`**: the `software`
  block, `latest` and its hourly roll, the tested list and what untested
  means, the upgrade roll and how `image:` pins against it, the depot and its
  storage, clusters without internet access (not supported; keep the old
  images), and the limitation that the depot speaks plain HTTP. Record the
  measured Job memory and first-start time from Step 2.

- [ ] **Step 4: Commit** `feat(e2e): a group from the depot, end to end` and
  `docs(guides): choosing server software in the manifest`.
