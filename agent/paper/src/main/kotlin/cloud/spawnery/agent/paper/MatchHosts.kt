package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CollectedHeap
import cloud.spawnery.agent.MatchHosting
import cloud.spawnery.agent.api.GameHosting
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.SwitchHold
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchOutcome
import cloud.spawnery.agent.pb.MatchReport
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReleaseSeat
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.SeatOutcome
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.StartMatch
import java.time.Duration
import java.util.Collections
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.function.Function

/**
 * The games this server's plugins host and the matches it runs. Host code is
 * never called under [lock], so a host may call back into a [Match] from
 * anywhere, its own callbacks included.
 *
 * [joined], [leaving], the work handed to [onPlayer] and [switching]'s
 * callbacks for one player must run on one thread, the player's region: each
 * decides under the lock which of `onLeave` and `onJoin` the hosts are owed,
 * and calls them after it.
 *
 * @param games what this server's group lists in `spec.matches`.
 * @param onGlobal hands work to the global region; it throws once the plugin
 *   is disabling.
 * @param onPlayer hands work to the player's region, and drops it for a
 *   player who is not on the server.
 * @param changed told after every change [report] would show.
 * @param acceptsJoins false while this server's plugins have closed its door
 *   with `acceptJoins(false)`; no new seat is given then.
 * @param switching what a switch between matches needs of the server.
 * @param serverMaxPlayers the server's `max-players`; Paper turns away a login
 *   past it, whatever seat the player holds.
 */
