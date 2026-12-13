package cloud.spawnery.agent.paper

import io.papermc.paper.event.player.AsyncChatEvent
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
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/**
 * Registered only on a server whose group hosts matches. Chat keeps the
 * server's delivery and loses the player viewers [MatchChat] rules out;
 * death and advancement messages are taken off the event and sent by
 * [MatchChat]; join and quit messages are cleared.
 */
class MatchChatListener(
    private val plugin: Plugin,
    seatOf: (UUID) -> String?,
    presentIn: (String) -> List<UUID>,
) : Listener {
    private val online = ConcurrentHashMap<UUID, Player>()
    private val chat = MatchChat(seatOf, presentIn, ::tell) { plugin.server.consoleSender.sendMessage(it) }

    private fun tell(player: UUID, message: Component) {
        val target = online[player] ?: return
        if (plugin.server.isOwnedByCurrentRegion(target)) {
            target.sendMessage(message)
        } else {
            target.scheduler.run(plugin, { target.sendMessage(message) }, null)
        }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onChat(event: AsyncChatEvent) {
        val hears = chat.hearing(event.player.uniqueId)
        event.viewers().removeIf { it is Player && !hears(it.uniqueId) }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    fun onDeath(event: PlayerDeathEvent) {
        val message = event.deathMessage() ?: return
        event.deathMessage(null)
        // Paper's death screen shows the override, else the death message: blank once the message is taken.
        if (event.deathScreenMessageOverride() == null) event.deathScreenMessageOverride(message)
        if (event.showDeathMessages) chat.announce(event.player.uniqueId, message)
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
