package cloud.spawnery.agent.paper

import io.papermc.paper.threadedregions.scheduler.EntityScheduler
import io.papermc.paper.threadedregions.scheduler.ScheduledTask
import net.kyori.adventure.text.Component
import org.bukkit.Location
import org.bukkit.Server
import org.bukkit.World
import org.bukkit.entity.Player
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.util.UUID
import java.util.function.Consumer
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

    private fun player(
        name: String,
        world: World,
        scheduler: EntityScheduler = this.scheduler,
        hide: () -> Unit = {},
        show: () -> Unit = {},
    ) = proxy<Player> { method, _ ->
        when (method) {
            "getUniqueId" -> UUID.nameUUIDFromBytes(name.toByteArray())
            "getName" -> name
            "getWorld" -> world
            "getScheduler" -> scheduler
            "isVisibleByDefault" -> true
            "hidePlayer" -> hide()
            "showPlayer" -> show()
            else -> error("called Player.$method")
        }
    }

    private fun listener(sameWorld: Boolean, seatOf: (UUID) -> String? = { null }) = VisibilityListener(
        plugin,
        HoldingWorld("world") { Location(null, 0.0, 64.0, 0.0) },
        seatOf = seatOf,
        log = Logger.getAnonymousLogger(),
        sameWorld = sameWorld,
    )

    private fun showThatThrows(sameWorld: Boolean): Shown {
        val arena = world("arena")
        val alice = player("alice", arena)
        val bob = player("bob", arena, show = { error("World mismatch") })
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

    @Test
    fun `a task the server retires after the viewer quit is not run in their next session`() {
        val retired = mutableListOf<Runnable>()
        val keeping = proxy<EntityScheduler> { name, args ->
            when (name) {
                "run" -> {
                    retired += args!![2] as Runnable
                    null
                }
                else -> error("called EntityScheduler.$name")
            }
        }
        val arena = world("arena")
        val alice = player("alice", arena, keeping)
        val listener = listener(sameWorld = false)
        listener.onJoin(PlayerJoinEvent(alice, Component.empty()))
        var ran = 0
        listener.later(alice.uniqueId) { ran++ }

        listener.onQuit(PlayerQuitEvent(alice, null as Component?, PlayerQuitEvent.QuitReason.DISCONNECTED))
        retired.single().run()
        val again = player("alice", arena)
        listener.onJoin(PlayerJoinEvent(again, Component.empty()))
        listener.check(again)

        assertEquals(0, ran)
    }

    private fun queued(into: MutableList<Runnable>) = proxy<EntityScheduler> { name, args ->
        check(name == "run") { "called EntityScheduler.$name" }
        @Suppress("UNCHECKED_CAST")
        val task = args!![1] as Consumer<ScheduledTask>
        into += Runnable { task.accept(proxy { method, _ -> error("called ScheduledTask.$method") }) }
        null
    }

    private fun runAll(tasks: MutableList<Runnable>) {
        while (tasks.isNotEmpty()) tasks.removeFirst().run()
    }

    @Test
    fun `on Canvas a newcomer is hidden once the server has listed them, not while they join`() {
        val ofAlice = mutableListOf<Runnable>()
        val ofBob = mutableListOf<Runnable>()
        var hidden = 0
        val alice = player("alice", world("one"), queued(ofAlice), hide = { hidden++ })
        val bob = player("bob", world("two"), queued(ofBob))
        val listener = listener(sameWorld = true) { it.toString() }
        listener.onJoin(PlayerJoinEvent(alice, Component.empty()))
        runAll(ofAlice)

        listener.onJoin(PlayerJoinEvent(bob, Component.empty()))
        runAll(ofAlice)
        assertEquals(0, hidden)

        runAll(ofBob)
        runAll(ofAlice)
        assertEquals(1, hidden)
    }
}
