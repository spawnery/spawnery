package cloud.spawnery.agent.paper

import java.lang.reflect.Method
import java.util.concurrent.ConcurrentHashMap

/**
 * Reaches the chunks a world's Moonrise chunk holders hold (read from Canvas 26.3 build 991), so
 * their unsaved flags can be cleared: Canvas's unload writes every flagged chunk whatever its save
 * argument says. A level chunk stays held after it leaves full status, where no API reaches it,
 * and its flag can only be cleared on its own region's thread, since the check reads region data.
 */
class HeldChunks(private val failures: WarnOnce, private val levelChunk: String = LEVEL_CHUNK) {
    private val methods = ConcurrentHashMap<Pair<Class<*>, String>, Method>()

    /** [world] is a CraftWorld. Where it holds a level chunk, full or not; null after a failure, logged once. */
    fun levelChunks(world: Any, name: String): List<Pair<Int, Int>>? = held(world, name) {
        holders(world).mapNotNull { holder ->
            val chunk = call(holder!!, "getCurrentChunk")
            if (chunk == null || !isLevelChunk(chunk)) return@mapNotNull null
            holder.javaClass.getField("chunkX").getInt(holder) to holder.javaClass.getField("chunkZ").getInt(holder)
        }
    }

    /** On the region of [x], [z]: clears the flag of the chunk held there. Throws what the server throws. */
    fun markSaved(world: Any, x: Int, z: Int): Boolean {
        val manager = manager(world)
        val holder = manager.javaClass.getMethod("getChunkHolder", Int::class.java, Int::class.java).invoke(manager, x, z) ?: return false
        val chunk = call(holder, "getCurrentChunk") ?: return false
        return call(chunk, "tryMarkSaved") == true
    }

    /** Clears the flag of every held chunk short of a level chunk, on any thread. Answers how many were cleared. */
    fun markSaved(world: Any, name: String): Int = held(world, name) {
        holders(world).count { holder ->
            val chunk = call(holder!!, "getCurrentChunk")
            chunk != null && !isLevelChunk(chunk) && call(chunk, "tryMarkSaved") == true
        }
    } ?: 0

    private fun <T> held(world: Any, name: String, read: () -> T): T? = try {
        read()
    } catch (e: Exception) {
        failures.warn("held chunks", "spawnery could not read the chunk holders of world $name, so its unload writes the chunks no API reaches; this is logged once", e)
        null
    }

    private fun manager(world: Any): Any {
        val level = call(world, "getHandle")!!
        val scheduler = call(level, "moonrise\$getChunkTaskScheduler")!!
        return scheduler.javaClass.getField("chunkHolderManager").get(scheduler)
    }

    private fun holders(world: Any): List<*> = call(manager(world), "getChunkHolders") as List<*>

    @Volatile
    private var level: Class<*>? = null

    private fun isLevelChunk(chunk: Any): Boolean =
        (level ?: Class.forName(levelChunk, false, chunk.javaClass.classLoader).also { level = it }).isInstance(chunk)

    private fun call(target: Any, method: String): Any? =
        methods.getOrPut(target.javaClass to method) { target.javaClass.getMethod(method) }.invoke(target)

    companion object {
        const val LEVEL_CHUNK = "net.minecraft.world.level.chunk.LevelChunk"
    }
}
