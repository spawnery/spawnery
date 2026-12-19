package cloud.spawnery.agent.paper

import org.bukkit.Server
import org.bukkit.World
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.player.PlayerTeleportEvent
import org.bukkit.event.world.WorldInitEvent
import org.bukkit.event.world.WorldLoadEvent
import org.bukkit.event.world.WorldUnloadEvent
import java.nio.file.Path
import java.util.UUID

/** Registered only on a server whose group hosts matches. */
class MatchWorldListener(private val keeper: MatchWorldKeeper) : Listener {
    @EventHandler(priority = EventPriority.MONITOR)
    fun onInit(event: WorldInitEvent) = initialised(event.world)

    @EventHandler(priority = EventPriority.MONITOR)
    fun onLoad(event: WorldLoadEvent) = initialised(event.world)

    private fun initialised(world: World) = keeper.initialised(world.keyValue()) { world.isAutoSave = false }

    @EventHandler(priority = EventPriority.MONITOR, ignoreCancelled = true)
    fun onUnload(event: WorldUnloadEvent) = keeper.unloaded(event.world.keyValue())

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onTeleport(event: PlayerTeleportEvent) {
        val to = event.to.world ?: return
        if (keeper.refusesTeleport(event.from.world?.keyValue() ?: "", to.keyValue())) event.isCancelled = true
    }
}

fun World.keyValue(): String = key.value()

class BukkitWorldOps(private val server: Server, private val platform: ServerPlatform) : WorldOps {
    private fun find(world: String): World? = server.worlds.firstOrNull { it.keyValue() == world }

    override fun loaded(): List<String> = server.worlds.map { it.keyValue() }

    override fun folder(world: String): Path? = find(world)?.worldFolder?.toPath()

    override fun playersIn(world: String): List<UUID> =
        server.onlinePlayers.filter { it.world.keyValue() == world }.map { it.uniqueId }

    override fun setAutoSave(world: String, on: Boolean) {
        find(world)?.isAutoSave = on
    }

    override fun unload(world: String, done: (WorldUnload) -> Unit) {
        val loaded = find(world) ?: return done(WorldUnload.REFUSED)
        platform.unloadWorld(loaded, done)
    }
}
