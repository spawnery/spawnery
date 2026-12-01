#!/usr/bin/env bash
# Drives hack/purpur-pin.sh against canned API answers and a small jar, served
# by hack/testdata/fake-curl/curl, so no run reaches PurpurMC.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
pin="$root/hack/purpur-pin.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$root"

api=https://api.purpurmc.org/v2/purpur
paper_mojang="$(sed -n 's|^    url = "\(https://piston-data.mojang.com/[^"]*\)";$|\1|p' nix/paper.nix)"
[ -n "$paper_mojang" ] || { echo "cannot read the Mojang URL out of nix/paper.nix"; exit 1; }

serve() {
	mkdir -p "$tmp/$1"
	cat >"$tmp/$1/$(printf '%s' "$2" | sed 's|[^A-Za-z0-9._-]|_|g')"
}
latest() { jq -n --arg b "$2" '{builds: {latest: $b}}' | serve "$1" "$api/26.3"; }
meta() { jq -n --arg md5 "$3" '{result: "SUCCESS", md5: $md5}' | serve "$1" "$api/26.3/$2"; }

mkdir -p "$tmp/jar-src/META-INF"
printf '%s\t%s\tmojang_26.3.jar\n' "$(printf x | sha256sum | cut -d' ' -f1)" "$paper_mojang" \
	>"$tmp/jar-src/META-INF/download-context"
(cd "$tmp/jar-src" && jar cf "$tmp/purpur.jar" META-INF)
jar_md5="$(md5sum "$tmp/purpur.jar" | cut -d' ' -f1)"

latest good 2658
meta good 2658 "$jar_md5"
serve good "$api/26.3/2658/download" <"$tmp/purpur.jar"

latest build '2658"; touch pwned'

latest md5 2658
meta md5 2658 "$jar_md5|e"
serve md5 "$api/26.3/2658/download" <"$tmp/purpur.jar"

nix_file="$tmp/purpur.nix"
cp nix/purpur.nix "$nix_file"

failures=0
# expect NAME STATUS NEEDLE -- ENV... COMMAND...
expect() {
	local name="$1" want="$2" needle="$3"
	shift 4
	local out status
	out="$(env PATH="$root/hack/testdata/fake-curl:$PATH" "$@" 2>&1)" && status=0 || status=$?
	if [ "$status" -ne "$want" ]; then
		echo "FAIL $name: exit $status, want $want"
		printf '%s\n' "$out" | sed 's/^/    /'
		failures=$((failures + 1))
	elif [[ "$out" != *"$needle"* ]]; then
		echo "FAIL $name: output does not mention '$needle'"
		printf '%s\n' "$out" | sed 's/^/    /'
		failures=$((failures + 1))
	else
		echo "ok   $name"
	fi
}

expect "the latest build of 26.3 is 2658" 2 "does not name Purpur 26.3 build 2658" -- \
	CHECK=1 FAKE_WEB="$tmp/good" NIX_FILE="$nix_file" "$pin"
expect "a latest build that is not a number" 1 "refusing build number" -- \
	FAKE_WEB="$tmp/build" NIX_FILE="$nix_file" "$pin"
expect "an md5 that is not hex" 1 "refusing md5" -- \
	FAKE_WEB="$tmp/md5" NIX_FILE="$nix_file" "$pin"
expect "a Minecraft version that is not one" 1 "refusing Minecraft version" -- \
	FAKE_WEB="$tmp/good" NIX_FILE="$nix_file" "$pin" '26.3|e'

if cmp -s nix/purpur.nix "$nix_file"; then
	echo "ok   the refusals left the file alone"
else
	echo "FAIL the refusals left the file alone"
	diff -u nix/purpur.nix "$nix_file" | sed 's/^/    /' || true
	failures=$((failures + 1))
fi

if [ "$failures" -ne 0 ]; then
	echo "$failures failed"
	exit 1
fi
