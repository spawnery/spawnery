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

/**
 * What a plugin implements to run the matches of a game on its server; register
 * it with {@link SpawneryApi#hostGame}.
 *
 * <p>Both methods run on the global region. Hand work that belongs to another
 * region, or that blocks, to the platform's scheduler.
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
     * @param match the match {@link #onStart} was given; its state is
     *     {@link MatchInfo.State#ENDED}.
     */
    void onEnd(Match match);
}
