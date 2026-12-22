package cloud.spawnery.agent.paper

import cloud.spawnery.agent.pb.WorldChunk
import cloud.spawnery.agent.pb.WorldPlayer
import cloud.spawnery.agent.pb.WorldState
import org.bukkit.Material
import org.bukkit.World
import org.bukkit.entity.Player
import org.bukkit.plugin.Plugin
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit

/** [guard] runs what may meet a server without the calls this needs. */
class BukkitViewedWorlds(private val plugin: Plugin, private val guard: (() -> Unit) -> Unit) : ViewedWorlds {
    private val server = plugin.server
    private val looks = BlockLooks()
    private val failures = WarnOnce(plugin.logger)
    private val found = ConcurrentHashMap<UUID, WorldPlayer>()

    // Ends when nobody has been watching for a minute.
    private val evaluator = ThreadPoolExecutor(1, 1, 1, TimeUnit.MINUTES, LinkedBlockingQueue()) { task ->
        Thread(task, "spawnery-world-view").apply {
            isDaemon = true
            priority = Thread.MIN_PRIORITY
        }
    }.apply { allowCoreThreadTimeOut(true) }

    /** Makes a server that lacks a call say so before anybody watches. */
    fun probe() {
        looks.of(server.createBlockData(Material.STONE))
        server.regionScheduler
    }

    fun shutDown() {
        evaluator.shutdownNow()
    }

    private fun find(world: String): World? = server.worlds.firstOrNull { it.key.toString() == world }

    override fun worlds(): List<WorldState> {
        val players = server.onlinePlayers.groupingBy { it.world.uid }.eachCount()
        return server.worlds.map { world ->
            val spawn = world.spawnLocation
            WorldState.newBuilder()
                .setName(world.key.toString())
                .setMinY(world.minHeight)
                .setMaxY(world.maxHeight)
                .setSpawnX(spawn.blockX)
                .setSpawnY(spawn.blockY)
                .setSpawnZ(spawn.blockZ)
                .setTime(world.time)
                .setSky(world.hasSkyLight())
                .setPlayers(players[world.uid] ?: 0)
                .build()
        }
    }

    override fun loaded(world: String, x: Int, z: Int): Boolean = find(world)?.isChunkLoaded(x, z) ?: false

    override fun read(world: String, x: Int, z: Int, done: (WorldChunk?, Long) -> Unit) {
        val from = find(world) ?: return done(null, 0)
        server.regionScheduler.execute(plugin, from, x, z) {
            val start = System.nanoTime()
            val columns = try {
                if (from.isChunkLoaded(x, z)) {
                    val snapshot = from.getChunkAt(x, z).getChunkSnapshot(true, false, false)
                    SnapshotColumns(snapshot, looks, from.minHeight, from.maxHeight)
                } else {
                    null
                }
            } catch (e: Exception) {
                failed(e)
                null
            }
            val nanos = System.nanoTime() - start
            if (columns == null) return@execute done(null, nanos)
            val roofed = from.hasCeiling()
            try {
                evaluator.execute {
                    var chunk: WorldChunk? = null
                    try {
                        guard { chunk = WorldColumns.encode(x, z, columns, roofed) }
                    } catch (e: Exception) {
                        failed(e)
                    } finally {
                        done(chunk, nanos)
                    }
                }
            } catch (_: RejectedExecutionException) {
                done(null, nanos)
            }
        }
    }

    // Every chunk of an area may fail in the same way, several times a second.
    private fun failed(e: Exception) =
        failures.warn(e.toString(), "spawnery could not read a chunk of the world somebody is looking at", e)

    override fun locate() {
        val online = server.onlinePlayers
        found.keys.retainAll(online.mapTo(HashSet()) { it.uniqueId })
        for (player in online) {
            player.scheduler.run(plugin, { found[player.uniqueId] = position(player) }, null)
        }
    }

    override fun players(): List<WorldPlayer> = found.values.sortedBy { it.uuid }

    private fun position(player: Player): WorldPlayer {
        val at = player.location
        return WorldPlayer.newBuilder()
            .setUuid(player.uniqueId.toString())
            .setName(player.name)
            .setWorld(at.world.key.toString())
            .setX(at.x)
            .setY(at.y)
            .setZ(at.z)
            .setYaw(at.yaw)
            .build()
    }
}
