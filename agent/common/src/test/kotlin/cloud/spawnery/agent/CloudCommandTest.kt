package cloud.spawnery.agent

import cloud.spawnery.agent.api.ProxySelf
import cloud.spawnery.agent.api.SpawneryApi
import cloud.spawnery.agent.pb.CloudRequest
import cloud.spawnery.agent.pb.ConnectResult as PbConnectResult
import cloud.spawnery.agent.pb.EndMatchResult
import cloud.spawnery.agent.pb.ExecuteOutcome
import cloud.spawnery.agent.pb.GameState
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.RosterEntry
import cloud.spawnery.agent.pb.StartMatchResult
import cloud.spawnery.agent.pb.ExecuteResult
import cloud.spawnery.agent.pb.ForceStopResult
import cloud.spawnery.agent.pb.ScaleResult as PbScaleResult
import cloud.spawnery.agent.pb.CloudResponse
import cloud.spawnery.agent.pb.GroupState
import cloud.spawnery.agent.pb.RequestError
import cloud.spawnery.agent.pb.ProxyState
import cloud.spawnery.agent.pb.RetireResult
import cloud.spawnery.agent.pb.UnretireResult
import cloud.spawnery.agent.pb.StopBoostResult
import cloud.spawnery.agent.pb.NetworkState
import cloud.spawnery.agent.pb.ServerState
import cloud.spawnery.agent.pb.StatusResult
import com.mojang.brigadier.CommandDispatcher
import com.mojang.brigadier.exceptions.CommandSyntaxException
import java.util.UUID
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue

private fun aNetwork(): NetworkState =
    NetworkState.newBuilder()
        .addGroups(
            GroupState.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL)
                .setReplicas(2).setReadyReplicas(1).setOnlinePlayers(12).setFreeSlots(88),
        )
        .addServers(
            ServerState.newBuilder().setName("lobby-a").setGroup("lobby")
                .setPhase("Ready").setPlayers(12).setSlots(100).setRegistered(true),
        )
        .build()

private fun aNetworkWithProxies(): NetworkState =
    NetworkState.newBuilder()
        .addGroups(
            GroupState.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL)
                .setReplicas(2).setReadyReplicas(2).setOnlinePlayers(3).setFreeSlots(97),
        )
        .addGroups(
            GroupState.newBuilder().setName("gateway").setKind(GroupState.Kind.PROXY)
                .setReplicas(2).setReadyReplicas(2).setOnlinePlayers(3),
        )
        .addServers(
            ServerState.newBuilder().setName("lobby-r").setGroup("lobby")
                .setPhase("Retiring").setPlayers(3).setSlots(100),
        )
        .addServers(
            ServerState.newBuilder().setName("lobby-h").setGroup("lobby")
                .setPhase("Ready").setPlayers(0).setSlots(100).setRegistered(true).setHeld(true),
        )
        .addProxies(ProxyState.newBuilder().setName("gateway-a").setGroup("gateway").setReady(true).setPlayers(3))
        .addProxies(ProxyState.newBuilder().setName("gateway-b").setGroup("gateway").setReady(true).setDraining(true))
        .build()

private fun aNetworkWithNode(node: String): NetworkState =
    NetworkState.newBuilder()
        .addGroups(
            GroupState.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL)
                .setReplicas(1).setReadyReplicas(1).setOnlinePlayers(12).setFreeSlots(88),
        )
        .addServers(
            ServerState.newBuilder().setName("lobby-a").setGroup("lobby")
                .setPhase("Ready").setPlayers(12).setSlots(100).setRegistered(true).setNode(node),
        )
        .build()

private const val SKYDUEL_1 = "3f6b1c2e-0d4a-4c1e-9a57-1b2c3d4e5f60"
private const val TOWER_1 = "8a0e7d91-55c2-4f0b-b3e8-6c7d8e9f0a12"
private val ALEX: UUID = UUID.nameUUIDFromBytes("alex".toByteArray())
private val STEVE: UUID = UUID.nameUUIDFromBytes("steve".toByteArray())

private fun aMatchNetwork(): NetworkState =
    NetworkState.newBuilder()
        .addGroups(
            GroupState.newBuilder().setName("duels").setKind(GroupState.Kind.EPHEMERAL).setHostsMatches(true)
                .addGames(GameState.newBuilder().setName("skyduel").setMaxPlayers(2))
                .addGames(GameState.newBuilder().setName("tower").setMaxPlayers(8)),
        )
        .addServers(ServerState.newBuilder().setName("duels-a").setGroup("duels").setPhase("Ready").setRegistered(true))
        .addServers(ServerState.newBuilder().setName("duels-b").setGroup("duels").setPhase("Ready").setRegistered(true))
        .addPlayers(RosterEntry.newBuilder().setUuid(ALEX.toString()).setName("Alex").setServer("lobby-a"))
        .addPlayers(RosterEntry.newBuilder().setUuid(STEVE.toString()).setName("Steve").setServer("duels-a"))
        .addMatches(
            MatchState.newBuilder().setId(SKYDUEL_1).setName("skyduel-1").setGame("skyduel").setNumber(1)
                .setServer("duels-a").setState(MatchState.State.OPEN).addPlayers(STEVE.toString()).setMaxPlayers(2),
        )
        .addMatches(
            MatchState.newBuilder().setId(TOWER_1).setName("tower-1").setGame("tower").setNumber(1)
                .setServer("duels-b").setState(MatchState.State.RUNNING).setMaxPlayers(8),
        )
        .build()

private val aProxySelf = object : ProxySelf {
    override fun name(): String = "gateway-0"
    override fun group(): String = "gateway"
    override fun network(): String = "production"
}

class CloudCommandTest {
    private val sent = mutableListOf<String>()
    private var permissions =
        setOf(PERMISSION_READ, PERMISSION_RETIRE, PERMISSION_SCALE, PERMISSION_EVENTS, PERMISSION_STATUS)
    private val asked = mutableListOf<String>()

    private val adapter = object : SourceAdapter<Int> {
        override fun hasPermission(source: Int, permission: String): Boolean {
            asked += permission
            return permission in permissions
        }

        override fun send(source: Int, message: String) {
            sent += message
        }

        override fun playerId(source: Int): UUID? = sourcePlayer
    }

    /** Null is the console. */
    private var sourcePlayer: UUID? = UUID.nameUUIDFromBytes("admin".toByteArray())

    private var levels = FeedLevels(null)

    /** Bare, so assertions about wording are not about the wrapper. */
    private var format = Feed.MESSAGE_TOKEN

