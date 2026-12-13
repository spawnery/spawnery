package cloud.spawnery.agent.paper

import net.kyori.adventure.text.Component
import java.util.UUID

/** The sender always hears themselves; anybody else only when seated in the sender's match. */
fun hears(senderSeat: String?, sender: UUID, viewerSeat: String?, viewer: UUID): Boolean =
    viewer == sender || (senderSeat != null && senderSeat == viewerSeat)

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
    private val tell: (UUID, Component) -> Unit,
    private val console: (Component) -> Unit,
) {
    fun hearing(sender: UUID): (UUID) -> Boolean {
        val seat = seatOf(sender)
        return { viewer -> hears(seat, sender, seatOf(viewer), viewer) }
    }

    /** For a message the server would have broadcast: the sender's match and the console. */
    fun announce(sender: UUID, message: Component) {
        val players = linkedSetOf(sender)
        seatOf(sender)?.let { players += presentIn(it) }
        for (player in players) tell(player, message)
        console(message)
    }
}
