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
     * already ended does nothing. The players in it stay on the server without
     * a seat, so send them where they belong first.
     */
    void end();

    /**
     * The players seated in this match who are on this server now, as of this
     * call; empty once the match has ended. The list is unmodifiable.
     * {@link MatchInfo#players()} also holds those who are seated and not here.
     */
    List<UUID> players();
}
