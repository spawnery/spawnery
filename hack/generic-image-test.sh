#!/usr/bin/env bash
# Smoke test for the generic server and proxy images: for every build pinned in
# internal/software/tested.json, spawnery-software prepare writes the tree with
# network access, then the image starts it from a read-only mount at
# /opt/server under internal/podspec's constraints and with no network, so a
# runtime download fails here. Each build gets the environment a pod of its
# software type gets from the operator, as internal/podspec/testdata/software-env.json
# records it; canvas and folia also get an overlay key only the canvas flavor
# accepts.
#
# Usage: IMAGE=<server or proxy image> hack/generic-image-test.sh server|proxy
# The proxy test prepares in PREPARE_IMAGE, the server image: that is where
# the Job runs. ONLY="purpur 26.3" (an ERE over "type version") narrows the run.
# SOFTWARE_LIST=<file> tests the builds of that list instead (hack/software-tree.sh).
set -euo pipefail

KIND="${1:?usage: hack/generic-image-test.sh server|proxy}"
CONTAINER="${CONTAINER:-docker}"
IMAGE="${IMAGE:?IMAGE must be set}"
PREPARE_IMAGE="${PREPARE_IMAGE:-$IMAGE}"
DEADLINE="${DEADLINE:-180}"
ONLY="${ONLY:-.}"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
case "$KIND" in
server) select='.type != "velocity"' ;;
proxy) select='.type == "velocity"' ;;
*)
	echo "unknown kind $KIND, want server or proxy" >&2
	exit 1
	;;
esac

NAME="spawnery-generic-image-test-$$"
VOLUME="$NAME"
CONFDIR="$(mktemp -d)"
OUT="$(mktemp -d)"

software_tree() {
	CONTAINER="$CONTAINER" IMAGE="$PREPARE_IMAGE" "$root/hack/software-tree.sh" "$@"
}

