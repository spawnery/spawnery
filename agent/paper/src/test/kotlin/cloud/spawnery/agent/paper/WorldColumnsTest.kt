package cloud.spawnery.agent.paper

import cloud.spawnery.agent.pb.WorldChunk
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

private val AIR = BlockLook(0, 0, BlockKind.AIR)
private val GRASS = BlockLook(0x7FB238, 0, BlockKind.SOLID)
private val DIRT = BlockLook(0x976D4D, 0, BlockKind.SOLID)
private val STONE = BlockLook(0x707070, 0, BlockKind.SOLID)
private val LEAF = BlockLook(0x007C00, 0, BlockKind.LEAVES)
private val LOG = BlockLook(0x8F7748, 0, BlockKind.TRUNK)
private val GLASS = BlockLook(0, 0, BlockKind.CLEAR)
private val FERN = BlockLook(0x007C00, 0, BlockKind.CLEAR)
private val TORCH = BlockLook(0, 14, BlockKind.CLEAR)
private val SNOW = BlockLook(0xFFFFFF, 0, BlockKind.COVER)
private val LAMP = BlockLook(0xD87F33, 15, BlockKind.SOLID)

/** Columns are written from [minY] up; the topmost block is the last one that stops motion. */
private class Blocks(override val minY: Int = -64, override val maxY: Int = 320) : BlockColumns {
    val columns = Array(256) { listOf<BlockLook>() }

    fun all(vararg blocks: BlockLook) = apply { columns.fill(blocks.toList()) }

    fun at(x: Int, z: Int, vararg blocks: BlockLook) = apply { columns[z * 16 + x] = blocks.toList() }

    override fun top(x: Int, z: Int): Int =
        minY + columns[z * 16 + x].indexOfLast { it.kind != BlockKind.AIR && it.kind != BlockKind.COVER && it !== TORCH && it !== FERN }

    override fun look(x: Int, y: Int, z: Int): BlockLook {
        check(y in minY until maxY) { "read y $y outside the world" }
        return columns[z * 16 + x].getOrElse(y - minY) { AIR }
    }
}

class WorldColumnsTest {
    private fun WorldChunk.height(i: Int) = short(heights.byteAt(i * 2), heights.byteAt(i * 2 + 1))

    private fun WorldChunk.groundAt(i: Int) = short(ground.byteAt(i * 2), ground.byteAt(i * 2 + 1))

    private fun WorldChunk.color(place: Byte): Int {
        val at = (place.toInt() and 0xFF) * 3
        return (0..2).fold(0) { sum, n -> sum shl 8 or (palette.byteAt(at + n).toInt() and 0xFF) }
    }

    private fun WorldChunk.lightAt(i: Int) = light.byteAt(i / 2).toInt() shr (i % 2 * 4) and 0xF

    private fun short(high: Byte, low: Byte) = (high.toInt() shl 8) or (low.toInt() and 0xFF)

    private fun encode(blocks: Blocks, roofed: Boolean = false) = WorldColumns.encode(3, -7, blocks, roofed)

    @Test
    fun `a flat chunk has its height, both colours and no leaves`() {
        val chunk = encode(Blocks().all(STONE, DIRT, GRASS))

        assertEquals(3, chunk.x)
        assertEquals(-7, chunk.z)
        assertEquals(listOf(512, 256, 256, 128), listOf(chunk.heights, chunk.top, chunk.side, chunk.light).map { it.size() })
        assertEquals(-62, chunk.height(0))
        assertEquals(-62, chunk.height(255))
        assertEquals(GRASS.color, chunk.color(chunk.top.byteAt(17)))
        assertEquals(DIRT.color, chunk.color(chunk.side.byteAt(17)))
        assertEquals(6, chunk.palette.size())
        assertTrue(listOf(chunk.ground, chunk.groundTop, chunk.leaves).all { it.isEmpty })
    }

    @Test
    fun `x runs first`() {
        val chunk = encode(Blocks().all(STONE).at(5, 2, STONE, STONE, STONE))

        assertEquals(-62, chunk.height(2 * 16 + 5))
        assertEquals(-64, chunk.height(5 * 16 + 2))
    }

