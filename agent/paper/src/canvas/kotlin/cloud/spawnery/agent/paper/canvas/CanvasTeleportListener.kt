package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.MatchWorldListener
import io.canvasmc.canvas.event.EntityTeleportAsyncEvent
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener

class CanvasTeleportListener(private val worlds: MatchWorldListener) : Listener {
    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onTeleport(event: EntityTeleportAsyncEvent) {
        worlds.onAsyncTeleport(event.entity, event.from, event.to) { event.isCancelled = true }
    }
}
