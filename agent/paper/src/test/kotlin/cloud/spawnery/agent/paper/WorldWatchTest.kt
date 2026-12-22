package cloud.spawnery.agent.paper

import cloud.spawnery.agent.pb.ServerMessage
import cloud.spawnery.agent.pb.WatchWorld
import cloud.spawnery.agent.pb.WorldChunk
import cloud.spawnery.agent.pb.WorldChunks
import cloud.spawnery.agent.pb.WorldInfo
import cloud.spawnery.agent.pb.WorldPlayer
import cloud.spawnery.agent.pb.WorldPlayers
import cloud.spawnery.agent.pb.WorldState
import com.google.protobuf.ByteString
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

private const val MAIN = "minecraft:overworld"

private class FakeWorld : ViewedWorlds {
    val loaded = HashSet<Pair<Int, Int>>()
    val versions = HashMap<Pair<Int, Int>, Int>()
    val reads = ArrayList<Pair<Int, Int>>()
    var names = listOf(MAIN)
    var time = 1000L
    var cost = 50_000L
    var chunkBytes = 4
    var people = listOf<WorldPlayer>()
    var located = 0
    var held: ArrayList<() -> Unit>? = null
    var broken = false

    fun load(xs: IntRange, zs: IntRange) = xs.forEach { x -> zs.forEach { z -> loaded += x to z } }

    override fun worlds(): List<WorldState> =
        names.map { WorldState.newBuilder().setName(it).setTime(time).setMaxY(320).build() }

    override fun loaded(world: String, x: Int, z: Int) = world in names && x to z in loaded

    override fun read(world: String, x: Int, z: Int, done: (WorldChunk?, Long) -> Unit) {
        reads += x to z
        val chunk = WorldChunk.newBuilder().setX(x).setZ(z)
            .setHeights(ByteString.copyFrom(ByteArray(chunkBytes) { (versions[x to z] ?: 0).toByte() })).build()
        val answer = { done(chunk.takeUnless { broken }, cost) }
        held?.add(answer) ?: answer()
    }

    override fun locate() {
        located++
    }

    override fun players() = people
}

class WorldWatchTest {
    private val world = FakeWorld()
    private val sent = ArrayList<ServerMessage>()
    private var now = 0L
    private var mspt = 20.0
    private var ready = true
    private val watch = WorldWatch(world, { now }, { mspt }, { ready }) { sent += it }

    private fun ask(id: Long, xs: IntRange, zs: IntRange, name: String = "", stop: Boolean = false) = watch.onWatch(
        WatchWorld.newBuilder().setWatch(id).setWorld(name).setStop(stop)
            .setMinX(xs.first).setMaxX(xs.last).setMinZ(zs.first).setMaxZ(zs.last).build(),
    )

    private fun ticks(n: Int) = repeat(n) {
        now += 50_000_000
        watch.tick()
    }

    private fun batches(): List<WorldChunks> = sent.filter { it.hasWorldChunks() }.map { it.worldChunks }

    private fun chunks(): List<Pair<Int, Int>> = batches().flatMap { b -> b.chunksList.map { it.x to it.z } }

    private fun gone(): List<Pair<Int, Int>> = batches().flatMap { b -> b.goneList.map { it.x to it.z } }

    private fun infos(): List<WorldInfo> = sent.filter { it.hasWorldInfo() }.map { it.worldInfo }

    private fun positions(): List<WorldPlayers> = sent.filter { it.hasWorldPlayers() }.map { it.worldPlayers }

    @Test
    fun `nothing is read or sent before a watch`() {
        world.load(-2..2, -2..2)
        ticks(100)

        assertTrue(world.reads.isEmpty())
        assertTrue(sent.isEmpty())
        assertEquals(0, world.located)
    }

    @Test
    fun `the area is read from its middle outwards and only where it is loaded`() {
        world.load(8..12, 8..12)
        ask(1, 6..14, 6..14)
        ticks(20)

        assertEquals(10 to 10, chunks().first())
        assertEquals(world.loaded, chunks().toSet())
        assertTrue(world.reads.all { it in world.loaded })
        val rings = chunks().take(25).map { maxOf(Math.abs(it.first - 10), Math.abs(it.second - 10)) }
        assertEquals(0, rings.first())
        assertEquals(2, rings.last())
    }

