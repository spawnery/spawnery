package cloud.spawnery.agent.paper

import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchOutcome
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.StartMatch
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.assertThrows

class MatchHostsTest {
    private val global = ArrayDeque<Runnable>()
    private var globalRefuses = false
    private var now = 1_000_000L
    private var freeHeap = 4L shl 30
    private var changes = 0
    private val warnings = mutableListOf<Pair<String, Throwable>>()

    private val hosts = MatchHosts(
        games = setOf("skyduel", "tower"),
        server = "arena-3",
        clockMillis = { now },
        freeHeapBytes = { freeHeap },
        onGlobal = {
            if (globalRefuses) throw IllegalStateException("plugin is disabled")
            global.addLast(it)
        },
        changed = { changes++ },
        warn = { message, error -> warnings += message to error },
    )

    private fun runGlobal() {
        while (global.isNotEmpty()) global.removeFirst().run()
    }

    private class RecordingHost(
        private val whenStarted: (Match) -> Unit = {},
        private val whenEnded: (Match) -> Unit = {},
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
    }

    private fun order(
        id: Long = 11,
        matchId: String = SKYDUEL_1,
        game: String = "skyduel",
        number: Int = 1,
        maxSeconds: Int = 0,
        minFreeHeap: Long = 0,
    ): StartMatch =
        StartMatch.newBuilder()
            .setId(id)
            .setMatch(
                ReportedMatch.newBuilder()
                    .setId(matchId)
                    .setGame(game)
                    .setNumber(number)
                    .setState(MatchState.State.STARTING)
                    .setMaxPlayers(8)
                    .putAttributes("map", "canyon"),
            )
            .setMaxSeconds(maxSeconds)
            .setMinFreeHeapBytes(minFreeHeap)
            .build()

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

        val bare = MatchHosts(emptySet(), "arena-3", { now }, { freeHeap }, { it.run() }, {}, { _, _ -> })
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
        val inline = MatchHosts(setOf("skyduel"), "arena-3", { now }, { freeHeap }, { it.run() }, {}, { _, _ -> })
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
    fun `the games come from a comma-separated variable`() {
        assertEquals(setOf("skyduel", "tower"), MatchHosts.gamesFrom("skyduel,tower"))
        assertEquals(emptySet<String>(), MatchHosts.gamesFrom(""))
        assertEquals(emptySet<String>(), MatchHosts.gamesFrom(null))
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val SKYDUEL_2 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e02"
    }
}
