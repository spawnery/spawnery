package cloud.spawnery.agent.paper

import cloud.spawnery.agent.api.ServerInfo
import cloud.spawnery.agent.api.ServerPhase
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.UUID

class WayOutTest {
    private var now = 1_000_000L
    private val wayOut = WayOut { now }

    @Test
    fun `a seated player is never kicked`() {
        assertFalse(wayOut.check(ALICE, seated = true, somewhereToGo = true))
        now += 60_000
        assertFalse(wayOut.check(ALICE, seated = true, somewhereToGo = false))
    }

    @Test
    fun `an unseated player with somewhere to go is kicked 5 seconds after first seen unseated and not before`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = true))
        now += 4_000
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = true))
        now += 999
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = true))
        now += 1
        assertTrue(wayOut.check(ALICE, seated = false, somewhereToGo = true))
    }

    @Test
    fun `room that appears after the 5 seconds kicks at once`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        now += 12_000
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        assertTrue(wayOut.check(ALICE, seated = false, somewhereToGo = true))
    }

    @Test
    fun `a seat at 3 seconds cancels the kick`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = true))
        now += 3_000
        assertFalse(wayOut.check(ALICE, seated = true, somewhereToGo = true))
        now += 2_000
        assertFalse(wayOut.check(ALICE, seated = true, somewhereToGo = true))
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = true), "the grace began again at the new loss")
        now += 5_000
        assertTrue(wayOut.check(ALICE, seated = false, somewhereToGo = true))
    }

    @Test
    fun `an unseated player with nowhere to go is kicked after 30 seconds and not before`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        now += 29_999
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        now += 1
        assertTrue(wayOut.check(ALICE, seated = false, somewhereToGo = false))
    }

    @Test
    fun `a player seated again inside the 30 seconds is not kicked`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        now += 20_000
        assertFalse(wayOut.check(ALICE, seated = true, somewhereToGo = false))
        now += 20_000
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false), "the wait began again at the new loss")
        now += 29_999
        assertFalse(wayOut.check(ALICE, seated = true, somewhereToGo = false))
    }

    @Test
    fun `a quit forgets when the player was first seen unseated`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        now += 29_000
        wayOut.forget(ALICE)
        now += 1_000
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
    }

    @Test
    fun `nobody is kicked after shutdown`() {
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        assertFalse(wayOut.check(BOB, seated = false, somewhereToGo = true))
        wayOut.shutDown()
        now += 60_000
        assertFalse(wayOut.check(ALICE, seated = false, somewhereToGo = false))
        assertFalse(wayOut.check(BOB, seated = false, somewhereToGo = true))
    }

    @Test
    fun `somewhere to go is a registered server with a free slot in a group without matches`() {
        val matchGroups = setOf("skyduel")
        val closed = setOf("lobby-2")
        fun go(vararg servers: ServerInfo) =
            WayOut.somewhereToGo(servers.toList(), closed, matchGroups::contains, fallbackGroups = emptyList())

        assertTrue(go(server("lobby-1", "lobby", players = 3, slots = 4)))
        assertFalse(go(server("lobby-1", "lobby", players = 4, slots = 4)), "a full server")
        assertFalse(go(server("lobby-1", "lobby", players = 0, slots = 4, registered = false)), "an unregistered server")
        assertFalse(go(server("lobby-2", "lobby", players = 0, slots = 4)), "a server whose door is closed")
        assertFalse(go(server("skyduel-1", "skyduel", players = 0, slots = 4)), "a match host")
        assertFalse(go())
    }

    @Test
    fun `with fallback groups named, room counts only in one of them`() {
        val matchGroups = setOf("skyduel")
        val closed = setOf("hub-2")
        // skyduel first, as a proxy may list it; private-rooms is on-demand and so not in a backend's picture.
        val fallbacks = listOf("skyduel", "hub", "private-rooms")
        fun go(vararg servers: ServerInfo) =
            WayOut.somewhereToGo(servers.toList(), closed, matchGroups::contains, fallbacks)

        assertFalse(go(server("tower-1", "tower", players = 0, slots = 4)), "room only in a group no proxy falls back to")
        assertTrue(go(server("tower-1", "tower", players = 0, slots = 4), server("hub-1", "hub", players = 3, slots = 4)))
        assertFalse(go(server("hub-1", "hub", players = 4, slots = 4)), "a full fallback server")
        assertFalse(go(server("hub-2", "hub", players = 0, slots = 4)), "a fallback server whose door is closed")
        assertFalse(go(server("hub-1", "hub", players = 0, slots = 4, registered = false)), "an unregistered fallback server")
        assertFalse(go(server("skyduel-1", "skyduel", players = 0, slots = 4)), "a fallback group that hosts matches")
        assertFalse(
            WayOut.somewhereToGo(listOf(server("tower-1", "tower", players = 0, slots = 4)), closed, matchGroups::contains, listOf("private-rooms")),
            "the only fallback group is one the picture does not show",
        )
    }

    @Test
    fun `an empty fallback list keeps the rule for any group without matches`() {
        val tower = server("tower-1", "tower", players = 0, slots = 4)
        assertTrue(WayOut.somewhereToGo(listOf(tower), emptySet(), { false }, emptyList()))
    }

    private fun server(name: String, group: String, players: Int, slots: Int, registered: Boolean = true) =
        ServerInfo(name, group, ServerPhase.READY, players, slots, registered, "", emptyMap(), "", 0)

    private companion object {
        val ALICE: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000a")
        val BOB: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000b")
    }
}
