package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.assertThrows

class MatchWorldsTest {
    @Test
    fun `a world name is the id, an underscore and the name`() {
        assertEquals("${ID_A}_arena", MatchWorlds.name(ID_A, "arena"))
        assertEquals("${ID_A}_9-lives_2", MatchWorlds.name(ID_A, "9-lives_2"))
        assertEquals("${ID_A}_${"a".repeat(32)}", MatchWorlds.name(ID_A, "a".repeat(32)))
    }

    @Test
    fun `a name outside the pattern is refused`() {
        for (name in listOf("", "Arena", "a/b", "a".repeat(33), "_arena", "-arena", "are na", "arena.")) {
            assertThrows<IllegalArgumentException>("\"$name\"") { MatchWorlds.name(ID_A, name) }
        }
    }

    @Test
    fun `a key value with a match prefix names its match`() {
        assertEquals(ID_A, MatchWorlds.matchOf("${ID_A}_arena"))
        assertEquals(ID_A, MatchWorlds.matchOf(MatchWorlds.name(ID_A, "arena_nether")))
        assertEquals(ID_A, MatchWorlds.matchOf("${ID_A}_"))
    }

    @Test
    fun `a world without the prefix, or with an uppercase id, names none`() {
        for (value in listOf("world", "world_nether", "arena", ID_A, "${ID_A.uppercase()}_arena", "x${ID_A}_arena", "${ID_A.dropLast(1)}_arena", "")) {
            assertNull(MatchWorlds.matchOf(value), "\"$value\"")
            assertNull(MatchWorlds.setOf(value), "\"$value\"")
        }
    }

    @Test
    fun `a key with a namespace names none`() {
        for (key in listOf("minecraft:${ID_A}_arena", "tower:${ID_A}_arena", "tower_${ID_A}_arena")) {
            assertNull(MatchWorlds.matchOf(key), key)
            assertNull(MatchWorlds.setOf(key), key)
        }
        assertEquals(ID_A, MatchWorlds.matchOf("${ID_A}_arena"))
    }

    @Test
    fun `a name ending in nether or the end is read as that sibling`() {
        assertEquals(ID_A, MatchWorlds.setOf("${ID_A}_nether"))
        assertEquals(ID_A, MatchWorlds.setOf("${ID_A}_the_end"))
        assertEquals(
            MatchWorlds.setOf(MatchWorlds.name(ID_A, "arena")),
            MatchWorlds.setOf(MatchWorlds.name(ID_A, "arena_nether")),
        )
    }

    @Test
    fun `the nether and end of a set belong to the set`() {
        val set = MatchWorlds.name(ID_A, "arena")

        assertEquals(set, MatchWorlds.setOf(set))
        assertEquals(set, MatchWorlds.setOf(MatchWorlds.name(ID_A, "arena${MatchWorlds.NETHER}")))
        assertEquals(set, MatchWorlds.setOf(MatchWorlds.name(ID_A, "arena${MatchWorlds.END}")))
        assertEquals(
            "${set}_nether",
            MatchWorlds.setOf("${set}_nether${MatchWorlds.NETHER}"),
            "only one suffix is stripped",
        )
        assertEquals(MatchWorlds.name(ID_A, "other"), MatchWorlds.setOf(MatchWorlds.name(ID_A, "other")))
    }

    private companion object {
        const val ID_A = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
    }
}
