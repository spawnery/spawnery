package cloud.spawnery.agent.paper

import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchOutcome
import cloud.spawnery.agent.pb.SeatPlayer
import cloud.spawnery.agent.pb.ServerMessage
import cloud.spawnery.agent.pb.StartMatch

/**
 * The operator replaces a server's matches with each report and confirms a
 * start on its outcome, so reports and outcomes go to [send] under one lock,
 * each report built inside it: they leave in the order they were built.
 *
 * A server whose group lists no game sends no report at all; each would cost
 * the operator a look at the namespace's groups to learn it hosts nothing.
 */
class MatchMessages(
    private val hosts: MatchHosts,
    private val send: (ServerMessage) -> Unit,
) {
    private val lock = Any()

    fun start(order: StartMatch) = answer(hosts.start(order))

    fun end(order: EndMatch) {
        val outcome = hosts.end(order)
        // Id 0 is the operator ending a match it revoked; nobody waits for that answer.
        if (order.id == 0L) report() else answer(outcome)
    }

    fun seat(order: SeatPlayer) = answer(ServerMessage.newBuilder().setSeatOutcome(hosts.seat(order)).build())

    fun report() {
        synchronized(lock) { sendReport() }
    }

    private fun answer(outcome: MatchOutcome) = answer(ServerMessage.newBuilder().setMatchOutcome(outcome).build())

    private fun answer(outcome: ServerMessage) {
        synchronized(lock) {
            send(outcome)
            sendReport()
        }
    }

    private fun sendReport() {
        if (hosts.listsGames) send(ServerMessage.newBuilder().setMatchReport(hosts.report()).build())
    }
}
