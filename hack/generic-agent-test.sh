#!/usr/bin/env bash
# hack/agent-test.sh against the generic images: the server build GENERIC_PAIR
# names and the pinned Velocity build are prepared as the depot holds them and
# mounted at /opt/server.
#
# Usage: IMAGE=<generic server image> VELOCITY_IMAGE=<generic proxy image> \
#   GENERIC_PAIR="purpur 1.21.11 2568" STUBOP=... VOICEPROBE=... LPSTANDIN=... \
#   hack/generic-agent-test.sh
# With SOFTWARE_LIST=<file> the server build is taken from that list
# (hack/software-tree.sh); the Velocity build stays the pinned one.
set -euo pipefail

CONTAINER="${CONTAINER:-docker}"
IMAGE="${IMAGE:?IMAGE must be set to the generic server image}"
VELOCITY_IMAGE="${VELOCITY_IMAGE:?VELOCITY_IMAGE must be set to the generic proxy image}"
GENERIC_PAIR="${GENERIC_PAIR:-purpur 26.3 2661}"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
read -r type version build <<<"$GENERIC_PAIR"
if [ -z "$build" ]; then
	echo "GENERIC_PAIR is '$GENERIC_PAIR', want '<type> <version> <build>'" >&2
	exit 1
fi
# agent-test.sh knows Canvas only by the cloud.spawnery.canvas-build label,
# which only make canvas-agent-test's image carries; on the generic image it
# would skip its Canvas gates and pass.
if [ "$type" = canvas ]; then
	echo "Canvas runs through make canvas-agent-test, not the generic image" >&2
	exit 1
fi
read -r velocity_version velocity_build < <(jq -r \
	'.[] | select(.type == "velocity") | "\(.version) \(.build)"' "$root/internal/software/tested.json")

WORK="$(mktemp -d)"
software_tree() {
	CONTAINER="$CONTAINER" IMAGE="$IMAGE" "$root/hack/software-tree.sh" "$@"
}
cleanup() {
	software_tree remove "$WORK/server"
	software_tree remove "$WORK/velocity"
	rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

echo "preparing $type $version build $build..."
software_tree prepare "$type" "$version" "$build" "$WORK/server"
echo "preparing velocity $velocity_version build $velocity_build..."
SOFTWARE_LIST='' software_tree prepare velocity "$velocity_version" "$velocity_build" "$WORK/velocity"

CONTAINER="$CONTAINER" IMAGE="$IMAGE" VELOCITY_IMAGE="$VELOCITY_IMAGE" \
	SOFTWARE_DIR="$WORK/server/tree" VELOCITY_SOFTWARE_DIR="$WORK/velocity/tree" \
	"$root/hack/agent-test.sh"
echo "generic-agent-test ($type $version build $build): ok"
