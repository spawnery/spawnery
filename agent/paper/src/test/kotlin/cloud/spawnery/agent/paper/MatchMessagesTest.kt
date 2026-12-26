package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CollectedHeap
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchOutcome
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.ServerMessage
import cloud.spawnery.agent.pb.StartMatch
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.Collections
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

class MatchMessagesTest {
    private val global = Executors.newSingleThreadExecutor()
    private val sent: MutableList<ServerMessage> = Collections.synchronizedList(mutableListOf())
    private val warnings: MutableList<String> = Collections.synchronizedList(mutableListOf())

    @Volatile
    private var beforeSend: (ServerMessage) -> Unit = {}

    private val hosts: MatchHosts = MatchHosts(
        games = setOf("skyduel"),
        server = "arena-3",
        clockMillis = { 0L },
        heap = { CollectedHeap(Long.MAX_VALUE, 0, 0) },
        onGlobal = global::execute,
        onPlayer = { _, task -> task.run() },
        changed = { messages.report() },
        warn = { message, error -> warnings += "$message: $error" },
    )

    private val messages: MatchMessages = MatchMessages(hosts) {
        beforeSend(it)
        sent += it
    }

    @AfterEach
    fun stop() {
        global.shutdownNow()
    }

    private object QuietHost : MatchHost {
        override fun onStart(match: Match) = Unit
        override fun onEnd(match: Match) = Unit
    }

    private fun start(id: Long, matchId: String, number: Int = 1): StartMatch =
        StartMatch.newBuilder()
            .setId(id)
            .setMatch(
                ReportedMatch.newBuilder()
                    .setId(matchId)
                    .setGame("skyduel")
                    .setNumber(number)
                    .setState(MatchState.State.STARTING)
                    .setMaxPlayers(8),
            )
            .build()

    private fun end(id: Long, matchId: String): EndMatch =
        EndMatch.newBuilder().setId(id).setMatchId(matchId).build()

    private fun ids(message: ServerMessage): List<String> = message.matchReport.matchesList.map { it.id }

    private fun snapshot(): List<ServerMessage> = synchronized(sent) { sent.toList() }

    @Test
    fun `an accepted start is answered before a report that holds the match`() {
        hosts.host("skyduel", QuietHost)

        messages.start(start(11, SKYDUEL_1))

        val all = snapshot()
        val answered = all.indexOfFirst { it.hasMatchOutcome() }
        assertTrue(answered >= 0, "no outcome in $all")
        assertTrue(all[answered].matchOutcome.ok)
        assertEquals(11L, all[answered].matchOutcome.id)
        val after = all.drop(answered + 1)
        assertTrue(after.isNotEmpty(), "nothing followed the outcome")
        assertTrue(after.all { it.hasMatchReport() && SKYDUEL_1 in ids(it) }, "after the outcome: $after")
    }

    @Test
    fun `a seat's outcome precedes a report that lists the player`() {
        hosts.host(
            "skyduel",
            object : MatchHost {
                override fun onStart(match: Match) = match.open()
                override fun onEnd(match: Match) = Unit
            },
        )
        messages.start(start(11, SKYDUEL_1))
        global.submit {}.get(5, TimeUnit.SECONDS)
        sent.clear()

        messages.seat(SeatPlayer.newBuilder().setId(21).setMatchId(SKYDUEL_1).setPlayerUuid(ALICE).build())

        val all = snapshot()
        val answered = all.indexOfFirst { it.hasSeatOutcome() }
        assertTrue(answered >= 0, "no outcome in $all")
        assertTrue(all[answered].seatOutcome.ok, "outcome: ${all[answered].seatOutcome}")
        assertEquals(21L, all[answered].seatOutcome.id)
        val after = all.drop(answered + 1)
        assertTrue(after.isNotEmpty(), "nothing followed the outcome")
        assertTrue(
            after.all { message -> message.hasMatchReport() && message.matchReport.matchesList.single().playersList == listOf(ALICE) },
            "after the outcome: $after",
        )
    }

    @Test
    fun `an end with id 0 is reported and not answered`() {
        hosts.host("skyduel", QuietHost)
        messages.start(start(11, SKYDUEL_1))
        sent.clear()

        messages.end(end(0, SKYDUEL_1))

        val all = snapshot()
        assertTrue(all.none { it.hasMatchOutcome() }, "answered: $all")
        assertTrue(all.isNotEmpty() && all.last().hasMatchReport() && ids(all.last()).isEmpty(), "sent: $all")

        sent.clear()
        messages.end(end(12, SKYDUEL_1))
        val outcome = snapshot().single { it.hasMatchOutcome() }.matchOutcome
        assertEquals(12L, outcome.id)
        assertEquals(MatchOutcome.Refusal.UNKNOWN_MATCH, outcome.refusal)
    }

