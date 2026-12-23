package cloud.spawnery.agent

import cloud.spawnery.agent.api.BoostResult
import cloud.spawnery.agent.api.ConnectResult
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.StartedServer
import cloud.spawnery.agent.api.Target
import cloud.spawnery.agent.api.NetworkStatus
import cloud.spawnery.agent.api.RestorePoint
import cloud.spawnery.agent.api.RestorePoints
import cloud.spawnery.agent.api.RestoredWorld
import cloud.spawnery.agent.api.ScaleResult
import cloud.spawnery.agent.api.ServerResources
import cloud.spawnery.agent.pb.AcceptJoinsRequest
import cloud.spawnery.agent.pb.AnnounceRequest
import cloud.spawnery.agent.pb.BoostRequest
import cloud.spawnery.agent.pb.CloudRequest
import cloud.spawnery.agent.pb.CloudResponse
import cloud.spawnery.agent.pb.ConnectRequest
import cloud.spawnery.agent.pb.ConnectResult as PbConnectResult
import cloud.spawnery.agent.pb.DeleteServerRequest
import cloud.spawnery.agent.pb.EndMatchRequest
import cloud.spawnery.agent.pb.ExecuteRequest
import cloud.spawnery.agent.pb.ForceStopRequest
import cloud.spawnery.agent.pb.ListRestorePointsRequest
import cloud.spawnery.agent.pb.RequestError
import cloud.spawnery.agent.pb.RestoreWorldRequest
import cloud.spawnery.agent.pb.RetireRequest
import cloud.spawnery.agent.pb.ScaleRequest
import cloud.spawnery.agent.pb.StartMatchRequest
import cloud.spawnery.agent.pb.StartServerRequest
import cloud.spawnery.agent.pb.StartServerResult
import cloud.spawnery.agent.pb.StatusRequest
import cloud.spawnery.agent.pb.StopBoostRequest
import cloud.spawnery.agent.pb.StopServerRequest
import cloud.spawnery.agent.pb.UnretireRequest
import java.time.Duration
import java.time.Instant
import java.util.UUID
import java.util.concurrent.CompletableFuture
import java.util.concurrent.CompletionStage

/**
 * Shared between both platforms; [sendRequest] is the whole platform seam. It
 * takes a whole [CloudRequest] so the platforms never need to know which verbs
 * exist.
 */
