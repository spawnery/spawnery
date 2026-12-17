package cloud.spawnery.agent.paper

import java.lang.reflect.Method

/**
 * Clears the unsaved flag of the chunks a world holds below full status, through Moonrise's chunk
 * holders (read from Canvas 26.3 build 991). Canvas's unload writes every flagged chunk whatever
 * its save argument says, and a full chunk's flag can only be cleared on its own region's thread.
 */
class UnfinishedChunks(private val failures: WarnOnce, private val fullChunk: String = FULL_CHUNK) {
    private val methods = HashMap<Pair<Class<*>, String>, Method>()

    /** [world] is a CraftWorld. Answers how many flags were cleared; a failure is logged once. */
    fun markSaved(world: Any, name: String): Int = try {
        val level = call(world, "getHandle")!!
        val scheduler = call(level, "moonrise\$getChunkTaskScheduler")!!
        val holders = call(scheduler.javaClass.getField("chunkHolderManager").get(scheduler), "getChunkHolders") as List<*>
        holders.count { holder ->
            val chunk = call(holder!!, "getCurrentChunk")
            chunk != null && !fullChunkClass(chunk).isInstance(chunk) && call(chunk, "tryMarkSaved") == true
        }
    } catch (e: Exception) {
        failures.warn("unfinished chunks", "spawnery could not discard the unfinished chunks of world $name, so its unload writes them; this is logged once", e)
        0
    }

    private var full: Class<*>? = null

    private fun fullChunkClass(chunk: Any): Class<*> =
        full ?: Class.forName(fullChunk, false, chunk.javaClass.classLoader).also { full = it }

    private fun call(target: Any, method: String): Any? =
        methods.getOrPut(target.javaClass to method) { target.javaClass.getMethod(method) }.invoke(target)

    companion object {
        const val FULL_CHUNK = "net.minecraft.world.level.chunk.LevelChunk"
    }
}
