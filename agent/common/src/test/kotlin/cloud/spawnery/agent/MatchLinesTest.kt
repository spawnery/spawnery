package cloud.spawnery.agent

import cloud.spawnery.agent.api.MatchInfo
import java.util.UUID
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertNull
import kotlin.test.assertTrue

private fun aMatch(
    id: String,
    name: String,
    game: String,
    server: String,
    state: MatchInfo.State,
    players: Int,
    max: Int,
): MatchInfo =
    MatchInfo(
        id, name, game, name.substringAfterLast('-').toInt(), server, state,
        List(players) { UUID.nameUUIDFromBytes("$name-$it".toByteArray()) }, max, emptyMap(),
    )

class MatchLinesTest {
    private val skyduel = aMatch("9b2e0c4a-1", "skyduel-1", "skyduel", "duels-a", MatchInfo.State.OPEN, 1, 2)
    private val tower = aMatch("5d81f7e3-2", "tower-1", "tower", "duels-b", MatchInfo.State.RUNNING, 6, 8)

    @Test
    fun `two matches get a heading with the count and a line each`() {
        val lines = matchLines(listOf(skyduel, tower), null)

        assertEquals(3, lines.size, "$lines")
        assertTrue(lines[0].contains("<bold>Matches</bold>") && plain(lines[0]).contains("2 matches"), lines[0])
        val first = plain(lines[1])
        assertTrue(lines[1].startsWith("   "), lines[1])
        for (part in listOf("skyduel-1", "skyduel", "open", "duels-a", "1 / 2 players")) {
            assertTrue(first.contains(part), "$part is missing: $first")
        }
        val second = plain(lines[2])
        for (part in listOf("tower-1", "tower", "running", "duels-b", "6 / 8 players")) {
            assertTrue(second.contains(part), "$part is missing: $second")
        }
    }

    @Test
    fun `a game keeps only its own matches`() {
        val lines = matchLines(listOf(skyduel, tower), "tower")

        assertEquals(2, lines.size, "$lines")
        assertTrue(plain(lines[0]).contains("tower") && plain(lines[0]).contains("1 match"), lines[0])
        assertTrue(plain(lines[1]).contains("tower-1"), lines[1])
        assertTrue(lines.none { it.contains("skyduel") }, "$lines")
    }

    @Test
    fun `no matches says so rather than printing a bare heading`() {
        val all = matchLines(emptyList(), null)
        assertTrue(plain(all[0]).contains("0 matches"), all[0])
        assertTrue(plain(all.last()).contains("no matches"), "$all")

        val ofGame = matchLines(listOf(tower), "skyduel")
        assertTrue(plain(ofGame.last()).contains("no matches of skyduel"), "$ofGame")
    }

    @Test
    fun `a match is found by its name`() {
        assertEquals(tower, findMatch(listOf(skyduel, tower), "tower-1"))
    }

    @Test
    fun `a match is found by its id`() {
        assertEquals(skyduel, findMatch(listOf(skyduel, tower), "9b2e0c4a-1"))
    }

    @Test
    fun `a name wins over an id it begins, and a prefix alone finds nothing`() {
        val named = aMatch("c0ffee-7", "tower-7", "tower", "duels-a", MatchInfo.State.OPEN, 0, 8)
        val prefixed = aMatch("tower-7f00", "skyduel-3", "skyduel", "duels-b", MatchInfo.State.OPEN, 0, 2)

        assertEquals(named, findMatch(listOf(prefixed, named), "tower-7"))
        assertNull(findMatch(listOf(prefixed, named), "c0ffee"))
        assertNull(findMatch(listOf(prefixed, named), "skyduel"))
    }
}
