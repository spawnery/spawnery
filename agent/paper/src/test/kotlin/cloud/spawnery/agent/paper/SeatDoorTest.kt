package cloud.spawnery.agent.paper

import net.kyori.adventure.text.TranslatableComponent
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

class SeatDoorTest {
    @Test
    fun `a login with a seat is admitted`() = assertTrue(SeatDoor.admits(alreadyRefused = false, hasSeat = true))

    @Test
    fun `a login without a seat is refused`() = assertFalse(SeatDoor.admits(alreadyRefused = false, hasSeat = false))

    @Test
    fun `a login another plugin refused stays refused`() {
        assertFalse(SeatDoor.admits(alreadyRefused = true, hasSeat = true))
        assertFalse(SeatDoor.admits(alreadyRefused = true, hasSeat = false))
    }

    @Test
    fun `the refusal is translatable under spawnery_join_seat`() {
        val refusal = SeatDoor.refusal() as TranslatableComponent
        assertEquals("spawnery.join.seat", refusal.key())
        assertEquals(SeatDoor.KEY, refusal.key())
        assertEquals("This server is joined through a match.", refusal.fallback())
        assertTrue(refusal.arguments().isEmpty())
    }
}
