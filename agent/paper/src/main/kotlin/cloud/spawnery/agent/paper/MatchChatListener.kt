package cloud.spawnery.agent.paper

import io.papermc.paper.event.player.AsyncChatEvent
import net.kyori.adventure.audience.Audience
import net.kyori.adventure.audience.ForwardingAudience
import net.kyori.adventure.text.Component
import org.bukkit.GameRules
import org.bukkit.entity.Player
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.Listener
import org.bukkit.event.entity.PlayerDeathEvent
import org.bukkit.event.player.PlayerAdvancementDoneEvent
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import org.bukkit.scoreboard.Team
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/** Registered only on a server whose group hosts matches. */
class MatchChatListener(
    private val plugin: Plugin,
    seatOf: (UUID) -> String?,
    presentIn: (String) -> List<UUID>,
) : Listener {
    private val online = ConcurrentHashMap<UUID, Player>()
    private val chat = MatchChat(seatOf, presentIn, { online[it]?.name }, ::tell) { plugin.server.consoleSender.sendMessage(it) }

    init {
        for (player in plugin.server.onlinePlayers) online[player.uniqueId] = player
    }

    private fun tell(player: UUID, message: Component) {
        val target = online[player] ?: return
        if (plugin.server.isOwnedByCurrentRegion(target)) {
            target.sendMessage(message)
        } else {
            // The server retires instead of running a task that comes due while its player is dead and not yet respawned.
            target.scheduler.run(plugin, { target.sendMessage(message) }) { target.sendMessage(message) }
        }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onChat(event: AsyncChatEvent) {
        val hears = chat.hearing(event.player.uniqueId)
        event.viewers().removeIf { viewer -> viewer.player()?.let { !hears(it.uniqueId) } == true }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onDeath(event: PlayerDeathEvent) {
        val message = event.deathMessage() ?: return
        event.deathMessage(null)
        // Paper's death screen shows the override, else the death message: blank once the message is taken.
        if (event.deathScreenMessageOverride() == null) event.deathScreenMessageOverride(message)
        if (event.showDeathMessages) chat.died(event.player.uniqueId, message, deathTeam(event.player))
    }

    // The server reads the team from its main scoreboard, whatever scoreboard the player is shown.
    private fun deathTeam(player: Player): DeathTeam? {
        val team = plugin.server.scoreboardManager.mainScoreboard.getEntryTeam(player.name) ?: return null
        return DeathTeam(team.getOption(Team.Option.DEATH_MESSAGE_VISIBILITY), team.entries)
    }

    @EventHandler(priority = EventPriority.HIGHEST)
    fun onAdvancement(event: PlayerAdvancementDoneEvent) {
        val message = event.message() ?: return
        event.message(null)
        if (event.player.world.getGameRuleValue(GameRules.SHOW_ADVANCEMENT_MESSAGES) != false) {
            chat.announce(event.player.uniqueId, message)
        }
    }

    @EventHandler(priority = EventPriority.HIGHEST)
    fun onJoin(event: PlayerJoinEvent) {
        online[event.player.uniqueId] = event.player
        event.joinMessage(null)
    }

    @EventHandler(priority = EventPriority.HIGHEST)
    fun onQuit(event: PlayerQuitEvent) {
        online.remove(event.player.uniqueId, event.player)
        event.quitMessage(null)
    }
}

private tailrec fun Audience.player(): Player? = when (this) {
    is Player -> this
    is ForwardingAudience.Single -> audience().player()
    else -> null
}
