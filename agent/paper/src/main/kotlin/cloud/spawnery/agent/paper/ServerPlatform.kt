package cloud.spawnery.agent.paper

import org.bukkit.Server
import org.bukkit.World
import org.bukkit.plugin.Plugin
import java.util.concurrent.CompletableFuture
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.logging.Level
import java.util.logging.Logger

data class TickSample(val tps: Double, val mspt: Double)

/** [STOPPED]: the server is shutting down or cannot unload this world at all; stop trying. */
enum class WorldUnload { UNLOADED, REFUSED, STOPPED }

/** What differs between Paper and Canvas. Every method is called on the global region thread. */
interface ServerPlatform {
    /** Whether `Player.showPlayer` works for a viewer and a target in two different worlds. */
    val showsAcrossWorlds: Boolean get() = true

    fun ticks(): TickSample

    fun saveRegions(): List<CompletableFuture<*>>

    /**
     * Unloads [world], discarding the chunks it has not saved as far as the server allows, and
     * calls [done] exactly once.
     *
     * [WorldUnload.REFUSED] covers players still inside, an unload already under way, a world that
     * is no longer loaded, and an exception from the server (logged once per world), so a caller
     * that retries must expect the world to be gone by then. For the default world Paper answers
     * REFUSED and Canvas STOPPED.
     *
     * On Paper [done] runs before this returns, on the calling thread. On Canvas the unload starts
     * on a later global tick once the regions of every position holding one of the world's level
     * chunks, full or not, have run, or at once if it holds none; FAIL_PLAYERS_PRESENT came back before Canvas's call returned, on the
     * calling thread, and a completed unload later on the world's `<name> shutdown thread`
     * (measured on Canvas 26.3 build 991; the other refusals were not measured). There [done] must
     * make no Bukkit call other than handing on to a scheduler. An exception from [done] is logged
     * and goes no further.
     */
    fun unloadWorld(world: World, done: (WorldUnload) -> Unit)

    /** Registers what this server fires on a respawn beyond [respawns]' own `PlayerRespawnEvent`. */
    fun listenToRespawns(plugin: Plugin, respawns: RespawnListener) {}

    /** Registers what this server fires on a portal traversal beyond [portals]' own Paper events. */
    fun listenToPortals(plugin: Plugin, portals: PortalListener) {}

    /** Registers what this server fires on a teleport beyond [worlds]' own `PlayerTeleportEvent`. */
    fun listenToTeleports(plugin: Plugin, worlds: MatchWorldListener) {}

    /** Registers what this server fires on a world's unload beyond [worlds]' own `WorldUnloadEvent`. */
    fun listenToUnloads(plugin: Plugin, worlds: MatchWorldListener) {}

    /** Registers what keeps this server's record of a joining player in step with a spawn moved to another world. */
    fun listenToSpawns(plugin: Plugin) {}
}

// Keyed by world names, which never repeat across matches, so the oldest key is forgotten.
class WarnOnce(private val logger: Logger, private val capacity: Int = 256) {
    private val seen = LinkedHashSet<String>()

    fun warn(key: String, message: String, e: Throwable? = null) {
        val first = synchronized(seen) {
            seen.add(key).also { added -> if (added && seen.size > capacity) seen.remove(seen.first()) }
        }
        if (first) logger.log(Level.WARNING, message, e)
    }
}

/**
 * Runs [unload], which answers through the function it is given with a way to work out the
 * answer. [done] is called exactly once: an exception from [unload] or from working out the answer
 * is logged and answered with REFUSED, and one from [done] is logged and goes no further, so
 * neither reaches the caller's tick nor Canvas's shutdown thread.
 */
fun containUnload(
    world: World,
    failures: WarnOnce,
    done: (WorldUnload) -> Unit,
    unload: (answer: (() -> WorldUnload) -> Unit) -> Unit,
) {
    val answered = AtomicBoolean()
    val answer = { result: () -> WorldUnload ->
        val unloaded = try {
            result()
        } catch (e: Exception) {
            failures.warn("unload ${world.name}", "spawnery could not unload world ${world.name}; this is logged once per world", e)
            WorldUnload.REFUSED
        }
        if (answered.compareAndSet(false, true)) {
            try {
                done(unloaded)
            } catch (e: Exception) {
                failures.warn("done ${world.name}", "spawnery failed to act on the unload of world ${world.name}; this is logged once per world", e)
            }
        }
    }
    try {
        unload(answer)
    } catch (e: Exception) {
        answer { throw e }
    }
}

