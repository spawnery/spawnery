package cloud.spawnery.agent.velocity

import cloud.spawnery.agent.Directive
import cloud.spawnery.agent.NetworkMirror
import cloud.spawnery.agent.CloudEvents
import cloud.spawnery.agent.Feed
import cloud.spawnery.agent.FeedAudience
import cloud.spawnery.agent.FeedLevels
import cloud.spawnery.agent.dormantConnector
import cloud.spawnery.agent.joinArrivedLine
import cloud.spawnery.agent.joinFailedLine
import cloud.spawnery.agent.pb.DrainPlayers
import cloud.spawnery.agent.pb.MoveConfirmation
import cloud.spawnery.agent.pb.MovePlayer
import cloud.spawnery.agent.PermissionValue
import cloud.spawnery.agent.pb.FullSync
import cloud.spawnery.agent.pb.GroupState
import cloud.spawnery.agent.pb.ServerJoinRule
import cloud.spawnery.agent.pb.NetworkState
import cloud.spawnery.agent.pb.OperatorToProxy
import cloud.spawnery.agent.pb.ServerState as PbServerState
import cloud.spawnery.agent.pb.ProxyMessage
import cloud.spawnery.agent.pb.RegisterServer
import cloud.spawnery.agent.pb.ReportInterval
import cloud.spawnery.agent.pb.SessionDeadline
import cloud.spawnery.agent.pb.SetReady
import cloud.spawnery.agent.pb.UnregisterServer
import cloud.spawnery.agent.pb.VoiceConfig
import cloud.spawnery.agent.velocity.voice.VoiceControl
import cloud.spawnery.agent.velocity.voice.VoiceCounters
import com.velocitypowered.api.event.Continuation
import com.velocitypowered.api.event.player.KickedFromServerEvent
import net.kyori.adventure.text.Component
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.concurrent.CyclicBarrier
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import cloud.spawnery.agent.pb.RegisteredServer as PbServer
import java.util.UUID

private fun inertFeed(): Feed = Feed(
    object : FeedAudience {
        override fun holders(permission: String): List<UUID> = emptyList()
        override fun send(player: UUID, message: String) = Unit
    },
    FeedLevels(null),
    System::currentTimeMillis,
)

/**
 * The mapping between the operator's messages and what a proxy agent does with
 * them, over the real [ServerDirectory], [Router] and [Drain] so assertions
 * hold against their observable effects.
 */
class ProxyRoleTest {
    private val registry = FakeRegistry()
    private val logs = mutableListOf<Pair<String, Throwable?>>()
    private val directory = ServerDirectory(registry) { message, error -> logs += message to error }
    private val roster = listOf(FakePlayer("alice"), FakePlayer("bob"))
    private val players = FakePlayers(roster)
    private val mirror = NetworkMirror()
    private val drain = Drain(
        players,
        Router.over(directory, mirror),
        { message, error -> logs += message to error },
    )
    private val state = ProxyState(slots = 500)

    private var syncs = 0

    private val role = ProxyRole(
        state = state,
        directory = directory,
        drain = drain,
        players = players,
        readTimeoutMillis = 30_000,
        onFirstSync = { syncs++ },
        onSetReady = { },
        log = { message, error -> logs += message to error },
        mirror = mirror,
        connector = dormantConnector(),
        feed = inertFeed(),
        events = CloudEvents(),
        serverVersion = "3.5.0-SNAPSHOT (git-abc-b600)",
    )

    private val nobodyHolds = listOf(PermissionLookup { _, _, _ -> PermissionValue.UNDEFINED })
    private val newcomer = UUID.fromString("00000000-0000-0000-0000-0000000000aa")

    @Test
    fun `a proxy with no network picture refuses a rule-bearing group to a player without its node`() {
        val vip = PbServer.newBuilder().setName("vip-1").setAddress("10.0.0.1:25565").setGroup("vip")
            .setJoinRule(ServerJoinRule.newBuilder().setNode("network.vip"))
            .build()
        val lobby = PbServer.newBuilder().setName("lobby-1").setAddress("10.0.0.2:25565").setGroup("lobby")
            .setJoinRule(ServerJoinRule.getDefaultInstance())
            .build()
        role.onMessage(fullSync(vip, lobby))
        val access = JoinPermissions(proxyJoinRules(directory, mirror), { "tutorial" }, { _, _ -> }, nobodyHolds)

        assertFalse(access.mayJoin(newcomer, "vip-1", "vip"))
        assertTrue(access.mayJoin(newcomer, "lobby-1", "lobby"))
    }

    @Test
    fun `a server registered without a rule goes by the group's rule in the network picture`() {
        mirror.apply(
            NetworkState.newBuilder()
                .addGroups(GroupState.newBuilder().setName("vip").setJoinPermission("network.vip"))
                .build(),
        )
        role.onMessage(
            OperatorToProxy.newBuilder()
                .setRegisterServer(RegisterServer.newBuilder().setServer(backend("vip-2", "10.0.0.3:25565", "vip")))
                .build(),
        )
        val access = JoinPermissions(proxyJoinRules(directory, mirror), { "tutorial" }, { _, _ -> }, nobodyHolds)

        assertFalse(access.mayJoin(newcomer, "vip-2", "vip"))
    }

    private fun carrying(name: String, group: String, node: String?): PbServer {
        val b = PbServer.newBuilder().setName(name).setAddress("10.0.0.9:25565").setGroup(group)
        if (node != null) b.setJoinRule(ServerJoinRule.newBuilder().setNode(node))
        return b.build()
    }

