package cloud.spawnery.agent

import cloud.spawnery.agent.api.CloudEventInfo
import cloud.spawnery.agent.pb.CloudEvent
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue

class CloudEventsTest {
    private val bus = CloudEvents()

    private fun anEvent(): CloudEvent =
        CloudEvent.newBuilder()
            .setKind("ReadyGatePassed").setSubject("lobby-a3f9").setGroup("lobby")
            .setMessage("phase Starting -> Ready").setWarning(false)
            .build()

    @Test
    fun `a subscriber receives every field the operator sent`() {
        val seen = mutableListOf<CloudEventInfo>()
        bus.subscribe { seen += it }

        bus.publish(anEvent())

        val info = seen.single()
        assertEquals("ReadyGatePassed", info.kind())
        assertEquals("lobby-a3f9", info.subject())
        assertEquals("lobby", info.group())
        // The operator's own sentence, as kubectl shows it.
        assertEquals("phase Starting -> Ready", info.message())
        assertTrue(!info.warning())
        assertEquals("", info.reason())
        assertEquals("", info.match())
    }

    @Test
    fun `a match event carries its reason and its match`() {
        val seen = mutableListOf<CloudEventInfo>()
        bus.subscribe { seen += it }

        bus.publish(
            CloudEvent.newBuilder()
                .setKind("MatchEnded").setSubject("duels-a").setGroup("duels")
                .setMessage("match skyduel-3 of skyduel ended: server lost")
                .setReason("server lost").setMatch("0c4d6e1a-9b7f-4f61-a2d5-3e8c1b7a9f20")
                .build(),
        )

        val info = seen.single()
        assertEquals("server lost", info.reason())
        assertEquals("0c4d6e1a-9b7f-4f61-a2d5-3e8c1b7a9f20", info.match())
    }

    @Test
    fun `an event from an operator that sends neither field reads them empty`() {
        val seen = mutableListOf<CloudEventInfo>()
        bus.subscribe { seen += it }
        val older = CloudEvent.parseFrom(
            CloudEvent.newBuilder()
                .setKind("MatchEnded").setSubject("duels-a").setGroup("duels")
                .setMessage("match skyduel-3 of skyduel ended: finished")
                .build()
                .toByteArray(),
        )

        bus.publish(older)

        val info = seen.single()
        assertEquals("", info.reason())
        assertEquals("", info.match())
    }

    @Test
    fun `a closed subscription stops receiving`() {
        val seen = mutableListOf<CloudEventInfo>()
        val handle = bus.subscribe { seen += it }

        handle.close()
        bus.publish(anEvent())

        assertTrue(seen.isEmpty(), "a closed subscription still received: $seen")
    }

    @Test
    fun `closing twice is not an error`() {
        val handle = bus.subscribe { }
        handle.close()
        handle.close()

        assertEquals(0, bus.size())
    }

    @Test
    fun `one listener throwing does not cost the others their event`() {
        // Runs inside a gRPC callback.
        val seen = mutableListOf<CloudEventInfo>()
        bus.subscribe { throw IllegalStateException("a plugin bug") }
        bus.subscribe { seen += it }

        bus.publish(anEvent())

        assertEquals(1, seen.size, "a throwing listener silenced a working one")
    }

    @Test
    fun `a listener that threw is dropped rather than retried forever`() {
        var calls = 0
        bus.subscribe {
            calls++
            throw IllegalStateException("a plugin bug")
        }

        bus.publish(anEvent())
        bus.publish(anEvent())

        assertEquals(1, calls, "a broken listener was called again")
        assertEquals(0, bus.size())
    }
}
