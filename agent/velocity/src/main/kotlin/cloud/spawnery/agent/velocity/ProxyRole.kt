package cloud.spawnery.agent.velocity

import cloud.spawnery.agent.JoinRule
import cloud.spawnery.agent.heapNow
import cloud.spawnery.agent.joinArrivedLine
import cloud.spawnery.agent.joinFailedLine
import cloud.spawnery.agent.AgentRole
import cloud.spawnery.agent.CloudConnector
import cloud.spawnery.agent.CloudEvents
import cloud.spawnery.agent.NetworkMirror
import cloud.spawnery.agent.Directive
import cloud.spawnery.agent.Feed
import cloud.spawnery.agent.pb.AgentServiceGrpc
import cloud.spawnery.agent.pb.BackendPlayers
import cloud.spawnery.agent.pb.PlayerRoster
import cloud.spawnery.agent.pb.RosterEntry
import cloud.spawnery.agent.pb.Hello
import cloud.spawnery.agent.pb.OperatorToProxy
import cloud.spawnery.agent.pb.PlayerCount
import cloud.spawnery.agent.pb.ProxyMessage
import cloud.spawnery.agent.velocity.voice.VoiceControl
import io.grpc.CallCredentials
import io.grpc.ManagedChannel
import com.velocitypowered.api.event.EventTask
import com.velocitypowered.api.event.player.KickedFromServerEvent
import com.velocitypowered.api.proxy.server.RegisteredServer
import io.grpc.stub.StreamObserver
import java.util.UUID
import cloud.spawnery.agent.pb.RegisteredServer as PbServer

/**
 * Velocity's half of the channel: what the proxy says, and what it does with
 * what the operator says back.
 *
 * Everything here runs on a gRPC callback thread, so every effect goes
 * through [ServerDirectory] or [Drain] and the player count is read out of
 * [ProxyState]. Two callback threads can be inside [onMessage] at once during
 * a make-before-break renewal.
 *
 * This agent never sends `Heartbeat`: the stream is its own liveness signal.
 */
