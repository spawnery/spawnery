# Switch Hold Implementation Plan

**Goal:** A plugin on a match server holds a player's switch between two matches for a moment.

**Spec:** `docs/superpowers/specs/2026-12-22-switch-hold-design.md`

## Tasks

- [x] **API** (`agent/api`, `agent/common`): `holdSwitches`.
- [x] **Agent** (`agent/paper`): the hold in `MatchHosts.switch`, `Switching.after`.
- [x] **Docs**: the plugin API page and the matches guide.
- [ ] **Run it with a real client** on a match server.
