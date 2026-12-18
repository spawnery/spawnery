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

import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.assertThrows

class FeaturesTest {
    private val lines = mutableListOf<String>()
    private val features = Features { lines += it }

    @Test
    fun `a missing method is logged once by name and does not propagate`() {
        var runs = 0
        repeat(2) {
            features.guard("login gate") {
                runs++
                throw NoSuchMethodError("org.bukkit.Server.createCommandSender")
            }
        }

        assertEquals(
            listOf(
                "spawnery: login gate is unavailable on this server version " +
                    "(java.lang.NoSuchMethodError: org.bukkit.Server.createCommandSender)",
            ),
            lines,
        )
        assertEquals(1, runs, "a feature that failed to link is disabled, not retried")
    }

    @Test
    fun `a feature that links runs every time`() {
        var runs = 0
        repeat(2) { features.guard("cloud events") { runs++ } }

        assertEquals(2, runs)
        assertEquals(emptyList<String>(), lines)
    }

    @Test
    fun `one feature failing leaves another running`() {
        features.guard("snapshots") { throw NoClassDefFoundError("io/papermc/paper/Foo") }
        var ran = false
        features.guard("cloud events") { ran = true }

        assertEquals(true, ran)
    }

    @Test
    fun `an exception is not a missing API and propagates`() {
        assertThrows<IllegalStateException> {
            features.guard("cloud events") { throw IllegalStateException("a bug") }
        }
    }

    @Test
    fun `a failed static initializer is a bug, not a missing API, and propagates`() {
        assertThrows<ExceptionInInitializerError> {
            features.guard("cloud events") { throw ExceptionInInitializerError("a bug") }
        }
        var ran = false
        features.guard("cloud events") { ran = true }

        assertEquals(emptyList<String>(), lines)
        assertEquals(true, ran, "a bug disabled the feature as if its API were missing")
    }

    @Test
    fun `disabling a feature runs its cleanup once`() {
        var cleanups = 0
        repeat(2) {
            features.guard("the cloud event chat", onDisabled = { cleanups++ }) {
                throw NoSuchMethodError("net.kyori.adventure.text.Component.text")
            }
        }

        assertEquals(1, cleanups)
    }
}
