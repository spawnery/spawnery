package cloud.spawnery.agent.paper

import cloud.spawnery.agent.pb.ChunkPosition
import cloud.spawnery.agent.pb.ServerMessage
import cloud.spawnery.agent.pb.WatchWorld
import cloud.spawnery.agent.pb.WorldChunk
import cloud.spawnery.agent.pb.WorldChunks
import cloud.spawnery.agent.pb.WorldInfo
import cloud.spawnery.agent.pb.WorldPlayer
import cloud.spawnery.agent.pb.WorldPlayers
import cloud.spawnery.agent.pb.WorldState
import java.util.zip.CRC32C

/** What a watch needs of the server. Everything but the answer of [read] happens on the global region thread. */
interface ViewedWorlds {
    /** The main world comes first. */
    fun worlds(): List<WorldState>

    fun loaded(world: String, x: Int, z: Int): Boolean

    /**
     * Copies a chunk on the thread that owns it and answers from another one, with the time the copy
     * took there. The answer is null if the chunk is not loaded any more.
     */
    fun read(world: String, x: Int, z: Int, done: (chunk: WorldChunk?, nanos: Long) -> Unit)

    /** Starts to find out where the players are; [players] gives what the last call has found. */
    fun locate()

    fun players(): List<WorldPlayer>
}

/**
 * Reads the area somebody is looking at within a time budget and sends what is new or has changed.
 * [tick] runs once a tick on the global region thread; the rest may be called from any thread.
 */