    private fun picture(vararg groups: Pair<String, String>): NetworkState =
        NetworkState.newBuilder().apply {
            for ((name, node) in groups) addGroups(GroupState.newBuilder().setName(name).setJoinPermission(node))
        }.build()

    private fun accessHolding(vararg nodes: String) =
        JoinPermissions(proxyJoinRules(directory, mirror), { "tutorial" }, { _, _ -> }, listOf(
            PermissionLookup { _, node, _ -> if (node in nodes) PermissionValue.TRUE else PermissionValue.UNDEFINED },
        ))

    @Test
    fun `a rule removed after registration lets players in once the picture says so`() {
        role.onMessage(fullSync(carrying("vip-1", "vip", "network.vip")))
        mirror.apply(picture("vip" to ""))

        assertTrue(accessHolding().mayJoin(newcomer, "vip-1", "vip"))
    }

    @Test
    fun `a rule added after registration is enforced once the picture says so`() {
        role.onMessage(fullSync(carrying("lobby-1", "lobby", "")))
        mirror.apply(picture("lobby" to "network.lobby"))

        assertFalse(accessHolding().mayJoin(newcomer, "lobby-1", "lobby"))
    }

    @Test
    fun `a node changed after registration is the one asked once the picture says so`() {
        role.onMessage(fullSync(carrying("vip-1", "vip", "network.vip")))
        mirror.apply(picture("vip" to "network.gold"))

        assertTrue(accessHolding("network.gold").mayJoin(newcomer, "vip-1", "vip"))
        assertFalse(accessHolding("network.vip").mayJoin(newcomer, "vip-1", "vip"))
    }

    @Test
    fun `a group the picture does not list yet goes by the rule its server carried`() {
        mirror.apply(picture("lobby" to ""))
        role.onMessage(fullSync(carrying("vip-1", "vip", "network.vip")))

        assertFalse(accessHolding().mayJoin(newcomer, "vip-1", "vip"))
        assertTrue(accessHolding("network.vip").mayJoin(newcomer, "vip-1", "vip"))
    }

    @Test
    fun `with neither a picture of its group nor a carried rule, a server is refused`() {
        role.onMessage(fullSync(carrying("vip-1", "vip", null)))

        assertFalse(accessHolding("network.vip").mayJoin(newcomer, "vip-1", "vip"))
    }

    @Test
    fun `hello carries the read timeout the proxy actually parsed`() {
        val hello = role.hello("test-version").hello
        assertEquals(30_000, hello.readTimeoutMillis)
    }

    @Test
    fun `hello carries the version and leaves ready unset`() {
        val hello = role.hello("26.2-0.3.0")

        assertEquals(ProxyMessage.MessageCase.HELLO, hello.messageCase)
        assertEquals("26.2-0.3.0", hello.hello.version)
        assertFalse(hello.hello.ready, "the proxy asserted a readiness only the kubelet may state")
    }

    @Test
    fun `hello carries the proxy's own version`() {
        assertEquals("3.5.0-SNAPSHOT (git-abc-b600)", role.hello("v").hello.serverVersion)
    }

    @Test
    fun `the report carries the sampled players and the configured slots`() {
        state.sample(players = 12)

        val report = role.playerCount()
        assertEquals(ProxyMessage.MessageCase.PLAYER_COUNT, report.messageCase)
        assertEquals(12, report.playerCount.players)
        // Never zero: the operator discards any report where players exceed slots.
        assertEquals(500, report.playerCount.slots)

        // Read when the report is built, not when the role was constructed.
        state.sample(players = 13)
        assertEquals(13, role.playerCount().playerCount.players)
    }

    @Test
    fun `the report carries the JVM heap`() {
        val report = role.playerCount().playerCount
        assertTrue(report.heapUsedBytes > 0, "heap in use = ${report.heapUsedBytes}")
        assertTrue(report.heapUsedBytes <= report.heapMaxBytes, "heap ${report.heapUsedBytes} of ${report.heapMaxBytes}")
    }

    @Test
    fun `a report interval message yields a Report directive`() {
        assertEquals(
            Directive.Report(30),
            role.onMessage(
                OperatorToProxy.newBuilder()
                    .setReportInterval(ReportInterval.newBuilder().setSeconds(30))
                    .build(),
            ),
        )
    }

