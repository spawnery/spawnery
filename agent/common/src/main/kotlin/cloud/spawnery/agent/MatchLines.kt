package cloud.spawnery.agent

import cloud.spawnery.agent.api.MatchInfo

internal fun matchLines(matches: List<MatchInfo>, game: String?): List<String> {
    val shown = if (game == null) matches else matches.filter { it.game() == game }
    val lines = mutableListOf(
        Layout.heading(
            if (game == null) "Matches" else "Matches of $game",
            Style.quiet(Layout.count(shown.size, "match", "matches")),
        ),
    )
    if (shown.isEmpty()) {
        lines += Layout.entry(Style.quiet(if (game == null) "no matches on this network" else "no matches of $game"))
        return lines
    }
    for (m in shown) {
        lines += Layout.entry(
            Layout.joined(
                Style.name(m.name()),
                Style.quiet(m.game()),
                stateText(m.state()),
                Style.name(m.server()),
                Style.number("${m.players().size} / ${m.maxPlayers()}") + Style.quiet(" players"),
            ),
        )
    }
    return lines
}

private fun stateText(state: MatchInfo.State): String {
    val word = state.name.lowercase()
    return when (state) {
        MatchInfo.State.OPEN -> Style.good(word)
        MatchInfo.State.RUNNING -> Style.number(word)
        MatchInfo.State.STARTING -> Style.warn(word)
        else -> Style.quiet(word)
    }
}

internal fun findMatch(matches: List<MatchInfo>, word: String): MatchInfo? =
    matches.firstOrNull { it.name() == word } ?: matches.firstOrNull { it.id() == word }
