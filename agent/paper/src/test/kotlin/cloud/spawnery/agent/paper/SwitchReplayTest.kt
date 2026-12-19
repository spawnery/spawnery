package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

class SwitchReplayTest {
    private val calls = mutableListOf<String>()
    private val warnings = mutableListOf<Pair<String, Throwable>>()
    private val replay = SwitchReplay("spawnery-agent", setOf("LuckPerms"), warn = { message, error -> warnings += message to error })

    private fun heard(plugin: String, enabled: Boolean = true, call: () -> Unit = { calls += plugin }) =
        Heard(plugin, { enabled }, call)

    @Test
    fun `listeners are called in the order given`() {
        replay.deliver("PlayerQuitEvent", listOf(heard("tower"), heard("skyduel"), heard("Chat")))

        assertEquals(listOf("tower", "skyduel", "Chat"), calls)
    }

    @Test
    fun `the agent's own listeners are skipped`() {
        replay.deliver("PlayerJoinEvent", listOf(heard("tower"), heard("spawnery-agent"), heard("skyduel")))

        assertEquals(listOf("tower", "skyduel"), calls)
    }

    @Test
    fun `a plugin on the skip list is skipped, and a name differing in case is not`() {
        replay.deliver("PlayerQuitEvent", listOf(heard("LuckPerms"), heard("luckperms"), heard("tower")))

        assertEquals(listOf("luckperms", "tower"), calls)
    }

    @Test
    fun `a disabled plugin is skipped`() {
        replay.deliver("PlayerQuitEvent", listOf(heard("tower", enabled = false), heard("skyduel")))

        assertEquals(listOf("skyduel"), calls)
    }

    @Test
    fun `a listener that throws is warned about and the rest still run`() {
        val boom = IllegalStateException("boom")
        replay.deliver(
            "PlayerQuitEvent",
            listOf(heard("tower"), heard("skyduel") { throw boom }, heard("Chat")),
        )

        assertEquals(listOf("tower", "Chat"), calls)
        assertEquals(1, warnings.size)
        val (message, error) = warnings.single()
        assertEquals(boom, error)
        assertTrue("PlayerQuitEvent" in message, message)
        assertTrue("skyduel" in message, message)
    }

    @Test
    fun `heardBy leaves out the agent and skipped plugins and names each plugin once, sorted`() {
        assertEquals(
            listOf("Chat", "skyduel", "tower"),
            SwitchReplay.heardBy(
                "spawnery-agent",
                setOf("LuckPerms"),
                listOf("tower", "spawnery-agent", "LuckPerms", "skyduel", "tower", "Chat", "skyduel"),
            ),
        )
        assertEquals(emptyList<String>(), SwitchReplay.heardBy("spawnery-agent", setOf("LuckPerms"), listOf("spawnery-agent", "LuckPerms")))
    }

    @Test
    fun `skipFrom splits, trims and drops empties`() {
        assertEquals(setOf("LuckPerms", "ViaVersion"), SwitchReplay.skipFrom(" LuckPerms, ,ViaVersion "))
        assertEquals(emptySet<String>(), SwitchReplay.skipFrom(null))
        assertEquals(emptySet<String>(), SwitchReplay.skipFrom(""))
    }
}