    @Test
    fun `a session deadline message yields a Deadline directive`() {
        assertEquals(
            Directive.Deadline(renewAfterSeconds = 240, hardDeadlineSeconds = 600),
            role.onMessage(
                OperatorToProxy.newBuilder()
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
    fun `a full sync applies to the directory`() {
        assertEquals(Directive.None, role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"))))

        assertEquals(setOf("lobby-1"), directory.names())
        assertEquals(listOf<FakeRegistry.Call>(FakeRegistry.Call.Register(info("lobby-1", "10.0.0.1", 25565))), registry.calls)

        // Shows the role hands the message to `apply` and not to `add`.
        role.onMessage(fullSync(backend("lobby-2", "10.0.0.2:25565", "lobby")))
        assertEquals(setOf("lobby-2"), directory.names())
    }

    @Test
    fun `the first full sync opens the gate`() {
        assertEquals(0, syncs, "the gate was opened before the operator sent anything")

        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby")))

        assertEquals(1, syncs, "the first server list did not open the ready gate")
    }

    @Test
    fun `a second full sync does not open the gate again`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby")))
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby")))
        role.onMessage(fullSync())

        // Counted, because ReadyGate.open() is idempotent and would hide a
        // role that opened on every sync.
        assertEquals(1, syncs, "the role re-opened the gate on a later sync")
    }

    @Test
    fun `a register and an unregister reach the directory`() {
        assertEquals(
            Directive.None,
            role.onMessage(
                OperatorToProxy.newBuilder()
                    .setRegisterServer(
                        RegisterServer.newBuilder().setServer(backend("mini-1", "10.0.1.7:25565", "mini")),
                    )
                    .build(),
            ),
        )
        assertEquals(setOf("mini-1"), directory.names())

        assertEquals(0, syncs, "an incremental register opened the ready gate")

        assertEquals(
            Directive.None,
            role.onMessage(
                OperatorToProxy.newBuilder()
                    .setUnregisterServer(UnregisterServer.newBuilder().setName("mini-1"))
                    .build(),
            ),
        )
        assertEquals(emptySet<String>(), directory.names())
        assertEquals(
            listOf<FakeRegistry.Call>(
                FakeRegistry.Call.Register(info("mini-1", "10.0.1.7", 25565)),
                FakeRegistry.Call.Unregister(info("mini-1", "10.0.1.7", 25565)),
            ),
            registry.calls,
        )
    }

    @Test
    fun `a drain message reaches the drain`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("mini-1", "10.0.1.7:25565", "mini"),
            ),
        )
        roster.forEach { it.currentServer = "mini-1" }

        assertEquals(
            Directive.None,
            role.onMessage(
                OperatorToProxy.newBuilder()
                    .setDrainPlayers(
                        DrainPlayers.newBuilder().setFromServer("mini-1").addToGroups("lobby"),
                    )
                    .build(),
            ),
        )

        assertEquals(listOf("alice" to "lobby-1", "bob" to "lobby-1"), players.moves)
    }

    private fun drainPlayers(from: String, vararg toGroups: String): OperatorToProxy =
        OperatorToProxy.newBuilder()
            .setDrainPlayers(DrainPlayers.newBuilder().setFromServer(from).addAllToGroups(toGroups.toList()))
            .build()

    private fun unregisterServer(name: String): OperatorToProxy =
        OperatorToProxy.newBuilder()
            .setUnregisterServer(UnregisterServer.newBuilder().setName(name))
            .build()

    private fun movePlayer(player: UUID, server: String): OperatorToProxy =
        OperatorToProxy.newBuilder()
            .setMovePlayer(MovePlayer.newBuilder().setPlayerUuid(player.toString()).setTargetServer(server))
            .build()

    @Test
    fun `a move message moves the player when they are on this proxy`() {
        role.onMessage(
            fullSync(
                backend("hub-1", "10.0.0.1:25565", "hub"),
                backend("mini-1", "10.0.1.7:25565", "mini"),
            ),
        )
        roster.forEach { it.currentServer = "mini-1" }

        assertEquals(Directive.None, role.onMessage(movePlayer(roster[0].uuid, "hub-1")))

        assertEquals(listOf("alice" to "hub-1"), players.moves)
    }

    @Test
    fun `a move ordered by the operator still reaches a match host`() {
        mirror.apply(
            NetworkState.newBuilder()
                .addGroups(GroupState.newBuilder().setName("skyduel").setHostsMatches(true))
                .build(),
        )
        role.onMessage(fullSync(backend("skyduel-1", "10.0.0.1:25565", "skyduel")))
        roster[0].currentServer = "lobby-1"

        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a drain follows the doors the picture shows, closing and opening again`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("lobby-2", "10.0.0.2:25565", "lobby"),
                backend("mini-1", "10.0.1.7:25565", "mini"),
            ),
        )
        roster.forEach { it.currentServer = "mini-1" }

        role.onMessage(networkState(closedDoors("lobby-1")))
        role.onMessage(drainPlayers("mini-1", "lobby"))
        assertEquals(listOf("alice" to "lobby-2", "bob" to "lobby-2"), players.moves)

        role.onMessage(networkState(stateOf(emptySet(), Reported("lobby-1", players = 0, slots = 20))))
        role.onMessage(drainPlayers("mini-1", "lobby"))
        assertEquals(listOf("alice" to "lobby-2", "bob" to "lobby-2", "alice" to "lobby-1", "bob" to "lobby-1"), players.moves)
    }

    @Test
    fun `a move ordered by the operator still reaches a server whose door is closed`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby")))
        role.onMessage(networkState(closedDoors("lobby-1")))
        roster[0].currentServer = "mini-1"

        role.onMessage(movePlayer(roster[0].uuid, "lobby-1"))

        assertEquals(listOf("alice" to "lobby-1"), players.moves)
    }

    private fun networkState(state: NetworkState): OperatorToProxy =
        OperatorToProxy.newBuilder().setNetworkState(state).build()

    @Test
    fun `a move for a player still connecting is made once they land`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("skyduel-1", "10.0.0.2:25565", "skyduel")))
        roster[0].attachedServer = "lobby-1"

        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(emptyList<Pair<String, String>>(), players.refused)
        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a move for a player switching servers is made once the switch settles`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("hub-1", "10.0.0.2:25565", "hub"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = "hub-1"

        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        roster[0].currentServer = "hub-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(emptyList<Pair<String, String>>(), players.refused)
        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a held move is made once, at the first landing`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("skyduel-1", "10.0.0.2:25565", "skyduel")))
        roster[0].attachedServer = "lobby-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null

        role.landed(players.ref(roster[0]))
        roster[0].currentServer = "skyduel-1"
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a held move is dropped when its player is forgotten`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("skyduel-1", "10.0.0.2:25565", "skyduel")))
        roster[0].attachedServer = "lobby-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        role.forgetMove(players.ref(roster[0]))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null

