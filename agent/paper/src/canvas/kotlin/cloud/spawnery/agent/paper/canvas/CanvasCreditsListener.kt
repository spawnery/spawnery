package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.PortalListener
import io.canvasmc.canvas.event.PlayerViewEndCreditsEvent
import org.bukkit.event.Event
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener

class CanvasCreditsListener(private val portals: PortalListener) : Listener {
    @EventHandler(priority = EventPriority.HIGHEST)
    fun onCredits(event: PlayerViewEndCreditsEvent) {
        if (!portals.showsCredits(event.player.world)) event.setResult(Event.Result.DENY)
    }
}
