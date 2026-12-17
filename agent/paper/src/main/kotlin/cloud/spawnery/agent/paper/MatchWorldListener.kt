package cloud.spawnery.agent.paper

import org.bukkit.Server
import org.bukkit.Location
import org.bukkit.World
import org.bukkit.entity.Entity
import org.bukkit.entity.Player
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
    fun onUnload(event: WorldUnloadEvent) = onAsyncUnload(event.world)

    /**
     * Canvas's unloadWorldAsync fires its own `WorldUnloadAsyncEvent` and never [WorldUnloadEvent]
     * (read in Canvas 26.3 build 991: `CraftServer.unloadWorldAsync`); its listener hands it here.
     */
    fun onAsyncUnload(world: World) = keeper.unloaded(world.keyValue())

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onTeleport(event: PlayerTeleportEvent) {
        if (refuses(event.from, event.to)) event.isCancelled = true
    }

    /**
     * Canvas's teleportAsync fires its own `EntityTeleportAsyncEvent` and no [PlayerTeleportEvent]
     * (read in Canvas 26.3 build 991: `Entity.teleportAsync$internal`); its listener hands it here.
     */
    fun onAsyncTeleport(entity: Entity, from: Location, to: Location, cancel: () -> Unit) {
        if (entity is Player && refuses(from, to)) cancel()
    }

    private fun refuses(from: Location, to: Location): Boolean {
        val into = to.world ?: return false
        return keeper.refusesTeleport(from.world?.keyValue() ?: "", into.keyValue())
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
