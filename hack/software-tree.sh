#!/usr/bin/env bash
# A server tree as the prepare Job leaves it on the depot, for the tests that
# mount one at /opt/server: spawnery-software prepare, run inside the generic
# server image, for a build pinned in internal/software/tested.json.
#
# Usage: IMAGE=<server image> hack/software-tree.sh prepare <type> <version> <build> <dir>
#        IMAGE=<server image> hack/software-tree.sh remove <dir>
# prepare writes the tree to <dir>/tree.
set -euo pipefail

CONTAINER="${CONTAINER:-docker}"
IMAGE="${IMAGE:?IMAGE must be set to the generic server image}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

upstream_url() {
	local type="$1" version="$2" build="$3" sha="$4"
	case "$type" in
	paper) echo "https://fill-data.papermc.io/v1/objects/$sha/paper-$version-$build.jar" ;;
	velocity) echo "https://fill-data.papermc.io/v1/objects/$sha/velocity-$version-$build.jar" ;;
	purpur) echo "https://api.purpurmc.org/v2/purpur/$version/$build/download" ;;
	canvas) echo "https://jenkins.canvasmc.io/job/Canvas/$build/artifact/canvas-server/build/libs/canvas-build.$build.jar" ;;
	*)
		echo "no download URL known for $type" >&2
		return 1
		;;
	esac
}

prepare() {
	local type="$1" version="$2" build="$3" dir="$4" sha url
	sha="$(jq -r --arg t "$type" --arg v "$version" --arg b "$build" \
		'.[] | select(.type == $t and .version == $v and .build == $b) | .sha256' \
		"$root/internal/software/tested.json")"
	if [ -z "$sha" ]; then
		echo "$type $version build $build is not pinned in internal/software/tested.json" >&2
		exit 1
	fi
	url="$(upstream_url "$type" "$version" "$build" "$sha")"
	mkdir -p "$dir"
	# The container writes the tree as uid 10001.
	chmod 777 "$dir"
	"$CONTAINER" run --rm \
		--cap-drop ALL \
		--security-opt no-new-privileges \
		-v "$dir:/out" \
		--entrypoint /usr/local/bin/spawnery-software \
		"$IMAGE" prepare --type "$type" --version "$version" --build "$build" \
		--url "$url" --pin "$sha" --out /out/tree
}

# The tree belongs to uid 10001, which the host user may not delete from;
# root in the container may.
remove() {
	local dir="$1"
	[ -d "$dir" ] || return 0
	"$CONTAINER" run --rm --user 0 --entrypoint find -v "$dir:/out" "$IMAGE" \
		/out -mindepth 1 -delete >/dev/null 2>&1 || true
	rm -rf "$dir"
}

case "${1:-}" in
prepare)
	[ "$#" -eq 5 ] || {
		echo "usage: hack/software-tree.sh prepare <type> <version> <build> <dir>" >&2
		exit 1
	}
	prepare "$2" "$3" "$4" "$5"
	;;
remove)
	[ "$#" -eq 2 ] || {
		echo "usage: hack/software-tree.sh remove <dir>" >&2
		exit 1
	}
	remove "$2"
	;;
*)
	echo "usage: hack/software-tree.sh prepare|remove ..." >&2
	exit 1
	;;
esac
