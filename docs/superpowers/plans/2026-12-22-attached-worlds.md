# Attached Worlds Implementation Plan

**Goal:** A plugin on a match server attaches a saved world of an on-demand group by key, saves it on request and gives it back.

**Spec:** `docs/superpowers/specs/2026-12-22-attached-worlds-design.md`

## Global Constraints

- One writer per key; a member's publish never takes an attached world.
- No upload without a request.
- The pod hash goldens do not move.
- `agent/api` changes are additive.

## Tasks

- [x] **Node agent** (`internal/worldsync`): attach volumes in `attach.go`, their states in `node.go`, the `attach` attribute in `csi.go`.
- [x] **Operator** (`api/v1alpha1`, `internal/podspec`, `internal/controller`): the field, the volume, the conditions, the watch on the named group. Generated: `make manifests generate`.
- [x] **Agent** (`agent/api`, `agent/common`, `agent/paper`): `attachWorld`, `AttachedWorld`, `AttachedWorlds`.
- [x] **End to end and docs**: `test/e2e/attachworlds_test.go` under `hack/e2e-worldsync.sh`, the guides, the plugin API page.
- [x] **Version**: 0.46.0 is the first with it, the release commit moves the pins.
- [x] **Run `hack/e2e-worldsync.sh`** on a machine with nix and kind.
