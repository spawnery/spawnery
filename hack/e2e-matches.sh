#!/usr/bin/env bash
# The matches run: two real Purpur servers carrying a stand-in game plugin
# (hack/match-standin) that hosts skyduel and opens every match it is given.
# First, with skyduel's openMatches at 1, the operator starts a match of it on
# its own, starts the next once the stand-in sets that one running and again
# once a player fills the next, and ends the empty one as surplus when
# openMatches is back at 0; the manifest keeps it at 0 for every other test.
# Matches are started and ended over a real agent session and read back from
# the network picture that session receives; a client logs in through a real
# Velocity proxy, is seated in a match and moved there; the group is sized by
# its free match places and a retired server stays until its last match has
# ended; a match's world is deleted after it and its players are sent on to
# the lobby; a client seated in one match is switched to another on the same
# server without a new login, and the stand-in hears its quit and join
# replayed; a match started, listed and ended from the proxy's console shows
# in the group's status and in Kubernetes events, as does one lost with its
# server's pod.
#
# Then test clients that read what a player is shown (internal/mcjoin) play
# on one server with two matches: players see each other in the world and the
# tab list only inside their match and outside the holding world, and chat,
# /me, a team message and a death message stay inside the match; a respawn
# lands in the match's world. A switch between the two matches changes who
# sees whom, also while the switched player is still in the holding world; a
# dead player is switched only after the respawn, and one whose new match ends
# before the respawn is sent on; a player who disconnects at the switch and is
# sent back while its seat waits gets a real join. The gateway's login rate
# limit is off, since every client logs in from one address. /cloud match
# join and send typed by players in the lobby seat and move them, with the
# wait for a second join and the manage node for send. Into a full match,
# such a join is refused, except for a player the stand-in gives
# spawnery.join.full.duels, who gets in and takes no seat.
# With the lobby's door closed, a player of an ended match is taken out of
# its world, the world unloaded, and the player disconnected at the
# 30-second bound. A teleport into an ended match's world is cancelled, and a
# nether portal and the end's exit keep a player inside the match. The
# manager starts, lists and ends a match by typing /cloud match, a player
# joins one by name, and a word that names nothing is answered where it was
# typed, and /cloud status shows each host's matches. A typed join whose
# login the match host turns away is answered by the proxy with the failed
# move, and the seat nobody logged in for lapses at 30 seconds. A dead
# player's switch ordered back before the respawn leaves no trace. The
# plugin API's events name each match and why it ended; a match ends by its game's maxSeconds and by the game plugin, and maxMatches
# refuses a second start. A proxy group added for one test, whose pod never
# starts and whose list names only the match group, holds the way out to
# its 30-second bound. The lobby group then runs two servers for the
# operator's group connect past closed doors. A send naming more than eight
# players sends eight and says so, a join typed into the proxy's console is
# refused, and the lobby completes match and game names. A group added for
# one test, whose join permission turns a login away, and the drain of its
# retired server both pass over the emptier lobby server with a closed door.
# Last, a typed join beside a proxy session that does not confirm moves is
# answered by the lobby. The
# stand-in also runs on the lobby, where it hosts no game. Not part of
# `make e2e`, whose images never resolve. hack/e2e-matches-canvas.sh runs
# this script with the match group on Canvas, hack/e2e-matches-luckperms.sh
# with the real LuckPerms beside the stand-in on the match group.
#
# Under rootless podman:
#
#   systemd-run --scope --user --property=Delegate=yes -- \
#     nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman make e2e-matches
set -euo pipefail

