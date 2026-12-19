package cloud.spawnery.agent.velocity

import com.velocitypowered.api.proxy.server.RegisteredServer
import java.util.UUID
import java.util.concurrent.CompletableFuture

/**
 * A [Players] fixture: a fixed roster whose [FakePlayer.currentServer] a test
 * can change mid-test. [moves] records every [PlayerRef.moveTo] as (username,
 * target server name), in order; [refused] the ones made while the player's
 * connection was in flight, which Velocity answers with CONNECTION_IN_PROGRESS
 * and drops; [told] every [PlayerRef.tell] as (username, line).
 */
class FakePlayers(private val roster: List<FakePlayer>) : Players {
    val moves = mutableListOf<Pair<String, String>>()
    val refused = mutableListOf<Pair<String, String>>()
    val told = mutableListOf<Pair<String, String>>()

    override fun all(): List<PlayerRef> = roster.map(::ref)

    /** The same object [all] builds, for a caller that already has a player. */
    fun ref(fake: FakePlayer): PlayerRef = object : PlayerRef {
        override val uuid: UUID get() = fake.uuid
        override val username: String get() = fake.username
        override val currentServer: String? get() = fake.currentServer

        // Defaults to currentServer; only an arriving player differs.
        override val attachedServer: String?
            get() {
                fake.readFailsWith?.let { throw it }
                return fake.attachedServer ?: fake.currentServer
            }

        override val session: Any
            get() {
                fake.beforeSessionRead?.also { fake.beforeSessionRead = null }?.invoke()
                return fake.session
            }

        override fun moveTo(target: RegisteredServer): CompletableFuture<Boolean> {
            fake.failWith?.let { throw it }
            if (attachedServer != currentServer) {
                refused += fake.username to target.serverInfo.name
                return CompletableFuture.completedFuture(false)
            }
            moves += fake.username to target.serverInfo.name
            return CompletableFuture.completedFuture(!fake.turnedAway)
        }

        override fun tell(message: String) {
            told += fake.username to message
        }
    }

    override fun count(): Int = roster.size
}

/**
 * One entry in a [FakePlayers] roster. [failWith], when set, is thrown by
 * [PlayerRef.moveTo] instead of recording a move; [turnedAway] records the
 * move and completes it as not arrived. A new [session] is a new login.
 */
class FakePlayer(
    val username: String,
    var currentServer: String? = null,
    var failWith: Throwable? = null,
    /** Where this player is heading; null means the same as currentServer. */
    var attachedServer: String? = null,
    var turnedAway: Boolean = false,
    var session: Any = Any(),
    /** Thrown by [PlayerRef.attachedServer], as a proxy in a bad state might. */
    var readFailsWith: Throwable? = null,
    /** Last, so a positional caller cannot bind a String into it. */
    val uuid: UUID = UUID.nameUUIDFromBytes(username.toByteArray()),
) {
    /** Runs once, at the next read of [PlayerRef.session], to put something between two steps of the code under test. */
    var beforeSessionRead: (() -> Unit)? = null
}
