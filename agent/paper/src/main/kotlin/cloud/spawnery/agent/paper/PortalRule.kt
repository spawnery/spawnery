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
 * [from] and nowhere else; [proposed] is where the server, or a plugin before us, would send the
 * traveller, null when it does not say. Every portal in the [holding] world leads nowhere; one in
 * any other world is left alone unless it would lead into a match's world.
 */
fun route(from: String, kind: PortalKind, holding: String, loaded: (String) -> Boolean, proposed: String? = null): Route {
    val set = MatchWorlds.setOf(from) ?: return when {
        from == holding -> Route.Nowhere
        proposed != null && MatchWorlds.matchOf(proposed) != null -> Route.Nowhere
        else -> Route.Unchanged
    }
    val target = when (kind) {
        PortalKind.NETHER -> pairOf(from, set, set + MatchWorlds.NETHER)
        PortalKind.END -> pairOf(from, set, set + MatchWorlds.END)
        PortalKind.GATEWAY, PortalKind.OTHER -> return if (proposed == null || proposed == from) Route.Unchanged else Route.Nowhere
    }
    return if (target != null && MatchWorlds.setOf(target) == set && loaded(target)) Route.To(target) else Route.Nowhere
}

private fun pairOf(from: String, one: String, other: String): String? = when (from) {
    one -> other
    other -> one
    else -> null
}

/**
 * [route] that also leads nowhere into a world [refused] names (one being torn down, or of a match
 * that is not live). [loaded] is per traversal: the namespace it looks in is the starting world's.
 */
class PortalRule(private val holding: String, private val refused: (String) -> Boolean) {
    fun route(from: String, kind: PortalKind, proposed: String?, loaded: (String) -> Boolean): Route =
        route(from, kind, holding, { loaded(it) && !refused(it) }, proposed)

    /**
     * The world whose spawn a player leaving [end] through its exit respawns at, or null to keep
     * [proposed], the server's choice (a bed or the main spawn). A proposal inside the set is kept;
     * one outside it goes to the set's overworld, or to the end itself when that leads nowhere,
     * since a respawn cannot be cancelled. An end that is [refused] itself keeps the proposal.
     */
    fun exitEnd(end: String, proposed: String, loaded: (String) -> Boolean): String? {
        val set = MatchWorlds.setOf(end) ?: return null
        if (refused(end)) return null
        val route = route(end, PortalKind.END, null, loaded)
        if (route == Route.Unchanged || (MatchWorlds.setOf(proposed) == set && !refused(proposed))) return null
        return (route as? Route.To)?.world ?: end
    }

    /** Paper shows the credits only on leaving the server's own end, which a match's never is; Canvas on leaving any. */
    fun showsCredits(end: String): Boolean = MatchWorlds.setOf(end) == null
}

data class Spot(val x: Int, val y: Int, val z: Int)

sealed interface Arrival {
    data object Spawn : Arrival

    /** Keep the proposed position; vanilla's end platform has its floor at [floor]. */
    data class OnPlatform(val floor: Spot) : Arrival
}

/**
 * Where Paper's end-portal traveller arrives once a listener has chosen the target: Paper builds the
 * platform only in the world it proposed, and proposes a player one block lower than any other entity
 * on the same platform (Purpur 26.3 build 2661, measured).
 */
fun arrival(intoEnd: Boolean, player: Boolean, proposed: Spot?): Arrival {
    if (!intoEnd || proposed == null) return Arrival.Spawn
    return Arrival.OnPlatform(Spot(proposed.x, proposed.y - if (player) 1 else 2, proposed.z))
}

/** Vanilla's end platform around [floor]: true for obsidian, false for air. */
fun platform(floor: Spot): Map<Spot, Boolean> = buildMap {
    for (dx in -2..2) {
        for (dz in -2..2) {
            for (dy in 0..3) put(Spot(floor.x + dx, floor.y + dy, floor.z + dz), dy == 0)
        }
    }
}
