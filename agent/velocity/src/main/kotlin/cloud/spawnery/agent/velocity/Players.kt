package cloud.spawnery.agent.velocity

import com.velocitypowered.api.proxy.Player
import com.velocitypowered.proxy.connection.client.ConnectedPlayer
import com.velocitypowered.api.proxy.ProxyServer
import com.velocitypowered.api.proxy.server.RegisteredServer
import net.kyori.adventure.text.minimessage.MiniMessage
import java.util.UUID
import java.util.concurrent.CompletableFuture

/** One connected player, narrowed so [Router] and [Drain] test without a proxy. */
interface PlayerRef {
    /** What everything upstream keys on; a username can be changed and reused. */
    val uuid: UUID

    val username: String

    /** Read fresh on every call, never cached. */
    val currentServer: String?

    /**
     * The server this player is on **or on their way to**. A player
     * mid-handshake has no [currentServer], and the backend has not counted
     * them yet either.
     */
    val attachedServer: String?

    /** Equal only for the same login: a later login under the same [uuid] is another session. */
    val session: Any

    /**
     * Starts moving this player to [target]. The future completes with
     * whether the player got there; nothing has to wait for it.
     */
    fun moveTo(target: RegisteredServer): CompletableFuture<Boolean>

    /** Sends one MiniMessage line, which survives a server switch: the proxy holds the connection. */
    fun tell(message: String)
}

interface Players {
    fun all(): List<PlayerRef>

    fun count(): Int
}

class VelocityPlayers(private val proxy: ProxyServer) : Players {
    override fun all(): List<PlayerRef> = proxy.allPlayers.map(::VelocityPlayer)

    override fun count(): Int = proxy.playerCount
}

/**
 * [Drain] does not wait on the future [moveTo] returns: it runs on a gRPC
 * callback thread, and a failed move shows up on the next [Drain.run] anyway.
 */
internal class VelocityPlayer(private val player: Player) : PlayerRef {
    override val uuid: UUID
        get() = player.uniqueId

    override val username: String
        get() = player.username

    override val currentServer: String?
        get() = player.currentServer.map { it.server.serverInfo.name }.orElse(null)

    /**
     * `ConnectedPlayer.getConnectionInFlightOrConnectedServer()`, through a
     * cast to Velocity's implementation class: the API's [Player] has nothing
     * that answers "where is this player heading". `as?` degrades to
     * [currentServer].
     */
    override val attachedServer: String?
        get() {
            val internal = player as? ConnectedPlayer ?: return currentServer
            return internal.connectionInFlightOrConnectedServer?.serverInfo?.name ?: currentServer
        }

    override val session: Any
        get() = player

    override fun moveTo(target: RegisteredServer): CompletableFuture<Boolean> =
        player.createConnectionRequest(target).connectWithIndication()

    override fun tell(message: String) {
        player.sendMessage(MiniMessage.miniMessage().deserialize(message))
    }
}
