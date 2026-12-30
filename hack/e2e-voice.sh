#!/usr/bin/env bash
# The voice run: a real Velocity proxy with a player on it is retired, and its
# voice port has to keep answering through a real kube-proxy, first beside its
# replacement and then alone on its node. Not part of `make e2e`: it needs
# three kind nodes and real game images.
#
# Under rootless podman:
#
#   systemd-run --scope --user --property=Delegate=yes -- \
#     nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman make e2e-voice
#
# OPERATOR_IMAGE=<archive> OPERATOR_CHART=<dir> run another operator, such as
# the one from before a fix, to see the test fail.
#
# Not covered: two players who hear each other, which takes Simple Voice Chat
# clients.
set -euo pipefail

CLUSTER="${CLUSTER:-spawnery-e2e-voice}"
E2E_KEEP="${E2E_KEEP:-0}"
DEADLINE="${DEADLINE:-300}"
OPERATOR_IMAGE="${OPERATOR_IMAGE:-}"
OPERATOR_CHART="${OPERATOR_CHART:-charts/spawnery}"

# test/e2e's helpers look the operator up in this namespace.
OPERATOR_NAMESPACE=platform-system

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

# test/e2e/voice-kind.yaml binds fixed host ports, so a second cluster would fail late.
if ss -H -ltn "sport = :30001" | grep -q . || ss -H -lun "sport = :30565" | grep -q .; then
	echo "port 30001/tcp or 30565/udp is already bound -- another e2e cluster is probably still up." >&2
	echo "kind clusters: $(kind get clusters 2>/dev/null | tr '\n' ' ')" >&2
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
	kubectl get networks,servergroups,proxygroups,servers,pods,services -A -o wide 2>&1 || true
	kubectl -n minecraft get endpointslices -o yaml 2>&1 || true
	echo "================ the gateway's and the lobby's own logs ================"
	kubectl -n minecraft logs -l spawnery.cloud/group=gateway --prefix --tail=200 2>&1 || true
	kubectl -n minecraft logs -l spawnery.cloud/group=lobby --prefix --tail=100 2>&1 || true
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

manifest=test/e2e/manifests/voice.yaml
for name in velocity purpur; do
	image="$(nix eval --raw ".#${name}-image.imageName"):$(nix eval --raw ".#${name}-image.imageTag")"
	if ! grep -q "image: ${image}$" "$manifest"; then
		echo "$manifest does not name ${image}, which is the image this run builds and" >&2
		echo "loads. imageVersion in flake.nix has probably moved; the manifest's tag has" >&2
		echo "to move with it." >&2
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
if [ -z "$OPERATOR_IMAGE" ]; then
	nix build -L .#operator-image --out-link result-operator
	OPERATOR_IMAGE=result-operator
fi
nix build -L .#velocity-image --out-link result-velocity
nix build -L .#purpur-image --out-link result-purpur
archive "$OPERATOR_IMAGE" "$workdir/operator.tar"
archive result-velocity "$workdir/velocity.tar"
archive result-purpur "$workdir/purpur.tar"

operator_ref="$(tar -xOf "$workdir/operator.tar" manifest.json | sed -n 's/.*"RepoTags":\["\([^"]*\)"\].*/\1/p')"
if [ -z "$operator_ref" ]; then
	echo "$OPERATOR_IMAGE names no image tag in its manifest.json" >&2
	exit 1
fi

created_cluster=1
kind create cluster --name "$CLUSTER" --config test/e2e/voice-kind.yaml --wait 120s
for image in operator velocity purpur; do
	kind load image-archive "$workdir/${image}.tar" --name "$CLUSTER"
	rm "$workdir/${image}.tar"
done

# image.digest is cleared because the chart prefers a non-empty digest over the tag.
helm install spawnery "$OPERATOR_CHART" \
	--namespace "$OPERATOR_NAMESPACE" \
	--create-namespace \
	--set image.repository="${operator_ref%:*}" \
	--set image.tag="${operator_ref##*:}" \
	--set image.digest="" \
	--set image.pullPolicy=Never

# forwarding-secret-reader.yaml hard-codes spawnery-system as its subject's namespace.
kubectl create namespace minecraft
sed "s/namespace: spawnery-system/namespace: ${OPERATOR_NAMESPACE}/" config/rbac/forwarding-secret-reader.yaml |
	kubectl apply -n minecraft -f -
got="$(kubectl -n minecraft get rolebinding spawnery-forwarding-secret-reader -o jsonpath='{.subjects[0].namespace}')"
if [ "$got" != "$OPERATOR_NAMESPACE" ]; then
	echo "spawnery-forwarding-secret-reader names a ServiceAccount in '$got', want '$OPERATOR_NAMESPACE':" >&2
	echo "the namespace line in config/rbac/forwarding-secret-reader.yaml has moved." >&2
	exit 1
fi

kubectl -n "$OPERATOR_NAMESPACE" rollout status deployment/spawnery-operator --timeout="${DEADLINE}s"

SPAWNERY_E2E_VOICE=1 go test -tags e2e -count=1 -v -timeout 30m -run TestVoiceOnARetiredProxy ./test/e2e/...