        role.landed(players.ref(roster[0]))
        assertEquals(emptyList<Pair<String, String>>(), players.moves)
    }

    @Test
    fun `the disconnect of another login under the same UUID leaves this login's moves alone`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].attachedServer = "lobby-1"
        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))
        val refused = FakePlayer("alice", uuid = roster[0].uuid)

        role.forgetMove(players.ref(refused))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))
        assertEquals(listOf("alice" to "duels-a"), players.moves, "the held move was forgotten")

        role.forgetMove(players.ref(refused))
        roster[0].currentServer = "duels-a"
        role.landed(players.ref(roster[0]))
        assertEquals(listOf(seatedLine("skyduel-1")), players.told, "the awaited confirmation was forgotten")
    }

    @Test
    fun `a held move goes when a connect fails and leaves the player where they were`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("hub-1", "10.0.0.2:25565", "hub"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = "hub-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        roster[0].attachedServer = null
        kick(roster[0], duringServerConnect = true)

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    private val notify = KickedFromServerEvent.Notify.create(Component.text("could not connect"))

    /** Runs what [ProxyRole.kicked] hands Velocity; returns the moves made before it resumed the event. */
    private fun kick(
        fake: FakePlayer,
        duringServerConnect: Boolean,
        result: KickedFromServerEvent.ServerKickResult = notify,
    ): List<Pair<String, String>>? {
        val task = role.kicked(players.ref(fake), duringServerConnect, result) ?: return null
        var atResume: List<Pair<String, String>>? = null
        task.execute(
            object : Continuation {
                override fun resume() {
                    atResume = players.moves.toList()
                }

                override fun resumeWithException(exception: Throwable) = throw exception
            },
        )
        assertTrue(atResume != null, "the task never resumed the kick")
        return atResume
    }

    @Test
    fun `a held move after a failed connect starts only once the kick is resumed`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("hub-1", "10.0.0.2:25565", "hub"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = "hub-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        roster[0].attachedServer = null

        val beforeResume = kick(roster[0], duringServerConnect = true)

        assertEquals(emptyList<Pair<String, String>>(), beforeResume, "the move started before Velocity could handle the kick")
        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a failed connect another plugin turned into a redirect or a disconnect starts no move`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("lobby-2", "10.0.0.2:25565", "lobby"),
                backend("hub-1", "10.0.0.3:25565", "hub"),
                backend("skyduel-1", "10.0.0.4:25565", "skyduel"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = "hub-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        roster[0].attachedServer = null

        kick(roster[0], duringServerConnect = true, KickedFromServerEvent.DisconnectPlayer.create(Component.text("bye")))
        kick(roster[0], duringServerConnect = true, KickedFromServerEvent.RedirectPlayer.create(directory.server("lobby-2")!!))
        assertEquals(emptyList<Pair<String, String>>(), players.moves)

        roster[0].currentServer = "lobby-2"
        role.landed(players.ref(roster[0]))
        assertEquals(listOf("alice" to "skyduel-1"), players.moves, "the redirect's landing did not make the held move")
    }

    @Test
    fun `a held move waits out a kick that sends the player on, and goes where they land`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("lobby-2", "10.0.0.2:25565", "lobby"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].attachedServer = "lobby-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        roster[0].attachedServer = "lobby-2"
        kick(roster[0], duringServerConnect = false)
        assertEquals(emptyList<Pair<String, String>>(), players.moves)

        roster[0].currentServer = "lobby-2"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a server turning away a moved player starts nothing again`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("skyduel-1", "10.0.0.2:25565", "skyduel")))
        roster[0].currentServer = "lobby-1"
        roster[0].turnedAway = true
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        kick(roster[0], duringServerConnect = true)
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
        assertEquals(1, logs.size, "a move that did not happen left no trace: $logs")
        assertTrue(logs[0].first.contains("skyduel-1"), "the log line does not name the target: ${logs[0].first}")
    }

    @Test
    fun `a held move the target turns away after a failed connect is made once and not held again`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("hub-1", "10.0.0.2:25565", "hub"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = "hub-1"
        roster[0].turnedAway = true
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        roster[0].attachedServer = null
        kick(roster[0], duringServerConnect = true)
        kick(roster[0], duringServerConnect = true)
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
        assertEquals(1, logs.size, "want one line for the move that did not happen: $logs")
    }

    @Test
    fun `a kick never throws, whatever reading the player does`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("hub-1", "10.0.0.2:25565", "hub"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = "hub-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        val boom = IllegalStateException("boom")
        roster[0].readFailsWith = boom

        kick(roster[0], duringServerConnect = true)

        assertEquals(listOf<Throwable?>(boom), logs.map { it.second })
        assertEquals(emptyList<Pair<String, String>>(), players.moves)
    }

    @Test
    fun `a held move goes before the drain of the server the player lands on`() {
        role.onMessage(
            fullSync(
                backend("mini-1", "10.0.0.1:25565", "mini"),
                backend("lobby-1", "10.0.0.2:25565", "lobby"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        role.onMessage(drainPlayers("mini-1", "lobby"))
        roster[0].attachedServer = "mini-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        roster[0].currentServer = "mini-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "skyduel-1"), players.moves)
    }

    @Test
    fun `a held move that can no longer go leaves the landing to the drain`() {
        role.onMessage(
            fullSync(
                backend("mini-1", "10.0.0.1:25565", "mini"),
                backend("lobby-1", "10.0.0.2:25565", "lobby"),
                backend("skyduel-1", "10.0.0.3:25565", "skyduel"),
            ),
        )
        role.onMessage(drainPlayers("mini-1", "lobby"))
        roster[0].attachedServer = "mini-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        role.onMessage(unregisterServer("skyduel-1"))

        roster[0].currentServer = "mini-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "lobby-1"), players.moves)
    }

    @Test
    fun `a held move does not follow its player into a later login`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("skyduel-1", "10.0.0.2:25565", "skyduel")))
        roster[0].attachedServer = "lobby-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))

        roster[0].session = Any()
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(emptyList<Pair<String, String>>(), players.moves)
    }

    @Test
    fun `a held move that throws at the landing is logged and goes no further`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("skyduel-1", "10.0.0.2:25565", "skyduel")))
        roster[0].attachedServer = "lobby-1"
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        val boom = IllegalStateException("boom")
        roster[0].failWith = boom

        role.landed(players.ref(roster[0]))

        assertEquals(listOf<Throwable?>(boom), logs.map { it.second })
    }

    @Test
    fun `a later move replaces one still held`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("skyduel-1", "10.0.0.2:25565", "skyduel"),
                backend("skyduel-2", "10.0.0.3:25565", "skyduel"),
            ),
        )
        roster[0].attachedServer = "lobby-1"

        role.onMessage(movePlayer(roster[0].uuid, "skyduel-1"))
        role.onMessage(movePlayer(roster[0].uuid, "skyduel-2"))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "skyduel-2"), players.moves)
    }

    @Test
    fun `an order that arrives while a held move is taken out wins over it`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("duels-a", "10.0.0.2:25565", "duels"),
                backend("duels-b", "10.0.0.3:25565", "duels"),
            ),
        )
        roster[0].attachedServer = "lobby-1"
        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))
        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        roster[0].beforeSessionRead = {
            role.onMessage(confirmedMove(roster[0].uuid, "duels-b", "skyduel-2"))
            roster[0].attachedServer = "duels-b"
        }

        role.landed(players.ref(roster[0]))
        roster[0].currentServer = "duels-b"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to "duels-b"), players.moves)
        assertEquals(emptyList<Pair<String, String>>(), players.refused)
        assertEquals(listOf(seatedLine("skyduel-2")), players.told)
    }

    private fun confirmedMove(player: UUID, server: String, match: String): OperatorToProxy =
        OperatorToProxy.newBuilder()
            .setMovePlayer(
                MovePlayer.newBuilder().setPlayerUuid(player.toString()).setTargetServer(server)
                    .setConfirmation(MoveConfirmation.newBuilder().setMatchName(match)),
            )
            .build()

    private fun seatedLine(match: String) = "alice" to joinArrivedLine(mirror.feedFormat(), match)

    @Test
    fun `hello says this proxy confirms moves`() {
        assertTrue(role.hello("1.2.3").hello.confirmsMoves)
    }

    @Test
    fun `a confirmed move tells the player once they have landed, and once`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "lobby-1"

        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))
        assertEquals(listOf("alice" to "duels-a"), players.moves)
        assertEquals(emptyList<Pair<String, String>>(), players.told, "told before the move landed")

        roster[0].currentServer = "duels-a"
        role.landed(players.ref(roster[0]))
        role.landed(players.ref(roster[0]))

        assertEquals(listOf(seatedLine("skyduel-1")), players.told)
    }

    @Test
    fun `the line wears the network's format`() {
        mirror.apply(NetworkState.newBuilder().setFeedFormat("<gray>PREFIX</gray> \$EVENT_MESSAGE").build())
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "lobby-1"

        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))
        roster[0].currentServer = "duels-a"
        role.landed(players.ref(roster[0]))

        assertTrue(players.told.single().second.startsWith("<gray>PREFIX</gray> "), players.told.toString())
    }

    @Test
    fun `a confirmed move held for a player still connecting tells them after the held move lands`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].attachedServer = "lobby-1"
        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))

        roster[0].currentServer = "lobby-1"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))
        assertEquals(listOf("alice" to "duels-a"), players.moves)
        assertEquals(emptyList<Pair<String, String>>(), players.told, "told at the landing before the held move")

        roster[0].currentServer = "duels-a"
        role.landed(players.ref(roster[0]))

        assertEquals(listOf(seatedLine("skyduel-1")), players.told)
    }

    @Test
    fun `a confirmed move the server turns away tells the player it failed, and nothing more`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "lobby-1"
        roster[0].turnedAway = true

        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))
        kick(roster[0], duringServerConnect = true)
        role.landed(players.ref(roster[0]))

        assertEquals(listOf("alice" to joinFailedLine(mirror.feedFormat(), "skyduel-1", "duels-a")), players.told)
    }

    @Test
    fun `a confirmed move to a server this proxy does not route to tells the player it failed`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby")))
        roster[0].currentServer = "lobby-1"

        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))

        assertEquals(listOf("alice" to joinFailedLine(mirror.feedFormat(), "skyduel-1", "duels-a")), players.told)
    }

    @Test
    fun `a confirmed move that throws tells the player it failed`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "lobby-1"
        roster[0].failWith = IllegalStateException("boom")

        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))

        assertEquals(listOf("alice" to joinFailedLine(mirror.feedFormat(), "skyduel-1", "duels-a")), players.told)
    }

    @Test
    fun `a confirmed move for a player already on its server tells them at once`() {
        role.onMessage(fullSync(backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "duels-a"

        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))

        assertEquals(emptyList<Pair<String, String>>(), players.moves)
        assertEquals(listOf(seatedLine("skyduel-1")), players.told)
    }

    @Test
    fun `a move without a confirmation tells nobody anything`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "lobby-1"

        role.onMessage(movePlayer(roster[0].uuid, "duels-a"))
        roster[0].currentServer = "duels-a"
        role.landed(players.ref(roster[0]))
        roster[1].currentServer = "lobby-1"
        roster[1].turnedAway = true
        role.onMessage(movePlayer(roster[1].uuid, "duels-a"))

        assertEquals(emptyList<Pair<String, String>>(), players.told)
    }

    @Test
    fun `a later move takes back the line of a confirmed one`() {
        role.onMessage(
            fullSync(
                backend("lobby-1", "10.0.0.1:25565", "lobby"),
                backend("duels-a", "10.0.0.2:25565", "duels"),
                backend("hub-1", "10.0.0.3:25565", "hub"),
            ),
        )
        roster[0].currentServer = "lobby-1"
        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))
        roster[0].attachedServer = "duels-a"
        role.onMessage(movePlayer(roster[0].uuid, "hub-1"))

        roster[0].currentServer = "duels-a"
        roster[0].attachedServer = null
        role.landed(players.ref(roster[0]))

        assertEquals(emptyList<Pair<String, String>>(), players.told)
        assertEquals(listOf("alice" to "duels-a", "alice" to "hub-1"), players.moves)
    }

    @Test
    fun `a confirmed move is forgotten with its player`() {
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"), backend("duels-a", "10.0.0.2:25565", "duels")))
        roster[0].currentServer = "lobby-1"
        role.onMessage(confirmedMove(roster[0].uuid, "duels-a", "skyduel-1"))

        role.forgetMove(players.ref(roster[0]))
        roster[0].currentServer = "duels-a"
        role.landed(players.ref(roster[0]))

        assertEquals(emptyList<Pair<String, String>>(), players.told)
    }

    @Test
    fun `a move for a player on another proxy touches nobody here`() {
        role.onMessage(fullSync(backend("hub-1", "10.0.0.1:25565", "hub")))

        role.onMessage(movePlayer(UUID.fromString("00000000-0000-0000-0000-0000000000bb"), "hub-1"))

        assertEquals(emptyList<Pair<String, String>>(), players.moves)
        assertEquals(emptyList<Pair<String, Throwable?>>(), logs)
    }

    @Test
    fun `a move to a server this proxy does not route to is logged and moves nobody`() {
        role.onMessage(fullSync(backend("hub-1", "10.0.0.1:25565", "hub")))

        role.onMessage(movePlayer(roster[0].uuid, "hub-2"))

        assertEquals(emptyList<Pair<String, String>>(), players.moves)
        assertEquals(1, logs.size, "a move to nowhere left no trace")
        assertTrue(logs[0].first.contains("hub-2"), "the log line does not name the target: ${logs[0].first}")
    }

    @Test
    fun `a move to the server the player is already on does nothing`() {
        role.onMessage(fullSync(backend("hub-1", "10.0.0.1:25565", "hub")))
        roster[0].currentServer = "hub-1"

        role.onMessage(movePlayer(roster[0].uuid, "hub-1"))

        assertEquals(emptyList<Pair<String, String>>(), players.moves)
    }

    @Test
    fun `a FullSync rotates the drain set, so a drain the operator drops expires`() {
        // Asserted through behaviour: a FullSync that stopped rotating would
        // enforce a cancelled drain indefinitely.
        val servers = arrayOf(
            backend("lobby-1", "10.0.0.1:25565", "lobby"),
            backend("mini-1", "10.0.1.7:25565", "mini"),
        )
        role.onMessage(fullSync(*servers))
        role.onMessage(
            OperatorToProxy.newBuilder()
                .setDrainPlayers(DrainPlayers.newBuilder().setFromServer("mini-1").addToGroups("lobby"))
                .build(),
        )

        val latecomer = FakePlayer("carol", "mini-1")

        // One resync with the drain restated: still in force.
        role.onMessage(fullSync(*servers))
        role.onMessage(
            OperatorToProxy.newBuilder()
                .setDrainPlayers(DrainPlayers.newBuilder().setFromServer("mini-1").addToGroups("lobby"))
                .build(),
        )
        drain.landed(players.ref(latecomer))
        assertEquals(listOf("carol" to "lobby-1"), players.moves.filter { it.first == "carol" })

        // Two resyncs with it dropped: gone. The first still carries it.
        role.onMessage(fullSync(*servers))
        role.onMessage(fullSync(*servers))
        drain.landed(players.ref(FakePlayer("dave", "mini-1")))
        assertTrue(
            players.moves.none { it.first == "dave" },
            "a drain the operator stopped restating was still enforced: ${players.moves}",
        )
    }

    @Test
    fun `an unrecognised message yields None and touches nothing`() {
        // The default instance is MESSAGE_NOT_SET.
        assertEquals(Directive.None, role.onMessage(OperatorToProxy.getDefaultInstance()))

        assertEquals(emptyList<FakeRegistry.Call>(), registry.calls)
        assertEquals(emptyList<Pair<String, String>>(), players.moves)
        assertEquals(0, syncs)
        assertEquals(emptyList<Pair<String, Throwable?>>(), logs, "an unknown message was reported as a failure")
    }

    @Test
    fun `a message whose effect throws is logged and yields None`() {
        registry.failRegisterWith = IllegalStateException("the proxy is shutting down")

        // A FullSync and not a ReportInterval: the branches that return a
        // directive do no work, so a guard around only those would pass too.
        assertEquals(
            Directive.None,
            role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby"))),
        )

        // Pins the ordering inside FULL_SYNC: claiming the latch before
        // directory.apply would still end with `syncs` at 1.
        assertEquals(0, syncs, "a sync that threw opened the gate anyway")

        assertEquals(1, logs.size, "the swallowed failure left no trace")
        assertTrue(
            logs[0].first.contains("FULL_SYNC"),
            "the log line does not name the message that failed: ${logs[0].first}",
        )
        assertEquals("the proxy is shutting down", logs[0].second?.message)

        registry.failRegisterWith = null
        role.onMessage(fullSync(backend("lobby-1", "10.0.0.1:25565", "lobby")))
        assertEquals(1, syncs, "a failed first sync consumed the gate's one opening")
    }

    @Test
    fun `set ready closes and reopens the gate`() {
        val states = mutableListOf<Boolean>()
        val role = newRole(onSetReady = { states += it })

        // The sync first, because the reopen is conditional on it.
        role.onMessage(fullSync())
        role.onMessage(setReady(false))
        role.onMessage(setReady(true))

        assertEquals(listOf(false, true), states)
    }

    @Test
    fun `a ready before the first sync is recorded and not passed on`() {
        // Readiness means routable: no gate before a server list. Reaching this
        // needs a FullSync that threw.
        val states = mutableListOf<Boolean>()
        val role = newRole(onFirstSync = { states += true }, onSetReady = { states += it })

        role.onMessage(setReady(true))
        assertEquals(emptyList<Boolean>(), states, "an unsynced proxy was made ready with no server list")

        role.onMessage(fullSync())
        assertEquals(listOf(true), states, "the standing ready did not survive to the sync that could honour it")
    }

    @Test
    fun `a not-ready before the first sync still reaches the gate`() {
        // Closing is not gated.
        val states = mutableListOf<Boolean>()
        val role = newRole(onFirstSync = { states += true }, onSetReady = { states += it })

        role.onMessage(setReady(false))

        assertEquals(listOf(false), states, "a not-ready was withheld from the gate for want of a sync")
    }

    @Test
    fun `a standing not-ready survives the first sync`() {
        // The operator's not-ready arrives before the first FullSync.
        val states = mutableListOf<Boolean>()
        val role = newRole(onFirstSync = { states += true }, onSetReady = { states += it })

        role.onMessage(setReady(false))
        role.onMessage(fullSync())

        assertEquals(listOf(false), states, "the first sync must not open a gate the operator closed")
    }

    @Test
    fun `the first sync still opens the gate when nothing was asserted`() {
        val states = mutableListOf<Boolean>()
        val role = newRole(onFirstSync = { states += true }, onSetReady = { states += it })

        role.onMessage(fullSync())

        assertEquals(listOf(true), states)
    }

    @Test
    fun `a not-ready after the first sync still closes the gate`() {
        val states = mutableListOf<Boolean>()
        val role = newRole(onFirstSync = { states += true }, onSetReady = { states += it })

        role.onMessage(fullSync())
        role.onMessage(setReady(false))

        assertEquals(listOf(true, false), states)
    }

    @Test
    fun `a cancelled drain leaves the gate open`() {
        // Not-ready, then a fresh FullSync, then the operator changes its mind.
        val states = mutableListOf<Boolean>()
        val role = newRole(onFirstSync = { states += true }, onSetReady = { states += it })

        role.onMessage(setReady(false))
        role.onMessage(fullSync())
        role.onMessage(setReady(true))

        // The FullSync must not have opened the gate, and the cancellation
        // reopens it through onSetReady.
        assertEquals(listOf(false, true), states, "the cancelled drain did not leave a working proxy behind")
    }

    @Test
    fun `a not-ready racing the first sync leaves the gate closed`() {
        // Two callback threads during a make-before-break renewal: SET_READY
        // on one while the other applies the FullSync that would open the
        // gate. `asserted` ends false either way, so the gate must end closed.
        //
        // The race landed about once in 570 trials without the monitor.
        val trials = 20_000
        val pool = Executors.newFixedThreadPool(2)
        try {
            repeat(trials) { trial ->
                // Written inside the role's readiness monitor, so the last write
                // is the state the pod is left in.
                val gate = AtomicBoolean(false)
                val role = newRole(onFirstSync = { gate.set(true) }, onSetReady = { gate.set(it) })

                val start = CyclicBarrier(2)
                val sync = pool.submit { start.await(); role.onMessage(fullSync()) }
                val notReady = pool.submit { start.await(); role.onMessage(setReady(false)) }
                sync.get()
                notReady.get()

                assertFalse(gate.get(), "trial $trial left the gate open on a proxy the operator had closed")
            }
        } finally {
            pool.shutdownNow()
        }

        // An empty log says the trials raced inside the branches rather than
        // failing before them.
        assertEquals(emptyList<Pair<String, Throwable?>>(), logs, "a trial failed inside apply instead of racing")
    }

    @Test
    fun `a network state reaches the mirror`() {
        val role = newRole()

        val directive = role.onMessage(
            OperatorToProxy.newBuilder()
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

    private fun newRole(
        onFirstSync: () -> Unit = { syncs++ },
        onSetReady: (Boolean) -> Unit = { },
    ): ProxyRole =
        ProxyRole(
            state = state,
            directory = directory,
            drain = drain,
            players = players,
            readTimeoutMillis = 30_000,
            onFirstSync = onFirstSync,
            onSetReady = onSetReady,
            log = { message, error -> logs += message to error },
            mirror = mirror,
            connector = dormantConnector(),
            feed = inertFeed(),
            events = CloudEvents(),
        )

    private fun backend(name: String, address: String, group: String): PbServer =
        PbServer.newBuilder().setName(name).setAddress(address).setGroup(group).build()

    private fun fullSync(vararg servers: PbServer): OperatorToProxy =
        OperatorToProxy.newBuilder()
            .setFullSync(FullSync.newBuilder().addAllServers(servers.toList()))
            .build()

    private fun setReady(ready: Boolean): OperatorToProxy =
        OperatorToProxy.newBuilder()
            .setSetReady(SetReady.newBuilder().setReady(ready))
            .build()

    private fun info(name: String, host: String, port: Int) =
        com.velocitypowered.api.proxy.server.ServerInfo(
            name,
            java.net.InetSocketAddress.createUnresolved(host, port),
        )

    @Test
    fun `the periodic report counts players by the backend they are attached to`() {
        roster.forEach { it.currentServer = "lobby-0" }

        val extras = role.extraReports()

        assertEquals(2, extras.size, "the counts and the roster, per tick")
        assertEquals(
            mapOf("lobby-0" to 2),
            extras[0].backendPlayers.playersMap,
            "both players are on lobby-0",
        )
    }

    @Test
    fun `the periodic report carries the roster beside the counts`() {
        val id = UUID.fromString("00000000-0000-4000-8000-00000000000a")
        val named = listOf(
            FakePlayer("alice", currentServer = "lobby-a", uuid = id),
            FakePlayer("bob"),
        )
        val role = ProxyRole(
            state = state,
            directory = directory,
            drain = drain,
            players = FakePlayers(named),
            readTimeoutMillis = 30_000,
            onFirstSync = { },
            onSetReady = { },
            log = { message, error -> logs += message to error },
            mirror = NetworkMirror(),
            connector = dormantConnector(),
            feed = inertFeed(),
            events = CloudEvents(),
        )

        val reports = role.extraReports()

        // BackendPlayers first: the operator's parsing depends on the order.
        assertEquals(2, reports.size)
        assertTrue(reports[0].hasBackendPlayers())
        assertTrue(reports[1].hasPlayerRoster())

        val entries = reports[1].playerRoster.playersList
        assertEquals(2, entries.size, "a player on no server is still on this proxy")
        val alice = entries.single { it.name == "alice" }
        assertEquals(id.toString(), alice.uuid)
        assertEquals("lobby-a", alice.server)
        assertEquals(
            "",
            entries.single { it.name == "bob" }.server,
            "a player attached to nothing carries an empty server, not a missing entry",
        )
    }

    @Test
    fun `a player still connecting is counted against the server they are heading for`() {
        // Attached but no currentServer, and not counted by the backend yet.
        roster[0].currentServer = "lobby-0"
        roster[1].currentServer = null
        roster[1].attachedServer = "lobby-1"

        val counts = role.extraReports()[0].backendPlayers.playersMap

        assertEquals(
            mapOf("lobby-0" to 1, "lobby-1" to 1),
            counts,
            "the arriving player is invisible to every other count there is",
        )
    }

    @Test
    fun `a backend nobody is on is absent rather than zero`() {
        roster.forEach { it.currentServer = null }

        val counts = role.extraReports()[0].backendPlayers.playersMap

        // Absence is the answer: a state rather than a stream of changes.
        assertTrue(counts.isEmpty(), "expected an empty map, got $counts")
    }

    private fun voiceRole(voicePluginLoaded: Boolean = false, voice: VoiceControl? = null) = ProxyRole(
        state = state,
        directory = directory,
        drain = drain,
        players = players,
        readTimeoutMillis = 30_000,
        onFirstSync = { },
        onSetReady = { },
        log = { message, error -> logs += message to error },
        mirror = mirror,
        connector = dormantConnector(),
        feed = inertFeed(),
        events = CloudEvents(),
        voicePluginLoaded = voicePluginLoaded,
        voice = voice,
    )

    @Test
    fun `hello says whether SVC's own proxy plugin is loaded`() {
        assertTrue(voiceRole(voicePluginLoaded = true).hello("v").hello.voicePluginLoaded)
        assertFalse(role.hello("v").hello.voicePluginLoaded)
    }

    @Test
    fun `a voice config reaches the relay control and its counters join the report`() {
        var started = 0
        val voice = VoiceControl(
            startRelay = { started++; AutoCloseable { } },
            hostIp = null,
            counters = VoiceCounters(),
            log = { message, error -> logs += message to error },
        )
        val role = voiceRole(voice = voice)

        val directive = role.onMessage(
            OperatorToProxy.newBuilder()
                .setVoiceConfig(VoiceConfig.newBuilder().setEnabled(true).setBackendPort(24454))
                .build(),
        )

        assertEquals(Directive.None, directive)
        assertEquals(1, started)
        assertTrue(role.extraReports().last().hasVoiceCounters())
    }
}
