package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CollectedHeap
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.StartMatch
import net.kyori.adventure.text.Component
import org.bukkit.scoreboard.Team
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.UUID

class MatchChatTest {
    private val seats = mutableMapOf<UUID, String>()
    private val told = mutableListOf<Pair<UUID, Component>>()
    private val logged = mutableListOf<Component>()

    private fun chat(
        seatOf: (UUID) -> String? = seats::get,
        presentIn: (String) -> List<UUID> = { match -> seats.filterValues { it == match }.keys.toList() },
    ) = MatchChat(
        seatOf,
        presentIn,
        nameOf = NAMES::get,
        tell = { player, message -> told += player to message },
        console = { logged += it },
    )

    // Alice dies in skyduel-1 next to Bob (her team) and Carol and Erin (no team); Dave (her team) plays tower-1.
    private fun deathIn(team: DeathTeam?, message: Component = DIED): Set<UUID> {
        seats[ALICE] = SKYDUEL_1
        seats[BOB] = SKYDUEL_1
        seats[CAROL] = SKYDUEL_1
        seats[ERIN] = SKYDUEL_1
        seats[DAVE] = TOWER_1
        chat().died(ALICE, message, team)
        return told.map { it.first }.toSet()
    }

    private fun team(visibility: Team.OptionStatus) = DeathTeam(visibility, setOf("alice", "bob", "dave"))

    @Test
    fun `players of one match hear each other`() {
        assertTrue(hears(SKYDUEL_1, ALICE, SKYDUEL_1, BOB))
        assertTrue(hears(SKYDUEL_1, BOB, SKYDUEL_1, ALICE))

        seats[ALICE] = SKYDUEL_1
        seats[BOB] = SKYDUEL_1
        assertTrue(chat().hearing(ALICE)(BOB))

        chat().announce(ALICE, DIED)
        assertEquals(setOf(ALICE to DIED, BOB to DIED), told.toSet())
        assertEquals(2, told.size)
        assertEquals(listOf(DIED), logged, "the console takes it once")
    }

    @Test
    fun `a player of another match does not`() {
        assertFalse(hears(SKYDUEL_1, ALICE, TOWER_1, BOB))
        assertFalse(hears(SKYDUEL_1, ALICE, null, BOB), "a viewer without a seat")

        seats[ALICE] = SKYDUEL_1
        seats[BOB] = SKYDUEL_1
        seats[CAROL] = TOWER_1
        val hearsAlice = chat().hearing(ALICE)
        assertTrue(hearsAlice(ALICE))
        assertTrue(hearsAlice(BOB))
        assertFalse(hearsAlice(CAROL))

        chat().announce(ALICE, DIED)
        assertEquals(setOf(ALICE, BOB), told.map { it.first }.toSet())
    }

    @Test
    fun `an unseated sender reaches only themselves`() {
        assertTrue(hears(null, ALICE, null, ALICE))
        assertFalse(hears(null, ALICE, null, BOB))
        assertFalse(hears(null, ALICE, SKYDUEL_1, BOB))

        seats[BOB] = SKYDUEL_1
        val hearsAlice = chat().hearing(ALICE)
        assertTrue(hearsAlice(ALICE))
        assertFalse(hearsAlice(BOB))
        assertFalse(hearsAlice(CAROL))

        chat().announce(ALICE, DIED)
        assertEquals(listOf(ALICE to DIED), told)
        assertEquals(listOf(DIED), logged)
    }

    @Test
    fun `a sender in a match that has ended and is not yet torn down still reaches its players`() {
        val hosts = MatchHosts(setOf("skyduel"), "arena-3", { 0L }, { CollectedHeap(4L shl 30, 0, 0) }, { it.run() }, { _, task -> task.run() }, {}, { _, _ -> })
        val chat = chat(seatOf = hosts::seatOf, presentIn = hosts::presentIn)
        val inOnEnd = mutableListOf<Any>()
        var started: Match? = null
        hosts.host(
            "skyduel",
            object : MatchHost {
                override fun onStart(match: Match) {
                    started = match
                }

                override fun onEnd(match: Match) {
                    inOnEnd.add(chat.hearing(ALICE)(BOB))
                    chat.announce(ALICE, DIED)
                    inOnEnd.add(told.map { it.first }.toSet())
                }
            },
        )
        assertTrue(hosts.start(start()).ok)
        val match = started!!
        match.open()
        for (player in listOf(ALICE, BOB)) {
            assertTrue(hosts.seat(seat(player)).ok)
            hosts.arrived(player)
            hosts.joined(player)
        }

        match.end()

        assertEquals(listOf<Any>(true, setOf(ALICE, BOB)), inOnEnd)
        assertFalse(chat.hearing(ALICE)(BOB), "the seats go after onEnd")
    }

    @Test
    fun `a death without a team rule reaches the whole match and the console`() {
        assertEquals(setOf(ALICE, BOB, CAROL, ERIN), deathIn(null))
        assertEquals(listOf(DIED), logged)

        told.clear()
        logged.clear()
        assertEquals(setOf(ALICE, BOB, CAROL, ERIN), deathIn(team(Team.OptionStatus.ALWAYS)))
        assertEquals(listOf(DIED), logged)
    }

