package cloud.spawnery.agent.paper

import org.bukkit.Server
import org.bukkit.World
import org.bukkit.plugin.Plugin
import java.util.concurrent.CompletableFuture

data class TickSample(val tps: Double, val mspt: Double)

/** [STOPPED]: the server is shutting down or cannot unload this world at all; stop trying. */
enum class WorldUnload { UNLOADED, REFUSED, STOPPED }

/** What differs between Paper and Canvas. Every method is called on the global region thread. */
interface ServerPlatform {
    fun ticks(): TickSample

    fun saveRegions(): List<CompletableFuture<*>>

    /**
     * Unloads [world] without asking it to save. On Paper [done] runs before this returns, on the
     * calling thread. On Canvas it runs later on the world's `<name> shutdown thread`, where it
     * must make no Bukkit call other than handing on to a scheduler.
     */
    fun unloadWorld(world: World, done: (WorldUnload) -> Unit)
}

class PaperPlatform(private val server: Server) : ServerPlatform {
    // Paper's own one-minute average; it caps at 20.
    override fun ticks(): TickSample = TickSample(server.tps[0], server.averageTickTime)

    override fun saveRegions(): List<CompletableFuture<*>> = emptyList()

    override fun unloadWorld(world: World, done: (WorldUnload) -> Unit) {
        val unloaded = try {
            server.unloadWorld(world, false)
        } catch (_: UnsupportedOperationException) {
            // Upstream Folia: the method only throws.
            return done(WorldUnload.STOPPED)
        }
        done(if (unloaded) WorldUnload.UNLOADED else WorldUnload.REFUSED)
    }
}

/** Takes the name of a Canvas `WorldUnloadResult`, so the mapping is tested without Canvas. */
fun canvasUnload(result: String): WorldUnload = when (result) {
    "SUCCESS" -> WorldUnload.UNLOADED
    "FAIL_IS_SHUTDOWN", "FAIL_IS_OVERWORLD" -> WorldUnload.STOPPED
    else -> WorldUnload.REFUSED
}

object Platforms {
    const val CANVAS_MARKER = "io.canvasmc.canvas.region.WorldRegionizer"
    const val CANVAS_IMPL = "cloud.spawnery.agent.paper.canvas.CanvasPlatform"

    /** [loader] is the server's; the Canvas implementation is loaded from the agent's own. */
    fun detect(plugin: Plugin, loader: ClassLoader): ServerPlatform {
        try {
            Class.forName(CANVAS_MARKER, false, loader)
        } catch (_: ClassNotFoundException) {
            return PaperPlatform(plugin.server)
        }
        return Class.forName(CANVAS_IMPL, true, Platforms::class.java.classLoader)
            .getConstructor(Plugin::class.java)
            .newInstance(plugin) as ServerPlatform
    }
}
