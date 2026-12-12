#!/usr/bin/env bash
# A server tree as the prepare Job leaves it on the depot, for the tests that
# mount one at /opt/server: spawnery-software prepare, run inside the generic
# server image, for a build pinned in internal/software/tested.json.
# SOFTWARE_LIST names another list in that shape; an entry with a url is
# prepared as the operator does, checked against the digests the upstream
# publishes rather than a pin (hack/software-latest prints such a list).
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
	local type="$1" version="$2" build="$3" dir="$4" entry sha url md5
	local list="${SOFTWARE_LIST:-$root/internal/software/tested.json}"
	entry="$(jq -c --arg t "$type" --arg v "$version" --arg b "$build" \
		'first(.[] | select(.type == $t and .version == $v and .build == $b)) // empty' "$list")"
	if [ -z "$entry" ]; then
		echo "$type $version build $build is not listed in $list" >&2
		exit 1
	fi
	sha="$(jq -r '.sha256 // ""' <<<"$entry")"
	url="$(jq -r '.url // ""' <<<"$entry")"
	md5="$(jq -r '.md5 // ""' <<<"$entry")"
	local digests=()
	if [ -n "$url" ]; then
		[ -z "$sha" ] || digests+=(--sha256 "$sha")
		[ -z "$md5" ] || digests+=(--md5 "$md5")
	else
		url="$(upstream_url "$type" "$version" "$build" "$sha")"
		digests=(--pin "$sha")
	fi
	mkdir -p "$dir"
	# The container writes the tree as uid 10001.
	chmod 777 "$dir"
	"$CONTAINER" run --rm \
		--cap-drop ALL \
		--security-opt no-new-privileges \
		-v "$dir:/out" \
		--entrypoint /usr/local/bin/spawnery-software \
		"$IMAGE" prepare --type "$type" --version "$version" --build "$build" \
		--url "$url" "${digests[@]}" --out /out/tree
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
