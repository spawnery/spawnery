package cloud.spawnery.agent.paper

import org.bukkit.Location
import org.bukkit.NamespacedKey
import org.bukkit.World
import org.bukkit.entity.Entity
import org.bukkit.entity.Player
import org.bukkit.entity.Zombie
import org.bukkit.event.player.PlayerTeleportEvent
import org.bukkit.event.world.WorldInitEvent
import org.bukkit.event.world.WorldLoadEvent
import org.bukkit.event.world.WorldUnloadEvent
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import java.lang.reflect.Proxy
import java.nio.file.Path
import java.util.UUID

class MatchWorldListenerTest {
    private val ops = object : WorldOps {
        override fun loaded(): List<String> = emptyList()

        override fun folder(world: String): Path? = null

        override fun playersIn(world: String): List<UUID> = emptyList()

        override fun setAutoSave(world: String, on: Boolean) = Unit

        override fun unload(world: String, done: (WorldUnload) -> Unit) = done(WorldUnload.REFUSED)
    }

    private val keeper = MatchWorldKeeper(
        ops = ops,
        isLive = { false },
        held = { false },
        seatOf = { null },
        toHolding = {},
        offTick = {},
        deleteTree = {},
        clockMillis = { 0L },
        warn = { _, _ -> },
    )

    private val listener = MatchWorldListener(keeper)

    private val player = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(Player::class.java)) { _, method, _ ->
        error("called Player.${method.name}")
    } as Player

    private val autoSave = mutableMapOf<String, Boolean>()

    private fun world(keyValue: String): World =
        Proxy.newProxyInstance(javaClass.classLoader, arrayOf(World::class.java)) { proxy, method, args ->
            when (method.name) {
                "getKey" -> NamespacedKey.minecraft(keyValue)
                "setAutoSave" -> autoSave.put(keyValue, args[0] as Boolean).let {}
                "equals" -> proxy === args[0]
                "hashCode" -> System.identityHashCode(proxy)
                "toString" -> keyValue
                else -> error("called World.${method.name}")
            }
        } as World

    private fun teleport(from: World, to: World): Boolean {
        val event = PlayerTeleportEvent(player, Location(from, 0.0, 64.0, 0.0), Location(to, 0.5, 64.0, 0.5))
        listener.onTeleport(event)
        return event.isCancelled
    }

    @Test
    fun `the teleport guard reads where the teleport comes from`() {
        val arena = world("${SKYDUEL_1}_arena")

        assertTrue(teleport(world("world"), arena))
        assertFalse(teleport(arena, arena))
        assertFalse(teleport(world("${SKYDUEL_1}_arena_nether"), arena))
        assertFalse(teleport(arena, world("world")))
    }

    private fun asyncTeleport(entity: Entity, from: World, to: World): Boolean {
        var cancelled = false
        listener.onAsyncTeleport(entity, Location(from, 0.0, 64.0, 0.0), Location(to, 0.5, 64.0, 0.5)) { cancelled = true }
        return cancelled
    }

    @Test
    fun `a player's teleport that Canvas announces with its own event is guarded the same`() {
        val arena = world("${SKYDUEL_1}_arena")

        assertTrue(asyncTeleport(player, world("world"), arena))
        assertFalse(asyncTeleport(player, arena, arena))
        assertFalse(asyncTeleport(player, world("${SKYDUEL_1}_arena_nether"), arena))
        assertFalse(asyncTeleport(player, arena, world("world")))
    }

    @Test
    fun `another entity's teleport is not guarded, as on Paper`() {
        val zombie = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(Zombie::class.java)) { _, method, _ ->
            error("called Zombie.${method.name}")
        } as Zombie

        assertFalse(asyncTeleport(zombie, world("world"), world("${SKYDUEL_1}_arena")))
    }

    @Test
    fun `autosave goes off on the event's own world, which the server does not list yet`() {
        val arena = "${SKYDUEL_1}_arena"

        listener.onInit(WorldInitEvent(world(arena)))
        listener.onInit(WorldInitEvent(world("lobby")))

        assertEquals(mapOf(arena to false), autoSave)

        autoSave.clear()
        listener.onLoad(WorldLoadEvent(world(arena)))
        assertEquals(mapOf(arena to false), autoSave)
    }

    @Test
    fun `a world Canvas announces as unloading leaves its match's world names, as on Paper`() {
        val arena = "${SKYDUEL_1}_arena"
        val nether = "${SKYDUEL_1}_arena_nether"
        listener.onLoad(WorldLoadEvent(world(arena)))
        listener.onLoad(WorldLoadEvent(world(nether)))

        listener.onUnload(WorldUnloadEvent(world(nether)))
        assertEquals(listOf(arena), keeper.namesOf(SKYDUEL_1))

        listener.onAsyncUnload(world(arena))
        assertEquals(emptyList<String>(), keeper.namesOf(SKYDUEL_1))
    }

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
    }
}
