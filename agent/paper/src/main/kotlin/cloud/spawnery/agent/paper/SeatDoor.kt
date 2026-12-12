package cloud.spawnery.agent.paper

import net.kyori.adventure.text.Component

/** A server that hosts matches lets in only a player it holds a seat for. */
object SeatDoor {
    const val KEY = "spawnery.join.seat"
    private const val FALLBACK = "This server is joined through a match."

    fun admits(alreadyRefused: Boolean, hasSeat: Boolean): Boolean = !alreadyRefused && hasSeat

    /** Translatable, so a network with its own translations can render it. */
    fun refusal(): Component = Component.translatable().key(KEY).fallback(FALLBACK).build()
}
