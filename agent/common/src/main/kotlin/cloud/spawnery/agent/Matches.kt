package cloud.spawnery.agent

import cloud.spawnery.agent.api.GameHosting
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.SwitchHold
import cloud.spawnery.agent.pb.MatchState
import java.time.Duration
import java.util.UUID
import java.util.function.Function

/** The server platform's side of the plugin API's `hostGame`, `holdSwitches`, `matchOf` and `matchOfWorld`. */
interface MatchHosting {
    fun host(game: String, host: MatchHost): GameHosting

    fun holdSwitches(hold: Function<UUID, Duration>): SwitchHold

    fun matchOf(player: UUID): Match?

    fun matchOfWorld(worldName: String): Match?
}

internal fun toMatchInfo(state: MatchState): MatchInfo =
    MatchInfo(
        state.id,
        state.name,
        state.game,
        state.number,
        state.server,
        when (state.state) {
            MatchState.State.STARTING -> MatchInfo.State.STARTING
            MatchState.State.OPEN -> MatchInfo.State.OPEN
            MatchState.State.RUNNING -> MatchInfo.State.RUNNING
            MatchState.State.ENDED -> MatchInfo.State.ENDED
            else -> MatchInfo.State.UNKNOWN
        },
        state.playersList.mapNotNull { runCatching { UUID.fromString(it) }.getOrNull() },
        state.maxPlayers,
        state.attributesMap,
    )
