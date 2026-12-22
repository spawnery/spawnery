package cloud.spawnery.agent

import com.sun.management.GarbageCollectorMXBean
import java.lang.management.ManagementFactory
import java.lang.management.MemoryType
import java.lang.management.MemoryUsage

/** Heap in use and its maximum, in bytes. */
fun heapNow(runtime: Runtime = Runtime.getRuntime()): Pair<Long, Long> =
    (runtime.totalMemory() - runtime.freeMemory()) to runtime.maxMemory()

/**
 * Heap free after the latest garbage collection, in bytes. What was allocated
 * since is mostly garbage, and a quiet server may not collect it for hours.
 */
fun heapFreeAfterCollection(): Long {
    val (used, max) = heapNow()
    return max - (usedAfter(collections()) ?: used)
}

/** The end of a collection, and what every heap pool held then. */
internal class Collection(val end: Long, val heap: Map<String, MemoryUsage>)

internal fun usedAfter(collections: List<Collection>): Long? =
    collections.maxByOrNull { it.end }?.heap?.values?.sumOf { it.used }

private fun collections(): List<Collection> {
    val heapPools = ManagementFactory.getMemoryPoolMXBeans().filter { it.type == MemoryType.HEAP }.map { it.name }.toSet()
    return ManagementFactory.getPlatformMXBeans(GarbageCollectorMXBean::class.java)
        .mapNotNull { it.lastGcInfo }
        .map { Collection(it.endTime, it.memoryUsageAfterGc.filterKeys(heapPools::contains)) }
}
