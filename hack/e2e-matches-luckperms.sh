#!/usr/bin/env bash
# The LuckPerms run: the cluster of hack/e2e-matches.sh, with the real
# LuckPerms (nix/luckperms.nix) beside the stand-in game plugin on the two
# duels servers. A client is given a permission through LuckPerms' console
# command and switched between two matches of one server, first with no
# switchSkipPlugins and then with LuckPerms on the list
# (TestMatchesSwitchWithLuckPerms). Not part of `make e2e` or `make
# e2e-matches`.
#
# Under rootless podman:
#
#   systemd-run --scope --user --property=Delegate=yes -- \
#     nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman make e2e-matches-luckperms
set -euo pipefail

CLUSTER="${CLUSTER:-spawnery-e2e-matches-luckperms}"
E2E_KEEP="${E2E_KEEP:-0}"
DEADLINE="${DEADLINE:-300}"
# kind drives the node through this; it is docker unless told otherwise.
RUNTIME="${KIND_EXPERIMENTAL_PROVIDER:-docker}"

# test/e2e's helpers look the operator up in this namespace.
OPERATOR_NAMESPACE=platform-system

# The hostPaths of the PersistentVolumes in test/e2e/manifests/matches-luckperms.yaml.
LOBBY_PLUGIN_DIR=/var/lib/spawnery-e2e/match-plugins
DUELS_PLUGIN_DIR=/var/lib/spawnery-e2e/luckperms-plugins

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
	kubectl -n minecraft logs -l spawnery.cloud/group=duels --prefix --tail=300 2>&1 || true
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

echo "building the operator image, the Purpur and Velocity images, the stand-in plugin and fetching LuckPerms"
nix build -L .#operator-image --out-link result-operator
nix build -L .#purpur-image --out-link result-purpur
nix build -L .#velocity-image --out-link result-velocity
standin="$(nix build -L .#match-standin --no-link --print-out-paths)/match-standin.jar"
luckperms="$(nix build -L .#luckperms-jar --no-link --print-out-paths)"
luckperms_libs="$(nix build -L .#luckperms-libs --no-link --print-out-paths)"
echo "LuckPerms jar: $luckperms; its libraries: $luckperms_libs"

operator_repo="$(nix eval --raw '.#operator-image.imageName')"
operator_tag="$(nix eval --raw '.#operator-image.imageTag')"
purpur_repo="$(nix eval --raw '.#purpur-image.imageName')"
purpur_tag="$(nix eval --raw '.#purpur-image.imageTag')"
velocity_repo="$(nix eval --raw '.#velocity-image.imageName')"
velocity_tag="$(nix eval --raw '.#velocity-image.imageTag')"

manifest=test/e2e/manifests/matches-luckperms.yaml
for image in "${purpur_repo}:${purpur_tag}" "${velocity_repo}:${velocity_tag}"; do
	if ! grep -q "image: ${image}$" "$manifest"; then
		echo "$manifest does not name ${image}, which is an image this run" >&2
		echo "builds and loads. Nothing else puts it on the node, so the pods naming it" >&2
		echo "would sit in ErrImagePull and never reach Ready. imageVersion in flake.nix has" >&2
		echo "probably moved; the manifest's tag has to move with it." >&2
		exit 1
	fi
done
for dir in "$LOBBY_PLUGIN_DIR" "$DUELS_PLUGIN_DIR"; do
	if ! grep -q "path: ${dir}$" "$manifest"; then
		echo "$manifest does not mount ${dir}, where this run puts plugins." >&2
		exit 1
	fi
done

# dockerTools emits a gzipped archive; `kind load image-archive` wants a plain tar.
archive() {
	local result="$1" out="$2"
	if gunzip -t "$result" 2>/dev/null; then
		gunzip -c "$result" >"$out"
	else
		cp -L "$result" "$out"
	fi
}
archive result-operator "$workdir/operator.tar"
archive result-purpur "$workdir/purpur.tar"
archive result-velocity "$workdir/velocity.tar"

