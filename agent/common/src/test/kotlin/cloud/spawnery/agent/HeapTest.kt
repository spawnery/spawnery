package cloud.spawnery.agent

import java.lang.management.MemoryUsage
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertNull
import kotlin.test.assertTrue

class HeapTest {

    private fun used(bytes: Long) = MemoryUsage(0, bytes, bytes, -1)

    @Test
    fun `the latest collection counts, all its heap pools together`() {
        val young = Collection(20, mapOf("eden" to used(0), "old" to used(300)))
        val old = Collection(10, mapOf("eden" to used(50), "old" to used(900)))

        assertEquals(300L, usedAfter(listOf(old, young)))
    }

    @Test
    fun `without a collection there is nothing to go by`() {
        assertNull(usedAfter(emptyList()))
    }

    @Test
    fun `garbage since the latest collection does not count as used`() {
        System.gc()
        val before = heapFreeAfterCollection()
        var garbage: ByteArray? = ByteArray(8 shl 20)
        assertTrue(garbage!!.isNotEmpty())
        garbage = null

        assertTrue(before in 1..Runtime.getRuntime().maxMemory(), "free heap was $before")
        assertTrue(heapFreeAfterCollection() >= before - (4 shl 20), "garbage counted as used")
    }
}