CLUSTER="${CLUSTER:-spawnery-e2e-matches}"
E2E_KEEP="${E2E_KEEP:-0}"
DEADLINE="${DEADLINE:-300}"
# kind drives the node through this; it is docker unless told otherwise.
RUNTIME="${KIND_EXPERIMENTAL_PROVIDER:-docker}"
# hack/e2e-matches-canvas.sh sets these: the server the match group runs, the
# manifest that names its image, and the tests that run on it.
MATCHES_SERVER="${MATCHES_SERVER:-purpur}"
MATCHES_MANIFEST="${MATCHES_MANIFEST:-test/e2e/manifests/matches.yaml}"
MATCHES_TESTS="${MATCHES_TESTS:-TestMatchesStartAndEnd|TestMatchesSeatAndDoor|TestMatchesSizeAndRetire|TestMatchesIsolateWorlds|TestMatchesSwitchInProcess|TestMatchesCommandsStatusAndEvents|TestMatchesKeepPlayersApart|TestMatchesSwitchAsPlayersSeeIt|TestMatchesJoinAndSendFromAClient|TestMatchesFullMatchLetsInTheBypass|TestMatchesWayOutWithNowhereToGo|TestMatchesTeleportGuard|TestMatchesPortalsStayInTheMatch|TestMatchesCloudMatchTypedByPlayers|TestMatchesTypedJoinWhoseMoveFails|TestMatchesSwitchTakenBackWhileDead|TestMatchesPluginEventsNameEachMatch|TestMatchesEndsByTheGameAndTheClock|TestMatchesWayOutWaitsForEveryProxyGroup|TestMatchesConnectToAGroupPassesClosedDoors|TestMatchesSendTakesEightNamesAtATime|TestMatchesJoinTypedIntoTheProxyConsole|TestMatchesTabCompletesMatchAndGameNames|TestMatchesProxyPassesClosedDoorsAtARuleAndADrain|TestMatchesTypedJoinBesideAProxyThatDoesNotConfirm|TestMatchesKeptOpen}"
# hack/e2e-matches-luckperms.sh sets this: a directory on this host whose
# content goes, with the stand-in, into EXTRA_PLUGIN_DIR on the node.
MATCHES_EXTRA_PLUGINS="${MATCHES_EXTRA_PLUGINS:-}"

# test/e2e's helpers look the operator up in this namespace.
OPERATOR_NAMESPACE=platform-system

# The hostPaths of the PersistentVolumes in the manifest.
PLUGIN_DIR=/var/lib/spawnery-e2e/match-plugins
FILES_DIR=/var/lib/spawnery-e2e/match-files
EXTRA_PLUGIN_DIR=/var/lib/spawnery-e2e/match-extra-plugins
# test/e2e/matches_test.go's leftoverWorld and controlWorld.
LEFTOVER_WORLD=world/dimensions/minecraft/e2e00000-0000-4000-8000-000000000001_leftover
CONTROL_WORLD=world/dimensions/minecraft/e2e-control

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

# docs/tutorial/kind-config.yaml binds a fixed host port, so a second cluster would fail late.
tutorial_join_port=30001
if ss -H -ltn "sport = :${tutorial_join_port}" 2>/dev/null | grep -q .; then
	echo "port ${tutorial_join_port} is already bound -- an e2e, tutorial or matches cluster is probably still up." >&2
	echo "kind clusters: $(kind get clusters 2>/dev/null | tr '\n' ' ')" >&2
	echo "only one can run at a time: delete the other first (kind delete cluster --name <name>)." >&2
	exit 1
fi

workdir="$(mktemp -d)"
KUBECONFIG="$workdir/kubeconfig"
export KUBECONFIG

created_cluster=0

dump() {
	echo "================ operator logs ================"
	kubectl -n "$OPERATOR_NAMESPACE" logs -l app.kubernetes.io/name=spawnery,app.kubernetes.io/component=operator --prefix --tail=-1 2>&1 || true
	echo "================ objects ================"
	kubectl get networks,servergroups,proxygroups,servers,pods,pv,pvc -A 2>&1 || true
	echo "================ the duels servers' own logs ================"
	kubectl -n minecraft logs -l spawnery.cloud/group=duels --prefix --tail=200 2>&1 || true
	echo "================ the lobby servers' and the gateway's own logs ================"
	kubectl -n minecraft logs -l spawnery.cloud/group=lobby --prefix --tail=200 2>&1 || true
	kubectl -n minecraft logs -l spawnery.cloud/group=gateway --prefix --tail=200 2>&1 || true
	echo "================ events ================"
	kubectl get events -A --sort-by=.lastTimestamp 2>&1 || true
}

