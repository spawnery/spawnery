package cloud.spawnery.agent.paper

import cloud.spawnery.agent.pb.WorldChunk
import com.google.protobuf.ByteString
import java.nio.ByteBuffer

enum class BlockKind {
    AIR,

    /** Looked through: glass, plants, torches. */
    CLEAR,

    /** Lies on the block below it and hides its colour: snow, carpets. */
    COVER,
    LEAVES,
    TRUNK,
    SOLID,
}

/** [color] is 0xRRGGBB, [light] what the block gives off. */
class BlockLook(val color: Int, val light: Int, val kind: BlockKind)

/** The blocks of one chunk; x and z run from 0 to 15. */
interface BlockColumns {
    val minY: Int

    /** Exclusive. */
    val maxY: Int

    /** The topmost block that stops motion or holds a fluid; below [minY] if there is none. */
    fun top(x: Int, z: Int): Int

    fun look(x: Int, y: Int, z: Int): BlockLook
}

object WorldColumns {
    const val NOTHING: Short = Short.MIN_VALUE

    private const val COLUMNS = 256

    /** With [roofed] the search starts below the first air under the topmost block. */
    fun encode(x: Int, z: Int, blocks: BlockColumns, roofed: Boolean): WorldChunk = Encoder(blocks, roofed).run(x, z)

    private class Encoder(private val blocks: BlockColumns, private val roofed: Boolean) {
        private val heights = ByteBuffer.allocate(COLUMNS * 2)
        private val top = ByteArray(COLUMNS)
        private val side = ByteArray(COLUMNS)
        private val light = ByteArray(COLUMNS / 2)
        private val ground = ByteBuffer.allocate(COLUMNS * 2)
        private val groundTop = ByteArray(COLUMNS)
        private val leaves = ByteArray(COLUMNS)

        // At most 64: a block's colour is one of the game's map colours.
        private val palette = LinkedHashMap<Int, Byte>()
        private var leafy = false

        fun run(chunkX: Int, chunkZ: Int): WorldChunk {
            for (z in 0..15) for (x in 0..15) column(z * 16 + x, x, z)
            val chunk = WorldChunk.newBuilder()
                .setX(chunkX)
                .setZ(chunkZ)
                .setHeights(ByteString.copyFrom(heights.array()))
                .setTop(ByteString.copyFrom(top))
                .setSide(ByteString.copyFrom(side))
                .setLight(ByteString.copyFrom(light))
                .setPalette(colors())
            if (leafy) {
                chunk.setGround(ByteString.copyFrom(ground.array()))
                    .setGroundTop(ByteString.copyFrom(groundTop))
                    .setLeaves(ByteString.copyFrom(leaves))
            }
            return chunk.build()
        }

        private fun column(i: Int, x: Int, z: Int) {
            val y = surface(x, z)
            if (y < blocks.minY) {
                heights.putShort(i * 2, NOTHING)
                ground.putShort(i * 2, NOTHING)
                return
            }
            val block = blocks.look(x, y, z)
            val above = if (y + 1 < blocks.maxY) blocks.look(x, y + 1, z) else null
            val color = if (above?.kind == BlockKind.COVER) above.color else block.color
            heights.putShort(i * 2, y.toShort())
            top[i] = place(color)
            val shine = maxOf(block.light, above?.light ?: 0)
            light[i / 2] = (light[i / 2].toInt() or (shine shl (i % 2 * 4))).toByte()
            if (block.kind == BlockKind.LEAVES) {
                crown(i, x, y, z, block)
                return
            }
            val below = if (y > blocks.minY) blocks.look(x, y - 1, z) else block
            side[i] = place(if (below.kind.isGround()) below.color else block.color)
            ground.putShort(i * 2, y.toShort())
            groundTop[i] = top[i]
        }

        private fun crown(i: Int, x: Int, y: Int, z: Int, leaf: BlockLook) {
            leafy = true
            var low = y
            var g = y - 1
            var last = leaf
            var block: BlockLook? = null
            while (g >= blocks.minY) {
                val found = blocks.look(x, g, z)
                if (found.kind == BlockKind.SOLID) {
                    block = found
                    break
                }
                if (found.kind == BlockKind.LEAVES) low = g
                last = found
                g--
            }
            leaves[i] = minOf(y - low + 1, 255).toByte()
            side[i] = place(if (block != null && last.kind == BlockKind.TRUNK) last.color else leaf.color)
            ground.putShort(i * 2, if (block == null) NOTHING else g.toShort())
            groundTop[i] = place(
                when {
                    block == null -> leaf.color
                    last.kind == BlockKind.COVER -> last.color
                    else -> block.color
                },
            )
        }

        private fun surface(x: Int, z: Int): Int {
            var y = blocks.top(x, z)
            if (roofed) while (y >= blocks.minY && blocks.look(x, y, z).kind != BlockKind.AIR) y--
            while (y >= blocks.minY && !blocks.look(x, y, z).kind.isSurface()) y--
            return y
        }

        private fun BlockKind.isGround() = this == BlockKind.SOLID || this == BlockKind.TRUNK

        private fun BlockKind.isSurface() = isGround() || this == BlockKind.LEAVES

        private fun place(color: Int): Byte = palette.getOrPut(color) { palette.size.toByte() }

        private fun colors(): ByteString {
            val out = ByteBuffer.allocate(palette.size * 3)
            for (color in palette.keys) out.put((color shr 16).toByte()).put((color shr 8).toByte()).put(color.toByte())
            return ByteString.copyFrom(out.array())
        }
    }
}
