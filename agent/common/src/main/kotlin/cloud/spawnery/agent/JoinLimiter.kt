package cloud.spawnery.agent

import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/** A server's request burst is 8, refilling one a second, and its plugins share it. */
internal const val JOIN_PAUSE_MILLIS: Long = 2_000

/** Per player: one join in flight, and none within [JOIN_PAUSE_MILLIS] of the last that went out. */
internal class JoinLimiter(private val clock: () -> Long) {
    private data class Last(val sentAt: Long, val answered: Boolean)

    private val last = ConcurrentHashMap<UUID, Last>()

    fun tryStart(player: UUID): Boolean {
        val now = clock()
        last.values.removeIf { it.answered && now - it.sentAt >= JOIN_PAUSE_MILLIS }
        return last.putIfAbsent(player, Last(now, answered = false)) == null
    }

    fun answered(player: UUID) {
        val now = clock()
        last.computeIfPresent(player) { _, held ->
            if (now - held.sentAt >= JOIN_PAUSE_MILLIS) null else held.copy(answered = true)
        }
    }

    fun held(): Int = last.size
}