created_cluster=1
echo "creating kind cluster $CLUSTER"
kind create cluster --name "$CLUSTER" --config docs/tutorial/kind-config.yaml --wait 120s
kind load image-archive "$workdir/operator.tar" --name "$CLUSTER"
kind load image-archive "$workdir/purpur.tar" --name "$CLUSTER"
kind load image-archive "$workdir/velocity.tar" --name "$CLUSTER"

node="$(kind get nodes --name "$CLUSTER")"
echo "putting the stand-in plugin into ${node}:${LOBBY_PLUGIN_DIR}"
"$RUNTIME" exec "$node" mkdir -p "$LOBBY_PLUGIN_DIR" "$DUELS_PLUGIN_DIR"
"$RUNTIME" cp "$standin" "${node}:${LOBBY_PLUGIN_DIR}/match-standin.jar"
"$RUNTIME" exec "$node" ls -l "$LOBBY_PLUGIN_DIR"
echo "putting the stand-in plugin and LuckPerms into ${node}:${DUELS_PLUGIN_DIR}"
"$RUNTIME" cp "$standin" "${node}:${DUELS_PLUGIN_DIR}/match-standin.jar"
"$RUNTIME" cp "$luckperms" "${node}:${DUELS_PLUGIN_DIR}/LuckPerms-Bukkit.jar"
# The pods have no way out, and LuckPerms downloads these at its first start
# unless plugins/LuckPerms/libs/ holds them. The entrypoint copies the whole
# plugins claim, so they arrive there.
"$RUNTIME" exec "$node" mkdir -p "${DUELS_PLUGIN_DIR}/LuckPerms/libs"
"$RUNTIME" cp "${luckperms_libs}/." "${node}:${DUELS_PLUGIN_DIR}/LuckPerms/libs"
"$RUNTIME" exec "$node" ls -lR "$DUELS_PLUGIN_DIR"

# image.digest is cleared because the chart prefers a non-empty digest over the tag.
helm install spawnery charts/spawnery \
	--namespace "$OPERATOR_NAMESPACE" \
	--create-namespace \
	--set image.repository="$operator_repo" \
	--set image.tag="$operator_tag" \
	--set image.digest="" \
	--set image.pullPolicy=Never \
	--set operator.allowPluginVolumes=true

installed_image="$(kubectl -n "$OPERATOR_NAMESPACE" get deployment spawnery-operator \
	-o jsonpath='{.spec.template.spec.containers[0].image}')"
if [ "$installed_image" != "${operator_repo}:${operator_tag}" ]; then
	echo "the installed Deployment names ${installed_image}, not the image this run" >&2
	echo "just built and loaded (${operator_repo}:${operator_tag}). Check what in" >&2
	echo "charts/spawnery outranks image.tag now." >&2
	exit 1
fi

kubectl create namespace minecraft
# forwarding-secret-reader.yaml hard-codes spawnery-system as its subject's namespace.
sed "s/namespace: spawnery-system/namespace: ${OPERATOR_NAMESPACE}/" config/rbac/forwarding-secret-reader.yaml |
	kubectl apply -n minecraft -f -
got="$(kubectl -n minecraft get rolebinding spawnery-forwarding-secret-reader -o jsonpath='{.subjects[0].namespace}')"
if [ "$got" != "$OPERATOR_NAMESPACE" ]; then
	echo "spawnery-forwarding-secret-reader names a ServiceAccount in namespace '$got', want '$OPERATOR_NAMESPACE':" >&2
	echo "the sed above did not match config/rbac/forwarding-secret-reader.yaml." >&2
	exit 1
fi

kubectl -n "$OPERATOR_NAMESPACE" rollout status deployment/spawnery-operator --timeout="${DEADLINE}s"

SPAWNERY_E2E_MATCHES_LUCKPERMS=1 go test -tags e2e -count=1 -v -timeout 60m \
	-run '^TestMatchesSwitchWithLuckPerms$' ./test/e2e/...
