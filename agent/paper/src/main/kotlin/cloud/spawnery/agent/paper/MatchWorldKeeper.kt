package cloud.spawnery.agent.paper

import java.io.IOException
import java.nio.file.FileVisitResult
import java.nio.file.Files
import java.nio.file.LinkOption
import java.nio.file.NoSuchFileException
import java.nio.file.Path
import java.nio.file.SimpleFileVisitor
import java.nio.file.attribute.BasicFileAttributes
import java.util.UUID

/** The worlds of this server, keyed by the value of their key. Every method is called on the global region. */
interface WorldOps {
    fun loaded(): List<String>

    fun folder(world: String): Path?

    fun playersIn(world: String): List<UUID>

    fun setAutoSave(world: String, on: Boolean)

    /** See [ServerPlatform.unloadWorld]: [done] may run on a thread where no Bukkit call is allowed. */
    fun unload(world: String, done: (WorldUnload) -> Unit)
}

/**
 * The worlds of matches on this server: autosave off from their creation,
 * then, once their match is not live, everybody in them sent to the holding
 * world, the world unloaded and its folder deleted.
 *
 * [initialised], [retire], [tick] and [sweep] run on the global region,
 * [sweepFoldersOf] at enable; [unloaded], [namesOf], [sendsOut] and the
 * teleport checks on any thread. No call goes out under [lock].
 *
 * [isLive] decides teleports and who may stay; [held] (live, or ended and not
 * yet torn down) decides what the sweep leaves to [retire]. A player whose
 * seat ([seatOf]: a present one, or the match a moving one goes to) is in
 * another live match stays in a closing world, since that match's host or
 * the switch into it is placing them, and the unload waits.
 */
