package cloud.spawnery.agent.paper

import java.util.UUID

/**
 * The seats of this server's matches, at most one per player. A seat is
 * pending (granted, the player is not here yet), present, away (the player
 * quit inside the match's rejoin time), or moving (the player is here and
 * being switched into its match; they count as present in the match they
 * leave until [leftFrom], and in the one they go to from [moved]). Not
 * thread-safe: [MatchHosts] calls it only under its lock.
 *
 * A seat may be marked beyond the seats: it is left out of [seated] and
 * listed by [beyond], and is like any other seat in every other respect. The
 * mark is fixed for the life of the seat, and a move carries the mark of the
 * seat it leaves for [back].
 */
internal class MatchSeats(private val clockMillis: () -> Long) {
    private enum class State { PENDING, PRESENT, AWAY, MOVING }

    private class Seat(
        val match: String,
        var state: State,
        var until: Long,
        val beyond: Boolean = false,
        var released: Boolean = false,
        var from: String? = null,
        var fromReleased: Boolean = false,
        var fromBeyond: Boolean = false,
        var longBound: Boolean = false,
        var leftFrom: Boolean = false,
    ) {
        val waits: Boolean get() = state == State.PENDING || state == State.AWAY
    }

    private val byPlayer = HashMap<UUID, Seat>()
    private val byMatch = HashMap<String, LinkedHashSet<UUID>>()
    private val movingOut = HashMap<String, LinkedHashSet<UUID>>()

    fun seated(match: String): List<UUID> = byMatch[match].orEmpty().filter { !byPlayer.getValue(it).beyond }

    fun beyond(match: String): List<UUID> = byMatch[match].orEmpty().filter { byPlayer.getValue(it).beyond }

    fun isBeyond(player: UUID): Boolean = byPlayer[player]?.beyond == true

    fun leavesBeyond(player: UUID): Boolean = byPlayer[player]?.takeIf { it.state == State.MOVING && it.from != null }?.fromBeyond == true

    fun present(match: String): List<UUID> =
        byMatch[match].orEmpty().filter { byPlayer.getValue(it).state == State.PRESENT } +
            movingOut[match].orEmpty().filter { !byPlayer.getValue(it).leftFrom }

    fun presentIn(player: UUID): String? {
        val seat = byPlayer[player] ?: return null
        return when (seat.state) {
            State.PRESENT -> seat.match
            State.MOVING -> seat.from.takeUnless { seat.leftFrom }
            State.PENDING, State.AWAY -> null
        }
    }

    /** The match a moving seat leaves, also after [leftFrom]. */
    fun leaves(player: UUID): String? = byPlayer[player]?.takeIf { it.state == State.MOVING }?.from

    /** The player of a moving seat has left the match it leaves; true when they were present in it until now. */
    fun leftFrom(player: UUID): Boolean {
        val seat = byPlayer[player]?.takeIf { it.state == State.MOVING && !it.leftFrom } ?: return false
        seat.leftFrom = true
        return seat.from != null
    }

    /** The match of a present seat, or the one a moving seat goes to. */
    fun heldHere(player: UUID): String? = byPlayer[player]?.takeIf { !it.waits }?.match

    fun moving(player: UUID): Boolean = byPlayer[player]?.state == State.MOVING

    /** The match of a pending or away seat still inside its time. */
    fun awaitedIn(player: UUID): String? = waiting(player)?.match

    fun of(player: UUID): String? = byPlayer[player]?.match

    fun total(): Int = byPlayer.size

    /** After [expire]: the pending seats of players other than [player]. */
    fun pendingOthers(player: UUID): Int = byPlayer.count { (id, seat) -> id != player && seat.state == State.PENDING }

    /** A pending seat with a long bound, replaced inside its time, hands the bound on. */
    fun put(match: String, player: UUID, beyond: Boolean = false) {
        val long = waiting(player)?.takeIf { it.state == State.PENDING && it.longBound }
        remove(player)
        val until = maxOf(long?.until ?: 0L, clockMillis() + UNSEEN_MILLIS)
        add(player, Seat(match, State.PENDING, until, beyond = beyond, longBound = long != null))
    }

    /** A pending seat inside its time waits [PENDING_MILLIS] from now; an away seat keeps its rejoin time. */
    fun loginSeen(player: UUID) {
        val seat = waiting(player)?.takeIf { it.state == State.PENDING } ?: return
        seat.longBound = true
        seat.until = maxOf(seat.until, clockMillis() + PENDING_MILLIS)
    }

    /** Not for the match [player] is present in while no seat of theirs moves: that seat is renewed. */
    fun move(match: String, player: UUID, beyond: Boolean = false) {
        val old = byPlayer[player]
        val from = presentIn(player) ?: leaves(player)
        val (fromReleased, leftMarked) = when (old?.state) {
            State.PRESENT -> old.released to old.beyond
            State.MOVING -> old.fromReleased to old.fromBeyond
            else -> false to false
        }
        val leftFrom = old?.state == State.MOVING && old.leftFrom
        remove(player)
        add(
            player,
            Seat(
                match, State.MOVING, Long.MAX_VALUE, beyond = beyond,
                from = from, fromReleased = fromReleased, fromBeyond = leftMarked || from == match && beyond,
                leftFrom = leftFrom,
            ),
        )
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
        if (seat.state == State.AWAY) {
            seat.state = State.PENDING
            seat.longBound = true
        }
        if (seat.state == State.PENDING) {
            seat.until = maxOf(seat.until, clockMillis() + if (seat.longBound) PENDING_MILLIS else UNSEEN_MILLIS)
        }
    }

    /** Present again at once, or moving back while [switching]; released if the seat it left was, gone if it left none. */
    fun back(player: UUID, switching: Boolean, beyond: Boolean = false) {
        val seat = byPlayer[player]?.takeIf { it.state == State.MOVING } ?: return
        val from = seat.from ?: return remove(player)
        val marked = seat.fromBeyond || beyond
        if (switching) {
            move(from, player, marked)
        } else {
            remove(player)
            add(player, Seat(from, State.PRESENT, Long.MAX_VALUE, beyond = marked))
        }
        byPlayer.getValue(player).released = seat.fromReleased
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
        val unseated = players.filter { player -> byPlayer[player]?.let { it.from != null && !it.leftFrom } == true }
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

    fun remove(player: UUID) {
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
        /** The proxy normally moves the player within its connect timeout; a move it holds behind a longer earlier connect finds the seat gone. */
        const val UNSEEN_MILLIS = 30_000L

        /** From the login to the join, which a resource pack can stretch; also the bound `PendingSeats` uses. */
        const val PENDING_MILLIS = 300_000L

        /** The operator's `MaxSeatsPerServer`: it discards a report with more seats whole. */
        const val MAX_SEATS = 4096
    }
}
