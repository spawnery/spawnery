package cloud.spawnery.agent.paper

import io.papermc.paper.event.player.AsyncPlayerSpawnLocationEvent
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener

/**
 * Canvas marks a joining player by name in the world their saved data names (`PrepareSpawnTask.start`)
 * and removes the mark from the world they spawn in (`PlayerList.placeNewPlayer`), read in Canvas 26.3
 * build 991. A spawn that [AsyncPlayerSpawnLocationEvent] moves to another world leaves the first
 * mark behind, and Canvas answers every unload of that world with `FAIL_PLAYERS_JOINING`; only a
 * disconnect of that name before a later spawn clears it. [moveTo] moves the player's marks to the
 * world they spawn in.
 */
class JoiningMarks(private val failures: WarnOnce) {
    /**
     * [spawn] is a CraftWorld. Answers whether a mark moved; a failure is logged once. A spawn in a
     * world being unloaded moves nothing, as Canvas marks no such world (`PrepareSpawnTask.start`).
     */
    fun moveTo(name: String, spawn: Any): Boolean {
        try {
            val target = call(spawn, "getHandle")!!
            val others = (call(call(target, "getServer")!!, "getAllLevels") as Iterable<*>)
                .filterNotNull()
                .filter { it !== target && name in marks(it) }
            if (others.isEmpty() || !markIn(target, name)) return false
            for (level in others) {
                repeat(marks(level).count { it == name }) {
                    level.javaClass.getMethod(DECREMENT, String::class.java).invoke(level, name)
                }
            }
            return true
        } catch (e: Exception) {
            failures.warn(
                "joining marks",
                "spawnery could not move the joining mark of $name to the world they spawn in, " +
                    "so Canvas may refuse to unload the world their saved data names; this is logged once",
                e,
            )
            return false
        }
    }

    // Under the world's stage lock, as Canvas checks the unload ticket before it marks.
    private fun markIn(level: Any, name: String): Boolean {
        call(level, OBTAIN)
        try {
            if (call(level.javaClass.getField(TICKET).get(level), "isPresent") == true) return false
            if (name !in marks(level)) level.javaClass.getMethod(INCREMENT, String::class.java).invoke(level, name)
            return true
        } finally {
            call(level, RELEASE)
        }
    }

    private fun call(target: Any, method: String): Any? = target.javaClass.getMethod(method).invoke(target)

    private fun marks(level: Any): List<*> = level.javaClass.getField(MARKS).get(level) as List<*>

    private companion object {
        const val MARKS = "canvas\$joiningPlayers"
        const val INCREMENT = "canvas\$incrementJoiningPlayers"
        const val DECREMENT = "canvas\$decrementJoiningPlayers"
        const val TICKET = "canvas\$unloadTicket"
        const val OBTAIN = "canvas\$obtainWorldStageLock"
        const val RELEASE = "canvas\$releaseWorldStageLock"
    }
}

/** Registered on Canvas only. At MONITOR the event holds the world the player will spawn in. */
class SpawnMarksListener(private val marks: JoiningMarks) : Listener {
    @EventHandler(priority = EventPriority.MONITOR)
    fun onSpawnLocation(event: AsyncPlayerSpawnLocationEvent) {
        val name = event.connection.profile.name ?: return
        marks.moveTo(name, event.spawnLocation.world ?: return)
    }
}
