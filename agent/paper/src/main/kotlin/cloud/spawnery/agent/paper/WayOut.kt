package cloud.spawnery.agent.paper

import cloud.spawnery.agent.api.ServerInfo
import net.kyori.adventure.text.Component
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/**
 * How a player without a seat leaves a match host: by a kick, which the
 * Velocity agent's rescue turns into a move to the proxy's fallback groups.
 * This server kicks [GRACE_MILLIS] after it first sees the player without a
 * seat when its network picture shows room in a group some proxy falls back
 * to, and otherwise once room appears, at the latest after [WAIT_MILLIS]. The
 * picture names the groups of every proxy group, not of the proxy the player
 * is on; from an operator that sends none, room in any group counts.
 *
 * [check] runs on each player's own region, so on several threads at once.
 */
class WayOut(private val clockMillis: () -> Long) {
    private val unseatedSince = ConcurrentHashMap<UUID, Long>()

    @Volatile
    private var stopped = false

    /** True: kick [player] now. */
    fun check(player: UUID, seated: Boolean, somewhereToGo: Boolean): Boolean {
        if (stopped) return false
        if (seated) {
            unseatedSince.remove(player)
            return false
        }
        val now = clockMillis()
        val waited = now - (unseatedSince.putIfAbsent(player, now) ?: now)
        return waited >= GRACE_MILLIS && (somewhereToGo || waited >= WAIT_MILLIS)
    }

    fun forget(player: UUID) {
        unseatedSince.remove(player)
    }

    fun shutDown() {
        stopped = true
    }

    companion object {
        // Time for a host's own send from onEnd to land: the proxy disconnects a player kicked while a connect is in flight.
        const val GRACE_MILLIS = 5_000L
        const val WAIT_MILLIS = 30_000L

        fun somewhereToGo(
            servers: List<ServerInfo>,
            closedDoors: Set<String>,
            hostsMatches: (group: String) -> Boolean,
            fallbackGroups: List<String>,
        ): Boolean = servers.any {
            it.registered() && it.players() < it.slots() && it.name() !in closedDoors && !hostsMatches(it.group()) &&
                (fallbackGroups.isEmpty() || it.group() in fallbackGroups)
        }
    }
}

/** Why a player left a match host by [WayOut]; the proxy shows it when it has nowhere to send them. */
object MatchEnded {
    const val KEY = "spawnery.match.ended"
    private const val FALLBACK = "Your match has ended."

    fun message(): Component = Component.translatable().key(KEY).fallback(FALLBACK).build()
}
