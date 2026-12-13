package cloud.spawnery.agent.paper

import org.bukkit.Location
import org.bukkit.entity.Player
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.entity.PlayerDeathEvent
import org.bukkit.event.player.PlayerRespawnEvent

/**
 * Registered only on a server whose group hosts matches. Canvas answers a
 * death respawn with its own `PlayerRespawnAsyncEvent` instead of
 * [PlayerRespawnEvent] (Canvas 26.3 build 991, bytecode), which
 * [ServerPlatform.listenToRespawns] hands to [respawnAt].
 */
class RespawnListener(private val rule: RespawnRule) : Listener {
    @EventHandler(priority = EventPriority.MONITOR, ignoreCancelled = true)
    fun onDeath(event: PlayerDeathEvent) = rule.died(event.player.uniqueId, event.player.world.key.value())

    @EventHandler(priority = EventPriority.HIGHEST)
    fun onRespawn(event: PlayerRespawnEvent) {
        respawnAt(event.player, event.respawnLocation, event.respawnReason == PlayerRespawnEvent.RespawnReason.DEATH)
            ?.let { event.respawnLocation = it }
    }

    /**
     * Both servers fire the event while the dead player is still in the world they died in.
     * A world's spawn is world-level data with no region check behind it, so it is read here.
     */
    fun respawnAt(player: Player, proposed: Location, death: Boolean): Location? {
        val target = rule.respawn(player.uniqueId, death, proposed.world.key.value()) ?: return null
        val world = player.world.takeIf { it.key.value() == target } ?: return null
        // The spawn is a block position; vanilla stands a player in the middle of it.
        return world.spawnLocation.add(0.5, 0.0, 0.5)
    }
}
