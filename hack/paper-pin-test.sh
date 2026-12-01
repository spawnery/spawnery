#!/usr/bin/env bash
# Drives hack/paper-pin.sh against canned API answers and a small jar, served
# by hack/testdata/fake-curl/curl, so no run reaches PaperMC.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
pin="$root/hack/paper-pin.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$root"

api=https://fill.papermc.io/v3/projects/paper
paper_mojang="$(sed -n 's|^    url = "\(https://piston-data.mojang.com/[^"]*\)";$|\1|p' nix/paper.nix)"
[ -n "$paper_mojang" ] || { echo "cannot read the Mojang URL out of nix/paper.nix"; exit 1; }
some_sha="$(printf x | sha256sum | cut -d' ' -f1)"

serve() {
	mkdir -p "$tmp/$1"
	cat >"$tmp/$1/$(printf '%s' "$2" | sed 's|[^A-Za-z0-9._-]|_|g')"
}
mkjar() {
	mkdir -p "$tmp/$1-src/META-INF"
	printf '%s\t%s\tmojang_26.3.jar\n' "$some_sha" "$2" >"$tmp/$1-src/META-INF/download-context"
	(cd "$tmp/$1-src" && jar cf "$tmp/$1.jar" META-INF)
	sha256sum "$tmp/$1.jar" | cut -d' ' -f1
}
listing() { printf '[{"id":245,"channel":"STABLE"},{"id":%s,"channel":"STABLE"}]' "$2" | serve "$1" "$api/versions/26.3/builds"; }
meta() {
	jq -n --arg url "$3" --arg sha "$4" '{downloads: {"server:default": {url: $url, checksums: {sha256: $sha}}}}' |
		serve "$1" "$api/versions/26.3/builds/$2"
}

good_sha="$(mkjar good "$paper_mojang")"
good_url="https://fill-data.papermc.io/v1/objects/$good_sha/paper-26.3-246.jar"
listing good 246
meta good 246 "$good_url" "$good_sha"
serve good "$good_url" <"$tmp/good.jar"

listing build '"246; touch pwned"'

listing url 246
meta url 246 "$good_url\";|e" "$good_sha"

listing sha 246
meta sha 246 "$good_url" "$good_sha|e"

evil_sha="$(mkjar evil "https://piston-data.mojang.com/v1/objects/0000000000000000000000000000000000000000/server.jar|e")"
evil_url="https://fill-data.papermc.io/v1/objects/$evil_sha/paper-26.3-246.jar"
listing mojang 246
meta mojang 246 "$evil_url" "$evil_sha"
serve mojang "$evil_url" <"$tmp/evil.jar"

nix_file="$tmp/paper.nix"
cp nix/paper.nix "$nix_file"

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

expect "the newest STABLE build of 26.3 is 246" 2 "does not name Paper 26.3 build 246" -- \
	CHECK=1 FAKE_WEB="$tmp/good" NIX_FILE="$nix_file" "$pin"
expect "a build id that is not a number" 1 "refusing build number" -- \
	FAKE_WEB="$tmp/build" NIX_FILE="$nix_file" "$pin"
expect "a download URL that is not a fill-data object" 1 "refusing download URL" -- \
	FAKE_WEB="$tmp/url" NIX_FILE="$nix_file" "$pin"
expect "a checksum that is not SHA-256 hex" 1 "refusing jar checksum" -- \
	FAKE_WEB="$tmp/sha" NIX_FILE="$nix_file" "$pin"
expect "a download-context naming no Mojang object" 1 "refusing Mojang jar URL" -- \
	FAKE_WEB="$tmp/mojang" NIX_FILE="$nix_file" "$pin"
expect "a Minecraft version that is not one" 1 "refusing Minecraft version" -- \
	FAKE_WEB="$tmp/good" NIX_FILE="$nix_file" "$pin" '26.3|e'

if cmp -s nix/paper.nix "$nix_file"; then
	echo "ok   the refusals left the file alone"
else
	echo "FAIL the refusals left the file alone"
	diff -u nix/paper.nix "$nix_file" | sed 's/^/    /' || true
	failures=$((failures + 1))
fi

if [ "$failures" -ne 0 ]; then
	echo "$failures failed"
	exit 1
fi
