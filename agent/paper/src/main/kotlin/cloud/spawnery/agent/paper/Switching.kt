package cloud.spawnery.agent.paper

import java.util.UUID

/** What a switch needs of the server for one player; every call is on that player's region. */
interface Switching {
    /** Runs [then] on the player's region at once if they are alive, or once they have respawned. Never for a player who has left. */
    fun whenAlive(player: UUID, then: Runnable)

    /** Runs [then] on the player's region [ticks] from now. Never for a player who has left. */
    fun after(player: UUID, ticks: Long, then: Runnable)

    fun replayQuit(player: UUID)

    /** Runs [then] on the player's region once they stand in the holding world, at once if they already do, and also when the teleport failed. Never for a player who has left. */
    fun toHolding(player: UUID, then: Runnable)

    fun replayJoin(player: UUID)

    companion object {
        /** Replays nothing and runs a switch's steps at once. */
        val NONE: Switching = object : Switching {
            override fun whenAlive(player: UUID, then: Runnable) = then.run()

            override fun after(player: UUID, ticks: Long, then: Runnable) = then.run()

            override fun replayQuit(player: UUID) = Unit

            override fun toHolding(player: UUID, then: Runnable) = then.run()

            override fun replayJoin(player: UUID) = Unit
        }
    }
}
