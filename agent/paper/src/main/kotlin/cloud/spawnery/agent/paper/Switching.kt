package cloud.spawnery.agent.paper

import java.util.UUID

/** What a switch needs of the server for one player; every call is on that player's region. */
interface Switching {
    fun replayQuit(player: UUID)

    /** Runs [then] on the player's region once they stand in the holding world, at once if they already do, and also when the teleport failed. Never for a player who has left. */
    fun toHolding(player: UUID, then: Runnable)

    fun replayJoin(player: UUID)

    companion object {
        /** Replays nothing and runs a switch's last steps at once. */
        val NONE: Switching = object : Switching {
            override fun replayQuit(player: UUID) = Unit

            override fun toHolding(player: UUID, then: Runnable) = then.run()

            override fun replayJoin(player: UUID) = Unit
        }
    }
}
