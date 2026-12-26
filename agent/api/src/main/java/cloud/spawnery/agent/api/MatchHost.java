/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cloud.spawnery.agent.api;

import java.util.UUID;

/**
 * What a plugin implements to run the matches of a game on its server; register
 * it with {@link SpawneryApi#hostGame}.
 *
 * <p>{@link #onStart} and {@link #onEnd} run on the global region,
 * {@link #onJoin} and {@link #onLeave} on the player's. Hand work that belongs
 * to another region, or that blocks, to the platform's scheduler.
 */
public interface MatchHost {
    /**
     * A match of the game was placed on this server and is in
     * {@link MatchInfo.State#STARTING}. Set it up, then call
     * {@link Match#open()}; the server ends a match that is still starting
     * after 60 seconds. If this method throws, the match is ended.
     *
     * @param match the new match, a handle that stays good until it ends.
     */
    void onStart(Match match);

    /**
     * The match has ended, whoever ended it. Tear down what
     * {@link #onStart} built. It always comes after {@link #onStart}, and
     * never for a match still live when the server stops: clean those up when
     * your plugin is disabled. A match that ends before this server gets to
     * {@link #onStart}, for example because the operator gave up on it, gets
     * neither method.
     *
     * <p>{@link Match#players()} still lists the players who are in the match
     * when it ends, and they still see and hear each other. They lose their
     * seats once this method has returned. Those still on the server and not
     * seated in another match here by then are sent to its main world. The
     * server checks each player once a second and kicks one it has seen
     * without a seat for 5 seconds as soon as there is room elsewhere, after
     * 30 seconds at the latest; the proxy turns the kick into a move to its
     * fallback groups, and a player for whom those have no room is
     * disconnected. No {@link #onLeave} comes for them. A host that wants
     * them somewhere else sends them there before it ends the match or from
     * this method, not later: a move still on its way when the kick comes
     * ends in a disconnect. Its worlds, see {@link Match#worldName}, are
     * unloaded and deleted after that. On a server with regions, an
     * {@link #onJoin} that is already running on the player's region when the
     * match ends can still overlap or follow this method.
     *
     * @param match the match {@link #onStart} was given; its state is
     *     {@link MatchInfo.State#ENDED}.
     */
    void onEnd(Match match);

    /**
     * A player seated in the match is on this server. For one who arrives from
     * elsewhere it follows the platform's join of them, and it comes again for
     * one who disconnects and returns inside the game's rejoin time
     * ({@code rejoinSeconds} in the group's {@code spec.matches}). Every login
     * on a server that hosts matches lands at the spawn of its main world,
     * whatever position the server saved for the player, so this method puts
     * the player where the match wants them.
     *
     * <p>A player who is given a seat in this match while on the server is
     * switched without leaving the server. On their region, a
     * {@code PlayerQuitEvent} is replayed, the host of the match they were in,
     * if any, gets {@link #onLeave}, the player is teleported to the spawn of
     * the main world, the seat changes, a {@code PlayerJoinEvent} is
     * replayed, and then this method runs; {@link SpawneryApi#matchOf}
     * answers this match from the join replay on. A plugin can delay the
     * first of these with {@link SpawneryApi#holdSwitches}. The agent hands the
     * replayed events itself, without the server's event bus, to the listeners
     * of every enabled plugin other than the agent, this host's own included,
     * and leaves out the plugins named in {@code switchSkipPlugins} in the
     * group's {@code spec.matches}. A listener cannot tell a replayed event
     * from a real one. When this match ends after the quit replay and before
     * this method runs, the join replay still comes and this method does not.
     *
     * @param match the match they are seated in.
     * @param player their UUID.
     */
    default void onJoin(Match match, UUID player) {}

    /**
     * A player of the match is quitting the server, or has been seated in
     * another match on it. On a quit it comes before quit listeners at a
     * higher priority. Their seat then stays for the game's rejoin time; it
     * goes with the quit where that is 0, or where the operator gave the seat
     * back meanwhile, as it does once the player is seated in a match on
     * another server.
     *
     * <p>When the player is switched to another match on this server, the
     * replayed {@code PlayerQuitEvent} has reached the listeners of every
     * enabled plugin other than the agent, this host's own included, before
     * this method runs, and the player is still on the server; see
     * {@link #onJoin}. As at a quit, {@link Match#players()} and
     * {@link SpawneryApi#matchOf} no longer count them in the match by then.
     *
     * <p>It does not come for the players still in a match that ends; see
     * {@link #onEnd}.
     *
     * @param match the match they are leaving.
     * @param player their UUID.
     */
    default void onLeave(Match match, UUID player) {}
}
