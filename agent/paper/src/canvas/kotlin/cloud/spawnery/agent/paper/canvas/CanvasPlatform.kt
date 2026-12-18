package cloud.spawnery.agent.paper.canvas

import cloud.spawnery.agent.paper.HeldChunks
import cloud.spawnery.agent.paper.JoiningMarks
import cloud.spawnery.agent.paper.MatchWorldListener
import cloud.spawnery.agent.paper.PortalListener
import cloud.spawnery.agent.paper.RegionSave
import cloud.spawnery.agent.paper.RegionTicks
import cloud.spawnery.agent.paper.RespawnListener
import cloud.spawnery.agent.paper.ServerPlatform
import cloud.spawnery.agent.paper.SpawnMarksListener
import cloud.spawnery.agent.paper.TickSample
import cloud.spawnery.agent.paper.WarnOnce
import cloud.spawnery.agent.paper.WorldChunks
import cloud.spawnery.agent.paper.WorldUnload
import cloud.spawnery.agent.paper.canvasUnload
import cloud.spawnery.agent.paper.containUnload
import cloud.spawnery.agent.paper.discardHeldThenUnload
import io.canvasmc.canvas.region.RegionTickData.Frame
import io.canvasmc.canvas.region.WorldRegionizer.ChunkRegion
import org.bukkit.World
import org.bukkit.plugin.Plugin
import java.util.concurrent.CompletableFuture
import java.util.logging.Level

class CanvasPlatform(private val plugin: Plugin) : ServerPlatform {
    private val server get() = plugin.server
    private var skipNoted = false
    private val unloadFailures = WarnOnce(plugin.logger)
    private val unknownResults = WarnOnce(plugin.logger)
    private val heldChunks = HeldChunks(unloadFailures)

    // Measured on this server; see Visibility.
    override val showsAcrossWorlds = false

    override fun ticks(): TickSample {
        val regions = mutableListOf<TickSample>()
        forEachLiveRegion { region ->
            val data = region.tickData
            // Canvas answers a region that has not ticked yet with a
            // NullPointerException: it has no tick report to read.
            try {
                regions += TickSample(data.getTPS(Frame._1_MINUTE), data.getMSPT(Frame._5_SECONDS))
            } catch (e: NullPointerException) {
                if (!skipNoted) {
                    skipNoted = true
                    plugin.logger.log(Level.INFO, "spawnery skips regions with no tick report yet; this is logged once", e)
                }
            }
        }
        // On the global region thread these answer for the global tick.
        val worst = RegionTicks.worst(regions, TickSample(server.tps[0], server.averageTickTime))
        return worst.copy(tps = minOf(worst.tps, PAPER_MAX_TPS))
    }

    override fun saveRegions(): List<CompletableFuture<*>> {
        val saves = mutableListOf<CompletableFuture<*>>()
        forEachLiveRegion { region -> saves += RegionSave("${region.id}").also { offer(region, it) } }
        return saves
    }

    // Bukkit.unloadWorld only throws on Canvas, and save=false is ignored:
    // the unload writes every chunk not marked saved.
    override fun unloadWorld(world: World, done: (WorldUnload) -> Unit) = containUnload(world, unloadFailures, done) { answer ->
        discardHeldThenUnload(
            world.name,
            chunksOf(world),
            unloadFailures,
            answer,
            onRegion = { x, z, task -> server.regionScheduler.execute(plugin, world, x, z) { task() } },
            onGlobal = { task -> server.globalRegionScheduler.execute(plugin) { task() } },
        ) {
            server.unloadWorldAsync(world, false) { result -> answer { canvasUnload(result.name, unknownResults) } }
        }
    }

    private fun chunksOf(world: World) = object : WorldChunks {
        override fun held() = heldChunks.levelChunks(world, world.name)

        override fun loaded() = world.loadedChunks.map { it.x to it.z }

        override fun isLoaded(x: Int, z: Int) = world.isChunkLoaded(x, z)

        override fun unload(x: Int, z: Int) {
            world.unloadChunk(x, z, false)
        }

        override fun markSaved(x: Int, z: Int) {
            heldChunks.markSaved(world, x, z)
        }

        override fun markRestSaved() {
            heldChunks.markSaved(world, world.name)
        }
    }

    override fun listenToRespawns(plugin: Plugin, respawns: RespawnListener) {
        server.pluginManager.registerEvents(CanvasRespawnListener(respawns), plugin)
    }

    override fun listenToPortals(plugin: Plugin, portals: PortalListener) {
        server.pluginManager.registerEvents(CanvasPortalListener(portals), plugin)
        server.pluginManager.registerEvents(CanvasCreditsListener(portals), plugin)
    }

    override fun listenToTeleports(plugin: Plugin, worlds: MatchWorldListener) {
        server.pluginManager.registerEvents(CanvasTeleportListener(worlds), plugin)
    }

    override fun listenToUnloads(plugin: Plugin, worlds: MatchWorldListener) {
        server.pluginManager.registerEvents(CanvasUnloadListener(worlds), plugin)
    }

    override fun listenToSpawns(plugin: Plugin) {
        server.pluginManager.registerEvents(SpawnMarksListener(JoiningMarks(unloadFailures)), plugin)
    }

    // A region holds one save ticket at a time and save-all has just handed
    // each its own, so propagate throws until the region takes that one at
    // the start of a tick it saves in. Ours is taken a tick later.
    private fun offer(region: ChunkRegion, save: RegionSave) {
        save.offer(
            dead = { region.state == ChunkRegion.State.DEAD },
            propagate = { region.tickData.propagateSaveAllTicket(false) },
            again = { next -> server.globalRegionScheduler.run(plugin) { next() } },
        )
    }

    private fun forEachLiveRegion(action: (ChunkRegion) -> Unit) {
        for (world in server.worlds) {
            world.regionizer.computeForAllChunkRegions { region ->
                if (!region.hasNoAliveSections() && region.state != ChunkRegion.State.DEAD) action(region)
            }
        }
    }

    private companion object {
        // Canvas averages the rate of each tick rather than counting ticks over
        // the window, which jitter pushes past 20: an idle server read 20.01
        // (measured 2026-10-26). Paper's figure stops at 20.
        const val PAPER_MAX_TPS = 20.0
    }
}
