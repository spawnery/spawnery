package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Test
import java.util.UUID

class RespawnRuleTest {
    private val seats = mutableMapOf<UUID, String>()
    private val rule = RespawnRule(seats::get)

    @Test
    fun `a respawn inside the match is left alone`() {
        assertNull(respawnWorld(SKYDUEL_1, ARENA, ARENA_NETHER), "a bed in the match's nether")
        assertNull(respawnWorld(SKYDUEL_1, ARENA_END, ARENA))
        assertNull(respawnWorld(SKYDUEL_1, ARENA, "${SKYDUEL_1}_lobby"), "another set of the same match")

        seats[ALICE] = SKYDUEL_1
        rule.died(ALICE, ARENA)
        assertNull(rule.respawn(ALICE, death = true, proposed = ARENA))
    }

    @Test
    fun `a respawn that would leave the match lands in the world the player died in`() {
        assertEquals(ARENA, respawnWorld(SKYDUEL_1, ARENA, "world"), "the holding world")
        assertEquals(ARENA_NETHER, respawnWorld(SKYDUEL_1, ARENA_NETHER, "${TOWER_1}_arena"), "a bed in another match")

        seats[ALICE] = SKYDUEL_1
        rule.died(ALICE, ARENA_NETHER)
        assertEquals(ARENA_NETHER, rule.respawn(ALICE, death = true, proposed = "world"))
        assertNull(rule.respawn(ALICE, death = true, proposed = "world"), "a death serves one respawn")

        rule.died(ALICE, ARENA)
        assertNull(rule.respawn(ALICE, death = false, proposed = "world"), "leaving the end is not a death respawn")
        assertNull(rule.respawn(ALICE, death = true, proposed = "world"), "and it takes the death along")
    }

    @Test
    fun `an unseated player's respawn is left alone`() {
        assertNull(respawnWorld(null, ARENA, "world"))

        rule.died(ALICE, ARENA)
        assertNull(rule.respawn(ALICE, death = true, proposed = "world"), "the match ended under them")
    }

    @Test
    fun `a death outside the match's worlds is left alone`() {
        assertNull(respawnWorld(SKYDUEL_1, "world", "world"), "the holding world")
        assertNull(respawnWorld(SKYDUEL_1, "${TOWER_1}_arena", "world"), "a world of another match")
        assertNull(respawnWorld(SKYDUEL_1, null, "world"), "no death seen")

        seats[ALICE] = SKYDUEL_1
        assertNull(rule.respawn(ALICE, death = true, proposed = "world"))
    }

    @Test
    fun `a player who quits takes their death along`() {
        seats[ALICE] = SKYDUEL_1
        rule.died(ALICE, ARENA)
        rule.forget(ALICE)
        assertNull(rule.respawn(ALICE, death = true, proposed = "world"))
    }

    @Test
    fun `leaving an end drops the death and lands where the portal rule says`() {
        seats[ALICE] = SKYDUEL_1
        rule.died(ALICE, ARENA)
        val asked = mutableListOf<Pair<String, String>>()
        assertEquals(ARENA, rule.leaveEnd(ALICE, ARENA_END, "world") { end, proposed -> asked += end to proposed; ARENA })
        assertEquals(listOf(ARENA_END to "world"), asked)
        assertNull(rule.respawn(ALICE, death = true, proposed = "world"), "the death went with the exit")
        assertNull(rule.leaveEnd(ALICE, ARENA_END, ARENA) { _, _ -> null }, "a respawn the rule keeps")
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val TOWER_1 = "7a3b5d1e-9c2f-4e6a-8b10-2d4f6a8c0e01"
        const val ARENA = "${SKYDUEL_1}_arena"
        const val ARENA_NETHER = "${SKYDUEL_1}_arena_nether"
        const val ARENA_END = "${SKYDUEL_1}_arena_the_end"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
    }
}
