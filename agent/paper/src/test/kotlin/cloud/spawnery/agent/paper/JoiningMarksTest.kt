package cloud.spawnery.agent.paper

import com.destroystokyo.paper.profile.PlayerProfile
import io.papermc.paper.connection.PlayerConfigurationConnection
import io.papermc.paper.event.player.AsyncPlayerSpawnLocationEvent
import org.bukkit.Location
import org.bukkit.World
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.util.concurrent.CopyOnWriteArrayList
import java.util.logging.Handler
import java.util.logging.LogRecord
import java.util.logging.Logger

class FakeJoiningServer {
    val levels = mutableListOf<FakeJoiningLevel>()

    fun getAllLevels(): Iterable<FakeJoiningLevel> = levels
}

class FakeUnloadTicket(var present: Boolean = false) {
    fun isPresent(): Boolean = present
}

class FakeJoiningLevel(private val server: FakeJoiningServer) {
    @JvmField
    val `canvas$joiningPlayers` = CopyOnWriteArrayList<String>()

    @JvmField
    val `canvas$unloadTicket` = FakeUnloadTicket()

    var locks = 0

    init {
        server.levels += this
    }

    fun getServer(): FakeJoiningServer = server

    @JvmName("canvas\$obtainWorldStageLock")
    fun obtain() {
        locks++
    }

    @JvmName("canvas\$releaseWorldStageLock")
    fun release() {
        locks--
    }

    @JvmName("canvas\$incrementJoiningPlayers")
    fun increment(key: String) {
        `canvas$joiningPlayers`.add(key)
    }

    @JvmName("canvas\$decrementJoiningPlayers")
    fun decrement(key: String) {
        `canvas$joiningPlayers`.remove(key)
    }
}

// What reflection needs of a CraftWorld: a World whose class has getHandle.
class HandleWorld(private val level: Any, unused: World) : World by unused {
    fun getHandle(): Any = level
}

class JoiningMarksTest {
    private val records = mutableListOf<LogRecord>()
    private val marks = JoiningMarks(
        WarnOnce(
            Logger.getAnonymousLogger().apply {
                useParentHandlers = false
                addHandler(object : Handler() {
                    override fun publish(record: LogRecord) {
                        records += record
                    }

                    override fun flush() {}

                    override fun close() {}
                })
            },
        ),
    )

    private val server = FakeJoiningServer()
    private val main = FakeJoiningLevel(server)
    private val arena = FakeJoiningLevel(server)
    private val nether = FakeJoiningLevel(server)

    private val unusedWorld = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(World::class.java)) { _, method, _ ->
        error("called World.${method.name}")
    } as World
    private val mainWorld = HandleWorld(main, unusedWorld)

    @Test
    fun `a mark left in the world the saved data names moves to the world of the spawn`() {
        arena.`canvas$joiningPlayers` += listOf("skyduel_fan", "other")

        assertTrue(marks.moveTo("skyduel_fan", mainWorld))

        assertEquals(listOf("skyduel_fan"), main.`canvas$joiningPlayers`)
        assertEquals(listOf("other"), arena.`canvas$joiningPlayers`)
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `every mark of the name in another world goes, and the spawn's world holds one`() {
        arena.`canvas$joiningPlayers` += listOf("skyduel_fan", "skyduel_fan")
        nether.`canvas$joiningPlayers` += "skyduel_fan"
        main.`canvas$joiningPlayers` += "skyduel_fan"

        assertTrue(marks.moveTo("skyduel_fan", mainWorld))

        assertEquals(listOf("skyduel_fan"), main.`canvas$joiningPlayers`)
        assertEquals(emptyList<String>(), arena.`canvas$joiningPlayers`)
        assertEquals(emptyList<String>(), nether.`canvas$joiningPlayers`)
    }

    @Test
    fun `a spawn in the world Canvas marked moves nothing`() {
        main.`canvas$joiningPlayers` += "skyduel_fan"

        assertFalse(marks.moveTo("skyduel_fan", mainWorld))

        assertEquals(listOf("skyduel_fan"), main.`canvas$joiningPlayers`)
    }

    @Test
    fun `a spawn in a world Canvas is unloading leaves the marks where they are`() {
        arena.`canvas$joiningPlayers` += "skyduel_fan"
        main.`canvas$unloadTicket`.present = true

        assertFalse(marks.moveTo("skyduel_fan", mainWorld))

        assertEquals(emptyList<String>(), main.`canvas$joiningPlayers`)
        assertEquals(listOf("skyduel_fan"), arena.`canvas$joiningPlayers`)
        assertEquals(0, main.locks, "the stage lock is released")
    }

    @Test
    fun `a server without Canvas's joining marks moves nothing and says so once`() {
        assertFalse(marks.moveTo("a", unusedWorld))
        assertFalse(marks.moveTo("b", unusedWorld))

        assertEquals(1, records.size)
    }

    @Test
    fun `the listener moves the marks to the world of the spawn the event ends with`() {
        arena.`canvas$joiningPlayers` += "skyduel_fan"

        SpawnMarksListener(marks).onSpawnLocation(
            AsyncPlayerSpawnLocationEvent(connection("skyduel_fan"), Location(mainWorld, 0.5, 65.0, 0.5), false),
        )

        assertEquals(listOf("skyduel_fan"), main.`canvas$joiningPlayers`)
        assertEquals(emptyList<String>(), arena.`canvas$joiningPlayers`)
    }

    private fun connection(name: String): PlayerConfigurationConnection {
        val profile = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(PlayerProfile::class.java)) { _, method, _ ->
            if (method.name == "getName") name else error("called PlayerProfile.${method.name}")
        }
        return Proxy.newProxyInstance(javaClass.classLoader, arrayOf(PlayerConfigurationConnection::class.java)) { _, method, _ ->
            if (method.name == "getProfile") profile else error("called PlayerConfigurationConnection.${method.name}")
        } as PlayerConfigurationConnection
    }
}
