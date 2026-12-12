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
 * There is deliberately no handler for PlayerConnectionCloseEvent: Paper
 * fires it for every connection, the old one of a duplicate login too, at no
 * fixed point against the new session's join, and leaving() is keyed by the
 * player, so it would mark the new session away.
 */
class SeatDoorListener(
    private val hosts: MatchHosts,
    private val log: (String) -> Unit,
) : Listener {
    // matchOf: a player reconnecting before Paper has dropped their old
    // session still holds a present seat, which admits() does not count.
    @EventHandler(priority = EventPriority.HIGH)
    fun onPreLogin(event: AsyncPlayerPreLoginEvent) {
        val refused = event.loginResult != AsyncPlayerPreLoginEvent.Result.ALLOWED
        if (refused) return
        val player = event.uniqueId
        if (SeatDoor.admits(refused, hosts.admits(player) || hosts.matchOf(player) != null)) return
        event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, SeatDoor.refusal())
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
