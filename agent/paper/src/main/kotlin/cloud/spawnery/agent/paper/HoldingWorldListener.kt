package cloud.spawnery.agent.paper

import io.papermc.paper.event.player.AsyncPlayerSpawnLocationEvent
import org.bukkit.World
import org.bukkit.entity.Player
import org.bukkit.event.Event
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.block.BlockBreakEvent
import org.bukkit.event.block.BlockPlaceEvent
import org.bukkit.event.entity.EntityDamageEvent
import org.bukkit.event.entity.EntityPickupItemEvent
import org.bukkit.event.entity.FoodLevelChangeEvent
import org.bukkit.event.hanging.HangingBreakByEntityEvent
import org.bukkit.event.player.PlayerBucketEmptyEvent
import org.bukkit.event.player.PlayerBucketFillEvent
import org.bukkit.event.player.PlayerDropItemEvent
import org.bukkit.event.player.PlayerInteractEntityEvent
import org.bukkit.event.player.PlayerInteractEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/**
 * Registered only on a server whose group hosts matches. The holding world's
 * rules and the login's spawn are set at LOWEST, so a later listener may
 * deliberately uncancel or move the player elsewhere.
 *
 * [everySecond] checks every player on their own region for [WayOut] and
 * hands them to [eachSecond] there; while the server runs no task for the
 * player, it checks [WayOut] alone, on the global region.
 */
class HoldingWorldListener(
    private val plugin: Plugin,
    private val holding: HoldingWorld,
    private val wayOut: WayOut,
    private val seated: (UUID) -> Boolean,
    private val somewhereToGo: () -> Boolean,
    private val log: (String) -> Unit,
    private val eachSecond: (Player) -> Unit,
) : Listener {
    private val failures = WarnOnce(plugin.logger)
    private val waiting = ConcurrentHashMap<UUID, Any>()

    private fun holds(world: World) = holding.protects(world.name)

    @EventHandler(priority = EventPriority.LOWEST)
    fun onSpawnLocation(event: AsyncPlayerSpawnLocationEvent) {
        event.spawnLocation = holding.spawnAt()
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onDamage(event: EntityDamageEvent) {
        val entity = event.entity
        val void = event.cause == EntityDamageEvent.DamageCause.VOID
        when (holding.damage(entity.world.name, entity is Player, void)) {
            HoldingWorld.Damage.ALLOWED -> Unit
            HoldingWorld.Damage.CANCELLED -> event.isCancelled = true
            HoldingWorld.Damage.BACK_TO_SPAWN -> {
                event.isCancelled = true
                holding.toSpawn(entity as Player)
            }
        }
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onHunger(event: FoodLevelChangeEvent) {
        if (holds(event.entity.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onBreak(event: BlockBreakEvent) {
        if (holds(event.player.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onPlace(event: BlockPlaceEvent) {
        if (holds(event.player.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onBucketEmpty(event: PlayerBucketEmptyEvent) {
        if (holds(event.player.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onBucketFill(event: PlayerBucketFillEvent) {
        if (holds(event.player.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onHangingBreak(event: HangingBreakByEntityEvent) {
        if (holds(event.entity.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onInteract(event: PlayerInteractEvent) {
        if (!holds(event.player.world)) return
        event.setUseInteractedBlock(Event.Result.DENY)
        event.setUseItemInHand(Event.Result.DENY)
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onInteractEntity(event: PlayerInteractEntityEvent) {
        if (holds(event.player.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onDrop(event: PlayerDropItemEvent) {
        if (holds(event.player.world)) event.isCancelled = true
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onPickup(event: EntityPickupItemEvent) {
        if (holds(event.entity.world)) event.isCancelled = true
    }

    /**
     * On the global region, once a second, with one task at a time on each
     * player's region; a repeating task there would end at the player's first
     * death. While the server has the player out of the world, on the death
     * screen or in the end credits, Paper retires the task and Canvas keeps
     * it until they are back (26.3 builds 271 and 991, read in the bytecode),
     * so [WayOut] is checked without the region then.
     */
    fun everySecond() {
        for (player in plugin.server.onlinePlayers) {
            val id = player.uniqueId
            if (waiting.containsKey(id)) {
                sendOn(player)
                continue
            }
            val token = Any()
            waiting[id] = token
            val task = player.scheduler.run(plugin, { _ ->
                waiting.remove(id, token)
                check(player)
                sendOn(player)
            }) {
                if (waiting.remove(id, token)) sendOn(player)
            }
            if (task == null) waiting.remove(id, token)
        }
    }

    private fun check(player: Player) {
        try {
            eachSecond(player)
        } catch (e: Exception) {
            failures.warn(player.uniqueId.toString(), "spawnery: the check of ${player.name} each second failed; this is logged once per player", e)
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onQuit(event: PlayerQuitEvent) {
        wayOut.forget(event.player.uniqueId)
        waiting.remove(event.player.uniqueId)
    }

    /** Any thread: Canvas disconnects a player kicked off their region through the connection. */
    private fun sendOn(player: Player) {
        if (!player.isConnected) return
        val id = player.uniqueId
        val seated = seated(id)
        if (!wayOut.check(id, seated, !seated && somewhereToGo())) return
        player.kick(MatchEnded.message())
        log("spawnery: kicked '${player.name}' for the proxy to move on: they hold no seat in a match here")
    }
}
