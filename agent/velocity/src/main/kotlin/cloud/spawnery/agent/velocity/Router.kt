package cloud.spawnery.agent.velocity

import cloud.spawnery.agent.NetworkMirror
import com.velocitypowered.api.proxy.server.RegisteredServer

/**
 * Chooses which server a player goes to, on join and on drain.
 *
 * [groups] is a *try list*, not a search space: the first group holding a
 * candidate wins, even if a later one has an emptier server, so an operator's
 * ordering means something.
 *
 * A Spread group balances by this proxy's own view of `playersConnected`, so
 * several proxies are even per proxy and not necessarily across the network.
 * A Fill group, when [fill] is given, goes by the network-wide counts in the
 * mirror instead (see [chooseFill]).
 *
 * A group [skip] names is never chosen from, whatever the try list says: a
 * match host takes only players the operator seated, and moves those by name.
 * Nor is a server [closed] names, one whose door is closed to new players. A
 * move to a named server does not come through here, so it still reaches both.
 */
class Router(
    private val directory: ServerDirectory,
    private val fill: FillSource? = null,
    private val skip: (group: String) -> Boolean = { false },
    private val closed: (server: String) -> Boolean = { false },
) {
    /**
     * @param excluding server names never returned, compared
     *   case-insensitively. [Drain] passes every draining server, [Rescue]
     *   the whole chain a player was already bounced through.
     */
    fun choose(
        groups: List<String>,
        excluding: Collection<String> = emptySet(),
        mayJoin: (server: String, group: String) -> Boolean = { _, _ -> true },
    ): RegisteredServer? {
        for (group in groups) {
            if (skip(group)) continue
            val candidates = directory.inGroup(group)
                .filter { candidate -> excluding.none { candidate.serverInfo.name.equals(it, ignoreCase = true) } }
                .filter { candidate -> !closed(candidate.serverInfo.name) }
                .filter { candidate -> mayJoin(candidate.serverInfo.name, group) }
            // Emptiness after the exclusion, the door and the join rule, so a
            // group any of them empties falls through to the next group.
            if (candidates.isEmpty()) continue

            if (fill != null && fill.fills(group)) return fill.choose(candidates)

            // Ties break by name, for a deterministic choice.
            return candidates.minWithOrNull(compareBy({ it.playersConnected.size }, { it.serverInfo.name }))
        }
        return null
    }

    companion object {
        /** The proxy's own router, as the plugin builds it. */
        fun over(directory: ServerDirectory, mirror: NetworkMirror, fill: FillSource? = null): Router =
            Router(directory, fill, skip = mirror::hostsMatches, closed = mirror::doorClosed)
    }
}
