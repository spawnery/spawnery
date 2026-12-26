package cloud.spawnery.agent

import com.sun.management.GarbageCollectorMXBean
import java.lang.management.ManagementFactory
import java.lang.management.MemoryType
import java.lang.management.MemoryUsage

/** Heap in use and its maximum, in bytes. */
fun heapNow(runtime: Runtime = Runtime.getRuntime()): Pair<Long, Long> =
    (runtime.totalMemory() - runtime.freeMemory()) to runtime.maxMemory()

/**
 * The heap by the latest garbage collection, in bytes. What was allocated since
 * is mostly garbage, and a quiet server may not collect it for hours.
 *
 * @param free what the collection left free.
 * @param allocatedSince allocated after it, live or garbage.
 */
class CollectedHeap(val free: Long, val allocatedSince: Long, val millisAgo: Long)

/** With no collection yet, everything allocated counts as in use. */
fun collectedHeap(): CollectedHeap =
    collectedHeap(collections(), heapNow(), ManagementFactory.getRuntimeMXBean().uptime)

/** The end of a collection in milliseconds of JVM uptime, and what every heap pool held then. */
internal class Collection(val end: Long, val heap: Map<String, MemoryUsage>)

internal fun collectedHeap(collections: List<Collection>, now: Pair<Long, Long>, uptimeMillis: Long): CollectedHeap {
    val (used, max) = now
    val latest = collections.maxByOrNull { it.end } ?: return CollectedHeap(max - used, 0, 0)
    val left = latest.heap.values.sumOf { it.used }
    return CollectedHeap(max - left, (used - left).coerceAtLeast(0), (uptimeMillis - latest.end).coerceAtLeast(0))
}

private fun collections(): List<Collection> {
    val heapPools = ManagementFactory.getMemoryPoolMXBeans().filter { it.type == MemoryType.HEAP }.map { it.name }.toSet()
    return ManagementFactory.getPlatformMXBeans(GarbageCollectorMXBean::class.java)
        .mapNotNull { it.lastGcInfo }
        .map { Collection(it.endTime, it.memoryUsageAfterGc.filterKeys(heapPools::contains)) }
}
