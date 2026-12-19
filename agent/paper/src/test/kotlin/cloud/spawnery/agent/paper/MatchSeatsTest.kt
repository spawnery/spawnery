package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.UUID

class MatchSeatsTest {
    private var now = 1_000_000L
    private val seats = MatchSeats { now }

    @Test
    fun `a pending seat counts and expires after 300 seconds`() {
        seats.put(SKYDUEL_1, ALICE, present = false)
        assertEquals(1, seats.total())
        assertEquals(listOf(ALICE), seats.seated(SKYDUEL_1))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
        assertEquals(SKYDUEL_1, seats.of(ALICE))

        now += 299_999
        assertFalse(seats.expire())
        assertEquals(1, seats.total())

        now += 1
        assertTrue(seats.expire())
        assertEquals(0, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertNull(seats.of(ALICE))
        assertNull(seats.arrived(ALICE))
    }

    @Test
    fun `an away seat counts for its rejoin time and is gone after it`() {
        seats.put(SKYDUEL_1, ALICE, present = true)
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_1))

        assertEquals(SKYDUEL_1, seats.left(ALICE, rejoinMillis = 60_000))
        assertEquals(1, seats.total())
        assertEquals(listOf(ALICE), seats.seated(SKYDUEL_1))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))

        now += 59_999
        assertFalse(seats.expire())
        assertEquals(1, seats.total())

        now += 1
        assertTrue(seats.expire())
        assertEquals(0, seats.total())
        assertNull(seats.of(ALICE))
    }

    @Test
    fun `a rejoin time of zero removes the seat at the quit`() {
        seats.put(SKYDUEL_1, ALICE, present = true)

        assertEquals(SKYDUEL_1, seats.left(ALICE, rejoinMillis = 0))
        assertEquals(0, seats.total())
        assertNull(seats.of(ALICE))
        assertNull(seats.left(ALICE, rejoinMillis = 0))
    }

    @Test
    fun `dropping a match drops its seats`() {
        seats.put(SKYDUEL_1, ALICE, present = true)
        seats.put(SKYDUEL_1, BOB, present = false)
        seats.put(SKYDUEL_2, CAROL, present = false)

        seats.drop(SKYDUEL_1)

        assertEquals(1, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertNull(seats.of(ALICE))
        assertNull(seats.of(BOB))
        assertEquals(SKYDUEL_2, seats.of(CAROL))
    }

    @Test
    fun `a player holds one seat`() {
        seats.put(SKYDUEL_1, ALICE, present = false)
        seats.put(SKYDUEL_2, ALICE, present = true)

        assertEquals(1, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_2))
    }

    @Test
    fun `an arrival turns a waiting seat present and only a waiting one`() {
        seats.put(SKYDUEL_1, ALICE, present = false)
        assertEquals(SKYDUEL_1, seats.arrived(ALICE))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_1))
        assertNull(seats.arrived(ALICE), "a present seat arrived again")

        seats.left(ALICE, rejoinMillis = 60_000)
        now += 30_000
        assertEquals(SKYDUEL_1, seats.arrived(ALICE))

        seats.left(ALICE, rejoinMillis = 60_000)
        now += 60_000
        assertNull(seats.arrived(ALICE), "a seat past its rejoin time was taken up")
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val SKYDUEL_2 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e02"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
        val BOB: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-000000000b0b")
        val CAROL: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-0000000ca201")
    }
}
