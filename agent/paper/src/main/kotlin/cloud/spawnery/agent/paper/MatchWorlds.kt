package cloud.spawnery.agent.paper

object MatchWorlds {
    const val NETHER = "_nether"
    const val END = "_the_end"

    val PREFIX = Regex("^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})_")

    private val NAME = Regex("[a-z0-9][a-z0-9_-]{0,31}")

    fun name(matchId: String, name: String): String {
        require(NAME.matches(name)) {
            "a world name is 1 to 32 characters of a-z, 0-9, _ and -, starting with a letter or a digit: \"$name\""
        }
        return "${matchId}_$name"
    }

    fun matchOf(keyValue: String): String? = PREFIX.find(keyValue)?.groupValues?.get(1)

    /** A name ending in [NETHER] or [END] is always read as that sibling, so `arena_nether` is never a set of its own. */
    fun setOf(keyValue: String): String? {
        if (matchOf(keyValue) == null) return null
        return keyValue.removeSuffix(NETHER).takeIf { it != keyValue } ?: keyValue.removeSuffix(END)
    }
}
