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

import java.util.Objects;

/**
 * Where a player is to be sent.
 *
 * <p>A server says exactly where; a group hands the choice to the operator. A
 * match and a game do the same for the rounds of the servers that host matches,
 * and are the only way onto one: {@link #server} and {@link #group} naming such
 * a server or its group are {@code REFUSED}. An operator older than
 * {@link #match} and {@link #game} answers them {@code NOT_FOUND}.
 *
 * <p>Later releases may add targets, so a {@code switch} over a target needs a
 * {@code default} branch.
 */
public sealed interface Target {
    /** That exact server, by the name {@link ServerInfo#name()} carries. */
    static Target server(String name) {
        return new Server(Objects.requireNonNull(name, "name"));
    }

    /**
     * A server of that group, chosen by the operator by the group's routing
     * strategy among the members whose door is open and the one the player
     * is on, see {@link SpawneryApi#acceptJoins}.
     */
    static Target group(String name) {
        return new Group(Objects.requireNonNull(name, "name"));
    }

    /**
     * That match, by its {@link MatchInfo#id()} and not its name. It can be
     * joined while it is {@link MatchInfo.State#OPEN} or
     * {@link MatchInfo.State#RUNNING}, and not while its server has closed its
     * door to new players, unless the player holds a seat in it. Asking again
     * for a player who holds a seat in it but is not on its server keeps the seat for them for at least five more
     * minutes. See {@link SpawneryApi#connect} for the failures.
     *
     * <p>A match with no free seat is full, and refuses the player, except
     * one who holds {@code spawnery.join.full.<group>}, {@code <group>} being
     * the group of the match's server: they are seated beyond the seats. The
     * server or proxy whose plugin sends the connect reads the permission, and
     * only for a player connected to it, so grant it there. It must be set
     * and true for the player: an op's default does not count. Whether a
     * permissions plugin's wildcard grant counts depends on that plugin
     * reporting the node as set; none has been checked. Such a player is not
     * in {@link MatchInfo#players()}, and
     * {@link cloud.spawnery.agent.api.Match#players()} on the match's server
     * names them. The server's own {@code max-players} still holds for them:
     * the match's server refuses them as full once its online players, the
     * players with a pending or away seat and the seats its matches still have
     * free reach it, unless they are already on that server. A group whose
     * staff should get into full matches needs room between its matches' seats
     * and its {@code spec.maxPlayers}.
     */
    static Target match(String id) {
        return new Match(Objects.requireNonNull(id, "id"));
    }

    /**
     * A match of that game, chosen by the operator. A candidate is
     * {@link MatchInfo.State#OPEN}, has a free seat, and runs on a server that
     * is registered with the proxies, open to new players, and neither
     * retiring nor being deleted. The operator
     * asks up to three of them for a seat, those with the most players first
     * and ties to the lowest match number, and takes the first that grants
     * one. In the first 45 seconds after an operator restart it answers
     * {@code UNAVAILABLE} until every ready server of the game's group has
     * reported its matches. See {@link SpawneryApi#connect} for the failures.
     */
    static Target game(String name) {
        return new Game(Objects.requireNonNull(name, "name"));
    }

    record Server(String name) implements Target { }

    record Group(String name) implements Target { }

    record Match(String id) implements Target { }

    record Game(String name) implements Target { }
}
