package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

class PortalRuleTest {
    private val loaded = mutableSetOf(
        HOLDING, "the_nether", "the_end",
        ARENA, ARENA_NETHER, ARENA_END,
        "${SKYDUEL_1}_lobby", "${TOWER_1}_arena", "${TOWER_1}_arena_nether", "${TOWER_1}_arena_the_end",
    )
    private val refused = mutableSetOf<String>()
    private val rule = PortalRule(HOLDING, refused::contains)

    private fun route(from: String, kind: PortalKind, proposed: String? = null) =
        route(from, kind, HOLDING, loaded::contains, proposed)

    private fun exit(end: String, proposed: String) = rule.exitEnd(end, proposed, loaded::contains)

    @Test
    fun `a nether portal links the two halves of a set`() {
        assertEquals(Route.To(ARENA_NETHER), route(ARENA, PortalKind.NETHER))
        assertEquals(Route.To(ARENA), route(ARENA_NETHER, PortalKind.NETHER))
        assertEquals(Route.Nowhere, route(ARENA_END, PortalKind.NETHER), "a nether portal built in the end")
    }

    @Test
    fun `an end portal leads to the set's end and its exit back`() {
        assertEquals(Route.To(ARENA_END), route(ARENA, PortalKind.END))
        assertEquals(Route.To(ARENA), route(ARENA_END, PortalKind.END))
        assertEquals(Route.Nowhere, route(ARENA_NETHER, PortalKind.END), "an end portal built in the nether")
    }

    @Test
    fun `a portal to a world that is not loaded leads nowhere`() {
        loaded.remove(ARENA_NETHER)
        assertEquals(Route.Nowhere, route(ARENA, PortalKind.NETHER))
        loaded.remove(ARENA)
        assertEquals(Route.Nowhere, route(ARENA_END, PortalKind.END), "the exit of an end whose overworld is gone")
        assertEquals(Route.Nowhere, route("${SKYDUEL_1}_lobby", PortalKind.END), "a set with no end")
    }

    @Test
    fun `a portal never leads to another set or the server's own nether`() {
        loaded.remove(ARENA_NETHER)
        loaded.remove(ARENA_END)
        for (kind in listOf(PortalKind.NETHER, PortalKind.END)) {
            assertEquals(Route.Nowhere, route(ARENA, kind), "with $kind loaded only for another match and the server")
        }
        loaded += SKYDUEL_1
        assertEquals(Route.Nowhere, route("${SKYDUEL_1}_nether", PortalKind.NETHER), "a world named only by the match id")
        assertEquals(Route.To("${TOWER_1}_arena_nether"), route("${TOWER_1}_arena", PortalKind.NETHER))

        val xNether = "${SKYDUEL_1}_x_nether"
        loaded += listOf("${SKYDUEL_1}_x", xNether, "${xNether}_the_end", "${xNether}_nether")
        assertEquals(Route.Nowhere, route("${xNether}_the_end", PortalKind.END), "into set x, from an end read as set x_nether's")
        assertEquals(Route.Nowhere, route("${xNether}_nether", PortalKind.NETHER), "into set x, from a nether read as set x_nether's")
        assertEquals(Route.To(xNether), route("${SKYDUEL_1}_x", PortalKind.NETHER), "set x keeps its own nether")
    }

    @Test
    fun `a portal in the holding world leads nowhere`() {
        for (kind in PortalKind.entries) {
            assertEquals(Route.Nowhere, route(HOLDING, kind, proposed = HOLDING), "$kind")
        }
    }

    @Test
    fun `a portal in a plain world is left alone`() {
        for (kind in PortalKind.entries) {
            assertEquals(Route.Unchanged, route("the_nether", kind, proposed = HOLDING), "$kind")
            assertEquals(Route.Unchanged, route("the_end", kind), "$kind")
        }
    }

    @Test
    fun `nothing is sent from a plain world into a match's worlds`() {
        for (kind in PortalKind.entries) {
            assertEquals(Route.Nowhere, route("the_nether", kind, proposed = ARENA), "$kind")
            assertEquals(Route.Nowhere, route("the_end", kind, proposed = "${TOWER_1}_arena_the_end"), "$kind")
        }
    }

    @Test
    fun `a gateway or another portal may move within its world and nowhere else`() {
        for (kind in listOf(PortalKind.GATEWAY, PortalKind.OTHER)) {
            assertEquals(Route.Unchanged, route(ARENA_END, kind, proposed = ARENA_END), "$kind")
            assertEquals(Route.Unchanged, route(ARENA_END, kind), "$kind, the server names no world")
            assertEquals(Route.Nowhere, route(ARENA_END, kind, proposed = ARENA), "$kind, even into its own set")
            assertEquals(Route.Nowhere, route(ARENA, kind, proposed = "the_end"), "$kind")
        }
    }

