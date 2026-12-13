package cloud.spawnery.agent.paper

import org.bukkit.entity.Player
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.player.PlayerChangedWorldEvent
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/**
 * Registered only on a server whose group hosts matches. Feeds [Visibility]
 * from the seats, from [check] (the holding world, once a second on each
 * player's region) and from the events below, and hides or shows on the
 * viewer's region with the plugin-keyed calls, which another plugin's
 * `showPlayer` cannot lift.
 */
class VisibilityListener(
    private val plugin: Plugin,
    private val holding: HoldingWorld,
    private val seatOf: (UUID) -> String?,
) : Listener {
    private val online = ConcurrentHashMap<UUID, Player>()
    private val visibility = Visibility(::apply)

    /** Any thread. */
    fun seatsChanged(players: Collection<UUID>) {
        for (id in players) visibility.moved(id) { it.copy(seat = seatOf(id)) }
    }

    /** On [player]'s region. */
    fun check(player: Player) {
        val inHolding = holding.protects(player.world.name)
        visibility.moved(player.uniqueId) { it.copy(holding = inHolding) }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onJoin(event: PlayerJoinEvent) {
        val player = event.player
        val id = player.uniqueId
        online[id] = player
        visibility.placed(id, Place(seatOf(id), holding.protects(player.world.name)))
        // A seat change between the read above and the placing found nobody to move.
        visibility.moved(id) { it.copy(seat = seatOf(id)) }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onWorldChanged(event: PlayerChangedWorldEvent) = check(event.player)

    @EventHandler(priority = EventPriority.MONITOR)
    fun onQuit(event: PlayerQuitEvent) {
        val player = event.player
        visibility.left(player.uniqueId)
        online.remove(player.uniqueId, player)
    }

    private fun apply(viewer: UUID, target: UUID, visible: Boolean) {
        val seer = online[viewer] ?: return
        val seen = online[target] ?: return
        seer.scheduler.run(plugin, { _ ->
            when {
                !visible -> seer.hidePlayer(plugin, seen)
                // A hide is kept by UUID, so it holds for a player who has left and comes back. A show would put
                // one who has left back in the tab list, and reveal one another plugin made invisible by default.
                online[target] === seen && seen.isVisibleByDefault -> seer.showPlayer(plugin, seen)
            }
        }, null)
    }
}