    @Test
    fun `an unseen chunk costs from one millisecond a tick and a seen one from a quarter`() {
        world.load(0..32, 0..32)
        ask(1, 0..32, 0..32)
        ticks(10)
        val fresh = world.reads.size
        assertTrue(fresh in 180..220) { "$fresh reads of 50 us in 10 ticks" }

        ticks(100)
        assertEquals(1089, chunks().size)

        world.reads.clear()
        ticks(100)
        assertTrue(world.reads.size in 450..550) { "${world.reads.size} reads of 50 us in 100 ticks" }
        assertEquals(1089, chunks().size)
    }

    @Test
    fun `a changed chunk is sent again and an unchanged one is not`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        ticks(20)
        sent.clear()
        world.versions[1 to 2] = 7
        ticks(20)

        assertEquals(listOf(1 to 2), chunks())
        assertTrue(world.reads.size > 18)
    }

    @Test
    fun `an unloaded chunk is reported once and sent again when it is back`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        ticks(20)
        sent.clear()
        world.loaded -= 0 to 0
        ticks(20)
        assertEquals(listOf(0 to 0), gone())

        sent.clear()
        world.loaded += 0 to 0
        ticks(20)
        assertEquals(listOf(0 to 0), chunks())
    }

    @Test
    fun `a busy server is left alone and the viewer is told once`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        mspt = 46.0
        ticks(60)
        assertTrue(world.reads.isEmpty())
        assertEquals(listOf(true), infos().map { it.paused }.distinct())

        mspt = 44.0
        ticks(60)
        assertEquals(9, chunks().size)
        assertEquals(false, infos().last().paused)
    }

    @Test
    fun `the lease ends 30 seconds after the last watch`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        ticks(500)
        ask(1, 0..2, 0..2)
        ticks(590)
        sent.clear()
        world.reads.clear()
        ticks(5)
        assertTrue(world.reads.isNotEmpty())

        ticks(10)
        world.reads.clear()
        sent.clear()
        ticks(100)
        assertTrue(world.reads.isEmpty())
        assertTrue(sent.isEmpty())
    }

    @Test
    fun `a stop ends its own watch only`() {
        world.load(0..2, 0..2)
        ask(2, 0..2, 0..2)
        ask(1, 0..0, 0..0, stop = true)
        ticks(10)
        assertEquals(9, chunks().size)

        ask(2, 0..0, 0..0, stop = true)
        world.reads.clear()
        ticks(10)
        assertTrue(world.reads.isEmpty())
    }

    @Test
    fun `a moved area sends only what is new`() {
        world.load(0..9, 0..2)
        ask(1, 0..2, 0..2)
        ticks(20)
        sent.clear()
        ask(1, 1..3, 0..2)
        ticks(20)

        assertEquals(setOf(3 to 0, 3 to 1, 3 to 2), chunks().toSet())
        assertTrue(gone().isEmpty())
    }

    @Test
    fun `a chunk that left the area and came back is sent again`() {
        world.load(0..9, 0..0)
        ask(1, 0..0, 0..0)
        ticks(5)
        ask(1, 9..9, 0..0)
        ticks(5)
        sent.clear()
        ask(1, 0..0, 0..0)
        ticks(5)

        assertEquals(listOf(0 to 0), chunks())
    }

    @Test
    fun `a new watch forgets what was sent`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        ticks(10)
        sent.clear()
        ask(2, 0..2, 0..2)
        ticks(10)
        assertEquals(9, chunks().size)
        assertEquals(setOf(2L), batches().map { it.watch }.toSet())
    }

    @Test
    fun `after a failure the next message sends everything again and what has gone meanwhile`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        ticks(10)
        sent.clear()
        world.reads.clear()
        watch.rest()
        ticks(10)
        assertTrue(world.reads.isEmpty())
        assertTrue(sent.isEmpty())

        world.loaded -= 1 to 1
        ask(1, 0..2, 0..2)
        ticks(10)
        assertEquals(world.loaded, chunks().toSet())
        assertEquals(listOf(1 to 1), gone())
        assertEquals(1, infos().size)
    }

    @Test
    fun `a read that is never answered is made again`() {
        world.load(0..0, 0..0)
        world.held = ArrayList()
        ask(1, 0..0, 0..0)
        ticks(40)
        assertEquals(1, world.reads.size)

        world.held = null
        ticks(300)
        assertEquals(listOf(0 to 0), chunks())
    }

    @Test
    fun `a chunk unloaded right after it was read is not sent as if it were there`() {
        world.load(0..0, 0..0)
        world.held = ArrayList()
        ask(1, 0..0, 0..0)
        ticks(1)
        world.held!!.single()()
        world.loaded.clear()
        ticks(20)

        assertTrue(chunks().isEmpty())
    }

    @Test
    fun `a chunk that cannot be read is left alone for a while`() {
        world.load(0..0, 0..0)
        world.broken = true
        ask(1, 0..0, 0..0)
        ticks(100)
        assertEquals(1, world.reads.size)

        world.broken = false
        ask(1, 0..0, 0..0)
        ticks(150)
        assertEquals(listOf(0 to 0), chunks())
    }

    @Test
    fun `an answer to an earlier watch is dropped`() {
        world.load(0..0, 0..0)
        world.held = ArrayList()
        ask(1, 0..0, 0..0)
        ticks(1)
        val late = world.held!!.toList()
        world.held = null
        world.loaded.clear()
        ask(2, 0..0, 0..0)
        late.forEach { it() }
        ticks(5)

        assertTrue(chunks().isEmpty())
    }

    @Test
    fun `reads that are not answered do not pile up`() {
        world.load(0..32, 0..32)
        world.cost = 1000
        world.held = ArrayList()
        ask(1, 0..32, 0..32)
        ticks(200)

        assertEquals(WorldWatch.MAX_IN_FLIGHT, world.reads.size)
    }

    @Test
    fun `nothing is read while the operator has not taken the last messages`() {
        world.load(0..2, 0..2)
        ask(1, 0..2, 0..2)
        ready = false
        ticks(50)
        assertTrue(world.reads.isEmpty())
        assertTrue(positions().isEmpty())

        ready = true
        ticks(5)
        assertEquals(9, chunks().size)
    }

    @Test
    fun `a batch stays below a quarter of a megabyte`() {
        world.load(0..32, 0..32)
        world.cost = 5_000
        world.chunkBytes = 2_400
        ask(1, 0..32, 0..32)
        ticks(100)

        assertEquals(1089, chunks().size)
        assertTrue(batches().maxOf { it.serializedSize } <= 256 * 1024) { "${batches().maxOf { it.serializedSize }} bytes" }
    }

    @Test
    fun `an area that is too large is cut around its middle and a broken one is empty`() {
        world.load(-60..60, 0..0)
        ask(1, -60..60, 0..0)
        ticks(100)
        assertEquals((-16..16).map { it to 0 }.toSet(), chunks().toSet())

        world.reads.clear()
        watch.onWatch(WatchWorld.newBuilder().setWatch(2).setMinX(Int.MAX_VALUE).setMaxX(Int.MIN_VALUE).build())
        ticks(20)
        assertTrue(world.reads.isEmpty())
    }

    @Test
    fun `the worlds are named at the start, on a change and now and then for the time`() {
        ask(1, 0..0, 0..0)
        ticks(1)
        assertEquals(listOf(MAIN), infos().map { it.world })

        world.time += 24
        ticks(100)
        assertEquals(1, infos().size)

        world.names = listOf(MAIN, "minecraft:arena")
        ticks(21)
        assertEquals(2, infos().last().worldsCount)

        ticks(200)
        assertEquals(3, infos().size)
    }

    @Test
    fun `an unknown world is named as empty`() {
        world.load(0..0, 0..0)
        ask(1, 0..0, 0..0, name = "minecraft:gone")
        ticks(10)

        assertEquals("", infos().first().world)
        assertEquals(1, infos().first().worldsCount)
        assertTrue(world.reads.isEmpty())
    }

    @Test
    fun `a world that is unloaded takes its chunks with it`() {
        world.names = listOf(MAIN, "minecraft:arena")
        world.load(0..1, 0..0)
        ask(1, 0..1, 0..0, name = "minecraft:arena")
        ticks(10)
        world.names = listOf(MAIN)
        ticks(30)

        assertEquals(setOf(0 to 0, 1 to 0), gone().toSet())
        assertEquals("", infos().last().world)
    }

    @Test
    fun `players are sent four times a second and only when something moved`() {
        fun at(x: Double) = listOf(WorldPlayer.newBuilder().setUuid("u").setName("mossy").setX(x).build())
        world.people = at(0.0)
        ask(1, 0..0, 0..0)
        repeat(20) {
            world.people = at(it.toDouble())
            ticks(1)
        }
        assertEquals(4, positions().size)
        assertEquals(4, world.located)

        sent.clear()
        ticks(40)
        assertTrue(positions().size <= 1)

        world.people = emptyList()
        sent.clear()
        ticks(10)
        assertEquals(listOf(0), positions().map { it.playersCount })
    }
}
