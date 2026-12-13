package cloud.spawnery.agent.paper

import java.util.UUID

/**
 * What [MatchHosts] tells the rules that follow a player's present seat. Never
 * called under its lock. A call carries no state, and calls from different
 * threads may arrive out of order: a receiver reads [MatchHosts.seatOf] when
 * it acts.
 */
interface SeatChanges {
    /** From any thread, after a present seat of these players appeared, moved or went. */
    fun seatsChanged(players: Collection<UUID>)

    /**
     * Once per ended match, on the global region, after its seats were
     * dropped: after its `onEnd` returned, or without `onEnd` for a match that
     * ended before its `onStart`. Not for a match that ends while the plugin is
     * disabling. [players] were seated present in it at the drop and may hold
     * another seat by now.
     */
    fun matchGone(match: String, players: List<UUID>)

    companion object {
        val NONE: SeatChanges = object : SeatChanges {
            override fun seatsChanged(players: Collection<UUID>) = Unit

            override fun matchGone(match: String, players: List<UUID>) = Unit
        }
    }
}
