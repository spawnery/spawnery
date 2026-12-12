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
 * This server's registration as a host of one game, as
 * {@link SpawneryApi#hostGame} returns it.
 *
 * <p>{@link #close()} stops the server from accepting new matches of the game.
 * Matches that already run go on, with the same host. It throws nothing, so it
 * works in try-with-resources without a catch, or kept and closed later, for
 * instance when the plugin is disabled.
 *
 * <p>Closing twice ends the registration once.
 *
 * <p>The agent implements this interface; a plugin does not. Later releases
 * may add methods to it.
 */
public interface GameHosting extends AutoCloseable {
    @Override
    void close();
}
