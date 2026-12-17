package cloud.spawnery.agent.paper

import cloud.spawnery.agent.api.ServerInfo
import net.kyori.adventure.text.Component
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap

/**
 * How a player without a seat leaves a match host: by a kick, which the
 * Velocity agent's rescue turns into a move to the proxy's fallback groups.
 * This server kicks [GRACE_MILLIS] after it first sees the player without a
 * seat when its network picture shows room for every proxy group in that
 * group's own fallback list, and otherwise once there is, at the latest after
 * [WAIT_MILLIS]. It does not know which proxy the player is on. A list that
 * names no group of this server's picture (on-demand groups are not in it)
 * cannot be judged and is left out; with no list left, room in any group
 * counts.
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
            fallbackLists: Collection<List<String>>,
            knowsGroup: (group: String) -> Boolean,
        ): Boolean {
            fun roomIn(listed: (group: String) -> Boolean) = servers.any {
                it.registered() && it.players() < it.slots() && it.name() !in closedDoors &&
                    !hostsMatches(it.group()) && listed(it.group())
            }
            val judged = fallbackLists.filter { list -> list.any(knowsGroup) }
            if (judged.isEmpty()) return roomIn { true }
            return judged.all { list -> roomIn { it in list } }
        }
    }
}

/** Why a player left a match host by [WayOut]; the proxy shows it when it has nowhere to send them. */
object MatchEnded {
    const val KEY = "spawnery.match.ended"
    private const val FALLBACK = "Your match has ended."

    fun message(): Component = Component.translatable().key(KEY).fallback(FALLBACK).build()
}
