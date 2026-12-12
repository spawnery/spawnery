package cloud.spawnery.agent.paper

import java.util.UUID

/**
 * The seats of this server's matches, at most one per player. A seat is
 * pending (granted, the player is not here yet), present, or away (the player
 * quit inside the match's rejoin time). Not thread-safe: [MatchHosts] calls it
 * only under its lock.
 */
internal class MatchSeats(private val clockMillis: () -> Long) {
    private enum class State { PENDING, PRESENT, AWAY }

    private class Seat(val match: String, var state: State, var until: Long, var released: Boolean = false)

    private val byPlayer = HashMap<UUID, Seat>()
    private val byMatch = HashMap<String, LinkedHashSet<UUID>>()

    fun seated(match: String): List<UUID> = byMatch[match].orEmpty().toList()

    fun present(match: String): List<UUID> = byMatch[match].orEmpty().filter { byPlayer.getValue(it).state == State.PRESENT }

    fun presentIn(player: UUID): String? = byPlayer[player]?.takeIf { it.state == State.PRESENT }?.match

    /** The match of a pending or away seat still inside its time. */
    fun awaitedIn(player: UUID): String? = waiting(player)?.match

    fun of(player: UUID): String? = byPlayer[player]?.match

    fun total(): Int = byPlayer.size

    fun put(match: String, player: UUID, present: Boolean) {
        remove(player)
        byPlayer[player] =
            if (present) Seat(match, State.PRESENT, Long.MAX_VALUE) else Seat(match, State.PENDING, clockMillis() + PENDING_MILLIS)
        byMatch.getOrPut(match) { LinkedHashSet() } += player
    }

    fun renew(player: UUID) {
        val seat = byPlayer[player] ?: return
        seat.released = false
        if (seat.state != State.PRESENT) {
            seat.state = State.PENDING
            seat.until = maxOf(seat.until, clockMillis() + PENDING_MILLIS)
        }
    }

    fun release(match: String, player: UUID): Boolean {
        val seat = byPlayer[player]?.takeIf { it.match == match } ?: return false
        if (seat.state == State.PRESENT) {
            seat.released = true
            return false
        }
        remove(player)
        return true
    }

    fun arrived(player: UUID): String? {
        val seat = waiting(player) ?: return null
        seat.state = State.PRESENT
        seat.until = Long.MAX_VALUE
        return seat.match
    }

    fun left(player: UUID, rejoinMillis: Long): String? {
        val seat = byPlayer[player]?.takeIf { it.state == State.PRESENT } ?: return null
        if (rejoinMillis > 0 && !seat.released) {
            seat.state = State.AWAY
            seat.until = clockMillis() + rejoinMillis
        } else {
            remove(player)
        }
        return seat.match
    }

    fun drop(match: String) {
        byMatch.remove(match)?.forEach(byPlayer::remove)
    }

    fun expire(): Boolean {
        val now = clockMillis()
        val gone = byPlayer.filterValues { it.state != State.PRESENT && now >= it.until }.keys
        gone.forEach(::remove)
        return gone.isNotEmpty()
    }

    private fun waiting(player: UUID): Seat? =
        byPlayer[player]?.takeIf { it.state != State.PRESENT && clockMillis() < it.until }

    private fun remove(player: UUID) {
        val seat = byPlayer.remove(player) ?: return
        val players = byMatch[seat.match] ?: return
        players -= player
        if (players.isEmpty()) byMatch.remove(seat.match)
    }

    companion object {
        /** The bound `PendingSeats` uses for a login that never completes. */
        const val PENDING_MILLIS = 300_000L

        /** The operator's `MaxSeatsPerServer`: it discards a report with more seats whole. */
        const val MAX_SEATS = 4096
    }
}
