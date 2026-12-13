package cloud.spawnery.agent.paper

import io.papermc.paper.event.entity.EntityPortalReadyEvent
import org.bukkit.Location
import org.bukkit.Material
import org.bukkit.NamespacedKey
import org.bukkit.PortalType
import org.bukkit.Server
import org.bukkit.World
import org.bukkit.entity.Entity
import org.bukkit.entity.Player
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.entity.EntityPortalEvent
import org.bukkit.event.player.PlayerPortalEvent
import org.bukkit.event.player.PlayerTeleportEvent

fun PortalType.kind(): PortalKind = when (this) {
    PortalType.NETHER -> PortalKind.NETHER
    PortalType.ENDER -> PortalKind.END
    PortalType.END_GATEWAY -> PortalKind.GATEWAY
    else -> PortalKind.OTHER
}

/**
 * Registered only on a server whose group hosts matches. What each server fires was measured on
 * Purpur 26.3 build 2661 and Canvas 26.3 build 991: on Paper a nether portal asks
 * [EntityPortalReadyEvent] and an end portal [PlayerPortalEvent] or [EntityPortalEvent]; Canvas
 * fires none of them and asks its own `EntityPortalAsyncEvent`, which
 * [ServerPlatform.listenToPortals] hands to [route]. On both a player leaves an end through a
 * respawn, which [RespawnListener] hands to [exitEnd].
 *
 * [holding] is the holding world's key value. A sibling is looked up by key in the namespace of
 * the world the traversal starts in: [Server.getWorld] by key reads a map Canvas replaces whole,
 * while [Server.getWorlds] iterates one it changes in place (Canvas 26.3 build 991, bytecode), and
 * Canvas asks on a region thread.
 */
class PortalListener(private val holding: String, private val worldAt: (NamespacedKey) -> World?) : Listener {
    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onReady(event: EntityPortalReadyEvent) {
        route(event.entity.world, event.portalType.kind(), event.targetWorld, { event.targetWorld = it }) { event.isCancelled = true }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onPlayerPortal(event: PlayerPortalEvent) {
        if (event.cause != PlayerTeleportEvent.TeleportCause.END_PORTAL) return
        endPortal(event.player, event.from, event.to, { event.setTo(it) }) { event.isCancelled = true }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onEntityPortal(event: EntityPortalEvent) {
        if (event.portalType != PortalType.ENDER) return
        endPortal(event.entity, event.from, event.to, { event.setTo(it) }) { event.isCancelled = true }
    }

    /** For an event that takes a world and lets the server place the arrival. */
    fun route(from: World, kind: PortalKind, proposed: World?, to: (World) -> Unit, nowhere: () -> Unit) {
        when (val route = routeFrom(from, kind, proposed)) {
            Route.Unchanged -> Unit
            Route.Nowhere -> nowhere()
            is Route.To -> sibling(from, route.world)?.let(to) ?: nowhere()
        }
    }

    /**
     * Where a player leaving [end] through its exit respawns; null keeps the server's choice. A
     * respawn cannot be cancelled, so nowhere is the end's own spawn.
     */
    fun exitEnd(end: World): Location? = when (val route = routeFrom(end, PortalKind.END, null)) {
        Route.Unchanged -> null
        Route.Nowhere -> spawnOf(end)
        is Route.To -> spawnOf(sibling(end, route.world) ?: end)
    }

    private fun routeFrom(from: World, kind: PortalKind, proposed: World?): Route =
        route(from.keyValue(), kind, holding, { sibling(from, it) != null }, proposed?.keyValue())

    private fun sibling(of: World, keyValue: String): World? = worldAt(NamespacedKey(of.key.namespace, keyValue))

    private fun endPortal(entity: Entity, from: Location, proposed: Location?, to: (Location) -> Unit, nowhere: () -> Unit) {
        route(from.world, PortalKind.END, proposed?.world, { to(arrival(entity, it, proposed)) }, nowhere)
    }

    // Paper builds the end platform in the world it proposed, never in one a listener sets, and
    // proposes a player one block lower than any other entity on the same platform.
    private fun arrival(entity: Entity, world: World, proposed: Location?): Location {
        if (world.environment != World.Environment.THE_END || proposed == null) return spawnOf(world)
        val at = Location(world, proposed.x, proposed.y, proposed.z, proposed.yaw, proposed.pitch)
        platform(world, at.blockX, at.blockY - if (entity is Player) 1 else 2, at.blockZ)
        return at
    }

    // Vanilla's end platform: 5 by 5 obsidian with three blocks of air above.
    private fun platform(world: World, x: Int, floor: Int, z: Int) {
        for (dx in -2..2) {
            for (dz in -2..2) {
                for (dy in 0..3) {
                    val block = world.getBlockAt(x + dx, floor + dy, z + dz)
                    val material = if (dy == 0) Material.OBSIDIAN else Material.AIR
                    if (block.type != material) block.type = material
                }
            }
        }
    }

    // The spawn is a block's corner.
    private fun spawnOf(world: World): Location = world.spawnLocation.add(0.5, 0.0, 0.5)
}
