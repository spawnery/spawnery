package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CollectedHeap
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.SwitchHold
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchOutcome
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReleaseSeat
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.SeatOutcome
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.StartMatch
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertSame
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.assertThrows
import java.time.Duration
import java.util.Random
import java.util.UUID
import java.util.concurrent.Callable
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CyclicBarrier
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.function.Function

class MatchHostsTest {
    private val global = ArrayDeque<Runnable>()
    private var globalRefuses = false
    private val playerTasks = ArrayDeque<Pair<UUID, Runnable>>()
    private var now = 1_000_000L
    private var clockStep = 0L
    private var freeHeap = 4L shl 30
    private var allocatedSince = 0L
    private var collectedAt = 0L
    private var changes = 0
    private var doorOpen = true
    private var serverMax = Int.MAX_VALUE
    private val warnings = mutableListOf<Pair<String, Throwable?>>()
    private val heard = mutableListOf<String>()
    private val told = mutableListOf<String>()
    private var whenTold: () -> Unit = {}
    private val steps = mutableListOf<String>()
    private val teleports = ArrayDeque<Runnable>()
    private var whenReplayed: (String, UUID) -> Unit = { _, _ -> }
    private var throwIn: String? = null

    private val seatChanges = object : SeatChanges {
        override fun seatsChanged(players: Collection<UUID>) {
            told += "seats ${players.map(NAMES::getValue)}"
            steps += told.last()
            whenTold()
        }

        override fun matchGone(match: String, players: List<UUID>) {
            told += "gone $match ${players.map(NAMES::getValue)}"
            steps += told.last()
            whenTold()
        }
    }

    private val dead = HashSet<UUID>()
    private val untilRespawn = ArrayDeque<Pair<UUID, Runnable>>()
    private val holding = ArrayDeque<Pair<Long, Runnable>>()

    private val switching = object : Switching {
        override fun whenAlive(player: UUID, then: Runnable) {
            if (throwIn == "whenAlive") throw IllegalStateException("no scheduler")
            if (player in dead) untilRespawn.addLast(player to then) else then.run()
            if (throwIn == "whenAlive after") throw IllegalStateException("a scheduler broke after the run")
        }

        override fun after(player: UUID, ticks: Long, then: Runnable) {
            if (throwIn == "after") throw IllegalStateException("no scheduler")
            holding.addLast(ticks to then)
        }

        override fun replayQuit(player: UUID) {
            steps += "replayQuit ${NAMES[player]}"
            whenReplayed("quit", player)
            if (throwIn == "replayQuit") throw IllegalStateException("a listener broke")
        }

        override fun toHolding(player: UUID, then: Runnable) {
            steps += "toHolding ${NAMES[player]}"
            if (throwIn == "toHolding") throw IllegalStateException("no holding world")
            teleports.addLast(then)
        }

        override fun replayJoin(player: UUID) {
            steps += "replayJoin ${NAMES[player]}"
            whenReplayed("join", player)
            if (throwIn == "replayJoin") throw IllegalStateException("a listener broke")
        }
    }

    private val hosts = MatchHosts(
        games = setOf("skyduel", "tower"),
        server = "arena-3",
        clockMillis = { now.also { now += clockStep } },
        heap = ::heap,
        onGlobal = {
            if (globalRefuses) throw IllegalStateException("plugin is disabled")
            global.addLast(it)
        },
        onPlayer = { player, task -> playerTasks.addLast(player to task) },
        changed = { changes++ },
        warn = { message, error -> warnings += message to error },
        acceptsJoins = { doorOpen },
        worldsOf = { id -> loadedWorlds[id].orEmpty() },
        seatChanges = seatChanges,
        switching = switching,
        serverMaxPlayers = { serverMax },
    )

    private fun heap() = CollectedHeap(freeHeap, allocatedSince, now - collectedAt)

    private val loadedWorlds = mutableMapOf<String, List<String>>()

    private fun runGlobal() {
        while (global.isNotEmpty()) global.removeFirst().run()
    }

    private fun runPlayers() {
        while (playerTasks.isNotEmpty() || teleports.isNotEmpty()) {
            (playerTasks.removeFirstOrNull()?.second ?: teleports.removeFirst()).run()
        }
    }

    private fun runPlayerTasks() {
        while (playerTasks.isNotEmpty()) playerTasks.removeFirst().second.run()
    }

    private fun respawn(player: UUID) {
        dead -= player
        playerTasks.addAll(untilRespawn.filter { it.first == player })
        untilRespawn.removeAll { it.first == player }
    }

    private inner class RecordingHost(
        private val whenStarted: (Match) -> Unit = {},
        private val whenEnded: (Match) -> Unit = {},
        private val whenJoined: (Match, UUID) -> Unit = { _, _ -> },
        private val whenLeft: (Match, UUID) -> Unit = { _, _ -> },
    ) : MatchHost {
        val started = mutableListOf<Match>()
        val ended = mutableListOf<Match>()

        override fun onStart(match: Match) {
            started += match
            whenStarted(match)
        }

        override fun onEnd(match: Match) {
            ended += match
            whenEnded(match)
        }

        override fun onJoin(match: Match, player: UUID) {
            heard += "${match.info().name()} join ${NAMES[player]}"
            steps += heard.last()
            whenJoined(match, player)
        }

        override fun onLeave(match: Match, player: UUID) {
            heard += "${match.info().name()} leave ${NAMES[player]}"
            steps += heard.last()
            whenLeft(match, player)
        }
    }

    private fun order(
        id: Long = 11,
        matchId: String = SKYDUEL_1,
        game: String = "skyduel",
        number: Int = 1,
        maxSeconds: Int = 0,
        minFreeHeap: Long = 0,
        maxPlayers: Int = 8,
        rejoinSeconds: Int = 60,
    ): StartMatch =
        StartMatch.newBuilder()
            .setId(id)
            .setMatch(
                ReportedMatch.newBuilder()
                    .setId(matchId)
                    .setGame(game)
                    .setNumber(number)
                    .setState(MatchState.State.STARTING)
                    .setMaxPlayers(maxPlayers)
                    .putAttributes("map", "canyon"),
            )
            .setMaxSeconds(maxSeconds)
            .setMinFreeHeapBytes(minFreeHeap)
            .setRejoinSeconds(rejoinSeconds)
            .build()

    private fun seat(player: UUID, matchId: String = SKYDUEL_1, id: Long = 21, beyond: Boolean = false): SeatPlayer =
        SeatPlayer.newBuilder().setId(id).setMatchId(matchId).setPlayerUuid(player.toString()).setBeyondSeats(beyond).build()

    private fun release(player: UUID, matchId: String = SKYDUEL_1): ReleaseSeat =
        ReleaseSeat.newBuilder().setMatchId(matchId).setPlayerUuid(player.toString()).build()

    private fun openMatch(
        host: RecordingHost = RecordingHost(),
        game: String = "skyduel",
        matchId: String = SKYDUEL_1,
        maxPlayers: Int = 8,
        rejoinSeconds: Int = 60,
    ): Match {
        hosts.host(game, host)
        assertTrue(hosts.start(order(matchId = matchId, game = game, maxPlayers = maxPlayers, rejoinSeconds = rejoinSeconds)).ok)
        runGlobal()
        return host.started.single().also { it.open() }
    }

    private fun seatedIn(matchId: String): List<String> =
        hosts.report().matchesList.single { it.id == matchId }.playersList

    private fun beyondIn(matchId: String): List<String> =
        hosts.report().matchesList.single { it.id == matchId }.beyondSeatsList

    private fun <T> fromAnotherThread(call: () -> T): T {
        val pool = Executors.newSingleThreadExecutor()
        try {
            return pool.submit(call).get(5, TimeUnit.SECONDS)
        } finally {
            pool.shutdownNow()
        }
    }

    private fun end(matchId: String, id: Long = 12): EndMatch =
        EndMatch.newBuilder().setId(id).setMatchId(matchId).build()

    private fun states(): Map<String, MatchState.State> =
        hosts.report().matchesList.associate { it.id to it.state }

