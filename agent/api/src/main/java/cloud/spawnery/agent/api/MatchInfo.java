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

import java.util.List;
import java.util.Map;
import java.util.Objects;
import java.util.UUID;

/**
 * One match, a game round that shares its server with others, as the operator
 * last described it.
 *
 * <p>A value and not a handle: call {@link SpawneryApi#match} again for a newer
 * one.
 *
 * @param id a UUID that is never reused. What requests name.
 * @param name {@code <game>-<number>}, for people. Given out again once its
 *     match is gone, so remember a match by its {@link #id()}.
 * @param game the game this is a match of.
 * @param number which of the game's matches this is.
 * @param server the name of the server that runs it, as
 *     {@link SpawneryApi#server} takes it.
 * @param state see {@link State}.
 * @param players every player holding a seat in the match, including one who
 *     was granted a seat and has not arrived and one who disconnected inside
 *     the game's rejoin time. A player seated beyond the seats with
 *     {@code spawnery.join.full.<group>}, see {@link Target#match}, is not
 *     listed. {@link Match#players()} names those on the server now, such a
 *     player included. Send a player into the match with {@link Target#match}.
 * @param maxPlayers the seats of one match of this game.
 * @param attributes what the match was started with. Immutable. A match the
 *     operator started to keep one waiting also carries
 *     {@code spawnery.cloud/kept-open} with the value {@code true}.
 */
public record MatchInfo(
        String id,
        String name,
        String game,
        int number,
        String server,
        State state,
        List<UUID> players,
        int maxPlayers,
        Map<String, String> attributes) {
    public MatchInfo {
        Objects.requireNonNull(id, "id");
        Objects.requireNonNull(name, "name");
        Objects.requireNonNull(game, "game");
        Objects.requireNonNull(server, "server");
        Objects.requireNonNull(state, "state");
        players = players == null ? List.of() : List.copyOf(players);
        attributes = attributes == null ? Map.of() : Map.copyOf(attributes);
    }

    /** Where a match is between its start and its end. */
    public enum State {
        /** Set by the operator when it places the match. It cannot be joined yet. */
        STARTING,
        /** Set by the host plugin with {@link Match#open()}. It can be joined. */
        OPEN,
        /**
         * Set by the host plugin with {@link Match#running()}: the round has
         * begun. {@link Target#game} no longer picks it, and
         * {@link Target#match} still joins it, for a spectator or a returning
         * player. Which of the two somebody is, the host plugin decides.
         */
        RUNNING,
        /**
         * Set when the host plugin or a {@link SpawneryApi#endMatch} ends the
         * match, or its server ends it. It cannot be joined, and
         * {@link SpawneryApi#matches()} no longer lists it; {@link Match#info()}
         * on the server that ran it still reads this.
         */
        ENDED,
        /** A state this jar predates. See {@link ServerPhase#UNKNOWN}. */
        UNKNOWN
    }
}