    @Test
    fun `an empty death message reaches nobody`() {
        assertEquals(emptySet<UUID>(), deathIn(null, Component.empty()))
        assertEquals(emptyList<Component>(), logged)
    }

    @Test
    fun `a team whose death messages never show tells nobody`() {
        assertEquals(emptySet<UUID>(), deathIn(team(Team.OptionStatus.NEVER)))
        assertEquals(emptyList<Component>(), logged)
    }

    @Test
    fun `a team that hides death messages from other teams tells its other members in the match`() {
        assertEquals(setOf(BOB), deathIn(team(Team.OptionStatus.FOR_OTHER_TEAMS)))
        assertEquals(emptyList<Component>(), logged)
    }

    @Test
    fun `a team that hides death messages from its own team tells the rest of the match`() {
        assertEquals(setOf(CAROL, ERIN), deathIn(team(Team.OptionStatus.FOR_OWN_TEAM)))
        assertEquals(emptyList<Component>(), logged)
    }

    @Test
    fun `a seated player's emote reaches their match and not another`() {
        seats[ALICE] = SKYDUEL_1
        seats[BOB] = SKYDUEL_1
        seats[CAROL] = TOWER_1
        seats[DAVE] = TOWER_1

        assertEquals(setOf(ALICE, BOB), chat().emoteReaders(ALICE))
        assertEquals(setOf(CAROL, DAVE), chat().emoteReaders(DAVE))
    }

    @Test
    fun `an emote from the holding world without a seat reaches only its sender`() {
        seats[BOB] = SKYDUEL_1
        seats[CAROL] = TOWER_1

        assertEquals(setOf(ALICE), chat().emoteReaders(ALICE))
    }

    @Test
    fun `a team message reaches the team's members in the sender's match only`() {
        seats[ALICE] = SKYDUEL_1
        seats[BOB] = SKYDUEL_1
        seats[CAROL] = SKYDUEL_1
        seats[DAVE] = TOWER_1
        val team = setOf("alice", "bob", "dave")

        assertEquals(setOf(ALICE, BOB), chat().teamReaders(ALICE, team))
        assertEquals(setOf(DAVE), chat().teamReaders(DAVE, team))
    }

    @Test
    fun `a team message from the holding world without a seat reaches only its sender`() {
        seats[BOB] = SKYDUEL_1

        assertEquals(setOf(ALICE), chat().teamReaders(ALICE, setOf("alice", "bob")))
    }

    @Test
    fun `a sender without a team is left to the server`() {
        seats[ALICE] = SKYDUEL_1
        seats[BOB] = SKYDUEL_1

        assertNull(chat().teamReaders(ALICE, null))
    }

    @Test
    fun `me and team messages are read in every form the server accepts`() {
        assertEquals(SpokenCommand.Typed(SpokenCommand.EMOTE, "me", "waves"), SpokenCommand.of("/me waves"))
        assertEquals(SpokenCommand.Typed(SpokenCommand.EMOTE, "minecraft:me", "waves"), SpokenCommand.of("/minecraft:me waves"))
        assertEquals(SpokenCommand.Typed(SpokenCommand.EMOTE, "me", " waves twice"), SpokenCommand.of("/me  waves twice"))
        for (label in listOf("teammsg", "tm", "minecraft:teammsg", "minecraft:tm")) {
            assertEquals(SpokenCommand.Typed(SpokenCommand.TEAM_MESSAGE, label, "go left"), SpokenCommand.of("/$label go left"))
        }
        assertEquals("minecraft.command.me", SpokenCommand.EMOTE.permission)
        assertEquals("minecraft.command.teammsg", SpokenCommand.TEAM_MESSAGE.permission)
    }

    @Test
    fun `say, other commands and a command the server finds incomplete are left alone`() {
        for (typed in listOf("/say hello", "/msg bob hi", "/me", "/me ", "/ME waves", "/tm", "/minecraft:minecraft:me waves", "/mer waves", "me waves")) {
            assertNull(SpokenCommand.of(typed), typed)
        }
    }

    private fun start(): StartMatch =
        StartMatch.newBuilder()
            .setId(11)
            .setMatch(
                ReportedMatch.newBuilder()
                    .setId(SKYDUEL_1)
                    .setGame("skyduel")
                    .setNumber(1)
                    .setState(MatchState.State.STARTING)
                    .setMaxPlayers(8),
            )
            .setRejoinSeconds(60)
            .build()

    private fun seat(player: UUID): SeatPlayer =
        SeatPlayer.newBuilder().setId(21).setMatchId(SKYDUEL_1).setPlayerUuid(player.toString()).build()

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val TOWER_1 = "7a3b5d1e-9c2f-4e6a-8b10-2d4f6a8c0e01"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
        val BOB: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-000000000b0b")
        val CAROL: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-0000000ca201")
        val DAVE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000da7e")
        val ERIN: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000e121")
        val NAMES = mapOf(ALICE to "alice", BOB to "bob", CAROL to "carol", DAVE to "dave", ERIN to "erin")
        val DIED: Component = Component.text("alice fell from a high place")
    }
}