class MatchHosts(
    private val games: Set<String>,
    private val server: String,
    private val clockMillis: () -> Long,
    private val heap: () -> CollectedHeap,
    private val onGlobal: (Runnable) -> Unit,
    private val onPlayer: (UUID, Runnable) -> Unit,
    private val changed: () -> Unit,
    private val warn: (String, Throwable?) -> Unit,
    private val acceptsJoins: () -> Boolean = { true },
    private val worldsOf: (matchId: String) -> List<String> = { emptyList() },
    private val seatChanges: SeatChanges = SeatChanges.NONE,
    private val switching: Switching = Switching.NONE,
    private val serverMaxPlayers: () -> Int = { Int.MAX_VALUE },
) : MatchHosting {
    private val lock = Any()
    private val hosts = mutableMapOf<String, Registration>()
    private val live = linkedMapOf<String, Hosted>()
    private val ending = HashSet<String>()
    private var shuttingDown = false
    private val seats = MatchSeats(clockMillis)
    private val here = HashSet<UUID>()
    private val heardJoin = HashMap<UUID, Hosted>()
    private val inFlight = HashMap<UUID, Any>()
    private val held = HashMap<UUID, Any>()
    private val switchHolds = CopyOnWriteArrayList<HoldRegistration>()

    val listsGames: Boolean get() = games.isNotEmpty()

    override fun host(game: String, host: MatchHost): GameHosting {
        require(game in games) { "this server's group lists no game \"$game\" in spec.matches" }
        val registration = Registration(game, host)
        synchronized(lock) {
            check(game !in hosts) { "game \"$game\" is already hosted on this server" }
            hosts[game] = registration
        }
        changed()
        return registration
    }

    override fun holdSwitches(hold: Function<UUID, Duration>): SwitchHold {
        val registration = HoldRegistration(hold)
        switchHolds += registration
        return registration
    }

    override fun matchOf(player: UUID): Match? = synchronized(lock) { seats.presentIn(player)?.let(live::get) }

    override fun matchOfWorld(worldName: String): Match? =
        MatchWorlds.matchOf(worldName)?.let { id -> synchronized(lock) { live[id] } }

    fun isLive(matchId: String): Boolean = synchronized(lock) { matchId in live }

    /** Live, or ended and its teardown not begun; false before `matchGone` is told. */
    fun holds(matchId: String): Boolean = synchronized(lock) { matchId in live || matchId in ending }

    /**
     * The match of a present seat, or the one a moving seat leaves until its
     * host hears `onLeave`; that of an ended match too, until its teardown
     * after `onEnd`.
     */
    fun seatOf(player: UUID): String? = synchronized(lock) { seats.presentIn(player) }

    /** The match of a present seat, or the one a moving seat goes to; in a match live or not. */
    fun heldSeatOf(player: UUID): String? = synchronized(lock) { seats.heldHere(player) }

    /** A present or a moving seat, in a match live or not. */
    fun seatedHere(player: UUID): Boolean = synchronized(lock) { seats.heldHere(player) != null }

    fun presentIn(match: String): List<UUID> = synchronized(lock) { seats.present(match) }

    /**
     * A player on the server gets a moving seat, reported at once and taken up
     * by [switch] on their region; one elsewhere gets a pending seat for
     * [MatchSeats.UNSEEN_MILLIS], or until [letsIn] lets their login through.
     * An order back into the match a moving seat leaves, before its switch has
     * begun, takes the move back as [release] would, with no callback.
     */
    fun seat(order: SeatPlayer): SeatOutcome {
        val player = parsePlayer(order.playerUuid)
            ?: return seatRefused(order.id, SeatOutcome.Refusal.REFUSAL_UNSPECIFIED, "\"${order.playerUuid}\" is not a UUID")
        val doorOpen = acceptsJoins()
        var expired = false
        var granted = false
        var moves = false
        val outcome = synchronized(lock) {
            expired = seats.expire()
            val match = live[order.matchId]
            val held = seats.of(player)
            val beyond = order.beyondSeats || seats.leaves(player) == order.matchId && seats.leavesBeyond(player)
            when {
                match == null ->
                    seatRefused(order.id, SeatOutcome.Refusal.UNKNOWN_MATCH, "match ${order.matchId} does not run here")
                shuttingDown ->
                    seatRefused(order.id, SeatOutcome.Refusal.SHUTTING_DOWN, "this server is shutting down")
                match.state == MatchInfo.State.STARTING ->
                    seatRefused(order.id, SeatOutcome.Refusal.NOT_JOINABLE, "match ${match.name} is still starting")
                held == order.matchId -> {
                    seats.renew(player)
                    seated(order.id)
                }
                seats.moving(player) && player !in inFlight && seats.presentIn(player) == order.matchId &&
                    (roomBack(player, order.matchId) || order.beyondSeats && doorOpen) -> {
                    seats.back(player, switching = false, beyond = !hasRoom(order.matchId))
                    seats.renew(player)
                    this.held.remove(player)
                    granted = true
                    seated(order.id)
                }
                !doorOpen ->
                    seatRefused(order.id, SeatOutcome.Refusal.NOT_JOINABLE, "this server has closed its door to new players")
                !beyond && seats.seated(order.matchId).size >= match.reported.maxPlayers ->
                    seatRefused(order.id, SeatOutcome.Refusal.FULL, "match ${match.name} has no free seat")
                held == null && seats.total() >= MatchSeats.MAX_SEATS ->
                    seatRefused(order.id, SeatOutcome.Refusal.FULL, "this server holds ${MatchSeats.MAX_SEATS} seats")
                beyond && player !in here && here.size + seats.awaitedOthers(player) + freeSeats() >= serverMaxPlayers() ->
                    seatRefused(order.id, SeatOutcome.Refusal.FULL, "this server is at its max-players")
                else -> {
                    moves = player in here
                    if (moves) seats.move(order.matchId, player, beyond) else seats.put(order.matchId, player, beyond)
                    granted = true
                    seated(order.id)
                }
            }
        }
        if (expired || granted) changed()
        if (moves) switchSoon(player)
        return outcome
    }

    /**
     * A seat waiting for its player, or away, ends now; its host heard
     * `onLeave` at the quit already, or never heard `onJoin`. A present one
     * ends at the player's quit, without the rejoin time. A seat in an ended
     * match waits for the teardown. A moving seat whose switch has not reached
     * its fourth step is taken back. A hold ends with the seat it was for.
     */
    fun release(order: ReleaseSeat) {
        val player = parsePlayer(order.playerUuid) ?: return
        var unseated = false
        var unheld = false
        val ended = synchronized(lock) {
            val expired = seats.expire()
            val released = when {
                order.matchId !in live -> false
                seats.moving(player) && seats.of(player) == order.matchId -> {
                    unseated = takeBack(order.matchId, player)
                    unheld = held.remove(player) != null && seats.of(player) == null
                    true
                }
                else -> seats.release(order.matchId, player)
            }
            released || expired
        }
        if (ended) changed()
        if (unseated) tell { seatsChanged(listOf(player)) }
        if (unheld) switchSoon(player)
    }

    /** Under [lock]; true when the player loses the present seat they had. */
    private fun takeBack(match: String, player: UUID): Boolean {
        val present = seats.presentIn(player) != null
        val back = seats.leaves(player)?.takeIf { it == match || roomBack(player, it) }
        if (back == null) seats.remove(player) else seats.back(player, switching = player in inFlight)
        if (back == match) seats.release(match, player)
        return present && back == null
    }

    private fun hasRoom(matchId: String): Boolean = live[matchId]?.let { seats.seated(matchId).size < it.reported.maxPlayers } == true

    /** Under [lock]: the ordinary seats the live matches can still fill, each needing a login of its own. */
    private fun freeSeats(): Int = live.values.sumOf { maxOf(0, it.reported.maxPlayers - seats.seated(it.reported.id).size) }

    /** Under [lock], for [matchId] the match [player]'s moving seat leaves: a marked seat goes back without a free one. */
    private fun roomBack(player: UUID, matchId: String): Boolean = seats.leavesBeyond(player) || hasRoom(matchId)

    fun admits(player: UUID): Boolean = synchronized(lock) { seats.awaitedIn(player)?.let(live::containsKey) == true }

    /**
     * A waiting seat, or a present one: a client that reconnects before the
     * server has dropped its old session still holds the latter.
     */
    fun holdsSeat(player: UUID): Boolean = synchronized(lock) { holds(player) }

    /** [holdsSeat] for a login; a pending seat it lets through then waits [MatchSeats.PENDING_MILLIS] for the join. */
    fun letsIn(player: UUID): Boolean = synchronized(lock) { holds(player).also { if (it) seats.loginSeen(player) } }

    private fun holds(player: UUID): Boolean = (seats.awaitedIn(player) ?: seats.heldHere(player))?.let(live::containsKey) == true

    /** Null for a player who holds no seat waiting for them; they are noted as on the server all the same. */
    fun arrived(player: UUID): Match? {
        val match = synchronized(lock) {
            here += player
            seats.awaitedIn(player)?.takeIf(live::containsKey)?.let { seats.arrived(player) }?.let(live::get)
        }
        if (match != null) tell { seatsChanged(listOf(player)) }
        return match
    }

    fun joined(player: UUID) = settle(player)

    /**
     * A present seat in an ended match goes at the quit, without the rejoin
     * time and without `onLeave`. A moving seat is left as a present seat of
     * the match it goes to.
     */
    fun leaving(player: UUID) {
        var present = false
        val gone = synchronized(lock) {
            here -= player
            inFlight.remove(player)
            held.remove(player)
            present = seats.presentIn(player) != null
            val seat = seats.heldHere(player)
            val match = seat?.let(live::get)
            when {
                seat == null -> false
                match == null -> {
                    seats.left(player, 0L)
                    false
                }
                else -> seats.left(player, match.rejoinMillis) != null && seats.of(player) == null
            }
        }
        if (gone) changed()
        if (present) tell { seatsChanged(listOf(player)) }
        settle(player)
    }

    private fun settle(player: UUID) {
        val (leave, join) = synchronized(lock) {
            val was = heardJoin[player]
            val now = seats.presentIn(player)?.let(live::get)
            if (was === now) return
            if (now == null) heardJoin.remove(player) else heardJoin[player] = now
            was to now
        }
        if (leave != null) callHost(leave, "onLeave") { leave.host.onLeave(leave, player) }
        if (join != null && synchronized(lock) { join.state != MatchInfo.State.ENDED }) {
            callHost(join, "onJoin") { join.host.onJoin(join, player) }
        }
    }

    private fun switchSoon(player: UUID) {
        try {
            onPlayer(player) { switch(player) }
        } catch (e: Exception) {
            warn("the seat of player $player changed, but they cannot be switched now", e)
        }
    }

    /**
     * Takes up [player]'s moving seat in the six steps of a switch: quit
     * replay, `onLeave`, the holding world, the seat, join replay, `onJoin`.
     * Every seat given to a player on the server is a switch, also when their
     * last match has ended and they stand in the holding world: the other
     * plugins still hold that player's state from the match before. With no
     * seat left moving, a host the player was taken from still hears `onLeave`,
     * and a player left without any seat goes to the holding world. For a dead
     * player all of it waits for the respawn, and reads the seats as they are
     * then. The plugins' holds come after the respawn and before the first
     * step; the seats are read once more after them.
     */
    private fun switch(player: UUID) = whenAlive(player) {
        val token = Any()
        val ask = synchronized(lock) {
            if (player in held) return@whenAlive
            (switchHolds.isNotEmpty() && seats.moving(player) && player !in inFlight).also { if (it) held[player] = token }
        }
        if (!ask) return@whenAlive switchAlive(player)
        val ticks = switchHolds.maxOfOrNull { it.ticks(player) } ?: 0L
        val goOn = { if (synchronized(lock) { held.remove(player, token) }) switchAlive(player) }
        if (ticks > 0) {
            waiting(player, "after", { switching.after(player, ticks, it) }) { whenAlive(player, goOn) }
        } else {
            goOn()
        }
    }

    private fun whenAlive(player: UUID, then: () -> Unit) =
        waiting(player, "whenAlive", { switching.whenAlive(player, it) }, then)

    /** Runs [then] now if [wait] throws before it has. */
    private fun waiting(player: UUID, step: String, wait: (Runnable) -> Unit, then: () -> Unit) {
        var ran = false
        val waits = callSwitching(player, step) {
            wait {
                ran = true
                then()
            }
        }
        if (!waits && !ran) then()
    }

    private fun switchAlive(player: UUID) {
        val token = Any()
        var moving = false
        val leave = synchronized(lock) {
            moving = seats.moving(player)
            if (moving && inFlight.putIfAbsent(player, token) != null) return
            if (moving) heardJoin.remove(player) else null
        }
        if (!moving) {
            settle(player)
            if (synchronized(lock) { player in here && seats.heldHere(player) == null }) {
                callSwitching(player, "toHolding") { switching.toHolding(player) {} }
            }
            return
        }
        callSwitching(player, "replayQuit") { switching.replayQuit(player) }
        if (leave != null) {
            if (synchronized(lock) { inFlight[player] === token && seats.leftFrom(player) }) tell { seatsChanged(listOf(player)) }
            callHost(leave, "onLeave") { leave.host.onLeave(leave, player) }
        }
        val teleported = callSwitching(player, "toHolding") { switching.toHolding(player) { switched(player, token) } }
        if (!teleported) switched(player, token)
    }

    private fun switched(player: UUID, token: Any) {
        val join = synchronized(lock) {
            if (!inFlight.remove(player, token)) return
            seats.moved(player)?.let(live::get)?.also { heardJoin[player] = it }
        }
        tell { seatsChanged(listOf(player)) }
        callSwitching(player, "replayJoin") { switching.replayJoin(player) }
        if (join != null && synchronized(lock) { join.state != MatchInfo.State.ENDED }) {
            callHost(join, "onJoin") { join.host.onJoin(join, player) }
        }
    }

    private fun callSwitching(player: UUID, step: String, call: () -> Unit): Boolean =
        try {
            call()
            true
        } catch (e: Throwable) {
            warn("the switch of player $player between matches failed in $step", e)
            false
        }

    private fun callHost(match: Hosted, callback: String, call: () -> Unit) {
        try {
            call()
        } catch (e: Throwable) {
            warn("the host of ${match.reported.game} failed in $callback for match ${match.name}", e)
        }
    }

    fun start(order: StartMatch): MatchOutcome {
        val wanted = order.match
        val match = synchronized(lock) {
            if (wanted.id in live) return accepted(order.id)
            if (shuttingDown) return refused(order.id, MatchOutcome.Refusal.SHUTTING_DOWN, "this server is shutting down")
            val registration = hosts[wanted.game]
                ?: return refused(order.id, MatchOutcome.Refusal.NO_HOST, "no plugin on this server hosts ${wanted.game}")
            if (order.minFreeHeapBytes > 0) {
                val free = freeHeap(order.minFreeHeapBytes)
                if (free < order.minFreeHeapBytes) {
                    return refused(
                        order.id,
                        MatchOutcome.Refusal.LOW_HEAP,
                        "this server has $free bytes of heap free, a match needs ${order.minFreeHeapBytes}",
                    )
                }
            }
            Hosted(wanted, registration.host, clockMillis(), order.maxSeconds, order.rejoinSeconds.coerceAtLeast(0) * 1000L)
                .also { live[wanted.id] = it }
        }
        try {
            onGlobal { begin(match) }
        } catch (refusal: Exception) {
            synchronized(lock) {
                live.remove(wanted.id)
                match.state = MatchInfo.State.ENDED
            }
            return refused(
                order.id,
                MatchOutcome.Refusal.SHUTTING_DOWN,
                "this server cannot start a match now: ${refusal.message ?: refusal.javaClass.simpleName}",
            )
        }
        changed()
        return accepted(order.id)
    }

    /**
     * Under [lock]. The latest collection has not seen what matches loaded
     * since, so each of them counts for a match's [guard]; those that are open
     * for no more than was allocated, since a quiet server may not collect for
     * hours. A match still starting has its loading ahead of it.
     */
    private fun freeHeap(guard: Long): Long {
        val collected = heap()
        val collectedAt = clockMillis() - collected.millisAgo
        val (starting, open) = live.values.filter { it.loadedAt > collectedAt }.partition { it.state == MatchInfo.State.STARTING }
        return collected.free - starting.size * minOf(guard, collected.free) -
            minOf(collected.allocatedSince, open.size * minOf(guard, collected.allocatedSince))
    }

    fun end(order: EndMatch): MatchOutcome {
        val match = synchronized(lock) { live[order.matchId] }
            ?: return refused(order.id, MatchOutcome.Refusal.UNKNOWN_MATCH, "match ${order.matchId} does not run here")
        finish(match)
        return accepted(order.id)
    }

    fun tick() {
        val now = clockMillis()
        var expired = false
        val due = synchronized(lock) {
            if (live.isEmpty()) return
            expired = seats.expire()
            live.values.filter { it.dueAt(now) }
        }
        if (expired) changed()
        due.forEach(::finish)
    }

    fun report(): MatchReport =
        synchronized(lock) {
            MatchReport.newBuilder()
                .addAllGames(hosts.keys.sorted())
                .addAllMatches(
                    live.values.map { match ->
                        match.reported.toBuilder()
                            .setState(match.state.wire())
                            .clearPlayers()
                            .addAllPlayers(seats.seated(match.reported.id).map(UUID::toString))
                            .clearBeyondSeats()
                            .addAllBeyondSeats(seats.beyond(match.reported.id).map(UUID::toString).sorted())
                            .build()
                    },
                )
                .build()
        }

    fun shutDown() {
        synchronized(lock) { shuttingDown = true }
    }

    private fun begin(match: Hosted) {
        val skipped = synchronized(lock) {
            (match.state == MatchInfo.State.ENDED).also { match.skipped = it }
        }
        val failure = if (skipped) {
            null
        } else {
            try {
                match.host.onStart(match)
                null
            } catch (e: Throwable) {
                e
            }
        }
        val endWaiting = synchronized(lock) {
            match.started = true
            match.endWaiting
        }
        if (failure != null) {
            warn("the host of ${match.reported.game} failed to start match ${match.name}; it is ended", failure)
            finish(match)
        }
        if (endWaiting) close(match)
    }

    private fun finish(match: Hosted) {
        synchronized(lock) {
            if (match.state == MatchInfo.State.ENDED) return
            match.state = MatchInfo.State.ENDED
            live.remove(match.reported.id)
            ending += match.reported.id
            heardJoin.values.removeIf { it === match }
        }
        changed()
        try {
            onGlobal { afterEnd(match) }
        } catch (e: Exception) {
            val dropped = synchronized(lock) {
                ending -= match.reported.id
                dropSeats(match.reported.id)
            }
            warn("match ${match.name} ended, but its host cannot be told now; its seats are dropped", e)
            if (dropped.unseated.isNotEmpty()) tell { seatsChanged(dropped.unseated) }
            endHolds(dropped)
        }
    }

    // onEnd waits for onStart, whatever order onGlobal runs the two in, and
    // never comes for a match begin found already ended.
    private fun afterEnd(match: Hosted) {
        val now = synchronized(lock) {
            if (!match.started) match.endWaiting = true
            match.started
        }
        if (now) close(match)
    }

    private fun close(match: Hosted) {
        if (!match.skipped) {
            try {
                match.host.onEnd(match)
            } catch (e: Throwable) {
                warn("the host of ${match.reported.game} failed while ending match ${match.name}", e)
            }
        }
        tearDown(match)
    }

    private fun tearDown(match: Hosted) {
        val id = match.reported.id
        val (present, dropped) = synchronized(lock) {
            ending -= id
            seats.present(id) to dropSeats(id)
        }
        if (present.isNotEmpty() || dropped.unseated.isNotEmpty()) tell { seatsChanged(present + dropped.unseated) }
        tell { matchGone(id, present) }
        endHolds(dropped)
    }

    private class Dropped(val unseated: List<UUID>, val seatedBack: Boolean, val unheld: List<UUID>)

    /**
     * Under [lock]. A player held on the way into [match] gets the seat back in
     * the one they still play in, or loses the hold with the seat.
     */
    private fun dropSeats(match: String): Dropped {
        val (back, unheld) = held.keys.filter { seats.of(it) == match }.partition { player ->
            val room = seats.leaves(player)?.let { it in live && roomBack(player, it) } == true
            // At once: the next player's room depends on it.
            if (room) seats.back(player, switching = false)
            held -= player
            room
        }
        return Dropped(seats.drop(match), back.isNotEmpty(), unheld)
    }

    private fun endHolds(dropped: Dropped) {
        if (dropped.seatedBack) changed()
        dropped.unheld.forEach(::switchSoon)
    }

    private fun tell(call: SeatChanges.() -> Unit) {
        try {
            seatChanges.call()
        } catch (e: Throwable) {
            warn("a rule that follows the seats failed", e)
        }
    }

    private fun move(match: Hosted, to: MatchInfo.State) {
        val moved = synchronized(lock) {
            check(match.state != MatchInfo.State.ENDED) { "match ${match.name} has ended" }
            if (match.state == MatchInfo.State.STARTING) match.loadedAt = clockMillis()
            (match.state != to).also { match.state = to }
        }
        if (moved) changed()
    }

    private inner class Registration(val game: String, val host: MatchHost) : GameHosting {
        override fun close() {
            val removed = synchronized(lock) { hosts.remove(game, this) }
            if (removed) changed()
        }
    }

    private inner class HoldRegistration(private val hold: Function<UUID, Duration>) : SwitchHold {
        @Volatile
        private var warned = false

        override fun close() {
            switchHolds -= this
        }

        fun ticks(player: UUID): Long =
            try {
                val asked = hold.apply(player)
                if (asked > MAX_SWITCH_HOLD && !warned) {
                    warned = true
                    warn("${hold.javaClass.name} holds a match switch for $asked; $MAX_SWITCH_HOLD is the most, logged once", null)
                }
                Math.ceilDiv(asked.coerceIn(Duration.ZERO, MAX_SWITCH_HOLD).toNanos(), NANOS_PER_TICK)
            } catch (e: Throwable) {
                warn("${hold.javaClass.name} failed to say how long it holds the match switch of player $player; it is not held", e)
                0L
            }
    }

    private inner class Hosted(
        val reported: ReportedMatch,
        val host: MatchHost,
        private val orderedAt: Long,
        private val maxSeconds: Int,
        val rejoinMillis: Long,
    ) : Match {
        val name = "${reported.game}-${reported.number}"
        var state = MatchInfo.State.STARTING
        var started = false

        /** When the host said the match left STARTING, which it does once its worlds are there. */
        var loadedAt = Long.MAX_VALUE
        var endWaiting = false
        var skipped = false

        fun dueAt(now: Long): Boolean {
            val age = now - orderedAt
            return (state == MatchInfo.State.STARTING && age >= STARTING_LIMIT_MILLIS) ||
                (maxSeconds > 0 && age >= maxSeconds * 1000L)
        }

        override fun info(): MatchInfo {
            val (now, seated) = synchronized(lock) { state to seats.seated(reported.id) }
            return MatchInfo(
                reported.id,
                name,
                reported.game,
                reported.number,
                server,
                now,
                seated,
                reported.maxPlayers,
                reported.attributesMap,
            )
        }

        override fun open() = move(this, MatchInfo.State.OPEN)

        override fun running() = move(this, MatchInfo.State.RUNNING)

        override fun end() = finish(this)

        override fun players(): List<UUID> =
            Collections.unmodifiableList(synchronized(lock) { seats.present(reported.id) })

        override fun worldName(name: String): String = MatchWorlds.name(reported.id, name)

        override fun worldNames(): List<String> = Collections.unmodifiableList(worldsOf(reported.id).sorted())
    }

    companion object {
        const val ENV_GAMES = "SPAWNERY_GAMES"

        const val STARTING_LIMIT_MILLIS = 60_000L

        val MAX_SWITCH_HOLD: Duration = Duration.ofSeconds(5)

        private const val NANOS_PER_TICK = 50_000_000L

        fun gamesFrom(value: String?): Set<String> =
            value.orEmpty().split(',').map { it.trim() }.filter { it.isNotEmpty() }.toSet()

        private fun accepted(id: Long): MatchOutcome = MatchOutcome.newBuilder().setId(id).setOk(true).build()

        private fun refused(id: Long, refusal: MatchOutcome.Refusal, message: String): MatchOutcome =
            MatchOutcome.newBuilder().setId(id).setOk(false).setRefusal(refusal).setMessage(message).build()

        private fun seated(id: Long): SeatOutcome = SeatOutcome.newBuilder().setId(id).setOk(true).build()

        private fun seatRefused(id: Long, refusal: SeatOutcome.Refusal, message: String): SeatOutcome =
            SeatOutcome.newBuilder().setId(id).setOk(false).setRefusal(refusal).setMessage(message).build()

        // UUID.fromString also takes "1-2-3-4-5", which would be reported as another player.
        private fun parsePlayer(value: String): UUID? =
            runCatching { UUID.fromString(value) }.getOrNull()?.takeIf { it.toString() == value.lowercase() }

        private fun MatchInfo.State.wire(): MatchState.State =
            when (this) {
                MatchInfo.State.STARTING -> MatchState.State.STARTING
                MatchInfo.State.OPEN -> MatchState.State.OPEN
                MatchInfo.State.RUNNING -> MatchState.State.RUNNING
                MatchInfo.State.ENDED, MatchInfo.State.UNKNOWN ->
                    error("a live match is in state $this; the operator would discard the whole report")
            }
    }
}
