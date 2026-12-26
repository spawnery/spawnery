package cloud.spawnery.agent.paper

import org.junit.jupiter.api.Assertions.assertDoesNotThrow
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.UUID

class VisibilityTest {
    private val shows = mutableListOf<Pair<UUID, UUID>>()
    private val calls = mutableListOf<Triple<UUID, UUID, Boolean>>()

    // What the server holds: the pairs this plugin hid, viewer first.
    private val hiddenOnServer = mutableSetOf<Pair<UUID, UUID>>()

    // Hides the server dropped because their target quit: showing one of these is no call too many.
    private val droppedByQuit = mutableSetOf<Pair<UUID, UUID>>()

    private val notOwned = mutableSetOf<UUID>()
    private val scheduled = mutableListOf<Pair<UUID, Runnable>>()

    // Players who have left the server while a call for them was still queued.
    private val gone = mutableSetOf<UUID>()

    // Another plugin made these invisible by default: a hide of them only withdraws this plugin's reveal.
    private val invisibleByDefault = mutableSetOf<UUID>()

    // Where the server has each player, which the record of their place may not know yet.
    private val worldOnServer = mutableMapOf<UUID, String>()

    // The next show of each of these pairs finds the two apart, wherever they stand.
    private val apartOnce = mutableSetOf<Pair<UUID, UUID>>()

    // What another thread does while the show of a pair runs.
    private val duringShow = mutableMapOf<Pair<UUID, UUID>, () -> Unit>()

    private val viewers = object : Viewers {
        override fun owns(viewer: UUID) = viewer !in notOwned

        override fun later(viewer: UUID, task: Runnable) {
            scheduled += viewer to task
        }

        override fun call(viewer: UUID, target: UUID, visible: Boolean): () -> Shown = call@{
            if (visible) duringShow.remove(viewer to target)?.invoke()
            if (visible && target in gone) return@call Shown.TARGET_GONE
            if (visible && (apartOnce.remove(viewer to target) || worldOnServer[viewer] != worldOnServer[target])) {
                return@call Shown.APART
            }
            calls += Triple(viewer, target, visible)
            if (visible) {
                val dropped = droppedByQuit.remove(viewer to target)
                assertTrue(hiddenOnServer.remove(viewer to target) || dropped, "shown, but never hidden: $viewer -> $target")
                shows += viewer to target
            } else if (target !in invisibleByDefault) {
                hiddenOnServer += viewer to target
            }
            Shown.DONE
        }
    }

    private val visibility = Visibility(viewers)

    // Canvas's rule: a show only within one world.
    private val canvas = Visibility(viewers, sameWorld = true)

    private fun Visibility.placeIn(player: UUID, seat: String?, world: String) {
        worldOnServer[player] = world
        placed(player, Place(seat, holding = world == HOLDING, world = world))
    }

    private fun Visibility.goTo(player: UUID, world: String) {
        worldOnServer[player] = world
        moved(player) { it.copy(holding = world == HOLDING, world = world) }
    }

    private fun runScheduled() {
        while (scheduled.isNotEmpty()) scheduled.removeAt(0).second.run()
    }

    private fun sees(viewer: UUID, target: UUID) = target !in invisibleByDefault && (viewer to target) !in hiddenOnServer

    private fun seesEachOther(a: UUID, b: UUID) = sees(a, b) && sees(b, a)

    private fun seesNeither(a: UUID, b: UUID) = !sees(a, b) && !sees(b, a)

    // A rejoining player is a new entity on the server and holds no hide of their own, and the server
    // drops every other player's hide of one who quits (CraftPlayer.onEntityRemove).
    private fun quit(player: UUID) {
        visibility.left(player)
        droppedByQuit += hiddenOnServer.filter { it.second == player }
        hiddenOnServer.removeIf { it.first == player || it.second == player }
    }

    @Test
    fun `the rule`() {
        assertTrue(visible(Place("m1", false), Place("m1", false)))
        assertFalse(visible(Place("m1", false), Place("m2", false)))
        assertFalse(visible(Place(null, false), Place(null, false)))
        assertFalse(visible(Place("m1", true), Place("m1", false)))
        assertFalse(visible(Place("m1", false), Place("m1", true)))
    }

    @Test
    fun `players seated in one match see each other`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m1", holding = false))

