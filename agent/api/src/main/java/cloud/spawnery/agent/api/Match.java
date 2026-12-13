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
import java.util.UUID;

/**
 * A match this server runs, as handed to its {@link MatchHost}.
 *
 * <p>A handle and not a value: it stays good for the life of the match, and its
 * calls act on this server without asking the operator, which learns of them
 * from the server's next report.
 *
 * <p>The agent implements this interface; a plugin does not, and later
 * releases may add methods to it.
 */
public interface Match {
    /** The match as this server holds it now. */
    MatchInfo info();

    /**
     * Opens the match to players.
     *
     * @throws IllegalStateException if the match has ended
     */
    void open();

    /**
     * Says the round has begun; see {@link MatchInfo.State#RUNNING}.
     *
     * @throws IllegalStateException if the match has ended
     */
    void running();

    /**
     * Ends the match; {@link MatchHost#onEnd} follows. Ending a match that has
     * already ended does nothing. The players still in it lose their seats
     * once {@code onEnd} has returned, see {@link MatchHost#onEnd}.
     */
    void end();

    /**
     * The players seated in this match who are on this server now, as of this
     * call. The list is unmodifiable. {@link MatchInfo#players()} also holds
     * those who are seated and not here.
     *
     * <p>After the match has ended the players are still listed until
     * {@link MatchHost#onEnd} has returned, and none after.
     */
    List<UUID> players();

    /**
     * The name of one world of this match, to pass to
     * {@code new WorldCreator(String)}: this match's id, an underscore and
     * {@code name}. The id keeps the worlds of two matches apart and lets the
     * agent tell which match a world belongs to.
     *
     * <p>The plugin creates and populates the world, on the global region,
     * since a server with regions refuses to create a world anywhere else. The
     * agent never creates one. It turns the world's autosave off as soon as it
     * exists. After {@link MatchHost#onEnd} has returned it moves anybody who is
     * still in the world to the server's main world, except a player seated in
     * another live match on this server by then, whose host places them; the
     * unload waits until nobody is left inside. Then it unloads the world and
     * deletes its folder. The folder is gone after the match, but the server
     * may write to it until then: the chunks when the world is unloaded, a
     * server that stops saves a world it never unloaded. A game that wants a
     * result kept writes it elsewhere before it ends.
     *
     * <p>A match's worlds form a set that a portal does not leave. The nether
     * and the end of a world named {@code name} are the worlds named
     * {@code worldName(name + "_nether")} and
     * {@code worldName(name + "_the_end")}, which is where a portal in the set
     * leads; a portal whose sibling is not loaded leads nowhere. A name
     * ending in {@code _nether} or {@code _the_end} is always read as that
     * sibling of the name before the suffix, so two sets of one match are not
     * named {@code arena} and {@code arena_nether}. A sibling name has to fit
     * the pattern too: a set with a nether needs a base name of 25 characters
     * at most, a set with an end 24.
     *
     * <p>The name is also available after the match has ended; a world made
     * under it then is unloaded and deleted at the next sweep. On a server
     * that hosts matches every world whose key value
     * ({@code World.getKey().value()}) starts with a lowercase UUID and an
     * underscore is treated as a match world, so a plugin gives none of its
     * own worlds such a key.
     *
     * @param name one to 32 characters of {@code a-z}, {@code 0-9}, {@code _}
     *     and {@code -}, the first of them a letter or a digit.
     * @return the world's name, which is also the value of its key in the
     *     {@code minecraft} namespace.
     * @throws IllegalArgumentException if {@code name} is outside that pattern
     */
    String worldName(String name);

    /**
     * The key values ({@code World.getKey().value()}) of this match's worlds
     * that are loaded on this server now, sorted: every loaded world whose key
     * value starts with this match's id and an underscore, whoever created it.
     * For a world made from {@link #worldName} that is also its name; for one
     * created under a key of a plugin's own namespace the name differs, so
     * look such a world up by its key. The list is unmodifiable and empty
     * once the match's worlds have been unloaded, which follows
     * {@link MatchHost#onEnd}. It may be called from any thread.
     */
    List<String> worldNames();
}
