package cloud.spawnery.agent.paper

import org.bukkit.Server
import org.bukkit.World
import org.bukkit.plugin.Plugin
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.logging.Level
import java.util.logging.Logger

data class TickSample(val tps: Double, val mspt: Double)

/** [STOPPED]: the server is shutting down or cannot unload this world at all; stop trying. */
enum class WorldUnload { UNLOADED, REFUSED, STOPPED }

/** What differs between Paper and Canvas. Every method is called on the global region thread. */
interface ServerPlatform {
    fun ticks(): TickSample

    fun saveRegions(): List<CompletableFuture<*>>

    /**
     * Unloads [world] without asking it to save and calls [done] exactly once.
     *
     * [WorldUnload.REFUSED] covers players still inside, an unload already under way, a world that
     * is no longer loaded, and an exception from the server (logged once per world), so a caller
     * that retries must expect the world to be gone by then. For the default world Paper answers
     * REFUSED and Canvas STOPPED.
     *
     * On Paper [done] runs before this returns, on the calling thread; so does a refusal on Canvas.
     * A completed Canvas unload calls [done] later on the world's `<name> shutdown thread`, where it
     * must not throw and must make no Bukkit call other than handing on to a scheduler.
     */
    fun unloadWorld(world: World, done: (WorldUnload) -> Unit)
}

class WarnOnce(private val logger: Logger) {
    private val seen: MutableSet<String> = ConcurrentHashMap.newKeySet()

    fun warn(key: String, message: String, e: Throwable? = null) {
        if (seen.add(key)) logger.log(Level.WARNING, message, e)
    }
}

/**
 * Runs [unload], which answers through the function it is given, and turns an exception from it
 * into REFUSED, so [done] is called exactly once. An exception thrown by [done] itself is the
 * caller's and is passed on.
 */
fun containUnload(
    world: World,
    failures: WarnOnce,
    done: (WorldUnload) -> Unit,
    unload: ((WorldUnload) -> Unit) -> Unit,
) {
    val answered = AtomicBoolean()
    try {
        unload { if (answered.compareAndSet(false, true)) done(it) }
    } catch (e: Exception) {
        if (!answered.compareAndSet(false, true)) throw e
        failures.warn(world.name, "spawnery could not unload world ${world.name}; this is logged once per world", e)
        done(WorldUnload.REFUSED)
    }
}

class PaperPlatform(private val server: Server, logger: Logger) : ServerPlatform {
    private val failures = WarnOnce(logger)

    // Paper's own one-minute average; it caps at 20.
    override fun ticks(): TickSample = TickSample(server.tps[0], server.averageTickTime)

    override fun saveRegions(): List<CompletableFuture<*>> = emptyList()

    override fun unloadWorld(world: World, done: (WorldUnload) -> Unit) = containUnload(world, failures, done) { answer ->
        val unloaded = try {
            server.unloadWorld(world, false)
        } catch (_: UnsupportedOperationException) {
            // Upstream Folia: the method only throws.
            return@containUnload answer(WorldUnload.STOPPED)
        }
        answer(if (unloaded) WorldUnload.UNLOADED else WorldUnload.REFUSED)
    }
}

/** Takes the name of a Canvas `WorldUnloadResult`, so the mapping is tested without Canvas. */
fun canvasUnload(result: String, unknown: WarnOnce): WorldUnload = when (result) {
    "SUCCESS" -> WorldUnload.UNLOADED
    "FAIL_IS_SHUTDOWN", "FAIL_IS_OVERWORLD" -> WorldUnload.STOPPED
    "FAIL_PLAYERS_JOINING", "FAIL_PLAYERS_PRESENT", "FAIL_ALREADY_UNLOADING", "FAIL_UNLOAD_EVENT", "FAIL_UNKNOWN" ->
        WorldUnload.REFUSED
    else -> {
        unknown.warn(result, "spawnery does not know Canvas's unload result $result and treats it as a refusal; this is logged once")
        WorldUnload.REFUSED
    }
}

object Platforms {
    const val CANVAS_MARKER = "io.canvasmc.canvas.region.WorldRegionizer"
    const val CANVAS_IMPL = "cloud.spawnery.agent.paper.canvas.CanvasPlatform"

    /** [loader] is the server's; the Canvas implementation is loaded from the agent's own. */
    fun detect(plugin: Plugin, loader: ClassLoader): ServerPlatform {
        try {
            Class.forName(CANVAS_MARKER, false, loader)
        } catch (_: ClassNotFoundException) {
            return PaperPlatform(plugin.server, plugin.logger)
        }
        return Class.forName(CANVAS_IMPL, true, Platforms::class.java.classLoader)
            .getConstructor(Plugin::class.java)
            .newInstance(plugin) as ServerPlatform
    }
}
