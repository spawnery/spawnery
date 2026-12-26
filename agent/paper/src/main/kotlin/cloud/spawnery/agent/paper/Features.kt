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

package cloud.spawnery.agent.paper

import cloud.spawnery.agent.Feed
import java.util.concurrent.ConcurrentHashMap

/**
 * A LinkageError is a server API missing on a Paper older than the one the
 * agent is compiled against; an exception, or a static initializer that
 * failed, is a bug and propagates.
 */
class Features(private val log: (String) -> Unit) {
    private val disabled = ConcurrentHashMap.newKeySet<String>()

    fun available(name: String): Boolean = name !in disabled

    fun guard(name: String, onDisabled: () -> Unit = {}, block: () -> Unit) {
        if (name in disabled) return
        try {
            block()
        } catch (e: ExceptionInInitializerError) {
            throw e
        } catch (e: LinkageError) {
            if (disabled.add(name)) {
                log("spawnery: $name is unavailable on this server version ($e)")
                onDisabled()
            }
        }
    }
}

/**
 * One timer pass of the chat feed; returns the interest to report. Plugin
 * subscribers count even once chat delivery is disabled.
 */
fun tickChatFeed(features: Features, feed: Feed, subscribers: Int): Boolean {
    var wanted = subscribers > 0
    features.guard("the cloud event chat", feed::stopDelivering) {
        feed.tick()
        wanted = feed.wanted(subscribers)
    }
    return wanted
}