class MatchWorldKeeper(
    private val ops: WorldOps,
    private val isLive: (String) -> Boolean,
    private val held: (String) -> Boolean,
    private val seatOf: (UUID) -> String?,
    private val toHolding: (UUID) -> Unit,
    private val offTick: (Runnable) -> Unit,
    private val deleteTree: (Path) -> Unit,
    private val clockMillis: () -> Long,
    private val warn: (String, Throwable?) -> Unit,
) {
    private class Tracked(val name: String, val match: String, var folder: Path?) {
        var loaded = true
        var closing = false
        var waited = false
        var inFlight = false
        var inFlightSince = 0L
        var attempts = 0
        var warnedUnanswered = false
        var failingSince = -1L
        var slow = false
        var abandoned = false
    }

    private val lock = Any()
    private val worlds = HashMap<String, Tracked>()
    private var shut = false

    /** [autoSaveOff] acts on the world the caller holds, which the server may not list yet. */
    fun initialised(world: String, autoSaveOff: () -> Unit) {
        val match = MatchWorlds.matchOf(world) ?: return
        if (synchronized(lock) { shut }) return
        autoSaveOff()
        val folder = ops.folder(world)
        synchronized(lock) {
            val known = worlds[world]
            if (known == null || known.abandoned) {
                worlds[world] = Tracked(world, match, folder)
            } else {
                known.loaded = true
                if (folder != null) known.folder = folder
            }
        }
    }

    fun unloaded(world: String) {
        synchronized(lock) { worlds[world]?.loaded = false }
    }

    fun namesOf(match: String): List<String> =
        synchronized(lock) { worlds.values.filter { it.match == match && it.loaded }.map { it.name } }

    fun refusesTeleportInto(world: String): Boolean {
        val match = MatchWorlds.matchOf(world) ?: return false
        if (synchronized(lock) { worlds[world]?.closing == true }) return true
        return !isLive(match)
    }

    fun refusesTeleport(from: String, to: String): Boolean {
        val match = MatchWorlds.matchOf(to) ?: return false
        return MatchWorlds.matchOf(from) != match && refusesTeleportInto(to)
    }

    /** Whether [player], standing in [world], goes to the holding world. */
    fun sendsOut(player: UUID, world: String): Boolean {
        val match = MatchWorlds.matchOf(world) ?: return false
        return refusesTeleportInto(world) && !placedElsewhere(player, match)
    }

    private fun placedElsewhere(player: UUID, match: String): Boolean =
        seatOf(player)?.let { it != match && isLive(it) } == true

    fun retire(match: String) {
        val closed = synchronized(lock) {
            if (shut) return
            worlds.values.filter { it.match == match }.mapNotNull(::close)
        }
        sendOut(closed)
    }

    fun tick() {
        val now = clockMillis()
        val due = mutableListOf<Tracked>()
        val overdue = mutableListOf<Tracked>()
        val unanswered = mutableListOf<Tracked>()
        synchronized(lock) {
            if (shut) return
            for (world in worlds.values) {
                if (!world.closing || world.abandoned) continue
                val waited = world.waited
                world.waited = true
                if (!waited) continue
                if (world.inFlight) {
                    if (now - world.inFlightSince < UNANSWERED_MILLIS) continue
                    world.inFlight = false
                    if (!world.warnedUnanswered) {
                        world.warnedUnanswered = true
                        unanswered += world
                    }
                }
                if (world.slow) continue
                if (world.failingSince >= 0 && now - world.failingSince >= SLOW_AFTER_MILLIS) {
                    world.slow = true
                    overdue += world
                } else {
                    due += world
                }
            }
        }
        for (world in unanswered) {
            warn("spawnery has had no answer for ${UNANSWERED_MILLIS / 1000} s to unloading world ${world.name} of an ended match; it asks again", null)
        }
        if (due.isEmpty() && overdue.isEmpty()) return
        val loaded = ops.loaded().toSet()
        for (world in overdue) {
            val players = if (world.name in loaded) ops.playersIn(world.name) else emptyList()
            warn(
                "spawnery could not unload world ${world.name} of an ended match for ${SLOW_AFTER_MILLIS / 1000} s" +
                    " (players inside: ${players.ifEmpty { "none" }}); it tries again every $SWEEP_SECONDS s",
                null,
            )
        }
        for (world in due) attempt(world, loaded)
    }

    fun sweep() {
        val loaded = ops.loaded()
        val untracked = synchronized(lock) {
            if (shut) return
            loaded.filter { MatchWorlds.matchOf(it) != null && it !in worlds }
        }
        untracked.forEach { initialised(it) { ops.setAutoSave(it, false) } }
        val loadedSet = loaded.toSet()
        val known = synchronized(lock) {
            worlds.values.removeIf { it.abandoned && it.name !in loadedSet }
            worlds.values.forEach { if (it.name !in loadedSet) it.loaded = false }
            worlds.values.toList()
        }
        val notLive = known.map { it.match }.distinct().filterNot(held).toSet()
        val (closed, slow) = synchronized(lock) {
            if (shut) return
            val current = known.filter { worlds[it.name] === it }
            current.filter { it.match in notLive }.mapNotNull(::close) to
                current.filter { it.slow && !it.inFlight && !it.abandoned }
        }
        sendOut(closed)
        slow.forEach { attempt(it, loadedSet) }
    }

    fun sweepFoldersOf(mainWorld: Path) {
        val dimensions = dimensionsOf(mainWorld)
        if (dimensions == null) {
            warn("spawnery expected the main world's folder at <level-name>/dimensions/<namespace>/<name>, found $mainWorld; folders of ended matches are not deleted at startup", null)
            return
        }
        sweepFolders(dimensions)
    }

    fun sweepFolders(dimensions: Path) {
        if (!Files.isDirectory(dimensions)) return
        val loaded = ops.loaded().toSet()
        try {
            Files.newDirectoryStream(dimensions).use { namespaces ->
                for (namespace in namespaces) {
                    if (!Files.isDirectory(namespace, LinkOption.NOFOLLOW_LINKS)) continue
                    Files.newDirectoryStream(namespace).use { entries ->
                        for (entry in entries) {
                            val name = entry.fileName.toString()
                            if (MatchWorlds.matchOf(name) == null || name in loaded) continue
                            if (!Files.isDirectory(entry, LinkOption.NOFOLLOW_LINKS)) continue
                            delete(entry)
                        }
                    }
                }
            }
        } catch (e: Exception) {
            warn("spawnery could not look for folders of ended matches in $dimensions", e)
        }
    }

    fun shutDown() {
        synchronized(lock) { shut = true }
    }

    // Under the lock.
    private fun close(world: Tracked): Tracked? {
        if (world.closing || world.abandoned) return null
        world.closing = true
        world.waited = false
        return world.takeIf { it.loaded }
    }

    private fun sendOut(worlds: List<Tracked>) {
        for (world in worlds) sendOut(world, ops.playersIn(world.name))
    }

    private fun sendOut(world: Tracked, players: List<UUID>) {
        players.filterNot { placedElsewhere(it, world.match) }.forEach(toHolding)
    }

    private fun attempt(world: Tracked, loaded: Set<String>) {
        if (world.name !in loaded) {
            if (forget(world)) world.folder?.let(::deleteOffTick)
            return
        }
        val players = ops.playersIn(world.name)
        if (players.isNotEmpty()) {
            sendOut(world, players)
            failed(world)
            return
        }
        val folder = ops.folder(world.name) ?: world.folder
        val now = clockMillis()
        val attempt = synchronized(lock) {
            world.inFlight = true
            world.inFlightSince = now
            ++world.attempts
        }
        ops.unload(world.name) { result -> answered(world, attempt, folder, result) }
    }

    // An attempt given up as unanswered may still answer; only its UNLOADED counts.
    private fun answered(world: Tracked, attempt: Int, folder: Path?, result: WorldUnload) {
        when (result) {
            WorldUnload.UNLOADED -> {
                if (forget(world) && folder != null && !synchronized(lock) { shut }) deleteOffTick(folder)
            }
            WorldUnload.REFUSED -> {
                if (!synchronized(lock) { latest(world, attempt) }) return
                failed(world)
            }
            WorldUnload.STOPPED -> synchronized(lock) {
                if (latest(world, attempt)) world.abandoned = true
            }
        }
    }

    // Under the lock.
    private fun latest(world: Tracked, attempt: Int): Boolean {
        if (world.attempts != attempt) return false
        world.inFlight = false
        return true
    }

    private fun failed(world: Tracked) {
        val now = clockMillis()
        synchronized(lock) { if (world.failingSince < 0) world.failingSince = now }
    }

    private fun forget(world: Tracked): Boolean = synchronized(lock) { worlds.remove(world.name, world) }

    private fun deleteOffTick(folder: Path) {
        try {
            offTick(Runnable { delete(folder) })
        } catch (e: Exception) {
            warn("spawnery could not schedule the deletion of $folder; the next start deletes it", e)
        }
    }

    private fun delete(folder: Path) {
        try {
            deleteTree(folder)
        } catch (e: Exception) {
            warn("spawnery could not delete the folder $folder of an ended match; the next start tries again", e)
        }
    }

    companion object {
        private const val SLOW_AFTER_MILLIS = 30_000L
        private const val UNANSWERED_MILLIS = 30_000L
        private const val SWEEP_SECONDS = 30
        const val SWEEP_TICKS = SWEEP_SECONDS * 20L

        /**
         * The main world's folder is `<level-name>/dimensions/minecraft/overworld`, and every
         * world's lies under the same `dimensions` (read in Purpur 2661 and Canvas 991:
         * `DimensionType.getStorageFolder`). Null for any other shape, since what this returns
         * is swept at every start.
         */
        fun dimensionsOf(mainWorld: Path): Path? =
            mainWorld.parent?.parent?.takeIf { it.fileName?.toString() == "dimensions" }
    }
}

/** Deletes [root] and everything under it; a symbolic link is deleted, never followed. */
fun deleteTree(root: Path) {
    Files.walkFileTree(
        root,
        object : SimpleFileVisitor<Path>() {
            override fun visitFile(file: Path, attrs: BasicFileAttributes): FileVisitResult {
                Files.delete(file)
                return FileVisitResult.CONTINUE
            }

            override fun visitFileFailed(file: Path, exc: IOException): FileVisitResult {
                if (exc !is NoSuchFileException) throw exc
                return FileVisitResult.CONTINUE
            }

            override fun postVisitDirectory(dir: Path, exc: IOException?): FileVisitResult {
                if (exc != null) throw exc
                Files.delete(dir)
                return FileVisitResult.CONTINUE
            }
        },
    )
}
