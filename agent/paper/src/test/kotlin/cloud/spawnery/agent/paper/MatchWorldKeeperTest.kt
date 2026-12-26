package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CollectedHeap
import cloud.spawnery.agent.api.Match
import cloud.spawnery.agent.api.MatchHost
import cloud.spawnery.agent.pb.EndMatch
import cloud.spawnery.agent.pb.MatchState
import cloud.spawnery.agent.pb.ReportedMatch
import cloud.spawnery.agent.pb.StartMatch
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.nio.file.Files
import java.nio.file.LinkOption
import java.nio.file.Path
import java.util.UUID

class MatchWorldKeeperTest {
    private var now = 1_000_000L
    private val live = mutableSetOf(SKYDUEL_1, SKYDUEL_2, TOWER_1)
    private val ops = FakeOps()
    private val sent = mutableListOf<UUID>()
    private val offTick = ArrayDeque<Runnable>()
    private val deleted = mutableListOf<Path>()
    private val warnings = mutableListOf<String>()
    private var isLive: (String) -> Boolean = { it in live }
    private var held: (String) -> Boolean = { it in live }
    private val seats = mutableMapOf<UUID, String>()

    private val keeper = MatchWorldKeeper(
        ops = ops,
        isLive = { isLive(it) },
        held = { held(it) },
        seatOf = { seats[it] },
        toHolding = { sent += it },
        offTick = { offTick.addLast(it) },
        deleteTree = { deleted.add(it) },
        clockMillis = { now },
        warn = { message, _ -> warnings += message },
    )

    private enum class Unload { SYNC, HELD, STOPPED }

    private class FakeWorld(val folder: Path) {
        val players = mutableListOf<UUID>()
    }

    private inner class FakeOps : WorldOps {
        val worlds = linkedMapOf<String, FakeWorld>()
        val autosave = mutableMapOf<String, Boolean>()
        val unloads = mutableListOf<String>()
        val held = ArrayDeque<Pair<String, (WorldUnload) -> Unit>>()
        var mode = Unload.SYNC

        fun create(name: String, vararg players: UUID): String {
            worlds[name] = FakeWorld(folderOf(name)).also { it.players += players }
            keeper.initialised(name) { setAutoSave(name, false) }
            return name
        }

        fun finish(result: WorldUnload) {
            val (name, done) = held.removeFirst()
            if (result == WorldUnload.UNLOADED) worlds.remove(name)
            done(result)
        }

        var beforeNextLoaded: (() -> Unit)? = null

        override fun loaded(): List<String> {
            beforeNextLoaded?.also { beforeNextLoaded = null }?.invoke()
            return worlds.keys.toList()
        }

        override fun folder(world: String): Path? = worlds[world]?.folder

        override fun playersIn(world: String): List<UUID> = worlds[world]?.players.orEmpty().toList()

        override fun setAutoSave(world: String, on: Boolean) {
            autosave[world] = on
        }

        override fun unload(world: String, done: (WorldUnload) -> Unit) {
            unloads += world
            val loaded = worlds[world]
            when {
                loaded == null || loaded.players.isNotEmpty() -> done(WorldUnload.REFUSED)
                mode == Unload.STOPPED -> done(WorldUnload.STOPPED)
                mode == Unload.HELD -> held.addLast(world to done)
                else -> {
                    worlds.remove(world)
                    done(WorldUnload.UNLOADED)
                }
            }
        }
    }

    private fun folderOf(name: String): Path = Path.of("world", "dimensions", "minecraft", name)

    private fun runOffTick() {
        while (offTick.isNotEmpty()) offTick.removeFirst().run()
    }

    private fun end(match: String) {
        live -= match
        keeper.retire(match)
    }

    @Test
    fun `a match world gets autosave off at init and a plain world does not`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.create("lobby")
        ops.create("0F0E6A2C-4B1D-4C8E-9A51-6D3F2B7C1E01_arena")

