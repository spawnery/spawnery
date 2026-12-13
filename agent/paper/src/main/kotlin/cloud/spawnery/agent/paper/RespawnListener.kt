package cloud.spawnery.agent.paper

import org.bukkit.Location
import org.bukkit.entity.Player
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.entity.PlayerDeathEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.event.player.PlayerRespawnEvent

/**
 * Registered only on a server whose group hosts matches. Canvas answers a
 * death respawn and a player leaving an end with its own
 * `PlayerRespawnAsyncEvent` instead of [PlayerRespawnEvent] (Canvas 26.3
 * build 991, bytecode and measured), which [ServerPlatform.listenToRespawns]
 * hands to [respawnAt].
 */
class RespawnListener(private val rule: RespawnRule, private val portals: PortalListener) : Listener {
    @EventHandler(priority = EventPriority.MONITOR, ignoreCancelled = true)
    fun onDeath(event: PlayerDeathEvent) = rule.died(event.player.uniqueId, event.player.world.keyValue())

    @EventHandler(priority = EventPriority.MONITOR)
    fun onQuit(event: PlayerQuitEvent) = rule.forget(event.player.uniqueId)

    @EventHandler(priority = EventPriority.HIGHEST)
    fun onRespawn(event: PlayerRespawnEvent) {
        respawnAt(event.player, event.respawnLocation, event.respawnReason)?.let { event.respawnLocation = it }
    }

    /**
     * [Player.getWorld] is still the world the player died in or leaves: Canvas has taken the
     * player out of it but not yet changed it. A world's spawn is level data with no region check
     * behind it.
     */
    fun respawnAt(player: Player, proposed: Location, reason: PlayerRespawnEvent.RespawnReason): Location? {
        val death = reason == PlayerRespawnEvent.RespawnReason.DEATH
        val target = rule.respawn(player.uniqueId, death, proposed.world.keyValue())
        if (reason == PlayerRespawnEvent.RespawnReason.END_PORTAL) return portals.exitEnd(player.world)
        val world = player.world.takeIf { target != null && it.keyValue() == target } ?: return null
        // The spawn is a block's corner.
        return world.spawnLocation.add(0.5, 0.0, 0.5)
    }
}
