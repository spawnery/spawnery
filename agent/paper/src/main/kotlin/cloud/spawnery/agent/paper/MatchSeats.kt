package cloud.spawnery.agent.paper

import java.util.UUID

/**
 * The seats of this server's matches, at most one per player. A seat is
 * pending (granted, the player is not here yet), present, away (the player
 * quit inside the match's rejoin time), or moving (the player is here and
 * being switched into its match; until [moved], they count as present in the
 * match they leave). Not thread-safe: [MatchHosts] calls it only under its
 * lock.
 */
internal class MatchSeats(private val clockMillis: () -> Long) {
    private enum class State { PENDING, PRESENT, AWAY, MOVING }

    private class Seat(
        val match: String,
        var state: State,
        var until: Long,
        var released: Boolean = false,
        var from: String? = null,
    ) {
        val waits: Boolean get() = state == State.PENDING || state == State.AWAY
    }

    private val byPlayer = HashMap<UUID, Seat>()
    private val byMatch = HashMap<String, LinkedHashSet<UUID>>()
    private val movingOut = HashMap<String, LinkedHashSet<UUID>>()

    fun seated(match: String): List<UUID> = byMatch[match].orEmpty().toList()

    fun present(match: String): List<UUID> =
        byMatch[match].orEmpty().filter { byPlayer.getValue(it).state == State.PRESENT } + movingOut[match].orEmpty()

    fun presentIn(player: UUID): String? {
        val seat = byPlayer[player] ?: return null
        return when (seat.state) {
            State.PRESENT -> seat.match
            State.MOVING -> seat.from
            State.PENDING, State.AWAY -> null
        }
    }

    /** The match of a present seat, or the one a moving seat goes to. */
    fun heldHere(player: UUID): String? = byPlayer[player]?.takeIf { !it.waits }?.match

    fun moving(player: UUID): Boolean = byPlayer[player]?.state == State.MOVING

    /** The match of a pending or away seat still inside its time. */
    fun awaitedIn(player: UUID): String? = waiting(player)?.match

    fun of(player: UUID): String? = byPlayer[player]?.match

    fun total(): Int = byPlayer.size

    fun put(match: String, player: UUID) {
        remove(player)
        add(player, Seat(match, State.PENDING, clockMillis() + PENDING_MILLIS))
    }

    /** Not for the match [player] is present in while no seat of theirs moves: that seat is renewed. */
    fun move(match: String, player: UUID) {
        val from = presentIn(player)
        remove(player)
        add(player, Seat(match, State.MOVING, Long.MAX_VALUE, from = from))
        if (from != null) movingOut.getOrPut(from) { LinkedHashSet() } += player
    }

    fun moved(player: UUID): String? {
        val seat = byPlayer[player]?.takeIf { it.state == State.MOVING } ?: return null
        unlinkFrom(player, seat)
        seat.state = State.PRESENT
        return seat.match
    }

    fun renew(player: UUID) {
        val seat = byPlayer[player] ?: return
        seat.released = false
        if (seat.waits) {
            seat.state = State.PENDING
            seat.until = maxOf(seat.until, clockMillis() + PENDING_MILLIS)
        }
    }

    fun release(match: String, player: UUID): Boolean {
        val seat = byPlayer[player]?.takeIf { it.match == match } ?: return false
        if (!seat.waits) {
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

    /** A moving seat is left as a present seat of the match it goes to. */
    fun left(player: UUID, rejoinMillis: Long): String? {
        val seat = byPlayer[player]?.takeIf { !it.waits } ?: return null
        unlinkFrom(player, seat)
        if (rejoinMillis > 0 && !seat.released) {
            seat.state = State.AWAY
            seat.until = clockMillis() + rejoinMillis
        } else {
            remove(player)
        }
        return seat.match
    }

    /**
     * A seat moving out of [match] stays, moving from nowhere. Returns the
     * players whose seat was moving into [match] from one they were present in.
     */
    fun drop(match: String): List<UUID> {
        movingOut.remove(match)?.forEach { byPlayer[it]?.from = null }
        val players = byMatch.remove(match).orEmpty()
        val unseated = players.filter { byPlayer[it]?.from != null }
        for (player in players) byPlayer.remove(player)?.let { unlinkFrom(player, it) }
        return unseated
    }

    fun expire(): Boolean {
        val now = clockMillis()
        val gone = byPlayer.filterValues { it.waits && now >= it.until }.keys
        gone.forEach(::remove)
        return gone.isNotEmpty()
    }

    private fun waiting(player: UUID): Seat? = byPlayer[player]?.takeIf { it.waits && clockMillis() < it.until }

    private fun add(player: UUID, seat: Seat) {
        byPlayer[player] = seat
        byMatch.getOrPut(seat.match) { LinkedHashSet() } += player
    }

    private fun remove(player: UUID) {
        val seat = byPlayer.remove(player) ?: return
        unlinkFrom(player, seat)
        val players = byMatch[seat.match] ?: return
        players -= player
        if (players.isEmpty()) byMatch.remove(seat.match)
    }

    private fun unlinkFrom(player: UUID, seat: Seat) {
        val from = seat.from ?: return
        seat.from = null
        val players = movingOut[from] ?: return
        players -= player
        if (players.isEmpty()) movingOut.remove(from)
    }

    companion object {
        /** The bound `PendingSeats` uses for a login that never completes. */
        const val PENDING_MILLIS = 300_000L

        /** The operator's `MaxSeatsPerServer`: it discards a report with more seats whole. */
        const val MAX_SEATS = 4096
    }
}