    @Test
    fun `a start for a hosted game is accepted and the host hears onStart`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)

        val outcome = hosts.start(order())
        assertTrue(outcome.ok, "outcome: $outcome")
        assertEquals(11L, outcome.id)
        assertTrue(host.started.isEmpty(), "onStart ran off the global region")

        runGlobal()
        val info = host.started.single().info()
        assertEquals(
            MatchInfo(
                SKYDUEL_1, "skyduel-1", "skyduel", 1, "arena-3", MatchInfo.State.STARTING,
                emptyList(), 8, mapOf("map" to "canyon"),
            ),
            info,
        )
    }

    @Test
    fun `a start without a host is refused NO_HOST`() {
        val outcome = hosts.start(order())
        assertFalse(outcome.ok)
        assertEquals(11L, outcome.id)
        assertEquals(MatchOutcome.Refusal.NO_HOST, outcome.refusal)
        assertTrue(hosts.report().matchesList.isEmpty())
    }

    @Test
    fun `a start below the free heap line is refused LOW_HEAP`() {
        hosts.host("skyduel", RecordingHost())
        freeHeap = 512L shl 20

        val refused = hosts.start(order(minFreeHeap = 1L shl 30))
        assertEquals(MatchOutcome.Refusal.LOW_HEAP, refused.refusal)
        assertFalse(refused.ok)

        assertTrue(hosts.start(order(id = 13, minFreeHeap = 256L shl 20)).ok, "a start above the line was refused")
        freeHeap = 0
        assertTrue(hosts.start(order(id = 14, matchId = SKYDUEL_2, number = 2)).ok, "a start without a guard was refused")
    }

    @Test
    fun `matches loaded since the latest collection count as used until the next one`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)
        freeHeap = 2L shl 30
        collectedAt = now
        now += 1000
        val guard = 800L shl 20
        assertTrue(hosts.start(order(minFreeHeap = guard)).ok)
        runGlobal()
        host.started.single().open()

        allocatedSince = 1500L shl 20
        assertTrue(hosts.start(order(id = 12, matchId = SKYDUEL_2, number = 2, minFreeHeap = guard)).ok, "one match counted for more than its guard")
        assertEquals(
            MatchOutcome.Refusal.LOW_HEAP,
            hosts.start(order(id = 13, matchId = SKYDUEL_3, number = 3, minFreeHeap = guard + (1 shl 20))).refusal,
        )
        allocatedSince = 100L shl 20
        assertTrue(hosts.start(order(id = 14, matchId = SKYDUEL_3, number = 3, minFreeHeap = guard)).ok, "the matches counted for more than was allocated")
        assertTrue(hosts.end(end(SKYDUEL_3)).ok)

        allocatedSince = 1500L shl 20
        runGlobal()
        host.started[1].open()
        now += 1000
        collectedAt = now
        assertTrue(hosts.start(order(id = 15, matchId = SKYDUEL_3, number = 3, minFreeHeap = guard)).ok, "a match the collection saw was counted again")
    }

    @Test
    fun `a match still starting at the latest collection counts as loaded since`() {
        hosts.host("skyduel", RecordingHost())
        assertTrue(hosts.start(order()).ok)
        now += 1000
        collectedAt = now
        freeHeap = 1L shl 30
        allocatedSince = 600L shl 20

        assertEquals(
            MatchOutcome.Refusal.LOW_HEAP,
            hosts.start(order(id = 12, matchId = SKYDUEL_2, number = 2, minFreeHeap = 600L shl 20)).refusal,
        )
    }

    @Test
    fun `starts in quick succession do not share the same free heap`() {
        hosts.host("skyduel", RecordingHost())
        freeHeap = 1L shl 30
        val guard = 400L shl 20

        assertTrue(hosts.start(order(minFreeHeap = guard)).ok)
        assertTrue(hosts.start(order(id = 12, matchId = SKYDUEL_2, number = 2, minFreeHeap = guard)).ok)
        assertEquals(
            MatchOutcome.Refusal.LOW_HEAP,
            hosts.start(order(id = 13, matchId = SKYDUEL_3, number = 3, minFreeHeap = guard)).refusal,
        )
    }

    @Test
    fun `a match that ended gives back what it counted for`() {
        hosts.host("skyduel", RecordingHost())
        assertTrue(hosts.start(order()).ok)
        assertTrue(hosts.end(end(SKYDUEL_1)).ok)
        freeHeap = 1L shl 30
        allocatedSince = 600L shl 20

        assertTrue(hosts.start(order(id = 12, matchId = SKYDUEL_2, number = 2, minFreeHeap = 600L shl 20)).ok)
    }

    @Test
    fun `a start after shutDown is refused SHUTTING_DOWN`() {
        hosts.host("skyduel", RecordingHost())
        hosts.shutDown()
        assertEquals(MatchOutcome.Refusal.SHUTTING_DOWN, hosts.start(order()).refusal)
    }

    @Test
    fun `a start the global region refuses is refused SHUTTING_DOWN and leaves no match`() {
        hosts.host("skyduel", RecordingHost())
        globalRefuses = true

        val outcome = hosts.start(order())
        assertFalse(outcome.ok)
        assertEquals(MatchOutcome.Refusal.SHUTTING_DOWN, outcome.refusal)
        assertTrue(hosts.report().matchesList.isEmpty())
    }

    @Test
    fun `hosting a game the group does not list throws`() {
        val e = assertThrows<IllegalArgumentException> { hosts.host("bedwars", RecordingHost()) }
        assertTrue(e.message!!.contains("bedwars"), e.message)

        val bare = MatchHosts(emptySet(), "arena-3", { now }, ::heap, { it.run() }, { _, task -> task.run() }, {}, { _, _ -> })
        assertThrows<IllegalArgumentException> { bare.host("skyduel", RecordingHost()) }
        assertEquals(MatchOutcome.Refusal.NO_HOST, bare.start(order()).refusal)
        assertTrue(bare.report().gamesList.isEmpty())
    }

    @Test
    fun `hosting a game twice throws`() {
        hosts.host("skyduel", RecordingHost())
        assertThrows<IllegalStateException> { hosts.host("skyduel", RecordingHost()) }
    }

    @Test
    fun `the report lists hosted games and live matches with their states`() {
        hosts.host("tower", RecordingHost())
        hosts.host("skyduel", RecordingHost(whenStarted = { if (it.info().number() == 2) it.open() }))
        hosts.start(order())
        hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2))
        runGlobal()

        val report = hosts.report()
        assertEquals(listOf("skyduel", "tower"), report.gamesList)
        assertEquals(
            mapOf(SKYDUEL_1 to MatchState.State.STARTING, SKYDUEL_2 to MatchState.State.OPEN),
            states(),
        )
        val first = report.matchesList.first { it.id == SKYDUEL_1 }
        assertEquals(order().match.toBuilder().build(), first)
    }

    @Test
    fun `an ended match leaves the report and the host hears onEnd once`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)
        hosts.start(order())
        runGlobal()
        val match = host.started.single()

        val outcome = hosts.end(end(SKYDUEL_1))
        assertTrue(outcome.ok)
        assertEquals(12L, outcome.id)
        assertTrue(hosts.report().matchesList.isEmpty())
        match.end()
        hosts.end(end(SKYDUEL_1, id = 13))
        runGlobal()

        assertEquals(listOf(match), host.ended)
        assertEquals(MatchInfo.State.ENDED, match.info().state())
    }

    @Test
    fun `an end from inside onStart runs onEnd once, after onStart`() {
        val calls = mutableListOf<String>()
        val host = RecordingHost(
            whenStarted = {
                calls += "start"
                it.end()
                it.end()
            },
            whenEnded = { calls += "end" },
        )
        val inline = MatchHosts(setOf("skyduel"), "arena-3", { now }, ::heap, { it.run() }, { _, task -> task.run() }, {}, { _, _ -> })
        inline.host("skyduel", host)

        assertTrue(inline.start(order()).ok)
        assertEquals(listOf("start", "end"), calls)
        assertTrue(inline.report().matchesList.isEmpty())
    }

    @Test
    fun `a match ended before onStart runs gets neither callback`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)

        hosts.start(order())
        assertTrue(hosts.end(end(SKYDUEL_1, id = 0)).ok)
        runGlobal()

        hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2))
        assertTrue(hosts.end(end(SKYDUEL_2)).ok)
        while (global.isNotEmpty()) global.removeLast().run()

        assertTrue(host.started.isEmpty(), "onStart ran for an ended match: ${host.started.map { it.info() }}")
        assertTrue(host.ended.isEmpty(), "onEnd ran for a match its host never heard of")
        assertTrue(warnings.isEmpty(), "warnings: $warnings")
        assertTrue(hosts.report().matchesList.isEmpty())
    }

    @Test
    fun `a match nobody opens is ended after 60 seconds`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)
        hosts.start(order(maxSeconds = 3600))
        runGlobal()

        now += 59_999
        hosts.tick()
        assertEquals(MatchState.State.STARTING, states()[SKYDUEL_1])

        now += 1
        hosts.tick()
        runGlobal()
        assertTrue(states().isEmpty())
        assertEquals(1, host.ended.size)
    }

    @Test
    fun `an open match is ended after its max seconds and one with 0 never`() {
        val host = RecordingHost(whenStarted = { it.open() })
        hosts.host("skyduel", host)
        hosts.start(order(maxSeconds = 300))
        hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2, maxSeconds = 0))
        runGlobal()

        now += 299_999
        hosts.tick()
        assertEquals(setOf(SKYDUEL_1, SKYDUEL_2), states().keys)

        now += 1
        hosts.tick()
        assertEquals(setOf(SKYDUEL_2), states().keys)

        now += 24 * 3600 * 1000L
        hosts.tick()
        runGlobal()
        assertEquals(setOf(SKYDUEL_2), states().keys)
        assertEquals(listOf(SKYDUEL_1), host.ended.map { it.info().id() })
    }

    @Test
    fun `closing the handle stops new matches and keeps the running one`() {
        val host = RecordingHost(whenStarted = { it.running() })
        val handle = hosts.host("skyduel", host)
        hosts.start(order())
        runGlobal()

        handle.close()
        assertTrue(hosts.report().gamesList.isEmpty())
        assertEquals(MatchOutcome.Refusal.NO_HOST, hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).refusal)
        assertEquals(mapOf(SKYDUEL_1 to MatchState.State.RUNNING), states())

        val next = RecordingHost()
        hosts.host("skyduel", next)
        handle.close()
        assertEquals(listOf("skyduel"), hosts.report().gamesList, "a stale handle closed its successor")

        hosts.end(end(SKYDUEL_1))
        runGlobal()
        assertEquals(1, host.ended.size)
        assertTrue(next.ended.isEmpty())
    }

    @Test
    fun `an onStart that throws ends the match and the next order is accepted`() {
        val failure = IllegalStateException("the arena did not load")
        var fail = true
        val host = RecordingHost(whenStarted = { if (fail) throw failure })
        hosts.host("skyduel", host)

        assertTrue(hosts.start(order()).ok)
        runGlobal()
        assertTrue(states().isEmpty())
        assertEquals(1, host.ended.size)
        assertEquals(failure, warnings.single().second)

        fail = false
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
        runGlobal()
        assertEquals(setOf(SKYDUEL_2), states().keys)
    }

    @Test
    fun `an onEnd that throws is warned about and changes nothing else`() {
        val failure = IllegalStateException("the arena did not unload")
        val host = RecordingHost(whenEnded = { throw failure })
        hosts.host("skyduel", host)
        hosts.start(order())
        runGlobal()

        assertTrue(hosts.end(end(SKYDUEL_1)).ok)
        runGlobal()
        assertEquals(failure, warnings.single().second)
        assertTrue(states().isEmpty())
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
    }

    @Test
    fun `a repeated start for a live match is accepted and starts nothing twice`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)
        hosts.start(order())
        val again = hosts.start(order(id = 13))
        runGlobal()

        assertTrue(again.ok)
        assertEquals(13L, again.id)
        assertEquals(1, host.started.size)
        assertEquals(1, hosts.report().matchesCount)
    }

    @Test
    fun `ending an unknown match is refused UNKNOWN_MATCH`() {
        val outcome = hosts.end(end(SKYDUEL_1))
        assertFalse(outcome.ok)
        assertEquals(12L, outcome.id)
        assertEquals(MatchOutcome.Refusal.UNKNOWN_MATCH, outcome.refusal)
    }

    @Test
    fun `open on an ended match throws`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)
        hosts.start(order())
        runGlobal()
        val match = host.started.single()
        match.end()

        assertThrows<IllegalStateException> { match.open() }
        assertThrows<IllegalStateException> { match.running() }
    }

    @Test
    fun `every change calls changed`() {
        val host = RecordingHost()
        val handle = hosts.host("skyduel", host)
        assertEquals(1, changes, "hosting a game")

        hosts.start(order())
        assertEquals(2, changes, "a match started")
        runGlobal()
        val match = host.started.single()

        match.open()
        assertEquals(3, changes, "opened")
        match.open()
        assertEquals(3, changes, "opened again, which changes nothing")
        match.running()
        assertEquals(4, changes, "running")

        handle.close()
        assertEquals(5, changes, "the game is no longer hosted")
        handle.close()
        assertEquals(5, changes, "closed again, which changes nothing")

        match.end()
        assertEquals(6, changes, "ended")
        hosts.end(end(SKYDUEL_1))
        hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2))
        assertEquals(6, changes, "refusals change nothing")
    }

    @Test
    fun `a seat in an open match is granted and reported`() {
        val match = openMatch()
        val before = changes

        val outcome = hosts.seat(seat(ALICE))

        assertTrue(outcome.ok, "outcome: $outcome")
        assertEquals(21L, outcome.id)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(listOf(ALICE), match.info().players())
        assertEquals(emptyList<UUID>(), match.players(), "a seat nobody took up counts as present")
        assertNull(hosts.matchOf(ALICE))
        assertTrue(hosts.admits(ALICE))
        assertFalse(hosts.admits(BOB))
        assertEquals(before + 1, changes)
        assertTrue(playerTasks.isEmpty(), "a player who is not here was handed to their region")
    }

    @Test
    fun `a starting match seats nobody`() {
        hosts.host("skyduel", RecordingHost())
        hosts.start(order())
        runGlobal()

        val outcome = hosts.seat(seat(ALICE))
        assertFalse(outcome.ok)
        assertEquals(SeatOutcome.Refusal.NOT_JOINABLE, outcome.refusal)
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `an unknown match seats nobody`() {
        val outcome = hosts.seat(seat(ALICE))
        assertFalse(outcome.ok)
        assertEquals(21L, outcome.id)
        assertEquals(SeatOutcome.Refusal.UNKNOWN_MATCH, outcome.refusal)

        val match = openMatch()
        match.end()
        assertEquals(SeatOutcome.Refusal.UNKNOWN_MATCH, hosts.seat(seat(ALICE, id = 22)).refusal)
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `a seat after shutDown is refused SHUTTING_DOWN`() {
        openMatch()
        hosts.shutDown()

        assertEquals(SeatOutcome.Refusal.SHUTTING_DOWN, hosts.seat(seat(ALICE)).refusal)
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `a player that is not a UUID is refused`() {
        openMatch()
        val before = changes

        val outcome = hosts.seat(seat(ALICE).toBuilder().setPlayerUuid("alice").build())
        assertFalse(outcome.ok)
        assertEquals(SeatOutcome.Refusal.REFUSAL_UNSPECIFIED, outcome.refusal)
        assertFalse(hosts.seat(seat(ALICE).toBuilder().setPlayerUuid("1-2-3-4-5").build()).ok)
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertEquals(before, changes)
    }

    @Test
    fun `two orders for the last seat give one ok and one FULL`() {
        val pool = Executors.newFixedThreadPool(2)
        try {
            repeat(200) { round ->
                val racing = MatchHosts(setOf("skyduel"), "arena-3", { now }, ::heap, { it.run() }, { _, task -> task.run() }, {}, { _, _ -> })
                racing.host("skyduel", RecordingHost(whenStarted = { it.open() }))
                racing.start(order(maxPlayers = 2))
                assertTrue(racing.seat(seat(CAROL, id = 20)).ok)
                val gate = CyclicBarrier(2)

                val outcomes = listOf(ALICE, BOB)
                    .mapIndexed { i, player -> pool.submit(Callable { gate.await(); racing.seat(seat(player, id = 21L + i)) }) }
                    .map { it.get(5, TimeUnit.SECONDS) }

                assertEquals(1, outcomes.count { it.ok }, "round $round: $outcomes")
                assertEquals(listOf(SeatOutcome.Refusal.FULL), outcomes.filterNot { it.ok }.map { it.refusal }, "round $round")
                assertEquals(2, racing.report().matchesList.single().playersCount, "round $round")
            }
        } finally {
            pool.shutdownNow()
        }
    }

    @Test
    fun `a seat nobody logs in for frees its place after 30 seconds`() {
        openMatch(maxPlayers = 1)
        assertTrue(hosts.seat(seat(ALICE)).ok)

        now += 29_999
        hosts.tick()
        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(BOB, id = 22)).refusal)
        assertTrue(hosts.admits(ALICE))

        now += 1
        val before = changes
        hosts.tick()
        assertEquals(before + 1, changes, "an expired seat left the report without a change")
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertFalse(hosts.admits(ALICE))
        assertTrue(hosts.seat(seat(BOB, id = 23)).ok)
    }

    @Test
    fun `a login the door lets in keeps a pending seat for 300 seconds from then`() {
        val match = openMatch()
        assertTrue(hosts.seat(seat(ALICE)).ok)

        now += 20_000
        assertTrue(hosts.letsIn(ALICE))
        assertFalse(hosts.letsIn(BOB))
        now += 299_999
        hosts.tick()
        assertTrue(hosts.admits(ALICE), "a login let in lost its seat in the configuration phase")

        assertSame(match, hosts.arrived(ALICE))
    }

    @Test
    fun `a login let in that never joins lapses after 300 seconds`() {
        openMatch()
        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.letsIn(ALICE))

        now += MatchSeats.PENDING_MILLIS
        val before = changes
        hosts.tick()

        assertEquals(before + 1, changes)
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertFalse(hosts.letsIn(ALICE))
    }

    @Test
    fun `a login let in leaves present and away seats as they are`() {
        val match = openMatch()
        onServerIn(SKYDUEL_1)

        assertTrue(hosts.letsIn(ALICE), "a reconnect before the old session is dropped was refused")
        assertSame(match, hosts.matchOf(ALICE))
        hosts.leaving(ALICE)
        now += 30_000
        assertTrue(hosts.letsIn(ALICE))
        now += 30_000
        hosts.tick()

        assertFalse(hosts.admits(ALICE), "a login let in stretched the rejoin time")
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
    }

    @Test
    fun `a player seated twice in one match is seated once`() {
        val host = RecordingHost()
        val match = openMatch(host)
        assertTrue(hosts.seat(seat(ALICE)).ok)
        val before = changes

        val again = hosts.seat(seat(ALICE, id = 22))
        assertTrue(again.ok)
        assertEquals(22L, again.id)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(before, changes)

        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        assertTrue(hosts.seat(seat(ALICE, id = 23)).ok)
        hosts.leaving(ALICE)
        assertTrue(hosts.seat(seat(ALICE, id = 24)).ok)
        runPlayers()
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
        assertEquals(listOf(ALICE), match.info().players())
        assertTrue(hosts.admits(ALICE), "a repeated order took the away seat")
    }

    @Test
    fun `asking again for an away seat renews it`() {
        openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)

        now += 59_000
        assertTrue(hosts.seat(seat(ALICE, id = 22)).ok)
        now += 2_000
        hosts.tick()

        assertTrue(hosts.admits(ALICE), "the seat lapsed with the rejoin time it was renewed inside")
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))

        now += MatchSeats.PENDING_MILLIS - 2_000
        hosts.tick()
        assertFalse(hosts.admits(ALICE), "a renewed seat outlived the 300 seconds")
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
    }

    @Test
    fun `asking again for a pending seat starts its 30 seconds again`() {
        openMatch()
        hosts.seat(seat(ALICE))

        now += 20_000
        assertTrue(hosts.seat(seat(ALICE, id = 22)).ok)
        now += 29_999
        hosts.tick()
        assertTrue(hosts.admits(ALICE))

        now += 1
        hosts.tick()
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `asking again for a present seat leaves it present`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)

        assertTrue(hosts.seat(seat(ALICE, id = 22)).ok)
        now += MatchSeats.PENDING_MILLIS
        hosts.tick()

        assertSame(match, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE), match.players())
        assertEquals(listOf("skyduel-1 join alice"), heard)
    }

    @Test
    fun `a released pending seat ends at once and its host hears nothing`() {
        openMatch()
        hosts.seat(seat(ALICE))
        val before = changes

        hosts.release(release(ALICE))

        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertFalse(hosts.admits(ALICE))
        assertFalse(hosts.holdsSeat(ALICE))
        assertEquals(before + 1, changes)
        assertNull(hosts.arrived(ALICE))
        hosts.joined(ALICE)
        assertEquals(emptyList<String>(), heard)
    }

    @Test
    fun `a released away seat ends at once`() {
        openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)
        val before = changes

        hosts.release(release(ALICE))

        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertFalse(hosts.holdsSeat(ALICE))
        assertEquals(before + 1, changes)
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
    }

    @Test
    fun `a released present seat stays while the player does and ends at their quit`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        val before = changes

        hosts.release(release(ALICE))
        now += MatchSeats.PENDING_MILLIS
        hosts.tick()

        assertSame(match, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(before, changes)

        hosts.leaving(ALICE)

        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1), "a released seat took the rejoin time")
        assertFalse(hosts.admits(ALICE))
        assertEquals(before + 1, changes)
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
    }

    @Test
    fun `a seat asked for again after its release keeps the rejoin time`() {
        openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)

        hosts.release(release(ALICE))
        assertTrue(hosts.seat(seat(ALICE, id = 22)).ok)
        hosts.leaving(ALICE)

        assertTrue(hosts.admits(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
    }

    @Test
    fun `a release for another match, an unknown player or no UUID changes nothing`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        hosts.seat(seat(ALICE))
        val before = changes

        hosts.release(release(ALICE, matchId = TOWER_1))
        hosts.release(release(BOB))
        hosts.release(release(ALICE).toBuilder().setPlayerUuid("alice").build())

        assertTrue(hosts.admits(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(before, changes)
    }

    @Test
    fun `a closed door gives no new seat and keeps the seats it gave`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        hosts.seat(seat(ALICE))
        doorOpen = false

        val refused = hosts.seat(seat(BOB, id = 22))
        assertFalse(refused.ok)
        assertEquals(SeatOutcome.Refusal.NOT_JOINABLE, refused.refusal)
        assertEquals(SeatOutcome.Refusal.NOT_JOINABLE, hosts.seat(seat(ALICE, matchId = TOWER_1, id = 23)).refusal)
        assertTrue(hosts.seat(seat(ALICE, id = 24)).ok)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertFalse(hosts.admits(BOB))

        doorOpen = true
        assertTrue(hosts.seat(seat(BOB, id = 25)).ok)
    }

    @Test
    fun `an arriving player turns present and the host hears onJoin`() {
        val seen = mutableListOf<List<UUID>>()
        val host = RecordingHost(whenJoined = { match, _ -> seen += fromAnotherThread { match.players() } })
        val match = openMatch(host)
        hosts.seat(seat(ALICE))

        assertTrue(hosts.admits(ALICE))
        assertSame(match, hosts.arrived(ALICE))
        assertEquals(listOf(ALICE), match.players())
        assertSame(match, hosts.matchOf(ALICE))
        assertFalse(hosts.admits(ALICE), "a player who is here was admitted again")
        assertEquals(emptyList<String>(), heard, "onJoin came before the join")

        hosts.joined(ALICE)
        assertEquals(listOf("skyduel-1 join alice"), heard)
        assertEquals(listOf(listOf(ALICE)), seen, "onJoin ran under the lock")
        assertTrue(warnings.isEmpty(), "warnings: $warnings")
        assertThrows<UnsupportedOperationException> { match.players().add(BOB) }
    }

    @Test
    fun `matchOfWorld finds a live match by its world`() {
        val match = openMatch()
        val other = openMatch(RecordingHost(), game = "tower", matchId = TOWER_1)

        assertSame(match, hosts.matchOfWorld(match.worldName("arena")))
        assertSame(match, hosts.matchOfWorld(match.worldName("arena_nether")))
        assertSame(match, hosts.matchOfWorld("${SKYDUEL_1}_anything"))
        assertSame(other, hosts.matchOfWorld(other.worldName("lobby")))
        assertTrue(hosts.isLive(SKYDUEL_1))
        assertTrue(hosts.isLive(TOWER_1))
    }

    @Test
    fun `matchOfWorld is empty for an ended match and a plain world`() {
        val match = openMatch()
        val world = match.worldName("arena")

        assertNull(hosts.matchOfWorld("world"))
        assertNull(hosts.matchOfWorld("world_nether"))
        assertNull(hosts.matchOfWorld("${TOWER_1}_arena"))
        assertFalse(hosts.isLive(TOWER_1))

        match.end()

        assertNull(hosts.matchOfWorld(world))
        assertFalse(hosts.isLive(SKYDUEL_1))
        assertEquals(world, match.worldName("arena"), "the name is good after the end")
    }

    @Test
    fun `a match is held from the accepted start until its teardown`() {
        hosts.host("skyduel", RecordingHost(whenEnded = { told += "held at onEnd ${hosts.holds(SKYDUEL_1)}" }))
        assertFalse(hosts.holds(SKYDUEL_1))
        assertTrue(hosts.start(order()).ok)
        assertTrue(hosts.holds(SKYDUEL_1), "before onStart")
        runGlobal()

        assertTrue(hosts.end(end(SKYDUEL_1)).ok)
        assertFalse(hosts.isLive(SKYDUEL_1))
        assertTrue(hosts.holds(SKYDUEL_1), "ended, not torn down")
        runGlobal()

        assertEquals(listOf("held at onEnd true", "gone $SKYDUEL_1 []"), told)
        assertFalse(hosts.holds(SKYDUEL_1))
    }

    @Test
    fun `a match whose end cannot be scheduled is not held`() {
        openMatch()
        globalRefuses = true

        hosts.end(end(SKYDUEL_1))

        assertFalse(hosts.holds(SKYDUEL_1))
    }

    @Test
    fun `a match names its worlds and lists the loaded ones sorted`() {
        val match = openMatch()
        assertEquals("${SKYDUEL_1}_arena", match.worldName("arena"))
        assertThrows<IllegalArgumentException> { match.worldName("Arena") }
        assertEquals(emptyList<String>(), match.worldNames())

        loadedWorlds[SKYDUEL_1] = listOf("${SKYDUEL_1}_b", "${SKYDUEL_1}_a")

        assertEquals(listOf("${SKYDUEL_1}_a", "${SKYDUEL_1}_b"), match.worldNames())
        assertThrows<UnsupportedOperationException> { match.worldNames().add("x") }

        loadedWorlds.clear()
        match.end()

        assertEquals(emptyList<String>(), match.worldNames())
    }

    @Test
    fun `an arriving player without a seat is only noted`() {
        openMatch()

        assertNull(hosts.arrived(ALICE))
        hosts.joined(ALICE)

        assertEquals(emptyList<String>(), heard)
        assertNull(hosts.matchOf(ALICE))
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
    }

    @Test
    fun `a leaving player is away and the host hears onLeave`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        val before = changes

        hosts.leaving(ALICE)

        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
        assertEquals(emptyList<UUID>(), match.players())
        assertEquals(listOf(ALICE), match.info().players())
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertNull(hosts.matchOf(ALICE))
        assertTrue(hosts.admits(ALICE))
        assertEquals(before, changes, "the report did not change")
    }

    @Test
    fun `a leaving player in a game without rejoin time gives up the seat`() {
        val match = openMatch(rejoinSeconds = 0)
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        val before = changes

        hosts.leaving(ALICE)

        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
        assertEquals(emptyList<UUID>(), match.info().players())
        assertFalse(hosts.admits(ALICE))
        assertEquals(before + 1, changes)
    }

    @Test
    fun `a player who returns inside the rejoin time is admitted and joins again`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)

        now += 59_999
        hosts.tick()
        assertTrue(hosts.admits(ALICE))
        assertSame(match, hosts.arrived(ALICE))
        hosts.joined(ALICE)

        assertEquals(
            listOf("skyduel-1 join alice", "skyduel-1 leave alice", "skyduel-1 join alice"),
            heard,
        )
        assertEquals(listOf(ALICE), match.players())
    }

    @Test
    fun `after the rejoin time the player is not admitted`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)

        now += 60_000
        assertFalse(hosts.admits(ALICE), "admitted before the tick dropped the seat")
        assertNull(hosts.arrived(ALICE))
        hosts.leaving(ALICE)

        val before = changes
        hosts.tick()
        assertEquals(before + 1, changes)
        assertEquals(emptyList<UUID>(), match.info().players())
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
    }

    @Test
    fun `an online player seated in another match leaves one and joins the other`() {
        val skyduel = openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        heard.clear()

        val outcome = hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))

        assertTrue(outcome.ok)
        assertEquals(emptyList<String>(), heard, "the hosts heard of the switch off the player's region")
        assertEquals(ALICE, playerTasks.single().first)
        assertSame(skyduel, hosts.matchOf(ALICE), "the seat moved before the switch")
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1))
        assertEquals(listOf(ALICE.toString()), seatedIn(TOWER_1))
        assertEquals(emptyList<UUID>(), tower.players())
        assertEquals(listOf(ALICE), skyduel.players())

        runPlayers()
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice"), heard)
        assertSame(tower, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE), tower.players())
        assertEquals(emptyList<UUID>(), skyduel.players())
    }

    @Test
    fun `a second login of a present player is let in, and its join follows the first session's quit`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)

        assertFalse(hosts.admits(ALICE))
        assertTrue(hosts.holdsSeat(ALICE), "a reconnect before the old session is dropped holds no seat")
        hosts.leaving(ALICE)
        assertSame(match, hosts.arrived(ALICE))
        hosts.joined(ALICE)

        assertSame(match, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE), match.players())
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice", "skyduel-1 join alice"), heard)
    }

    @Test
    fun `a second login in a game without rejoin time finds no seat at its join`() {
        openMatch(rejoinSeconds = 0)
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)

        assertTrue(hosts.matchOf(ALICE) != null)
        hosts.leaving(ALICE)
        assertNull(hosts.arrived(ALICE))
        hosts.joined(ALICE)
        hosts.leaving(ALICE)

        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `leaving twice, or without having arrived, changes nothing`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        val before = changes

        hosts.leaving(ALICE)
        assertTrue(hosts.admits(ALICE), "a pending seat was lost to a quit that never joined")
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)
        hosts.leaving(ALICE)

        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
        assertEquals(listOf(ALICE), match.info().players())
        assertTrue(hosts.admits(ALICE))
        assertEquals(before, changes)
    }

    @Test
    fun `a match that ends while a switch is delivered gets no onJoin`() {
        lateinit var tower: Match
        openMatch(RecordingHost(whenLeft = { _, _ -> tower.end() }))
        tower = openMatch(game = "tower", matchId = TOWER_1)
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        heard.clear()

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        runGlobal()

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertNull(hosts.matchOf(ALICE))
    }

    @Test
    fun `a player who quits before the switch reaches their region leaves the match they were in`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        heard.clear()

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        hosts.leaving(ALICE)
        runPlayers()

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertEquals(listOf(ALICE), tower.info().players())
        assertTrue(hosts.admits(ALICE))
    }

    @Test
    fun `ending a match drops its seats and admits none of them`() {
        val host = RecordingHost()
        val match = openMatch(host)
        hosts.seat(seat(ALICE, id = 21))
        hosts.seat(seat(BOB, id = 22))
        hosts.seat(seat(CAROL, id = 23))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.arrived(CAROL)
        hosts.joined(CAROL)
        hosts.leaving(CAROL)
        heard.clear()

        match.end()
        runGlobal()

        assertEquals(1, host.ended.size)
        assertTrue(hosts.report().matchesList.isEmpty())
        assertFalse(hosts.admits(BOB))
        assertFalse(hosts.admits(CAROL))
        assertNull(hosts.matchOf(ALICE))
        assertEquals(emptyList<UUID>(), match.players())
        assertEquals(emptyList<UUID>(), match.info().players())
        assertEquals(emptyList<String>(), heard, "a match that ended told its host who was in it")

        val tower = openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 24)).ok)
        assertFalse(hosts.admits(ALICE), "a player still on the server waits for an arrival")
        runPlayers()
        assertSame(tower, hosts.matchOf(ALICE))
        assertEquals(listOf("tower-1 join alice"), heard)
    }

    @Test
    fun `a host sees its players in onEnd and they lose their seats after it`() {
        val seen = mutableListOf<Any?>()
        val match = openMatch(
            RecordingHost(
                whenEnded = { ended ->
                    seen.add(ended.players())
                    seen.add(hosts.seatOf(ALICE))
                    seen.add(hosts.presentIn(SKYDUEL_1))
                    seen.add(hosts.matchOf(ALICE))
                },
            ),
        )
        hosts.seat(seat(ALICE, id = 21))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.seat(seat(BOB, id = 22))
        hosts.arrived(BOB)
        hosts.joined(BOB)

        match.end()
        assertEquals(listOf(ALICE, BOB), match.players(), "the players left before onEnd")
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        runGlobal()

        assertEquals(listOf(listOf(ALICE, BOB), SKYDUEL_1, listOf(ALICE, BOB), null), seen)
        assertEquals(emptyList<UUID>(), match.players())
        assertEquals(emptyList<UUID>(), match.info().players())
        assertNull(hosts.seatOf(ALICE))
        assertEquals(emptyList<UUID>(), hosts.presentIn(SKYDUEL_1))
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 join bob"), heard, "a match that ended told its host who left it")
    }

    @Test
    fun `matchGone follows onEnd once, with the players who were present`() {
        val host = RecordingHost(whenEnded = { told += "onEnd ${it.players().map(NAMES::getValue)}" })
        val match = openMatch(host)
        hosts.seat(seat(ALICE, id = 21))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.seat(seat(BOB, id = 22))
        hosts.seat(seat(CAROL, id = 23))
        hosts.arrived(CAROL)
        hosts.joined(CAROL)
        hosts.leaving(CAROL)
        told.clear()

        match.end()
        match.end()
        hosts.end(end(SKYDUEL_1))
        assertEquals(emptyList<String>(), told, "told of the seats before onEnd")
        runGlobal()

        assertEquals(listOf("onEnd [alice]", "seats [alice]", "gone $SKYDUEL_1 [alice]"), told)
        assertEquals(1, host.ended.size)
    }

    @Test
    fun `a match ended before onStart is torn down without onEnd`() {
        val host = RecordingHost()
        hosts.host("skyduel", host)

        hosts.start(order())
        hosts.end(end(SKYDUEL_1, id = 0))
        runGlobal()
        hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2))
        hosts.end(end(SKYDUEL_2))
        while (global.isNotEmpty()) global.removeLast().run()

        assertEquals(listOf("gone $SKYDUEL_1 []", "gone $SKYDUEL_2 []"), told)
        assertTrue(host.started.isEmpty())
        assertTrue(host.ended.isEmpty())
    }

    @Test
    fun `a match whose onStart throws is torn down after its onEnd`() {
        val failure = IllegalStateException("the arena did not load")
        hosts.host(
            "skyduel",
            RecordingHost(
                whenStarted = {
                    it.open()
                    hosts.seat(seat(ALICE))
                    hosts.arrived(ALICE)
                    throw failure
                },
                whenEnded = { told += "onEnd ${it.players().map(NAMES::getValue)}" },
            ),
        )

        assertTrue(hosts.start(order()).ok)
        runGlobal()

        assertEquals(listOf("seats [alice]", "onEnd [alice]", "seats [alice]", "gone $SKYDUEL_1 [alice]"), told)
        assertEquals(failure, warnings.single().second)

        told.clear()
        val inline = MatchHosts(
            setOf("skyduel"), "arena-3", { now }, ::heap, { it.run() }, { _, task -> task.run() }, {}, { _, _ -> },
            seatChanges = seatChanges,
            switching = switching,
        )
        inline.host("skyduel", RecordingHost(whenStarted = { throw failure }, whenEnded = { told += "onEnd" }))
        assertTrue(inline.start(order()).ok)
        assertEquals(listOf("onEnd", "gone $SKYDUEL_1 []"), told)
    }

    @Test
    fun `a pending seat in an ended match admits no login`() {
        val match = openMatch()
        hosts.seat(seat(ALICE, id = 21))
        hosts.seat(seat(BOB, id = 22))
        hosts.arrived(BOB)
        hosts.joined(BOB)
        hosts.leaving(BOB)
        hosts.seat(seat(CAROL, id = 23))
        hosts.arrived(CAROL)
        hosts.joined(CAROL)
        told.clear()

        match.end()

        assertFalse(hosts.admits(ALICE))
        assertFalse(hosts.holdsSeat(ALICE))
        assertFalse(hosts.admits(BOB))
        assertFalse(hosts.holdsSeat(BOB))
        assertFalse(hosts.holdsSeat(CAROL), "a reconnect to a match that has ended holds a seat")
        assertNull(hosts.arrived(ALICE))
        hosts.joined(ALICE)
        assertEquals(listOf(CAROL), match.players())
        assertEquals(emptyList<String>(), told)
        assertEquals(listOf("skyduel-1 join bob", "skyduel-1 leave bob", "skyduel-1 join carol"), heard)
    }

    @Test
    fun `an ended match takes no new seat and leaves the report before onEnd`() {
        val match = openMatch()
        hosts.seat(seat(ALICE, id = 21))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.seat(seat(BOB, id = 22))
        val before = changes

        match.end()

        assertEquals(before + 1, changes)
        assertTrue(hosts.report().matchesList.isEmpty())
        assertEquals(MatchInfo.State.ENDED, match.info().state())
        assertEquals(listOf(ALICE, BOB), match.info().players())
        assertEquals(listOf(ALICE), match.players())
        assertEquals(SeatOutcome.Refusal.UNKNOWN_MATCH, hosts.seat(seat(CAROL, id = 23)).refusal)
        assertEquals(SeatOutcome.Refusal.UNKNOWN_MATCH, hosts.seat(seat(ALICE, id = 24)).refusal)
        hosts.release(release(BOB))
        hosts.release(release(ALICE))
        assertEquals(before + 1, changes, "a release in a match that has ended changed the report")

        runGlobal()

        assertEquals(emptyList<UUID>(), match.info().players())
        assertEquals(before + 1, changes, "the teardown changed the report")
    }

    @Test
    fun `seating a present player elsewhere tells seatsChanged`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        hosts.seat(seat(ALICE, id = 21))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.seat(seat(BOB, id = 22))
        told.clear()

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 23))
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 24))
        hosts.seat(seat(BOB, matchId = TOWER_1, id = 25))
        runPlayers()
        assertEquals(listOf("seats [alice]", "seats [alice]"), told, "the seat she left at onLeave, then the seat she took")

        tower.end()
        heard.clear()
        told.clear()
        assertTrue(hosts.seat(seat(ALICE, id = 26)).ok)
        runPlayers()
        runGlobal()

        assertEquals(listOf("skyduel-1 join alice"), heard, "the host of a match that has ended heard onLeave")
        assertEquals(listOf("seats [alice]", "gone $TOWER_1 []"), told)
    }

    @Test
    fun `arrival and quit tell seatsChanged`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        assertEquals(emptyList<String>(), told, "a seat nobody took up was told")

        hosts.arrived(ALICE)
        assertEquals(listOf("seats [alice]"), told)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        assertNull(hosts.arrived(BOB))
        hosts.leaving(BOB)
        assertEquals(List(3) { "seats [alice]" }, told)

        match.end()
        hosts.leaving(ALICE)
        assertEquals(emptyList<UUID>(), match.players())
        assertFalse(hosts.admits(ALICE))
        runGlobal()

        assertEquals(List(4) { "seats [alice]" } + "gone $SKYDUEL_1 []", told)
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice", "skyduel-1 join alice"), heard)
    }

    @Test
    fun `a seat whose time runs out during the arrival is not taken up`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        now += MatchSeats.UNSEEN_MILLIS - 1
        clockStep = 1

        val arrived = hosts.arrived(ALICE)
        clockStep = 0

        assertNull(arrived, "a player was let in on a seat that is not present")
        assertEquals(emptyList<UUID>(), match.players())
        assertEquals(emptyList<String>(), told)
    }

    @Test
    fun `a match whose end cannot be scheduled drops its seats at once`() {
        val host = RecordingHost()
        val match = openMatch(host)
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        told.clear()
        globalRefuses = true

        match.end()

        assertEquals(emptyList<UUID>(), match.players())
        assertEquals(emptyList<UUID>(), match.info().players())
        assertNull(hosts.seatOf(ALICE))
        assertTrue(host.ended.isEmpty())
        assertEquals(emptyList<String>(), told)
        assertTrue(warnings.single().first.contains(match.info().name()), "warnings: $warnings")
    }

    @Test
    fun `an Error in seatsChanged still lets matchGone come`() {
        val match = openMatch()
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        told.clear()
        val failure = Error("the rule broke")
        whenTold = { if (told.last().startsWith("seats")) throw failure }

        match.end()
        runGlobal()

        assertEquals(listOf("seats [alice]", "gone $SKYDUEL_1 [alice]"), told)
        assertEquals(failure, warnings.single().second)
    }

    @Test
    fun `no SeatChanges call happens under the lock`() {
        whenTold = { fromAnotherThread { hosts.report() } }
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)

        hosts.seat(seat(ALICE, id = 21))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        hosts.leaving(ALICE)
        hosts.arrived(ALICE)
        hosts.joined(ALICE)
        skyduel.end()
        runGlobal()
        hosts.end(end(TOWER_1))
        runGlobal()

        assertEquals(
            List(5) { "seats [alice]" } + listOf("gone $SKYDUEL_1 []", "seats [alice]", "gone $TOWER_1 [alice]"),
            told,
        )
        assertTrue(warnings.isEmpty(), "warnings: $warnings")
    }

    @Test
    fun `the server refuses a seat beyond 4096`() {
        openMatch(maxPlayers = 5000)
        openMatch(game = "tower", matchId = TOWER_1)
        val players = List(MatchSeats.MAX_SEATS) { UUID(7, it.toLong()) }
        players.forEachIndexed { i, player -> assertTrue(hosts.seat(seat(player, id = i + 100L)).ok, "seat $i") }

        val beyond = hosts.seat(seat(ALICE, id = 1))
        assertEquals(SeatOutcome.Refusal.FULL, beyond.refusal)
        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(ALICE, matchId = TOWER_1, id = 2)).refusal)
        assertTrue(hosts.seat(seat(players[0], matchId = TOWER_1, id = 3)).ok, "a move between matches was refused")
        assertEquals(MatchSeats.MAX_SEATS, hosts.report().matchesList.sumOf { it.playersCount })
    }

    @Test
    fun `a host that throws in onJoin is logged and the seat stays`() {
        val failure = IllegalStateException("no spawn point")
        val match = openMatch(RecordingHost(whenJoined = { _, _ -> throw failure }))
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)

        hosts.joined(ALICE)

        assertEquals(failure, warnings.single().second)
        assertEquals(listOf(ALICE), match.players())
        assertSame(match, hosts.matchOf(ALICE))
        hosts.leaving(ALICE)
        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
    }

    @Test
    fun `a host that throws in onLeave is logged and the seat is away all the same`() {
        val failure = IllegalStateException("no scoreboard")
        val match = openMatch(RecordingHost(whenLeft = { _, _ -> throw failure }))
        hosts.seat(seat(ALICE))
        hosts.arrived(ALICE)
        hosts.joined(ALICE)

        hosts.leaving(ALICE)

        assertEquals(failure, warnings.single().second)
        assertEquals(emptyList<UUID>(), match.players())
        assertEquals(listOf(ALICE), match.info().players())
        assertTrue(hosts.admits(ALICE))
    }

    @Test
    fun `seats, joins and quits from several threads leave every onJoin matched by an onLeave or a present seat`() {
        val players = List(16) { UUID(0x5c1f9a7e00004000L, it.toLong()) }
        val regions = players.associateWith { Executors.newSingleThreadExecutor() }
        val held = ConcurrentHashMap<String, AtomicInteger>()
        val problems = ConcurrentLinkedQueue<String>()
        val joins = AtomicInteger()
        val full = AtomicInteger()
        val marked = AtomicInteger()
        val host = object : MatchHost {
            override fun onStart(match: Match) = match.open()

            override fun onEnd(match: Match) = Unit

            override fun onJoin(match: Match, player: UUID) {
                joins.incrementAndGet()
                val n = held.computeIfAbsent("${match.info().id()} $player") { AtomicInteger() }.incrementAndGet()
                if (n != 1) problems += "onJoin: ${match.info().name()} holds $player $n times"
            }

            override fun onLeave(match: Match, player: UUID) {
                val n = held.computeIfAbsent("${match.info().id()} $player") { AtomicInteger() }.decrementAndGet()
                if (n != 0) problems += "onLeave: ${match.info().name()} holds $player $n times"
            }
        }
        lateinit var threaded: MatchHosts
        threaded = MatchHosts(
            setOf("skyduel", "tower"), "arena-3", { now }, ::heap,
            onGlobal = { it.run() },
            onPlayer = { player, task -> regions.getValue(player).execute(task) },
            changed = {
                val report = threaded.report()
                val all = report.matchesList.flatMap { it.playersList + it.beyondSeatsList }
                if (all.size != all.toSet().size) problems += "a player in two matches: $all"
                if (all.size > MatchSeats.MAX_SEATS) problems += "${all.size} seats"
                report.matchesList.filter { it.playersCount > it.maxPlayers }.forEach { problems += "over max_players: $it" }
                report.matchesList.filter { it.beyondSeatsList != it.beyondSeatsList.sorted() }.forEach { problems += "unsorted: $it" }
            },
            warn = { message, error -> problems += "$message: $error" },
        )
        threaded.host("skyduel", host)
        threaded.host("tower", host)
        threaded.start(order(matchId = SKYDUEL_1, maxPlayers = 3, rejoinSeconds = 60))
        threaded.start(order(id = 12, matchId = SKYDUEL_2, number = 2, maxPlayers = 3, rejoinSeconds = 0))
        threaded.start(order(id = 13, matchId = TOWER_1, game = "tower", maxPlayers = 3))
        val matchIds = listOf(SKYDUEL_1, SKYDUEL_2, TOWER_1)

        fun Thread.reporting(): Thread = apply {
            uncaughtExceptionHandler = Thread.UncaughtExceptionHandler { thread, e -> problems += "${thread.name}: $e" }
            start()
        }
        val operators = List(4) { n ->
            Thread {
                val random = Random(n.toLong())
                repeat(3000) { i ->
                    val beyond = random.nextInt(6) == 0
                    val outcome = threaded.seat(seat(players[random.nextInt(players.size)], matchIds[random.nextInt(3)], i + 1L, beyond))
                    if (outcome.refusal == SeatOutcome.Refusal.FULL) full.incrementAndGet()
                    if (beyond && outcome.ok) marked.incrementAndGet()
                    if (random.nextInt(5) == 0) threaded.release(release(players[random.nextInt(players.size)], matchIds[random.nextInt(3)]))
                    if (n == 0 && i == 1500) threaded.end(end(TOWER_1))
                }
            }.reporting()
        }
        val clients = players.map { player ->
            Thread {
                var online = false
                repeat(400) {
                    regions.getValue(player).submit(Runnable {
                        if (online) {
                            threaded.leaving(player)
                            online = false
                        } else if (threaded.letsIn(player)) {
                            if (threaded.arrived(player) != null) {
                                threaded.joined(player)
                                online = true
                            } else {
                                threaded.leaving(player)
                            }
                        }
                    }).get(10, TimeUnit.SECONDS)
                    Thread.yield()
                }
            }.reporting()
        }
        (operators + clients).forEach {
            it.join(60_000)
            assertFalse(it.isAlive, "${it.name} still runs after 60 s")
        }
        regions.values.forEach { it.submit {}.get(10, TimeUnit.SECONDS) }
        regions.values.forEach { it.shutdown() }

        val live = threaded.report().matchesList.map { it.id }.toSet()
        val present = players.mapNotNull { p -> threaded.matchOf(p)?.let { "${it.info().id()} $p" } }.toSet()
        held.forEach { (key, n) ->
            val ended = key.substringBefore(' ') !in live
            if (!ended && (n.get() == 1) != (key in present)) problems += "$key: onJoin minus onLeave is ${n.get()}"
        }
        present.filter { held[it]?.get() != 1 }.forEach { problems += "$it is present and its host never heard onJoin" }
        assertTrue(problems.isEmpty(), problems.take(20).joinToString("\n"))
        assertEquals(setOf(SKYDUEL_1, SKYDUEL_2), live)
        assertTrue(joins.get() > 100, "only ${joins.get()} joins")
        assertTrue(full.get() > 0, "no seat order met a full match")
        assertTrue(marked.get() > 0, "no flagged order was granted")
    }

    private fun onServerIn(matchId: String, player: UUID = ALICE) {
        assertTrue(hosts.seat(seat(player, matchId = matchId, id = 20)).ok)
        assertTrue(hosts.arrived(player) != null)
        hosts.joined(player)
        steps.clear()
        heard.clear()
        told.clear()
    }

    @Test
    fun `a seat for a player on the server runs the six steps in order`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)

        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22)).ok)
        assertEquals(emptyList<String>(), steps, "a step ran off the player's region")
        assertEquals(listOf(ALICE.toString()), seatedIn(TOWER_1))

        runPlayerTasks()
        assertEquals(listOf("replayQuit alice", "seats [alice]", "skyduel-1 leave alice", "toHolding alice"), steps)
        assertNull(hosts.seatOf(ALICE), "the present seat went with onLeave")
        assertEquals(TOWER_1, hosts.heldSeatOf(ALICE))

        teleports.removeFirst().run()
        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "tower-1 join alice",
            ),
            steps,
        )
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
        assertTrue(playerTasks.isEmpty() && teleports.isEmpty())
    }

    @Test
    fun `matchOf during the quit replay is the old match`() {
        val skyduel = openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        val seen = mutableListOf<Any?>()
        whenReplayed = { event, player -> seen += event to hosts.matchOf(player) }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(listOf<Any?>("quit" to skyduel, "join" to tower), seen)
    }

    @Test
    fun `a player switched out of a match is no longer in it once its host heard onLeave`() {
        var inLeave: Pair<List<UUID>, Match?>? = null
        var atEnd: List<UUID>? = null
        openMatch(
            RecordingHost(
                whenLeft = { match, player ->
                    inLeave = match.players() to hosts.matchOf(player)
                    match.end()
                },
                whenEnded = { atEnd = it.players() },
            ),
        )
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()
        runGlobal()

        assertEquals(emptyList<UUID>(), atEnd)
        assertTrue("gone $SKYDUEL_1 []" in told, "told: $told")
        assertEquals(emptyList<UUID>() to null, inLeave)

        teleports.removeFirst().run()
        assertSame(tower, hosts.matchOf(ALICE))
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice"), heard)
    }

    @Test
    fun `a player who quits while the teleport is in flight hears onLeave once and nothing joins`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        hosts.leaving(ALICE)

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertNull(hosts.seatOf(ALICE))
        assertEquals(listOf(ALICE), tower.info().players())
        assertTrue(hosts.admits(ALICE), "the quit did not leave an away seat in the new match")

        assertSame(tower, hosts.arrived(ALICE))
        hosts.joined(ALICE)
        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))
        runPlayerTasks()
        val stale = teleports.removeFirst()
        val current = teleports.removeFirst()
        stale.run()
        assertTrue(steps.none { it.startsWith("replayJoin") }, "a teleport of the session that quit went on: $steps")
        assertEquals(SKYDUEL_1, hosts.heldSeatOf(ALICE))
        assertNull(hosts.seatOf(ALICE), "a teleport of the session that quit moved the seat")
        current.run()
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice", "tower-1 leave alice", "skyduel-1 join alice"), heard)
    }

    @Test
    fun `the new match ending before the seat moves still replays the join, with no onJoin and no seat`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        tower.end()
        runGlobal()
        teleports.removeFirst().run()

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertEquals("replayJoin alice", steps.last())
        assertNull(hosts.seatOf(ALICE))
        assertFalse(hosts.seatedHere(ALICE))
    }

    @Test
    fun `the new match torn down before the switch begins tells the old host and sends the player to the holding world`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))

        tower.end()
        runGlobal()
        assertEquals(listOf("seats [alice]", "gone $TOWER_1 []"), told, "the seat she was present in went untold")
        runPlayers()

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertEquals(listOf("skyduel-1 leave alice", "toHolding alice"), steps.takeLast(2))
        assertTrue(steps.none { it.startsWith("replay") }, "steps: $steps")
        assertNull(hosts.seatOf(ALICE))
        assertFalse(hosts.seatedHere(ALICE))
    }

    @Test
    fun `a seat moving out of a match torn down before the switch begins still holds the player here`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))

        skyduel.end()
        runGlobal()
        assertTrue("gone $SKYDUEL_1 [alice]" in told, "told: $told")

        assertEquals(TOWER_1, hosts.heldSeatOf(ALICE), "the switch into tower-1 is what places her")
        assertTrue(hosts.seatedHere(ALICE))
    }

    @Test
    fun `a switch task that finds the seat already moved sends nobody to the holding world`() {
        val host = RecordingHost()
        openMatch(host)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
        runGlobal()
        host.started.last().open()
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        hosts.seat(seat(ALICE, matchId = SKYDUEL_2, id = 23))

        playerTasks.removeFirst().second.run()
        teleports.removeFirst().run()
        playerTasks.removeFirst().second.run()

        assertEquals(1, steps.count { it == "toHolding alice" }, "steps: $steps")
        assertEquals(SKYDUEL_2, hosts.seatOf(ALICE))
    }

    @Test
    fun `a second order for a third match during the switch replays once and joins only the third`() {
        val host = RecordingHost()
        openMatch(host)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
        runGlobal()
        host.started.last().open()
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_2, id = 23)).ok)
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_2))
        runPlayers()

        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "skyduel-2 join alice",
            ),
            steps,
        )
        assertEquals(SKYDUEL_2, hosts.seatOf(ALICE))
    }

    @Test
    fun `a player whose match has ended is switched with both replays and no onLeave`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        skyduel.end()
        runGlobal()
        steps.clear()
        assertNull(hosts.seatOf(ALICE))

        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22)).ok)
        runPlayers()

        assertEquals(
            listOf("replayQuit alice", "toHolding alice", "seats [alice]", "replayJoin alice", "tower-1 join alice"),
            steps,
        )
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `seatedHere is true while a seat moves`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        skyduel.end()
        runGlobal()
        assertFalse(hosts.seatedHere(ALICE))

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        assertNull(hosts.seatOf(ALICE))
        assertTrue(hosts.seatedHere(ALICE), "the way out would kick a player whose seat is moving")
        assertTrue(hosts.holdsSeat(ALICE))
        teleports.removeFirst().run()
        assertTrue(hosts.seatedHere(ALICE))
        assertFalse(hosts.seatedHere(BOB))
    }

    @Test
    fun `a repeated order for the moving seat's match is granted and starts no second switch`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))

        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 23)).ok)
        runPlayerTasks()
        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 24)).ok)
        runPlayers()

        assertEquals(1, steps.count { it == "replayQuit alice" }, "steps: $steps")
        assertEquals(1, steps.count { it == "replayJoin alice" }, "steps: $steps")
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice"), heard)
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a quit replay that throws is warned about and the switch goes on`() = switchesDespite("replayQuit")

    @Test
    fun `a teleport to the holding world that throws is warned about and the switch goes on`() = switchesDespite("toHolding")

    @Test
    fun `a join replay that throws is warned about and onJoin still follows`() = switchesDespite("replayJoin")

    @Test
    fun `a wait for the respawn that throws is warned about and the switch goes on`() = switchesDespite("whenAlive")

    private fun switchesDespite(step: String) {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        throwIn = step

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "tower-1 join alice",
            ),
            steps,
        )
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
        assertTrue(hosts.seatedHere(ALICE))
        val warning = warnings.single()
        assertTrue(step in warning.first && ALICE.toString() in warning.first, "warning: ${warning.first}")

        throwIn = null
        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))
        runPlayers()
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE), "a failed switch left a mark that stops the next one")
    }

    @Test
    fun `an order back to the old match before the switch began takes the move back without a trace`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1, maxPlayers = 1)
        onServerIn(SKYDUEL_1)

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertTrue(hosts.seat(seat(BOB, matchId = TOWER_1, id = 24)).ok, "the place the move held stayed taken")
        assertEquals(1, playerTasks.size)
        runPlayers()

        assertEquals(emptyList<String>(), steps)
        assertEquals(emptyList<String>(), heard)
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `a release before the switch began takes the move back without a callback`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        val before = changes

        hosts.release(release(ALICE, matchId = TOWER_1))

        assertEquals(before + 1, changes)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertFalse(hosts.admits(ALICE))
        runPlayers()
        assertEquals(emptyList<String>(), steps)
        assertEquals(emptyList<String>(), heard)
        assertSame(skyduel, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE), skyduel.players())

        hosts.leaving(ALICE)
        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertTrue(hosts.admits(ALICE), "the seat taken back lost its rejoin time")
    }

    @Test
    fun `a release while the switch is in flight brings the player back to the old match`() {
        val skyduel = openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        hosts.release(release(ALICE, matchId = TOWER_1))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertEquals(SKYDUEL_1, hosts.heldSeatOf(ALICE))
        assertNull(hosts.seatOf(ALICE), "back in skyduel-1 before its host heard onJoin")
        assertEquals(emptyList<UUID>(), skyduel.players())
        runPlayers()

        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "skyduel-1 join alice",
            ),
            steps,
        )
        assertSame(skyduel, hosts.matchOf(ALICE))
        assertEquals(emptyList<UUID>(), tower.info().players())
        assertTrue(warnings.isEmpty(), "warnings: $warnings")
    }

    @Test
    fun `a release of a moving seat whose old match has ended leaves the player without a seat and in the holding world`() {
        val skyduel = openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        skyduel.end()
        runGlobal()
        steps.clear()
        told.clear()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        hosts.release(release(ALICE, matchId = TOWER_1))
        runPlayers()

        assertEquals(listOf("replayQuit alice", "toHolding alice", "seats [alice]", "replayJoin alice"), steps)
        assertEquals(emptyList<String>(), heard)
        assertNull(hosts.seatOf(ALICE))
        assertFalse(hosts.seatedHere(ALICE))
        assertEquals(emptyList<UUID>(), tower.info().players())

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 23))
        steps.clear()
        hosts.release(release(ALICE, matchId = TOWER_1))
        runPlayers()

        assertEquals(listOf("toHolding alice"), steps, "a move taken back before it began replayed a step")
        assertFalse(hosts.seatedHere(ALICE))
        assertEquals(emptyList<UUID>(), tower.info().players())
    }

    @Test
    fun `a seat taken back keeps a release the operator gave it before the move`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.release(release(ALICE))
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        hosts.release(release(ALICE, matchId = TOWER_1))
        runPlayers()

        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        hosts.leaving(ALICE)
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1), "a released seat taken back before the switch took the rejoin time")

        onServerIn(SKYDUEL_1)
        hosts.release(release(ALICE))
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 23))
        runPlayerTasks()
        hosts.release(release(ALICE, matchId = TOWER_1))
        runPlayers()

        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        hosts.leaving(ALICE)
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1), "a released seat moved back during the switch took the rejoin time")
    }

    @Test
    fun `a release of a seat moving out of a match that filled up meanwhile leaves the player without a seat`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        assertTrue(hosts.seat(seat(BOB, id = 23)).ok)

        hosts.release(release(ALICE, matchId = TOWER_1))

        assertEquals(listOf(BOB.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertNull(hosts.seatOf(ALICE))
        assertEquals(listOf("seats [alice]"), told)
        runPlayers()
        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertEquals(listOf("seats [alice]", "skyduel-1 leave alice", "toHolding alice"), steps)
    }

    @Test
    fun `a release of a seat moving out of a match that ended tells that the present seat went`() {
        val skyduel = openMatch(RecordingHost(whenEnded = { hosts.release(release(ALICE, matchId = TOWER_1)) }))
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))

        skyduel.end()
        runGlobal()

        assertEquals(listOf("seats [alice]", "gone $SKYDUEL_1 []"), told)
        assertNull(hosts.seatOf(ALICE))
        assertEquals(emptyList<UUID>(), tower.info().players())
    }

    @Test
    fun `a release after the switch completed ends the seat at the quit, as before`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        steps.clear()
        heard.clear()

        hosts.release(release(ALICE, matchId = TOWER_1))
        runPlayers()

        assertSame(tower, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(TOWER_1))
        assertEquals(emptyList<String>(), steps)
        hosts.leaving(ALICE)
        assertEquals(listOf("tower-1 leave alice"), heard)
        assertEquals(emptyList<String>(), seatedIn(TOWER_1), "a released seat took the rejoin time")
        assertFalse(hosts.admits(ALICE))
    }

    @Test
    fun `a release of a seat moving back into the match the player is in keeps them there and ends at the quit`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))

        hosts.release(release(ALICE, matchId = SKYDUEL_1))
        runPlayers()

        assertEquals(emptyList<String>(), steps)
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        hosts.leaving(ALICE)
        assertEquals(emptyList<String>(), seatedIn(SKYDUEL_1), "a released seat took the rejoin time")
    }

    @Test
    fun `a new match whose end cannot be scheduled tells who lost a moving seat with it`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        globalRefuses = true

        tower.end()

        assertNull(hosts.seatOf(ALICE))
        assertEquals(listOf("seats [alice]"), told)
    }

    @Test
    fun `a dead player is switched once they have respawned`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        dead += ALICE

        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22)).ok)
        runPlayers()

        assertEquals(emptyList<String>(), steps, "a step ran for a dead player")
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(TOWER_1))

        respawn(ALICE)
        runPlayers()

        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "tower-1 join alice",
            ),
            steps,
        )
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a dead player seated in a third match is switched once, into the third, after the respawn`() {
        val host = RecordingHost()
        openMatch(host)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
        runGlobal()
        host.started.last().open()
        onServerIn(SKYDUEL_1)
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_2, id = 23)).ok)
        runPlayers()
        assertEquals(emptyList<String>(), steps, "a step ran for a dead player")

        respawn(ALICE)
        runPlayers()

        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "skyduel-2 join alice",
            ),
            steps,
        )
        assertEquals(SKYDUEL_2, hosts.seatOf(ALICE))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
    }

    @Test
    fun `a dead player ordered back to the old match stays in it without a trace`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1, maxPlayers = 1)
        onServerIn(SKYDUEL_1)
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        val before = changes

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok)

        assertEquals(before + 1, changes)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertFalse(hosts.admits(ALICE))
        assertTrue(hosts.seat(seat(BOB, matchId = TOWER_1, id = 24)).ok, "the place the move held stayed taken")
        respawn(ALICE)
        runPlayers()

        assertEquals(emptyList<String>(), steps)
        assertEquals(emptyList<String>(), heard)
        assertSame(skyduel, hosts.matchOf(ALICE))
        assertEquals(listOf(ALICE), skyduel.players())
        hosts.leaving(ALICE)
        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertTrue(hosts.admits(ALICE), "the seat taken back lost its rejoin time")
    }

    @Test
    fun `an order back before the switch began is taken behind a closed door and refused into a full match`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        doorOpen = false

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok)
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))

        doorOpen = true
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 24))
        assertTrue(hosts.seat(seat(BOB, id = 25)).ok)
        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 26)).refusal)
        runPlayers()

        assertEquals(TOWER_1, hosts.seatOf(ALICE))
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice"), heard)
    }

    @Test
    fun `an order back to a match the operator had released keeps the seat to the quit`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.release(release(ALICE))
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok)
        runPlayers()
        hosts.leaving(ALICE)

        assertTrue(hosts.admits(ALICE), "the order back left the earlier release standing")
    }

    @Test
    fun `an order back to the old match while the switch is in flight is a second switch`() {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayerTasks()

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok)
        runPlayers()

        assertEquals(
            listOf(
                "replayQuit alice",
                "seats [alice]",
                "skyduel-1 leave alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "skyduel-1 join alice",
            ),
            steps,
        )
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a wait for the respawn that throws after running the switch does not run it again`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        throwIn = "whenAlive after"
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        tower.end()
        runGlobal()

        runPlayers()

        assertEquals(1, steps.count { it == "toHolding alice" }, "steps: $steps")
        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertTrue("whenAlive" in warnings.single().first)
    }

    @Test
    fun `a release while the player is dead takes the move back without a trace`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        hosts.release(release(ALICE, matchId = TOWER_1))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        respawn(ALICE)
        runPlayers()

        assertEquals(emptyList<String>(), steps)
        assertEquals(emptyList<String>(), heard)
        assertSame(skyduel, hosts.matchOf(ALICE))
        hosts.leaving(ALICE)
        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertTrue(hosts.admits(ALICE), "the seat taken back lost its rejoin time")
    }

    @Test
    fun `the new match ending while the player is dead tells the old host and sends them to the holding world after the respawn`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        tower.end()
        runGlobal()
        runPlayers()
        assertEquals(listOf("seats [alice]", "gone $TOWER_1 []"), steps, "a step ran for a dead player")
        assertEquals(emptyList<String>(), heard)

        respawn(ALICE)
        runPlayers()

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertEquals(listOf("skyduel-1 leave alice", "toHolding alice"), steps.takeLast(2))
        assertTrue(steps.none { it.startsWith("replay") }, "steps: $steps")
        assertNull(hosts.seatOf(ALICE))
        assertFalse(hosts.seatedHere(ALICE))
    }

    @Test
    fun `the old match ending while the player is dead switches them after the respawn without onLeave`() {
        val skyduel = openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        skyduel.end()
        runGlobal()
        runPlayers()
        assertEquals(listOf("seats [alice]", "gone $SKYDUEL_1 [alice]"), steps, "a step ran for a dead player")

        respawn(ALICE)
        runPlayers()

        assertEquals(
            listOf(
                "seats [alice]",
                "gone $SKYDUEL_1 [alice]",
                "replayQuit alice",
                "toHolding alice",
                "seats [alice]",
                "replayJoin alice",
                "tower-1 join alice",
            ),
            steps,
        )
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a player who quits while dead before the switch keeps an away seat in the new match`() {
        openMatch()
        val tower = openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        hosts.leaving(ALICE)

        assertEquals(listOf("seats [alice]", "skyduel-1 leave alice"), steps)
        assertNull(hosts.seatOf(ALICE))
        assertEquals(listOf(ALICE), tower.info().players())
        assertTrue(hosts.admits(ALICE), "the quit did not leave an away seat in the new match")
        assertSame(tower, hosts.arrived(ALICE))
        hosts.joined(ALICE)
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice"), heard)

        respawn(ALICE)
        runPlayers()
        assertEquals(listOf("skyduel-1 leave alice", "tower-1 join alice"), heard)
        assertTrue(steps.none { it.startsWith("replay") || it.startsWith("toHolding") }, "steps: $steps")
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a real join and quit of a dead player are not held for the respawn`() {
        openMatch()
        dead += ALICE

        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.arrived(ALICE) != null)
        hosts.joined(ALICE)
        hosts.leaving(ALICE)
        runPlayers()

        assertEquals(listOf("skyduel-1 join alice", "skyduel-1 leave alice"), heard)
        assertTrue(untilRespawn.isEmpty())
    }

    private fun twoMatches(whenHeld: (UUID) -> Duration = { Duration.ofMillis(500) }): SwitchHold {
        openMatch()
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        return hosts.holdSwitches(whenHeld)
    }

    private fun endHolds() {
        while (holding.isNotEmpty()) holding.removeFirst().second.run()
    }

    @Test
    fun `a held switch leaves the player in the old match until the hold is over`() {
        val asked = mutableListOf<Pair<UUID, String?>>()
        twoMatches { player ->
            asked += player to hosts.seatOf(player)
            Duration.ofMillis(501)
        }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        assertTrue(asked.isEmpty(), "the hold was asked off the player's region")
        runPlayers()

        assertEquals(listOf<Pair<UUID, String?>>(ALICE to SKYDUEL_1), asked)
        assertEquals(listOf(11L), holding.map { it.first })
        assertEquals(emptyList<String>(), steps)
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))

        endHolds()
        runPlayers()

        assertEquals(SWITCHED, steps)
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
        assertTrue(warnings.isEmpty(), "warnings: $warnings")
    }

    @Test
    fun `a switch waits once, for the longest hold`() {
        twoMatches()
        hosts.holdSwitches { Duration.ofSeconds(1) }
        hosts.holdSwitches { Duration.ZERO }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(listOf(20L), holding.map { it.first })
    }

    @Test
    fun `a closed hold, or one of no time, does not delay the switch`() {
        var asked = 0
        val closed = twoMatches { asked++; Duration.ofSeconds(1) }
        closed.close()
        closed.close()
        hosts.holdSwitches { Duration.ZERO }
        hosts.holdSwitches { Duration.ofSeconds(-1) }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(0, asked)
        assertTrue(holding.isEmpty())
        assertEquals(SWITCHED, steps)
    }

    @Test
    fun `closing one of two registrations of the same hold leaves the other`() {
        val hold = Function<UUID, Duration> { Duration.ofMillis(500) }
        twoMatches().close()
        hosts.holdSwitches(hold)
        hosts.holdSwitches(hold).run { close(); close() }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(1, holding.size)
    }

    @Test
    fun `a hold past the limit is cut to 5 seconds and warned about once`() {
        twoMatches { Duration.ofSeconds(Long.MAX_VALUE) }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertEquals(listOf(100L), holding.map { it.first })
        endHolds()
        runPlayers()
        assertEquals(TOWER_1, hosts.seatOf(ALICE))

        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))
        runPlayers()
        assertEquals(listOf(100L), holding.map { it.first })
        assertEquals(1, warnings.size, "warnings: $warnings")
    }

    @Test
    fun `a hold that throws is warned about and the switch goes on at once`() {
        val failure = NoClassDefFoundError("the plugin is disabled")
        twoMatches { throw failure }

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(SWITCHED, steps)
        assertEquals(failure, warnings.single().second)
    }

    @Test
    fun `a wait for the hold that throws is warned about and the switch goes on`() {
        twoMatches()
        throwIn = "after"

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertEquals(SWITCHED, steps)
        assertTrue("after" in warnings.single().first, "warnings: $warnings")
    }

    @Test
    fun `a first join and a quit are not held`() {
        openMatch()
        hosts.holdSwitches { throw AssertionError("asked") }
        onServerIn(SKYDUEL_1)

        hosts.leaving(ALICE)

        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertTrue(warnings.isEmpty(), "warnings: $warnings")
    }

    @Test
    fun `a player waiting in the holding world after their match is held too`() {
        twoMatches()
        assertTrue(hosts.end(end(SKYDUEL_1)).ok)
        runGlobal()
        steps.clear()

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertEquals(1, holding.size)
        assertEquals(emptyList<String>(), steps)

        endHolds()
        runPlayers()
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a seat taken back during the hold leaves no trace`() {
        twoMatches()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok)
        endHolds()
        runPlayers()

        assertEquals(emptyList<String>(), steps)
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))

        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 24))
        runPlayers()
        assertEquals(1, holding.size, "the hold taken back left a mark that stops the next switch")
        endHolds()
        runPlayers()
        assertEquals(TOWER_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a seat in a third match during the hold is asked about once and switched once`() {
        val host = RecordingHost()
        openMatch(host)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
        runGlobal()
        host.started.last().open()
        onServerIn(SKYDUEL_1)
        hosts.holdSwitches { Duration.ofMillis(500) }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()

        assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_2, id = 23)).ok)
        runPlayers()
        assertEquals(1, holding.size)
        assertEquals(emptyList<String>(), steps)

        endHolds()
        runPlayers()

        assertEquals(SWITCHED.dropLast(1) + "skyduel-2 join alice", steps)
        assertEquals(SKYDUEL_2, hosts.seatOf(ALICE))
    }

    @Test
    fun `the new match ending during the hold leaves the player in the old one`() {
        twoMatches()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertTrue(hosts.end(end(TOWER_1)).ok)
        runGlobal()
        runPlayers()
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))

        endHolds()
        runPlayers()

        assertEquals(listOf("gone $TOWER_1 []"), steps)
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `the new match ending during the hold, with the old one full, ends the hold`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.holdSwitches { Duration.ofMillis(500) }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertTrue(hosts.seat(seat(BOB, matchId = SKYDUEL_1, id = 23)).ok)
        assertTrue(hosts.end(end(TOWER_1)).ok)
        runGlobal()
        steps.clear()

        runPlayers()
        assertEquals(listOf("skyduel-1 leave alice", "toHolding alice"), steps, "the player waited for the hold without a seat")

        endHolds()
        runPlayers()
        assertEquals(2, steps.size, "the end of the hold did it again: $steps")
    }

    @Test
    fun `the new match ending during two holds gives one free seat back once`() {
        openMatch(maxPlayers = 2)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        onServerIn(SKYDUEL_1, BOB)
        hosts.holdSwitches { Duration.ofMillis(500) }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        hosts.seat(seat(BOB, matchId = TOWER_1, id = 23))
        runPlayers()
        assertTrue(hosts.seat(seat(CAROL, matchId = SKYDUEL_1, id = 24)).ok)
        assertTrue(hosts.end(end(TOWER_1)).ok)
        runGlobal()

        assertEquals(2, seatedIn(SKYDUEL_1).size, "seated: ${seatedIn(SKYDUEL_1)}")
        steps.clear()
        runPlayers()
        assertEquals(1, steps.count { it.startsWith("toHolding") }, "steps: $steps")
    }

    @Test
    fun `a release during the hold, with the old match full, ends the hold`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        hosts.holdSwitches { Duration.ofMillis(500) }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertTrue(hosts.seat(seat(BOB, matchId = SKYDUEL_1, id = 23)).ok)
        hosts.release(release(ALICE, matchId = TOWER_1))
        steps.clear()

        runPlayers()
        assertEquals(listOf("skyduel-1 leave alice", "toHolding alice"), steps, "the player waited for the hold without a seat")
    }

    @Test
    fun `a switch ordered again after a seat back is asked about again`() =
        askedAgainAfter { assertTrue(hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23)).ok) }

    @Test
    fun `a switch ordered again after a release is asked about again`() =
        askedAgainAfter { hosts.release(release(ALICE, matchId = TOWER_1)) }

    private fun askedAgainAfter(takeBack: () -> Unit) {
        var asked = 0
        twoMatches { asked++; Duration.ofMillis(500) }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        takeBack()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 24))
        runPlayers()
        assertEquals(2, asked)
        assertEquals(2, holding.size)

        holding.removeFirst().second.run()
        runPlayers()
        assertEquals(emptyList<String>(), steps, "the first hold ended the second")

        endHolds()
        runPlayers()
        assertEquals(SWITCHED, steps)
    }

    @Test
    fun `a hold is rounded up to a tick from any fraction`() {
        var hold = Duration.ofNanos(1)
        twoMatches { hold }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertEquals(listOf(1L), holding.map { it.first })
        endHolds()
        runPlayers()

        hold = Duration.ofMillis(50).plusNanos(1)
        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))
        runPlayers()
        assertEquals(listOf(2L), holding.map { it.first })
    }

    @Test
    fun `the old match ending during the hold switches without onLeave`() {
        twoMatches()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertTrue(hosts.end(end(SKYDUEL_1)).ok)
        runGlobal()
        steps.clear()

        endHolds()
        runPlayers()

        assertEquals(listOf("replayQuit alice", "toHolding alice", "seats [alice]", "replayJoin alice", "tower-1 join alice"), steps)
    }

    @Test
    fun `a player who dies during the hold is switched after the respawn, held once`() {
        twoMatches()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        dead += ALICE

        endHolds()
        runPlayers()
        assertEquals(emptyList<String>(), steps, "a step ran for a dead player")

        respawn(ALICE)
        runPlayers()
        assertTrue(holding.isEmpty())
        assertEquals(SWITCHED, steps)
    }

    @Test
    fun `a dead player is held after the respawn, not before`() {
        twoMatches()
        dead += ALICE
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertTrue(holding.isEmpty())

        respawn(ALICE)
        runPlayers()
        assertEquals(1, holding.size)
    }

    @Test
    fun `a hold that outlives a quit does not touch the player who returned`() {
        twoMatches()
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        hosts.leaving(ALICE)
        assertEquals(listOf("skyduel-1 leave alice"), heard)
        assertTrue(hosts.arrived(ALICE) != null)
        hosts.joined(ALICE)
        assertEquals(TOWER_1, hosts.seatOf(ALICE))

        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))
        runPlayers()
        steps.clear()
        assertEquals(2, holding.size, "the quit left a mark that stops the next switch")
        holding.removeFirst().second.run()
        runPlayers()
        assertEquals(emptyList<String>(), steps, "the hold of the first session began the switch of the second")

        endHolds()
        runPlayers()
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
    }

    @Test
    fun `a player kicked while the hold is asked is not switched, and their next switch is not blocked`() {
        var kick = true
        twoMatches { player ->
            if (kick) hosts.leaving(player)
            Duration.ZERO
        }
        hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22))
        runPlayers()
        assertEquals(listOf("skyduel-1 leave alice"), heard)

        kick = false
        assertTrue(hosts.arrived(ALICE) != null)
        hosts.joined(ALICE)
        hosts.seat(seat(ALICE, matchId = SKYDUEL_1, id = 23))
        runPlayers()
        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
    }

    private fun fullWithCarolBeyond(): Match {
        val match = openMatch(maxPlayers = 2)
        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.seat(seat(BOB, id = 22)).ok)
        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)
        return match
    }

    @Test
    fun `a flagged order seats a player in a full match`() {
        val match = openMatch(maxPlayers = 2)
        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.seat(seat(BOB, id = 22)).ok)
        val before = changes

        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)

        assertEquals(before + 1, changes)
        assertEquals(listOf(ALICE, BOB).map(UUID::toString), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        assertEquals(listOf(ALICE, BOB), match.info().players())
        assertTrue(hosts.admits(CAROL))
    }

    @Test
    fun `a beyond seat leaves the next ordinary order full`() {
        fullWithCarolBeyond()

        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(DAVE, id = 24)).refusal)
        assertFalse(hosts.admits(DAVE))
    }

    @Test
    fun `a beyond seat never fills a freed seat`() {
        fullWithCarolBeyond()
        hosts.release(release(ALICE))

        assertTrue(hosts.seat(seat(DAVE, id = 24)).ok)

        assertEquals(listOf(BOB, DAVE).map(UUID::toString), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `a flagged order takes no seat in a match with room`() {
        openMatch(maxPlayers = 4)
        assertTrue(hosts.seat(seat(ALICE)).ok)

        assertTrue(hosts.seat(seat(CAROL, id = 22, beyond = true)).ok)

        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `the report sorts the beyond seats`() {
        openMatch()
        listOf(CAROL, ALICE, BOB).forEachIndexed { i, player -> assertTrue(hosts.seat(seat(player, id = 30L + i, beyond = true)).ok) }

        assertEquals(listOf(BOB, ALICE, CAROL).map(UUID::toString), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `a flagged order keeps an ordinary seat as it is`() {
        openMatch(maxPlayers = 2)
        assertTrue(hosts.seat(seat(ALICE)).ok)

        assertTrue(hosts.seat(seat(ALICE, id = 22, beyond = true)).ok)

        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `an unflagged order renews a marked seat as marked`() {
        fullWithCarolBeyond()
        now += 20_000

        assertTrue(hosts.seat(seat(CAROL, id = 24)).ok, "a full match refused the player its marked seat holds")

        assertEquals(listOf(ALICE, BOB).map(UUID::toString), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        now += 29_999
        hosts.tick()
        assertTrue(hosts.admits(CAROL), "the order did not renew the marked seat")
    }

    @Test
    fun `a marked seat taken back from a move returns marked into a full match`() {
        val skyduel = openMatch(maxPlayers = 2)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.seat(seat(BOB, id = 22)).ok)
        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)
        assertTrue(hosts.arrived(CAROL) != null)
        hosts.joined(CAROL)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 24)).ok)

        assertTrue(hosts.seat(seat(CAROL, id = 25)).ok, "the move back into the full match was refused")
        runPlayers()

        assertEquals(listOf(ALICE, BOB).map(UUID::toString), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertEquals(emptyList<String>(), beyondIn(TOWER_1))
        assertEquals(listOf(CAROL), skyduel.players())
        assertSame(skyduel, hosts.matchOf(CAROL))
    }

    @Test
    fun `a marked seat ordered back while the switch is in flight keeps its mark and needs no free seat`() {
        openMatch(maxPlayers = 2)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.seat(seat(BOB, id = 22)).ok)
        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)
        assertTrue(hosts.arrived(CAROL) != null)
        hosts.joined(CAROL)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 24)).ok)
        runPlayerTasks()

        assertTrue(hosts.seat(seat(CAROL, id = 25)).ok, "the order back into the full match was refused")
        runPlayers()

        assertEquals(SKYDUEL_1, hosts.seatOf(CAROL))
        assertEquals(listOf(ALICE, BOB).map(UUID::toString), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), beyondIn(TOWER_1))
    }

    @Test
    fun `an ordinary seat ordered back while the switch is in flight needs a free seat and comes back ordinary`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1)
        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22)).ok)
        runPlayerTasks()
        assertTrue(hosts.seat(seat(BOB, id = 23)).ok)

        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(ALICE, id = 24)).refusal)

        hosts.release(release(BOB))
        assertTrue(hosts.seat(seat(ALICE, id = 25)).ok)
        runPlayers()

        assertEquals(SKYDUEL_1, hosts.seatOf(ALICE))
        assertEquals(listOf(ALICE.toString()), seatedIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `a release of a marked seat moving back into the full match the player is in keeps the mark`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1, CAROL)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 22)).ok)
        runPlayerTasks()
        assertTrue(hosts.seat(seat(BOB, id = 23)).ok)
        assertTrue(hosts.seat(seat(CAROL, id = 24, beyond = true)).ok)

        hosts.release(release(CAROL))

        assertEquals(listOf(BOB.toString()), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        runPlayers()
        assertEquals(SKYDUEL_1, hosts.seatOf(CAROL))
        assertEquals(listOf(BOB.toString()), seatedIn(SKYDUEL_1))
    }

    @Test
    fun `a marked seat moving back into the match the player is in, moved on to another match and released there, returns marked`() {
        val skyduel = RecordingHost()
        openMatch(skyduel, maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.start(order(id = 13, matchId = SKYDUEL_2, number = 2)).ok)
        runGlobal()
        skyduel.started.last().open()
        onServerIn(SKYDUEL_1, CAROL)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 22)).ok)
        runPlayerTasks()
        assertTrue(hosts.seat(seat(BOB, id = 23)).ok)
        assertTrue(hosts.seat(seat(CAROL, id = 24, beyond = true)).ok)
        assertTrue(hosts.seat(seat(CAROL, matchId = SKYDUEL_2, id = 25)).ok)

        hosts.release(release(CAROL, matchId = SKYDUEL_2))

        assertEquals(SKYDUEL_1, hosts.heldSeatOf(CAROL), "the player lost every seat")
        assertEquals(listOf(BOB.toString()), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        runPlayers()
        assertEquals(SKYDUEL_1, hosts.seatOf(CAROL))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), beyondIn(SKYDUEL_2) + seatedIn(SKYDUEL_2))
    }

    @Test
    fun `a marked seat taken back by a release returns marked into a full match`() {
        openMatch(maxPlayers = 2)
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.seat(seat(ALICE)).ok)
        assertTrue(hosts.seat(seat(BOB, id = 22)).ok)
        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)
        assertTrue(hosts.arrived(CAROL) != null)
        hosts.joined(CAROL)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 24)).ok)

        hosts.release(release(CAROL, matchId = TOWER_1))

        assertEquals(SKYDUEL_1, hosts.seatOf(CAROL))
        assertEquals(listOf(ALICE, BOB).map(UUID::toString), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `a flagged order back into a match that filled takes the move back beyond the seats`() {
        openMatch(maxPlayers = 1)
        openMatch(game = "tower", matchId = TOWER_1)
        onServerIn(SKYDUEL_1, CAROL)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 22)).ok)
        assertTrue(hosts.seat(seat(BOB, id = 23)).ok)
        doorOpen = false
        assertEquals(SeatOutcome.Refusal.NOT_JOINABLE, hosts.seat(seat(CAROL, id = 24, beyond = true)).refusal)
        doorOpen = true

        assertTrue(hosts.seat(seat(CAROL, id = 25, beyond = true)).ok)
        runPlayers()

        assertEquals(listOf(BOB.toString()), seatedIn(SKYDUEL_1))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        assertEquals(emptyList<String>(), seatedIn(TOWER_1))
        assertEquals(SKYDUEL_1, hosts.seatOf(CAROL))
    }

    @Test
    fun `a flagged order is still refused while starting, behind a closed door, and shutting down`() {
        hosts.host("skyduel", RecordingHost())
        hosts.start(order(maxPlayers = 1))
        runGlobal()
        assertEquals(SeatOutcome.Refusal.NOT_JOINABLE, hosts.seat(seat(CAROL, beyond = true)).refusal)

        openMatch(game = "tower", matchId = TOWER_1, maxPlayers = 1)
        assertTrue(hosts.seat(seat(ALICE, matchId = TOWER_1, id = 22)).ok)
        doorOpen = false
        assertEquals(SeatOutcome.Refusal.NOT_JOINABLE, hosts.seat(seat(CAROL, matchId = TOWER_1, id = 23, beyond = true)).refusal)

        doorOpen = true
        hosts.shutDown()
        assertEquals(SeatOutcome.Refusal.SHUTTING_DOWN, hosts.seat(seat(CAROL, matchId = TOWER_1, id = 24, beyond = true)).refusal)
        assertEquals(emptyList<String>(), beyondIn(TOWER_1))
        assertFalse(hosts.admits(CAROL))
    }

    @Test
    fun `beyond seats count toward the server cap`() {
        openMatch(maxPlayers = 1)
        val players = List(MatchSeats.MAX_SEATS) { UUID(7, it.toLong()) }
        players.forEachIndexed { i, player -> assertTrue(hosts.seat(seat(player, id = i + 100L, beyond = true)).ok, "seat $i") }

        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(ALICE, id = 1, beyond = true)).refusal)
        assertEquals(SeatOutcome.Refusal.FULL, hosts.seat(seat(ALICE, id = 2)).refusal)
        val report = hosts.report().matchesList.single()
        assertEquals(0, report.playersCount)
        assertEquals(MatchSeats.MAX_SEATS, report.beyondSeatsCount)
    }

    private fun fullWithAliceAndBobHere(): Match {
        val match = openMatch(maxPlayers = 2)
        for ((i, player) in listOf(ALICE, BOB).withIndex()) {
            assertTrue(hosts.seat(seat(player, id = 21L + i)).ok)
            assertTrue(hosts.arrived(player) != null)
            hosts.joined(player)
        }
        runPlayers()
        return match
    }

    @Test
    fun `a flagged order below the server's max-players is granted`() {
        serverMax = 4
        fullWithAliceAndBobHere()
        openMatch(game = "tower", matchId = TOWER_1, maxPlayers = 1)

        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 24, beyond = true)).ok, "her own awaited seat counted against her")

        assertTrue(hosts.admits(CAROL))
    }

    @Test
    fun `a flagged order is refused FULL when players here and seats awaited reach the server's max-players`() {
        serverMax = 3
        fullWithAliceAndBobHere()
        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)
        val before = changes

        val outcome = hosts.seat(seat(DAVE, id = 24, beyond = true))

        assertEquals(SeatOutcome.Refusal.FULL, outcome.refusal, "outcome: $outcome")
        assertFalse(hosts.admits(DAVE))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
        assertEquals(before, changes)

        now += MatchSeats.UNSEEN_MILLIS
        assertTrue(hosts.seat(seat(DAVE, id = 25, beyond = true)).ok, "a lapsed seat still counted")
        assertEquals(listOf(DAVE.toString()), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `a flagged order is refused FULL when an away seat keeps the last place for its player`() {
        serverMax = 3
        fullWithAliceAndBobHere()
        hosts.leaving(BOB)
        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok)

        val outcome = hosts.seat(seat(DAVE, id = 24, beyond = true))

        assertEquals(SeatOutcome.Refusal.FULL, outcome.refusal, "outcome: $outcome")
        assertFalse(hosts.admits(DAVE))
        assertTrue(hosts.admits(BOB), "the away seat is still held")

        now += 60_000L
        assertTrue(hosts.seat(seat(DAVE, id = 25, beyond = true)).ok, "a lapsed away seat still counted")
    }

    @Test
    fun `a flagged order is refused FULL when it would take a login slot a match's free seat needs`() {
        serverMax = 4
        val match = openMatch(maxPlayers = 3)
        for ((i, player) in listOf(ALICE, BOB).withIndex()) {
            assertTrue(hosts.seat(seat(player, id = 21L + i)).ok)
            assertTrue(hosts.arrived(player) != null)
            hosts.joined(player)
        }
        runPlayers()
        assertEquals(2, match.players().size)

        assertTrue(hosts.seat(seat(CAROL, id = 23, beyond = true)).ok, "the one slot beyond the match's seats")
        val outcome = hosts.seat(seat(DAVE, id = 24, beyond = true))

        assertEquals(SeatOutcome.Refusal.FULL, outcome.refusal, "outcome: $outcome")
        assertFalse(hosts.admits(DAVE))
        assertTrue(hosts.seat(seat(DAVE, id = 25)).ok, "the free seat is still there for an ordinary player")
    }

    @Test
    fun `a flagged order is refused FULL when a match still starting has a free seat`() {
        serverMax = 3
        fullWithAliceAndBobHere()
        hosts.host("tower", RecordingHost())
        assertTrue(hosts.start(order(matchId = TOWER_1, game = "tower", maxPlayers = 1)).ok)
        runGlobal()
        assertEquals(MatchState.State.STARTING, states()[TOWER_1])

        val outcome = hosts.seat(seat(CAROL, id = 23, beyond = true))

        assertEquals(SeatOutcome.Refusal.FULL, outcome.refusal, "outcome: $outcome")
        assertFalse(hosts.admits(CAROL))
    }

    @Test
    fun `a flagged order for a player here needs no login and passes the server's max-players`() {
        serverMax = 3
        fullWithAliceAndBobHere()
        openMatch(game = "tower", matchId = TOWER_1)
        assertTrue(hosts.seat(seat(CAROL, matchId = TOWER_1, id = 23)).ok)
        assertTrue(hosts.arrived(CAROL) != null)
        hosts.joined(CAROL)
        runPlayers()

        assertTrue(hosts.seat(seat(CAROL, id = 24, beyond = true)).ok)
        runPlayers()

        assertEquals(SKYDUEL_1, hosts.seatOf(CAROL))
        assertEquals(listOf(CAROL.toString()), beyondIn(SKYDUEL_1))
    }

    @Test
    fun `the games come from a comma-separated variable`() {
        assertEquals(setOf("skyduel", "tower"), MatchHosts.gamesFrom("skyduel,tower"))
        assertEquals(emptySet<String>(), MatchHosts.gamesFrom(""))
        assertEquals(emptySet<String>(), MatchHosts.gamesFrom(null))
    }

    private companion object {
        val SWITCHED = listOf(
            "replayQuit alice",
            "seats [alice]",
            "skyduel-1 leave alice",
            "toHolding alice",
            "seats [alice]",
            "replayJoin alice",
            "tower-1 join alice",
        )

        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val SKYDUEL_2 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e02"
        const val SKYDUEL_3 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e03"
        const val TOWER_1 = "7a3b5d1e-9c2f-4e6a-8b10-2d4f6a8c0e01"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
        val BOB: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-000000000b0b")
        val CAROL: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-0000000ca201")
        val DAVE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000da7e")
        val NAMES = mapOf(ALICE to "alice", BOB to "bob", CAROL to "carol", DAVE to "dave")
    }
}
