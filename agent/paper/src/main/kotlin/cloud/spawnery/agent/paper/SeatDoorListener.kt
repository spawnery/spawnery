package cloud.spawnery.agent.paper

import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.player.AsyncPlayerPreLoginEvent
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent

/**
 * Registered only on a server whose group hosts matches. A player counts as
 * here from the join on, not from the login, so a login that fails after the
 * check leaves no present seat behind. On a duplicate login Paper removes the
 * old session, its quit included, before the new one joins.
 *
 * There is no handler for PlayerConnectionCloseEvent: a second login refused
 * while the player is online fires it with the online player's UUID, and
 * leaving() would take that player's seat away.
 */
class SeatDoorListener(
    private val hosts: MatchHosts,
    private val log: (String) -> Unit,
) : Listener {
    @EventHandler(priority = EventPriority.HIGH)
    fun onPreLogin(event: AsyncPlayerPreLoginEvent) {
        val refused = event.loginResult != AsyncPlayerPreLoginEvent.Result.ALLOWED
        val refusal = SeatDoor.turnsAway(hosts, event.uniqueId, refused) ?: return
        event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, refusal)
        log("spawnery: refused '${event.name}': no seat in a match on this server")
    }

    @EventHandler(priority = EventPriority.LOWEST)
    fun onJoin(event: PlayerJoinEvent) {
        if (hosts.arrived(event.player.uniqueId) != null) return
        event.player.kick(SeatDoor.refusal())
        log("spawnery: removed '${event.player.name}': their seat was gone by the time they joined")
    }

    @EventHandler(priority = EventPriority.MONITOR)
    fun onJoined(event: PlayerJoinEvent) = hosts.joined(event.player.uniqueId)

    @EventHandler(priority = EventPriority.LOWEST)
    fun onQuit(event: PlayerQuitEvent) = hosts.leaving(event.player.uniqueId)
}
