#!/usr/bin/env bash
# Drives hack/software-tree.sh prepare with a container CLI that only records
# its arguments: a pinned build is checked against its pin, an entry of a
# SOFTWARE_LIST that carries a url against the digests the upstream publishes.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/container" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$RECORD"
STUB
chmod +x "$tmp/container"

failures=0
ok() { echo "ok   $1"; }
fail() {
	echo "FAIL $1"
	shift
	[ "$#" -eq 0 ] || printf '%s\n' "$@" | sed 's/^/    /'
	failures=$((failures + 1))
}

run() {
	RECORD="$tmp/record" CONTAINER="$tmp/container" IMAGE=img "$root/hack/software-tree.sh" \
		prepare "$1" "$2" "$3" "$tmp/out" 2>"$tmp/err"
}

expect() {
	local name="$1" want="$2" got
	got="$(cat "$tmp/record")"
	if [[ "$got" == *"$want"* ]]; then
		ok "$name"
	else
		fail "$name" "want: $want" "got:  $got"
	fi
}

sha="$(jq -r '.[] | select(.type == "purpur" and .version == "26.3") | .sha256' "$root/internal/software/tested.json")"

run purpur 26.3 2661
expect "a pinned build goes to its upstream URL and its pin" \
	"--url https://api.purpurmc.org/v2/purpur/26.3/2661/download --pin $sha"

cat >"$tmp/list.json" <<'JSON'
[
  {"type": "purpur", "version": "26.3", "build": "9999", "url": "https://example.test/purpur.jar", "md5": "abc123"},
  {"type": "paper", "version": "26.3", "build": "9998", "url": "https://example.test/paper.jar", "sha256": "def456"},
  {"type": "canvas", "version": "26.3", "build": "9997", "url": "https://example.test/canvas.jar"}
]
JSON
export SOFTWARE_LIST="$tmp/list.json"

run purpur 26.3 9999
expect "a listed url is used with the published md5, no pin" \
	"--url https://example.test/purpur.jar --md5 abc123 --out"
run paper 26.3 9998
expect "a listed url is used with the published sha256" \
	"--url https://example.test/paper.jar --sha256 def456 --out"
run canvas 26.3 9997
expect "a listed url without a digest is used as it is" \
	"--url https://example.test/canvas.jar --out"

if run purpur 26.3 2661; then
	fail "a build the list does not name is refused"
elif grep -q 'is not listed in' "$tmp/err"; then
	ok "a build the list does not name is refused"
else
	fail "a build the list does not name is refused" "$(cat "$tmp/err")"
fi

[ "$failures" -eq 0 ] || exit 1
echo "all cases passed"
