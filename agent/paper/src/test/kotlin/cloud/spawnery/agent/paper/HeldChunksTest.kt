package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.logging.Handler
import java.util.logging.LogRecord
import java.util.logging.Logger

class FakeChunk(var unsaved: Boolean = true) {
    fun tryMarkSaved(): Boolean = unsaved.also { unsaved = false }
}

open class FakeLevelChunk(var unsaved: Boolean = true, private val onRegion: Boolean = true) {
    fun tryMarkSaved(): Boolean {
        check(onRegion) { "a level chunk was marked off its region" }
        return unsaved.also { unsaved = false }
    }
}

class FakeLevelChunkKind : FakeLevelChunk()

class FakeChunkHolder(private val chunk: Any?, @JvmField val chunkX: Int = 0, @JvmField val chunkZ: Int = 0) {
    fun getCurrentChunk(): Any? = chunk
}

class FakeHolderManager(private val holders: List<FakeChunkHolder>) {
    fun getChunkHolders(): List<FakeChunkHolder> = holders

    fun getChunkHolder(x: Int, z: Int): FakeChunkHolder? = holders.find { it.chunkX == x && it.chunkZ == z }
}

class FakeChunkTaskScheduler(@JvmField val chunkHolderManager: FakeHolderManager)

class FakeServerLevel(private val scheduler: FakeChunkTaskScheduler) {
    @JvmName("moonrise\$getChunkTaskScheduler")
    fun scheduler(): FakeChunkTaskScheduler = scheduler
}

class FakeCraftWorld(private val level: FakeServerLevel) {
    fun getHandle(): FakeServerLevel = level
}

class HeldChunksTest {
    private val records = mutableListOf<LogRecord>()
    private val failures = WarnOnce(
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
    )
    private val chunks = HeldChunks(failures, FakeLevelChunk::class.java.name)

    private fun worldHolding(vararg held: FakeChunkHolder) =
        FakeCraftWorld(FakeServerLevel(FakeChunkTaskScheduler(FakeHolderManager(held.toList()))))

    @Test
    fun `the flag of every chunk short of a level chunk is cleared off the regions`() {
        val flagged = FakeChunk()
        val clean = FakeChunk(unsaved = false)
        val level = FakeLevelChunk(onRegion = false)

        val world = worldHolding(FakeChunkHolder(flagged), FakeChunkHolder(null), FakeChunkHolder(clean), FakeChunkHolder(level))
        assertEquals(1, chunks.markSaved(world, "w"))

        assertFalse(flagged.unsaved)
        assertTrue(level.unsaved)
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `every level chunk the world holds is listed, full or not`() {
        val world = worldHolding(
            FakeChunkHolder(FakeLevelChunk(), 0, 0),
            FakeChunkHolder(FakeChunk(), 1, 0),
            FakeChunkHolder(FakeLevelChunk(unsaved = false), 2, -1),
            FakeChunkHolder(FakeLevelChunkKind(), -3, 4),
            FakeChunkHolder(null, 5, 5),
        )

        assertEquals(listOf(0 to 0, 2 to -1, -3 to 4), chunks.levelChunks(world, "w"))
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `a level chunk's flag is cleared at its position, on its region`() {
        val level = FakeLevelChunk()
        val other = FakeLevelChunk()
        val world = worldHolding(FakeChunkHolder(level, 2, -1), FakeChunkHolder(other, 0, 0))

        assertTrue(chunks.markSaved(world, 2, -1))
        assertFalse(chunks.markSaved(world, 2, -1), "already clear")
        assertFalse(chunks.markSaved(world, 7, 7), "nothing held there")

        assertFalse(level.unsaved)
        assertTrue(other.unsaved)
    }

    @Test
    fun `a level chunk class the server cannot load lists nothing and says so once`() {
        val flagged = FakeChunk()
        val unknown = HeldChunks(failures, "net.minecraft.world.level.chunk.NoSuchChunk")

        assertNull(unknown.levelChunks(worldHolding(FakeChunkHolder(flagged)), "w1"))
        assertEquals(0, unknown.markSaved(worldHolding(FakeChunkHolder(flagged)), "w2"))

        assertTrue(flagged.unsaved)
        assertEquals(1, records.size)
    }

    @Test
    fun `a server without Moonrise's chunk holders clears nothing and says so once`() {
        assertNull(chunks.levelChunks(Any(), "w1"))
        assertEquals(0, chunks.markSaved(Any(), "w2"))

        assertEquals(1, records.size)
        assertTrue(records[0].message.contains("w1"), records[0].message)
    }
}
