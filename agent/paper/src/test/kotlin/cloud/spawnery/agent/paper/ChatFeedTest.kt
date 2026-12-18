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
import cloud.spawnery.agent.FeedAudience
import cloud.spawnery.agent.FeedLevels
import cloud.spawnery.agent.pb.CloudEvent
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.util.UUID

class ChatFeedTest {
    private val player = UUID.nameUUIDFromBytes("alice".toByteArray())
    private var now = 0L
    private val lines = mutableListOf<String>()
    private val features = Features { lines += it }

    /** A server whose chat API is missing: delivery fails to link. */
    private val audience = object : FeedAudience {
        override fun holders(permission: String): List<UUID> = listOf(player)
        override fun send(player: UUID, message: String) =
            throw NoSuchMethodError("net.kyori.adventure.text.minimessage.MiniMessage.deserialize")
    }
    private val feed = Feed(audience, FeedLevels(null), { now })

    private fun anEvent(): CloudEvent =
        CloudEvent.newBuilder().setKind("PodCreated").setSubject("lobby-a").setGroup("lobby")
            .setMessage("lobby-a is ready").build()

    @Test
    fun `chat that fails to link stops buffering and leaves interest to the plugins`() {
        feed.onEvent(anEvent())
        now = 1_000
        tickChatFeed(features, feed, subscribers = 0)
        assertEquals(1, lines.size, "the failed delivery was not reported once: $lines")

        repeat(1_000) { feed.onEvent(anEvent()) }
        assertEquals(0, feed.pending(), "events kept piling up for a chat that can never deliver them")

        assertTrue(tickChatFeed(features, feed, subscribers = 1), "a plugin's subscription went unreported")
        assertFalse(
            tickChatFeed(features, feed, subscribers = 0),
            "interest stayed on for players the disabled chat cannot reach",
        )
        assertEquals(1, lines.size)
    }

    @Test
    fun `working chat reports the audience's interest`() {
        val quiet = object : FeedAudience {
            override fun holders(permission: String): List<UUID> = listOf(player)
            override fun send(player: UUID, message: String) = Unit
        }
        assertTrue(tickChatFeed(features, Feed(quiet, FeedLevels(null), { now }), subscribers = 0))
    }
}
