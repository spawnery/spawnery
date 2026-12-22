package cloud.spawnery.agent.paper

import cloud.spawnery.agent.api.AttachedWorld
import cloud.spawnery.agent.monotonicMillis
import java.io.IOException
import java.nio.file.Files
import java.nio.file.NoSuchFileException
import java.nio.file.Path
import java.nio.file.StandardCopyOption
import java.nio.file.attribute.FileTime
import java.util.UUID
import java.util.concurrent.CompletableFuture
import java.util.concurrent.CompletionException
import java.util.concurrent.CompletionStage
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executor
import java.util.concurrent.Executors

/**
 * The game server's side of the volume spawnery-worldsync attaches worlds in.
 * [root] is null on a server whose group names no group to attach from.
 */
class AttachedWorlds(
    private val root: Path?,
    private val clock: () -> Long = ::monotonicMillis,
    private val sleep: (Long) -> Unit = Thread::sleep,
    // Never shut down: a detach still waits for its upload while the server
    // stops, and the threads are daemons.
    private val pool: Executor = Executors.newCachedThreadPool { task ->
        Thread(task, "spawnery-attached-worlds").apply { isDaemon = true }
    },
) {
    private val taken = ConcurrentHashMap.newKeySet<String>()

    /** Gives up what an earlier run of this container still asks for. */
    fun clear() {
        val want = root?.resolve(WANT_DIR) ?: return
        Files.newDirectoryStream(want).use { files -> files.forEach(Files::deleteIfExists) }
    }

    fun attach(key: String): CompletionStage<AttachedWorld> {
        val root = root ?: return refused("REFUSED: this server's group sets no spec.matches.attachWorldsOf")
        if (!KEY.matches(key)) return refused("REFUSED: \"$key\" is not a key: lower-case letters, digits and dashes, at most 63")
        if (!taken.add(key)) return refused("UNAVAILABLE: this server has the world attached already")
        return CompletableFuture.supplyAsync({
            try {
                open(root, key)
            } catch (t: Throwable) {
                runCatching { Files.deleteIfExists(want(root, key)) }
                taken.remove(key)
                throw failure(t)
            }
        }, pool).minimalCompletionStage()
    }

    private fun open(root: Path, key: String): AttachedWorld {
        val directory = root.resolve(WORLDS_DIR).resolve(key)
        val control = directory.resolve(WorldSync.CONTROL_DIR)
        val stale = writtenAt(control.resolve(WorldSync.FAILED_FILE))
        val attempt = UUID.randomUUID().toString()
        val tmp = root.resolve(WANT_DIR).resolve(".$key.tmp")
        Files.writeString(tmp, attempt)
        Files.move(tmp, want(root, key), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)

        val deadline = clock() + ATTACH_TIMEOUT_MILLIS
        while (clock() < deadline) {
            read(root.resolve(REFUSED_DIR).resolve(key))?.let { answer ->
                if (answer.startsWith("$attempt ")) throw IllegalStateException(answer.removePrefix("$attempt "))
            }
            val failed = control.resolve(WorldSync.FAILED_FILE)
            if (writtenAt(failed) != stale) read(failed)?.let { unavailable(it) }
            if (read(control.resolve(WorldSync.READY_FILE)) == attempt) return Attached(root, key, directory, control)
            sleep(WorldSync.POLL_MILLIS)
        }
        unavailable("the world was not ready after ${ATTACH_TIMEOUT_MILLIS / 60_000} minutes")
    }

    private inner class Attached(
        private val root: Path,
        private val key: String,
        private val directory: Path,
        private val control: Path,
    ) : AttachedWorld {
        private val sync = WorldSync(control, clock = clock, sleep = sleep)
        private var last: CompletableFuture<Void> = CompletableFuture.completedFuture(null)
        private var detached: CompletionStage<Void>? = null

        override fun key(): String = key

        override fun directory(): Path = directory

        @Synchronized
        override fun snapshot(): CompletionStage<Void> {
            if (detached != null) return refused("UNAVAILABLE: the world is detached")
            return next {
                failIfLost()
                val seq = sync.nextSequence()
                sync.requestSnapshot(seq, SNAPSHOT_TIMEOUT_MILLIS)
                when (val outcome = sync.awaitSnapshot(seq, SNAPSHOT_TIMEOUT_MILLIS)) {
                    WorldSync.Outcome.Ready -> Unit
                    is WorldSync.Outcome.Failed -> unavailable(outcome.reason)
                    WorldSync.Outcome.TimedOut -> unavailable("no answer after ${SNAPSHOT_TIMEOUT_MILLIS / 1000} seconds")
                }
            }
        }

        @Synchronized
        override fun detach(): CompletionStage<Void> = detached ?: next {
            try {
                // Before the want file goes: the node agent may then remove
                // the directory, and failed with it.
                try {
                    failIfLost()
                } finally {
                    Files.deleteIfExists(want(root, key))
                }
                while (Files.exists(directory)) {
                    failIfLost()
                    sleep(WorldSync.POLL_MILLIS)
                }
            } finally {
                taken.remove(key)
            }
        }.also { detached = it }

        private fun failIfLost() {
            read(control.resolve(WorldSync.FAILED_FILE))?.let { unavailable(it) }
        }

        private fun next(work: () -> Unit): CompletionStage<Void> {
            last = last.handle { _, _ -> }.thenRunAsync({
                try {
                    work()
                } catch (t: Throwable) {
                    throw failure(t)
                }
            }, pool)
            return last.minimalCompletionStage()
        }
    }

    companion object {
        const val ENV_ATTACH_WORLDS = "SPAWNERY_ATTACH_WORLDS"
        const val WANT_DIR = "want"
        const val WORLDS_DIR = "worlds"
        const val REFUSED_DIR = "refused"

        const val ATTACH_TIMEOUT_MILLIS = 10 * 60_000L
        const val SNAPSHOT_TIMEOUT_MILLIS = 60_000L

        private val KEY = Regex("[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?")

        private fun want(root: Path, key: String): Path = root.resolve(WANT_DIR).resolve(key)

        private fun read(file: Path): String? =
            try {
                Files.readString(file).trim()
            } catch (_: NoSuchFileException) {
                null
            }

        private fun writtenAt(file: Path): FileTime? =
            try {
                Files.getLastModifiedTime(file)
            } catch (_: NoSuchFileException) {
                null
            }

        private fun unavailable(reason: String): Nothing = throw IllegalStateException("UNAVAILABLE: $reason")

        /** [IllegalStateException] in the shape of every other stage, unwrapped by whoever joins. */
        private fun failure(t: Throwable): Throwable = CompletionException(
            if (t is IOException) IllegalStateException("UNAVAILABLE: $t", t) else t,
        )

        private fun <T> refused(message: String): CompletionStage<T> =
            CompletableFuture.failedStage(IllegalStateException(message))
    }
}
