package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.RespawnListener
import io.canvasmc.canvas.event.PlayerRespawnAsyncEvent
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener

class CanvasRespawnListener(private val respawns: RespawnListener) : Listener {
    @EventHandler(priority = EventPriority.HIGHEST)
    fun onRespawn(event: PlayerRespawnAsyncEvent) {
        respawns.respawnAt(event.player, event.respawnLocation, event.respawnReason)?.let { event.respawnLocation = it }
    }
}
