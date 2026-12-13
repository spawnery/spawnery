package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test

class PortalRuleTest {
    private val loaded = mutableSetOf(
        HOLDING, "the_nether", "the_end",
        ARENA, ARENA_NETHER, ARENA_END,
        "${SKYDUEL_1}_lobby", "${TOWER_1}_arena", "${TOWER_1}_arena_nether", "${TOWER_1}_arena_the_end",
    )

    private fun route(from: String, kind: PortalKind, proposed: String? = null) =
        route(from, kind, HOLDING, loaded::contains, proposed)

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
        assertEquals(Route.Nowhere, route("${SKYDUEL_1}_lobby", PortalKind.NETHER), "another set of the same match")
        loaded += SKYDUEL_1
        assertEquals(Route.Nowhere, route("${SKYDUEL_1}_nether", PortalKind.NETHER), "a world named only by the match id")
        assertEquals(Route.To("${TOWER_1}_arena_nether"), route("${TOWER_1}_arena", PortalKind.NETHER))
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
    fun `a gateway or another portal may move within its world and nowhere else`() {
        for (kind in listOf(PortalKind.GATEWAY, PortalKind.OTHER)) {
            assertEquals(Route.Unchanged, route(ARENA_END, kind, proposed = ARENA_END), "$kind")
            assertEquals(Route.Unchanged, route(ARENA_END, kind), "$kind, the server names no world")
            assertEquals(Route.Nowhere, route(ARENA_END, kind, proposed = ARENA), "$kind, even into its own set")
            assertEquals(Route.Nowhere, route(ARENA, kind, proposed = "the_end"), "$kind")
        }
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