        assertEquals(mapOf(arena to false), ops.autosave)
    }

    @Test
    fun `retire sends everybody in the match's worlds to the holding world`() {
        ops.create("${SKYDUEL_1}_arena", ALICE)
        ops.create("${SKYDUEL_1}_arena_nether", BOB)
        ops.create("${TOWER_1}_arena", CAROL)
        ops.create("lobby", DAVE)

        end(SKYDUEL_1)

        assertEquals(listOf(ALICE, BOB), sent)
    }

    @Test
    fun `an unload is attempted no earlier than the tick after the teardown`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        keeper.tick()
        end(SKYDUEL_1)

        keeper.tick()
        assertEquals(emptyList<String>(), ops.unloads)

        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)
    }

    @Test
    fun `the folder is deleted off the tick after UNLOADED and not before`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.mode = Unload.HELD
        end(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        runOffTick()
        assertEquals(emptyList<Path>(), deleted)

        ops.finish(WorldUnload.UNLOADED)
        assertEquals(emptyList<Path>(), deleted, "the delete is handed on, not run on the thread that answered")

        runOffTick()
        assertEquals(listOf(folderOf(arena)), deleted)

        keeper.tick()
        keeper.sweep()
        runOffTick()
        assertEquals(listOf(arena), ops.unloads)
        assertEquals(listOf(folderOf(arena)), deleted)
    }

    @Test
    fun `a refused unload sends the players to the holding world again and retries every second`() {
        val arena = ops.create("${SKYDUEL_1}_arena", ALICE)
        end(SKYDUEL_1)
        assertEquals(listOf(ALICE), sent)

        keeper.tick()
        keeper.tick()
        assertEquals(listOf(ALICE, ALICE), sent, "still inside: sent again, and the attempt waits")
        assertEquals(emptyList<String>(), ops.unloads)

        ops.worlds.getValue(arena).players.clear()
        ops.mode = Unload.HELD
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        keeper.tick()
        assertEquals(listOf(arena), ops.unloads, "no second attempt while one is under way")

        ops.worlds.getValue(arena).players += BOB
        ops.finish(WorldUnload.REFUSED)
        keeper.tick()
        assertEquals(listOf(ALICE, ALICE, BOB), sent)

        ops.worlds.getValue(arena).players.clear()
        ops.held.clear()
        ops.mode = Unload.SYNC
        keeper.tick()
        assertEquals(listOf(arena, arena), ops.unloads)
        runOffTick()
        assertEquals(listOf(folderOf(arena)), deleted)
    }

    @Test
    fun `a warning names the world once after 30 seconds of refusals`() {
        val arena = ops.create("${SKYDUEL_1}_arena", ALICE)
        end(SKYDUEL_1)
        keeper.tick()
        repeat(30) {
            keeper.tick()
            now += 1_000
        }
        assertEquals(emptyList<String>(), warnings)
        assertEquals(31, sent.size)

        keeper.tick()
        assertEquals(1, warnings.size)
        assertTrue(arena in warnings.single(), warnings.single())
        assertTrue(ALICE.toString() in warnings.single(), warnings.single())

        repeat(29) {
            now += 1_000
            keeper.tick()
        }
        assertEquals(1, warnings.size)
        assertEquals(31, sent.size, "after the warning only the sweep tries")

        ops.worlds.getValue(arena).players.clear()
        keeper.sweep()
        assertEquals(listOf(arena), ops.unloads)
        runOffTick()
        assertEquals(listOf(folderOf(arena)), deleted)
        assertEquals(1, warnings.size)
    }

    @Test
    fun `a player seated in another live match stays in a closing world and the unload waits for them`() {
        val arena = ops.create("${SKYDUEL_1}_arena", ALICE, BOB, CAROL)
        seats[ALICE] = SKYDUEL_2
        seats[BOB] = SKYDUEL_1

        end(SKYDUEL_1)
        assertEquals(listOf(BOB, CAROL), sent, "unseated, or seated in the ended match only: sent")

        ops.worlds.getValue(arena).players -= setOf(BOB, CAROL)
        keeper.tick()
        repeat(30) {
            keeper.tick()
            now += 1_000
        }
        assertEquals(listOf(BOB, CAROL), sent, "ALICE's host places her")
        assertEquals(emptyList<String>(), ops.unloads)
        assertEquals(0, warnings.size)

        keeper.tick()
        assertEquals(1, warnings.size)
        assertTrue(ALICE.toString() in warnings.single(), warnings.single())

        ops.worlds.getValue(arena).players.clear()
        keeper.sweep()
        assertEquals(listOf(arena), ops.unloads)
    }

    @Test
    fun `a player is sent out of a closing world unless another live match holds their present seat`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        val tower = ops.create("${TOWER_1}_arena")
        end(SKYDUEL_1)

        assertTrue(keeper.sendsOut(ALICE, arena))
        seats[ALICE] = SKYDUEL_1
        assertTrue(keeper.sendsOut(ALICE, arena), "the ended match's own seat")
        seats[ALICE] = SKYDUEL_2
        assertFalse(keeper.sendsOut(ALICE, arena))
        live -= SKYDUEL_2
        assertTrue(keeper.sendsOut(ALICE, arena), "a seat in a match that is not live either")

        assertFalse(keeper.sendsOut(BOB, tower))
        assertFalse(keeper.sendsOut(BOB, "lobby"))
    }

    @Test
    fun `an unload without an answer for 30 seconds is warned about once and asked again`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.mode = Unload.HELD
        end(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        now += 29_999
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)
        assertEquals(emptyList<String>(), warnings)

        now += 1
        keeper.tick()
        assertEquals(listOf(arena, arena), ops.unloads)
        assertEquals(1, warnings.size)
        assertTrue(arena in warnings.single(), warnings.single())

        ops.finish(WorldUnload.REFUSED)
        keeper.tick()
        assertEquals(listOf(arena, arena), ops.unloads, "the late answer of the first attempt is not the second's")

        now += 30_000
        keeper.tick()
        assertEquals(listOf(arena, arena, arena), ops.unloads)
        assertEquals(1, warnings.size)

        ops.finish(WorldUnload.UNLOADED)
        ops.finish(WorldUnload.UNLOADED)
        runOffTick()
        assertEquals(listOf(folderOf(arena)), deleted)
    }

    @Test
    fun `a late UNLOADED of an unanswered attempt and the retry that finds the world gone delete the folder once`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.mode = Unload.HELD
        end(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        now += 30_000
        ops.beforeNextLoaded = { ops.finish(WorldUnload.UNLOADED) }
        keeper.tick()
        runOffTick()

        assertEquals(listOf(arena), ops.unloads, "the retry found the world gone")
        assertEquals(listOf(folderOf(arena)), deleted)
    }

    @Test
    fun `STOPPED leaves the folder`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.mode = Unload.STOPPED
        end(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        repeat(3) { keeper.tick() }
        keeper.sweep()
        repeat(3) { keeper.tick() }
        runOffTick()

        assertEquals(listOf(arena), ops.unloads)
        assertEquals(emptyList<Path>(), deleted)
    }

    @Test
    fun `a world that is no longer loaded when its turn comes is deleted straight away`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        end(SKYDUEL_1)
        ops.worlds.remove(arena)
        keeper.unloaded(arena)

        keeper.tick()
        keeper.tick()
        runOffTick()

        assertEquals(emptyList<String>(), ops.unloads)
        assertEquals(listOf(folderOf(arena)), deleted)
    }

    @Test
    fun `a teleport into a world of an ended match is cancelled`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        val tower = ops.create("${TOWER_1}_arena")
        assertFalse(keeper.refusesTeleportInto(arena))

        live -= SKYDUEL_1
        assertTrue(keeper.refusesTeleportInto(arena), "not live, not yet closing")

        keeper.retire(SKYDUEL_1)
        assertTrue(keeper.refusesTeleportInto(arena))

        assertFalse(keeper.refusesTeleportInto(tower))
        assertFalse(keeper.refusesTeleportInto("lobby"))
        assertFalse(keeper.refusesTeleportInto("${SKYDUEL_2}_unknown"))
        live -= SKYDUEL_2
        assertTrue(keeper.refusesTeleportInto("${SKYDUEL_2}_unknown"))
    }

    @Test
    fun `only a teleport from outside an ended match into its worlds is refused`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        val nether = ops.create("${SKYDUEL_1}_arena_nether")
        val end = ops.create("${SKYDUEL_1}_podium_the_end")
        val tower = ops.create("${TOWER_1}_arena")
        assertFalse(keeper.refusesTeleport("lobby", arena))

        live -= SKYDUEL_1
        assertFalse(keeper.refusesTeleport(arena, arena), "within the world, as onEnd may move its players")
        assertFalse(keeper.refusesTeleport(nether, end), "between worlds of the same match")
        assertTrue(keeper.refusesTeleport("lobby", arena))
        assertTrue(keeper.refusesTeleport(tower, arena))
        assertTrue(keeper.refusesTeleport("${SKYDUEL_2}_arena", arena))
        assertTrue(keeper.refusesTeleport("", arena))
        assertFalse(keeper.refusesTeleport(arena, "lobby"))

        keeper.retire(SKYDUEL_1)
        assertFalse(keeper.refusesTeleport(arena, arena))
        assertTrue(keeper.refusesTeleport("lobby", arena))
    }

    @Test
    fun `a sweep between the end and onEnd moves nobody and unloads nothing`() {
        val hosts = hostsWithWorlds()
        val heardAtEnd = mutableListOf<UUID>()
        val match = startedMatch(hosts, onEnd = { heardAtEnd += sent }) { ops.create(it.worldName("arena"), ALICE) }

        match.end()
        keeper.sweep()
        repeat(3) { keeper.tick() }
        keeper.sweep()

        assertEquals(emptyList<UUID>(), sent)
        assertEquals(emptyList<String>(), ops.unloads)

        while (pendingGlobal.isNotEmpty()) pendingGlobal.removeFirst().run()

        assertEquals(emptyList<UUID>(), heardAtEnd, "nobody was moved before onEnd")
        assertEquals(listOf(ALICE), sent)
        ops.worlds.getValue("${SKYDUEL_1}_arena").players.clear()
        keeper.tick()
        keeper.tick()
        assertEquals(listOf("${SKYDUEL_1}_arena"), ops.unloads)
    }

    @Test
    fun `such a world gets autosave off at init and is torn down by the next sweep, not at creation`() {
        live -= SKYDUEL_2
        val late = ops.create("${SKYDUEL_2}_arena", ALICE)

        assertEquals(mapOf(late to false), ops.autosave)
        repeat(5) { keeper.tick() }
        assertEquals(emptyList<UUID>(), sent)
        assertEquals(emptyList<String>(), ops.unloads)

        keeper.sweep()
        assertEquals(listOf(ALICE), sent)
        ops.worlds.getValue(late).players.clear()
        keeper.tick()
        keeper.tick()
        runOffTick()
        assertEquals(listOf(late), ops.unloads)
        assertEquals(listOf(folderOf(late)), deleted)
    }

    @Test
    fun `the sweep tracks a match world nobody announced`() {
        val unannounced = "${SKYDUEL_1}_arena"
        ops.worlds[unannounced] = FakeWorld(folderOf(unannounced))

        keeper.sweep()
        assertEquals(mapOf(unannounced to false), ops.autosave)
        assertEquals(listOf(unannounced), keeper.namesOf(SKYDUEL_1))

        end(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        assertEquals(listOf(unannounced), ops.unloads)
    }

    @Test
    fun `a world created in onStart is never swept`() {
        val hosts = hostsWithWorlds()
        hosts.host("skyduel", object : MatchHost {
            override fun onStart(match: Match) {
                ops.create(match.worldName("arena"), ALICE)
                keeper.sweep()
                repeat(3) { keeper.tick() }
            }

            override fun onEnd(match: Match) = Unit
        })

        assertTrue(hosts.start(start(SKYDUEL_1)).ok)
        while (pendingGlobal.isNotEmpty()) pendingGlobal.removeFirst().run()
        keeper.sweep()
        repeat(3) { keeper.tick() }

        assertEquals(emptyList<UUID>(), sent)
        assertEquals(emptyList<String>(), ops.unloads)
        assertEquals(listOf("${SKYDUEL_1}_arena"), keeper.namesOf(SKYDUEL_1))
        assertFalse(keeper.refusesTeleportInto("${SKYDUEL_1}_arena"))
    }

    @Test
    fun `a world retired by its match and by the sweep is unloaded once`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.mode = Unload.HELD
        end(SKYDUEL_1)
        keeper.sweep()
        keeper.retire(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        keeper.sweep()
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        ops.finish(WorldUnload.UNLOADED)
        keeper.sweep()
        keeper.retire(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        runOffTick()
        assertEquals(listOf(arena), ops.unloads)
        assertEquals(listOf(folderOf(arena)), deleted)
    }

    @Test
    fun `after shutDown nothing is unloaded, teleported or scheduled`() {
        val arena = ops.create("${SKYDUEL_1}_arena")
        ops.create("${TOWER_1}_arena", BOB)
        ops.mode = Unload.HELD
        end(SKYDUEL_1)
        keeper.tick()
        keeper.tick()
        assertEquals(listOf(arena), ops.unloads)

        keeper.shutDown()
        ops.finish(WorldUnload.UNLOADED)
        end(TOWER_1)
        repeat(3) { keeper.tick() }
        keeper.sweep()
        ops.create("${SKYDUEL_2}_arena", CAROL)
        keeper.sweep()

        assertEquals(listOf(arena), ops.unloads)
        assertEquals(emptyList<UUID>(), sent)
        assertTrue(offTick.isEmpty())
        assertEquals(emptyList<Path>(), deleted)
    }

    @Test
    fun `the startup sweep deletes a folder left by a stop`(@TempDir root: Path) {
        val dimensions = root.resolve("world/dimensions")
        val arena = Files.createDirectories(dimensions.resolve("minecraft/${SKYDUEL_1}_arena"))
        Files.writeString(Files.createDirectories(arena.resolve("region")).resolve("r.0.0.mca"), "chunks")
        val other = Files.createDirectories(dimensions.resolve("other/${TOWER_1}_x"))
        val lobby = Files.createDirectories(dimensions.resolve("minecraft/lobby"))
        val sweeper = deletingKeeper()

        sweeper.sweepFolders(dimensions)

        assertFalse(Files.exists(arena, LinkOption.NOFOLLOW_LINKS))
        assertFalse(Files.exists(other, LinkOption.NOFOLLOW_LINKS))
        assertTrue(Files.isDirectory(lobby))
        assertTrue(Files.isDirectory(dimensions.resolve("minecraft")))
        assertEquals(emptyList<String>(), warnings)
    }

    @Test
    fun `the startup sweep deletes nothing that only looks like a match world`(@TempDir root: Path) {
        val main = root.resolve("world")
        val dimensions = main.resolve("dimensions")
        val minecraft = Files.createDirectories(dimensions.resolve("minecraft"))
        Files.writeString(Files.createDirectories(main).resolve("level.dat"), "main")
        val outside = Files.createDirectories(root.resolve("outside"))
        Files.writeString(outside.resolve("keep.dat"), "keep")
        val outsideMatch = Files.createDirectories(root.resolve("elsewhere/${SKYDUEL_1}_far"))
        Files.writeString(outsideMatch.resolve("keep.dat"), "keep")
        val leftover = Files.createDirectories(minecraft.resolve("${SKYDUEL_2}_arena"))
        Files.createSymbolicLink(leftover.resolve("link"), outside)

        val survivors = listOf(
            Files.createDirectories(minecraft.resolve("${SKYDUEL_1}arena")),
            Files.createDirectories(minecraft.resolve("0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e0_arena")),
            Files.createDirectories(minecraft.resolve("0F0E6A2C-4B1D-4C8E-9A51-6D3F2B7C1E01_arena")),
            Files.createDirectories(minecraft.resolve("x${SKYDUEL_1}_arena")),
            Files.writeString(minecraft.resolve("${SKYDUEL_1}_file"), "a file"),
            Files.createSymbolicLink(minecraft.resolve("${SKYDUEL_1}_link"), outside),
            Files.createDirectories(minecraft.resolve("lobby/${SKYDUEL_1}_deep")),
            Files.createSymbolicLink(dimensions.resolve("linked"), outsideMatch.parent),
            Files.writeString(dimensions.resolve("${SKYDUEL_1}_top"), "a file"),
        )
        val sweeper = deletingKeeper()

        sweeper.sweepFolders(dimensions)

        assertFalse(Files.exists(leftover, LinkOption.NOFOLLOW_LINKS))
        for (path in survivors) assertTrue(Files.exists(path, LinkOption.NOFOLLOW_LINKS), "$path was deleted")
        assertEquals("keep", Files.readString(outside.resolve("keep.dat")))
        assertEquals("keep", Files.readString(outsideMatch.resolve("keep.dat")))
        assertEquals("main", Files.readString(main.resolve("level.dat")))
    }

    @Test
    fun `the startup sweep leaves a match world that is loaded`(@TempDir root: Path) {
        val dimensions = root.resolve("world/dimensions")
        val loaded = Files.createDirectories(dimensions.resolve("minecraft/${SKYDUEL_1}_arena"))
        val leftover = Files.createDirectories(dimensions.resolve("minecraft/${SKYDUEL_1}_old"))
        ops.worlds["${SKYDUEL_1}_arena"] = FakeWorld(loaded)
        val sweeper = deletingKeeper()

        sweeper.sweepFolders(dimensions)

        assertTrue(Files.isDirectory(loaded))
        assertFalse(Files.exists(leftover))
    }

    @Test
    fun `the startup sweep of a server without the directory does nothing`(@TempDir root: Path) {
        keeper.sweepFolders(root.resolve("world/dimensions"))

        assertEquals(emptyList<String>(), warnings)
    }

    @Test
    fun `the dimensions directory is the nearest one above the main world`() {
        assertEquals(Path.of("world/dimensions"), MatchWorldKeeper.dimensionsOf(Path.of("world/dimensions/minecraft/overworld")))
        assertEquals(Path.of("./world/dimensions"), MatchWorldKeeper.dimensionsOf(Path.of("./world/dimensions/minecraft/overworld")))
        assertEquals(
            Path.of("/data/survival/dimensions"),
            MatchWorldKeeper.dimensionsOf(Path.of("/data/survival/dimensions/minecraft/overworld")),
        )
        assertEquals(
            Path.of("dimensions/dimensions"),
            MatchWorldKeeper.dimensionsOf(Path.of("dimensions/dimensions/minecraft/overworld")),
        )
        assertEquals(
            Path.of("world/dimensions"),
            MatchWorldKeeper.dimensionsOf(Path.of("world/dimensions/minecraft/dimensions")),
        )
        assertEquals(null, MatchWorldKeeper.dimensionsOf(Path.of("world")))
        assertEquals(null, MatchWorldKeeper.dimensionsOf(Path.of("/data/world/minecraft/overworld")))
        assertEquals(null, MatchWorldKeeper.dimensionsOf(Path.of("/srv/dimensions/world/minecraft/overworld")), "too far up")
        assertEquals(null, MatchWorldKeeper.dimensionsOf(Path.of("/srv/dimensions/world/overworld/x/y")), "too far up")
        assertEquals(null, MatchWorldKeeper.dimensionsOf(Path.of("/srv/world/dimensions")), "the world's own folder")
        assertEquals(null, MatchWorldKeeper.dimensionsOf(Path.of("/srv/dimensions/overworld")), "one level short")
    }

    @Test
    fun `a dimensions directory further up is not swept`(@TempDir root: Path) {
        val main = Files.createDirectories(root.resolve("dimensions/world/minecraft/overworld"))
        val elsewhere = Files.createDirectories(root.resolve("dimensions/other/${SKYDUEL_1}_arena"))

        deletingKeeper().sweepFoldersOf(main)

        assertTrue(Files.isDirectory(elsewhere))
        assertEquals(1, warnings.size)
    }

    @Test
    fun `the startup sweep finds the leftovers from the main world's folder`(@TempDir root: Path) {
        val overworld = Files.createDirectories(root.resolve("survival/dimensions/minecraft/overworld"))
        Files.writeString(overworld.resolve("keep.dat"), "keep")
        val leftover = Files.createDirectories(root.resolve("survival/dimensions/minecraft/${SKYDUEL_1}_arena"))
        val nether = Files.createDirectories(root.resolve("survival/dimensions/minecraft/the_nether"))

        deletingKeeper().sweepFoldersOf(overworld)

        assertFalse(Files.exists(leftover))
        assertEquals("keep", Files.readString(overworld.resolve("keep.dat")))
        assertTrue(Files.isDirectory(nether))
        assertEquals(emptyList<String>(), warnings)
    }

    @Test
    fun `without a dimensions directory above the main world the startup sweep warns and deletes nothing`(@TempDir root: Path) {
        val main = Files.createDirectories(root.resolve("world"))
        val beside = Files.createDirectories(root.resolve("${SKYDUEL_1}_arena"))
        val inside = Files.createDirectories(main.resolve("minecraft/${SKYDUEL_1}_arena"))

        deletingKeeper().sweepFoldersOf(main)

        assertTrue(Files.isDirectory(beside))
        assertTrue(Files.isDirectory(inside))
        assertEquals(1, warnings.size)
        assertTrue(main.toString() in warnings.single(), warnings.single())
    }

    private fun deletingKeeper() = MatchWorldKeeper(
        ops = ops,
        isLive = { false },
        held = { false },
        seatOf = { null },
        toHolding = { sent += it },
        offTick = { offTick.addLast(it) },
        deleteTree = ::deleteTree,
        clockMillis = { now },
        warn = { message, _ -> warnings += message },
    )

    @Test
    fun `deleteTree deletes a link inside a world and not what it points to`(@TempDir root: Path) {
        val outside = Files.createDirectories(root.resolve("outside"))
        Files.writeString(outside.resolve("keep.dat"), "keep")
        val world = Files.createDirectories(root.resolve("${SKYDUEL_1}_arena"))
        Files.writeString(Files.createDirectories(world.resolve("data")).resolve("raids.dat"), "x")
        Files.createSymbolicLink(world.resolve("link"), outside)

        deleteTree(world)

        assertFalse(Files.exists(world, LinkOption.NOFOLLOW_LINKS))
        assertEquals("keep", Files.readString(outside.resolve("keep.dat")))
    }

    @Test
    fun `worldNames lists the loaded worlds of the match only`() {
        ops.create("${SKYDUEL_1}_b")
        ops.create("${SKYDUEL_1}_a")
        ops.create("${TOWER_1}_a")
        ops.create("lobby")
        val hosts = hostsWithWorlds()
        val match = startedMatch(hosts)

        assertEquals(listOf("${SKYDUEL_1}_a", "${SKYDUEL_1}_b"), match.worldNames())

        ops.worlds.remove("${SKYDUEL_1}_b")
        keeper.unloaded("${SKYDUEL_1}_b")

        assertEquals(listOf("${SKYDUEL_1}_a"), match.worldNames())
    }

    @Test
    fun `worldNames is empty once the match's worlds are unloaded`() {
        val hosts = hostsWithWorlds()
        val match = startedMatch(hosts) { ops.create(it.worldName("arena")) }
        assertEquals(listOf("${SKYDUEL_1}_arena"), match.worldNames())

        hosts.end(EndMatch.newBuilder().setId(12).setMatchId(SKYDUEL_1).build())
        while (pendingGlobal.isNotEmpty()) pendingGlobal.removeFirst().run()
        assertEquals(listOf("${SKYDUEL_1}_arena"), match.worldNames(), "loaded until the unload")

        keeper.tick()
        keeper.tick()

        assertEquals(listOf("${SKYDUEL_1}_arena"), ops.unloads)
        assertEquals(emptyList<String>(), match.worldNames())
    }

    private val pendingGlobal = ArrayDeque<Runnable>()

    private fun hostsWithWorlds(): MatchHosts {
        val hosts = MatchHosts(
            games = setOf("skyduel"),
            server = "arena-3",
            clockMillis = { now },
            heap = { CollectedHeap(4L shl 30, 0, 0) },
            onGlobal = { pendingGlobal.addLast(it) },
            onPlayer = { _, _ -> },
            changed = {},
            warn = { message, _ -> warnings += message },
            worldsOf = keeper::namesOf,
            seatChanges = object : SeatChanges {
                override fun seatsChanged(players: Collection<UUID>) = Unit

                override fun matchGone(match: String, players: List<UUID>) = keeper.retire(match)
            },
        )
        isLive = hosts::isLive
        held = hosts::holds
        return hosts
    }

    private fun startedMatch(hosts: MatchHosts, onEnd: (Match) -> Unit = {}, onStart: (Match) -> Unit = {}): Match {
        var started: Match? = null
        hosts.host("skyduel", object : MatchHost {
            override fun onStart(match: Match) {
                started = match
                onStart(match)
            }

            override fun onEnd(match: Match) = onEnd(match)
        })
        assertTrue(hosts.start(start(SKYDUEL_1)).ok)
        while (pendingGlobal.isNotEmpty()) pendingGlobal.removeFirst().run()
        return started!!
    }

    private fun start(matchId: String): StartMatch =
        StartMatch.newBuilder()
            .setId(11)
            .setMatch(
                ReportedMatch.newBuilder()
                    .setId(matchId)
                    .setGame("skyduel")
                    .setNumber(1)
                    .setState(MatchState.State.STARTING)
                    .setMaxPlayers(8),
            )
            .build()

    private companion object {
        const val SKYDUEL_1 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e01"
        const val SKYDUEL_2 = "0f0e6a2c-4b1d-4c8e-9a51-6d3f2b7c1e02"
        const val TOWER_1 = "7a3b5d1e-9c2f-4e6a-8b10-2d4f6a8c0e01"
        val ALICE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000a11c")
        val BOB: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-000000000b0b")
        val CAROL: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-0000000ca201")
        val DAVE: UUID = UUID.fromString("5c1f9a7e-0000-4000-8000-00000000da7e")
    }
}
