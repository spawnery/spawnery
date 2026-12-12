package cloud.spawnery.agent.paper

import net.kyori.adventure.text.Component
import java.util.UUID

/** A server that hosts matches lets in only a player it holds a seat for. */
object SeatDoor {
    const val KEY = "spawnery.join.seat"
    private const val FALLBACK = "This server is joined through a match."

    /** Null leaves the login as it is; a refusal another plugin made keeps its own message. */
    fun turnsAway(hosts: MatchHosts, player: UUID, alreadyRefused: Boolean): Component? =
        if (alreadyRefused || hosts.holdsSeat(player)) null else refusal()

    /** Translatable, so a network with its own translations can render it. */
    fun refusal(): Component = Component.translatable().key(KEY).fallback(FALLBACK).build()
}
