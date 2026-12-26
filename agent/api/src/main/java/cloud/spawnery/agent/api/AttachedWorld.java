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

import java.nio.file.Path;
import java.util.concurrent.CompletionStage;

/**
 * A saved world on this server, from {@link SpawneryApi#attachWorld}.
 *
 * <p><b>Nothing is saved unless you ask.</b> What changed since the last
 * {@link #snapshot} is gone after {@link #detach}, and after the server's end.
 *
 * <p>The stages complete on a thread of the agent. A callback added to a stage
 * that is already complete runs at once on the thread that adds it, which may
 * be the server's: use the {@code Async} methods with an executor of your own
 * where that matters. The stages fail with an {@link IllegalStateException}
 * that starts with {@code UNAVAILABLE:}. Calls on one world run one after
 * another.
 */
public interface AttachedWorld {
    /** The key the world was attached by. */
    String key();

    /**
     * Where the world's files are, laid out as in a member's {@code /data}.
     * Only what the named group's {@code storage.keep} lists is saved. Leave
     * the directory {@code .spawnery-worldsync} in it alone.
     */
    Path directory();

    /**
     * Saves the directory as it is now, as a new generation of the world.
     *
     * <p>Flush your worlds first, and write nothing below {@link #directory}
     * until the stage completes: a file that changes in between may be saved
     * half written. The stage completes once the node has a copy of its own;
     * the upload follows and outlives this server.
     *
     * <p>It fails when the node agent did not answer within a minute, and for
     * good once this server no longer holds the world, because its node could
     * not reach the bucket for too long and somebody else took it. End what
     * runs on the world then: nothing of it can be saved any more.
     */
    CompletionStage<Void> snapshot();

    /**
     * Gives the world back. Unload it first; the directory goes away.
     *
     * <p>The stage completes once every snapshot is uploaded and the world is
     * free for others. While the bucket is unreachable that does not happen,
     * so bound your own wait; the upload goes on without you. It fails when
     * the world was lost before all of it was uploaded. A second call returns
     * the stage of the first.
     */
    CompletionStage<Void> detach();
}
