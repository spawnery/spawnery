package cloud.spawnery.agent.paper

import org.bukkit.Location
import org.bukkit.entity.Player
import org.bukkit.plugin.Plugin

/**
 * The server's main world, where every login lands at [spawn] and a player
 * waits between matches: no damage, no building, no interaction
 * ([HoldingWorldListener]).
 *
 * [spawn] is asked at every call, from any thread (the login event that asks
 * is async), and handed out as a copy, since a listener may move the one it
 * is given.
 */
class HoldingWorld(val name: String, private val spawn: () -> Location) {
    enum class Damage { ALLOWED, CANCELLED, BACK_TO_SPAWN }

    fun protects(entityWorld: String): Boolean = entityWorld == name

    fun spawnAt(): Location = spawn().clone()

    /** A mob below the world is left to die there, or it would fall forever. */
    fun damage(entityWorld: String, player: Boolean, void: Boolean): Damage = when {
        !protects(entityWorld) -> Damage.ALLOWED
        !void -> Damage.CANCELLED
        player -> Damage.BACK_TO_SPAWN
        else -> Damage.ALLOWED
    }

    /**
     * On the global region. [stays] is read on [player]'s region; true leaves them where they are. A
     * player the server has out of the world is sent a second later, until they have quit.
     */
    fun send(plugin: Plugin, player: Player, stays: () -> Boolean = { false }) {
        player.scheduler.run(plugin, { _ ->
            if (!stays() && !protects(player.world.name)) toSpawn(player)
        }) {
            plugin.server.globalRegionScheduler.runDelayed(plugin, { _ ->
                if (plugin.server.getPlayer(player.uniqueId) === player) send(plugin, player, stays)
            }, 20L)
        }
    }

    /** On [player]'s region. */
    fun toSpawn(player: Player) {
        player.teleportAsync(spawnAt())
    }
}