class ProxyRole(
    private val state: ProxyState,
    private val directory: ServerDirectory,
    private val drain: Drain,
    /** The same instance [Drain] holds, so the report and the drain agree. */
    private val players: Players,
    /**
     * Reported once on the [hello], in milliseconds. Declared before the
     * lambdas so a positional caller cannot rebind a trailing lambda.
     */
    private val readTimeoutMillis: Int,
    private val onFirstSync: () -> Unit,
    /**
     * Called for every SetReady, except a `true` before the first FullSync,
     * which is recorded and not passed on. The operator re-sends its value on
     * every resync.
     */
    private val onSetReady: (Boolean) -> Unit,
    private val log: (String, Throwable?) -> Unit,
    private val mirror: NetworkMirror,
    private val connector: CloudConnector,
    private val feed: Feed,
    private val events: CloudEvents,
    private val voicePluginLoaded: Boolean = false,
    private val voice: VoiceControl? = null,
    private val serverVersion: String = "",
) : AgentRole<ProxyMessage, OperatorToProxy> {
    /**
     * Whether a `FullSync` has ever been applied, paired with the last
     * readiness the operator asserted (or null if it never has), read and
     * written as a pair.
     */
    private data class Latch(val synced: Boolean, val asserted: Boolean?)

    /** Guarded by [readiness]. */
    private var latch = Latch(synced = false, asserted = null)

    /**
     * Held across the [latch] update *and* the [onFirstSync]/[onSetReady] call
     * it decides. With only an atomic latch, two live streams could end with
     * `asserted = false` and the gate open.
     *
     * Lock order is `ProxyRole` then `ReadyGate`, never the reverse: neither
     * gate call reaches back into this class.
     */
    private val readiness = Any()

    override fun open(
        channel: ManagedChannel,
        credentials: CallCredentials,
        observer: StreamObserver<OperatorToProxy>,
    ): StreamObserver<ProxyMessage> =
        AgentServiceGrpc.newStub(channel).withCallCredentials(credentials).proxySession(observer)

    /**
     * `ready` is left unset: a proxy's readiness reaches the operator through
     * the kubelet's probe on [ReadyGate]'s port only.
     */
    override fun hello(version: String): ProxyMessage =
        ProxyMessage.newBuilder()
            .setHello(
                Hello.newBuilder()
                    .setVersion(version)
                    // Only the proxy knows its effective read timeout.
                    .setReadTimeoutMillis(readTimeoutMillis)
                    .setVoicePluginLoaded(voicePluginLoaded)
                    .setConfirmsMoves(true)
                    .setServerVersion(serverVersion),
            )
            .build()

    /**
     * `slots` is the configured player limit, never zero: the operator
     * discards any report where players exceed slots.
     */
    override fun playerCount(): ProxyMessage {
        val (heapUsed, heapMax) = heapNow()
        return ProxyMessage.newBuilder()
            .setPlayerCount(
                PlayerCount.newBuilder()
                    .setPlayers(state.players)
                    .setSlots(state.slots)
                    .setHeapUsedBytes(heapUsed)
                    .setHeapMaxBytes(heapMax),
            )
            .build()
    }

    /**
     * How many of this proxy's players are on, or on their way to, each
     * backend; only backends with at least one player.
     *
     * [PlayerRef.attachedServer] and not [PlayerRef.currentServer]: a player
     * mid-handshake has no current server and the backend has not counted
     * them either.
     *
     * A live snapshot rather than counting joins and leaves, which would drift.
     * Runs on the reporting timer, so it must not block.
     */
    override fun extraReports(): List<ProxyMessage> {
        // One read of the roster for both messages, so they agree.
        val snapshot = players.all()

        val counts = mutableMapOf<String, Int>()
        val roster = PlayerRoster.newBuilder()
        for (player in snapshot) {
            val attached = player.attachedServer
            if (attached != null) {
                counts[attached] = (counts[attached] ?: 0) + 1
            }
            // Everyone, including a player attached to nothing.
            roster.addPlayers(
                RosterEntry.newBuilder()
                    .setUuid(player.uuid.toString())
                    .setName(player.username)
                    .setServer(attached ?: ""),
            )
        }

        return listOfNotNull(
            ProxyMessage.newBuilder()
                .setBackendPlayers(BackendPlayers.newBuilder().putAllPlayers(counts))
                .build(),
            ProxyMessage.newBuilder()
                .setPlayerRoster(roster)
                .build(),
            voice?.report(),
        )
    }

    /**
     * Applies one operator message, and cannot throw: an exception would end
     * the stream, and the reconnect's FullSync would carry the same bad entry.
     */
    override fun onMessage(message: OperatorToProxy): Directive =
        runCatching { apply(message) }.getOrElse { error ->
            log("spawnery: failed to apply a ${message.messageCase} message from the operator", error)
            Directive.None
        }

    private fun apply(message: OperatorToProxy): Directive =
        when (message.messageCase) {
            OperatorToProxy.MessageCase.FULL_SYNC -> {
                directory.apply(message.fullSync.serversList.map(::backend))
                // Behind the apply: a sync that threw half-way says nothing,
                // and keeping the old drain set is the safe direction.
                drain.resynced()
                // After the apply, so a failed sync does not claim the latch.
                // Read, claim and gate call are one critical section; see
                // [readiness].
                synchronized(readiness) {
                    val previous = latch
                    latch = previous.copy(synced = true)
                    if (!previous.synced && previous.asserted != false) onFirstSync()
                }
                Directive.None
            }

            // Not a sync, so it does not open the gate.
            OperatorToProxy.MessageCase.REGISTER_SERVER -> {
                directory.add(backend(message.registerServer.server))
                Directive.None
            }

            OperatorToProxy.MessageCase.UNREGISTER_SERVER -> {
                directory.remove(message.unregisterServer.name)
                Directive.None
            }

            OperatorToProxy.MessageCase.DRAIN_PLAYERS -> {
                drain.run(message.drainPlayers.fromServer, message.drainPlayers.toGroupsList)
                Directive.None
            }

            // Broadcast to every proxy; only the one holding the player acts.
            OperatorToProxy.MessageCase.MOVE_PLAYER -> {
                val order = message.movePlayer
                move(order.playerUuid, order.targetServer, order.confirmation.matchName.takeIf { order.hasConfirmation() })
                Directive.None
            }

            OperatorToProxy.MessageCase.SET_READY -> {
                // Remembered as well as applied: the first FullSync must not
                // open a gate the operator has already closed.
                //
                // Recorded first, so a throwing `ReadyGate.close()` leaves the
                // latch saying not-ready.
                //
                // `ready` reaches the gate only once a FullSync has applied,
                // because readiness means routable; `!ready` always does.
                val ready = message.setReady.ready
                synchronized(readiness) {
                    val previous = latch
                    latch = previous.copy(asserted = ready)
                    if (!ready || previous.synced) onSetReady(ready)
                }
                Directive.None
            }

            OperatorToProxy.MessageCase.REPORT_INTERVAL ->
                Directive.Report(message.reportInterval.seconds)

            OperatorToProxy.MessageCase.SESSION_DEADLINE ->
                Directive.Deadline(
                    message.sessionDeadline.renewAfterSeconds,
                    message.sessionDeadline.hardDeadlineSeconds,
                )

            OperatorToProxy.MessageCase.CLOUD_RESPONSE -> {
                connector.answer(message.cloudResponse)
                Directive.None
            }
            OperatorToProxy.MessageCase.CLOUD_EVENT -> {
                // Buffered: the window that collapses events closes on the
                // proxy's own timer.
                feed.onEvent(message.cloudEvent)
                events.publish(message.cloudEvent)
                Directive.None
            }
            OperatorToProxy.MessageCase.NETWORK_STATE -> {
                mirror.apply(message.networkState)
                Directive.None
            }
            OperatorToProxy.MessageCase.VOICE_CONFIG -> {
                voice?.apply(message.voiceConfig)
                Directive.None
            }
            // Including MESSAGE_NOT_SET, for a newer operator.
            else -> Directive.None
        }

    /**
     * [seat] is the match a confirmed move tells the player about, null for any
     * other move; [order] is the number [latest] knows the move by.
     */
    private class Held(val session: Any, val order: Long, val target: String, val seat: String?)

    /**
     * Moves that met a connection of their player's still in flight, which
     * Velocity refuses as CONNECTION_IN_PROGRESS without trying again; [landed]
     * makes them. At most one per player, the latest, and only for the login
     * it was ordered in. Guarded by itself.
     */
    private val held = HashMap<UUID, Held>()

    private class Awaited(val session: Any, val target: String, val seat: String)

    /**
     * Confirmed moves under way, told by [landed] once their player is on the
     * target. Any later move for the player replaces its entry. Guarded by
     * [held].
     */
    private val awaited = HashMap<UUID, Awaited>()

    /**
     * The number of the last move ordered for each player. A held move taken
     * out of [held] is made outside the lock, and an order that arrives in
     * between must win over it. Guarded by [held], like [orders].
     */
    private val latest = HashMap<UUID, Latest>()

    private class Latest(val session: Any, val order: Long)

    private var orders = 0L

    private fun move(playerUuid: String, targetServer: String, seat: String?) {
        val player = players.all().firstOrNull { it.uuid.toString() == playerUuid } ?: return
        val order = synchronized(held) { (++orders).also { latest[player.uuid] = Latest(player.session, it) } }
        move(player, order, targetServer, seat)
    }

    /**
     * Reports whether a connection was started. Does nothing once a later
     * order for the player has arrived; everything it decides, it decides in
     * one hold of the lock, so no later order can come in between.
     */
    private fun move(player: PlayerRef, order: Long, targetServer: String, seat: String?): Boolean {
        val there: Boolean
        val target: RegisteredServer?
        val awaiting: Awaited?
        synchronized(held) {
            if (latest[player.uuid]?.order != order) return false
            held.remove(player.uuid)
            awaited.remove(player.uuid)
            if (player.attachedServer != player.currentServer) {
                held[player.uuid] = Held(player.session, order, targetServer, seat)
                return false
            }
            there = player.currentServer.equals(targetServer, ignoreCase = true)
            target = if (there) null else directory.server(targetServer)
            awaiting = seat?.takeIf { target != null }?.let { Awaited(player.session, targetServer, it) }
            if (awaiting != null) awaited[player.uuid] = awaiting
        }
        if (there) {
            if (seat != null) player.tell(joinArrivedLine(mirror.feedFormat(), seat))
            return false
        }
        if (target == null) {
            log("spawnery: the operator asked to move '${player.username}' to '$targetServer', which this proxy does not route to", null)
            if (seat != null) player.tell(joinFailedLine(mirror.feedFormat(), seat, targetServer))
            return false
        }
        try {
            player.moveTo(target).whenComplete { arrived, error ->
                if (arrived != true) {
                    log(
                        "spawnery: the move of '${player.username}' to '$targetServer' the operator ordered " +
                            "did not happen (refused by the proxy, cancelled by a plugin, or turned away by the server)",
                        error,
                    )
                    failed(player, awaiting)
                }
            }
        } catch (e: Exception) {
            log("spawnery: failed to move '${player.username}' to '$targetServer' as the operator ordered", e)
            failed(player, awaiting)
            return false
        }
        return true
    }

    /** Tells the player only while [awaiting] is still the move awaited for them. */
    private fun failed(player: PlayerRef, awaiting: Awaited?) {
        if (awaiting == null) return
        val current = synchronized(held) { awaited.remove(player.uuid, awaiting) }
        if (current) player.tell(joinFailedLine(mirror.feedFormat(), awaiting.seat, awaiting.target))
    }

    /** Reports whether a held move started a connection. */
    private fun makeHeld(player: PlayerRef): Boolean {
        val move = synchronized(held) { held.remove(player.uuid) } ?: return false
        if (move.session != player.session) return false
        return move(player, move.order, move.target, move.seat)
    }

    private fun arrived(player: PlayerRef) {
        val seat = synchronized(held) {
            val move = awaited[player.uuid] ?: return
            if (move.session != player.session || !player.currentServer.equals(move.target, ignoreCase = true)) return
            awaited.remove(player.uuid)
            move.seat
        }
        player.tell(joinArrivedLine(mirror.feedFormat(), seat))
    }

    /**
     * Tells the player a confirmed move has landed, then makes the move held
     * for them, or else hands the arrival to the drain: Velocity would refuse
     * the second of two requests in a row.
     * Called for every arrival, from `ServerPostConnectEvent`, which Velocity
     * fires only after it has cleared the in-flight connection: a [move] that
     * saw it in flight has stored its target by then.
     */
    fun landed(player: PlayerRef) {
        arrived(player)
        if (!makeHeld(player)) drain.landed(player)
    }

    /**
     * A kick during a connect that ends in [KickedFromServerEvent.Notify]
     * leaves the player on their server, so a held move goes, from the task
     * returned here. Any other result ends in a redirect, which lands and
     * makes the move, or in a disconnect, which forgets it.
     *
     * The task resumes the event before it moves the player. Run by the
     * event's last handler, that completes the event, which queues Velocity's
     * own handling of the kick on the player's event loop; that handling
     * clears the in-flight connection, and must not come after the one the
     * move starts.
     */
    fun kicked(player: PlayerRef, duringServerConnect: Boolean, result: KickedFromServerEvent.ServerKickResult): EventTask? {
        if (!duringServerConnect || result !is KickedFromServerEvent.Notify) return null
        return EventTask.withContinuation { continuation ->
            continuation.resume()
            try {
                makeHeld(player)
            } catch (e: Exception) {
                log("spawnery: failed to make the move held for '${player.username}' after a failed connect", e)
            }
        }
    }

    /**
     * Forgets the moves of [player]'s login only: Velocity also fires a
     * disconnect for a second login it refused under the same UUID.
     */
    fun forgetMove(player: PlayerRef) {
        val session = player.session
        synchronized(held) {
            if (held[player.uuid]?.session == session) held.remove(player.uuid)
            if (awaited[player.uuid]?.session == session) awaited.remove(player.uuid)
            if (latest[player.uuid]?.session == session) latest.remove(player.uuid)
        }
    }

    /**
     * The address is passed through raw; [ServerDirectory] decides what an
     * unparsable one means.
     */
    private fun backend(server: PbServer): Backend =
        Backend(
            name = server.name,
            address = server.address,
            group = server.group,
            joinRule = server.joinRule.takeIf { server.hasJoinRule() && it.node.isNotEmpty() }
                ?.let { JoinRule(it.node, it.denyOnly) },
            ruleCarried = server.hasJoinRule(),
        )
}
