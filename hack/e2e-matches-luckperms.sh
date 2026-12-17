#!/usr/bin/env bash
# The matches run of hack/e2e-matches.sh with the real LuckPerms
# (nix/luckperms.nix) beside the stand-in game plugin on the duels servers of
# test/e2e/manifests/matches-luckperms.yaml. A client is given a permission
# through LuckPerms' console command and switched between two matches of one
# server, first with no switchSkipPlugins and then with LuckPerms on the list
# (TestMatchesSwitchWithLuckPerms). Not part of `make e2e` or `make
# e2e-matches`.
#
# It binds the same host port as the other matches runs, so they run one
# after the other. Under rootless podman:
#
#   systemd-run --scope --user --property=Delegate=yes -- \
#     nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman make e2e-matches-luckperms
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

echo "fetching LuckPerms and its libraries"
luckperms="$(nix build -L .#luckperms-jar --no-link --print-out-paths)"
luckperms_libs="$(nix build -L .#luckperms-libs --no-link --print-out-paths)"

plugins="$(mktemp -d)"
trap 'rm -rf "$plugins"' EXIT
# The pods have no way out, and LuckPerms downloads these at its first start
# unless plugins/LuckPerms/libs/ holds them.
mkdir -p "$plugins/LuckPerms/libs"
cp "$luckperms" "$plugins/LuckPerms-Bukkit.jar"
cp "$luckperms_libs"/* "$plugins/LuckPerms/libs/"
chmod -R u+w "$plugins"
ls -lR "$plugins"

export CLUSTER="${CLUSTER:-spawnery-e2e-matches-luckperms}"
export MATCHES_MANIFEST=test/e2e/manifests/matches-luckperms.yaml
export MATCHES_TESTS='^TestMatchesSwitchWithLuckPerms$'
export MATCHES_EXTRA_PLUGINS="$plugins"
export SPAWNERY_E2E_MATCHES_LUCKPERMS=1

hack/e2e-matches.sh
