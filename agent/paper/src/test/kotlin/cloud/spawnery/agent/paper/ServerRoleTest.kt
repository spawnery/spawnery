package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CloudEvents
import cloud.spawnery.agent.Directive
import cloud.spawnery.agent.Feed
import cloud.spawnery.agent.FeedAudience
import cloud.spawnery.agent.FeedLevels
import cloud.spawnery.agent.NetworkMirror
import cloud.spawnery.agent.dormantConnector
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.NetworkState
import cloud.spawnery.agent.pb.StartMatch
import cloud.spawnery.agent.pb.OperatorToServer
import cloud.spawnery.agent.pb.ServerState as PbServerState
import cloud.spawnery.agent.pb.ReleaseSeat
import cloud.spawnery.agent.pb.ReportInterval
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.ServerMessage
import cloud.spawnery.agent.pb.SessionDeadline
import cloud.spawnery.agent.pb.WatchWorld
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test

/** The mapping between [ServerState] and the wire; `SessionLoopTest` covers the loop. */
class ServerRoleTest {
    private fun aFeed(): Feed = Feed(
        object : FeedAudience {
            override fun holders(permission: String): List<java.util.UUID> = emptyList()
            override fun send(player: java.util.UUID, message: String) = Unit
        },
        FeedLevels(null),
        System::currentTimeMillis,
    )

    @Test
    fun `hello carries the version and the current readiness`() {
        val state = ServerState()
        val role = ServerRole(state, NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())

        val beforeReady = role.hello("26.2-0.2.0")
        assertEquals(ServerMessage.MessageCase.HELLO, beforeReady.messageCase)
        assertEquals("26.2-0.2.0", beforeReady.hello.version)
        assertFalse(beforeReady.hello.ready, "a server that has not loaded greeted as ready")

        state.markReady()
        assertTrue(
            role.hello("26.2-0.2.0").hello.ready,
            "readiness rides on every Hello, so the operator's Supersede has something " +
                "to carry across a handover",
        )
    }

    @Test
    fun `hello carries the server's own version`() {
        val version = "1.21.11-2568-ver/1.21.11@a1b2c3d (MC: 1.21.11)"
        val role = ServerRole(
            ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(),
            serverVersion = version,
        )

        assertEquals(version, role.hello("0.2.0").hello.serverVersion)
    }

    @Test
    fun `a server that can show its worlds says so and takes the watch`() {
        val watches = ArrayList<WatchWorld>()
        var can = false
        val role = ServerRole(
            ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(),
            worldView = { can },
            watchWorld = { watches += it },
        )
        assertFalse(role.hello("0.2.0").hello.worldView)
        can = true
        assertTrue(role.hello("0.2.0").hello.worldView)

        val watch = WatchWorld.newBuilder().setWatch(7).build()
        assertEquals(Directive.None, role.onMessage(OperatorToServer.newBuilder().setWatchWorld(watch).build()))
        assertEquals(listOf(watch), watches)
    }

    @Test
    fun `the report carries the sampled players and slots`() {
        val state = ServerState()
        val role = ServerRole(state, NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())
        state.sample(players = 3, slots = 100)

        val report = role.playerCount()
        assertEquals(ServerMessage.MessageCase.PLAYER_COUNT, report.messageCase)
        assertEquals(3, report.playerCount.players)
        assertEquals(100, report.playerCount.slots)

        state.sample(players = 7, slots = 100)
        assertEquals(7, role.playerCount().playerCount.players)
    }

    @Test
    fun `the report carries the sampled tick rate`() {
        val state = ServerState()
        val role = ServerRole(state, NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())
        assertEquals(0.0, role.playerCount().playerCount.tps, "a server that has not sampled reports none")

        state.sampleTicks(tps = 19.7, mspt = 23.5)
        val report = role.playerCount().playerCount
        assertEquals(19.7, report.tps)
        assertEquals(23.5, report.mspt)
    }

    @Test
    fun `the report carries the JVM heap`() {
        val role = ServerRole(ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())
        val report = role.playerCount().playerCount
        assertTrue(report.heapUsedBytes > 0, "heap in use = ${report.heapUsedBytes}")
        assertTrue(report.heapUsedBytes <= report.heapMaxBytes, "heap ${report.heapUsedBytes} of ${report.heapMaxBytes}")
    }

    @Test
    fun `a report interval message yields a Report directive`() {
        val role = ServerRole(ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())

        assertEquals(
            Directive.Report(5),
            role.onMessage(
                OperatorToServer.newBuilder()
                    .setReportInterval(ReportInterval.newBuilder().setSeconds(5))
                    .build(),
            ),
        )
    }

