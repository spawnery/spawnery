package cloud.spawnery.agent.paper

enum class PortalKind { NETHER, END, GATEWAY, OTHER }

sealed interface Route {
    data object Unchanged : Route

    data class To(val world: String) : Route

    data object Nowhere : Route
}

/**
 * Where a portal in world [from] may lead. A match world's portals stay within its set
 * ([MatchWorlds.setOf]): a nether portal joins `<set>` and `<set>_nether`, an end portal `<set>` and
 * `<set>_the_end`, and only to a sibling that is [loaded]. A gateway or another kind may move within
 * [from] and nowhere else; [proposed] is where the server would send it, null when it does not say.
 * Every portal in the [holding] world leads nowhere; one in any other world is left alone.
 */
fun route(from: String, kind: PortalKind, holding: String, loaded: (String) -> Boolean, proposed: String? = null): Route {
    val set = MatchWorlds.setOf(from) ?: return if (from == holding) Route.Nowhere else Route.Unchanged
    val target = when (kind) {
        PortalKind.NETHER -> pairOf(from, set, set + MatchWorlds.NETHER)
        PortalKind.END -> pairOf(from, set, set + MatchWorlds.END)
        PortalKind.GATEWAY, PortalKind.OTHER -> return if (proposed == null || proposed == from) Route.Unchanged else Route.Nowhere
    }
    return if (target != null && MatchWorlds.matchOf(target) != null && loaded(target)) Route.To(target) else Route.Nowhere
}

private fun pairOf(from: String, one: String, other: String): String? = when (from) {
    one -> other
    other -> one
    else -> null
}
