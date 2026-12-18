package cloud.spawnery.agent.paper

import net.kyori.adventure.text.TranslatableComponent
import org.bukkit.Location
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

class HoldingWorldTest {
    private val spawn = Location(null, 0.5, 64.0, 0.5)
    private val holding = HoldingWorld("world") { spawn }
    private val arena = MatchWorlds.name("0b7e3c1e-5d0a-4c55-9a8e-6f1d2c3b4a59", "arena")

    @Test
    fun `the holding world is protected and a match world is not`() {
        assertTrue(holding.protects("world"))
        assertFalse(holding.protects(arena))
        assertFalse(holding.protects("world_nether"))
    }

    @Test
    fun `every login lands at the holding world's spawn`() {
        val first = holding.spawnAt()
        assertEquals(Location(null, 0.5, 64.0, 0.5), first)

        first.add(100.0, 0.0, 0.0)

        assertEquals(Location(null, 0.5, 64.0, 0.5), holding.spawnAt(), "a listener moved the spawn for everybody")
    }

    @Test
    fun `a login lands where the spawn is now`() {
        assertEquals(Location(null, 0.5, 64.0, 0.5), holding.spawnAt())

        spawn.x = 40.5

        assertEquals(Location(null, 40.5, 64.0, 0.5), holding.spawnAt())
    }

    @Test
    fun `no damage in the holding world`() {
        assertEquals(HoldingWorld.Damage.CANCELLED, holding.damage("world", player = true, void = false))
        assertEquals(HoldingWorld.Damage.CANCELLED, holding.damage("world", player = false, void = false))
        assertEquals(HoldingWorld.Damage.ALLOWED, holding.damage(arena, player = true, void = false))
        assertEquals(HoldingWorld.Damage.ALLOWED, holding.damage(arena, player = true, void = true))
    }

    @Test
    fun `a player below the holding world goes back to its spawn and a mob is left to fall`() {
        assertEquals(HoldingWorld.Damage.BACK_TO_SPAWN, holding.damage("world", player = true, void = true))
        assertEquals(HoldingWorld.Damage.ALLOWED, holding.damage("world", player = false, void = true))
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
