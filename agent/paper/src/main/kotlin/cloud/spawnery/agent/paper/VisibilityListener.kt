package cloud.spawnery.agent.paper

import org.bukkit.entity.Player
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.player.PlayerChangedWorldEvent
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.event.player.PlayerShowEntityEvent
import org.bukkit.plugin.Plugin
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.logging.Level
import java.util.logging.Logger

/**
 * Registered only on a server whose group hosts matches. Feeds [Visibility]
 * from the seats, from [check] (the holding world and the player's world, once
 * a second on each player's region) and from the events below, and hides or
 * shows with the plugin-keyed calls, which another plugin's `showPlayer`
 * cannot lift. With [sameWorld] a show is given only within one world; see
 * [Visibility].
 *
 * The server sends a newcomer's tab list after PlayerJoinEvent, so the hides
 * a join decides run in the join itself wherever this thread owns the viewer.
 */
class VisibilityListener(
    private val plugin: Plugin,
    private val holding: HoldingWorld,
    private val seatOf: (UUID) -> String?,
    private val log: Logger,
    private val sameWorld: Boolean,
) : Listener, Viewers {
    private val online = ConcurrentHashMap<UUID, Player>()
    private val visibility = Visibility(this, sameWorld)
    private val missed = ConcurrentHashMap<UUID, ConcurrentLinkedQueue<Runnable>>()
    private val retriedShows = WarnOnce(log)

    // On Canvas a viewer's hide runs beside the join of its target. Between the entry the server adds to the viewer's
    // tab list and the end of that join, hidePlayer takes effect without taking the entry back, and it then stays
    // there for good. So hides of a player in here wait until the server is done with them.
    private val joining = ConcurrentHashMap.newKeySet<UUID>()

    /** Any thread. */
    fun seatsChanged(players: Collection<UUID>) {
        for (id in players) visibility.moved(id) { it.copy(seat = seatOf(id)) }
    }

    /** On [player]'s region. */
    fun check(player: Player) {
        val late = missed[player.uniqueId]
        while (late != null) (late.poll() ?: break).run()
        val world = player.world.name
        val inHolding = holding.protects(world)
        visibility.moved(player.uniqueId) { it.copy(holding = inHolding, world = world) }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onJoin(event: PlayerJoinEvent) {
        val player = event.player
        val id = player.uniqueId
        online[id] = player
        if (sameWorld) joining += id
        val world = player.world.name
        visibility.placed(id, Place(seatOf(id), holding.protects(world), world))
        // A seat change between the read above and the placing found nobody to move.
        visibility.moved(id) { it.copy(seat = seatOf(id)) }
        if (sameWorld) {
            later(id) {
                joining -= id
                visibility.listed(id)
            }
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onWorldChanged(event: PlayerChangedWorldEvent) = check(event.player)

    // Entity.setVisibleByDefault clears every plugin's hide of that entity and fires this event before it
    // changes the flag, so a hide inside the event would still find the entity invisible by default and do nothing.
    @EventHandler(priority = EventPriority.MONITOR)
    fun onShown(event: PlayerShowEntityEvent) {
        val target = event.entity as? Player ?: return
        visibility.shown(event.player.uniqueId, target.uniqueId)
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onQuit(event: PlayerQuitEvent) {
        val player = event.player
        visibility.left(player.uniqueId)
        online.remove(player.uniqueId, player)
        joining -= player.uniqueId
        missed.remove(player.uniqueId)
    }

    override fun owns(viewer: UUID): Boolean = online[viewer]?.let(plugin.server::isOwnedByCurrentRegion) == true

    override fun later(viewer: UUID, task: Runnable) {
        val player = online[viewer] ?: return
        // The server retires a task that comes due while its player is dead and not yet respawned, and [check] runs it
        // then; it also retires every task of a player after their quit.
        player.scheduler.run(plugin, { task.run() }) {
            if (online[viewer] === player) missed.computeIfAbsent(viewer) { ConcurrentLinkedQueue() }.add(task)
        }
    }

    override fun call(viewer: UUID, target: UUID, visible: Boolean): () -> Shown {
        val seer = online[viewer] ?: return { Shown.DONE }
        val seen = online[target] ?: return { Shown.DONE }
        return run@{
            // A hide is kept by UUID, so it holds for a player who has left and comes back. A show would put
            // one who has left back in the tab list, and reveal one another plugin made invisible by default.
            if (visible && online[target] !== seen) return@run Shown.TARGET_GONE
            if (visible && sameWorld && seer.world.name != seen.world.name) return@run Shown.APART
            if (!visible && target in joining) return@run Shown.DONE
            try {
                if (!visible) {
                    seer.hidePlayer(plugin, seen)
                } else if (seen.isVisibleByDefault) {
                    seer.showPlayer(plugin, seen)
                }
            } catch (e: Exception) {
                val message = "spawnery could not ${if (visible) "show" else "hide"} ${seen.name} to ${seer.name}"
                // Either player may have changed world since the check above. The show is asked again every second.
                if (visible && sameWorld) {
                    retriedShows.warn("$viewer $target", "$message; this is logged once per pair", e)
                    return@run Shown.APART
                }
                log.log(Level.WARNING, message, e)
            }
            Shown.DONE
        }
    }
}
