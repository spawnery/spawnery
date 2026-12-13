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
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import java.util.UUID

/**
 * Registered only on a server whose group hosts matches. The holding world's
 * rules and the login's spawn are set at LOWEST, so a later listener may
 * deliberately uncancel or move the player elsewhere.
 *
 * Every player is checked once a second on their own region for [WayOut],
 * and handed to [eachSecond] there.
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

    @EventHandler(priority = EventPriority.MONITOR)
    fun onJoined(event: PlayerJoinEvent) {
        val player = event.player
        player.scheduler.runAtFixedRate(plugin, { task ->
            eachSecond(player)
            if (sendOn(player)) task.cancel()
        }, null, 20L, 20L)
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onQuit(event: PlayerQuitEvent) = wayOut.forget(event.player.uniqueId)

    private fun sendOn(player: Player): Boolean {
        val id = player.uniqueId
        val seated = seated(id)
        if (!wayOut.check(id, seated, !seated && somewhereToGo())) return false
        player.kick(MatchEnded.message())
        log("spawnery: kicked '${player.name}' for the proxy to move on: they hold no seat in a match here")
        return true
    }
}
