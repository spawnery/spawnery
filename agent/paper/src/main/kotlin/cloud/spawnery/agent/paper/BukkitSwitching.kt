package cloud.spawnery.agent.paper

import net.kyori.adventure.text.Component
import org.bukkit.entity.Player
import org.bukkit.event.Event
import org.bukkit.event.EventException
import org.bukkit.event.HandlerList
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import org.bukkit.plugin.RegisteredListener
import java.util.UUID
import java.util.logging.Level

/**
 * @param onRegionOf runs a task on the player's region, waiting while they
 *   are removed from the world; called on the global region.
 * @param later hands a task to [onRegionOf] that many ticks from now; called
 *   from any thread.
 */
class BukkitSwitching(
    private val plugin: Plugin,
    private val holding: HoldingWorld,
    private val replay: SwitchReplay,
    private val sight: VisibilityListener,
    private val onRegionOf: (UUID, Runnable) -> Unit,
    private val later: (UUID, Long, Runnable) -> Unit,
) : Switching {
    override fun whenAlive(player: UUID, then: Runnable) {
        val online = plugin.server.getPlayer(player) ?: return
        if (online.isDead) later(player, 20L) { whenAlive(player, then) } else then.run()
    }

    override fun after(player: UUID, ticks: Long, then: Runnable) = later(player, ticks, then)

    override fun replayQuit(player: UUID) = deliver(player, "PlayerQuitEvent", PlayerQuitEvent.getHandlerList()) {
        PlayerQuitEvent(it, null as Component?, PlayerQuitEvent.QuitReason.DISCONNECTED)
    }

    override fun replayJoin(player: UUID) = deliver(player, "PlayerJoinEvent", PlayerJoinEvent.getHandlerList()) {
        PlayerJoinEvent(it, null as Component?)
    }

    private fun deliver(player: UUID, name: String, handlers: HandlerList, build: (Player) -> Event) {
        try {
            val event = build(plugin.server.getPlayer(player) ?: return)
            replay.deliver(name, handlers.registeredListeners.map { Heard(it.plugin.name, it.plugin::isEnabled) { call(it, event) } })
        } catch (e: Throwable) {
            warn("could not replay $name to the other plugins for $player", e)
        }
    }

    private fun call(listener: RegisteredListener, event: Event) {
        try {
            listener.callEvent(event)
        } catch (e: EventException) {
            throw e.cause ?: e
        }
    }

    override fun toHolding(player: UUID, then: Runnable) {
        val online = plugin.server.getPlayer(player) ?: return
        if (holding.protects(online.world.name)) return then.run()
        val teleport = try {
            online.teleportAsync(holding.spawnAt())
        } catch (e: Throwable) {
            warn("could not teleport ${online.name} to the holding world for a match switch", e)
            return arrived(player, then)
        }
        teleport.whenComplete { moved, error ->
            if (error != null) {
                warn("could not teleport ${online.name} to the holding world for a match switch", error)
            } else if (moved != true) {
                plugin.logger.warning("spawnery: the teleport of ${online.name} to the holding world for a match switch was refused")
            }
            try {
                plugin.server.globalRegionScheduler.execute(plugin) { onRegionOf(player) { arrived(player, then) } }
            } catch (e: Throwable) {
                warn("could not finish the match switch of ${online.name}", e)
            }
        }
    }

    private fun arrived(player: UUID, then: Runnable) {
        val online = plugin.server.getPlayer(player) ?: return
        try {
            sight.check(online)
        } catch (e: Throwable) {
            warn("could not recompute what ${online.name} sees after a match switch", e)
        }
        then.run()
    }

    private fun warn(message: String, error: Throwable) {
        plugin.logger.log(Level.WARNING, "spawnery: $message", error)
    }

    companion object {
        // Both constructors are @ApiStatus.Internal in paper-api and may change with a server bump.
        fun missingEvents(): List<String> = buildList {
            if (!has { PlayerQuitEvent::class.java.getConstructor(Player::class.java, Component::class.java, PlayerQuitEvent.QuitReason::class.java) }) {
                add("PlayerQuitEvent(Player, Component, QuitReason)")
            }
            if (!has { PlayerJoinEvent::class.java.getConstructor(Player::class.java, Component::class.java) }) {
                add("PlayerJoinEvent(Player, Component)")
            }
        }

        private fun has(lookup: () -> Unit): Boolean =
            try {
                lookup()
                true
            } catch (e: NoSuchMethodException) {
                false
            } catch (e: LinkageError) {
                false
            }
    }
}
