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
    fun `a pending seat nobody logs in for lapses after 30 seconds`() {
        seats.put(SKYDUEL_1, ALICE)
        assertEquals(1, seats.total())
        assertEquals(listOf(ALICE), seats.seated(SKYDUEL_1))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
        assertEquals(SKYDUEL_1, seats.of(ALICE))

        now += 29_999
        assertFalse(seats.expire())
        assertEquals(1, seats.total())
        assertEquals(SKYDUEL_1, seats.awaitedIn(ALICE))

        now += 1
        assertNull(seats.awaitedIn(ALICE))
        assertTrue(seats.expire())
        assertEquals(0, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertNull(seats.of(ALICE))
        assertNull(seats.arrived(ALICE))
    }

    @Test
    fun `a login seen keeps the seat for the long bound`() {
        seats.put(SKYDUEL_1, ALICE)
        now += 20_000
        seats.loginSeen(ALICE)

        now += 299_999
        assertFalse(seats.expire())
        assertEquals(SKYDUEL_1, seats.awaitedIn(ALICE))

        now += 1
        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))

        seats.put(SKYDUEL_1, ALICE)
        now += 30_000
        seats.loginSeen(ALICE)
        assertTrue(seats.expire(), "a login seen after the short bound kept the seat")
    }

    @Test
    fun `a login seen leaves an away seat to its rejoin time`() {
        seated(SKYDUEL_1, ALICE)
        seats.left(ALICE, rejoinMillis = 60_000)

        now += 50_000
        seats.loginSeen(ALICE)
        now += 10_000

        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))
    }

    @Test
    fun `a repeated order renews the short bound before the login and the long one after`() {
        seats.put(SKYDUEL_1, ALICE)
        now += 20_000
        seats.renew(ALICE)
        now += 29_999
        assertFalse(seats.expire())
        now += 1
        assertTrue(seats.expire(), "a renewed seat nobody logged in for outlived its 30 seconds")

        seats.put(SKYDUEL_1, ALICE)
        seats.loginSeen(ALICE)
        now += 200_000
        seats.renew(ALICE)
        now += 299_999
        assertFalse(seats.expire())
        now += 1
        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))
    }

    @Test
    fun `an away seat asked for again survives 45 seconds without a login`() {
        seated(SKYDUEL_1, ALICE)
        seats.left(ALICE, rejoinMillis = 60_000)

        now += 50_000
        seats.renew(ALICE)
        now += 45_000
        assertFalse(seats.expire(), "a player held behind a slow connect lost the seat they came back to")
        assertEquals(SKYDUEL_1, seats.awaitedIn(ALICE))

        now += MatchSeats.PENDING_MILLIS - 45_001
        assertFalse(seats.expire())
        now += 1
        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))
    }

    @Test
    fun `a second seat on this server keeps the long bound of a login already seen`() {
        seats.put(SKYDUEL_1, ALICE)
        seats.loginSeen(ALICE)
        now += 10_000
        seats.put(SKYDUEL_2, ALICE)

        now += 289_999
        assertFalse(seats.expire(), "a player in the configuration phase lost the seat they were moved to")
        assertEquals(SKYDUEL_2, seats.awaitedIn(ALICE))
        now += 1
        assertTrue(seats.expire())

        seats.put(SKYDUEL_1, ALICE)
        now += 10_000
        seats.put(SKYDUEL_2, ALICE)
        now += 29_999
        assertFalse(seats.expire())
        now += 1
        assertTrue(seats.expire(), "a seat nobody logged in for took a long bound over")
    }

    @Test
    fun `an away seat counts for its rejoin time and is gone after it`() {
        seated(SKYDUEL_1, ALICE)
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
        seated(SKYDUEL_1, ALICE)

        assertEquals(SKYDUEL_1, seats.left(ALICE, rejoinMillis = 0))
        assertEquals(0, seats.total())
        assertNull(seats.of(ALICE))
        assertNull(seats.left(ALICE, rejoinMillis = 0))
    }

    @Test
    fun `dropping a match drops its seats`() {
        seated(SKYDUEL_1, ALICE)
        seats.put(SKYDUEL_1, BOB)
        seats.put(SKYDUEL_2, CAROL)

        seats.drop(SKYDUEL_1)

        assertEquals(1, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertNull(seats.of(ALICE))
        assertNull(seats.of(BOB))
        assertEquals(SKYDUEL_2, seats.of(CAROL))
    }

    @Test
    fun `a player holds one seat`() {
        seats.put(SKYDUEL_1, ALICE)
        seated(SKYDUEL_2, ALICE)

        assertEquals(1, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_2))
    }

    @Test
    fun `an arrival turns a waiting seat present and only a waiting one`() {
        seats.put(SKYDUEL_1, ALICE)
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

    @Test
    fun `a moving seat is listed under the new match and read as the old one`() {
        seated(SKYDUEL_1, ALICE)

        seats.move(SKYDUEL_2, ALICE)
        seats.move(SKYDUEL_2, BOB)

        assertEquals(2, seats.total())
        assertEquals(listOf(ALICE, BOB), seats.seated(SKYDUEL_2))
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))
        assertEquals(SKYDUEL_2, seats.of(ALICE))
        assertEquals(SKYDUEL_1, seats.presentIn(ALICE))
        assertNull(seats.presentIn(BOB))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_1))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_2))
        assertNull(seats.awaitedIn(ALICE))
        assertNull(seats.arrived(ALICE), "a moving seat was taken up by an arrival")
    }

    @Test
    fun `moved makes it present`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        assertEquals(SKYDUEL_2, seats.moved(ALICE))

        assertEquals(SKYDUEL_2, seats.presentIn(ALICE))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_2))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
        assertNull(seats.moved(ALICE))
    }

    @Test
    fun `the old match ending leaves the move standing`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        assertEquals(emptyList<UUID>(), seats.drop(SKYDUEL_1))

        assertEquals(SKYDUEL_2, seats.of(ALICE))
        assertNull(seats.presentIn(ALICE))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
        assertEquals(listOf(ALICE), seats.seated(SKYDUEL_2))
        assertEquals(SKYDUEL_2, seats.moved(ALICE))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_2))
    }

    @Test
    fun `the new match ending removes the seat`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)
        seats.move(SKYDUEL_2, BOB)

        assertEquals(listOf(ALICE), seats.drop(SKYDUEL_2), "the players who lost a present seat with it")

        assertEquals(0, seats.total())
        assertNull(seats.of(ALICE))
        assertNull(seats.presentIn(ALICE))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
        assertNull(seats.moved(ALICE))
    }

    @Test
    fun `a quit during the move leaves an away seat in the new match`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        assertEquals(SKYDUEL_2, seats.left(ALICE, rejoinMillis = 60_000))

        assertNull(seats.presentIn(ALICE))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
        assertEquals(SKYDUEL_2, seats.awaitedIn(ALICE))
        assertNull(seats.moved(ALICE))
        now += 60_000
        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))
    }

    @Test
    fun `a released moving seat ends at the quit`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        assertFalse(seats.release(SKYDUEL_2, ALICE))
        assertEquals(SKYDUEL_2, seats.of(ALICE))

        assertEquals(SKYDUEL_2, seats.left(ALICE, rejoinMillis = 60_000))
        assertEquals(0, seats.total())
    }

    @Test
    fun `a moving seat taken back is present again in the match it leaves`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        seats.back(ALICE, switching = false)

        assertEquals(SKYDUEL_1, seats.of(ALICE))
        assertEquals(SKYDUEL_1, seats.presentIn(ALICE))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_1))
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_2))
        assertNull(seats.moved(ALICE))
        assertEquals(1, seats.total())
    }

    @Test
    fun `a seat taken back keeps the release of the seat it left`() {
        seated(SKYDUEL_1, ALICE)
        assertFalse(seats.release(SKYDUEL_1, ALICE))
        seats.move(SKYDUEL_2, ALICE)
        seats.back(ALICE, switching = false)

        assertEquals(SKYDUEL_1, seats.left(ALICE, rejoinMillis = 60_000))
        assertNull(seats.of(ALICE), "a released seat taken back took the rejoin time")

        seated(SKYDUEL_1, BOB)
        assertFalse(seats.release(SKYDUEL_1, BOB))
        seats.move(SKYDUEL_2, BOB)
        seats.move(TOWER_1, BOB)
        seats.back(BOB, switching = true)

        assertEquals(listOf(BOB), seats.seated(SKYDUEL_1))
        assertEquals(SKYDUEL_1, seats.moved(BOB))
        assertEquals(SKYDUEL_1, seats.left(BOB, rejoinMillis = 60_000))
        assertNull(seats.of(BOB), "a released seat moved back took the rejoin time")
    }

    @Test
    fun `a seat taken back that was not released keeps the rejoin time`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)
        seats.back(ALICE, switching = true)
        seats.moved(ALICE)

        seats.left(ALICE, rejoinMillis = 60_000)

        assertEquals(SKYDUEL_1, seats.awaitedIn(ALICE))
    }

    @Test
    fun `a second move replaces the target and keeps the old match`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        seats.move(TOWER_1, ALICE)

        assertEquals(1, seats.total())
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_2))
        assertEquals(listOf(ALICE), seats.seated(TOWER_1))
        assertEquals(SKYDUEL_1, seats.presentIn(ALICE))
        assertEquals(listOf(ALICE), seats.present(SKYDUEL_1))
        assertEquals(TOWER_1, seats.moved(ALICE))
        assertEquals(emptyList<UUID>(), seats.present(SKYDUEL_1))
    }

    @Test
    fun `a moving seat does not expire`() {
        seated(SKYDUEL_1, ALICE)
        seats.move(SKYDUEL_2, ALICE)

        seats.renew(ALICE)
        now += 10 * MatchSeats.PENDING_MILLIS

        assertFalse(seats.expire())
        assertEquals(SKYDUEL_1, seats.presentIn(ALICE))
        assertEquals(SKYDUEL_2, seats.moved(ALICE))
    }

    @Test
    fun `a marked seat is listed beyond the seats and not among them`() {
        seats.put(SKYDUEL_1, ALICE)
        seats.put(SKYDUEL_1, BOB, beyond = true)

        assertEquals(listOf(ALICE), seats.seated(SKYDUEL_1))
        assertEquals(listOf(BOB), seats.beyond(SKYDUEL_1))
        assertTrue(seats.isBeyond(BOB))
        assertFalse(seats.isBeyond(ALICE))
        assertEquals(2, seats.total())
        assertEquals(SKYDUEL_1, seats.of(BOB))
        assertEquals(SKYDUEL_1, seats.awaitedIn(BOB))

        assertEquals(SKYDUEL_1, seats.arrived(BOB))
        assertEquals(listOf(BOB), seats.present(SKYDUEL_1))
        assertEquals(SKYDUEL_1, seats.presentIn(BOB))
    }

    @Test
    fun `a marked seat lapses and waits out its away time as any other`() {
        seats.put(SKYDUEL_1, ALICE, beyond = true)
        now += 29_999
        assertFalse(seats.expire())
        now += 1
        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))
        assertEquals(emptyList<UUID>(), seats.beyond(SKYDUEL_1))

        seats.put(SKYDUEL_1, ALICE, beyond = true)
        seats.arrived(ALICE)
        seats.left(ALICE, rejoinMillis = 60_000)
        assertEquals(SKYDUEL_1, seats.awaitedIn(ALICE))
        assertEquals(listOf(ALICE), seats.beyond(SKYDUEL_1))

        seats.renew(ALICE)
        assertTrue(seats.isBeyond(ALICE), "a renewed seat lost its mark")
        now += MatchSeats.PENDING_MILLIS - 1
        assertFalse(seats.expire())
        now += 1
        assertTrue(seats.expire())
        assertNull(seats.of(ALICE))
    }

    @Test
    fun `a marked seat taken back from a move returns marked`() {
        seats.put(SKYDUEL_1, ALICE, beyond = true)
        seats.arrived(ALICE)
        seats.move(SKYDUEL_2, ALICE)

        assertFalse(seats.isBeyond(ALICE))
        assertTrue(seats.leavesBeyond(ALICE))
        assertEquals(listOf(ALICE), seats.seated(SKYDUEL_2))

        seats.back(ALICE, switching = false)

        assertEquals(listOf(ALICE), seats.beyond(SKYDUEL_1))
        assertEquals(emptyList<UUID>(), seats.seated(SKYDUEL_1))

        seated(SKYDUEL_1, BOB)
        seats.move(SKYDUEL_2, BOB)
        seats.move(TOWER_1, BOB, beyond = true)
        assertEquals(listOf(BOB), seats.beyond(TOWER_1))
        assertFalse(seats.leavesBeyond(BOB))
        seats.back(BOB, switching = true)
        assertEquals(SKYDUEL_1, seats.moved(BOB))
        assertEquals(listOf(BOB), seats.seated(SKYDUEL_1), "an ordinary seat came back marked")

        seats.move(SKYDUEL_2, BOB)
        seats.back(BOB, switching = false, beyond = true)
        assertEquals(listOf(ALICE, BOB), seats.beyond(SKYDUEL_1))
    }

    private fun seated(match: String, player: UUID) {
        seats.put(match, player)
        assertEquals(match, seats.arrived(player))
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val SKYDUEL_2 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e02"
        const val TOWER_1 = "7a3b5d1e-9c2f-4e6a-8b10-2d4f6a8c0e01"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
        val BOB: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-000000000b0b")
        val CAROL: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-0000000ca201")
    }
}
