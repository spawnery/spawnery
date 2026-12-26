package cloud.spawnery.agent

import cloud.spawnery.agent.api.ConnectResult
import cloud.spawnery.agent.api.Group
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.RestorePoint
import cloud.spawnery.agent.api.RestorePoints
import cloud.spawnery.agent.api.RestoredWorld
import cloud.spawnery.agent.api.ServerResources
import cloud.spawnery.agent.api.Target
import cloud.spawnery.agent.pb.AnnounceResult
import cloud.spawnery.agent.pb.CloudRequest
import cloud.spawnery.agent.pb.CloudResponse
import cloud.spawnery.agent.pb.ConnectRequest
import cloud.spawnery.agent.pb.ConnectResult as PbConnectResult
import cloud.spawnery.agent.pb.DeleteServerResult
import cloud.spawnery.agent.pb.EndMatchResult
import cloud.spawnery.agent.pb.ExecuteOutcome
import cloud.spawnery.agent.pb.ExecuteResult
import cloud.spawnery.agent.pb.ForceStopResult
import cloud.spawnery.agent.pb.GroupState
import cloud.spawnery.agent.pb.ListRestorePointsResult
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.RequestError
import cloud.spawnery.agent.pb.RestorePoint as PbRestorePoint
import cloud.spawnery.agent.pb.RestoreWorldResult
import cloud.spawnery.agent.pb.ScaleResult as PbScaleResult
import cloud.spawnery.agent.pb.StartMatchResult
import cloud.spawnery.agent.pb.StartResources
import cloud.spawnery.agent.pb.StartServerResult
import cloud.spawnery.agent.pb.StatusResult
import cloud.spawnery.agent.pb.StopServerResult
import java.time.Duration
import java.time.Instant
import java.util.Optional
import java.util.OptionalDouble
import java.util.UUID
import java.util.concurrent.CompletionException
import java.util.concurrent.ExecutionException
import java.util.concurrent.TimeUnit
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertTrue

/**
 * The operator forgets an announcement with the session that made it, so the
 * agent restates it on every new stream.
 */
class CloudConnectorTest {
    private val requested = mutableListOf<CloudRequest>()

