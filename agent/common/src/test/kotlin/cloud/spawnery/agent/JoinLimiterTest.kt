package cloud.spawnery.agent

import java.util.UUID
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class JoinLimiterTest {
    private var now = 0L
    private val limiter = JoinLimiter { now }
    private val alex: UUID = UUID.nameUUIDFromBytes("alex".toByteArray())
    private val steve: UUID = UUID.nameUUIDFromBytes("steve".toByteArray())

    @Test
    fun `an answer after the pause forgets the player at once`() {
        assertTrue(limiter.tryStart(alex))
        now += JOIN_PAUSE_MILLIS

        limiter.answered(alex)

        assertEquals(0, limiter.held())
    }

    @Test
    fun `an answer inside the pause is forgotten at the next start of anyone`() {
        assertTrue(limiter.tryStart(alex))
        limiter.answered(alex)
        now += JOIN_PAUSE_MILLIS

        assertTrue(limiter.tryStart(steve))

        assertEquals(1, limiter.held())
    }

    @Test
    fun `an unanswered join holds its player however long the answer takes`() {
        assertTrue(limiter.tryStart(alex))
        now += 60_000

        assertFalse(limiter.tryStart(alex))
        assertEquals(1, limiter.held())
    }
}