class CloudConnector(
    private val requests: Requests,
    private val bypass: (UUID, String) -> Boolean = { _, _ -> false },
    private val sendRequest: (CloudRequest) -> Unit,
) {
    fun connect(player: UUID, to: Target): CompletionStage<ConnectResult> =
        askConnect(player, to, confirm = false).mapped(::toConnectResult)

    /**
     * A connect typed as `/cloud match join`: the operator may hand the line
     * telling the player where they are to the proxy that moves them.
     */
    fun join(player: UUID, to: Target): CompletionStage<Joined> =
        askConnect(player, to, confirm = true).mapped { Joined(toConnectResult(it), it.confirming) }

    private fun askConnect(player: UUID, to: Target, confirm: Boolean): CompletableFuture<PbConnectResult> =
        requests.start { id ->
            val request = ConnectRequest.newBuilder().setPlayerUuid(player.toString()).setConfirm(confirm)
            when (to) {
                is Target.Server -> request.setServer(to.name())
                is Target.Group -> request.setGroup(to.name())
                is Target.Match -> request.setMatch(to.id()).setBeyondSeats(bypass(player, to.id()))
                is Target.Game -> request.setGame(to.name())
            }
            sendRequest(CloudRequest.newBuilder().setId(id).setConnect(request).build())
        }

    private fun toConnectResult(result: PbConnectResult): ConnectResult =
        ConnectResult(result.ordered, result.alreadyThere, result.target, result.match)

    /** "Already retiring" fails rather than succeeding quietly; see the operator's RetireResult. */
    fun retire(server: String): CompletionStage<Void> =
        requests.start<Void> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setRetire(RetireRequest.newBuilder().setServer(server))
                    .build(),
            )
        }

    fun unretire(server: String): CompletionStage<Void> =
        requests.start<Void> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setUnretire(UnretireRequest.newBuilder().setServer(server))
                    .build(),
            )
        }

    fun status(target: String): CompletionStage<NetworkStatus> =
        requests.start<NetworkStatus> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setStatus(StatusRequest.newBuilder().setTarget(target))
                    .build(),
            )
        }

    /**
     * A duration, never an instant: the two sides do not share a clock. Null
     * sends zero, which the proto defines as "the operator decides".
     */
    fun boost(group: String, replicas: Int, forHowLong: Duration?): CompletionStage<BoostResult> =
        requests.start<BoostResult> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setBoost(
                        BoostRequest.newBuilder()
                            .setGroup(group)
                            .setReplicas(replicas)
                            .setDurationSeconds(forHowLong?.seconds ?: 0L),
                    )
                    .build(),
            )
        }

    /** The same duration rule as [boost]. */
    fun scale(group: String, replicas: Int, forHowLong: Duration?): CompletionStage<ScaleResult> =
        requests.start<ScaleResult> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setScale(
                        ScaleRequest.newBuilder()
                            .setGroup(group)
                            .setReplicas(replicas)
                            .setDurationSeconds(forHowLong?.seconds ?: 0L),
                    )
                    .build(),
            )
        }

    /** The operator's StopBoostRequest removes pins and boosts alike. */
    fun resetScale(group: String): CompletionStage<Int> = stopBoosts(group)

    fun forceStop(server: String, issuer: String): CompletionStage<String> =
        requests.start<String> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setForceStop(ForceStopRequest.newBuilder().setServer(server).setIssuer(issuer))
                    .build(),
            )
        }

    fun execute(target: String, command: String, issuer: String): CompletionStage<List<ExecuteLine>> =
        requests.start<List<ExecuteLine>> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setExecute(ExecuteRequest.newBuilder().setTarget(target).setCommand(command).setIssuer(issuer))
                    .build(),
            )
        }

    fun startServer(
        group: String,
        key: String,
        resources: ServerResources = ServerResources.NONE,
    ): CompletionStage<StartedServer> {
        val asked = toStartResources(resources)
        val answered = requests.start<StartServerResult> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setStartServer(
                        StartServerRequest.newBuilder()
                            .setGroup(group)
                            .setKey(key)
                            .apply { if (asked != null) setResources(asked) },
                    )
                    .build(),
            )
        }
        // Not thenApply: a failure raised there reaches handle() wrapped, and every other failure arrives bare.
        val started = CompletableFuture<StartedServer>()
        answered.whenComplete { result, failure ->
            when {
                failure != null -> started.completeExceptionally(failure)
                asked != null && !result.resourcesUnderstood -> started.completeExceptionally(
                    IllegalStateException(
                        "the operator does not know per-start resources; " +
                            "the member runs with the group's values",
                    ),
                )
                else -> started.complete(
                    StartedServer(result.server, result.alreadyRunning, toServerResources(result.resources)),
                )
            }
        }
        return started
    }

    /** Its world stays. */
    fun stopServer(server: String): CompletionStage<Void> =
        requests.start<Void> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setStopServer(StopServerRequest.newBuilder().setServer(server))
                    .build(),
            )
        }

    fun deleteServer(group: String, key: String): CompletionStage<Void> =
        requests.start<Void> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setDeleteServer(DeleteServerRequest.newBuilder().setGroup(group).setKey(key))
                    .build(),
            )
        }

    fun restorePoints(group: String, key: String): CompletionStage<RestorePoints> =
        requests.start<RestorePoints>(RESTORE_TIMEOUT_MILLIS) { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setListRestorePoints(ListRestorePointsRequest.newBuilder().setGroup(group).setKey(key))
                    .build(),
            )
        }

    fun restoreWorld(group: String, key: String, generation: Long): CompletionStage<RestoredWorld> =
        requests.start<RestoredWorld>(RESTORE_TIMEOUT_MILLIS) { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setRestoreWorld(
                        RestoreWorldRequest.newBuilder().setGroup(group).setKey(key).setGeneration(generation),
                    )
                    .build(),
            )
        }

    fun startMatch(game: String, attributes: Map<String, String>): CompletionStage<MatchInfo> =
        requests.start<MatchInfo> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setStartMatch(StartMatchRequest.newBuilder().setGame(game).putAllAttributes(attributes))
                    .build(),
            )
        }

    fun endMatch(id: String): CompletionStage<Void> =
        requests.start<Void> { requestId ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(requestId)
                    .setEndMatch(EndMatchRequest.newBuilder().setMatchId(id))
                    .build(),
            )
        }

    /**
     * What this server last said about itself, re-sent on every new stream:
     * the operator forgets it with the session that made it.
     *
     * The operator replaces rather than merges, so saying again what the
     * stream already carries changes nothing there and still spends one of
     * the pod's rate-limited requests.
     */
    private class Statement<M>(private val send: (M) -> CompletableFuture<Void>) {
        /** Null until something is said, which matches the operator's defaults for a new session. */
        private var latest: M? = null
        private var carried: Pair<M, CompletableFuture<Void>>? = null

        val said: M?
            @Synchronized get() = latest

        @Synchronized
        fun say(message: M): CompletionStage<Void> {
            // Remembered before sending: a failed send is still this server's intent.
            latest = message
            val held = carried
            if (held != null && held.first == message && !held.second.isCompletedExceptionally) {
                return handOut(held.second)
            }
            val sent = send(message)
            carried = message to sent
            return handOut(sent)
        }

        @Synchronized
        fun restate() {
            carried = null
            latest?.let { say(it) }
        }

        /** Each caller gets its own stage, so completing one settles nobody else's. */
        private fun handOut(stage: CompletableFuture<Void>): CompletableFuture<Void> {
            val own = CompletableFuture<Void>()
            stage.whenComplete { value, error ->
                if (error != null) own.completeExceptionally(error) else own.complete(value)
            }
            return own
        }
    }

    private val announcement = Statement<AnnounceRequest> { message ->
        requests.start { id -> sendRequest(CloudRequest.newBuilder().setId(id).setAnnounce(message).build()) }
    }

    /**
     * Held as the built message, not two flags, so a restatement cannot
     * recombine `accept` and `round_ended` into a pair never sent.
     */
    private val door = Statement<AcceptJoinsRequest> { message ->
        requests.start { id -> sendRequest(CloudRequest.newBuilder().setId(id).setAcceptJoins(message).build()) }
    }

    /** The operator replaces rather than merges, so anything left out is taken back. */
    fun announce(state: String, attributes: Map<String, String>): CompletionStage<Void> =
        announcement.say(AnnounceRequest.newBuilder().setState(state).putAllAttributes(attributes).build())

    /** Closing is not retiring: nobody is moved and it can be taken back. */
    fun acceptJoins(accept: Boolean): CompletionStage<Void> =
        door.say(AcceptJoinsRequest.newBuilder().setAccept(accept).build())

    /** The door as this server last set it, whether or not the operator has heard it yet. */
    fun acceptsJoins(): Boolean = door.said?.accept ?: true

    /**
     * A closed door and an ended round in one message: the operator ends the
     * round from the same field it deregisters on. See [SpawneryApi.endRound].
     */
    fun endRound(): CompletionStage<Void> =
        door.say(AcceptJoinsRequest.newBuilder().setAccept(false).setRoundEnded(true).build())

    fun stopBoosts(group: String): CompletionStage<Int> =
        requests.start<Int> { id ->
            sendRequest(
                CloudRequest.newBuilder()
                    .setId(id)
                    .setStopBoost(StopBoostRequest.newBuilder().setGroup(group))
                    .build(),
            )
        }

    /** An answer for an id nobody holds is dropped by [Requests]; a late answer is ordinary. */
    fun answer(response: CloudResponse) {
        when {
            response.hasError() -> requests.fail(response.id, asException(response.error))
            response.hasConnect() -> requests.complete(response.id, response.connect)
            response.hasRetire() -> requests.complete(response.id, null)
            response.hasUnretire() -> requests.complete(response.id, null)
            response.hasStatus() -> requests.complete(response.id, toNetworkStatus(response.status))
            response.hasBoost() -> requests.complete(
                response.id,
                BoostResult(
                    response.boost.replicas,
                    Instant.ofEpochSecond(response.boost.expiresAtUnix),
                ),
            )
            response.hasStartServer() -> requests.complete(response.id, response.startServer)
            response.hasStopServer() -> requests.complete(response.id, null)
            response.hasDeleteServer() -> requests.complete(response.id, null)
            response.hasListRestorePoints() -> requests.complete(
                response.id,
                RestorePoints(
                    response.listRestorePoints.pointsList.map {
                        RestorePoint(it.generation, Instant.ofEpochMilli(it.takenUnixMillis), it.current)
                    },
                    response.listRestorePoints.settling,
                ),
            )
            response.hasRestoreWorld() -> requests.complete(
                response.id,
                RestoredWorld(response.restoreWorld.generation, response.restoreWorld.restoredFrom),
            )
            response.hasStartMatch() -> requests.complete(response.id, toMatchInfo(response.startMatch.match))
            response.hasEndMatch() -> requests.complete(response.id, null)
            response.hasStopBoost() -> requests.complete(response.id, response.stopBoost.removed)
            response.hasAnnounce() -> requests.complete(response.id, null)
            response.hasAcceptJoins() -> requests.complete(response.id, null)
            response.hasScale() -> requests.complete(
                response.id,
                ScaleResult(response.scale.replicas, Instant.ofEpochSecond(response.scale.expiresAtUnix)),
            )
            response.hasForceStop() -> requests.complete(response.id, response.forceStop.server)
            response.hasExecute() -> requests.complete(
                response.id,
                response.execute.outcomesList.map { ExecuteLine(it.server, it.ok, it.outputList, it.error) },
            )
            // Failed rather than ignored, so the version skew has a name.
            else -> requests.fail(
                response.id,
                IllegalStateException("the operator answered with a result this agent does not know"),
            )
        }
    }

    /**
     * Requests in flight stay open: the operator answers on the new stream
     * what it received on the old one, and the rest run into their deadline.
     */
    fun onStreamChanged() {
        // Restated on the new stream: the operator forgets a session's
        // announcement and defaults to door open, round not ended.
        announcement.restate()
        door.restate()
    }

    fun expire() = requests.expire()

    private fun asException(error: RequestError): Throwable =
        IllegalStateException("${error.reason}: ${error.message}")

    companion object {
        const val TIMEOUT_MILLIS: Long = 10_000

        // The operator's one-minute restoreTimeout plus a margin for the way there and back.
        const val RESTORE_TIMEOUT_MILLIS: Long = 75_000
    }
}

/** @param confirming the proxy tells the player once they arrive, so the caller tells them nothing. */
data class Joined(val result: ConnectResult, val confirming: Boolean)

/** Not thenApply, which would wrap a failure in a CompletionException the caller has never seen before. */
internal fun <A, B> CompletableFuture<A>.mapped(transform: (A) -> B): CompletableFuture<B> {
    val out = CompletableFuture<B>()
    whenComplete { value, failure ->
        if (failure != null) {
            out.completeExceptionally(failure)
        } else {
            try {
                out.complete(transform(value))
            } catch (e: Exception) {
                out.completeExceptionally(e)
            }
        }
    }
    return out
}

fun dormantConnector(): CloudConnector =
    CloudConnector(Requests(timeoutMillis = 1, clock = { 0L })) { _ ->
        throw IllegalStateException("this agent has no session to the operator")
    }