    private fun connector() = CloudConnector(
        Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis),
    ) { request -> requested += request }

    private fun answer(connector: CloudConnector, build: CloudResponse.Builder.() -> Unit) =
        connector.answer(CloudResponse.newBuilder().setId(requested.last().id).apply(build).build())

    @Test
    fun `scale sends a scale request and reads the pin back`() {
        val connector = connector()
        val stage = connector.scale("lobby", 0, Duration.ofDays(2))

        assertEquals("lobby", requested.single().scale.group)
        assertEquals(0, requested.single().scale.replicas)
        assertEquals(172_800L, requested.single().scale.durationSeconds)
        answer(connector) { setScale(PbScaleResult.newBuilder().setReplicas(0).setExpiresAtUnix(1_800_000_000)) }

        val result = stage.toCompletableFuture().get(1, TimeUnit.SECONDS)
        assertEquals(0, result.replicas())
        assertEquals(java.time.Instant.ofEpochSecond(1_800_000_000), result.expiresAt())
    }

    @Test
    fun `reset is the stop-boost request`() {
        val connector = connector()
        val stage = connector.resetScale("lobby")
        assertEquals("lobby", requested.single().stopBoost.group)
        answer(connector) { setStopBoost(cloud.spawnery.agent.pb.StopBoostResult.newBuilder().setRemoved(2)) }
        assertEquals(2, stage.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `force-stop and execute carry who typed them`() {
        val connector = connector()
        val stopped = connector.forceStop("lobby-a", "alice")
        assertEquals("alice", requested.last().forceStop.issuer)
        answer(connector) { setForceStop(ForceStopResult.newBuilder().setServer("lobby-a")) }
        assertEquals("lobby-a", stopped.toCompletableFuture().get(1, TimeUnit.SECONDS))

        val ran = connector.execute("lobby", "list", "console")
        assertEquals("console", requested.last().execute.issuer)
        assertEquals("list", requested.last().execute.command)
        answer(connector) {
            setExecute(
                ExecuteResult.newBuilder()
                    .addOutcomes(ExecuteOutcome.newBuilder().setServer("lobby-a").setOk(true).addOutput("hi"))
                    .addOutcomes(ExecuteOutcome.newBuilder().setServer("lobby-b").setError("no answer within 8s")),
            )
        }
        assertEquals(
            listOf(ExecuteLine("lobby-a", true, listOf("hi"), ""), ExecuteLine("lobby-b", false, emptyList(), "no answer within 8s")),
            ran.toCompletableFuture().get(1, TimeUnit.SECONDS),
        )
    }

    @Test
    fun `a new stream is told again what this server said it was`() {
        val connector = connector()
        connector.announce("running", mapOf("map" to "arena"))
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertEquals("running", requested[0].announce.state)
        assertEquals("arena", requested[0].announce.attributesMap["map"])
    }

    @Test
    fun `the restated announcement is the newest one and not every one`() {
        val connector = connector()
        connector.announce("waiting", emptyMap())
        connector.announce("running", emptyMap())
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertEquals("running", requested[0].announce.state)
    }

    @Test
    fun `a new stream is told again that this server's door is shut`() {
        val connector = connector()
        connector.acceptJoins(false)
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertEquals(false, requested[0].acceptJoins.accept)
    }

    @Test
    fun `a door that was opened again is restated as open`() {
        val connector = connector()
        connector.acceptJoins(false)
        connector.acceptJoins(true)
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertEquals(true, requested[0].acceptJoins.accept)
    }

    @Test
    fun `the door reads as this server last set it`() {
        val connector = connector()
        assertTrue(connector.acceptsJoins(), "a server that never spoke about its door")

        connector.acceptJoins(false)
        assertEquals(false, connector.acceptsJoins())
        connector.acceptJoins(true)
        assertTrue(connector.acceptsJoins())
        connector.endRound()
        assertEquals(false, connector.acceptsJoins(), "a round that ended")
    }

    @Test
    fun `endRound closes the door and says the round is over`() {
        val connector = connector()

        connector.endRound()

        assertEquals(1, requested.size)
        assertEquals(false, requested[0].acceptJoins.accept)
        assertTrue(requested[0].acceptJoins.roundEnded)
    }

    @Test
    fun `a new stream is told again that this server's round has ended`() {
        // Unrestated, the server would be routed again and its pod recorded
        // as Failed rather than Finished.
        val connector = connector()
        connector.endRound()
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertEquals(false, requested[0].acceptJoins.accept)
        assertTrue(requested[0].acceptJoins.roundEnded)
    }

    @Test
    fun `a server that never spoke about its door says nothing about it`() {
        val connector = connector()
        connector.announce("running", emptyMap())
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertTrue(requested.none { it.hasAcceptJoins() })
    }

    @Test
    fun `a server that never announced says nothing on a new stream`() {
        val connector = connector()

        connector.onStreamChanged()

        assertTrue(requested.isEmpty())
    }

    @Test
    fun `a cleared description is restated as cleared`() {
        val connector = connector()
        connector.announce("running", mapOf("map" to "arena"))
        connector.announce("", emptyMap())
        requested.clear()

        connector.onStreamChanged()

        assertEquals(1, requested.size)
        assertEquals("", requested[0].announce.state)
        assertTrue(requested[0].announce.attributesMap.isEmpty())
    }

    @Test
    fun `an announcement that could not be sent is still what the next stream carries`() {
        val failing = CloudConnector(
            Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis),
        ) { throw IllegalStateException("this agent has no session to the operator") }
        // The failure reaches the caller's stage rather than this call.
        failing.announce("running", emptyMap())

        val sent = mutableListOf<CloudRequest>()
        val reconnected = CloudConnector(
            Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis),
        ) { request -> sent += request }
        reconnected.announce("running", emptyMap())
        sent.clear()
        reconnected.onStreamChanged()

        assertEquals(1, sent.size)
    }

    @Test
    fun `an announcement the operator already has in hand is not sent again`() {
        val connector = connector()
        val stages = List(5) { connector.announce("ingame", mapOf("map" to "arena")) }

        assertEquals(1, requested.size)
        answer(connector) { setAnnounce(AnnounceResult.getDefaultInstance()) }
        stages.forEach { it.toCompletableFuture().get(1, TimeUnit.SECONDS) }
    }

    @Test
    fun `an announcement the operator has answered is not sent again`() {
        val connector = connector()
        connector.announce("ingame", emptyMap())
        answer(connector) { setAnnounce(AnnounceResult.getDefaultInstance()) }

        val again = connector.announce("ingame", emptyMap())

        assertEquals(1, requested.size)
        again.toCompletableFuture().get(1, TimeUnit.SECONDS)
    }

    @Test
    fun `an announcement the operator refused is sent again when repeated`() {
        val connector = connector()
        connector.announce("ingame", emptyMap())
        answer(connector) {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.RATE_LIMITED))
        }

        connector.announce("ingame", emptyMap())

        assertEquals(2, requested.size)
    }

    @Test
    fun `a changed announcement is sent although the previous one is in flight`() {
        val connector = connector()
        connector.announce("ingame", mapOf("map" to "arena"))
        connector.announce("ingame", mapOf("map" to "desert"))

        assertEquals(2, requested.size)
        assertEquals("desert", requested[1].announce.attributesMap["map"])
    }

    @Test
    fun `an announcement made before a renewal is told to the new stream once`() {
        val connector = connector()
        connector.announce("ingame", emptyMap())
        answer(connector) { setAnnounce(AnnounceResult.getDefaultInstance()) }
        requested.clear()

        connector.onStreamChanged()
        connector.announce("ingame", emptyMap())

        assertEquals(1, requested.size)
    }

    @Test
    fun `one handed-out stage cannot settle another caller's`() {
        val connector = connector()
        val first = connector.announce("ingame", emptyMap())
        val second = connector.announce("ingame", emptyMap())

        first.toCompletableFuture().complete(null)

        assertFalse(second.toCompletableFuture().isDone)
    }

    @Test
    fun `a door the operator already has in hand is not shut again`() {
        val connector = connector()
        repeat(3) { connector.acceptJoins(false) }

        assertEquals(1, requested.size)
    }

    @Test
    fun `a request in flight across a new stream is completed by its answer`() {
        // The operator answers the pod, not the stream that asked.
        val connector = connector()
        val stage = connector.resetScale("lobby")
        val asked = requested.last().id

        connector.onStreamChanged()
        connector.answer(
            CloudResponse.newBuilder()
                .setId(asked)
                .setStopBoost(cloud.spawnery.agent.pb.StopBoostResult.newBuilder().setRemoved(1))
                .build(),
        )

        assertEquals(1, stage.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `a start is sent with the group and the key`() {
        val connector = connector()

        connector.startServer("private-servers", "c0ffee")

        assertEquals("private-servers", requested.single().startServer.group)
        assertEquals("c0ffee", requested.single().startServer.key)
    }

    @Test
    fun `a start with resources sends them`() {
        val connector = connector()

        connector.startServer("private-servers", "c0ffee", ServerResources(
            Optional.empty(), Optional.of("7Gi"), Optional.empty(), Optional.empty(), Optional.empty(),
        ))

        val sent = requested.single().startServer.resources
        assertEquals("7Gi", sent.memoryLimit)
        assertEquals("", sent.memoryRequest)
        assertEquals("", sent.cpuRequest)
        assertEquals("", sent.cpuLimit)
        assertEquals("", sent.heap)
    }

    @Test
    fun `a start without resources sends none`() {
        val connector = connector()

        connector.startServer("private-servers", "c0ffee")

        assertFalse(requested.single().startServer.hasResources())
    }

    @Test
    fun `a start with resources fails when the operator does not understand them`() {
        val connector = connector()
        val stage = connector.startServer("private-servers", "c0ffee", ServerResources(
            Optional.empty(), Optional.of("7Gi"), Optional.empty(), Optional.empty(), Optional.empty(),
        ))

        answer(connector) {
            setStartServer(StartServerResult.newBuilder().setServer("private-servers-c0ffee").setResourcesUnderstood(false))
        }

        val failure = assertFailsWith<ExecutionException> { stage.toCompletableFuture().get(1, TimeUnit.SECONDS) }
        val cause = failure.cause as IllegalStateException
        assertEquals(
            "the operator does not know per-start resources; the member runs with the group's values",
            cause.message,
        )
    }

    @Test
    fun `the failure of an operator that does not understand resources reaches handle unwrapped`() {
        val connector = connector()
        val stage = connector.startServer("private-servers", "c0ffee", ServerResources(
            Optional.empty(), Optional.empty(), Optional.empty(), Optional.empty(), Optional.of("5Gi"),
        ))

        var seen: Throwable? = null
        val handled = stage.handle { _, error -> seen = error; null }
        answer(connector) { setStartServer(StartServerResult.newBuilder().setServer("private-servers-c0ffee")) }

        handled.toCompletableFuture().get(1, TimeUnit.SECONDS)
        assertTrue(seen is IllegalStateException)
    }

    @Test
    fun `a start without resources does not look at whether the operator understood`() {
        val connector = connector()
        val stage = connector.startServer("private-servers", "c0ffee")

        answer(connector) { setStartServer(StartServerResult.newBuilder().setServer("private-servers-c0ffee")) }

        assertEquals("private-servers-c0ffee", stage.toCompletableFuture().get(1, TimeUnit.SECONDS).name())
    }

    @Test
    fun `an already running answer with other resources succeeds and carries them`() {
        val connector = connector()
        val stage = connector.startServer("private-servers", "c0ffee", ServerResources(
            Optional.empty(), Optional.of("7168Mi"), Optional.empty(), Optional.empty(), Optional.empty(),
        ))

        answer(connector) {
            setStartServer(
                StartServerResult.newBuilder().setServer("private-servers-c0ffee").setAlreadyRunning(true)
                    .setResourcesUnderstood(true)
                    .setResources(StartResources.newBuilder().setMemoryLimit("4Gi").setHeap("2Gi")),
            )
        }

        val started = stage.toCompletableFuture().get(1, TimeUnit.SECONDS)
        assertTrue(started.alreadyRunning())
        assertEquals(Optional.of("4Gi"), started.resources().memoryLimit())
        assertEquals(Optional.of("2Gi"), started.resources().heap())
        assertEquals(Optional.empty(), started.resources().cpuLimit())
    }

    @Test
    fun `a start answer without resources reads as NONE`() {
        val connector = connector()
        val stage = connector.startServer("private-servers", "c0ffee")

        answer(connector) { setStartServer(StartServerResult.newBuilder().setServer("private-servers-c0ffee")) }

        assertEquals(ServerResources.NONE, stage.toCompletableFuture().get(1, TimeUnit.SECONDS).resources())
    }

    @Test
    fun `a start answer completes with the composed name`() {
        val connector = connector()
        val future = connector.startServer("private-servers", "c0ffee")

        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.single().id)
                .setStartServer(
                    StartServerResult.newBuilder()
                        .setServer("private-servers-c0ffee")
                        .setAlreadyRunning(true),
                )
                .build(),
        )

        val started = future.toCompletableFuture().get(1, TimeUnit.SECONDS)
        assertEquals("private-servers-c0ffee", started.name())
        assertTrue(started.alreadyRunning())
    }

    @Test
    fun `a start that made the server says it was not already running`() {
        val connector = connector()
        val future = connector.startServer("private-servers", "c0ffee")

        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.single().id)
                .setStartServer(StartServerResult.newBuilder().setServer("private-servers-c0ffee"))
                .build(),
        )

        assertEquals(false, future.toCompletableFuture().get(1, TimeUnit.SECONDS).alreadyRunning())
    }

    @Test
    fun `a stop is sent with the server's name`() {
        val connector = connector()

        connector.stopServer("private-servers-c0ffee")

        assertEquals("private-servers-c0ffee", requested.single().stopServer.server)
    }

    @Test
    fun `a stop answer completes with no value`() {
        val connector = connector()
        val future = connector.stopServer("private-servers-c0ffee")

        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.single().id)
                .setStopServer(StopServerResult.newBuilder().setServer("private-servers-c0ffee"))
                .build(),
        )

        assertEquals(null, future.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `a delete is sent with the group and the key`() {
        val connector = connector()

        connector.deleteServer("private-servers", "c0ffee")

        val sent = requested.single().deleteServer
        assertEquals("private-servers", sent.group)
        assertEquals("c0ffee", sent.key)
    }

    @Test
    fun `a delete answer completes with no value`() {
        val connector = connector()
        val future = connector.deleteServer("private-servers", "c0ffee")

        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.single().id)
                .setDeleteServer(DeleteServerResult.newBuilder().setServer("private-servers-c0ffee").setWorld(true))
                .build(),
        )

        assertEquals(null, future.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `a refused start fails the stage with the reason and the operator's words`() {
        val connector = connector()
        val future = connector.startServer("lobby", "c0ffee")

        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.single().id)
                .setError(
                    RequestError.newBuilder()
                        .setReason(RequestError.Reason.REFUSED)
                        .setMessage("that group is at spec.maxInstances"),
                )
                .build(),
        )

        val failure = assertFailsWith<ExecutionException> { future.toCompletableFuture().get(1, TimeUnit.SECONDS) }
        assertTrue(failure.cause is IllegalStateException, "${failure.cause}")
        assertEquals("REFUSED: that group is at spec.maxInstances", failure.cause!!.message)
    }

    @Test
    fun `a refused stop fails the stage with the reason and the operator's words`() {
        val connector = connector()
        val future = connector.stopServer("lobby-a")

        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.single().id)
                .setError(
                    RequestError.newBuilder()
                        .setReason(RequestError.Reason.REFUSED)
                        .setMessage("that server is not a member of an on-demand group"),
                )
                .build(),
        )

        val failure = assertFailsWith<ExecutionException> { future.toCompletableFuture().get(1, TimeUnit.SECONDS) }
        assertTrue(failure.cause is IllegalStateException, "${failure.cause}")
        assertEquals(
            "REFUSED: that server is not a member of an on-demand group",
            failure.cause!!.message,
        )
    }

    // The shape SpawneryApi.startServer's Javadoc describes.
    private fun refusedStart(): java.util.concurrent.CompletionStage<cloud.spawnery.agent.api.StartedServer> {
        val connector = connector()
        val stage = connector.startServer("lobby", "c0ffee")
        connector.answer(
            CloudResponse.newBuilder()
                .setId(requested.last().id)
                .setError(
                    RequestError.newBuilder()
                        .setReason(RequestError.Reason.REFUSED)
                        .setMessage("that group is at spec.maxInstances"),
                )
                .build(),
        )
        return stage
    }

    @Test
    fun `handle, exceptionally and whenComplete on the stage itself see the bare exception`() {
        var byHandle: Throwable? = null
        var byExceptionally: Throwable? = null
        var byWhenComplete: Throwable? = null
        refusedStart().handle { _, failure -> byHandle = failure }
        refusedStart().exceptionally { failure -> byExceptionally = failure; null }
        refusedStart().whenComplete { _, failure -> byWhenComplete = failure }

        for (seen in listOf(byHandle, byExceptionally, byWhenComplete)) {
            assertTrue(seen is IllegalStateException, "$seen")
            assertEquals(null, seen.cause)
        }
    }

    // Tests the JDK rather than this code: it pins the getCause() advice in
    // SpawneryApi.startServer's Javadoc.
    @Test
    fun `a dependent stage sees the exception wrapped in a CompletionException`() {
        val seen = refusedStart()
            .thenApply { it.name() }
            .handle { _, failure -> failure }
            .toCompletableFuture().get(1, TimeUnit.SECONDS)

        assertTrue(seen is CompletionException, "$seen")
        assertTrue(seen.cause is IllegalStateException, "${seen.cause}")
    }

    @Test
    fun `status asks with the target and turns the answer into records`() {
        val connector = connector()
        val future = connector.status("lobby")
        assertEquals("lobby", requested.single().status.target)

        connector.answer(
            CloudResponse.newBuilder().setId(requested.single().id).setStatus(
                StatusResult.newBuilder()
                    .setMetricsAvailable(true)
                    .setTotal(pbUsage(cpuUsed = 400, pods = 2, measured = 1))
                    .addGroups(
                        cloud.spawnery.agent.pb.GroupStatus.newBuilder()
                            .setName("lobby").setKind(GroupState.Kind.EPHEMERAL).setPhase("Ready")
                            .setReplicas(2).setReadyReplicas(2).setPlayers(5).setLowestTps(16.5)
                            .setUsage(pbUsage(cpuUsed = 400, pods = 2, measured = 1)),
                    )
                    .addInstances(
                        cloud.spawnery.agent.pb.InstanceStatus.newBuilder()
                            .setName("lobby-a").setGroup("lobby").setPhase("Ready").setReady(true)
                            .setPlayers(2).setSlots(20).setTps(0.0).setMspt(0.0).setAgeSeconds(5400)
                            .setUsage(pbUsage(cpuUsed = 0, pods = 1, measured = 0)),
                    ),
            ).build(),
        )

        val status = future.toCompletableFuture().get(1, TimeUnit.SECONDS)
        assertTrue(status.metricsAvailable())
        assertEquals(1, status.total().podsMeasured())
        assertFalse(status.total().complete())
        val group = status.groups().single()
        assertEquals(Group.Kind.EPHEMERAL, group.kind())
        assertEquals(OptionalDouble.of(16.5), group.lowestTps())
        val instance = status.instances().single()
        assertEquals(OptionalDouble.empty(), instance.tps(), "0 on the wire is not a TPS of zero")
        assertEquals(OptionalDouble.empty(), instance.mspt())
        assertEquals(Duration.ofSeconds(5400), instance.age())
        assertFalse(instance.usage().measured())
        assertEquals(0, status.other().pods(), "an absent other is an empty usage, not null")
    }

    private fun pbUsage(cpuUsed: Long, pods: Int, measured: Int) =
        cloud.spawnery.agent.pb.ResourceUsage.newBuilder()
            .setCpuUsedMillicores(cpuUsed).setPods(pods).setPodsMeasured(measured).build()

    @Test
    fun `restore points are asked for by group and key and read back newest first`() {
        val connector = connector()
        val stage = connector.restorePoints("private-servers", "c0ffee")

        val sent = requested.single().listRestorePoints
        assertEquals("private-servers", sent.group)
        assertEquals("c0ffee", sent.key)
        answer(connector) {
            setListRestorePoints(
                ListRestorePointsResult.newBuilder()
                    .addPoints(PbRestorePoint.newBuilder().setGeneration(9).setTakenUnixMillis(1_791_460_800_000).setCurrent(true))
                    .addPoints(PbRestorePoint.newBuilder().setGeneration(7).setTakenUnixMillis(1_791_457_200_000)),
            )
        }

        assertEquals(
            RestorePoints(
                listOf(
                    RestorePoint(9, Instant.ofEpochMilli(1_791_460_800_000), true),
                    RestorePoint(7, Instant.ofEpochMilli(1_791_457_200_000), false),
                ),
                false,
            ),
            stage.toCompletableFuture().get(1, TimeUnit.SECONDS),
        )
    }

    @Test
    fun `a listing says whether the world is still settling`() {
        val connector = connector()
        val stage = connector.restorePoints("worlds", "c0ffee")
        answer(connector) {
            setListRestorePoints(
                ListRestorePointsResult.newBuilder()
                    .addPoints(PbRestorePoint.newBuilder().setGeneration(9).setTakenUnixMillis(1_791_460_800_000).setCurrent(true))
                    .setSettling(true),
            )
        }

        assertTrue(stage.toCompletableFuture().get(1, TimeUnit.SECONDS).settling())
    }

    @Test
    fun `a restore sends the generation and reads the new one back`() {
        val connector = connector()
        val stage = connector.restoreWorld("private-servers", "c0ffee", 7)

        val sent = requested.single().restoreWorld
        assertEquals("private-servers", sent.group)
        assertEquals("c0ffee", sent.key)
        assertEquals(7L, sent.generation)
        answer(connector) { setRestoreWorld(RestoreWorldResult.newBuilder().setGeneration(10).setRestoredFrom(7)) }

        assertEquals(RestoredWorld(10, 7), stage.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `a restore while the world is written fails with UNAVAILABLE and the operator's words`() {
        val connector = connector()
        val stage = connector.restoreWorld("private-servers", "c0ffee", 7)
        answer(connector) {
            setError(
                RequestError.newBuilder()
                    .setReason(RequestError.Reason.UNAVAILABLE)
                    .setMessage("that world is being written"),
            )
        }

        val failure = assertFailsWith<ExecutionException> { stage.toCompletableFuture().get(1, TimeUnit.SECONDS) }
        assertTrue(failure.cause is IllegalStateException, "${failure.cause}")
        assertEquals("UNAVAILABLE: that world is being written", failure.cause!!.message)
    }

    @Test
    fun `startMatch sends the game and attributes and completes with the placed match`() {
        val connector = connector()
        val stage = connector.startMatch("skyduel", mapOf("map" to "islands"))

        assertEquals("skyduel", requested.single().startMatch.game)
        assertEquals(mapOf("map" to "islands"), requested.single().startMatch.attributesMap)
        answer(connector) {
            setStartMatch(
                StartMatchResult.newBuilder().setMatch(
                    MatchState.newBuilder().setId("id-1").setName("skyduel-1").setGame("skyduel").setNumber(1)
                        .setServer("duels-a").setState(MatchState.State.STARTING).setMaxPlayers(4)
                        .putAttributes("map", "islands"),
                ),
            )
        }

        assertEquals(
            MatchInfo(
                "id-1", "skyduel-1", "skyduel", 1, "duels-a", MatchInfo.State.STARTING,
                emptyList(), 4, mapOf("map" to "islands"),
            ),
            stage.toCompletableFuture().get(1, TimeUnit.SECONDS),
        )
    }

    @Test
    fun `a refused start fails the stage with the operator's reason`() {
        val connector = connector()
        val stage = connector.startMatch("skyduel", emptyMap())
        answer(connector) {
            setError(
                RequestError.newBuilder()
                    .setReason(RequestError.Reason.UNAVAILABLE)
                    .setMessage("no server can take a match of skyduel now"),
            )
        }

        val failure = assertFailsWith<ExecutionException> { stage.toCompletableFuture().get(1, TimeUnit.SECONDS) }
        assertTrue(failure.cause is IllegalStateException, "${failure.cause}")
        assertEquals("UNAVAILABLE: no server can take a match of skyduel now", failure.cause!!.message)
    }

    @Test
    fun `endMatch completes on the operator's answer`() {
        val connector = connector()
        val stage = connector.endMatch("id-1").toCompletableFuture()

        assertEquals("id-1", requested.single().endMatch.matchId)
        assertFalse(stage.isDone)
        answer(connector) { setEndMatch(EndMatchResult.getDefaultInstance()) }

        assertEquals(null, stage.get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `connect to a match sends its id`() {
        connector().connect(UUID.randomUUID(), Target.match("id-1"))

        assertEquals(ConnectRequest.TargetCase.MATCH, requested.single().connect.targetCase)
        assertEquals("id-1", requested.single().connect.match)
    }

    private fun connectorWith(bypass: (UUID, String) -> Boolean) = CloudConnector(
        Requests(timeoutMillis = 1_000, clock = System::currentTimeMillis),
        bypass,
    ) { request -> requested += request }

    @Test
    fun `a match connect carries beyond seats when the bypass applies`() {
        val player = UUID.randomUUID()
        val asked = mutableListOf<Pair<UUID, String>>()
        connectorWith { id, match ->
            asked.add(id to match)
            true
        }.connect(player, Target.match("id-1"))
        connectorWith { _, _ -> false }.connect(player, Target.match("id-1"))

        assertEquals(listOf(player to "id-1"), asked)
        assertTrue(requested[0].connect.beyondSeats)
        assertFalse(requested[1].connect.beyondSeats)
    }

    @Test
    fun `a connect without a bypass function never carries beyond seats`() {
        connector().connect(UUID.randomUUID(), Target.match("id-1"))

        assertFalse(requested.single().connect.beyondSeats)
    }

    @Test
    fun `a game, server or group connect never asks the bypass`() {
        var asked = 0
        val connector = connectorWith { _, _ ->
            asked++
            true
        }
        connector.connect(UUID.randomUUID(), Target.game("skyduel"))
        connector.connect(UUID.randomUUID(), Target.server("duels-a"))
        connector.connect(UUID.randomUUID(), Target.group("duels"))

        assertEquals(0, asked)
        assertEquals(3, requested.size)
        assertTrue(requested.none { it.connect.beyondSeats })
    }

    @Test
    fun `a typed join carries it too`() {
        val player = UUID.randomUUID()
        connectorWith { id, match -> id == player && match == "id-1" }.join(player, Target.match("id-1"))

        assertTrue(requested.single().connect.beyondSeats)
        assertTrue(requested.single().connect.confirm)
    }

    @Test
    fun `connect to a game sends its name`() {
        connector().connect(UUID.randomUUID(), Target.game("skyduel"))

        assertEquals(ConnectRequest.TargetCase.GAME, requested.single().connect.targetCase)
        assertEquals("skyduel", requested.single().connect.game)
    }

    @Test
    fun `the answer carries the match the player was seated in`() {
        val connector = connector()
        val stage = connector.connect(UUID.randomUUID(), Target.game("skyduel"))
        answer(connector) {
            setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch("id-1"))
        }

        assertEquals(ConnectResult(true, false, "duels-a", "id-1"), stage.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `a plugin's connect asks no proxy to tell the player`() {
        val connector = connector()
        val stage = connector.connect(UUID.randomUUID(), Target.game("skyduel"))

        assertFalse(requested.single().connect.confirm)
        answer(connector) {
            setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch("id-1").setConfirming(true))
        }
        assertEquals(ConnectResult(true, false, "duels-a", "id-1"), stage.toCompletableFuture().get(1, TimeUnit.SECONDS))
    }

    @Test
    fun `a join asks the proxy to tell the player and says whether it will`() {
        val connector = connector()
        val stage = connector.join(UUID.randomUUID(), Target.match("id-1"))

        assertTrue(requested.single().connect.confirm)
        answer(connector) {
            setConnect(PbConnectResult.newBuilder().setOrdered(true).setTarget("duels-a").setMatch("id-1").setConfirming(true))
        }
        assertEquals(
            Joined(ConnectResult(true, false, "duels-a", "id-1"), confirming = true),
            stage.toCompletableFuture().get(1, TimeUnit.SECONDS),
        )
    }

    @Test
    fun `a refused connect fails with the operator's refusal, not a wrapper`() {
        val connector = connector()
        val stage = connector.connect(UUID.randomUUID(), Target.match("id-1"))
        answer(connector) {
            setError(RequestError.newBuilder().setReason(RequestError.Reason.REFUSED).setMessage("that match is full"))
        }

        var seen: Throwable? = null
        stage.whenComplete { _, failure -> seen = failure }
        assertTrue(seen is IllegalStateException && seen!!.message!!.contains("that match is full"), "$seen")
    }

    @Test
    fun `a restore outlasts the operator's one-minute restore and fails at its own deadline`() {
        var now = 0L
        val connector = CloudConnector(Requests(timeoutMillis = CloudConnector.TIMEOUT_MILLIS, clock = { now })) { }
        val status = connector.status("lobby").toCompletableFuture()
        val restore = connector.restoreWorld("private-servers", "c0ffee", 7).toCompletableFuture()
        val points = connector.restorePoints("private-servers", "c0ffee").toCompletableFuture()

        now = 60_001
        connector.expire()
        assertTrue(status.isCompletedExceptionally, "an ordinary request keeps the ten-second deadline")
        assertFalse(restore.isDone, "the restore expired while the operator may still be working on it")
        assertFalse(points.isDone, "the listing expired while the operator may still be working on it")

        now = 75_001
        connector.expire()
        for (stage in listOf(restore, points)) {
            val failure = assertFailsWith<ExecutionException> { stage.get(1, TimeUnit.SECONDS) }
            assertTrue(failure.cause is java.util.concurrent.TimeoutException, "${failure.cause}")
        }
    }
}
