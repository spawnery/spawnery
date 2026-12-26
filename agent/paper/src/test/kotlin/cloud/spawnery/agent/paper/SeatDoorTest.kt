package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CollectedHeap
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReleaseSeat
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.StartMatch
import net.kyori.adventure.text.TranslatableComponent
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.UUID

class SeatDoorTest {
    private var now = 1_000_000L
    private val hosts = MatchHosts(
        setOf("skyduel"), "arena-3", { now }, { CollectedHeap(Long.MAX_VALUE, 0, 0) }, { it.run() }, { _, task -> task.run() }, {}, { _, _ -> },
    )

    init {
        hosts.host(
            "skyduel",
            object : MatchHost {
                override fun onStart(match: Match) = match.open()
                override fun onEnd(match: Match) = Unit
            },
        )
        val match = ReportedMatch.newBuilder()
            .setId(SKYDUEL_1)
            .setGame("skyduel")
            .setNumber(1)
            .setState(MatchState.State.STARTING)
            .setMaxPlayers(8)
        assertTrue(hosts.start(StartMatch.newBuilder().setId(1).setMatch(match).setRejoinSeconds(60).build()).ok)
    }

    private fun seat(player: UUID) =
        assertTrue(hosts.seat(SeatPlayer.newBuilder().setId(2).setMatchId(SKYDUEL_1).setPlayerUuid(player.toString()).build()).ok)

    @Test
    fun `a login with a seat is admitted`() {
        seat(ALICE)
        assertNull(SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false))
    }

    @Test
    fun `a login without a seat is refused`() {
        seat(BOB)
        assertEquals(SeatDoor.refusal(), SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false))

        seat(ALICE)
        now += MatchSeats.PENDING_MILLIS
        assertEquals(SeatDoor.refusal(), SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false), "a seat past its time let a login in")
    }

    @Test
    fun `a login let in keeps its seat through a slow configuration phase`() {
        seat(ALICE)
        seat(BOB)
        now += 20_000
        assertNull(SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false))
        assertNull(SeatDoor.turnsAway(hosts, BOB, alreadyRefused = true))

        now += 60_000
        hosts.tick()

        assertTrue(hosts.arrived(ALICE) != null, "the seat lapsed between the login and the join")
        assertNull(hosts.arrived(BOB), "a login another plugin refused kept the seat")
    }

    @Test
    fun `a login whose seat was given back is refused`() {
        seat(ALICE)
        hosts.release(ReleaseSeat.newBuilder().setMatchId(SKYDUEL_1).setPlayerUuid(ALICE.toString()).build())

        assertEquals(SeatDoor.refusal(), SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false))
    }

    @Test
    fun `a reconnect while the old session is still here is admitted`() {
        seat(ALICE)
        hosts.arrived(ALICE)
        hosts.joined(ALICE)

        assertNull(SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false))

        hosts.leaving(ALICE)
        assertNull(SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = false), "a seat inside its rejoin time was refused")
    }

    @Test
    fun `a login another plugin refused stays refused`() {
        assertNull(SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = true), "the door replaced another plugin's refusal")
        seat(ALICE)
        assertNull(SeatDoor.turnsAway(hosts, ALICE, alreadyRefused = true))
    }

    @Test
    fun `the refusal is translatable under spawnery_join_seat`() {
        val refusal = SeatDoor.refusal() as TranslatableComponent
        assertEquals("spawnery.join.seat", refusal.key())
        assertEquals(SeatDoor.KEY, refusal.key())
        assertEquals("This server is joined through a match.", refusal.fallback())
        assertTrue(refusal.arguments().isEmpty())
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
        val BOB: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-000000000b0b")
    }
}
