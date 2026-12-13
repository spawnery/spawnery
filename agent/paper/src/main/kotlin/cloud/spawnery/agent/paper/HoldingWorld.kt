package cloud.spawnery.agent.paper

import org.bukkit.Location
import org.bukkit.entity.Player
import org.bukkit.plugin.Plugin

/**
 * The server's main world, where every login lands at [spawn] and a player
 * waits between matches: no damage, no building, no interaction
 * ([HoldingWorldListener]).
 *
 * [spawn] is captured once at enable and handed out as a copy: the login
 * event that reads it is async, and the server's map of worlds by name is a
 * plain map the global region changes.
 */
class HoldingWorld(val name: String, private val spawn: Location) {
    enum class Damage { ALLOWED, CANCELLED, BACK_TO_SPAWN }

    fun protects(entityWorld: String): Boolean = entityWorld == name

    fun spawnAt(): Location = spawn.clone()

    /** A mob below the world is left to die there, or it would fall forever. */
    fun damage(entityWorld: String, player: Boolean, void: Boolean): Damage = when {
        !protects(entityWorld) -> Damage.ALLOWED
        !void -> Damage.CANCELLED
        player -> Damage.BACK_TO_SPAWN
        else -> Damage.ALLOWED
    }

    /** [stays] is read on [player]'s region; true leaves them where they are. */
    fun send(plugin: Plugin, player: Player, stays: () -> Boolean = { false }) {
        player.scheduler.run(plugin, { _ ->
            if (!stays() && !protects(player.world.name)) toSpawn(player)
        }, null)
    }

    /** On [player]'s region. */
    fun toSpawn(player: Player) {
        player.teleportAsync(spawnAt())
    }
}
