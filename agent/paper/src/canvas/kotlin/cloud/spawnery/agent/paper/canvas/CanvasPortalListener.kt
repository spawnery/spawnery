package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.PortalListener
import cloud.spawnery.agent.paper.kind
import io.canvasmc.canvas.event.EntityPortalAsyncEvent
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener

class CanvasPortalListener(private val portals: PortalListener) : Listener {
    // Never setTo(null): Canvas throws in the entity's tick and disconnects a player
    // (Canvas 26.3 build 991, measured).
    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onPortal(event: EntityPortalAsyncEvent) {
        portals.route(event.from, event.portalType.kind(), event.to, { event.to = it }) { event.isCancelled = true }
    }
}