    @Test
    fun `a portal into a world the agent refuses leads nowhere`() {
        assertEquals(Route.To(ARENA_NETHER), rule.route(ARENA, PortalKind.NETHER, null, loaded::contains))
        refused += ARENA_NETHER
        assertEquals(Route.Nowhere, rule.route(ARENA, PortalKind.NETHER, null, loaded::contains))
        refused += ARENA
        assertEquals(Route.Nowhere, rule.route(ARENA_END, PortalKind.END, null, loaded::contains))
    }

    @Test
    fun `leaving the end keeps a respawn that stays in the set`() {
        assertNull(exit(ARENA_END, ARENA), "a bed in the set's overworld")
        assertNull(exit(ARENA_END, ARENA_NETHER), "an anchor in the set's nether")
    }

    @Test
    fun `leaving the end lands at the set's spawn when the respawn would leave the set`() {
        assertEquals(ARENA, exit(ARENA_END, HOLDING))
        assertEquals(ARENA, exit(ARENA_END, "${SKYDUEL_1}_lobby"), "another set of the same match")
        assertEquals(ARENA, exit(ARENA_END, "${TOWER_1}_arena"))
    }

    @Test
    fun `leaving an end whose overworld is gone or refused stays at the end's spawn`() {
        loaded.remove(ARENA)
        assertEquals(ARENA_END, exit(ARENA_END, HOLDING))
        loaded += ARENA
        refused += ARENA
        assertEquals(ARENA_END, exit(ARENA_END, HOLDING))
        refused += ARENA_NETHER
        assertEquals(ARENA_END, exit(ARENA_END, ARENA_NETHER), "a bed in a world being torn down")
    }

    @Test
    fun `leaving an end that is being torn down keeps the server's respawn`() {
        refused += setOf(ARENA, ARENA_NETHER, ARENA_END)
        assertNull(exit(ARENA_END, HOLDING))
        assertNull(exit(ARENA_END, ARENA))
    }

    @Test
    fun `leaving an end outside the matches is left alone`() {
        assertNull(exit("the_end", HOLDING))
        assertNull(exit("the_end", ARENA))
    }

    @Test
    fun `leaving a match's end shows no credits`() {
        assertFalse(rule.showsCredits(ARENA_END))
        assertFalse(rule.showsCredits("${TOWER_1}_arena_the_end"))
        refused += ARENA_END
        assertFalse(rule.showsCredits(ARENA_END), "an end being torn down")
        assertTrue(rule.showsCredits("the_end"))
    }

    @Test
    fun `an arrival in an end stands on vanilla's platform`() {
        assertEquals(Arrival.OnPlatform(Spot(100, 48, 0)), arrival(intoEnd = true, player = true, proposed = Spot(100, 49, 0)))
        assertEquals(
            Arrival.OnPlatform(Spot(100, 48, 0)),
            arrival(intoEnd = true, player = false, proposed = Spot(100, 50, 0)),
            "Paper proposes any other entity a block higher",
        )
    }

    @Test
    fun `an arrival anywhere else is the target's spawn`() {
        assertEquals(Arrival.Spawn, arrival(intoEnd = false, player = true, proposed = Spot(16, 69, 0)))
        assertEquals(Arrival.Spawn, arrival(intoEnd = true, player = true, proposed = null))
    }

    @Test
    fun `the platform is five by five obsidian with three blocks of air above`() {
        val blocks = platform(Spot(100, 48, 0))
        assertEquals(100, blocks.size)
        assertEquals((98..102).flatMap { x -> (-2..2).map { z -> Spot(x, 48, z) } }.toSet(), blocks.filterValues { it }.keys)
        assertEquals(setOf(49, 50, 51), blocks.filterValues { !it }.keys.map { it.y }.toSet())
        assertEquals(setOf(98, 99, 100, 101, 102), blocks.keys.map { it.x }.toSet())
    }

    private companion object {
        const val HOLDING = "overworld"
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val TOWER_1 = "7a3b5d1e-9c2f-4e6a-8b10-2d4f6a8c0e01"
        const val ARENA = "${SKYDUEL_1}_arena"
        const val ARENA_NETHER = "${SKYDUEL_1}_arena_nether"
        const val ARENA_END = "${SKYDUEL_1}_arena_the_end"
    }
}
