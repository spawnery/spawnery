package cloud.spawnery.agent.paper

import org.bukkit.Location
import org.bukkit.entity.Player
import org.bukkit.plugin.Plugin

/**
 * The server's main world, where every login lands and a player waits
 * between matches: no damage, no building, no interaction ([HoldingWorldListener]),
 * and a spawn without the random spread.
 *
 * [spawn] is read on a player's region. It comes from the world object kept
 * at enable, because the server's map of worlds by name is a plain map the
 * global region changes.
 */
class HoldingWorld(val name: String, private val spawn: () -> Location) {
    fun protects(entityWorld: String): Boolean = entityWorld == name

    /** [stays] is read on [player]'s region; true leaves them where they are. */
    fun send(plugin: Plugin, player: Player, stays: () -> Boolean = { false }) {
        player.scheduler.run(plugin, { _ ->
            if (!stays() && !protects(player.world.name)) player.teleportAsync(spawn())
        }, null)
    }
}
