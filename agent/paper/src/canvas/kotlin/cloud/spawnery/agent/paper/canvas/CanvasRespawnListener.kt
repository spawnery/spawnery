package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.RespawnListener
import io.canvasmc.canvas.event.PlayerRespawnAsyncEvent
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.player.PlayerRespawnEvent

class CanvasRespawnListener(private val respawns: RespawnListener) : Listener {
    @EventHandler(priority = EventPriority.HIGHEST)
    fun onRespawn(event: PlayerRespawnAsyncEvent) {
        respawns.respawnAt(event.player, event.respawnLocation, event.respawnReason == PlayerRespawnEvent.RespawnReason.DEATH)
            ?.let { event.respawnLocation = it }
    }
}
