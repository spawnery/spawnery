#!/usr/bin/env bash
# Brings up a network to try matches by hand with real clients: a lobby, a
# Purpur group hosting skyduel and a Canvas group hosting tower, each server
# carrying hack/match-playground, whose /mp command starts, joins and ends
# matches. The cluster is left standing; delete it with
# `kind delete cluster --name spawnery-playground`.
#
# The proxy is in offline mode. PLAYGROUND_LISTEN names the host addresses its
# port is bound to, space separated, and defaults to loopback only.
#
# Under rootless podman:
#
#   systemd-run --scope --user --property=Delegate=yes -- \
#     nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman hack/matches-playground.sh
set -euo pipefail

CLUSTER="${CLUSTER:-spawnery-playground}"
PLAYGROUND_LISTEN="${PLAYGROUND_LISTEN:-127.0.0.1}"
PLAYGROUND_PORT="${PLAYGROUND_PORT:-25565}"
RUNTIME="${KIND_EXPERIMENTAL_PROVIDER:-docker}"
OPERATOR_NAMESPACE=platform-system
PLUGIN_DIR=/var/lib/spawnery-playground/plugins

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

workdir="$(mktemp -d)"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/spawnery-playground}"

echo "building the operator, Purpur, Canvas and Velocity images and the playground plugin"
images=(operator-image purpur-image canvas-image velocity-image)
for image in "${images[@]}"; do
	nix build -L ".#${image}" --out-link "$workdir/${image}"
done
plugin="$(nix build -L .#match-playground --no-link --print-out-paths)/match-playground.jar"

manifest=hack/match-playground/network.yaml
for image in purpur-image canvas-image velocity-image; do
	name="$(nix eval --raw ".#${image}.imageName"):$(nix eval --raw ".#${image}.imageTag")"
	if ! grep -q "image: ${name}$" "$manifest"; then
		echo "$manifest does not name ${name}, which this run builds and loads." >&2
		exit 1
	fi
done

{
	echo "kind: Cluster"
	echo "apiVersion: kind.x-k8s.io/v1alpha4"
	echo "nodes:"
	echo "  - role: control-plane"
	echo "    extraPortMappings:"
	for address in $PLAYGROUND_LISTEN; do
		echo "      - containerPort: 30001"
		echo "        hostPort: ${PLAYGROUND_PORT}"
		echo "        listenAddress: \"${address}\""
		echo "        protocol: TCP"
	done
} >"$workdir/kind-config.yaml"

echo "creating kind cluster $CLUSTER"
kind create cluster --name "$CLUSTER" --config "$workdir/kind-config.yaml" --wait 120s
for image in "${images[@]}"; do
	# dockerTools emits a gzipped archive; `kind load image-archive` wants a plain tar.
	gunzip -c "$workdir/${image}" >"$workdir/${image}.tar"
	kind load image-archive "$workdir/${image}.tar" --name "$CLUSTER"
	rm "$workdir/${image}.tar"
done

node="$(kind get nodes --name "$CLUSTER")"
echo "putting the playground plugin into ${node}:${PLUGIN_DIR}"
"$RUNTIME" exec "$node" mkdir -p "$PLUGIN_DIR"
"$RUNTIME" cp "$plugin" "${node}:${PLUGIN_DIR}/match-playground.jar"

# image.digest is cleared because the chart prefers a non-empty digest over the tag.
helm install spawnery charts/spawnery \
	--namespace "$OPERATOR_NAMESPACE" \
	--create-namespace \
	--set image.repository="$(nix eval --raw '.#operator-image.imageName')" \
	--set image.tag="$(nix eval --raw '.#operator-image.imageTag')" \
	--set image.digest="" \
	--set image.pullPolicy=Never \
	--set operator.allowPluginVolumes=true

kubectl create namespace minecraft
# forwarding-secret-reader.yaml hard-codes spawnery-system as its subject's namespace.
sed "s/namespace: spawnery-system/namespace: ${OPERATOR_NAMESPACE}/" config/rbac/forwarding-secret-reader.yaml |
	kubectl apply -n minecraft -f -
kubectl -n "$OPERATOR_NAMESPACE" rollout status deployment/spawnery-operator --timeout=300s
kubectl apply -f "$manifest"

echo "waiting for the groups"
until [ "$(kubectl -n minecraft get servers -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}' | grep -c '^Ready$')" = 3 ] &&
	kubectl -n minecraft get pods -l spawnery.cloud/group=gateway -o jsonpath='{.items[*].status.containerStatuses[*].ready}' | grep -q true; do
	echo "$(date +%T) $(kubectl -n minecraft get servers --no-headers 2>/dev/null | tr -s ' ' | tr '\n' ';')"
	sleep 10
done
rm -rf "$workdir"

echo "ready: connect a 26.3 client to port ${PLAYGROUND_PORT} on ${PLAYGROUND_LISTEN}; /mp lists the commands."
echo "KUBECONFIG=$KUBECONFIG"
