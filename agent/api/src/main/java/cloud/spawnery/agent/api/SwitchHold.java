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
 * A plugin's hold on the match switches of this server, as
 * {@link SpawneryApi#holdSwitches} returns it.
 *
 * <p>{@link #close()} stops the agent from asking the plugin. A switch already
 * held stays so for the time given. It throws nothing, so a plugin can call it
 * from {@code onDisable} without a catch.
 *
 * <p>Closing twice ends the registration once.
 *
 * <p>The agent implements this interface; a plugin does not. Later releases
 * may add methods to it.
 */
public interface SwitchHold extends AutoCloseable {
    @Override
    void close();
}
