package cloud.spawnery.agent.paper

import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/** The world whose spawn a seated player respawns at, when [proposed] would take them out of the match they died in. */
fun respawnWorld(seat: String?, diedIn: String?, proposed: String): String? {
    val match = seat ?: return null
    if (diedIn == null || MatchWorlds.matchOf(diedIn) != match) return null
    return if (MatchWorlds.matchOf(proposed) == match) null else diedIn
}

/** Any thread: Canvas answers a respawn off the player's region. */
class RespawnRule(private val seatOf: (UUID) -> String?) {
    private val deaths = ConcurrentHashMap<UUID, String>()

    fun died(player: UUID, world: String) {
        deaths[player] = world
    }

    fun forget(player: UUID) {
        deaths.remove(player)
    }

    fun respawn(player: UUID, death: Boolean, proposed: String): String? {
        val diedIn = deaths.remove(player)
        if (!death) return null
        return respawnWorld(seatOf(player), diedIn, proposed)
    }

    /** A player leaving [end] through its exit is not a death respawn; [exit] decides, as [PortalRule.exitEnd] does. */
    fun leaveEnd(player: UUID, end: String, proposed: String, exit: (end: String, proposed: String) -> String?): String? {
        deaths.remove(player)
        return exit(end, proposed)
    }
}