    private val requested = mutableListOf<CloudRequest>()
    private val requests = Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis)
    private val connector = CloudConnector(requests) { request -> requested += request }

    private fun api(state: NetworkState = aNetwork()): SpawneryApi = MirrorApi(
        NetworkMirror().also { it.apply(state) },
        object : ProxySelf {
            override fun name(): String = "gateway-0"
            override fun group(): String = "gateway"
            override fun network(): String = "production"
        },
        connector,
        CloudEvents(),
    )

    private var games: () -> List<String> = { emptyList() }

    private fun matchApi(state: NetworkState = aMatchNetwork()): SpawneryApi {
        val mirror = NetworkMirror().also { it.apply(state) }
        games = mirror::games
        return MirrorApi(mirror, aProxySelf, connector, CloudEvents())
    }

    private var now = 0L

    private var serverOf: (UUID) -> String? = { null }

    private fun tree(api: SpawneryApi): CommandDispatcher<Int> =
        CommandDispatcher<Int>().also {
            it.register(
                cloudCommand(api, adapter, levels, { format }, games = games, clock = { now }, join = connector::join, serverOf = serverOf),
            )
        }

    private fun run(command: String, api: SpawneryApi = api()): Int = tree(api).execute(command, 0)

    private fun answer(build: CloudResponse.Builder.() -> Unit) = answerTo(requested.single(), build)

    private fun answerTo(request: CloudRequest, build: CloudResponse.Builder.() -> Unit) {
        connector.answer(CloudResponse.newBuilder().setId(request.id).apply(build).build())
    }

    @Test
    fun `command output wears the network's own format`() {
        format = "<gray>PREFIX</gray> ${Feed.MESSAGE_TOKEN}"

        run("cloud list")

        val line = sent.first()
        assertTrue(line.startsWith("<gray>PREFIX</gray> "), line)
        assertTrue(sent.any { plain(it).contains("lobby") }, "the answer itself was lost: $sent")
    }

    @Test
    fun `every reply wears it, not only the first`() {
        format = "<gray>PREFIX</gray> ${Feed.MESSAGE_TOKEN}"

        run("cloud scale lobby 2")
        answer {
            setScale(
                PbScaleResult.newBuilder().setReplicas(2)
                    .setExpiresAtUnix(java.time.Instant.parse("2026-08-30T20:00:00Z").epochSecond),
            )
        }

        assertEquals(2, sent.size, sent.toString())
        for (line in sent) {
            assertTrue(line.startsWith("<gray>PREFIX</gray> "), "unwrapped: $line")
        }
    }

    @Test
    fun `a blank format still says something`() {
        // Blank is what an operator older than the field sends.
        format = ""

        run("cloud list")

        val line = plain(sent.first())
        assertTrue(line.contains("Spawnery"), "the default format was not used: $line")
        assertTrue(sent.any { plain(it).contains("lobby") }, "the answer itself was lost: $sent")
    }

    @Test
    fun `list names every group and what it is doing`() {
        run("cloud list")

        assertTrue(sent.any { plain(it).contains("lobby") }, "the output named no group: $sent")
        assertTrue(
            sent.any { plain(it).contains("12/100 players") },
            "the output did not say what the group is doing: $sent",
        )
    }

    @Test
    fun `a source without the permission cannot see the command at all`() {
        // Brigadier's requires hides the branch rather than refusing it.
        permissions = emptySet()

        assertFailsWith<CommandSyntaxException> { run("cloud list") }
        assertTrue(sent.isEmpty(), "an unpermitted source was sent something: $sent")
    }

    @Test
    fun `info about a server names its phase and whether it takes joins`() {
        run("cloud info lobby-a")

        val line = sent.first()
        assertTrue(line.contains("lobby-a") && line.contains("READY"), line)
        // Registration and phase disagree during a drain.
        assertTrue(line.contains("taking joins"), line)
    }

    @Test
    fun `a server that says what it is doing has it in the line, marked as its own word`() {
        val described = NetworkState.newBuilder(aNetwork()).also { builder ->
            builder.setServers(
                0,
                ServerState.newBuilder(builder.getServers(0)).setState("running"),
            )
        }.build()

        run("cloud info lobby-a", api = api(described))

        val line = plain(sent.single { plain(it).contains("Says") })
        assertTrue(line.contains("running"), line)
    }

    @Test
    fun `a server that has said nothing gets no fragment rather than an empty one`() {
        run("cloud info lobby-a")

        assertTrue(sent.none { plain(it).contains("Says") }, "$sent")
    }

    @Test
    fun `taking joins and not taking joins are told apart by colour, not only by words`() {
        run("cloud info lobby-a")

        val line = sent.first()
        assertTrue(line.contains("<green>taking joins</green>"), line)
        assertTrue(plain(line).contains("taking joins"), plain(line))
    }

    @Test
    fun `an operator message carrying a tag reaches chat as text`() {
        // An unescaped `<` would be eaten by the parser, or make it throw
        // inside a network callback, which costs the session.
        run("cloud retire lobby-a")

        answer {
            setError(
                RequestError.newBuilder()
                    .setReason(RequestError.Reason.REFUSED)
                    .setMessage("room for <red>0</red>, not 9"),
            )
        }

        val line = sent.single()
        assertTrue(line.contains("\\<red>"), "the operator's tag was not escaped: $line")
        assertTrue(plain(line).contains("room for <red>0</red>, not 9"),
            "the operator's words did not survive: ${plain(line)}")
    }

    @Test
    fun `info about a group works through the same argument`() {
        run("cloud info lobby")

        assertTrue(sent.any { plain(it).contains("88 free") }, sent.toString())
    }

    @Test
    fun `info about something absent names what was asked for`() {
        run("cloud info nothing-here")

        assertTrue(sent.single().contains("nothing-here"), "the answer did not name it: $sent")
    }

    @Test
    fun `the tree asks the platform for nothing but the permissions it declares`() {
        // What this really guards is SourceAdapter staying two methods.
        permissions = permissions + PERMISSION_MATCH_JOIN + PERMISSION_MATCH_MANAGE
        run("cloud list")
        run("cloud info lobby-a")
        run("cloud retire lobby-a")
        run("cloud scale lobby 1")
        run("cloud scale lobby reset")
        run("cloud events off")
        val api = matchApi()
        run("cloud match list", api)
        run("cloud match join skyduel-1", api)
        run("cloud match start skyduel", api)
        run("cloud match end skyduel-1", api)
        run("cloud match send skyduel-1 Alex", api)

        assertEquals(
            setOf(
                PERMISSION_READ, PERMISSION_RETIRE, PERMISSION_SCALE, PERMISSION_EVENTS,
                PERMISSION_MATCH_JOIN, PERMISSION_MATCH_MANAGE,
            ),
            asked.toSet(),
        )
    }

    @Test
    fun `retire asks the operator and says what retiring means`() {
        run("cloud retire lobby-a")

        assertEquals("lobby-a", requested.single().retire.server)
        assertTrue(sent.isEmpty(), "the command answered before the operator did: $sent")

        answer { setRetire(RetireResult.newBuilder().setServer("lobby-a")) }

        val line = sent.single()
        assertTrue(line.contains("lobby-a") && line.contains("retiring"), line)
        assertTrue(line.contains("nobody is kicked"), "the output did not say what retiring does: $line")
    }

    @Test
    fun `a refusal reaches the source in the operator's own words`() {
        run("cloud retire lobby-a")

        answer {
            setError(
                RequestError.newBuilder()
                    .setReason(RequestError.Reason.REFUSED)
                    .setMessage("that server is already retiring"),
            )
        }

        val line = plain(sent.single())
        assertTrue(line.contains("already retiring"), "the operator's reason was lost: $line")
        assertFalse(line.contains("CompletionException"), "the future's wrapper reached chat: $line")
        assertTrue(line.startsWith("✘ could not retire"), "a refusal was worded as a success: $line")
    }

    @Test
    fun `an agent with no session says so instead of throwing at the platform`() {
        // The dormant seam throws; Brigadier would turn a throw out of executes
        // into "an internal error occurred".
        val dormant = MirrorApi(
            NetworkMirror().also { it.apply(aNetwork()) },
            object : ProxySelf {
                override fun name(): String = "gateway-0"
                override fun group(): String = "gateway"
                override fun network(): String = "production"
            },
            dormantConnector(),
            CloudEvents(),
        )

        run("cloud retire lobby-a", dormant)

        assertTrue(sent.single().contains("no session"), "the source was not told why: $sent")
    }

    @Test
    fun `scale says what it pinned, until when, and how to end it`() {
        run("cloud scale lobby 0 for 2d")

        val request = requested.single().scale
        assertEquals("lobby", request.group)
        assertEquals(0, request.replicas)
        assertEquals(172_800L, request.durationSeconds)

        answer {
            setScale(PbScaleResult.newBuilder().setReplicas(0)
                .setExpiresAtUnix(java.time.Instant.parse("2026-10-06T18:00:00Z").epochSecond))
        }

        assertEquals(2, sent.size, sent.toString())
        assertTrue(plain(sent[0]).contains("lobby is pinned to 0 servers until 18:00 UTC"), sent[0])
        assertTrue(plain(sent[1]).contains("/cloud scale lobby reset"), sent[1])
    }

    @Test
    fun `scale without a duration leaves it to the operator`() {
        run("cloud scale lobby 3")

        assertEquals(3, requested.single().scale.replicas)
        assertEquals(0L, requested.single().scale.durationSeconds)
    }

    @Test
    fun `an unreadable duration is named rather than silently defaulted`() {
        run("cloud scale lobby 2 for 2hh")

        assertTrue(requested.isEmpty(), "an unreadable duration still reached the operator: $requested")
        assertTrue(plain(sent.single()).contains("2hh is not a duration"), "the answer did not name what it could not read: $sent")
    }

    @Test
    fun `reset says how many it removed`() {
        run("cloud scale lobby reset")

        assertEquals("lobby", requested.single().stopBoost.group)

        answer { setStopBoost(StopBoostResult.newBuilder().setRemoved(2)) }

        assertTrue(plain(sent.single()).contains("removed 2 pins and boosts from lobby"), sent.toString())
    }

    @Test
    fun `reset of exactly one says pin or boost, not both`() {
        run("cloud scale lobby reset")

        answer { setStopBoost(StopBoostResult.newBuilder().setRemoved(1)) }

        assertTrue(plain(sent.single()).contains("removed 1 pin or boost from lobby"), sent.toString())
    }

    @Test
    fun `resetting a group with no boosts says so plainly`() {
        run("cloud scale lobby reset")

        answer { setStopBoost(StopBoostResult.newBuilder().setRemoved(0)) }

        assertTrue(plain(sent.single()).contains("has no pin or boost"), sent.toString())
    }

    @Test
    fun `scaling is invisible without its own permission`() {
        permissions = setOf(PERMISSION_READ, PERMISSION_RETIRE)

        assertFailsWith<CommandSyntaxException> { run("cloud scale lobby 1") }
        assertFailsWith<CommandSyntaxException> { run("cloud scale lobby reset") }
        assertTrue(requested.isEmpty(), "an unpermitted source reached the operator: $requested")
    }

    @Test
    fun `holding only scale still opens the root`() {
        permissions = setOf(PERMISSION_SCALE)

        run("cloud scale lobby 1")

        assertEquals("lobby", requested.single().scale.group)
    }

    @Test
    fun `start and stop are gone`() {
        assertFailsWith<CommandSyntaxException> { run("cloud start lobby 2") }
        assertFailsWith<CommandSyntaxException> { run("cloud stop lobby") }
    }

    @Test
    fun `durations at the edges are named, never sent and never thrown`() {
        for (text in listOf("0d", "0m", "99999999999999999d", "-1h", "5w")) {
            sent.clear()
            run("cloud scale lobby 1 for $text")
            assertTrue(requested.isEmpty(), "$text reached the operator: $requested")
            assertTrue(sent.single().contains(text), "the answer did not name $text: $sent")
        }
        run("cloud scale lobby 1 for 8d")
        assertEquals(691_200L, requested.single().scale.durationSeconds, "8d is the operator's to refuse")
    }

    @Test
    fun `a negative count is a syntax error`() {
        assertFailsWith<CommandSyntaxException> { run("cloud scale lobby -1") }
    }

    @Test
    fun `info on a pinned group says to what and until when`() {
        val state = NetworkState.newBuilder()
            .addGroups(GroupState.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL)
                .setPinned(true).setPinnedReplicas(0)
                .setPinnedUntilUnix(java.time.Instant.parse("2026-10-04T18:00:00Z").epochSecond))
            .build()

        run("cloud info lobby", api(state))

        assertTrue(sent.any { plain(it).contains("Pinned") && plain(it).contains("0 servers until 18:00 UTC") }, "$sent")
    }

    private val proxyCommands = ProxyCommands<Int>(connector) { "alice" }

    private fun runOnProxy(command: String): Int {
        val dispatcher = CommandDispatcher<Int>()
        dispatcher.register(cloudCommand(api(), adapter, levels, { format }, proxyCommands))
        return dispatcher.execute(command, 0)
    }

    @Test
    fun `forcestop and execute exist only on a proxy`() {
        permissions = permissions + PERMISSION_FORCESTOP + PERMISSION_EXECUTE
        assertFailsWith<CommandSyntaxException> { run("cloud forcestop lobby-a") }
        assertFailsWith<CommandSyntaxException> { run("cloud execute lobby-a list") }
    }

    @Test
    fun `on a backend forcestop and execute alone do not open the root`() {
        permissions = setOf(PERMISSION_FORCESTOP, PERMISSION_EXECUTE)
        assertFailsWith<CommandSyntaxException> { run("cloud list") }
    }

    @Test
    fun `forcestop answers at once and names the issuer to the operator`() {
        permissions = setOf(PERMISSION_FORCESTOP)

        runOnProxy("cloud forcestop lobby-a")

        assertEquals("lobby-a", requested.single().forceStop.server)
        assertEquals("alice", requested.single().forceStop.issuer)
        answer { setForceStop(ForceStopResult.newBuilder().setServer("lobby-a")) }
        assertTrue(plain(sent.single()).contains("lobby-a is being killed."), sent.single())
    }

    @Test
    fun `execute sends the rest of the line without its slash`() {
        permissions = setOf(PERMISSION_EXECUTE)

        runOnProxy("cloud execute lobby /say hello world")

        val request = requested.single().execute
        assertEquals("lobby", request.target)
        assertEquals("say hello world", request.command)
        assertEquals("alice", request.issuer)
    }

    @Test
    fun `execute refuses a command longer than the operator carries before sending it`() {
        permissions = setOf(PERMISSION_EXECUTE)

        runOnProxy("cloud execute lobby " + "x".repeat(257))

        assertTrue(requested.isEmpty(), "an over-long command reached the operator")
        assertTrue(sent.single().contains("256"), sent.single())
    }

    @Test
    fun `execute without the network switch says so in the operator's words`() {
        permissions = setOf(PERMISSION_EXECUTE)
        runOnProxy("cloud execute lobby list")
        answer {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.REFUSED)
                .setMessage("execute is not enabled on this network"))
        }
        assertTrue(sent.single().contains("execute is not enabled on this network"), sent.single())
    }

    @Test
    fun `forcestop and execute each need their own node`() {
        permissions = setOf(PERMISSION_READ)
        assertFailsWith<CommandSyntaxException> { runOnProxy("cloud forcestop lobby-a") }
        assertFailsWith<CommandSyntaxException> { runOnProxy("cloud execute lobby-a list") }
    }

    @Test
    fun `holding only execute opens the root on a proxy`() {
        permissions = setOf(PERMISSION_EXECUTE)
        runOnProxy("cloud execute lobby-a list")
        assertEquals("lobby-a", requested.single().execute.target)
    }

    @Test
    fun `events alone shows the player's level, minimal by default`() {
        run("cloud events")

        assertTrue(plain(sent.single()).contains("minimal"), sent.single())
    }

    @Test
    fun `each level word sets that level, and on means minimal`() {
        val player = sourcePlayer!!
        for ((word, want) in listOf(
            "normal" to FeedLevel.NORMAL,
            "verbose" to FeedLevel.VERBOSE,
            "off" to FeedLevel.OFF,
            "minimal" to FeedLevel.MINIMAL,
            "off" to FeedLevel.OFF,
            "on" to FeedLevel.MINIMAL,
        )) {
            run("cloud events $word")
            assertEquals(want, levels.level(player), "after /cloud events $word")
        }
    }

    @Test
    fun `a level kept only in memory says a restart loses it`() {
        run("cloud events normal")

        val line = plain(sent.single())
        assertTrue(line.contains("normal") && line.contains("restart"), line)
    }

    @Test
    fun `a level LuckPerms keeps is saved there and not called temporary`() {
        val store = StandInStore()
        levels = FeedLevels(store)

        run("cloud events verbose")

        assertEquals("verbose", store.user[sourcePlayer!!])
        assertFalse(plain(sent.single()).contains("restart"), sent.single())
    }

    @Test
    fun `a save that fails is reported, not claimed`() {
        val store = StandInStore().apply { failWrites = true }
        levels = FeedLevels(store)

        run("cloud events normal")

        assertTrue(sent.single().startsWith("<red>✘</red> "), sent.single())
        assertTrue(sent.single().contains("read-only"), sent.single())
    }

    @Test
    fun `inherit drops the player's own level, and the group's counts again`() {
        val store = StandInStore()
        store.group[sourcePlayer!!] = "normal"
        levels = FeedLevels(store)
        run("cloud events verbose")
        sent.clear()

        run("cloud events inherit")

        assertEquals(null, store.user[sourcePlayer!!])
        assertEquals(FeedLevel.NORMAL, levels.level(sourcePlayer!!))
        assertTrue(plain(sent.single()).contains("inherited: normal"), sent.single())
    }

    @Test
    fun `an inherit that fails is reported, not claimed`() {
        val store = StandInStore()
        levels = FeedLevels(store)
        run("cloud events verbose")
        store.failWrites = true
        sent.clear()

        run("cloud events inherit")

        assertTrue(sent.single().startsWith("<red>✘</red> "), sent.single())
        assertEquals("verbose", store.user[sourcePlayer!!])
    }

    @Test
    fun `one player's level is not another's`() {
        val other = UUID.nameUUIDFromBytes("someone-else".toByteArray())
        run("cloud events off")

        assertEquals(FeedLevel.OFF, levels.level(sourcePlayer!!))
        assertEquals(FeedLevel.MINIMAL, levels.level(other))
    }

    @Test
    fun `the console is told it has no level rather than silently failing`() {
        sourcePlayer = null

        run("cloud events off")
        run("cloud events")

        assertEquals(2, sent.size, sent.toString())
        assertTrue(sent.all { it.contains("console") }, sent.toString())
    }

    @Test
    fun `an unknown level is an unknown command`() {
        assertFailsWith<CommandSyntaxException> { run("cloud events loud") }
    }

    @Test
    fun `events is invisible without its own permission`() {
        permissions = setOf(PERMISSION_READ)

        assertFailsWith<CommandSyntaxException> { run("cloud events off") }
    }

    @Test
    fun `holding only events still opens the root`() {
        permissions = setOf(PERMISSION_EVENTS)

        run("cloud events off")

        assertEquals(FeedLevel.OFF, levels.level(sourcePlayer!!))
    }

    @Test
    fun `a wrapped failure is unwrapped before it reaches chat`() {
        // MirrorApi delivers the cause directly, but an implementation that
        // derives its stage (thenApply, handle) delivers a CompletionException.
        val wrapping = object : SpawneryApi by api() {
            override fun retire(server: String): java.util.concurrent.CompletionStage<Void> {
                val failed = java.util.concurrent.CompletableFuture<Void>()
                failed.completeExceptionally(IllegalStateException("REFUSED: that server is already retiring"))
                return failed.thenApply { it }
            }
        }

        run("cloud retire lobby-a", wrapping)

        val line = sent.single()
        assertTrue(line.contains("already retiring"), "the operator's reason was lost: $line")
        assertFalse(line.contains("CompletionException"), "the future's wrapper reached chat: $line")
        assertFalse(line.contains("IllegalStateException"), "the exception class reached chat: $line")
    }

    @Test
    fun `retire is invisible without its own permission even to a reader`() {
        permissions = setOf(PERMISSION_READ)

        assertFailsWith<CommandSyntaxException> { run("cloud retire lobby-a") }
        assertTrue(requested.isEmpty(), "an unpermitted source reached the operator: $requested")
    }

    @Test
    fun `holding only retire still opens the root`() {
        permissions = setOf(PERMISSION_RETIRE)

        run("cloud retire lobby-a")

        assertEquals("lobby-a", requested.single().retire.server)
    }

    @Test
    fun `holding only retire still cannot read`() {
        permissions = setOf(PERMISSION_RETIRE)

        assertFailsWith<CommandSyntaxException> { run("cloud list") }
        assertTrue(sent.isEmpty(), "a source without the read permission was told something: $sent")
    }

    @Test
    fun `unretire asks the operator and says what it means`() {
        run("cloud unretire lobby-r", api(aNetworkWithProxies()))
        assertEquals("lobby-r", requested.single().unretire.server)
        assertTrue(sent.isEmpty(), "the command answered before the operator did: $sent")
        answer { setUnretire(UnretireResult.newBuilder().setServer("lobby-r")) }
        val line = sent.single()
        assertTrue(line.contains("lobby-r") && line.contains("takes joins again"), line)
    }

    @Test
    fun `unretire says why the operator refused`() {
        run("cloud unretire lobby-r", api(aNetworkWithProxies()))
        answer {
            setError(
                RequestError.newBuilder().setReason(RequestError.Reason.REFUSED)
                    .setMessage("that server is already stopping"),
            )
        }
        assertTrue(sent.single().contains("already stopping"), sent.single())
    }

    @Test
    fun `list shows a proxy group's proxies`() {
        run("cloud list", api(aNetworkWithProxies()))
        assertTrue(sent.any { it.contains("gateway-a") }, "$sent")
        assertTrue(sent.any { it.contains("gateway-b") && it.contains("draining") }, "$sent")
    }

    @Test
    fun `info answers for a proxy`() {
        run("cloud info gateway-b", api(aNetworkWithProxies()))
        assertTrue(sent.first().contains("gateway-b") && sent.first().contains("draining"), "$sent")
    }

    @Test
    fun `info says a held server is held`() {
        run("cloud info lobby-h", api(aNetworkWithProxies()))
        assertTrue(sent.any { it.contains("held") }, "$sent")
    }


    private fun statusAnswer(build: StatusResult.Builder.() -> Unit) =
        answer { setStatus(StatusResult.newBuilder().apply(build)) }

    private fun usage(cpuUsed: Long, cpuReq: Long, memUsed: Long, memReq: Long, pods: Int, measured: Int) =
        cloud.spawnery.agent.pb.ResourceUsage.newBuilder()
            .setCpuUsedMillicores(cpuUsed).setCpuRequestedMillicores(cpuReq).setCpuLimitMillicores(2 * cpuReq)
            .setMemoryUsedBytes(memUsed).setMemoryRequestedBytes(memReq).setMemoryLimitBytes(2 * memReq)
            .setPods(pods).setPodsMeasured(measured)

    @Test
    fun `status says why the operator refused`() {
        run("cloud status nowhere", api(aNetworkWithProxies()))
        answer {
            setError(
                RequestError.newBuilder().setReason(RequestError.Reason.NOT_FOUND)
                    .setMessage("no group, server or proxy by that name is on this network"),
            )
        }
        assertTrue(sent.single().contains("no group, server or proxy by that name"), sent.single())
    }

    @Test
    fun `status needs its own permission`() {
        permissions = setOf(PERMISSION_READ)
        assertFailsWith<CommandSyntaxException> { run("cloud status", api(aNetworkWithProxies())) }
    }

    @Test
    fun `status alone opens the cloud command`() {
        permissions = setOf(PERMISSION_STATUS)
        run("cloud status", api(aNetworkWithProxies()))
        assertEquals("", requested.single().status.target)
    }
    @Test
    fun `list opens with a heading and sorts groups into sections`() {
        run("cloud list", api(aNetworkWithProxies()))
        assertTrue(sent[0].contains("<bold>Network</bold>") && sent[0].contains("2 groups"), sent[0])
        val serverGroups = sent.indexOfFirst { it.contains("Server groups") }
        val proxyGroups = sent.indexOfFirst { it.contains("Proxy groups") }
        assertTrue(serverGroups in 1 until proxyGroups, "$sent")
        assertTrue(sent[serverGroups + 1].startsWith("   ") && sent[serverGroups + 1].contains("lobby"), "$sent")
        assertTrue(sent.any { it.startsWith("     ") && it.contains("gateway-b") && it.contains("draining") }, "$sent")
    }

    @Test
    fun `list of an empty network still says so`() {
        run("cloud list", api(NetworkState.getDefaultInstance()))
        assertTrue(sent.any { it.contains("no groups on this network yet") }, "$sent")
    }

    @Test
    fun `info of a server shows its node and a players bar`() {
        run("cloud info lobby-a", api(aNetworkWithNode("node-2")))
        assertTrue(sent[0].contains("<bold>lobby-a</bold>") && sent[0].contains("lobby"), sent[0])
        assertTrue(sent.any { it.contains("Node") && it.contains("node-2") }, "$sent")
        assertTrue(sent.any { it.contains("Players") && it.contains("|") && it.contains("12") }, "$sent")
    }

    @Test
    fun `info of an unscheduled server says so`() {
        run("cloud info lobby-a", api(aNetworkWithNode("")))
        assertTrue(sent.any { it.contains("Node") && it.contains("not scheduled") }, "$sent")
    }
    @Test
    fun `status shows resources with bars and groups in sections`() {
        run("cloud status", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            players = 12; servers = 9; proxies = 2
            total = usage(3100, 8000, 12L shl 30, 24L shl 30, 11, 11).build()
            addGroups(
                cloud.spawnery.agent.pb.GroupStatus.newBuilder().setName("arena").setKind(GroupState.Kind.EPHEMERAL)
                    .setPhase("Ready").setReplicas(2).setReadyReplicas(2).setPlayers(6).setLowestTps(17.8)
                    .setUsage(usage(1100, 2000, 3L shl 30, 4L shl 30, 2, 2)),
            )
            addGroups(
                cloud.spawnery.agent.pb.GroupStatus.newBuilder().setName("gateway").setKind(GroupState.Kind.PROXY)
                    .setPhase("Ready").setReplicas(2).setReadyReplicas(2).setPlayers(12)
                    .setUsage(usage(200, 400, 1L shl 29, 1L shl 30, 2, 2)),
            )
            other = usage(500, 400, 1L shl 30, 1L shl 30, 2, 2).build()
        }
        assertTrue(sent[0].contains("<bold>Network status</bold>") && plain(sent[0]).contains("12 players"), sent[0])
        assertTrue(sent[1].contains("Resources"), sent[1])
        val cpu = sent.single { it.contains("CPU") && it.contains("cores") }
        assertTrue(cpu.contains("|") && plain(cpu).contains("3.1 of 16.0") && plain(cpu).contains("8.0 requested"), cpu)
        val ram = sent.single { it.contains("RAM") && it.contains("GiB") && it.contains("requested") }
        assertTrue(plain(ram).contains("12.0 of 48.0"), ram)
        val serverSection = sent.indexOfFirst { it.contains("Server groups") }
        val proxySection = sent.indexOfFirst { it.contains("Proxy groups") }
        assertTrue(sent[serverSection + 1].contains("arena") && sent[serverSection + 1].contains("<yellow>17.8"), "$sent")
        assertTrue(sent[proxySection + 1].contains("gateway") && !sent[proxySection + 1].contains("TPS"), "$sent")
        assertTrue(sent.any { it.contains("Other pods") }, "$sent")
    }

    @Test
    fun `status says when usage is unavailable`() {
        run("cloud status", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = false
            total = usage(0, 8000, 0, 24L shl 30, 11, 0).build()
        }
        assertTrue(sent.any { it.contains("metrics API not answering") }, "$sent")
        val cpu = sent.single { it.contains("CPU") && it.contains("cores") }
        assertTrue(cpu.contains("–") && !cpu.contains("|"), "an unmeasured value got a bar: $cpu")
    }

    @Test
    fun `status says when nothing has a limit and measures against the request`() {
        run("cloud status", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(3100, 8000, 12L shl 30, 24L shl 30, 4, 4)
                .setCpuLimitMillicores(0).setCpuUnlimited(true).build()
        }
        val cpu = sent.single { it.contains("CPU") && it.contains("cores") }
        assertTrue(plain(cpu).contains("no limit") && cpu.contains("|"), cpu)
    }

    @Test
    fun `status says how many pods the usage covers`() {
        run("cloud status", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(3100, 8000, 12L shl 30, 24L shl 30, 9, 8).build()
        }
        assertTrue(sent.any { it.contains("8 of 9 pods") }, "$sent")
    }

    @Test
    fun `status of a server shows its node, bars and markers`() {
        run("cloud status lobby-r", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Retiring").setPlayers(3).setSlots(20).setTps(12.0).setMspt(80.0)
                    .setAgeSeconds(3 * 3600 + 20 * 60).setRetiring(true).setHeld(true).setNode("node-2")
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        assertTrue(sent[0].contains("<bold>lobby-r</bold>") && plain(sent[0]).contains("3h20m"), sent[0])
        assertTrue(sent.any { it.contains("Node") && it.contains("node-2") }, "$sent")
        val tps = sent.single { it.contains("TPS") }
        assertTrue(tps.contains("<red>") && plain(tps).contains("12.0") && plain(tps).contains("80.0"), tps)
        assertTrue(sent.any { plain(it).contains("Players") && plain(it).contains("3 / 20") }, "$sent")
        assertTrue(sent.any { it.contains("Marked") && it.contains("retiring") && it.contains("held") }, "$sent")
    }

    @Test
    fun `status shows a server without a reported TPS as missing`() {
        run("cloud status lobby-r", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Ready").setNode("node-2").setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        val tps = sent.single { it.contains("TPS") }
        assertTrue(tps.contains("–") && !tps.contains("|"), tps)
    }

    @Test
    fun `status of an unscheduled server says so`() {
        run("cloud status lobby-r", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(0, 0, 0, 0, 0, 0).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Pending").setUsage(usage(0, 0, 0, 0, 0, 0)),
            )
        }
        assertTrue(sent.any { it.contains("Node") && it.contains("not scheduled") }, "$sent")
        assertTrue(sent.none { it.contains("CPU") && it.contains("|") }, "an unscheduled server got a usage bar: $sent")
    }

    @Test
    fun `status of a group lists its members with their node`() {
        run("cloud status lobby", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addGroups(
                cloud.spawnery.agent.pb.GroupStatus.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL)
                    .setPhase("Ready").setReplicas(1).setReadyReplicas(1).setPlayers(3).setLowestTps(19.5)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Ready").setPlayers(3).setSlots(20).setTps(19.5).setNode("node-2")
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        assertTrue(sent[0].contains("<bold>lobby</bold>"), sent[0])
        val member = sent.single { it.contains("lobby-r") }
        assertTrue(member.startsWith("   ") && member.contains("node-2") && member.contains("<green>19.5"), member)
    }
    @Test
    fun `one-line answers say at a glance whether it worked`() {
        run("cloud retire lobby-a")
        answer { setRetire(RetireResult.newBuilder().setServer("lobby-a")) }
        assertTrue(sent.single().startsWith("<green>✔</green> "), sent.single())
        sent.clear(); requested.clear()

        run("cloud retire lobby-a")
        answer { setError(RequestError.newBuilder().setReason(RequestError.Reason.REFUSED).setMessage("already retiring")) }
        assertTrue(sent.single().startsWith("<red>✘</red> ") && sent.single().contains("already retiring"), sent.single())
        sent.clear(); requested.clear()

        run("cloud events off")
        assertTrue(sent.single().startsWith("<green>✔</green> "), sent.single())
    }

    @Test
    fun `status of a server says why usage is missing`() {
        run("cloud status lobby-r", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = false
            total = usage(0, 500, 0, 2L shl 30, 1, 0).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Ready").setNode("node-2").setUsage(usage(0, 500, 0, 2L shl 30, 1, 0)),
            )
        }
        assertTrue(sent.any { it.contains("metrics API not answering") }, "$sent")
    }

    @Test
    fun `status of a group shows each member's MSPT`() {
        run("cloud status lobby", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addGroups(
                cloud.spawnery.agent.pb.GroupStatus.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL)
                    .setPhase("Ready").setReplicas(1).setReadyReplicas(1).setPlayers(3).setLowestTps(19.5)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Ready").setPlayers(3).setSlots(20).setTps(19.5).setMspt(42.0).setNode("node-2")
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        val member = plain(sent.single { it.contains("lobby-r") })
        assertTrue(member.contains("MSPT 42.0"), member)
    }

    @Test
    fun `one of a thing is counted in the singular`() {
        run("cloud status", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            players = 1; servers = 1; proxies = 1
            total = usage(100, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addGroups(
                cloud.spawnery.agent.pb.GroupStatus.newBuilder().setName("arena").setKind(GroupState.Kind.EPHEMERAL)
                    .setPhase("Ready").setReplicas(1).setReadyReplicas(1).setPlayers(1)
                    .setUsage(usage(100, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        val heading = plain(sent[0])
        assertTrue(heading.contains("1 player ·") && heading.contains("1 server ·") && heading.contains("1 proxy"), heading)
        assertTrue(plain(sent.single { it.contains("arena") }).contains("1 player"), "$sent")
        assertFalse(sent.any { plain(it).contains("1 players") }, "$sent")
    }

    @Test
    fun `an on-demand group reads as words`() {
        run(
            "cloud list",
            api(
                NetworkState.newBuilder()
                    .addGroups(GroupState.newBuilder().setName("rooms").setKind(GroupState.Kind.ON_DEMAND))
                    .build(),
            ),
        )
        assertTrue(sent.any { plain(it).contains("(on-demand)") } && sent.none { it.contains("on_demand") }, "$sent")
    }

    @Test
    fun `info on a server shows playable seats beside the limit`() {
        run(
            "cloud info duels-a",
            api(
                NetworkState.newBuilder().addServers(
                    ServerState.newBuilder().setName("duels-a").setGroup("duels").setPhase("Ready")
                        .setPlayers(9).setSlots(100).setPlayableSlots(12).setRegistered(true),
                ).build(),
            ),
        )
        assertTrue(sent.any { plain(it).contains("Players") && plain(it).contains("9 / 12 · max 100") }, "$sent")
    }

    @Test
    fun `info on a group lists its servers with playable seats`() {
        run(
            "cloud info duels",
            api(
                NetworkState.newBuilder()
                    .addGroups(GroupState.newBuilder().setName("duels").setKind(GroupState.Kind.EPHEMERAL))
                    .addServers(
                        ServerState.newBuilder().setName("duels-a").setGroup("duels").setPhase("Ready")
                            .setPlayers(9).setSlots(100).setPlayableSlots(12).setRegistered(true),
                    ).build(),
            ),
        )
        assertTrue(sent.any { plain(it).contains("9/12 · max 100") }, "$sent")
    }

    @Test
    fun `status of a server with spectators shows a full bar and the limit`() {
        run("cloud status lobby-r", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Ready").setPlayers(14).setSlots(100).setPlayableSlots(12)
                    .setAgeSeconds(60).setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        val players = sent.first { plain(it).contains("Players") && plain(it).contains("max") }
        assertTrue(plain(players).contains("14 / 12 · max 100"), players)
        assertTrue(players.contains("<dark_gray></dark_gray>"), "the bar is not full: $players")
    }

    @Test
    fun `status of a match host shows its matches against its places`() {
        run("cloud status arena-a", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("arena-a").setGroup("arena")
                    .setPhase("Ready").setPlayers(3).setSlots(20).setMatches(1).setMatchPlaces(2)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        val matches = sent.single { plain(it).trimStart().startsWith("Matches") }
        assertTrue(plain(matches).contains("1 / 2") && matches.contains("|"), matches)
    }

    @Test
    fun `status of a server that hosts no matches shows none`() {
        run("cloud status lobby-r", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("lobby-r").setGroup("lobby")
                    .setPhase("Ready").setPlayers(3).setSlots(20)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        assertTrue(sent.none { plain(it).contains("Matches") }, "$sent")
    }

    @Test
    fun `status of a match group shows each member's matches`() {
        run("cloud status arena", api(aNetworkWithProxies()))
        statusAnswer {
            metricsAvailable = true
            total = usage(400, 500, 1L shl 30, 2L shl 30, 1, 1).build()
            addGroups(
                cloud.spawnery.agent.pb.GroupStatus.newBuilder().setName("arena").setKind(GroupState.Kind.EPHEMERAL)
                    .setPhase("Ready").setReplicas(1).setReadyReplicas(1).setPlayers(3)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("arena-a").setGroup("arena")
                    .setPhase("Ready").setPlayers(3).setSlots(20).setMatches(0).setMatchPlaces(2)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
            addInstances(
                cloud.spawnery.agent.pb.InstanceStatus.newBuilder().setName("arena-b").setGroup("arena")
                    .setPhase("Ready").setPlayers(3).setSlots(20)
                    .setUsage(usage(400, 500, 1L shl 30, 2L shl 30, 1, 1)),
            )
        }
        assertTrue(plain(sent.single { it.contains("arena-a") }).contains("matches 0/2"), "$sent")
        assertFalse(plain(sent.single { it.contains("arena-b") }).contains("matches"), "$sent")
    }

    @Test
    fun `match list shows every match with its game, state, server and players`() {
        val result = run("cloud match list", matchApi())

        assertEquals(2, result)
        assertTrue(requested.isEmpty(), "a list from the mirror asked the operator: $requested")
        assertTrue(plain(sent[0]).contains("2 matches"), sent[0])
        val line = plain(sent.single { plain(it).contains("skyduel-1") })
        for (part in listOf("skyduel", "open", "duels-a", "1 / 2 players")) {
            assertTrue(line.contains(part), "$part is missing: $line")
        }
        assertTrue(sent.any { plain(it).contains("tower-1") && plain(it).contains("running") }, "$sent")
    }

    @Test
    fun `match list of a game shows that game's matches only`() {
        run("cloud match list tower", matchApi())

        assertTrue(sent.any { plain(it).contains("tower-1") }, "$sent")
        assertTrue(sent.none { plain(it).contains("skyduel-1") }, "$sent")
    }

    @Test
    fun `match list of a game no group lists says so`() {
        val result = run("cloud match list chess", matchApi())

        assertEquals(0, result)
        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("no game named chess"), line)
    }

    @Test
    fun `match list needs only the read node`() {
        permissions = setOf(PERMISSION_READ)

        run("cloud match list", matchApi())

        assertTrue(sent.any { plain(it).contains("skyduel-1") }, "$sent")
    }

    @Test
    fun `match start asks for a match of the game and names it and its server`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match start tower", matchApi())

        val request = requested.single().startMatch
        assertEquals("tower", request.game)
        assertTrue(request.attributesMap.isEmpty(), "${request.attributesMap}")
        assertTrue(sent.isEmpty(), "the command answered before the operator did: $sent")

        answer {
            setStartMatch(
                StartMatchResult.newBuilder().setMatch(
                    MatchState.newBuilder().setId("e1d2c3b4").setName("tower-2").setGame("tower").setNumber(2)
                        .setServer("duels-b").setState(MatchState.State.STARTING).setMaxPlayers(8),
                ),
            )
        }

        val line = sent.single()
        assertTrue(line.startsWith("<green>✔</green> "), line)
        assertTrue(plain(line).contains("tower-2") && plain(line).contains("duels-b"), line)
    }

    @Test
    fun `match start says why the operator refused`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match start tower", matchApi())
        answer {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.REFUSED)
                .setMessage("tower has 4 matches, its maxMatches"))
        }

        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("tower has 4 matches, its maxMatches"), line)
    }

    @Test
    fun `match end sends the id of the match it names`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match end skyduel-1", matchApi())

        assertEquals(SKYDUEL_1, requested.single().endMatch.matchId)
        assertTrue(sent.isEmpty(), "the command answered before the operator did: $sent")

        answer { setEndMatch(EndMatchResult.getDefaultInstance()) }

        val line = sent.single()
        assertTrue(line.startsWith("<green>✔</green> ") && plain(line).contains("skyduel-1 has ended"), line)
    }

    @Test
    fun `match end takes an id as well`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match end $TOWER_1", matchApi())

        assertEquals(TOWER_1, requested.single().endMatch.matchId)
    }

    @Test
    fun `match end says why the operator could not end it`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match end skyduel-1", matchApi())
        answer {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.UNAVAILABLE)
                .setMessage("duels-a did not answer in time"))
        }

        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("could not end skyduel-1"), line)
        assertTrue(plain(line).contains("duels-a did not answer in time"), line)
    }

    @Test
    fun `match join seats the player in the match it names`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        run("cloud match join skyduel-1", matchApi())

        val request = requested.single().connect
        assertEquals(sourcePlayer.toString(), request.playerUuid)
        assertEquals(SKYDUEL_1, request.match)
        assertTrue(sent.isEmpty(), "the command answered before the operator did: $sent")

        answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }

        val line = sent.single()
        assertTrue(line.startsWith("<green>✔</green> "), line)
        assertTrue(plain(line).contains("skyduel-1") && plain(line).contains("duels-a"), line)
    }

    @Test
    fun `match join asks for the proxy's line and leaves it to a proxy that sends it`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        run("cloud match join skyduel-1", matchApi())

        assertTrue(requested.single().connect.confirm, "the join did not ask for the proxy's line")
        answer {
            setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1).setConfirming(true))
        }

        assertEquals(emptyList<String>(), sent, "the server spoke over the proxy's line")
    }

    @Test
    fun `match join leaves a confirming answer open for the next join`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        val tree = tree(matchApi())
        tree.execute("cloud match join skyduel-1", 0)
        answer {
            setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1).setConfirming(true))
        }
        now += 2_000

        tree.execute("cloud match join skyduel-1", 0)

        assertEquals(2, requested.size, "the second join waited on the first: $sent")
    }

    @Test
    fun `match send asks no proxy for a line`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match send skyduel-1 Alex", matchApi())

        assertFalse(requested.single().connect.confirm)
    }

    @Test
    fun `the proxy's lines read like the command's own`() {
        format = "<gray>PREFIX</gray> ${Feed.MESSAGE_TOKEN}"

        val arrived = joinArrivedLine(format, "skyduel-1")
        val failed = joinFailedLine(format, "skyduel-1", "duels-a")

        assertEquals("<gray>PREFIX</gray> <green>✔</green> ", arrived.substringBefore("<green>you"))
        assertEquals("PREFIX ✔ you are seated in skyduel-1", plain(arrived))
        assertEquals("PREFIX ✘ could not join skyduel-1: the move to duels-a did not happen", plain(failed))
        assertEquals(
            Feed.DEFAULT_FORMAT.replace(Feed.MESSAGE_TOKEN, Layout.ok("<green>you are seated in </green><aqua>skyduel-1</aqua>")),
            joinArrivedLine("", "skyduel-1"),
            "a blank format is an operator older than the field",
        )
    }

    @Test
    fun `match join of a game lets the operator pick and names the match it picked`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        run("cloud match join tower", matchApi())

        val request = requested.single().connect
        assertEquals("tower", request.game)
        assertEquals("", request.match)

        answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-b").setMatch(TOWER_1)) }

        assertTrue(plain(sent.single()).contains("tower-1"), sent.single())
    }

    @Test
    fun `match join on the server already says nobody is moved`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        run("cloud match join skyduel-1", matchApi())
        answer {
            setConnect(PbConnectResult.newBuilder().setAlreadyThere(true).setTarget("duels-a").setMatch(SKYDUEL_1))
        }

        val line = plain(sent.single())
        assertTrue(line.contains("skyduel-1") && line.contains("already on duels-a"), line)
    }

    @Test
    fun `match join says why it was refused`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        run("cloud match join skyduel-1", matchApi())
        answer {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.REFUSED).setMessage("that match is full"))
        }

        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("that match is full"), line)
    }

    @Test
    fun `match join from the console says only a player can join and asks nothing`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        sourcePlayer = null

        val result = run("cloud match join skyduel-1", matchApi())

        assertEquals(0, result)
        assertTrue(requested.isEmpty(), "the console's join reached the operator: $requested")
        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("only a player can join a match"), line)
    }

    private fun seated() = answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }

    @Test
    fun `a second join within two seconds asks nothing and says to wait`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        val tree = tree(matchApi())
        tree.execute("cloud match join skyduel-1", 0)
        seated()
        sent.clear()
        requested.clear()
        now += 1_999

        val result = tree.execute("cloud match join tower", 0)

        assertEquals(0, result)
        assertTrue(requested.isEmpty(), "a join inside the pause reached the operator: $requested")
        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("wait a moment before joining again"), line)
    }

    @Test
    fun `a join two seconds after the last goes out`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        val tree = tree(matchApi())
        tree.execute("cloud match join skyduel-1", 0)
        seated()
        requested.clear()
        now += 2_000

        tree.execute("cloud match join tower", 0)

        assertEquals("tower", requested.single().connect.game)
    }

    @Test
    fun `a join while the last is unanswered asks nothing, and the answer frees the next`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        val tree = tree(matchApi())
        tree.execute("cloud match join skyduel-1", 0)
        now += 5_000

        tree.execute("cloud match join tower", 0)

        assertEquals(1, requested.size, "$requested")
        assertTrue(plain(sent.single()).contains("wait a moment before joining again"), "$sent")

        seated()
        requested.clear()
        tree.execute("cloud match join tower", 0)

        assertEquals("tower", requested.single().connect.game)
    }

    @Test
    fun `one player's pause does not hold back another`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        val tree = tree(matchApi())
        tree.execute("cloud match join skyduel-1", 0)
        sourcePlayer = ALEX

        tree.execute("cloud match join skyduel-1", 0)

        assertEquals(2, requested.size, "$requested")
        assertEquals(ALEX.toString(), requested[1].connect.playerUuid)
    }

    @Test
    fun `match join of a word that names neither a match nor a game asks nothing`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)

        val result = run("cloud match join chess", matchApi())

        assertEquals(0, result)
        assertTrue(requested.isEmpty(), "an unknown word reached the operator: $requested")
        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("no match or game named chess on this network"), line)
    }

    @Test
    fun `match join with no games in the picture still sends the word as a game`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)

        run("cloud match join skyduel", matchApi(aNetwork()))

        assertEquals("skyduel", requested.single().connect.game)
    }

    @Test
    fun `match send with a name that is not online says so and asks nothing`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        val result = run("cloud match send skyduel-1 Herobrine", matchApi())

        assertEquals(0, result)
        assertTrue(requested.isEmpty(), "a player nobody found reached the operator: $requested")
        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("Herobrine is not online"), line)
    }

    @Test
    fun `match end of a name that matches nothing says so and asks nothing`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        val result = run("cloud match end skyduel-9", matchApi())

        assertEquals(0, result)
        assertTrue(requested.isEmpty(), "an unknown match reached the operator: $requested")
        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("no match named skyduel-9"), line)
    }

    @Test
    fun `match send to a match that matches nothing asks nothing`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match send skyduel-9 Alex", matchApi())

        assertTrue(requested.isEmpty(), "$requested")
        assertTrue(plain(sent.single()).contains("no match named skyduel-9"), sent.single())
    }

    @Test
    fun `match send seats each named player and answers once per name`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match send skyduel-1 alex STEVE Herobrine", matchApi())

        assertEquals(2, requested.size, "$requested")
        assertEquals(listOf(ALEX.toString(), STEVE.toString()), requested.map { it.connect.playerUuid })
        assertTrue(requested.all { it.connect.match == SKYDUEL_1 }, "$requested")
        assertTrue(plain(sent.single()).contains("Herobrine is not online"), "$sent")

        answerTo(requested[0]) {
            setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1))
        }
        answerTo(requested[1]) {
            setConnect(PbConnectResult.newBuilder().setAlreadyThere(true).setTarget("duels-a").setMatch(SKYDUEL_1))
        }

        assertEquals(3, sent.size, "$sent")
        val alex = sent[1]
        assertTrue(alex.startsWith("<green>✔</green> ") && plain(alex).contains("Alex is seated in skyduel-1"), alex)
        assertTrue(plain(alex).contains("on the way to duels-a"), alex)
        val steve = sent[2]
        assertTrue(steve.startsWith("<green>✔</green> ") && plain(steve).contains("Steve is seated in skyduel-1"), steve)
        assertTrue(plain(steve).contains("already on duels-a"), steve)
    }

    @Test
    fun `match send says a player the picture shows on the match's server is already there, though the move was ordered`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match send skyduel-1 Steve", matchApi())
        answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }

        val line = plain(sent.single())
        assertTrue(line.endsWith("Steve is seated in skyduel-1, already on duels-a"), line)
    }

    @Test
    fun `match join says a player the picture shows on the match's server is already there, though the move was ordered`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        sourcePlayer = STEVE

        run("cloud match join skyduel-1", matchApi())
        answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }

        val line = plain(sent.single())
        assertTrue(line.endsWith("you are seated in skyduel-1, already on duels-a"), line)
    }

    @Test
    fun `match join says a player is already there when the running side has them on the match's server, whatever the picture shows`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        sourcePlayer = ALEX
        serverOf = { if (it == ALEX) "duels-a" else null }

        run("cloud match join skyduel-1", matchApi())
        answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }

        val line = plain(sent.single())
        assertTrue(line.endsWith("you are seated in skyduel-1, already on duels-a"), line)
    }

    @Test
    fun `match join says a player is on the way when the running side has them elsewhere, though the picture shows the match's server`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)
        sourcePlayer = STEVE
        serverOf = { if (it == STEVE) "lobby-a" else null }

        run("cloud match join skyduel-1", matchApi())
        answer { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }

        val line = plain(sent.single())
        assertTrue(line.endsWith("you are seated in skyduel-1, on the way to duels-a"), line)
    }

    @Test
    fun `match send takes a player's server from the running side when it sees them, and from the picture when not`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        serverOf = { if (it == ALEX) "duels-a" else null }

        run("cloud match send skyduel-1 Alex Steve", matchApi())
        for (request in requested.toList()) {
            answerTo(request) { setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch(SKYDUEL_1)) }
        }

        val lines = sent.map(::plain)
        assertTrue(lines.any { it.endsWith("Alex is seated in skyduel-1, already on duels-a") }, "$lines")
        assertTrue(lines.any { it.endsWith("Steve is seated in skyduel-1, already on duels-a") }, "$lines")
    }

    @Test
    fun `match send says why the operator refused a player`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)
        run("cloud match send skyduel-1 Alex", matchApi())
        answer {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.REFUSED).setMessage("that match is full"))
        }

        val line = sent.single()
        assertTrue(line.startsWith("<red>✘</red> ") && plain(line).contains("could not send Alex"), line)
        assertTrue(plain(line).contains("that match is full"), line)
    }

    @Test
    fun `each match verb is visible with its node and invisible with the other two`() {
        val api = matchApi()
        val nodes = setOf(PERMISSION_READ, PERMISSION_MATCH_JOIN, PERMISSION_MATCH_MANAGE)
        for ((verb, node) in listOf(
            "list" to PERMISSION_READ,
            "join skyduel-1" to PERMISSION_MATCH_JOIN,
            "start tower" to PERMISSION_MATCH_MANAGE,
            "end skyduel-1" to PERMISSION_MATCH_MANAGE,
            "send skyduel-1 Alex" to PERMISSION_MATCH_MANAGE,
        )) {
            permissions = setOf(node)
            val before = sent.size + requested.size
            run("cloud match $verb", api)
            assertTrue(sent.size + requested.size > before, "$verb with $node did nothing")

            permissions = nodes - node
            val after = sent.size + requested.size
            assertFailsWith<CommandSyntaxException>("$verb without $node") { run("cloud match $verb", api) }
            assertEquals(after, sent.size + requested.size, "$verb without $node still acted: $sent $requested")
        }
    }

    @Test
    fun `holding only spawnery_cloud_match_join still opens the root`() {
        permissions = setOf(PERMISSION_MATCH_JOIN)

        run("cloud match join skyduel-1", matchApi())

        assertEquals(SKYDUEL_1, requested.single().connect.match)
        assertFailsWith<CommandSyntaxException> { run("cloud match list", matchApi()) }
    }

    @Test
    fun `holding only spawnery_cloud_match_manage still opens the root`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match end skyduel-1", matchApi())

        assertEquals(SKYDUEL_1, requested.single().endMatch.matchId)
        assertFailsWith<CommandSyntaxException> { run("cloud match list", matchApi()) }
        assertFailsWith<CommandSyntaxException> { run("cloud match join skyduel-1", matchApi()) }
    }

    private fun aCrowd(size: Int): NetworkState =
        aMatchNetwork().toBuilder().apply {
            for (n in 1..size) {
                addPlayers(
                    RosterEntry.newBuilder().setUuid(UUID.nameUUIDFromBytes("p$n".toByteArray()).toString())
                        .setName("p$n").setServer("lobby-a"),
                )
            }
        }.build()

    @Test
    fun `match send asks for at most eight names and says how many it left`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match send skyduel-1 " + (1..50).joinToString(" ") { "p$it" }, matchApi(aCrowd(50)))

        assertEquals(8, requested.size, "$requested")
        assertEquals(
            (1..8).map { UUID.nameUUIDFromBytes("p$it".toByteArray()).toString() },
            requested.map { it.connect.playerUuid },
        )
        val left = plain(sent.single())
        assertTrue(left.contains("42 names not sent") && left.contains("/cloud match send"), left)
    }

    @Test
    fun `match send of exactly eight names leaves none`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match send skyduel-1 " + (1..8).joinToString(" ") { "p$it" }, matchApi(aCrowd(8)))

        assertEquals(8, requested.size, "$requested")
        assertTrue(sent.isEmpty(), "$sent")
    }

    @Test
    fun `match send with nothing but spaces after the match asks nothing and says a name is missing`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        val result = run("cloud match send skyduel-1  ", matchApi())

        assertEquals(0, result)
        assertTrue(requested.isEmpty(), "$requested")
        assertEquals(1, sent.size, "want one line saying a name is missing: $sent")
        assertTrue(sent[0].startsWith("<red>✘</red> ") && plain(sent[0]).contains("name at least one player"), sent[0])
    }

    @Test
    fun `match send asks once for a name typed three ways`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE)

        run("cloud match send skyduel-1 Alex alex ALEX", matchApi())

        assertEquals(listOf(ALEX.toString()), requested.map { it.connect.playerUuid })
    }

    @Test
    fun `a seat that was neither ordered nor already there claims no move`() {
        permissions = setOf(PERMISSION_MATCH_MANAGE, PERMISSION_MATCH_JOIN)
        run("cloud match send skyduel-1 Alex", matchApi())
        answer { setConnect(PbConnectResult.newBuilder().setTarget("duels-a").setMatch(SKYDUEL_1)) }
        requested.clear()
        run("cloud match join skyduel-1", matchApi())
        answer { setConnect(PbConnectResult.newBuilder().setTarget("duels-a").setMatch(SKYDUEL_1)) }

        assertEquals(2, sent.size, "$sent")
        assertTrue(plain(sent[0]).endsWith("Alex is seated in skyduel-1"), sent[0])
        assertTrue(plain(sent[1]).endsWith("you are seated in skyduel-1"), sent[1])
    }
}

