package cloud.spawnery.agent.paper

import java.util.UUID

/**
 * Where a player on a match host is: the match of their present seat, whether they stand in the
 * holding world, and the name of the world they stand in.
 */
data class Place(val seat: String?, val holding: Boolean, val world: String? = null)

/**
 * Symmetric: two players see each other only when seated in the same match and neither is in the
 * holding world; with [sameWorld], only while both stand in one world as well.
 */
fun visible(viewer: Place, target: Place, sameWorld: Boolean = false): Boolean =
    viewer.seat != null && viewer.seat == target.seat && !viewer.holding && !target.holding &&
        (!sameWorld || viewer.world == target.world)

/** What [Visibility] needs of the server. */
interface Viewers {
    /** True when the current thread may act for [viewer] now. */
    fun owns(viewer: UUID): Boolean

    /** Runs [task] later on [viewer]'s thread, or never once they have left. */
    fun later(viewer: UUID, task: Runnable)

    /** Called at the decision, under [Visibility]'s lock: the hide or show to run on [viewer]'s thread. */
    fun call(viewer: UUID, target: UUID, visible: Boolean): () -> Shown
}

/** What a hide or show did. A show answers [TARGET_GONE] or [APART] when it did nothing. */
enum class Shown {
    DONE,
    TARGET_GONE,

    /** With [Visibility]'s sameWorld rule: the server has the two in different worlds, whatever the record says. */
    APART,
}

/**
 * Who sees whom among the players on a match host. A change of one player's
 * place hides or shows every pair it changes, both directions.
 *
 * With [sameWorld] (Canvas) a show is given only while the two stand in one
 * world: Canvas's showPlayer between two worlds throws `World mismatch` and
 * still sends the target's player entity, which the viewer then sees for
 * about two seconds (measured on Canvas 26.3 build 991 on 2026-12-17). The
 * price is that a player of the same match who stands in another of its worlds
 * is missing from the tab list until the two share a world. A show the server
 * answers [Shown.APART], because the record of a world lags behind the server,
 * stays hidden and is decided again at the next [moved] of either player.
 *
 * Only pairs this class hid are ever shown again, so a hide of another plugin
 * is never lifted. A hide is the viewer's and lasts until the viewer leaves,
 * so [left] forgets the pairs in which the player is the viewer and keeps
 * those in which they are the target. The server drops the hide of a player
 * who quits, but one that ran after the quit stays, so [placed] asks for every
 * kept pair again, whichever way it is decided.
 *
 * Any thread. Each viewer's calls are queued in the order they were decided
 * and run on a thread that owns the viewer: at once when the deciding thread
 * does, else through [Viewers.later]. Only an owning thread takes calls off
 * a viewer's queue, so a pair's last decision is its last call to run.
 */
class Visibility(private val viewers: Viewers, private val sameWorld: Boolean = false) {
    private class Call(val target: UUID, val run: () -> Shown)

    private val lock = Any()
    private val places = HashMap<UUID, Place>()
    private val hidden = HashSet<Pair<UUID, UUID>>()
    private val apart = HashSet<Pair<UUID, UUID>>()
    private val queues = HashMap<UUID, ArrayDeque<Call>>()

    fun placed(player: UUID, place: Place) {
        val touched = synchronized(lock) {
            val kept = hiddenFrom(player)
            places[player] = place
            settle(player) + hideAgain(player, kept)
        }
        runFor(touched)
    }

    /** The server has told everybody of [player], who joined: only from now on does a hide take them off a tab list. */
    fun listed(player: UUID) {
        val touched = synchronized(lock) {
            if (player !in places) return
            hideAgain(player, hiddenFrom(player))
        }
        runFor(touched)
    }

    private fun hiddenFrom(player: UUID): List<UUID> =
        places.keys.filter { it != player && (it to player) in hidden }

    private fun hideAgain(player: UUID, viewers: List<UUID>): Set<UUID> {
        val still = viewers.filterTo(HashSet()) { (it to player) in hidden }
        for (viewer in still) enqueue(viewer, player, false)
        return still
    }

    /**
     * Nothing for a player not placed: one who left stays gone until placed again. A move that
     * changes nothing decides again the shows of the player's pairs the server found apart.
     */
    fun moved(player: UUID, change: (Place) -> Place) {
        val touched = synchronized(lock) {
            val place = places[player] ?: return
            val next = change(place)
            if (next == place) {
                retry(player)
            } else {
                places[player] = next
                settle(player)
            }
        }
        runFor(touched)
    }

    fun left(player: UUID) {
        synchronized(lock) {
            places.remove(player)
            hidden.removeIf { (viewer, _) -> viewer == player }
            apart.removeIf { (viewer, target) -> viewer == player || target == player }
            queues.remove(player)
        }
    }

    /**
     * The server showed [target] to [viewer]; a pair the record holds hidden
     * is hidden again, always later on the viewer's thread: the server may
     * still be changing what a hide depends on while it tells of the show.
     */
    fun shown(viewer: UUID, target: UUID) {
        viewers.later(viewer) {
            synchronized(lock) {
                if (viewer in places && (viewer to target) in hidden) enqueue(viewer, target, false)
            }
            drain(viewer)
        }
    }

    private fun settle(player: UUID): Set<UUID> {
        val touched = HashSet<UUID>()
        for (other in places.keys) {
            if (other == player) continue
            if (pair(player, other)) touched += player
            if (pair(other, player)) touched += other
        }
        return touched
    }

    private fun retry(player: UUID): Set<UUID> {
        val touched = HashSet<UUID>()
        for ((viewer, target) in apart.filter { (viewer, target) -> viewer == player || target == player }) {
            if (pair(viewer, target)) touched += viewer
        }
        return touched
    }

    private fun pair(viewer: UUID, target: UUID): Boolean {
        val wanted = visible(places.getValue(viewer), places.getValue(target), sameWorld)
        val pair = viewer to target
        apart -= pair
        val change = if (wanted) hidden.remove(pair) else hidden.add(pair)
        if (change) enqueue(viewer, target, wanted)
        return change
    }

    private fun enqueue(viewer: UUID, target: UUID, visible: Boolean) {
        queues.getOrPut(viewer) { ArrayDeque() } += Call(target, viewers.call(viewer, target, visible))
    }

    private fun runFor(touched: Set<UUID>) {
        for (viewer in touched) {
            if (viewers.owns(viewer)) drain(viewer) else viewers.later(viewer) { drain(viewer) }
        }
    }

    private fun drain(viewer: UUID) {
        while (true) {
            val call = synchronized(lock) { queues[viewer]?.removeFirstOrNull() } ?: return
            when (call.run()) {
                Shown.DONE -> Unit
                Shown.TARGET_GONE -> missed(viewer, call.target)
                Shown.APART -> keptApart(viewer, call.target)
            }
        }
    }

    // The server still holds the hide the show was to lift.
    private fun keptApart(viewer: UUID, target: UUID) {
        synchronized(lock) {
            if (viewer !in places || queues[viewer]?.any { it.target == target } == true) return
            hidden += viewer to target
            if (target in places) apart += viewer to target
        }
    }

    // The server still holds the hide the show was to lift: record it, and show the target if they are back.
    private fun missed(viewer: UUID, target: UUID) {
        val again = synchronized(lock) {
            if (viewer !in places) return
            hidden += viewer to target
            target in places && pair(viewer, target)
        }
        if (again) runFor(setOf(viewer))
    }
}