cleanup() {
	"$CONTAINER" rm -f "$NAME" >/dev/null 2>&1 || true
	"$CONTAINER" volume rm -f "$VOLUME" >/dev/null 2>&1 || true
	local dir
	for dir in "$OUT"/*; do
		software_tree remove "$dir"
	done
	rm -rf "$CONFDIR" "$OUT"
}
trap cleanup EXIT

if [ "$KIND" = proxy ]; then
	printf 'playerLimit: 100\nonlineMode: true\n' >"$CONFDIR/config.yaml"
else
	printf 'maxPlayers: 100\n' >"$CONFDIR/config.yaml"
fi
printf 'test-forwarding-secret\n' >"$CONFDIR/forwarding.secret"
chmod 755 "$CONFDIR"
chmod 644 "$CONFDIR/config.yaml" "$CONFDIR/forwarding.secret"

# Matches only an artifact fetch: Paper's other outbound calls (Yggdrasil key,
# update checker) fail harmlessly offline. Here-string rather than a pipe into
# grep -q, whose early exit SIGPIPEs the writer and pipefail turns into a miss.
check_no_download() {
	if grep -qiE 'piston-data|Downloading mojang_|Failed to download' <<<"$1"; then
		echo "the image tried to download an artifact at runtime:" >&2
		echo "$1" >&2
		exit 1
	fi
}

tested="${SOFTWARE_LIST:-$root/internal/software/tested.json}"
software_env="$root/internal/podspec/testdata/software-env.json"
count=0
while IFS=$'\t' read -r type version build; do
	if ! grep -qE "$ONLY" <<<"$type $version"; then
		continue
	fi
	count=$((count + 1))
	echo "=== $type $version build $build"

	tree="$type-$version"
	software_tree prepare "$type" "$version" "$build" "$OUT/$tree"
	echo "prepared $tree"

	if ! jq -e --arg t "$type" 'has($t)' "$software_env" >/dev/null; then
		echo "$software_env has no entry for $type; rerun go test ./internal/podspec -run TestTheSoftwareEnvGoldenMatchesThePods -update-software-env" >&2
		exit 1
	fi
	env_args=()
	while IFS= read -r assignment; do
		env_args+=(-e "$assignment")
		echo "the operator sets $assignment"
	done < <(jq -r --arg t "$type" '.[$t][] | "\(.name)=\(.value)"' "$software_env")

	rm -rf "$CONFDIR/overlay"
	overlay_threads=
	case "$type" in
	canvas | folia)
		overlay_threads=3
		mkdir "$CONFDIR/overlay"
		printf 'threaded-regions:\n  threads: %s\n' "$overlay_threads" >"$CONFDIR/overlay/paper-global.yml"
		chmod 755 "$CONFDIR/overlay"
		chmod 644 "$CONFDIR/overlay/paper-global.yml"
		echo "overlay: threaded-regions.threads=$overlay_threads in paper-global.yml"
		;;
	esac

	"$CONTAINER" volume create "$VOLUME" >/dev/null
	# No --user: the image's User decides, as in hack/image-test.sh.
	"$CONTAINER" run -d --name "$NAME" \
		--network none \
		--read-only --tmpfs /tmp:rw,exec,size=256m \
		--cap-drop ALL \
		--security-opt no-new-privileges \
		--memory 2g \
		-v "$VOLUME:/data" \
		-v "$CONFDIR:/etc/spawnery:ro" \
		-v "$OUT/$tree/tree:/opt/server:ro" \
		${env_args[@]+"${env_args[@]}"} \
		"$IMAGE" >/dev/null

	if ! identity="$("$CONTAINER" exec "$NAME" id -u 2>/dev/null)"; then
		echo "the container exited at once:" >&2
		"$CONTAINER" logs "$NAME" >&2
		exit 1
	fi
	if [ "$identity" != "10001" ]; then
		echo "container runs as uid $identity, want 10001 from the image's own config.User" >&2
		exit 1
	fi

	if [ "$KIND" = proxy ]; then
		if ! "$CONTAINER" exec "$NAME" bash -c 'test -e "$LD_LIBRARY_PATH/libssl.so.3" && test -e "$LD_LIBRARY_PATH/libcrypto.so.3"'; then
			echo "OpenSSL 3 is not on LD_LIBRARY_PATH; Geyser's nethernet transport cannot start without it" >&2
			exit 1
		fi
		echo "OpenSSL 3 is on LD_LIBRARY_PATH"
	fi

	echo "waiting up to ${DEADLINE}s for $type $version to answer..."
	start=$SECONDS
	until
		if [ "$KIND" = proxy ]; then
			"$CONTAINER" exec "$NAME" bash -c 'exec 3<>/dev/tcp/127.0.0.1/25565' 2>/dev/null
		else
			"$CONTAINER" exec "$NAME" /usr/local/bin/spawnery-slp --host 127.0.0.1 --port 25565 >/dev/null 2>&1
		fi
	do
		if [ -z "$("$CONTAINER" ps -q --filter "name=^${NAME}$")" ]; then
			echo "the container exited before answering:" >&2
			"$CONTAINER" logs "$NAME" >&2
			exit 1
		fi
		if [ $((SECONDS - start)) -gt "$DEADLINE" ]; then
			echo "no answer within ${DEADLINE}s:" >&2
			"$CONTAINER" logs "$NAME" >&2
			exit 1
		fi
		sleep 2
	done
	echo "$type $version answered after $((SECONDS - start))s"

	container_logs="$("$CONTAINER" logs "$NAME" 2>&1)"
	check_no_download "$container_logs"
	echo "no download attempted"

	if [ -n "$overlay_threads" ]; then
		global="$("$CONTAINER" exec "$NAME" cat /data/config/paper-global.yml)"
		if ! grep -qx "  threads: $overlay_threads" <<<"$global"; then
			echo "config/paper-global.yml lacks threaded-regions.threads=$overlay_threads from the overlay:" >&2
			echo "$global" >&2
			exit 1
		fi
		echo "the overlay's threaded-regions.threads=$overlay_threads is in config/paper-global.yml"
	fi

	if ! "$CONTAINER" exec "$NAME" test -f /data/plugins/spawnery-agent.jar; then
		echo "the entrypoint did not copy the agent jar named by SPAWNERY_AGENT_JAR into plugins/:" >&2
		echo "$container_logs" >&2
		exit 1
	fi
	echo "the agent jar from SPAWNERY_AGENT_JAR is in plugins/"

	if [ "$KIND" = proxy ]; then
		if ! grep -q 'spawnery agent dormant.*SPAWNERY_OPERATOR_ENDPOINT' <<<"$container_logs"; then
			echo "the agent plugin did not load, or did not report why it stayed dormant:" >&2
			grep -iE 'spawnery|plugin' <<<"$container_logs" >&2 || true
			exit 1
		fi
		echo "the agent plugin loaded and stayed dormant without an operator"
	else
		if ! grep -q 'spawnery agent dormant' <<<"$container_logs"; then
			echo "the agent plugin did not load, or did not report why it stayed dormant:" >&2
			grep -iE 'spawnery|plugin' <<<"$container_logs" >&2 || true
			exit 1
		fi
		echo "the agent plugin loaded and stayed dormant without an operator"
	fi

	"$CONTAINER" stop -t 60 "$NAME" >/dev/null
	container_logs="$("$CONTAINER" logs "$NAME" 2>&1)"
	check_no_download "$container_logs"
	if ! grep -qE 'All RegionFile I/O tasks to complete|All dimensions are saved|Shutting down the proxy' <<<"$container_logs"; then
		echo "SIGTERM did not produce a clean shutdown:" >&2
		tail -30 <<<"$container_logs" >&2
		exit 1
	fi
	echo "clean shutdown on SIGTERM"

	"$CONTAINER" rm -f "$NAME" >/dev/null
	"$CONTAINER" volume rm -f "$VOLUME" >/dev/null
done < <(jq -r ".[] | select($select) | [.type, .version, .build] | @tsv" "$tested")

if [ "$count" -eq 0 ]; then
	echo "no build in $tested matches ONLY=$ONLY" >&2
	exit 1
fi
echo "generic-image-test ($KIND): ok"
