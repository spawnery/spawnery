package cloud.spawnery.agent

import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.NetworkState
import cloud.spawnery.agent.pb.ServerState
import java.util.UUID
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class FullBypassTest {
    private val player = UUID.randomUUID()
    private val asked = mutableListOf<Pair<UUID, String>>()

    private fun bypass(answer: Boolean = true, state: NetworkState.Builder = NetworkState.newBuilder()): FullBypass {
        val mirror = NetworkMirror()
        mirror.apply(state.build())
        return FullBypass(mirror) { id, node ->
            asked += id to node
            answer
        }
    }

    private fun duels(): NetworkState.Builder = NetworkState.newBuilder()
        .addServers(ServerState.newBuilder().setName("duels-a").setGroup("duels"))
        .addMatches(MatchState.newBuilder().setId("m").setServer("duels-a"))

    @Test
    fun `the permission names the group`() = assertEquals("spawnery.join.full.duels", FullBypass.permission("duels"))

    @Test
    fun `it asks for the group of the match's server`() {
        assertTrue(bypass(true, duels()).appliesTo(player, "m"))
        assertEquals(listOf(player to "spawnery.join.full.duels"), asked)
    }

    @Test
    fun `it returns what the platform answers`() {
        assertFalse(bypass(false, duels()).appliesTo(player, "m"))
        assertEquals(1, asked.size)
    }

    @Test
    fun `an unknown match applies no bypass`() {
        assertFalse(bypass(true, duels()).appliesTo(player, "other"))
        assertEquals(emptyList(), asked)
    }

    @Test
    fun `a match on an unknown server applies no bypass`() {
        val state = NetworkState.newBuilder().addMatches(MatchState.newBuilder().setId("m").setServer("gone"))
        assertFalse(bypass(true, state).appliesTo(player, "m"))
        assertEquals(emptyList(), asked)
    }

    @Test
    fun `a server without a group applies no bypass`() {
        val state = NetworkState.newBuilder()
            .addServers(ServerState.newBuilder().setName("duels-a"))
            .addMatches(MatchState.newBuilder().setId("m").setServer("duels-a"))
        assertFalse(bypass(true, state).appliesTo(player, "m"))
        assertEquals(emptyList(), asked)
    }
}