    @Test
    fun `a session deadline message yields a Deadline directive`() {
        val role = ServerRole(ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())

        assertEquals(
            Directive.Deadline(renewAfterSeconds = 240, hardDeadlineSeconds = 600),
            role.onMessage(
                OperatorToServer.newBuilder()
                    .setSessionDeadline(
                        SessionDeadline.newBuilder()
                            .setRenewAfterSeconds(240)
                            .setHardDeadlineSeconds(600),
                    )
                    .build(),
            ),
        )
    }
    @Test
    fun `a network state reaches the mirror`() {
        val mirror = NetworkMirror()
        val role = ServerRole(ServerState(), mirror, dormantConnector(), aFeed(), CloudEvents())

        val directive = role.onMessage(
            OperatorToServer.newBuilder()
                .setNetworkState(
                    NetworkState.newBuilder().addServers(
                        PbServerState.newBuilder().setName("lobby-a").setGroup("lobby")
                            .setPhase("Ready").setSlots(100),
                    ),
                )
                .build(),
        )

        assertEquals(Directive.None, directive)
        assertEquals(listOf("lobby-a"), mirror.servers().map { it.name() })
    }

    @Test
    fun `the report carries the plugin's playable figure, and zero once it is taken back`() {
        val state = ServerState()
        val role = ServerRole(state, NetworkMirror(), dormantConnector(), aFeed(), CloudEvents())
        state.sample(players = 14, slots = 100)

        assertEquals(0, role.playerCount().playerCount.playableSlots)
        state.setPlayable(12)
        assertEquals(12, role.playerCount().playerCount.playableSlots)
        state.setPlayable(0)
        assertEquals(0, role.playerCount().playerCount.playableSlots)
    }

    @Test
    fun `an execute command goes to the executor and changes nothing else`() {
        val handed = mutableListOf<Long>()
        val role = ServerRole(ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(), execute = { handed += it.id })

        val directive = role.onMessage(
            OperatorToServer.newBuilder()
                .setExecuteCommand(cloud.spawnery.agent.pb.ExecuteCommand.newBuilder().setId(9).setCommand("list"))
                .build(),
        )

        assertEquals(Directive.None, directive)
        assertEquals(listOf(9L), handed)
    }

    @Test
    fun `a StartMatch order reaches the start callback`() {
        val started = mutableListOf<Long>()
        val ended = mutableListOf<Long>()
        val role = ServerRole(
            ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(),
            startMatch = { started += it.id },
            endMatch = { ended += it.id },
        )

        assertEquals(
            Directive.None,
            role.onMessage(OperatorToServer.newBuilder().setStartMatch(StartMatch.newBuilder().setId(4)).build()),
        )
        assertEquals(
            Directive.None,
            role.onMessage(OperatorToServer.newBuilder().setEndMatch(EndMatch.newBuilder().setId(5)).build()),
        )
        assertEquals(listOf(4L), started)
        assertEquals(listOf(5L), ended)
    }

    @Test
    fun `a SeatPlayer order reaches the seat callback`() {
        val seated = mutableListOf<SeatPlayer>()
        val role = ServerRole(
            ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(),
            seatPlayer = { seated += it },
        )
        val order = SeatPlayer.newBuilder()
            .setId(6)
            .setMatchId("0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01")
            .setPlayerUuid("5c1f9a7e-0000-4000-8000-00000000a11c")
            .build()

        assertEquals(Directive.None, role.onMessage(OperatorToServer.newBuilder().setSeatPlayer(order).build()))
        assertEquals(listOf(order), seated)
    }

    @Test
    fun `a ReleaseSeat order reaches the release callback`() {
        val released = mutableListOf<ReleaseSeat>()
        val role = ServerRole(
            ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(),
            releaseSeat = { released += it },
        )
        val order = ReleaseSeat.newBuilder()
            .setMatchId("0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01")
            .setPlayerUuid("5c1f9a7e-0000-4000-8000-00000000a11c")
            .build()

        assertEquals(Directive.None, role.onMessage(OperatorToServer.newBuilder().setReleaseSeat(order).build()))
        assertEquals(listOf(order), released)
    }

    @Test
    fun `the reporting timer sends the match report`() {
        var reported = 0
        val role = ServerRole(
            ServerState(), NetworkMirror(), dormantConnector(), aFeed(), CloudEvents(),
            reportMatches = { reported++ },
        )

        role.afterReport()

        assertEquals(1, reported)
        assertEquals(emptyList<ServerMessage>(), role.extraReports())
    }
}