cleanup() {
	local status=$?
	if [ "$status" -ne 0 ] && [ -s "$KUBECONFIG" ]; then
		dump
	fi
	if [ "$created_cluster" != "1" ]; then
		rm -rf "$workdir"
	elif [ "$E2E_KEEP" = "1" ]; then
		echo "E2E_KEEP=1: cluster '$CLUSTER' left standing; KUBECONFIG=$KUBECONFIG"
	else
		kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
		rm -rf "$workdir"
	fi
	exit "$status"
}
trap cleanup EXIT

# The lobby runs Purpur whatever the match group runs.
images=(operator velocity purpur)
if [ "$MATCHES_SERVER" != purpur ]; then
	images+=("$MATCHES_SERVER")
fi
echo "building the ${images[*]} images and the stand-in plugin"
for image in "${images[@]}"; do
	nix build -L ".#${image}-image" --out-link "result-${image}"
done
standin="$(nix build -L .#match-standin --no-link --print-out-paths)/match-standin.jar"

operator_repo="$(nix eval --raw '.#operator-image.imageName')"
operator_tag="$(nix eval --raw '.#operator-image.imageTag')"

manifest="$MATCHES_MANIFEST"
for name in "${images[@]:1}"; do
	image="$(nix eval --raw ".#${name}-image.imageName"):$(nix eval --raw ".#${name}-image.imageTag")"
	if ! grep -q "image: ${image}$" "$manifest"; then
		echo "$manifest does not name ${image}, which is an image this run" >&2
		echo "builds and loads. Nothing else puts it on the node, so the pods naming it" >&2
		echo "would sit in ErrImagePull and never reach Ready. imageVersion in flake.nix has" >&2
		echo "probably moved; the manifest's tag has to move with it." >&2
		exit 1
	fi
done
if ! grep -q "path: ${PLUGIN_DIR}$" "$manifest"; then
	echo "$manifest does not mount ${PLUGIN_DIR}, where this run puts the stand-in plugin." >&2
	exit 1
fi
if ! grep -q "path: ${FILES_DIR}$" "$manifest"; then
	echo "$manifest does not mount ${FILES_DIR}, where this run puts the leftover match folder." >&2
	exit 1
fi
if [ -n "$MATCHES_EXTRA_PLUGINS" ] && ! grep -q "path: ${EXTRA_PLUGIN_DIR}$" "$manifest"; then
	echo "$manifest does not mount ${EXTRA_PLUGIN_DIR}, where this run puts ${MATCHES_EXTRA_PLUGINS}." >&2
	exit 1
fi

# dockerTools emits a gzipped archive; `kind load image-archive` wants a plain tar.
archive() {
	local result="$1" out="$2"
	if gunzip -t "$result" 2>/dev/null; then
		gunzip -c "$result" >"$out"
	else
		cp -L "$result" "$out"
	fi
}
for image in "${images[@]}"; do
	archive "result-${image}" "$workdir/${image}.tar"
done

created_cluster=1
echo "creating kind cluster $CLUSTER"
kind create cluster --name "$CLUSTER" --config docs/tutorial/kind-config.yaml --wait 120s
for image in "${images[@]}"; do
	kind load image-archive "$workdir/${image}.tar" --name "$CLUSTER"
done