class PaperPlatform(private val server: Server, logger: Logger) : ServerPlatform {
    private val failures = WarnOnce(logger)

    // Paper's own one-minute average; it caps at 20.
    override fun ticks(): TickSample = TickSample(server.tps[0], server.averageTickTime)

    override fun saveRegions(): List<CompletableFuture<*>> = emptyList()

    override fun unloadWorld(world: World, done: (WorldUnload) -> Unit) = containUnload(world, failures, done) { answer ->
        answer {
            try {
                if (server.unloadWorld(world, false)) WorldUnload.UNLOADED else WorldUnload.REFUSED
            } catch (_: UnsupportedOperationException) {
                // Upstream Folia: the method only throws.
                WorldUnload.STOPPED
            }
        }
    }
}

/**
 * Runs [discard] for each of [chunks] through [onRegion] and, once all have run, [unload] through
 * [onGlobal]: Canvas runs no region task of a world whose unload has begun. A failure of [discard]
 * is logged once and the rest go ahead; one of the later [unload] is a refusal given to [answer].
 */
fun discardThenUnload(
    world: String,
    chunks: List<Pair<Int, Int>>,
    failures: WarnOnce,
    answer: (() -> WorldUnload) -> Unit,
    onRegion: (x: Int, z: Int, task: () -> Unit) -> Unit,
    onGlobal: (task: () -> Unit) -> Unit,
    discard: (x: Int, z: Int) -> Unit,
    unload: () -> Unit,
) {
    if (chunks.isEmpty()) return unload()
    val left = AtomicInteger(chunks.size)
    for ((x, z) in chunks) {
        onRegion(x, z) {
            try {
                discard(x, z)
            } catch (e: Exception) {
                failures.warn("discard", "spawnery could not discard the chunks of world $world, so its unload writes them; this is logged once", e)
            }
            if (left.decrementAndGet() == 0) refusing(answer) { onGlobal { refusing(answer, unload) } }
        }
    }
}

/** A world's chunks as the discard before its unload reaches them; on Canvas through [HeldChunks]. */
interface WorldChunks {
    /** Every position holding a level chunk, full or not; null where the holders cannot be read. */
    fun held(): List<Pair<Int, Int>>?

    fun loaded(): List<Pair<Int, Int>>

    fun isLoaded(x: Int, z: Int): Boolean

    /** Unloads the loaded chunk at [x], [z] without saving it. */
    fun unload(x: Int, z: Int)

    /** Clears the unsaved flag of the chunk held at [x], [z]. */
    fun markSaved(x: Int, z: Int)

    /** Clears the unsaved flag of every held chunk short of a level chunk. */
    fun markRestSaved()
}

/** [discardThenUnload] over every held level chunk, or over the loaded ones where the holders cannot be read. */
fun discardHeldThenUnload(
    world: String,
    chunks: WorldChunks,
    failures: WarnOnce,
    answer: (() -> WorldUnload) -> Unit,
    onRegion: (x: Int, z: Int, task: () -> Unit) -> Unit,
    onGlobal: (task: () -> Unit) -> Unit,
    unload: () -> Unit,
) = discardThenUnload(world, chunks.held() ?: chunks.loaded(), failures, answer, onRegion, onGlobal, { x, z ->
    if (chunks.isLoaded(x, z)) {
        chunks.unload(x, z)
    } else {
        try {
            chunks.markSaved(x, z)
        } catch (e: Exception) {
            failures.warn("mark held", "spawnery could not mark saved the chunks of world $world that have left full status, so its unload writes them; this is logged once", e)
        }
    }
}) {
    chunks.markRestSaved()
    unload()
}

private fun refusing(answer: (() -> WorldUnload) -> Unit, step: () -> Unit) {
    try {
        step()
    } catch (e: Exception) {
        answer { throw e }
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
