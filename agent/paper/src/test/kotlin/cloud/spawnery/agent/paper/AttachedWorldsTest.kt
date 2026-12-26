package cloud.spawnery.agent.paper

import cloud.spawnery.agent.api.AttachedWorld
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertSame
import org.junit.jupiter.api.Assertions.assertThrows
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.CompletionException
import java.util.concurrent.CompletionStage
import java.util.concurrent.Executor

/** Everything runs on the test's thread; [node] acts as the node agent whenever the agent sleeps. */
class AttachedWorldsTest {
    @TempDir
    lateinit var root: Path

    private var now = 0L
    private var node: () -> Unit = {}
    private val worlds by lazy {
        AttachedWorlds(root, clock = { now }, sleep = { now += it; node() }, pool = Executor(Runnable::run))
    }

    private val want get() = root.resolve("want/k")
    private val dir get() = root.resolve("worlds/k")
    private val control get() = dir.resolve(".spawnery-worldsync")

    @BeforeEach
    fun volume() {
        for (name in listOf("want", "worlds", "refused")) Files.createDirectory(root.resolve(name))
    }

    private fun serve() {
        Files.createDirectories(control)
        Files.writeString(control.resolve("ready"), Files.readString(want))
    }

    private fun attached(): AttachedWorld {
        node = ::serve
        return worlds.attach("k").toCompletableFuture().join().also { node = {} }
    }

    private fun failure(stage: CompletionStage<*>): String {
        val thrown = assertThrows(CompletionException::class.java) { stage.toCompletableFuture().join() }
        assertTrue(thrown.cause is IllegalStateException, "${thrown.cause}")
        return thrown.cause!!.message!!
    }

    @Test
    fun `an attached world is the directory the node agent made ready`() {
        val world = attached()
        assertEquals("k", world.key())
        assertEquals(dir, world.directory())
        assertEquals(listOf(want), Files.list(want.parent).use { it.toList() })
    }

    @Test
    fun `a server whose group attaches nothing refuses`() {
        assertTrue(failure(AttachedWorlds(null).attach("k")).startsWith("REFUSED: "))
    }

    @Test
    fun `a key that is no name writes nothing`() {
        for (key in listOf("", "..", "../k", "a/b", "K", "-k", "k-", "k.tmp", "a".repeat(64), "k\n")) {
            assertTrue(failure(worlds.attach(key)).startsWith("REFUSED: "), key)
        }
        assertEquals(0, Files.list(want.parent).use { it.count() })
    }

    @Test
    fun `the node agent's refusal is the failure and frees the key`() {
        node = {
            if (Files.exists(want)) Files.writeString(root.resolve("refused/k"), Files.readString(want) + " UNAVAILABLE: held by node b")
        }
        assertEquals("UNAVAILABLE: held by node b", failure(worlds.attach("k")))
        assertFalse(Files.exists(want))
        attached()
    }

    @Test
    fun `what an earlier attempt left does not answer a new one`() {
        Files.createDirectories(control)
        Files.writeString(control.resolve("ready"), "earlier")
        Files.writeString(control.resolve("failed"), "earlier")
        Files.writeString(root.resolve("refused/k"), "earlier UNAVAILABLE: x")
        node = {
            if (now >= 1_000) {
                Files.deleteIfExists(control.resolve("failed"))
                serve()
            }
        }
        assertEquals("k", worlds.attach("k").toCompletableFuture().join().key())
        assertTrue(now >= 1_000)
    }

    @Test
    fun `a failed download is unavailable`() {
        node = {
            Files.createDirectories(control)
            Files.writeString(control.resolve("failed"), "get packs/x: 503")
        }
        assertEquals("UNAVAILABLE: get packs/x: 503", failure(worlds.attach("k")))
        assertFalse(Files.exists(want))
    }

    @Test
    fun `an attach nobody answers gives up and asks for nothing more`() {
        assertTrue(failure(worlds.attach("k")).startsWith("UNAVAILABLE: "))
        assertFalse(Files.exists(want))
    }

    @Test
    fun `a world is attached once at a time`() {
        val world = attached()
        assertTrue(failure(worlds.attach("k")).startsWith("UNAVAILABLE: "))
        assertTrue(Files.exists(want))
        node = { dir.toFile().deleteRecursively() }
        world.detach().toCompletableFuture().join()
        attached()
    }

    @Test
    fun `a snapshot waits for the answer to its own request`() {
        val world = attached()
        node = {
            val request = control.resolve("snapshot.request")
            if (Files.exists(request)) Files.copy(request, control.resolve("snapshot.done"), java.nio.file.StandardCopyOption.REPLACE_EXISTING)
        }
        world.snapshot().toCompletableFuture().join()
        assertEquals("1", Files.readString(control.resolve("snapshot.done")))
        world.snapshot().toCompletableFuture().join()
        assertEquals("2", Files.readString(control.resolve("snapshot.done")))
    }

    @Test
    fun `a snapshot fails with the node agent's reason and when nobody answers`() {
        val world = attached()
        assertTrue(failure(world.snapshot()).startsWith("UNAVAILABLE: no answer"))
        node = { Files.writeString(control.resolve("snapshot.done"), "failed 2 the lease is lost") }
        assertEquals("UNAVAILABLE: the lease is lost", failure(world.snapshot()))
    }

    @Test
    fun `a snapshot of a lost world fails without a request`() {
        val world = attached()
        Files.writeString(control.resolve("failed"), "the lease is lost")
        val start = now
        assertEquals("UNAVAILABLE: the lease is lost", failure(world.snapshot()))
        assertEquals(start, now)
        assertFalse(Files.exists(control.resolve("snapshot.request")))
    }

    @Test
    fun `detach ends when the directory is gone, however long that takes`() {
        val world = attached()
        val start = now
        node = {
            assertFalse(Files.exists(want))
            if (now - start > 3_600_000) dir.toFile().deleteRecursively()
        }
        val stage = world.detach()
        stage.toCompletableFuture().join()
        assertTrue(now - start > 3_600_000)
        assertSame(stage, world.detach())
        assertTrue(failure(world.snapshot()).startsWith("UNAVAILABLE: "))
    }

    @Test
    fun `detach of a lost world fails and still lets go of it`() {
        val world = attached()
        Files.writeString(control.resolve("failed"), "the lease is lost")
        assertEquals("UNAVAILABLE: the lease is lost", failure(world.detach()))
        assertFalse(Files.exists(want))
    }

    @Test
    fun `detach lets go of a world whose state cannot be read`() {
        val world = attached()
        Files.createDirectory(control.resolve("failed"))
        assertTrue(failure(world.detach()).startsWith("UNAVAILABLE: "))
        assertFalse(Files.exists(want))
    }

    @Test
    fun `a world lost during the detach fails it`() {
        val world = attached()
        node = { Files.writeString(control.resolve("failed"), "the lease is lost") }
        assertEquals("UNAVAILABLE: the lease is lost", failure(world.detach()))
    }

    @Test
    fun `clear gives up what an earlier run asked for`() {
        Files.writeString(want, "earlier")
        worlds.clear()
        assertFalse(Files.exists(want))
        AttachedWorlds(null).clear()
    }
}
