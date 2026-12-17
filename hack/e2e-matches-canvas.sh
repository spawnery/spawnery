#!/usr/bin/env bash
# The matches run of hack/e2e-matches.sh with its match group on Canvas: two
# Canvas servers carrying the stand-in game plugin, beside the Purpur lobby
# and the gateway of test/e2e/manifests/matches-canvas.yaml. A match started
# and ended over an agent session, a seat and the door, a match's world from
# its creation to its deleted folder, the switch between two matches of one
# server, the proxy's console commands with the group's status and events,
# and from the test clients who sees and hears whom, the switch as they see
# it, the way out with nowhere to go, the teleport guard and portals. Then a
# test that runs on Canvas only: two players of one match in the arena and in
# the match's nether, which Canvas ticks on two regions, kept hidden from each
# other while they stand in different worlds and shown once they share one.
# Left out: the group's sizing and retirement and the commands typed in the
# lobby, which exercise the operator and the lobby and not the match server.
#
# It binds the same host port as the Purpur run, so the two run one after
# the other. Under rootless podman:
#
#   systemd-run --scope --user --property=Delegate=yes -- \
#     nix develop -c env KIND_EXPERIMENTAL_PROVIDER=podman make e2e-matches-canvas
set -euo pipefail

export CLUSTER="${CLUSTER:-spawnery-e2e-matches-canvas}"
export MATCHES_SERVER=canvas
export MATCHES_MANIFEST=test/e2e/manifests/matches-canvas.yaml
export MATCHES_TESTS='TestMatchesStartAndEnd|TestMatchesSeatAndDoor|TestMatchesIsolateWorlds|TestMatchesSwitchInProcess|TestMatchesCommandsStatusAndEvents|TestMatchesKeepPlayersApart|TestMatchesSwitchAsPlayersSeeIt|TestMatchesWayOutWithNowhereToGo|TestMatchesTeleportGuard|TestMatchesPortalsStayInTheMatch|TestMatchesHideAcrossRegionsOnCanvas'

exec "$(dirname "${BASH_SOURCE[0]}")/e2e-matches.sh"
