package cloud.spawnery.agent

import cloud.spawnery.agent.api.AttachedWorld
import cloud.spawnery.agent.api.CloudPlayer
import cloud.spawnery.agent.api.Group
import cloud.spawnery.agent.api.BoostResult
import cloud.spawnery.agent.api.ConnectResult
import cloud.spawnery.agent.api.RestorePoints
import cloud.spawnery.agent.api.RestoredWorld
import cloud.spawnery.agent.api.ScaleResult
import cloud.spawnery.agent.api.ReadinessHold
import cloud.spawnery.agent.api.EventBus
import cloud.spawnery.agent.api.GameHosting
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.SwitchHold
import cloud.spawnery.agent.api.Self
import cloud.spawnery.agent.api.Target
import cloud.spawnery.agent.api.NetworkStatus
import cloud.spawnery.agent.api.ProxyInfo
import cloud.spawnery.agent.api.ServerInfo
import cloud.spawnery.agent.api.StartOptions
import cloud.spawnery.agent.api.StartedServer
import cloud.spawnery.agent.api.SpawneryApi
import java.util.Optional
import java.time.Duration
import java.util.UUID
import java.util.concurrent.CompletionStage
import java.util.function.Function

/** Shared by both platforms: nothing here may ask which side it is on. */
class MirrorApi(
    private val mirror: NetworkMirror,
    private val self: Self,
    private val connector: CloudConnector,
    private val events: CloudEvents,
    /** Null on a proxy. */
    private val readiness: ReadinessGate? = null,
    /** Null on a proxy. */
    private val playable: ((Int) -> Unit)? = null,
    /** Null on a server. */
    private val transfers: TransferView? = null,
    /** Null on a proxy. */
    private val hosting: MatchHosting? = null,
    /** Null on a proxy. */
    private val attach: ((String) -> CompletionStage<AttachedWorld>)? = null,
) : SpawneryApi {
    override fun self(): Self = self

    override fun groups(): List<Group> = mirror.groups()

    override fun group(name: String): Optional<Group> =
        Optional.ofNullable(mirror.groups().firstOrNull { it.name() == name })

    override fun servers(): List<ServerInfo> = mirror.servers()

    override fun server(name: String): Optional<ServerInfo> =
        Optional.ofNullable(mirror.servers().firstOrNull { it.name() == name })

    override fun proxies(): List<ProxyInfo> = mirror.proxies()

    override fun proxy(name: String): Optional<ProxyInfo> =
        Optional.ofNullable(mirror.proxies().firstOrNull { it.name() == name })

    override fun players(): List<CloudPlayer> = mirror.players()

    override fun player(id: UUID): Optional<CloudPlayer> =
        Optional.ofNullable(mirror.player(id))

    override fun matches(): List<MatchInfo> = mirror.matches()

    override fun match(id: String): Optional<MatchInfo> = Optional.ofNullable(mirror.match(id))

    override fun startMatch(game: String, attributes: Map<String, String>?): CompletionStage<MatchInfo> =
        connector.startMatch(game, attributes.orEmpty())

    override fun endMatch(id: String): CompletionStage<Void> =
        connector.endMatch(id)

    override fun hostGame(game: String, host: MatchHost): GameHosting = hosting().host(game, host)

    override fun holdSwitches(hold: Function<UUID, Duration>): SwitchHold = hosting().holdSwitches(hold)

    override fun matchOf(player: UUID): Optional<Match> = Optional.ofNullable(hosting().matchOf(player))

    override fun matchOfWorld(worldName: String): Optional<Match> =
        Optional.ofNullable(hosting().matchOfWorld(worldName))

    private fun hosting(): MatchHosting =
        hosting ?: throw UnsupportedOperationException("this is a proxy; a proxy hosts no match")

    override fun arrivedByTransfer(player: UUID): Boolean = transfers?.arrived(player) ?: false

    override fun leavingByTransfer(player: UUID): Boolean = transfers?.leaving(player) ?: false

    override fun connect(player: UUID, to: Target): CompletionStage<ConnectResult> =
        connector.connect(player, to)

    override fun retire(server: String): CompletionStage<Void> =
        connector.retire(server)

    override fun unretire(server: String): CompletionStage<Void> =
        connector.unretire(server)

    override fun status(): CompletionStage<NetworkStatus> = connector.status("")

    override fun status(target: String): CompletionStage<NetworkStatus> = connector.status(target)

    @Deprecated("use scale")
    override fun boost(group: String, replicas: Int, forHowLong: Duration?): CompletionStage<BoostResult> =
        connector.boost(group, replicas, forHowLong)

    override fun scale(group: String, replicas: Int, forHowLong: Duration?): CompletionStage<ScaleResult> =
        connector.scale(group, replicas, forHowLong)

    override fun resetScale(group: String): CompletionStage<Int> =
        connector.resetScale(group)

    override fun startServer(group: String, key: String): CompletionStage<StartedServer> =
        connector.startServer(group, key)

    override fun startServer(group: String, key: String, options: StartOptions): CompletionStage<StartedServer> =
        connector.startServer(group, key, options.resources())

    override fun stopServer(server: String): CompletionStage<Void> =
        connector.stopServer(server)

    override fun deleteServer(group: String, key: String): CompletionStage<Void> =
        connector.deleteServer(group, key)

    override fun restorePoints(group: String, key: String): CompletionStage<RestorePoints> =
        connector.restorePoints(group, key)

    override fun restoreWorld(group: String, key: String, generation: Long): CompletionStage<RestoredWorld> =
        connector.restoreWorld(group, key, generation)

    override fun attachWorld(key: String): CompletionStage<AttachedWorld> {
        val attach = attach ?: throw UnsupportedOperationException("this is a proxy; a proxy attaches no worlds")
        return attach(key)
    }

    override fun announce(state: String, attributes: Map<String, String>): CompletionStage<Void> =
        connector.announce(state, attributes)

    override fun acceptJoins(accept: Boolean): CompletionStage<Void> =
        connector.acceptJoins(accept)

    override fun endRound(): CompletionStage<Void> =
        connector.endRound()

    override fun holdReadiness(reason: String): ReadinessHold {
        val gate = readiness ?: throw UnsupportedOperationException(
            "this is a proxy; a proxy has no readiness to hold",
        )
        return gate.hold(reason)
    }

    override fun playableSlots(slots: Int) {
        val sink = playable ?: throw UnsupportedOperationException(
            "this is a proxy; a proxy has no seats a group is sized by",
        )
        require(slots >= 0) { "playable slots must not be negative, got $slots" }
        sink(slots)
    }

    @Deprecated("use resetScale")
    override fun stopBoosts(group: String): CompletionStage<Int> =
        connector.stopBoosts(group)

    override fun events(): EventBus = events
}

interface TransferView {
    fun arrived(player: UUID): Boolean

    fun leaving(player: UUID): Boolean
}
