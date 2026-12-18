package cloud.spawnery.agent.paper

import io.papermc.paper.threadedregions.scheduler.EntityScheduler
import io.papermc.paper.threadedregions.scheduler.ScheduledTask
import org.bukkit.Location
import org.bukkit.Server
import org.bukkit.entity.Player
import org.bukkit.plugin.Plugin
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.util.UUID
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

    private var now = 0L
    private val kicked = mutableListOf<String>()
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
                @Suppress("UNCHECKED_CAST")
                (args!![1] as Consumer<ScheduledTask>).accept(task)
                task
            }
            else -> error("called EntityScheduler.$name")
        }
    }

    private val player: Player = proxy { name, _ ->
        when (name) {
            "getUniqueId" -> ALICE
            "getName" -> "alice"
            "getScheduler" -> scheduler
            "kick" -> kicked += "alice"
            else -> error("called Player.$name")
        }
    }

    private val server = proxy<Server> { name, _ ->
        when (name) {
            "getOnlinePlayers" -> listOf(player)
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

    private val listener = HoldingWorldListener(
        plugin,
        HoldingWorld("world") { Location(null, 0.5, 64.0, 0.5) },
        WayOut { now },
        seated = { false },
        somewhereToGo = { true },
        log = {},
        eachSecond = { eachSecond(it) },
    )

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

    private companion object {
        val ALICE: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000a")
    }
}
