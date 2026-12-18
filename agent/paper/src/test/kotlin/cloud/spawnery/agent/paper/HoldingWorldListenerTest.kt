package cloud.spawnery.agent.paper

import io.papermc.paper.threadedregions.scheduler.EntityScheduler
import io.papermc.paper.threadedregions.scheduler.GlobalRegionScheduler
import io.papermc.paper.threadedregions.scheduler.ScheduledTask
import net.kyori.adventure.text.Component
import org.bukkit.Location
import org.bukkit.Server
import org.bukkit.World
import org.bukkit.entity.Player
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.plugin.Plugin
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.util.UUID
import java.util.concurrent.CompletableFuture
import java.util.function.Consumer
import java.util.logging.Handler
import java.util.logging.LogRecord
import java.util.logging.Logger

class HoldingWorldListenerTest {
    private inline fun <reified T> proxy(crossinline answer: (String, Array<out Any?>?) -> Any?): T =
        Proxy.newProxyInstance(javaClass.classLoader, arrayOf(T::class.java)) { self, method, args ->
            when (method.name) {
                "equals" -> self === args!![0]
                "hashCode" -> System.identityHashCode(self)
                "toString" -> T::class.java.simpleName
                else -> answer(method.name, args)
            }
        } as T

    /** What the server does with a task on the player: runs it, retires it (Paper, player removed), or keeps it (Canvas). */
    private enum class Tasks { RUN, RETIRE, KEEP }

    private var tasks = Tasks.RUN
    private var scheduled = 0
    private val kept = mutableListOf<Pair<Consumer<ScheduledTask>, Runnable?>>()
    private val delayed = mutableListOf<Consumer<ScheduledTask>>()
    private var now = 0L
    private var online = true
    private var connected = true
    private val kicked = mutableListOf<String>()
    private val teleports = mutableListOf<Location>()
    private val warnings = mutableListOf<LogRecord>()
    private var eachSecond: (Player) -> Unit = {}

    private val logger = Logger.getAnonymousLogger().apply {
        useParentHandlers = false
        addHandler(
            object : Handler() {
                override fun publish(record: LogRecord) {
                    warnings += record
                }

                override fun flush() = Unit

                override fun close() = Unit
            },
        )
    }

    private val task = proxy<ScheduledTask> { name, _ -> error("called ScheduledTask.$name") }

    private val scheduler = proxy<EntityScheduler> { name, args ->
        when (name) {
            "run" -> {
                scheduled++
                @Suppress("UNCHECKED_CAST")
                val run = args!![1] as Consumer<ScheduledTask>
                when (tasks) {
                    Tasks.RUN -> run.accept(task)
                    Tasks.RETIRE -> (args[2] as Runnable?)?.run()
                    Tasks.KEEP -> kept += run to args[2] as Runnable?
                }
                task
            }
            else -> error("called EntityScheduler.$name")
        }
    }

    private val global = proxy<GlobalRegionScheduler> { name, args ->
        when (name) {
            "runDelayed" -> {
                @Suppress("UNCHECKED_CAST")
                delayed += args!![1] as Consumer<ScheduledTask>
                task
            }
            else -> error("called GlobalRegionScheduler.$name")
        }
    }

    private val arena = proxy<World> { name, _ ->
        when (name) {
            "getName" -> "arena"
            else -> error("called World.$name")
        }
    }

    private val player: Player = proxy { name, args ->
        when (name) {
            "getUniqueId" -> ALICE
            "getName" -> "alice"
            "getScheduler" -> scheduler
            "getWorld" -> arena
            "isConnected" -> connected
            "kick" -> kicked += "alice"
            "teleportAsync" -> {
                teleports += args!![0] as Location
                CompletableFuture.completedFuture(true)
            }
            else -> error("called Player.$name")
        }
    }

    private val server = proxy<Server> { name, args ->
        when (name) {
            "getOnlinePlayers" -> if (online) listOf(player) else emptyList()
            "getPlayer" -> player.takeIf { online && args!![0] == ALICE }
            "getGlobalRegionScheduler" -> global
            else -> error("called Server.$name")
        }
    }

    private val plugin = proxy<Plugin> { name, _ ->
        when (name) {
            "getServer" -> server
            "getLogger" -> logger
            else -> error("called Plugin.$name")
        }
    }

    private val spawn = Location(null, 0.5, 64.0, 0.5)
    private val holding = HoldingWorld("world") { spawn }

    private val wayOut = WayOut { now }

    private val listener = HoldingWorldListener(
        plugin,
        holding,
        wayOut,
        seated = { false },
        somewhereToGo = { true },
        log = {},
        eachSecond = { eachSecond(it) },
    )

    private fun runDelayed() {
        val due = delayed.toList()
        delayed.clear()
        due.forEach { it.accept(task) }
    }

    @Test
    fun `a player without a seat is kicked after the grace time`() {
        listener.everySecond()
        now += WayOut.GRACE_MILLIS
        listener.everySecond()

        assertEquals(listOf("alice"), kicked)
    }

    @Test
    fun `a check of what the player sees that throws is logged once and the player is kicked all the same`() {
        eachSecond = { throw NoSuchElementException("Key $ALICE is missing in the map.") }

        listener.everySecond()
        now += WayOut.GRACE_MILLIS
        listener.everySecond()

        assertEquals(listOf("alice"), kicked)
        assertEquals(1, warnings.size, "warnings: ${warnings.map { it.message }}")
    }

    @Test
    fun `a player the server has taken out of the world, its tasks retired, is kicked all the same`() {
        tasks = Tasks.RETIRE

        listener.everySecond()
        now += WayOut.GRACE_MILLIS
        listener.everySecond()

        assertEquals(listOf("alice"), kicked)
    }

    @Test
    fun `a player whose tasks the server keeps until they are back is kicked from the global region, with one task waiting`() {
        tasks = Tasks.KEEP

        listener.everySecond()
        now += 1_000
        listener.everySecond()
        now += WayOut.GRACE_MILLIS
        listener.everySecond()

        assertEquals(listOf("alice"), kicked)
        assertEquals(1, scheduled, "a task was added each second while the first waited")

        var checked = 0
        eachSecond = { checked++ }
        tasks = Tasks.RUN
        kept.single().first.accept(task)
        listener.everySecond()
        assertEquals(2, checked, "the kept task and the next second's both run on the player")
        assertEquals(2, scheduled)
    }

    @Test
    fun `a task the server retires at the quit leaves nothing for the next session's way out`() {
        tasks = Tasks.KEEP
        connected = false
        listener.onQuit(PlayerQuitEvent(player, null as Component?, PlayerQuitEvent.QuitReason.DISCONNECTED))
        listener.everySecond()
        kept.single().second!!.run()

        now += WayOut.GRACE_MILLIS
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = true), "the next session was counted from the quit")
    }

    @Test
    fun `a send to the holding world that finds the player taken out of the world is tried again a second later`() {
        tasks = Tasks.RETIRE
        holding.send(plugin, player)
        assertEquals(emptyList<Location>(), teleports)

        tasks = Tasks.RUN
        runDelayed()
        assertEquals(listOf(spawn), teleports)
        assertEquals(emptyList<Consumer<ScheduledTask>>(), delayed)
    }

    @Test
    fun `a send whose player has quit is not tried again`() {
        tasks = Tasks.RETIRE
        holding.send(plugin, player)
        online = false
        runDelayed()

        assertEquals(emptyList<Location>(), teleports)
        assertEquals(emptyList<Consumer<ScheduledTask>>(), delayed)
        assertEquals(1, scheduled)
    }

    private companion object {
        val ALICE: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000a")
    }
}