    @Test
    fun `a column without blocks says so`() {
        val chunk = encode(Blocks().all(STONE).at(0, 0).at(1, 0, GLASS, GLASS))

        assertEquals(-32768, chunk.height(0))
        assertEquals(-32768, chunk.height(1))
        assertEquals(-64, chunk.height(2))
    }

    @Test
    fun `a crown keeps the ground below it`() {
        val chunk = encode(Blocks().all(DIRT, GRASS).at(4, 0, DIRT, GRASS, FERN, AIR, LEAF, LEAF))

        assertEquals(listOf(512, 256, 256), listOf(chunk.ground, chunk.groundTop, chunk.leaves).map { it.size() })
        assertEquals(-59, chunk.height(4))
        assertEquals(LEAF.color, chunk.color(chunk.top.byteAt(4)))
        assertEquals(LEAF.color, chunk.color(chunk.side.byteAt(4)))
        assertEquals(-63, chunk.groundAt(4))
        assertEquals(GRASS.color, chunk.color(chunk.groundTop.byteAt(4)))
        assertEquals(2, chunk.leaves.byteAt(4).toInt())
        assertEquals(0, chunk.leaves.byteAt(5).toInt())
        assertEquals(-63, chunk.groundAt(5))
    }

    @Test
    fun `a trunk that reaches the ground gives the side its colour`() {
        val chunk = encode(
            Blocks().all(DIRT)
                .at(0, 0, DIRT, LOG, LOG, LEAF)
                .at(1, 0, DIRT, AIR, LOG, LEAF),
        )

        assertEquals(LOG.color, chunk.color(chunk.side.byteAt(0)))
        assertEquals(-64, chunk.groundAt(0))
        assertEquals(1, chunk.leaves.byteAt(0).toInt())
        assertEquals(LEAF.color, chunk.color(chunk.side.byteAt(1)))
    }

    @Test
    fun `a crown over nothing has no ground`() {
        val chunk = encode(Blocks().all(DIRT).at(0, 0, AIR, AIR, LEAF))

        assertEquals(-62, chunk.height(0))
        assertEquals(-32768, chunk.groundAt(0))
        assertEquals(1, chunk.leaves.byteAt(0).toInt())
    }

    @Test
    fun `glass is looked through`() {
        val chunk = encode(Blocks().all(STONE, GRASS, AIR, GLASS))

        assertEquals(-63, chunk.height(0))
        assertEquals(GRASS.color, chunk.color(chunk.top.byteAt(0)))
    }

    @Test
    fun `snow colours the block or the crown it lies on`() {
        val chunk = encode(Blocks().all(DIRT, GRASS, SNOW).at(1, 0, DIRT, AIR, LEAF, SNOW))

        assertEquals(-63, chunk.height(0))
        assertEquals(SNOW.color, chunk.color(chunk.top.byteAt(0)))
        assertEquals(DIRT.color, chunk.color(chunk.side.byteAt(0)))
        assertEquals(SNOW.color, chunk.color(chunk.top.byteAt(1)))
        assertEquals(LEAF.color, chunk.color(chunk.side.byteAt(1)))
    }

    @Test
    fun `a lamp shines and so does a torch on the ground`() {
        val chunk = encode(Blocks().all(STONE).at(2, 0, STONE, LAMP).at(3, 0, STONE, TORCH))

        assertEquals(listOf(0, 0, 15, 14, 0), (0..4).map { chunk.lightAt(it) })
    }

    @Test
    fun `under a roof the surface is below the first air`() {
        val chunk = encode(
            Blocks().all(STONE, DIRT, AIR, AIR, STONE, STONE)
                .at(1, 0, STONE, STONE, STONE)
                .at(2, 0, AIR, AIR, STONE),
            roofed = true,
        )

        assertEquals(-63, chunk.height(0))
        assertEquals(DIRT.color, chunk.color(chunk.top.byteAt(0)))
        assertEquals(-32768, chunk.height(1))
        assertEquals(-32768, chunk.height(2))
    }

    @Test
    fun `a block at the top of the world is read without looking above it`() {
        val chunk = encode(Blocks(minY = 0, maxY = 2).all(STONE, GRASS))

        assertEquals(1, chunk.height(0))
    }
}