class CloudCompletionTest {
    private val adapter = object : SourceAdapter<Int> {
        override fun hasPermission(source: Int, permission: String): Boolean = true
        override fun send(source: Int, message: String) = Unit
        override fun playerId(source: Int): UUID? = null
    }

    private fun api(): SpawneryApi = MirrorApi(
        NetworkMirror().also {
            it.apply(
                NetworkState.newBuilder()
                    .addGroups(
                        GroupState.newBuilder().setName("lobby").setKind(GroupState.Kind.EPHEMERAL),
                    )
                    .addGroups(
                        GroupState.newBuilder().setName("bingo").setKind(GroupState.Kind.EPHEMERAL),
                    )
                    .addServers(
                        ServerState.newBuilder().setName("lobby-a").setGroup("lobby").setPhase("Ready"),
                    )
                    .addServers(
                        ServerState.newBuilder().setName("bingo-x").setGroup("bingo").setPhase("Ready"),
                    )
                    .build(),
            )
        },
        object : ProxySelf {
            override fun name(): String = "gateway-0"
            override fun group(): String = "gateway"
            override fun network(): String = "production"
        },
        CloudConnector(Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis)) { },
        CloudEvents(),
    )

    private fun completions(command: String): List<String> {
        val dispatcher = CommandDispatcher<Int>()
        dispatcher.register(cloudCommand(api(), adapter, FeedLevels(null), { Feed.MESSAGE_TOKEN }))
        return dispatcher.getCompletionSuggestions(dispatcher.parse(command, 0)).join().list.map { it.text }
    }

    @Test
    fun `status offers groups and servers`() {
        assertEquals(listOf("bingo", "bingo-x", "lobby", "lobby-a"), completions("cloud status ").sorted())
    }

    @Test
    fun `info offers servers and groups alike`() {
        assertEquals(listOf("bingo", "bingo-x", "lobby", "lobby-a"), completions("cloud info ").sorted())
    }

    @Test
    fun `retire offers servers and no group`() {
        val offered = completions("cloud retire ")
        assertEquals(listOf("bingo-x", "lobby-a"), offered.sorted())
    }

    @Test
    fun `scale offers groups and no server`() {
        assertEquals(listOf("bingo", "lobby"), completions("cloud scale ").sorted())
    }

    private fun proxyCompletions(command: String): List<String> {
        val dispatcher = CommandDispatcher<Int>()
        val connector = CloudConnector(Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis)) { }
        dispatcher.register(cloudCommand(api(), adapter, FeedLevels(null), { Feed.MESSAGE_TOKEN }, ProxyCommands(connector) { "x" }))
        return dispatcher.getCompletionSuggestions(dispatcher.parse(command, 0)).join().list.map { it.text }
    }

    @Test
    fun `forcestop offers servers and execute offers servers and groups`() {
        assertEquals(listOf("bingo-x", "lobby-a"), proxyCompletions("cloud forcestop ").sorted())
        assertEquals(listOf("bingo", "bingo-x", "lobby", "lobby-a"), proxyCompletions("cloud execute ").sorted())
    }

    @Test
    fun `what is already typed narrows the list`() {
        assertEquals(listOf("lobby", "lobby-a"), completions("cloud info lob").sorted())
    }

    @Test
    fun `case is ignored, because a name that came back empty reads as absent`() {
        assertEquals(listOf("lobby", "lobby-a"), completions("cloud info LOB").sorted())
    }

    @Test
    fun `a name nothing matches offers nothing rather than everything`() {
        assertEquals(emptyList(), completions("cloud info zzz"))
    }

    private fun matchSuggestions(command: String): List<com.mojang.brigadier.suggestion.Suggestion> {
        val mirror = NetworkMirror().also { it.apply(aMatchNetwork()) }
        val api = MirrorApi(
            mirror, aProxySelf,
            CloudConnector(Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis)) { },
            CloudEvents(),
        )
        val dispatcher = CommandDispatcher<Int>()
        dispatcher.register(cloudCommand(api, adapter, FeedLevels(null), { Feed.MESSAGE_TOKEN }, games = mirror::games))
        return dispatcher.getCompletionSuggestions(dispatcher.parse(command, 0)).join().list
    }

    private fun matchCompletions(command: String): List<String> = matchSuggestions(command).map { it.text }.sorted()

    @Test
    fun `match list and start offer games`() {
        assertEquals(listOf("skyduel", "tower"), matchCompletions("cloud match list "))
        assertEquals(listOf("skyduel", "tower"), matchCompletions("cloud match start "))
        assertEquals(listOf("tower"), matchCompletions("cloud match start TO"))
    }

    @Test
    fun `match join offers matches and games`() {
        assertEquals(listOf("skyduel", "skyduel-1", "tower", "tower-1"), matchCompletions("cloud match join "))
    }

    @Test
    fun `match end and the first word of send offer matches`() {
        assertEquals(listOf("skyduel-1", "tower-1"), matchCompletions("cloud match end "))
        assertEquals(listOf("skyduel-1", "tower-1"), matchCompletions("cloud match send "))
    }

    @Test
    fun `send offers online players for each further name, not those already given`() {
        assertEquals(listOf("Alex", "Steve"), matchCompletions("cloud match send skyduel-1 "))
        assertEquals(listOf("Steve"), matchCompletions("cloud match send skyduel-1 alex "))
        assertEquals(emptyList(), matchCompletions("cloud match send skyduel-1 alex steve "))

        val command = "cloud match send skyduel-1 Alex st"
        val second = matchSuggestions(command).single()
        assertEquals("Steve", second.text)
        assertEquals(command.length - 2, second.range.start, "the suggestion does not replace the last word alone")
    }
}