        assertTrue(seesEachOther(ALICE, BOB))
        assertEquals(emptyList<Triple<UUID, UUID, Boolean>>(), calls)
    }

    @Test
    fun `players in two matches do not`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))

        assertTrue(seesNeither(ALICE, BOB))
    }

    @Test
    fun `a player of another match who leaves and comes back stays hidden`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))

        quit(BOB)
        visibility.placed(BOB, Place("m2", holding = false))

        assertTrue(seesNeither(ALICE, BOB))
    }

    @Test
    fun `a player in the holding world sees nobody and nobody sees them`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m1", holding = false))
        visibility.placed(CAROL, Place("m1", holding = true))

        assertTrue(seesNeither(CAROL, ALICE))
        assertTrue(seesNeither(CAROL, BOB))
        assertTrue(seesEachOther(ALICE, BOB))

        visibility.moved(CAROL) { it.copy(holding = false) }
        assertTrue(seesEachOther(CAROL, ALICE))
        assertTrue(seesEachOther(CAROL, BOB))

        visibility.moved(ALICE) { it.copy(holding = true) }
        assertTrue(seesNeither(ALICE, BOB))
        assertTrue(seesNeither(ALICE, CAROL))
        assertTrue(seesEachOther(BOB, CAROL))
    }

    @Test
    fun `an unseated player sees nobody`() {
        visibility.placed(ALICE, Place(null, holding = false))
        visibility.placed(BOB, Place("m1", holding = false))
        visibility.placed(CAROL, Place(null, holding = false))

        assertTrue(seesNeither(ALICE, BOB))
        assertTrue(seesNeither(ALICE, CAROL), "two unseated players are in no match together")

        visibility.moved(BOB) { it.copy(seat = null) }
        assertTrue(seesNeither(ALICE, BOB))
        assertTrue(seesNeither(BOB, CAROL))
    }

    @Test
    fun `a seat changing in place hides the old match and shows the new one`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m1", holding = false))
        visibility.placed(CAROL, Place("m2", holding = false))

        visibility.moved(ALICE) { it.copy(seat = "m2") }

        assertTrue(seesNeither(ALICE, BOB))
        assertTrue(seesEachOther(ALICE, CAROL))
        assertTrue(seesNeither(BOB, CAROL))
    }

    @Test
    fun `a pair the agent never hid is never shown`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m1", holding = false))
        visibility.placed(CAROL, Place("m2", holding = false))
        visibility.moved(ALICE) { it.copy(holding = false) }
        visibility.placed(BOB, Place("m1", holding = false))
        visibility.moved(CAROL) { it.copy(seat = "m3") }

        assertEquals(emptyList<Pair<UUID, UUID>>(), shows)
        assertTrue(calls.none { (viewer, target, _) -> viewer != CAROL && target != CAROL })

        visibility.moved(CAROL) { it.copy(seat = "m1") }
        assertEquals(
            setOf(ALICE to CAROL, BOB to CAROL, CAROL to ALICE, CAROL to BOB),
            shows.toSet(),
            "only the pairs hidden before",
        )
    }

    @Test
    fun `a quit forgets the player and a rejoin recomputes`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))
        assertTrue(seesNeither(ALICE, BOB))

        quit(ALICE)
        calls.clear()
        visibility.moved(ALICE) { it.copy(seat = "m2") }
        visibility.placed(CAROL, Place("m2", holding = false))
        assertTrue(calls.none { (viewer, target, _) -> viewer == ALICE || target == ALICE }, "a gone player is not placed again by a move")

        visibility.placed(ALICE, Place("m2", holding = false))
        assertTrue(seesEachOther(ALICE, BOB), "Bob still held his hide of Alice from before her quit")
        assertTrue(seesEachOther(ALICE, CAROL))

        quit(ALICE)
        visibility.placed(ALICE, Place("m1", holding = false))
        assertTrue(seesNeither(ALICE, BOB), "the new Alice hides Bob again")
        assertTrue(seesNeither(ALICE, CAROL))
    }

    @Test
    fun `at a login every hide of a viewer this thread owns has run when the placing returns`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(CAROL, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))

        assertTrue(seesNeither(BOB, ALICE))
        assertTrue(seesNeither(BOB, CAROL))
        assertEquals(emptyList<Pair<UUID, Runnable>>(), scheduled)
    }

    @Test
    fun `a viewer this thread does not own hides on their own thread`() {
        notOwned += CAROL
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(CAROL, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))

        assertFalse(sees(BOB, CAROL), "the newcomer's own hides run in the join")
        assertFalse(sees(ALICE, BOB))
        assertTrue(sees(CAROL, BOB), "not yet: Carol's region has not run")
        assertEquals(listOf(CAROL), scheduled.map { it.first })

        runScheduled()
        assertTrue(seesNeither(CAROL, BOB))
    }

    @Test
    fun `the calls of one viewer run in the order they were decided`() {
        notOwned += BOB
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m1", holding = false))
        visibility.moved(BOB) { it.copy(seat = "m2") }

        notOwned -= BOB
        visibility.moved(BOB) { it.copy(seat = "m1") }
        runScheduled()

        assertEquals(listOf(false, true), calls.filter { it.first == BOB }.map { it.third })
        assertTrue(seesEachOther(ALICE, BOB))
    }

    @Test
    fun `a pair another plugin's reset showed is hidden again, and no other`() {
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))
        visibility.placed(CAROL, Place("m1", holding = false))

        // Another plugin's Entity.setVisibleByDefault(false), then (true), on Bob. Each clears every plugin's hide
        // of him; the second tells each viewer of a show before it changes the flag.
        hiddenOnServer.removeIf { it.second == BOB }
        invisibleByDefault += BOB
        visibility.shown(ALICE, BOB)
        visibility.shown(CAROL, BOB)
        invisibleByDefault -= BOB
        runScheduled()
        assertFalse(sees(ALICE, BOB))
        assertFalse(sees(CAROL, BOB))

        calls.clear()
        visibility.shown(ALICE, CAROL)
        visibility.shown(BOB, BOB)
        runScheduled()
        assertEquals(emptyList<Triple<UUID, UUID, Boolean>>(), calls, "only hides, and only of pairs the rule hides")
    }

    @Test
    fun `a show that found the target gone is decided again at their return`() {
        notOwned += BOB
        visibility.placed(ALICE, Place("m1", holding = false))
        visibility.placed(BOB, Place("m2", holding = false))
        runScheduled()
        assertTrue(seesNeither(ALICE, BOB))

        visibility.moved(ALICE) { it.copy(seat = "m2") }
        gone += ALICE
        quit(ALICE)
        runScheduled()

        gone -= ALICE
        visibility.placed(ALICE, Place("m2", holding = false))
        runScheduled()
        assertTrue(seesEachOther(ALICE, BOB), "a rejoin straight into the match, not through the holding world")

        visibility.moved(ALICE) { it.copy(seat = "m1") }
        runScheduled()
        visibility.moved(ALICE) { it.copy(seat = "m2") }
        gone += ALICE
        quit(ALICE)
        runScheduled()

        gone -= ALICE
        visibility.placed(ALICE, Place("m1", holding = false))
        runScheduled()
        assertTrue(seesNeither(ALICE, BOB), "a rejoin into another match")
    }

    @Test
    fun `the rule within one world`() {
        assertTrue(visible(Place("m1", false, "arena"), Place("m1", false, "arena"), sameWorld = true))
        assertFalse(visible(Place("m1", false, "arena"), Place("m1", false, "arena_nether"), sameWorld = true))
        assertTrue(visible(Place("m1", false, "arena"), Place("m1", false, "arena_nether"), sameWorld = false))
        assertFalse(visible(Place("m1", false, "arena"), Place("m2", false, "arena"), sameWorld = true))
    }

    @Test
    fun `on Paper two players of a match see each other across its worlds`() {
        visibility.placeIn(ALICE, "m1", "arena")
        visibility.placeIn(BOB, "m1", "arena_nether")
        visibility.goTo(ALICE, "arena_nether")
        visibility.goTo(BOB, "arena")

        assertEquals(emptyList<Triple<UUID, UUID, Boolean>>(), calls)
        assertTrue(seesEachOther(ALICE, BOB))
    }

    @Test
    fun `on Canvas two players of a match see each other only while they share a world`() {
        canvas.placeIn(ALICE, "m1", "arena")
        canvas.placeIn(BOB, "m1", "arena")
        assertTrue(seesEachOther(ALICE, BOB))

        canvas.goTo(BOB, "arena_nether")
        assertTrue(seesNeither(ALICE, BOB))

        canvas.goTo(ALICE, HOLDING)
        canvas.goTo(ALICE, "arena")
        assertTrue(seesNeither(ALICE, BOB), "back in the arena while Bob is in the nether")
        assertEquals(emptyList<Pair<UUID, UUID>>(), shows)

        canvas.goTo(BOB, "arena")
        assertTrue(seesEachOther(ALICE, BOB))
    }

    @Test
    fun `on Canvas a newcomer in another world of the match is hidden at once`() {
        canvas.placeIn(ALICE, "m1", "arena_nether")
        canvas.placeIn(BOB, "m1", "arena")

        assertTrue(seesNeither(ALICE, BOB))
        assertEquals(emptyList<Pair<UUID, Runnable>>(), scheduled)
    }

    @Test
    fun `a show the server finds apart is not made, and is asked again at the next check`() {
        canvas.placeIn(ALICE, "m1", "arena")
        canvas.placeIn(BOB, "m1", HOLDING)
        assertTrue(seesNeither(ALICE, BOB))

        // The record has Bob in the arena while the server already has him in the nether.
        worldOnServer[BOB] = "arena_nether"
        canvas.moved(BOB) { it.copy(holding = false, world = "arena") }
        assertEquals(emptyList<Pair<UUID, UUID>>(), shows, "no show between two worlds")
        assertTrue(seesNeither(ALICE, BOB))

        canvas.moved(ALICE) { it }
        assertEquals(emptyList<Pair<UUID, UUID>>(), shows, "still apart at the next check")

        worldOnServer[BOB] = "arena"
        canvas.moved(BOB) { it }
        assertTrue(seesEachOther(ALICE, BOB), "the next check finds them together")
        assertEquals(setOf(ALICE to BOB, BOB to ALICE), shows.toSet())
    }

    @Test
    fun `a pair kept apart and then parted by the record is not shown`() {
        canvas.placeIn(ALICE, "m1", "arena")
        canvas.placeIn(BOB, "m1", HOLDING)
        worldOnServer[BOB] = "arena_nether"
        canvas.moved(BOB) { it.copy(holding = false, world = "arena") }

        canvas.goTo(BOB, "arena_nether")
        canvas.moved(ALICE) { it }
        canvas.moved(BOB) { it }

        assertEquals(emptyList<Pair<UUID, UUID>>(), shows)
        assertTrue(seesNeither(ALICE, BOB))
    }

    @Test
    fun `a show found apart leaves a later decision for the pair standing`() {
        notOwned += ALICE
        canvas.placeIn(ALICE, "m1", "arena")
        canvas.placeIn(BOB, "m1", HOLDING)
        runScheduled()
        assertTrue(seesNeither(ALICE, BOB))

        apartOnce += ALICE to BOB
        canvas.goTo(BOB, "arena")
        canvas.goTo(BOB, HOLDING)
        canvas.goTo(BOB, "arena")
        runScheduled()
        assertTrue(seesEachOther(ALICE, BOB), "the last show went through")

        canvas.goTo(BOB, "arena_nether")
        runScheduled()
        assertTrue(seesNeither(ALICE, BOB), "the record knew Alice saw Bob, so parting them hides him")
    }

    @Test
    fun `a show found apart while its target leaves is not asked again, and the target's return decides afresh`() {
        canvas.placeIn(ALICE, "m1", "arena")
        canvas.placeIn(BOB, "m1", HOLDING)
        apartOnce += ALICE to BOB
        duringShow[ALICE to BOB] = {
            canvas.left(BOB)
            hiddenOnServer.removeIf { it.first == BOB }
        }

        canvas.goTo(BOB, "arena")
        assertDoesNotThrow { canvas.moved(ALICE) { it } }

        canvas.placeIn(BOB, "m1", "arena")
        assertTrue(seesEachOther(ALICE, BOB))
    }

    private companion object {
        const val HOLDING = "world"

        val ALICE: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000a")
        val BOB: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000b")
        val CAROL: UUID = UUID.fromString("00000000-0000-4000-8000-00000000000c")
    }
}
