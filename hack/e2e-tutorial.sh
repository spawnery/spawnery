#!/usr/bin/env bash
# The tutorial's own path and a real join: the chart as README.md installs it,
# the generic server and proxy images, and builds the cluster downloads into
# its depot, so this run needs internet access from inside the cluster.
# GAME=canvas runs the lobby on Canvas instead of Purpur.
#
# Not part of `make e2e`: the tutorial's tests take real servers through
# rolls, drains and changeovers. Their go test ran 1119 s for Purpur and for
# Canvas alike, measured on the development VM on 2026-12-20. Runs nightly
# instead (.github/workflows/nightly.yml).
set -euo pipefail

CLUSTER="${CLUSTER:-spawnery-e2e-tutorial}"
E2E_KEEP="${E2E_KEEP:-0}"
DEADLINE="${DEADLINE:-300}"
GAME="${GAME:-purpur}"
# E2E_RUN narrows -run, for proving one test bites.
E2E_RUN="${E2E_RUN:-TestTutorialPath|TestTutorialPlayableSlots|TestTutorialLoginGate|TestTutorialChangeoverStages|TestTutorialTransferOnDrain|TestTutorialJoinPermission|TestTutorialCloudCommands|TestTutorialPersistentWhenEmpty|TestTutorialFillRouting}"

# The chart's default, so this run installs exactly what README.md documents.
OPERATOR_NAMESPACE=spawnery-system

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

# The tutorial's kind config binds a fixed host port, so a second cluster would fail late.
tutorial_join_port=30001
if ss -H -ltn "sport = :${tutorial_join_port}" 2>/dev/null | grep -q .; then
	echo "port ${tutorial_join_port} is already bound -- a tutorial cluster is probably still up." >&2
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
	kubectl get networks,servergroups,proxygroups,servers,pods,pvc,jobs -A 2>&1 || true
	echo "================ depot logs ================"
	kubectl -n "$OPERATOR_NAMESPACE" logs -l app.kubernetes.io/name=spawnery,app.kubernetes.io/component=depot --prefix --tail=200 2>&1 || true
	echo "================ preparation logs ================"
	kubectl -n "$OPERATOR_NAMESPACE" logs -l app.kubernetes.io/name=spawnery,app.kubernetes.io/component=prepare --prefix --tail=100 2>&1 || true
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

image_ref() {
	echo "$(nix eval --raw ".#$1.imageName"):$(nix eval --raw ".#$1.imageTag")"
}

manifest=docs/tutorial/network.yaml
software_type='^    type: purpur$'
if [ "$(grep -c "$software_type" "$manifest")" != 1 ] ||
	[ "$(grep -B1 "$software_type" "$manifest" | head -1)" != "  software:" ]; then
	echo "$manifest does not carry exactly one software block of type purpur, the line" >&2
	echo "GAME=$GAME swaps. The run and test/e2e's withGameSoftware have to follow the manifest." >&2
	exit 1
fi
if [ "$GAME" != purpur ]; then
	tutorial_version="$(grep -A1 "$software_type" "$manifest" | sed -n 's/^    version: "\(.*\)"$/\1/p')"
	if ! grep -qF "\"type\": \"$GAME\", \"version\": \"$tutorial_version\"" internal/software/tested.json; then
		echo "internal/software/tested.json lists no $GAME $tutorial_version, the version the tutorial" >&2
		echo "runs; this run swaps only the type, so it would start an untested $GAME." >&2
		exit 1
	fi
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

for image in operator depot server proxy; do
	echo "building ${image}-image"
	nix build ".#${image}-image" --out-link "result-${image}"
	archive "result-${image}" "$workdir/${image}.tar"
done

# The chart is installed unmodified below, so its defaults have to name what this run loads.
for image in server proxy; do
	built="$(image_ref "${image}-image")"
	default="$(sed -n "s/^  ${image}: //p" charts/spawnery/values.yaml)"
	if [ "$built" != "$default" ]; then
		echo "charts/spawnery/values.yaml's images.${image} is ${default}, but this run builds" >&2
		echo "and loads ${built}; imageVersion in flake.nix and the chart have drifted apart." >&2
		exit 1
	fi
done

created_cluster=1
kind create cluster --name "$CLUSTER" --config docs/tutorial/kind-config.yaml --wait 120s
for image in operator depot server proxy; do
	kind load image-archive "$workdir/${image}.tar" --name "$CLUSTER"
	rm "$workdir/${image}.tar"
done

# README's Install command, unmodified: image.tag and the depot's tag already track operatorVersion.
helm install spawnery charts/spawnery --namespace "$OPERATOR_NAMESPACE" --create-namespace

for image in operator depot; do
	built="$(image_ref "${image}-image")"
	installed="$(kubectl -n "$OPERATOR_NAMESPACE" get deployment "spawnery-${image}" \
		-o jsonpath='{.spec.template.spec.containers[0].image}')"
	if [ "$installed" != "$built" ]; then
		echo "the chart installed ${installed} for the ${image}, not ${built}, which this run" >&2
		echo "built and loaded; the chart's default tag and flake.nix have drifted apart." >&2
		exit 1
	fi
done

kubectl -n "$OPERATOR_NAMESPACE" rollout status deployment/spawnery-operator --timeout="${DEADLINE}s"

# The reader's single-stream apply, which the Go test's per-document create does not exercise.
sed "s/${software_type}/    type: ${GAME}/" "$manifest" | kubectl apply -f -

SPAWNERY_E2E_TUTORIAL=1 SPAWNERY_E2E_GAME_SOFTWARE="$GAME" go test -tags e2e -count=1 -v -timeout 40m -run "$E2E_RUN" ./test/e2e/...
