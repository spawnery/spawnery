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
import org.bukkit.event.player.PlayerTeleportEvent.TeleportCause

fun PortalType.kind(): PortalKind = when (this) {
    PortalType.NETHER -> PortalKind.NETHER
    PortalType.ENDER -> PortalKind.END
    PortalType.END_GATEWAY -> PortalKind.GATEWAY
    else -> PortalKind.OTHER
}

private fun TeleportCause.kind(): PortalKind = when (this) {
    TeleportCause.NETHER_PORTAL -> PortalKind.NETHER
    TeleportCause.END_PORTAL -> PortalKind.END
    TeleportCause.END_GATEWAY -> PortalKind.GATEWAY
    else -> PortalKind.OTHER
}

// The spawn is a block's corner.
fun World.spawnPoint(): Location = spawnLocation.add(0.5, 0.0, 0.5)

/**
 * Siblings are looked up by key in the starting world's namespace: [Server.getWorld] by key reads a
 * map Canvas replaces whole, while [Server.getWorlds] iterates one it changes in place (Canvas 26.3
 * build 991, bytecode), and Canvas asks on a region thread.
 */
class PortalListener(private val rule: PortalRule, private val worldAt: (NamespacedKey) -> World?) : Listener {
    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onReady(event: EntityPortalReadyEvent) {
        route(event.entity.world, event.portalType.kind(), event.targetWorld, { event.targetWorld = it }) { event.isCancelled = true }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onPlayerPortal(event: PlayerPortalEvent) {
        portal(event.player, event.from, event.to, event.cause.kind(), { event.setTo(it) }) { event.isCancelled = true }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onEntityPortal(event: EntityPortalEvent) {
        portal(event.entity, event.from, event.to, event.portalType.kind(), { event.setTo(it) }) { event.isCancelled = true }
    }

    /** For an event that takes a world and lets the server place the arrival. */
    fun route(from: World, kind: PortalKind, proposed: World?, to: (World) -> Unit, nowhere: () -> Unit) {
        when (val route = routeFrom(from, kind, proposed)) {
            Route.Unchanged -> Unit
            Route.Nowhere -> nowhere()
            is Route.To -> sibling(from, route.world)?.let(to) ?: nowhere()
        }
    }

    /** [PortalRule.exitEnd] for [end]; [spawnIn] turns its answer into a place. */
    fun exitEnd(end: World, proposed: String): String? = rule.exitEnd(end.keyValue(), proposed) { sibling(end, it) != null }

    fun spawnIn(end: World, world: String): Location = (sibling(end, world) ?: end).spawnPoint()

    fun showsCredits(end: World): Boolean = rule.showsCredits(end.keyValue())

    private fun routeFrom(from: World, kind: PortalKind, proposed: World?): Route =
        rule.route(from.keyValue(), kind, proposed?.keyValue()) { sibling(from, it) != null }

    private fun sibling(of: World, keyValue: String): World? = worldAt(NamespacedKey(of.key.namespace, keyValue))

    // Paper asks a nether portal's target in EntityPortalReadyEvent first; here a nether target
    // other than the one chosen there can only be a later plugin's, and cannot be placed by us.
    private fun portal(entity: Entity, from: Location, proposed: Location?, kind: PortalKind, to: (Location) -> Unit, nowhere: () -> Unit) {
        when (val route = routeFrom(from.world, kind, proposed?.world)) {
            Route.Unchanged -> Unit
            Route.Nowhere -> nowhere()
            is Route.To -> when {
                kind == PortalKind.END -> sibling(from.world, route.world)?.let { to(arrive(entity, it, proposed)) } ?: nowhere()
                proposed?.world?.keyValue() == route.world -> Unit
                else -> nowhere()
            }
        }
    }

    private fun arrive(entity: Entity, world: World, proposed: Location?): Location {
        val at = proposed?.let { Spot(it.blockX, it.blockY, it.blockZ) }
        return when (val arrival = arrival(world.environment == World.Environment.THE_END, entity is Player, at)) {
            Arrival.Spawn -> world.spawnPoint()
            is Arrival.OnPlatform -> {
                for ((spot, floor) in platform(arrival.floor)) {
                    val block = world.getBlockAt(spot.x, spot.y, spot.z)
                    val material = if (floor) Material.OBSIDIAN else Material.AIR
                    if (block.type != material) block.type = material
                }
                Location(world, proposed!!.x, proposed.y, proposed.z, proposed.yaw, proposed.pitch)
            }
        }
    }
}