class WorldWatch(
    private val ops: ViewedWorlds,
    private val clockNanos: () -> Long,
    private val mspt: () -> Double,
    /** Whether the stream to the operator has taken what was sent before. */
    private val ready: () -> Boolean,
    private val send: (ServerMessage) -> Unit,
) {
    private data class Pos(val x: Int, val z: Int)

    private class Watch(val id: Long, val asked: String) {
        var order = listOf<Pos>()
        var inside = setOf<Pos>()
        var renewed = 0L
        var resting = false
        var world = ""
        val hashes = HashMap<Pos, Long>()

        // When each unanswered read was asked for.
        val reading = HashMap<Pos, Long>()

        // When a read last gave nothing although the chunk is loaded.
        val failed = HashMap<Pos, Long>()
        val out = ArrayList<WorldChunk>()
        val gone = ArrayList<Pos>()
        var scan = 0
        var again = 0
        var ticks = 0
        var info: WorldInfo? = null
        var infoTick = 0
        var players: List<WorldPlayer>? = null

        // Tick time spent on reading and not yet paid off by the budget.
        var owed = 0L
        var rate = REREAD_NANOS
        var estimate = FIRST_ESTIMATE_NANOS
    }

    private val lock = Any()
    private var watch: Watch? = null

    fun onWatch(message: WatchWorld): Unit = synchronized(lock) {
        val current = watch
        if (message.stop) {
            if (current?.id == message.watch) watch = null
            return
        }
        val next = if (current?.id == message.watch && current.asked == message.world) current else Watch(message.watch, message.world)
        next.renewed = clockNanos()
        next.resting = false
        val order = area(message)
        if (order != next.order) {
            next.order = order
            next.inside = order.toHashSet()
            next.scan = 0
            next.hashes.keys.retainAll(next.inside)
            next.failed.keys.retainAll(next.inside)
            next.gone.retainAll(next.inside)
            next.out.removeIf { Pos(it.x, it.z) !in next.inside }
        }
        watch = next
    }

    /**
     * Does nothing until the operator's next message and then sends everything again. What was sent
     * stays known, or a chunk that is unloaded meanwhile would never be reported as gone.
     */
    fun rest(): Unit = synchronized(lock) {
        val watch = watch ?: return
        watch.resting = true
        watch.hashes.replaceAll { _, _ -> NO_HASH }
        watch.info = null
        watch.players = null
    }

    fun tick() {
        synchronized(lock) {
            val watch = watch ?: return
            if (clockNanos() - watch.renewed > LEASE_NANOS) {
                this.watch = null
                return
            }
            if (watch.resting) return
            // A server drops what it was asked to run in a world that is being unloaded.
            watch.reading.values.removeIf { clockNanos() - it > ANSWER_NANOS }
            val paused = mspt() > BUSY_MSPT
            if (watch.ticks % INFO_TICKS == 0 || watch.info?.paused != paused) info(watch, paused)
            if (watch.ticks % PLAYER_TICKS == 0) ops.locate()
            // Two ticks later every player's region has answered.
            if (watch.ticks % PLAYER_TICKS == 2 && ready()) players(watch)
            watch.ticks++
            if (!paused && ready()) read(watch)
            flush(watch)
        }
    }

    private fun info(watch: Watch, paused: Boolean) {
        val worlds = ops.worlds()
        watch.world = (if (watch.asked.isEmpty()) worlds.firstOrNull() else worlds.find { it.name == watch.asked })?.name ?: ""
        val info = WorldInfo.newBuilder().setWatch(watch.id).setWorld(watch.world).addAllWorlds(worlds).setPaused(paused).build()
        val due = watch.ticks - watch.infoTick >= TIME_TICKS
        if (watch.info?.withoutTime() == info.withoutTime() && !due) return
        watch.info = info
        watch.infoTick = watch.ticks
        send(ServerMessage.newBuilder().setWorldInfo(info).build())
    }

    private fun WorldInfo.withoutTime(): WorldInfo =
        toBuilder().clearWorlds().addAllWorlds(worldsList.map { it.toBuilder().clearTime().build() }).build()

    private fun players(watch: Watch) {
        val players = ops.players()
        if (players == watch.players) return
        watch.players = players
        send(ServerMessage.newBuilder().setWorldPlayers(WorldPlayers.newBuilder().setWatch(watch.id).addAllPlayers(players)).build())
    }

    private fun read(watch: Watch) {
        watch.owed = maxOf(0, watch.owed - watch.rate)
        watch.rate = REREAD_NANOS
        scan(watch)
        if (watch.rate == REREAD_NANOS) reread(watch)
    }

    /** Looks for chunks the viewer has not seen, and for seen ones that are gone. */
    private fun scan(watch: Watch) {
        repeat(minOf(SCAN_PER_TICK, watch.order.size)) {
            val pos = watch.order[watch.scan % watch.order.size]
            if (!ops.loaded(watch.world, pos.x, pos.z)) {
                watch.failed -= pos
                if (watch.hashes.remove(pos) != null) {
                    watch.gone += pos
                    watch.out.removeIf { it.x == pos.x && it.z == pos.z }
                }
            } else if (pos !in watch.hashes && pos !in watch.reading && !watch.failed.within(pos, RETRY_NANOS)) {
                watch.rate = FRESH_NANOS
                if (watch.owed >= FRESH_NANOS || watch.reading.size >= MAX_IN_FLIGHT) return
                read(watch, pos)
            }
            watch.scan = (watch.scan + 1) % watch.order.size
        }
    }

    private fun HashMap<Pos, Long>.within(pos: Pos, nanos: Long): Boolean = this[pos]?.let { clockNanos() - it < nanos } ?: false

    private fun reread(watch: Watch) {
        repeat(watch.order.size) {
            if (watch.owed >= REREAD_NANOS || watch.reading.size >= MAX_IN_FLIGHT) return
            watch.again = (watch.again + 1) % watch.order.size
            val pos = watch.order[watch.again]
            if (pos in watch.hashes && pos !in watch.reading && ops.loaded(watch.world, pos.x, pos.z)) read(watch, pos)
        }
    }

    private fun read(watch: Watch, pos: Pos) {
        val expected = watch.estimate
        watch.owed += expected
        watch.reading[pos] = clockNanos()
        ops.read(watch.world, pos.x, pos.z) { chunk, nanos ->
            val hash = chunk?.let { CRC32C().apply { update(it.toByteArray()) }.value }
            synchronized(lock) {
                watch.reading -= pos
                // A pause of the whole server inside one read must not stop the reading for seconds.
                val cost = nanos.coerceIn(0, FRESH_NANOS)
                watch.owed = maxOf(0, watch.owed + cost - expected)
                watch.estimate = maxOf(MIN_ESTIMATE_NANOS, (watch.estimate * 9 + cost) / 10)
                if (pos !in watch.inside) return@synchronized
                if (chunk == null || hash == null) {
                    watch.failed[pos] = clockNanos()
                    return@synchronized
                }
                if (watch.hashes.put(pos, hash) != hash) {
                    watch.gone -= pos
                    watch.out += chunk
                }
            }
        }
    }

    private fun flush(watch: Watch) {
        while (watch.out.isNotEmpty() || watch.gone.isNotEmpty()) {
            val batch = WorldChunks.newBuilder().setWatch(watch.id).setWorld(watch.world)
            watch.gone.forEach { batch.addGone(ChunkPosition.newBuilder().setX(it.x).setZ(it.z)) }
            var size = batch.build().serializedSize
            var taken = 0
            for (chunk in watch.out) {
                size += chunk.serializedSize + ENTRY_BYTES
                if (size > BATCH_BYTES && taken > 0) break
                batch.addChunks(chunk)
                taken++
            }
            send(ServerMessage.newBuilder().setWorldChunks(batch).build())
            watch.out.subList(0, taken).clear()
            watch.gone.clear()
        }
    }

    private fun area(message: WatchWorld): List<Pos> {
        val (x0, x1) = cut(message.minX, message.maxX)
        val (z0, z1) = cut(message.minZ, message.maxZ)
        // Twice the middle, so that it stays whole.
        val (mx, mz) = x0 + x1 to z0 + z1
        return (z0..z1).flatMap { z -> (x0..x1).map { x -> x to z } }
            .sortedBy { (x, z) -> (2 * x - mx) * (2 * x - mx) + (2 * z - mz) * (2 * z - mz) }
            .map { (x, z) -> Pos(x.toInt(), z.toInt()) }
    }

    private fun cut(min: Int, max: Int): Pair<Long, Long> {
        val (a, b) = min.toLong() to max.toLong()
        if (b - a < MAX_SIDE) return a to b
        val from = Math.floorDiv(a + b, 2L) - MAX_SIDE / 2
        return from to from + MAX_SIDE - 1
    }

    companion object {
        const val MAX_IN_FLIGHT = 128
        private const val MAX_SIDE = 33
        private const val LEASE_NANOS = 30_000_000_000L
        private const val ANSWER_NANOS = 15_000_000_000L
        private const val RETRY_NANOS = 10_000_000_000L
        private const val BUSY_MSPT = 45.0

        // No CRC32C is negative.
        private const val NO_HASH = -1L

        // Copying a chunk took 24 us on Paper and 25 us on Canvas (26.3, measured 2026-12-22).
        private const val FIRST_ESTIMATE_NANOS = 50_000L
        private const val MIN_ESTIMATE_NANOS = 5_000L
        private const val FRESH_NANOS = 1_000_000L
        private const val REREAD_NANOS = 250_000L
        private const val SCAN_PER_TICK = 128

        private const val INFO_TICKS = 20
        private const val TIME_TICKS = 200
        private const val PLAYER_TICKS = 5

        // A quarter of what the operator takes in one message.
        private const val BATCH_BYTES = 256 * 1024

        // The tag and the length in front of a chunk.
        private const val ENTRY_BYTES = 4
    }
}
