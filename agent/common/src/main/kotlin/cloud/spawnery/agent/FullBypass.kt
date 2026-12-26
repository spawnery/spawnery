package cloud.spawnery.agent

import java.util.UUID

/**
 * Whether a connect into a match asks to be seated beyond its seats. [holds]
 * is the platform's answer for a player connected to this agent and false for
 * any other.
 */
class FullBypass(private val mirror: NetworkMirror, private val holds: (UUID, String) -> Boolean) {
    fun appliesTo(player: UUID, matchId: String): Boolean {
        val server = mirror.match(matchId)?.server() ?: return false
        val group = mirror.servers().firstOrNull { it.name() == server }?.group()?.takeIf { it.isNotEmpty() }
            ?: return false
        return holds(player, permission(group))
    }

    companion object {
        const val KEY = "spawnery.join.full"

        fun permission(group: String): String = "$KEY.$group"
    }
}
