package cloud.spawnery.agent.paper

import net.kyori.adventure.text.TranslatableComponent
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

class HoldingWorldTest {
    @Test
    fun `the holding world is protected and a match world is not`() {
        val holding = HoldingWorld("world") { error("no spawn is read here") }

        assertTrue(holding.protects("world"))
        assertFalse(holding.protects(MatchWorlds.name("0b7e3c1e-5d0a-4c55-9a8e-6f1d2c3b4a59", "arena")))
        assertFalse(holding.protects("world_nether"))
    }

    @Test
    fun `the message is translatable under spawnery_match_ended`() {
        val message = MatchEnded.message() as TranslatableComponent
        assertEquals("spawnery.match.ended", message.key())
        assertEquals(MatchEnded.KEY, message.key())
        assertEquals("Your match has ended.", message.fallback())
        assertTrue(message.arguments().isEmpty())
    }
}
