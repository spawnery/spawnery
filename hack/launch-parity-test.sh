#!/usr/bin/env bash
# internal/software/prepare.WriteLaunch must write what nix/flat-launch.nix
# writes for the Purpur image, byte for byte: both are the entrypoint's input.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
scratch="${HOME}/.cache/scratch/generic-images/launch-parity"
rm -rf "$scratch"
mkdir -p "$scratch"
trap 'rm -rf "$scratch"' EXIT

echo "$(date +%T) building purpur-repo and purpur-jar"
repo="$(nix build --no-link --print-out-paths .#purpur-repo)"
jar="$(nix build --no-link --print-out-paths .#purpur-jar)"

echo "$(date +%T) building the launch files nix/flat-launch.nix writes for the Purpur image"
launch="$(nix build --no-link --print-out-paths --impure --expr "
  let
    flake = builtins.getFlake \"git+file://$root\";
    system = builtins.currentSystem;
    pkgs = flake.inputs.nixpkgs.legacyPackages.\${system};
  in
  import $root/nix/flat-launch.nix { inherit (pkgs) runCommand unzip; } {
    name = \"purpur-parity\";
    serverJar = flake.packages.\${system}.purpur-jar;
    repo = flake.packages.\${system}.purpur-repo;
    home = \"/opt/purpur\";
  }")"

echo "$(date +%T) running WriteLaunch over the same repo"
work="$scratch/work"
mkdir -p "$work"
ln -s "$repo/versions" "$work/versions"
ln -s "$repo/libraries" "$work/libraries"
go run ./hack/launch-parity "$jar" "$work" /opt/purpur/repo

status=0
for f in launch.classpath launch.main; do
	if diff -u "$launch/opt/purpur/$f" "$work/$f"; then
		echo "$(date +%T) $f: identical"
	else
		status=1
	fi
done
exit "$status"