node="$(kind get nodes --name "$CLUSTER")"
echo "putting the stand-in plugin into ${node}:${PLUGIN_DIR}"
"$RUNTIME" exec "$node" mkdir -p "$PLUGIN_DIR"
"$RUNTIME" cp "$standin" "${node}:${PLUGIN_DIR}/match-standin.jar"
"$RUNTIME" exec "$node" ls -l "$PLUGIN_DIR"
if [ -n "$MATCHES_EXTRA_PLUGINS" ]; then
	echo "putting the stand-in plugin and ${MATCHES_EXTRA_PLUGINS} into ${node}:${EXTRA_PLUGIN_DIR}"
	"$RUNTIME" exec "$node" mkdir -p "$EXTRA_PLUGIN_DIR"
	"$RUNTIME" cp "$standin" "${node}:${EXTRA_PLUGIN_DIR}/match-standin.jar"
	"$RUNTIME" cp "${MATCHES_EXTRA_PLUGINS}/." "${node}:${EXTRA_PLUGIN_DIR}"
	"$RUNTIME" exec "$node" ls -lR "$EXTRA_PLUGIN_DIR"
fi
echo "putting a leftover match folder and a control folder into ${node}:${FILES_DIR}"
"$RUNTIME" exec "$node" sh -c "mkdir -p '${FILES_DIR}/${LEFTOVER_WORLD}' '${FILES_DIR}/${CONTROL_WORLD}' &&
	echo leftover >'${FILES_DIR}/${LEFTOVER_WORLD}/marker' &&
	echo control >'${FILES_DIR}/${CONTROL_WORLD}/marker'"
"$RUNTIME" exec "$node" find "$FILES_DIR"

# image.digest is cleared because the chart prefers a non-empty digest over the tag.
# startupDeadline stays at 5m: a real server generating a world needs more than e2e.sh's 20s.
helm install spawnery charts/spawnery \
	--namespace "$OPERATOR_NAMESPACE" \
	--create-namespace \
	--set image.repository="$operator_repo" \
	--set image.tag="$operator_tag" \
	--set image.digest="" \
	--set image.pullPolicy=Never \
	--set operator.allowPluginVolumes=true \
	--set operator.allowFileVolumes=true

installed_image="$(kubectl -n "$OPERATOR_NAMESPACE" get deployment spawnery-operator \
	-o jsonpath='{.spec.template.spec.containers[0].image}')"
if [ "$installed_image" != "${operator_repo}:${operator_tag}" ]; then
	echo "the installed Deployment names ${installed_image}, not the image this run" >&2
	echo "just built and loaded (${operator_repo}:${operator_tag}). Check what in" >&2
	echo "charts/spawnery outranks image.tag now." >&2
	exit 1
fi

# forwarding-secret-reader.yaml hard-codes spawnery-system as its subject's namespace.
check_forwarding_secret_reader_subject() {
	local ns="$1" got
	got="$(kubectl -n "$ns" get rolebinding spawnery-forwarding-secret-reader -o jsonpath='{.subjects[0].namespace}')"
	if [ "$got" != "$OPERATOR_NAMESPACE" ]; then
		echo "hack/e2e-matches.sh: spawnery-forwarding-secret-reader in $ns names a ServiceAccount in namespace '$got', want '$OPERATOR_NAMESPACE'. kubectl apply does not reject this, so it would otherwise fail silently. Likely cause: the sed rewrite above did not match -- config/rbac/forwarding-secret-reader.yaml's 'namespace: spawnery-system' anchor may have moved." >&2
		exit 1
	fi
}

kubectl create namespace minecraft
sed "s/namespace: spawnery-system/namespace: ${OPERATOR_NAMESPACE}/" config/rbac/forwarding-secret-reader.yaml |
	kubectl apply -n minecraft -f -
check_forwarding_secret_reader_subject minecraft

kubectl -n "$OPERATOR_NAMESPACE" rollout status deployment/spawnery-operator --timeout="${DEADLINE}s"

SPAWNERY_E2E_MATCHES=1 SPAWNERY_E2E_MATCHES_MANIFEST="$manifest" SPAWNERY_E2E_MATCHES_SERVER="$MATCHES_SERVER" \
	go test -tags e2e -count=1 -v -timeout 90m -run "$MATCHES_TESTS" ./test/e2e/...
