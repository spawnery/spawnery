package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test

class BukkitSwitchingTest {
    @Test
    fun `the pinned paper-api has both constructors a switch replays with`() {
        assertEquals(emptyList<String>(), BukkitSwitching.missingEvents())
    }
}
