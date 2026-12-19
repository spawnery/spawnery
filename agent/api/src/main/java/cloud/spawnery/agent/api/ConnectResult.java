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
 * What the operator did with a {@link SpawneryApi#connect} call.
 *
 * <p><b>{@code ordered} is not {@code moved}.</b> The proxy that carries a move
 * does not wait for the connection to finish, so nothing can report whether a
 * player arrived. {@code ordered} says the instruction reached a proxy holding
 * the player; to know they arrived, read {@link SpawneryApi#player} a moment
 * later.
 *
 * <p>Later releases may add components to this record, so read it through its
 * accessors rather than with a record pattern, which names every component.
 *
 * @param alreadyThere the one case where nothing was ordered and nothing is
 *     wrong: the player was on {@code target} when the request arrived. A
 *     {@link Target.Match} or a {@link Target.Game} orders the move even for a
 *     player on the match's server, which the proxy leaves undone; an older
 *     operator answered {@code alreadyThere} there, with the player seated all
 *     the same.
 * @param match the id of the match the player was seated in; empty for a
 *     server or group target.
 */
public record ConnectResult(boolean ordered, boolean alreadyThere, String target, String match) {
    public ConnectResult {
        Objects.requireNonNull(target, "target");
        Objects.requireNonNull(match, "match");
    }

    /** A result that names no match. */
    public ConnectResult(boolean ordered, boolean alreadyThere, String target) {
        this(ordered, alreadyThere, target, "");
    }
}
