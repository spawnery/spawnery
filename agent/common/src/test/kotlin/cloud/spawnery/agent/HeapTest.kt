package cloud.spawnery.agent

import java.lang.management.MemoryUsage
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue

class HeapTest {

    private fun used(bytes: Long) = MemoryUsage(0, bytes, bytes, -1)

    @Test
    fun `the latest collection counts, all its heap pools together`() {
        val young = Collection(20, mapOf("eden" to used(0), "old" to used(300)))
        val old = Collection(10, mapOf("eden" to used(50), "old" to used(900)))

        val heap = collectedHeap(listOf(old, young), now = 450L to 1000L, uptimeMillis = 25)

        assertEquals(700L, heap.free)
        assertEquals(150L, heap.allocatedSince)
        assertEquals(5L, heap.millisAgo)
    }

    @Test
    fun `without a collection everything allocated counts as used`() {
        val heap = collectedHeap(emptyList(), now = 450L to 1000L, uptimeMillis = 25)

        assertEquals(550L, heap.free)
        assertEquals(0L, heap.allocatedSince)
    }

    @Test
    fun `garbage since the latest collection does not count as used`() {
        System.gc()
        val before = collectedHeap()
        var garbage: ByteArray? = ByteArray(8 shl 20)
        assertTrue(garbage!!.isNotEmpty())
        garbage = null
        val after = collectedHeap()

        assertTrue(before.free in 1..Runtime.getRuntime().maxMemory(), "free heap was ${before.free}")
        assertTrue(after.free >= before.free - (4 shl 20), "garbage counted as used")
        assertTrue(after.millisAgo in 0..60_000, "the collection was ${after.millisAgo} ms ago")
    }
}
