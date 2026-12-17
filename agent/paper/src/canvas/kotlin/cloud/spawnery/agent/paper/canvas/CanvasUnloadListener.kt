package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.MatchWorldListener
import io.canvasmc.canvas.event.world.WorldUnloadAsyncEvent
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener

class CanvasUnloadListener(private val worlds: MatchWorldListener) : Listener {
    @EventHandler(priority = EventPriority.MONITOR, ignoreCancelled = true)
    fun onUnload(event: WorldUnloadAsyncEvent) = worlds.onAsyncUnload(event.world)
}
