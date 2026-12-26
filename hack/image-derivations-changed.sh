#!/usr/bin/env bash
# Decides whether the game image derivations need building, and the generic
# images tested, for a given range of commits.
#
# Building them on every push costs minutes for derivations that change a few
# times a year; ci.yml otherwise builds only the operator image.
#
# Usage:
#   hack/image-derivations-changed.sh <base-sha> <head-sha>
#
# Prints `build=true` or `build=false`, and appends it to $GITHUB_OUTPUT when set.
#
# Exit status is 0 for both answers. Every uncertainty builds: skipping costs
# coverage, building only runner minutes.
set -euo pipefail

if [ "$#" -ne 2 ]; then
	echo "usage: hack/image-derivations-changed.sh <base-sha> <head-sha>" >&2
	exit 1
fi
base="$1"
head="$2"

# nix/ whole, so a new shared file there needs no entry. ci.yml is here so that
# editing this job's own definition exercises it once. The rest feeds the
# generic images and the tests that start them: the agent, the entrypoints,
# the binaries in the images, what they import and the pins. internal/podspec
# is left out although the depot client reaches it: a pod-builder change should not
# start the long image jobs.
paths=(
	'nix/'
	'flake.nix'
	'flake.lock'
	'.github/workflows/ci.yml'
	'.github/actions/'
	'hack/image-derivations-changed.sh'
	'agent/'
	'image/'
	'cmd/spawnery-software/'
	'cmd/spawnery-config/'
	'cmd/spawnery-slp/'
	'internal/software/'
	'internal/render/'
	'internal/sourcetree/'
	'internal/prune/'
	'internal/substitute/'
	'internal/slp/'
	'internal/mcproto/'
	'internal/depot/'
	'hack/generic-image-test.sh'
	'hack/generic-agent-test.sh'
	'hack/software-tree.sh'
	'hack/agent-test.sh'
	'hack/image-test.sh'
)

answer() {
	echo "build=$1"
	if [ -n "${GITHUB_OUTPUT:-}" ]; then
		echo "build=$1" >>"${GITHUB_OUTPUT}"
	fi
	exit 0
}

# All zeros is GitHub's `before` on a branch's first push.
if [ -z "${base}" ] || [ "${base}" = "0000000000000000000000000000000000000000" ]; then
	echo "::notice::no usable base commit (${base:-empty}), so building rather than guessing"
	answer true
fi

if ! git cat-file -e "${base}^{commit}" 2>/dev/null; then
	echo "::notice::base ${base} is not in this clone, so building rather than guessing"
	answer true
fi

changed=""
if ! changed="$(git diff --name-only "${base}" "${head}" -- "${paths[@]}")"; then
	echo "::notice::could not diff ${base}..${head}, so building rather than guessing"
	answer true
fi

if [ -n "${changed}" ]; then
	echo "::notice::building and testing the game images; these moved:"
	echo "${changed}"
	answer true
fi

echo "::notice::nothing that feeds the game images moved between ${base} and ${head}; not rebuilding them. nightly.yml still builds them every night, which is what covers a hash breaking because bytes at a URL changed rather than because this repository did."
answer false
