package cloud.spawnery.agent.paper

import io.papermc.paper.threadedregions.scheduler.EntityScheduler
import net.kyori.adventure.text.Component
import org.bukkit.Location
import org.bukkit.Server
import org.bukkit.World
import org.bukkit.entity.Player
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.plugin.Plugin
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.util.UUID
import java.util.logging.Logger

class VisibilityListenerTest {
    private inline fun <reified T> proxy(crossinline answer: (String, Array<out Any?>?) -> Any?): T =
        Proxy.newProxyInstance(javaClass.classLoader, arrayOf(T::class.java)) { self, method, args ->
            when (method.name) {
                "equals" -> self === args!![0]
                "hashCode" -> System.identityHashCode(self)
                "toString" -> T::class.java.simpleName
                else -> answer(method.name, args)
            }
        } as T

    private val server = proxy<Server> { name, _ ->
        when (name) {
            "isOwnedByCurrentRegion" -> false
            else -> error("called Server.$name")
        }
    }

    private val plugin = proxy<Plugin> { name, _ ->
        when (name) {
            "getServer" -> server
            else -> error("called Plugin.$name")
        }
    }

    private val scheduler = proxy<EntityScheduler> { _, _ -> null }

    private fun world(name: String) = proxy<World> { method, _ ->
        when (method) {
            "getName" -> name
            else -> error("called World.$method")
        }
    }

    private fun player(name: String, world: World, show: () -> Unit = {}) = proxy<Player> { method, _ ->
        when (method) {
            "getUniqueId" -> UUID.nameUUIDFromBytes(name.toByteArray())
            "getName" -> name
            "getWorld" -> world
            "getScheduler" -> scheduler
            "isVisibleByDefault" -> true
            "hidePlayer" -> Unit
            "showPlayer" -> show()
            else -> error("called Player.$method")
        }
    }

    private fun listener(sameWorld: Boolean) = VisibilityListener(
        plugin,
        HoldingWorld("world") { Location(null, 0.0, 64.0, 0.0) },
        seatOf = { null },
        log = Logger.getAnonymousLogger(),
        sameWorld = sameWorld,
    )

    private fun showThatThrows(sameWorld: Boolean): Shown {
        val arena = world("arena")
        val alice = player("alice", arena)
        val bob = player("bob", arena) { error("World mismatch") }
        val listener = listener(sameWorld)
        listener.onJoin(PlayerJoinEvent(alice, Component.empty()))
        listener.onJoin(PlayerJoinEvent(bob, Component.empty()))
        return listener.call(bob.uniqueId, alice.uniqueId, true)()
    }

    @Test
    fun `on Canvas a show that throws leaves the pair apart, to be asked again`() {
        assertEquals(Shown.APART, showThatThrows(sameWorld = true))
    }

    @Test
    fun `on Paper a show that throws is done, as before`() {
        assertEquals(Shown.DONE, showThatThrows(sameWorld = false))
    }
}
