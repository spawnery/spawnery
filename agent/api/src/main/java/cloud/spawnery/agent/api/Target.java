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
 */
public sealed interface Target {
    /** That exact server, by the name {@link ServerInfo#name()} carries. */
    static Target server(String name) {
        return new Server(Objects.requireNonNull(name, "name"));
    }

    /** Wherever that group has the most room, chosen by the operator. */
    static Target group(String name) {
        return new Group(Objects.requireNonNull(name, "name"));
    }

    /**
     * That match, by its {@link MatchInfo#id()} and not its name. It can be
     * joined while it is {@link MatchInfo.State#OPEN} or
     * {@link MatchInfo.State#RUNNING}.
     */
    static Target match(String id) {
        return new Match(Objects.requireNonNull(id, "id"));
    }

    /**
     * A match of that game, chosen by the operator: of the
     * {@link MatchInfo.State#OPEN} ones with a free seat, the one with the most
     * players.
     */
    static Target game(String name) {
        return new Game(Objects.requireNonNull(name, "name"));
    }

    record Server(String name) implements Target { }

    record Group(String name) implements Target { }

    record Match(String id) implements Target { }

    record Game(String name) implements Target { }
}
