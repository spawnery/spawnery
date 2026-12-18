package cloud.spawnery.agent.paper

import org.bukkit.Server
import org.bukkit.World
import org.bukkit.plugin.Plugin
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertInstanceOf
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.util.logging.Handler
import java.util.logging.Level
import java.util.logging.LogRecord
import java.util.logging.Logger

class PlatformsTest {
    private val server = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(Server::class.java)) { _, method, _ ->
        error("the platform choice called Server.${method.name}")
    } as Server

    private val records = mutableListOf<LogRecord>()
    private val logger = Logger.getAnonymousLogger().apply {
        useParentHandlers = false
        addHandler(object : Handler() {
            override fun publish(record: LogRecord) {
                records += record
            }

            override fun flush() {}

            override fun close() {}
        })
    }

    private val plugin = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(Plugin::class.java)) { _, method, _ ->
        when (method.name) {
            "getServer" -> server
            "getLogger" -> logger
            else -> error("the platform choice called Plugin.${method.name}")
        }
    } as Plugin

    private val withoutCanvas = object : ClassLoader(javaClass.classLoader) {
        override fun loadClass(name: String, resolve: Boolean): Class<*> {
            if (name == Platforms.CANVAS_MARKER) throw ClassNotFoundException(name)
            return super.loadClass(name, resolve)
        }
    }

    private val world = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(World::class.java)) { _, method, _ ->
        if (method.name == "getName") "0b6c1d2e-0000-4000-8000-000000000001_skyduel" else error("called World.${method.name}")
    } as World

    private fun unloading(unload: () -> Boolean): Server =
        Proxy.newProxyInstance(javaClass.classLoader, arrayOf(Server::class.java)) { _, method, args ->
            check(method.name == "unloadWorld" && args[0] === world && args[1] == false) { "called Server.${method.name}" }
            unload()
        } as Server

    private fun answersOf(platform: ServerPlatform): List<WorldUnload> {
        val answers = mutableListOf<WorldUnload>()
        platform.unloadWorld(world) { answers += it }
        return answers
    }

    private fun unloadOnPaper(unload: () -> Boolean) = answersOf(PaperPlatform(unloading(unload), logger))

    @Test
    fun `without the Canvas marker the platform is Paper's`() {
        assertInstanceOf(PaperPlatform::class.java, Platforms.detect(plugin, withoutCanvas))
    }

    @Test
    fun `Paper answers before the unload returns`() {
        assertEquals(listOf(WorldUnload.UNLOADED), unloadOnPaper({ true }))
        assertEquals(listOf(WorldUnload.REFUSED), unloadOnPaper({ false }))
        assertEquals(listOf(WorldUnload.STOPPED), unloadOnPaper({ throw UnsupportedOperationException("Unsupported in region threading") }))
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `an exception from Paper's unload is a refusal, logged once per world`() {
        val platform = PaperPlatform(unloading { throw IllegalStateException("broken") }, logger)
        assertEquals(listOf(WorldUnload.REFUSED), answersOf(platform))
        assertEquals(listOf(WorldUnload.REFUSED), answersOf(platform))
        assertEquals(1, records.size)
        assertEquals(Level.WARNING, records[0].level)
        assertTrue(records[0].message.contains(world.name), records[0].message)
        assertInstanceOf(IllegalStateException::class.java, records[0].thrown)
    }

    @Test
    fun `an exception from Canvas's unload call is a refusal`() {
        val answers = mutableListOf<WorldUnload>()
        containUnload(world, WarnOnce(logger), { answers += it }) { throw IllegalStateException("Cannot unload off global tick") }
        assertEquals(listOf(WorldUnload.REFUSED), answers)
        assertEquals(1, records.size)
    }

    @Test
    fun `an exception after the answer is logged, not passed on`() {
        val answers = mutableListOf<WorldUnload>()
        val thrown = IllegalStateException("after the answer")
        containUnload(world, WarnOnce(logger), { answers += it }) { answer ->
            answer { WorldUnload.UNLOADED }
            throw thrown
        }
        assertEquals(listOf(WorldUnload.UNLOADED), answers)
        assertEquals(listOf(thrown), records.map { it.thrown })
    }

    @Test
    fun `an answer that arrives after a refusal is dropped`() {
        val answers = mutableListOf<WorldUnload>()
        var late: ((() -> WorldUnload) -> Unit)? = null
        containUnload(world, WarnOnce(logger), { answers += it }) { answer ->
            late = answer
            throw IllegalStateException("thrown after scheduling the callback")
        }
        late!! { WorldUnload.UNLOADED }
        assertEquals(listOf(WorldUnload.REFUSED), answers)
    }

    @Test
    fun `a failure while working out a later answer is a refusal`() {
        val answers = mutableListOf<WorldUnload>()
        var late: ((() -> WorldUnload) -> Unit)? = null
        containUnload(world, WarnOnce(logger), { answers += it }) { answer -> late = answer }
        assertEquals(emptyList<WorldUnload>(), answers)
        late!! { throw NullPointerException("no result") }
        assertEquals(listOf(WorldUnload.REFUSED), answers)
        assertEquals(1, records.size)
    }

    @Test
    fun `an exception from a later done stays on its thread, logged`() {
        var late: ((() -> WorldUnload) -> Unit)? = null
        containUnload(world, WarnOnce(logger), { throw IllegalArgumentException("the caller's") }) { answer -> late = answer }
        late!! { WorldUnload.UNLOADED }
        assertEquals(1, records.size)
        assertInstanceOf(IllegalArgumentException::class.java, records[0].thrown)
    }

    @Test
    fun `an exception from done on Paper is logged, not passed on`() {
        val platform = PaperPlatform(unloading { true }, logger)
        platform.unloadWorld(world) { throw IllegalArgumentException("the caller's") }
        assertEquals(1, records.size)
        assertInstanceOf(IllegalArgumentException::class.java, records[0].thrown)
    }

    private val onRegion = mutableListOf<Pair<Pair<Int, Int>, () -> Unit>>()
    private val onGlobal = mutableListOf<() -> Unit>()
    private val steps = mutableListOf<String>()

    private fun unloadDiscarding(
        chunks: List<Pair<Int, Int>>,
        discard: (Int, Int) -> Unit = { x, z -> steps += "discard $x,$z" },
        global: (() -> Unit) -> Unit = { onGlobal += it },
        unload: () -> WorldUnload = { WorldUnload.UNLOADED },
    ): List<WorldUnload> {
        val answers = mutableListOf<WorldUnload>()
        val failures = WarnOnce(logger)
        containUnload(world, failures, { answers += it }) { answer ->
            discardThenUnload(world.name, chunks, failures, answer, { x, z, task -> onRegion += (x to z) to task }, global, discard) {
                steps += "unload"
                val result = unload()
                answer { result }
            }
        }
        return answers
    }

    @Test
    fun `the loaded chunks are discarded on their regions before the unload starts on the global tick`() {
        val answers = unloadDiscarding(listOf(0 to 0, 1 to -1))
        assertEquals(listOf(0 to 0, 1 to -1), onRegion.map { it.first })
        assertEquals(emptyList<String>(), steps)

        onRegion[1].second()
        assertEquals(emptyList<() -> Unit>(), onGlobal)
        onRegion[0].second()
        assertEquals(1, onGlobal.size)
        assertEquals(emptyList<WorldUnload>(), answers)

        onGlobal.single()()
        assertEquals(listOf("discard 1,-1", "discard 0,0", "unload"), steps)
        assertEquals(listOf(WorldUnload.UNLOADED), answers)
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `a world holding no loaded chunk unloads at once`() {
        val answers = unloadDiscarding(emptyList(), global = { error("the unload waited for the global tick") })
        assertEquals(listOf("unload"), steps)
        assertEquals(listOf(WorldUnload.UNLOADED), answers)
    }

    @Test
    fun `a failed discard is logged once and the unload goes ahead`() {
        val answers = unloadDiscarding(listOf(0 to 0, 0 to 1), discard = { _, _ -> throw IllegalStateException("Cannot unload chunk asynchronously") })
        onRegion.forEach { it.second() }
        onGlobal.single()()
        assertEquals(listOf("unload"), steps)
        assertEquals(listOf(WorldUnload.UNLOADED), answers)
        assertEquals(1, records.size)
        assertTrue(records[0].message.contains(world.name), records[0].message)
    }

    @Test
    fun `a failure of the unload on the later global tick is a refusal`() {
        val answers = unloadDiscarding(listOf(0 to 0), unload = { throw IllegalStateException("Can only unload worlds on global tick") })
        onRegion.single().second()
        onGlobal.single()()
        assertEquals(listOf(WorldUnload.REFUSED), answers)
        assertEquals(1, records.size)
    }

    @Test
    fun `a global scheduler that refuses the unload is a refusal`() {
        val answers = unloadDiscarding(listOf(0 to 0), global = { throw IllegalStateException("plugin disabled") })
        onRegion.single().second()
        assertEquals(listOf(WorldUnload.REFUSED), answers)
        assertEquals(listOf("discard 0,0"), steps)
    }

    private inner class FakeChunks(
        private val held: List<Pair<Int, Int>>?,
        private val loaded: Set<Pair<Int, Int>>,
        private val failUnload: Boolean = false,
        private val failMark: Boolean = false,
    ) : WorldChunks {
        override fun held() = held

        override fun loaded() = loaded.toList()

        override fun isLoaded(x: Int, z: Int) = (x to z) in loaded

        override fun unload(x: Int, z: Int) {
            check(!failUnload) { "Cannot unload chunk asynchronously" }
            steps += "unload $x,$z"
        }

        override fun markSaved(x: Int, z: Int) {
            check(!failMark) { "no chunk holder manager" }
            steps += "mark $x,$z"
        }

        override fun markRestSaved() {
            steps += "mark the rest"
        }
    }

    private fun unloadHolding(chunks: WorldChunks): List<WorldUnload> {
        val answers = mutableListOf<WorldUnload>()
        val failures = WarnOnce(logger)
        containUnload(world, failures, { answers += it }) { answer ->
            discardHeldThenUnload(world.name, chunks, failures, answer, { x, z, task -> onRegion += (x to z) to task }, { onGlobal += it }) {
                steps += "unload the world"
                answer { WorldUnload.UNLOADED }
            }
        }
        onRegion.forEach { it.second() }
        onGlobal.forEach { it() }
        return answers
    }

    @Test
    fun `every held level chunk is discarded on its region, a loaded one unloaded and any other marked saved`() {
        val answers = unloadHolding(FakeChunks(held = listOf(0 to 0, 1 to -1, 2 to 2), loaded = setOf(0 to 0, 5 to 5)))
        assertEquals(listOf(0 to 0, 1 to -1, 2 to 2), onRegion.map { it.first })
        assertEquals(listOf("unload 0,0", "mark 1,-1", "mark 2,2", "mark the rest", "unload the world"), steps)
        assertEquals(listOf(WorldUnload.UNLOADED), answers)
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `where the holders cannot be read, the loaded chunks are discarded`() {
        unloadHolding(FakeChunks(held = null, loaded = setOf(3 to 4)))
        assertEquals(listOf(3 to 4), onRegion.map { it.first })
        assertEquals(listOf("unload 3,4", "mark the rest", "unload the world"), steps)
    }

    @Test
    fun `a failure to mark a held chunk and one to unload a loaded chunk are each logged once`() {
        val answers = unloadHolding(FakeChunks(held = listOf(0 to 0, 0 to 1, 1 to 0, 1 to 1), loaded = setOf(1 to 0, 1 to 1), failUnload = true, failMark = true))
        assertEquals(listOf("mark the rest", "unload the world"), steps)
        assertEquals(listOf(WorldUnload.UNLOADED), answers)
        assertEquals(2, records.size)
        assertTrue(records.all { it.message.contains(world.name) }, records.map { it.message }.toString())
        assertEquals(setOf("no chunk holder manager", "Cannot unload chunk asynchronously"), records.map { it.thrown.message }.toSet())
    }

    @Test
    fun `a warning is given once per key, and the oldest key is forgotten past the capacity`() {
        val warnings = WarnOnce(logger, capacity = 2)
        for (key in listOf("a", "a", "b", "c", "c", "a", "c")) warnings.warn(key, key)
        assertEquals(listOf("a", "b", "c", "a"), records.map { it.message })
    }

    @Test
    fun `every Canvas unload result maps as measured`() {
        val expected = mapOf(
            "SUCCESS" to WorldUnload.UNLOADED,
            "FAIL_PLAYERS_JOINING" to WorldUnload.REFUSED,
            "FAIL_PLAYERS_PRESENT" to WorldUnload.REFUSED,
            "FAIL_ALREADY_UNLOADING" to WorldUnload.REFUSED,
            "FAIL_IS_OVERWORLD" to WorldUnload.STOPPED,
            "FAIL_UNLOAD_EVENT" to WorldUnload.REFUSED,
            "FAIL_IS_SHUTDOWN" to WorldUnload.STOPPED,
            "FAIL_UNKNOWN" to WorldUnload.REFUSED,
        )
        val unknown = WarnOnce(logger)
        assertEquals(expected, expected.keys.associateWith { canvasUnload(it, unknown) })
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `an unknown Canvas result is a refusal`() {
        val unknown = WarnOnce(logger)
        assertEquals(WorldUnload.REFUSED, canvasUnload("FAIL_SOMETHING_NEW", unknown))
        assertEquals(WorldUnload.REFUSED, canvasUnload("FAIL_SOMETHING_NEW", unknown))
        assertEquals(1, records.size)
        assertEquals(Level.WARNING, records[0].level)
        assertTrue(records[0].message.contains("FAIL_SOMETHING_NEW"), records[0].message)
    }
}
