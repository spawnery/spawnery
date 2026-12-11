package cloud.spawnery.agent.paper

import cloud.spawnery.agent.MatchHosting
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchOutcome
import cloud.spawnery.agent.pb.MatchReport
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.StartMatch
import java.util.UUID

/**
 * The games this server's plugins host and the matches it runs. Host code is
 * never called under [lock], so a host may call back into a [Match] from
 * anywhere, its own callbacks included.
 *
 * @param games what this server's group lists in `spec.matches`.
 * @param onGlobal hands work to the global region; it throws once the plugin
 *   is disabling.
 * @param changed told after every change [report] would show.
 */
class MatchHosts(
    private val games: Set<String>,
    private val server: String,
    private val clockMillis: () -> Long,
    private val freeHeapBytes: () -> Long,
    private val onGlobal: (Runnable) -> Unit,
    private val changed: () -> Unit,
    private val warn: (String, Throwable) -> Unit,
) : MatchHosting {
    private val lock = Any()
    private val hosts = mutableMapOf<String, Registration>()
    private val live = linkedMapOf<String, Hosted>()
    private var shuttingDown = false

    val listsGames: Boolean get() = games.isNotEmpty()

    override fun host(game: String, host: MatchHost): AutoCloseable {
        require(game in games) { "this server's group lists no game \"$game\" in spec.matches" }
        val registration = Registration(game, host)
        synchronized(lock) {
            check(game !in hosts) { "game \"$game\" is already hosted on this server" }
            hosts[game] = registration
        }
        changed()
        return registration
    }

    override fun matchOf(player: UUID): Match? = null

    fun start(order: StartMatch): MatchOutcome {
        val wanted = order.match
        val match = synchronized(lock) {
            if (wanted.id in live) return accepted(order.id)
            if (shuttingDown) return refused(order.id, MatchOutcome.Refusal.SHUTTING_DOWN, "this server is shutting down")
            val registration = hosts[wanted.game]
                ?: return refused(order.id, MatchOutcome.Refusal.NO_HOST, "no plugin on this server hosts ${wanted.game}")
            if (order.minFreeHeapBytes > 0) {
                val free = freeHeapBytes()
                if (free < order.minFreeHeapBytes) {
                    return refused(
                        order.id,
                        MatchOutcome.Refusal.LOW_HEAP,
                        "this server has $free bytes of heap free, a match needs ${order.minFreeHeapBytes}",
                    )
                }
            }
            Hosted(wanted, registration.host, clockMillis(), order.maxSeconds).also { live[wanted.id] = it }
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

    fun end(order: EndMatch): MatchOutcome {
        val match = synchronized(lock) { live[order.matchId] }
            ?: return refused(order.id, MatchOutcome.Refusal.UNKNOWN_MATCH, "match ${order.matchId} does not run here")
        finish(match)
        return accepted(order.id)
    }

    fun tick() {
        val now = clockMillis()
        val due = synchronized(lock) {
            if (live.isEmpty()) return
            live.values.filter { it.dueAt(now) }
        }
        due.forEach(::finish)
    }

    fun report(): MatchReport =
        synchronized(lock) {
            MatchReport.newBuilder()
                .addAllGames(hosts.keys.sorted())
                .addAllMatches(live.values.map { it.reported.toBuilder().setState(it.state.wire()).build() })
                .build()
        }

    fun shutDown() {
        synchronized(lock) { shuttingDown = true }
    }

    private fun begin(match: Hosted) {
        if (synchronized(lock) { match.state == MatchInfo.State.ENDED }) return
        val failure = try {
            match.host.onStart(match)
            null
        } catch (e: Throwable) {
            e
        }
        val endWaiting = synchronized(lock) {
            match.started = true
            match.endWaiting
        }
        if (failure != null) {
            warn("the host of ${match.reported.game} failed to start match ${match.name}; it is ended", failure)
            finish(match)
        }
        if (endWaiting) callOnEnd(match)
    }

    private fun finish(match: Hosted) {
        synchronized(lock) {
            if (match.state == MatchInfo.State.ENDED) return
            match.state = MatchInfo.State.ENDED
            live.remove(match.reported.id)
        }
        changed()
        try {
            onGlobal { afterEnd(match) }
        } catch (e: Exception) {
            warn("match ${match.name} ended, but its host cannot be told now", e)
        }
    }

    // onEnd waits for onStart, whatever order onGlobal runs the two in, and
    // never comes for a match begin found already ended.
    private fun afterEnd(match: Hosted) {
        val now = synchronized(lock) {
            if (!match.started) match.endWaiting = true
            match.started
        }
        if (now) callOnEnd(match)
    }

    private fun callOnEnd(match: Hosted) {
        try {
            match.host.onEnd(match)
        } catch (e: Throwable) {
            warn("the host of ${match.reported.game} failed while ending match ${match.name}", e)
        }
    }

    private fun move(match: Hosted, to: MatchInfo.State) {
        val moved = synchronized(lock) {
            check(match.state != MatchInfo.State.ENDED) { "match ${match.name} has ended" }
            (match.state != to).also { match.state = to }
        }
        if (moved) changed()
    }

    private inner class Registration(val game: String, val host: MatchHost) : AutoCloseable {
        override fun close() {
            val removed = synchronized(lock) { hosts.remove(game, this) }
            if (removed) changed()
        }
    }

    private inner class Hosted(
        val reported: ReportedMatch,
        val host: MatchHost,
        private val orderedAt: Long,
        private val maxSeconds: Int,
    ) : Match {
        val name = "${reported.game}-${reported.number}"
        var state = MatchInfo.State.STARTING
        var started = false
        var endWaiting = false

        fun dueAt(now: Long): Boolean {
            val age = now - orderedAt
            return (state == MatchInfo.State.STARTING && age >= STARTING_LIMIT_MILLIS) ||
                (maxSeconds > 0 && age >= maxSeconds * 1000L)
        }

        override fun info(): MatchInfo =
            MatchInfo(
                reported.id,
                name,
                reported.game,
                reported.number,
                server,
                synchronized(lock) { state },
                emptyList(),
                reported.maxPlayers,
                reported.attributesMap,
            )

        override fun open() = move(this, MatchInfo.State.OPEN)

        override fun running() = move(this, MatchInfo.State.RUNNING)

        override fun end() = finish(this)

        override fun players(): List<UUID> = emptyList()
    }

    companion object {
        const val ENV_GAMES = "SPAWNERY_GAMES"

        const val STARTING_LIMIT_MILLIS = 60_000L

        fun gamesFrom(value: String?): Set<String> =
            value.orEmpty().split(',').map { it.trim() }.filter { it.isNotEmpty() }.toSet()

        private fun accepted(id: Long): MatchOutcome = MatchOutcome.newBuilder().setId(id).setOk(true).build()

        private fun refused(id: Long, refusal: MatchOutcome.Refusal, message: String): MatchOutcome =
            MatchOutcome.newBuilder().setId(id).setOk(false).setRefusal(refusal).setMessage(message).build()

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