    @Test
    fun `a server whose group lists no game sends no report`() {
        val bare = MatchHosts(emptySet(), "arena-3", { 0L }, { CollectedHeap(Long.MAX_VALUE, 0, 0) }, global::execute, { _, task -> task.run() }, {}, { _, _ -> })
        val quiet = MatchMessages(bare) { sent += it }

        quiet.report()
        quiet.end(end(0, SKYDUEL_1))
        quiet.start(start(11, SKYDUEL_1))

        val all = snapshot()
        assertTrue(all.none { it.hasMatchReport() }, "sent: $all")
        assertEquals(MatchOutcome.Refusal.NO_HOST, all.single().matchOutcome.refusal)
    }

    @Test
    fun `a report built before a start cannot arrive after its outcome`() {
        hosts.host("skyduel", QuietHost)
        val holding = CountDownLatch(1)
        val release = CountDownLatch(1)
        val hold = AtomicBoolean(true)
        beforeSend = {
            if (it.hasMatchReport() && hold.compareAndSet(true, false)) {
                holding.countDown()
                release.await()
            }
        }

        val stale = Thread { messages.report() }.apply { start() }
        assertTrue(holding.await(5, TimeUnit.SECONDS), "the first report never reached send")
        val starter = Thread { messages.start(start(11, SKYDUEL_1)) }.apply { start() }
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        while (starter.state != Thread.State.BLOCKED && starter.state != Thread.State.TERMINATED) {
            assertTrue(System.nanoTime() < deadline, "the start neither finished nor waited: ${starter.state}")
            Thread.onSpinWait()
        }
        release.countDown()
        stale.join(5_000)
        starter.join(5_000)

        val all = snapshot()
        val answered = all.indexOfFirst { it.hasMatchOutcome() }
        assertTrue(answered >= 0, "no outcome in $all")
        val lacking = all.drop(answered + 1).filter { it.hasMatchReport() && SKYDUEL_1 !in ids(it) }
        assertTrue(lacking.isEmpty(), "a report without the match came after its outcome: $all")
    }

    @Test
    fun `starts, ends and reports from several threads leave every match ended once`() {
        val started = ConcurrentHashMap<String, AtomicInteger>()
        val ended = ConcurrentHashMap<String, AtomicInteger>()
        hosts.host(
            "skyduel",
            object : MatchHost {
                override fun onStart(match: Match) {
                    started.computeIfAbsent(match.info().id()) { AtomicInteger() }.incrementAndGet()
                    runCatching { match.open() }
                }

                override fun onEnd(match: Match) {
                    ended.computeIfAbsent(match.info().id()) { AtomicInteger() }.incrementAndGet()
                }
            },
        )
        val orderIds = AtomicLong(100)
        val working = AtomicBoolean(true)
        val reporters = List(2) {
            Thread {
                var left = 5_000
                while (working.get() && left-- > 0) messages.report()
            }.apply { start() }
        }
        val workers = List(4) { worker ->
            Thread {
                repeat(50) { i ->
                    val matchId = UUID.randomUUID().toString()
                    messages.start(start(orderIds.incrementAndGet(), matchId, number = worker * 100 + i + 1))
                    val endId = if (i % 2 == 0) 0L else orderIds.incrementAndGet()
                    messages.end(end(endId, matchId))
                }
            }.apply { start() }
        }
        workers.forEach { it.join(30_000) }
        working.set(false)
        reporters.forEach { it.join(5_000) }
        global.submit {}.get(5, TimeUnit.SECONDS)

        assertTrue(warnings.isEmpty(), "warnings: $warnings")
        assertEquals(started.keys, ended.keys, "onStart and onEnd went to different matches")
        assertTrue(started.values.all { it.get() == 1 }, "onStart counts: ${started.values}")
        assertTrue(ended.values.all { it.get() == 1 }, "onEnd counts: ${ended.values}")

        val reports = snapshot().filter { it.hasMatchReport() }
        assertTrue(ids(reports.last()).isEmpty(), "the last report still holds ${ids(reports.last())}")
        val seenIn = mutableMapOf<String, MutableList<Int>>()
        reports.forEachIndexed { index, report -> ids(report).forEach { seenIn.getOrPut(it) { mutableListOf() } += index } }
        val returned = seenIn.filterValues { it.last() - it.first() + 1 != it.size }.keys
        assertTrue(returned.isEmpty(), "matches that left a report and came back: $returned")
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val ALICE = "5c1f9a7e-0000-4000-8000-00000000a11c"
    }
}
