package cloud.spawnery.agent.paper

import java.util.UUID

/** Where a player on a match host is: the match of their present seat, and whether they stand in the holding world. */
data class Place(val seat: String?, val holding: Boolean)

/** Symmetric: two players see each other only when seated in the same match and neither is in the holding world. */
fun visible(viewer: Place, target: Place): Boolean =
    viewer.seat != null && viewer.seat == target.seat && !viewer.holding && !target.holding

/**
 * Who sees whom among the players on a match host. A change of one player's
 * place applies every pair it changes, both directions, through [apply].
 *
 * Only pairs this class hid are ever shown again, so a hide of another plugin
 * is never lifted. A hide is the viewer's and lasts until the viewer leaves,
 * so [left] forgets the pairs in which the player is the viewer and keeps
 * those in which they are the target: a viewer still on the server holds
 * that hide when the player comes back.
 *
 * Any thread. [apply] and [moved]'s change run under a lock, in order, and
 * must only read or schedule.
 */
class Visibility(private val apply: (viewer: UUID, target: UUID, visible: Boolean) -> Unit) {
    private val lock = Any()
    private val places = HashMap<UUID, Place>()
    private val hidden = HashSet<Pair<UUID, UUID>>()

    fun placed(player: UUID, place: Place) {
        synchronized(lock) {
            places[player] = place
            settle(player)
        }
    }

    /** Nothing for a player not placed: one who left stays gone until placed again. */
    fun moved(player: UUID, change: (Place) -> Place) {
        synchronized(lock) {
            val place = places[player] ?: return
            val next = change(place)
            if (next == place) return
            places[player] = next
            settle(player)
        }
    }

    fun left(player: UUID) {
        synchronized(lock) {
            places.remove(player)
            hidden.removeIf { (viewer, _) -> viewer == player }
        }
    }

    private fun settle(player: UUID) {
        for (other in places.keys) {
            if (other == player) continue
            pair(player, other)
            pair(other, player)
        }
    }

    private fun pair(viewer: UUID, target: UUID) {
        val wanted = visible(places.getValue(viewer), places.getValue(target))
        val pair = viewer to target
        if (wanted && hidden.remove(pair)) apply(viewer, target, true)
        if (!wanted && hidden.add(pair)) apply(viewer, target, false)
    }
}
