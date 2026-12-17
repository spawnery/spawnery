package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.logging.Handler
import java.util.logging.LogRecord
import java.util.logging.Logger

class FakeChunk(var unsaved: Boolean = true) {
    fun tryMarkSaved(): Boolean = unsaved.also { unsaved = false }
}

open class FakeFullChunk {
    fun tryMarkSaved(): Boolean = error("a full chunk was marked off its region")
}

class FakeFullChunkKind : FakeFullChunk()

class FakeChunkHolder(private val chunk: Any?) {
    fun getCurrentChunk(): Any? = chunk
}

class FakeHolderManager(private val holders: List<FakeChunkHolder>) {
    fun getChunkHolders(): List<FakeChunkHolder> = holders
}

class FakeChunkTaskScheduler(@JvmField val chunkHolderManager: FakeHolderManager)

class FakeServerLevel(private val scheduler: FakeChunkTaskScheduler) {
    @JvmName("moonrise\$getChunkTaskScheduler")
    fun scheduler(): FakeChunkTaskScheduler = scheduler
}

class FakeCraftWorld(private val level: FakeServerLevel) {
    fun getHandle(): FakeServerLevel = level
}

class UnfinishedChunksTest {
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
    private val chunks = UnfinishedChunks(failures, FakeFullChunk::class.java.name)

    private fun worldHolding(vararg held: Any?) =
        FakeCraftWorld(FakeServerLevel(FakeChunkTaskScheduler(FakeHolderManager(held.map(::FakeChunkHolder)))))

    @Test
    fun `the unsaved flag of every chunk below full status is cleared`() {
        val flagged = FakeChunk()
        val clean = FakeChunk(unsaved = false)

        assertEquals(1, chunks.markSaved(worldHolding(flagged, null, clean, FakeFullChunk()), "w"))

        assertFalse(flagged.unsaved)
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `a chunk whose class extends the full chunk's is left alone`() {
        val flagged = FakeChunk()

        assertEquals(1, chunks.markSaved(worldHolding(FakeFullChunkKind(), flagged), "w"))

        assertFalse(flagged.unsaved)
        assertEquals(emptyList<LogRecord>(), records)
    }

    @Test
    fun `a full chunk class the server cannot load clears nothing and says so once`() {
        val flagged = FakeChunk()
        val unknown = UnfinishedChunks(failures, "net.minecraft.world.level.chunk.NoSuchChunk")

        assertEquals(0, unknown.markSaved(worldHolding(flagged), "w1"))
        assertEquals(0, unknown.markSaved(worldHolding(flagged), "w2"))

        assertTrue(flagged.unsaved)
        assertEquals(1, records.size)
    }

    @Test
    fun `a server without Moonrise's chunk holders clears nothing and says so once`() {
        assertEquals(0, chunks.markSaved(Any(), "w1"))
        assertEquals(0, chunks.markSaved(Any(), "w2"))

        assertEquals(1, records.size)
        assertTrue(records[0].message.contains("w1"), records[0].message)
    }
}
