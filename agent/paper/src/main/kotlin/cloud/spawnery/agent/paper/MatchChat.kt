package cloud.spawnery.agent.paper

import net.kyori.adventure.text.Component
import org.bukkit.scoreboard.Team
import java.util.UUID

fun hears(senderSeat: String?, sender: UUID, viewerSeat: String?, viewer: UUID): Boolean =
    viewer == sender || (senderSeat != null && senderSeat == viewerSeat)

/** The dying player's team on the server's main scoreboard, read on their region. */
class DeathTeam(val visibility: Team.OptionStatus, val entries: Set<String>)

/**
 * Who receives a player's chat, death and advancement messages on a match
 * host. [seatOf] is the present seat [VisibilityListener] reads too, which
 * lasts through the match's `onEnd`.
 *
 * Any thread: [tell] must take the message to the player's own region.
 */
class MatchChat(
    private val seatOf: (UUID) -> String?,
    private val presentIn: (String) -> List<UUID>,
    private val nameOf: (UUID) -> String?,
    private val tell: (UUID, Component) -> Unit,
    private val console: (Component) -> Unit,
) {
    fun hearing(sender: UUID): (UUID) -> Boolean {
        val seat = seatOf(sender)
        return { viewer -> hears(seat, sender, seatOf(viewer), viewer) }
    }

    fun announce(sender: UUID, message: Component) {
        for (player in matchOf(sender)) tell(player, message)
        console(message)
    }

    /** The server's own team rule for death messages, kept within the match; it logs them only when it broadcasts. */
    fun died(player: UUID, message: Component, team: DeathTeam?) {
        if (message == Component.empty()) return
        val inTeam = { id: UUID -> team != null && nameOf(id)?.let(team.entries::contains) == true }
        // Bukkit maps the vanilla Visibility by ordinal: FOR_OTHER_TEAMS is HIDE_FOR_OTHER_TEAMS.
        when (team?.visibility ?: Team.OptionStatus.ALWAYS) {
            Team.OptionStatus.ALWAYS -> announce(player, message)
            Team.OptionStatus.NEVER -> Unit
            Team.OptionStatus.FOR_OTHER_TEAMS ->
                for (other in matchOf(player)) if (other != player && inTeam(other)) tell(other, message)
            Team.OptionStatus.FOR_OWN_TEAM ->
                for (other in matchOf(player)) if (!inTeam(other)) tell(other, message)
        }
    }

    private fun matchOf(sender: UUID): Set<UUID> {
        val players = linkedSetOf(sender)
        seatOf(sender)?.let { players += presentIn(it) }
        return players
    }
}
