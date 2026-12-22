package cloud.spawnery.agent.paper

import org.bukkit.ChunkSnapshot
import org.bukkit.Material
import org.bukkit.Tag
import org.bukkit.block.data.BlockData

/** Not thread-safe: one thread evaluates all snapshots. */
class BlockLooks {
    private val known = HashMap<BlockData, BlockLook>()

    fun of(data: BlockData): BlockLook = known.getOrPut(data) {
        val material = data.material
        val color = data.mapColor.asRGB()
        BlockLook(color, data.lightEmission, kindOf(material, color))
    }

    private fun kindOf(material: Material, color: Int): BlockKind = when {
        material.isAir -> BlockKind.AIR
        Tag.LEAVES.isTagged(material) -> BlockKind.LEAVES
        Tag.LOGS.isTagged(material) -> BlockKind.TRUNK
        material == Material.SNOW || material == Material.LILY_PAD || material == Material.MOSS_CARPET ||
            Tag.WOOL_CARPETS.isTagged(material) -> BlockKind.COVER
        // The game has no map colour for glass and the like.
        color == 0 -> BlockKind.CLEAR
        material == Material.WATER || material == Material.LAVA || material.isSolid -> BlockKind.SOLID
        else -> BlockKind.CLEAR
    }
}

/** [snapshot] must have been taken with its heightmap. */
class SnapshotColumns(
    private val snapshot: ChunkSnapshot,
    private val looks: BlockLooks,
    override val minY: Int,
    override val maxY: Int,
) : BlockColumns {
    // In a world that starts above 0 the game throws on being asked for the highest block (26.3).
    override fun top(x: Int, z: Int): Int = if (minY > 0) maxY - 1 else snapshot.getHighestBlockYAt(x, z)

    override fun look(x: Int, y: Int, z: Int): BlockLook = looks.of(snapshot.getBlockData(x, y, z))
}
