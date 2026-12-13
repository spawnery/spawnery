package cloud.spawnery.agent.paper

import java.util.UUID

/** What [MatchHosts] tells the rules that follow a player's present seat. Never called under its lock. */
interface SeatChanges {
    /** From any thread, after a present seat of these players appeared, moved or went. */
    fun seatsChanged(players: Collection<UUID>)

    /**
     * Once per ended match, on the global region, after its `onEnd` returned
     * and its seats were dropped; [players] were seated present in it then.
     */
    fun matchGone(match: String, players: List<UUID>)

    companion object {
        val NONE: SeatChanges = object : SeatChanges {
            override fun seatsChanged(players: Collection<UUID>) = Unit

            override fun matchGone(match: String, players: List<UUID>) = Unit
        }
    }
}
