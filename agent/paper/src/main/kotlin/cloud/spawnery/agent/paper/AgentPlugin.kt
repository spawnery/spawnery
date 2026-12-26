package cloud.spawnery.agent.paper

import cloud.spawnery.agent.CloudConnector
import cloud.spawnery.agent.CloudEvents
import cloud.spawnery.agent.cloudCommand
import cloud.spawnery.agent.FullBypass
import cloud.spawnery.agent.MirrorApi
import cloud.spawnery.agent.ReadinessGate
import cloud.spawnery.agent.Requests
import cloud.spawnery.agent.NetworkMirror
import cloud.spawnery.agent.api.ServerSelf
import cloud.spawnery.agent.api.Spawnery
import cloud.spawnery.agent.BearerCredentials
import cloud.spawnery.agent.Environment
import cloud.spawnery.agent.Feed
import cloud.spawnery.agent.FeedLevels
import cloud.spawnery.agent.LuckPermsContexts
import cloud.spawnery.agent.LuckPermsFeedLevels
import cloud.spawnery.agent.OperatorChannel
import cloud.spawnery.agent.SessionLoop
import cloud.spawnery.agent.TokenSource
import cloud.spawnery.agent.collectedHeap
import cloud.spawnery.agent.pb.CloudRequest
import cloud.spawnery.agent.pb.EventInterest
import cloud.spawnery.agent.pb.ExecuteCommand
import cloud.spawnery.agent.pb.OperatorToServer
import cloud.spawnery.agent.pb.ServerMessage
import io.papermc.paper.plugin.lifecycle.event.types.LifecycleEvents
import org.bukkit.Bukkit
import org.bukkit.GameRules
import org.bukkit.World
import org.bukkit.event.EventHandler
import org.bukkit.event.EventPriority
import org.bukkit.event.HandlerList
import org.bukkit.event.Listener
import org.bukkit.event.player.PlayerJoinEvent
import org.bukkit.event.player.PlayerQuitEvent
import org.bukkit.event.server.ServerLoadEvent
import org.bukkit.plugin.java.JavaPlugin
import java.nio.file.Files
import java.nio.file.Path
import java.util.UUID
import java.util.concurrent.CompletableFuture
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.TimeUnit
import java.util.logging.Level

/**
 * The only class in this plugin that touches Bukkit, so every other unit can
 * be tested without a server.
 */
class AgentPlugin : JavaPlugin(), Listener {
    private val state = ServerState()

    private val readiness = ReadinessGate {
        if (state.markReady()) {
            loop?.send(role.ready())
        }
    }
    private val mirror = NetworkMirror()

    private val loginGate = LoginGateSwitch(
        register = {
            LoginGateListener(System.getenv("SPAWNERY_GROUP") ?: "", mirror, state, log = logger::info)
                .also { server.pluginManager.registerEvents(it, this) }
        },
        unregister = HandlerList::unregisterAll,
    )

    private val connector = CloudConnector(
        Requests(timeoutMillis = CloudConnector.TIMEOUT_MILLIS),
        sendRequest = { request ->
            val loop = this.loop
                ?: throw IllegalStateException("this agent has no session to the operator")
            loop.send(ServerMessage.newBuilder().setCloudRequest(request).build())
        },
        bypass = FullBypass(mirror) { id, node ->
            server.getPlayer(id)?.let { explicitlyGranted(it.isPermissionSet(node), it.hasPermission(node)) } ?: false
        }::appliesTo,
    )
    private val feedLevels = FeedLevels(LuckPermsFeedLevels.storeIfPresent())
    private val feed = Feed(PaperAudience, feedLevels, format = mirror::feedFormat)
    private val events = CloudEvents()

    private val wayOut = WayOut(::monotonicMillis)
    @Volatile
    private var holding: HoldingWorld? = null

    @Volatile
    private var sight: VisibilityListener? = null

    private val switchSkip = SwitchReplay.skipFrom(System.getenv(SwitchReplay.ENV_SKIP))

    @Volatile
    private var bukkitSwitching: Switching? = null

    private val switching = object : Switching {
        private fun now() = bukkitSwitching ?: Switching.NONE

        override fun whenAlive(player: UUID, then: Runnable) = now().whenAlive(player, then)

        override fun after(player: UUID, ticks: Long, then: Runnable) = now().after(player, ticks, then)

        override fun replayQuit(player: UUID) = now().replayQuit(player)

        override fun toHolding(player: UUID, then: Runnable) = now().toHolding(player, then)

        override fun replayJoin(player: UUID) = now().replayJoin(player)
    }

    private val seatChanges = object : SeatChanges {
        override fun seatsChanged(players: Collection<UUID>) {
            sight?.seatsChanged(players)
        }

        override fun matchGone(match: String, players: List<UUID>) {
            val holding = holding ?: return
            for (id in players) {
                val player = server.getPlayer(id) ?: continue
                holding.send(this@AgentPlugin, player) { matchHosts.seatedHere(id) }
            }
            worldKeeper.retire(match)
        }
    }

    private val worldKeeper: MatchWorldKeeper by lazy {
        MatchWorldKeeper(
            ops = BukkitWorldOps(server, platform),
            isLive = { matchHosts.isLive(it) },
            held = { matchHosts.holds(it) },
            seatOf = matchHosts::heldSeatOf,
            toHolding = { id ->
                val holding = holding
                val player = server.getPlayer(id)
                if (holding != null && player != null) {
                    holding.send(this, player) { !worldKeeper.sendsOut(id, player.world.keyValue()) }
                }
            },
            offTick = { task -> server.asyncScheduler.runNow(this) { task.run() } },
            deleteTree = ::deleteTree,
            clockMillis = ::monotonicMillis,
            warn = { message, error -> logger.log(Level.WARNING, message, error) },
        )
    }

    private val matchHosts: MatchHosts = MatchHosts(
        games = MatchHosts.gamesFrom(System.getenv(MatchHosts.ENV_GAMES)),
        server = System.getenv("SPAWNERY_SERVER") ?: "",
        clockMillis = ::monotonicMillis,
        heap = ::collectedHeap,
        onGlobal = { server.globalRegionScheduler.execute(this, it) },
        // Paper's PlayerList keeps players by UUID in a plain HashMap (read in
        // the bytecode of Paper 26.3 build 271), so getPlayer is not safe off
        // the main thread, and this order arrives on a gRPC thread.
        onPlayer = { player, task ->
            server.globalRegionScheduler.execute(this) { onRegionOf(player, task) }
        },
        changed = { matchMessages.report() },
        warn = { message, error -> logger.log(Level.WARNING, message, error) },
        acceptsJoins = connector::acceptsJoins,
        worldsOf = { worldKeeper.namesOf(it) },
        seatChanges = seatChanges,
        switching = switching,
        serverMaxPlayers = { Bukkit.getMaxPlayers() },
    )
    private val matchMessages: MatchMessages = MatchMessages(matchHosts) { loop?.send(it) }

    private val role = ServerRole(
        state, mirror, connector, feed, events, Bukkit.getVersion(), ::execute,
        startMatch = matchMessages::start,
        endMatch = matchMessages::end,
        reportMatches = matchMessages::report,
        seatPlayer = matchMessages::seat,
        releaseSeat = matchHosts::release,
        worldView = { features.available(WORLD_VIEW) },
        watchWorld = { worldWatch.onWatch(it) },
    )

    // Not around the session loop, readiness or the player count: without
    // them the operator never sees this server, so they fail the enable.
    private val features = Features { logger.warning(it) }

    private val viewedWorlds by lazy { BukkitViewedWorlds(this) { features.guard(WORLD_VIEW, block = it) } }
    private val worldWatch: WorldWatch by lazy {
        WorldWatch(viewedWorlds, System::nanoTime, state::mspt, { loop?.ready() ?: false }) { loop?.send(it) }
    }

    private fun startWorldView() {
        viewedWorlds.probe()
        server.globalRegionScheduler.runAtFixedRate(this, {
            features.guard(WORLD_VIEW) {
                try {
                    worldWatch.tick()
                } catch (e: Exception) {
                    // The operator's next message starts it again, so this is not logged every tick.
                    worldWatch.rest()
                    logger.log(Level.WARNING, "spawnery could not read the world somebody is looking at", e)
                }
            }
        }, 1L, 1L)
    }

    private fun execute(command: ExecuteCommand) {
        scheduleCommand(
            command,
            schedule = { server.globalRegionScheduler.execute(this, it) },
            run = {
                runCommand(command) { line, feedback ->
                    server.dispatchCommand(server.createCommandSender { feedback(it) }, line)
                }
            },
            answer = { loop?.send(ServerMessage.newBuilder().setExecuteOutcome(it).build()) },
        )
    }

    /**
     * Null on a new stream: the operator assumes "no" for a session it has
     * never seen, so a renewal must be told again even if nothing changed.
     */
    @Volatile
    private var lastInterest: Boolean? = null
    private lateinit var scheduler: ScheduledExecutorService
    private var loop: SessionLoop<ServerMessage, OperatorToServer>? = null

    private val worldSync: WorldSync? =
        if (System.getenv(WorldSync.ENV_ENABLED) == "1") {
            WorldSync(Path.of(System.getProperty("user.dir"), WorldSync.CONTROL_DIR))
        } else {
            null
        }
    private var snapshotSeq = 0L
    private var snapshotInFlight = false

    private val platform by lazy { Platforms.detect(this, server.javaClass.classLoader) }
    private val tickSampler = TickSampler({ platform.ticks() }, state::sampleTicks) { e ->
        logger.log(Level.WARNING, "spawnery could not read the tick rate; this is logged once", e)
    }

    private fun startSnapshots() {
        val sync = worldSync ?: return
        snapshotSeq = sync.nextSequence() - 1
        val millis = WorldSync.parseInterval(System.getenv(WorldSync.ENV_INTERVAL)) ?: DEFAULT_SNAPSHOT_MILLIS
        val ticks = millis / 50
        server.globalRegionScheduler.runAtFixedRate(this, {
            features.guard(WORLD_SNAPSHOTS) { snapshot(sync) }
        }, ticks, ticks)
    }

    private val regionWrites by lazy {
        RegionWrites.locate(server.javaClass.classLoader).also {
            if (!it.available) {
                logger.info("spawnery world sync: no chunk system queue to wait on; snapshots save with flush on the main thread")
            }
        }
    }

    /**
     * Global region thread: freeze saving and start every save. Off it: wait
     * for the saves and their writes, then ask. A server whose write queue
     * cannot be waited on saves with flush, which waits on the global region
     * thread instead.
     */
    private fun snapshot(sync: WorldSync) {
        if (snapshotInFlight) return
        snapshotInFlight = true
        val deadline = monotonicMillis() + SNAPSHOT_WAIT_MILLIS
        val autosave = server.worlds.associateWith { it.isAutoSave }
        val restore = Runnable {
            autosave.forEach { (world, on) -> world.isAutoSave = on }
            snapshotInFlight = false
        }
        val writes = regionWrites
        val seq: Long
        val levels: List<Any>
        val saves: List<CompletableFuture<*>>
        try {
            autosave.keys.forEach { it.isAutoSave = false }
            if (writes.available) {
                server.dispatchCommand(server.consoleSender, "save-all")
                levels = server.worlds.map { it.javaClass.getMethod("getHandle").invoke(it) }
            } else {
                server.dispatchCommand(server.consoleSender, "save-all flush")
                levels = emptyList()
            }
            saves = platform.saveRegions()
            seq = ++snapshotSeq
        } catch (t: Throwable) {
            restore.run()
            logger.log(Level.WARNING, "spawnery world sync: could not save for a snapshot", t)
            return
        }
        server.asyncScheduler.runNow(this) {
            val outcome: Any = try {
                SnapshotWait.freeze(
                    saves,
                    deadline,
                    ::monotonicMillis,
                    flush = { if (levels.isNotEmpty()) writes.await(levels) },
                    copy = { left ->
                        sync.requestSnapshot(seq, left)
                        sync.awaitSnapshot(seq, left)
                    },
                )
            } catch (t: Throwable) {
                t
            }
            server.globalRegionScheduler.execute(this, Runnable {
                restore.run()
                if (outcome != WorldSync.Outcome.Ready) {
                    logger.warning("spawnery world sync: snapshot $seq: $outcome")
                }
            })
        }
    }

    override fun onEnable() {
        when (val env = Environment.from(System::getenv, Path.of(AGENT_DIR))) {
            is Environment.Dormant -> {
                logger.info("spawnery agent dormant: ${env.reason}")
                features.guard(WORLD_SNAPSHOTS) { startSnapshots() }
                return
            }

            is Environment.Configured -> {
                // Installed after the mirror exists and before the loop starts,
                // so no plugin holds an API whose mirror fills unannounced.
                val self = object : ServerSelf {
                    override fun name(): String = System.getenv("SPAWNERY_SERVER") ?: ""
                    override fun group(): String = System.getenv("SPAWNERY_GROUP") ?: ""
                    override fun network(): String = System.getenv("SPAWNERY_NETWORK") ?: ""
                    override fun slots(): Int = state.slots
                }
                val attached = AttachedWorlds(System.getenv(AttachedWorlds.ENV_ATTACH_WORLDS)?.let(Path::of))
                features.guard("attached worlds") { attached.clear() }
                val api = MirrorApi(
                    mirror, self, connector, events, readiness, state::setPlayable,
                    hosting = matchHosts, attach = attached::attach,
                )
                features.guard("the plugin API") {
                    Spawnery.install(api)
                    // The only outward sign that the install ran; it leaves no
                    // trace on the wire.
                    logger.info(
                        "spawnery API installed for network ${self.network()} group ${self.group()}",
                    )
                }
                features.guard(CLOUD_COMMAND) {
                    // Paper accepts a Brigadier node only inside the COMMANDS
                    // lifecycle event; a direct call from onEnable throws.
                    lifecycleManager.registerEventHandler(LifecycleEvents.COMMANDS) { event ->
                        features.guard(CLOUD_COMMAND) {
                            event.registrar().register(
                                cloudCommand(
                                    api, PaperSource, feedLevels, mirror::feedFormat,
                                    games = mirror::games, join = connector::join,
                                    serverOf = { id -> self.name().takeIf { server.getPlayer(id) != null } },
                                ).build(),
                                "Spawnery cloud commands",
                            )
                        }
                    }
                }
                features.guard("LuckPerms contexts") {
                    LuckPermsContexts.registerIfPresent(self, logger::info, logger::warning)
                }
                if (matchHosts.listsGames) {
                    server.pluginManager.registerEvents(SeatDoorListener(matchHosts, logger::info), this)
                    logger.info("spawnery: this server hosts matches; a login without a seat is refused")
                    holdIn(server.worlds[0])
                    keepMatchWorlds(server.worlds[0])
                    server.pluginManager.registerEvents(MatchChatListener(this, matchHosts::seatOf, matchHosts::presentIn), this)
                    logger.info("spawnery: chat, /me, team messages, deaths and advancements reach the sender's match only; joins and quits are not announced")
                    val portals = PortalListener(PortalRule(server.worlds[0].keyValue(), worldKeeper::refusesTeleportInto), server::getWorld)
                    server.pluginManager.registerEvents(portals, this)
                    platform.listenToPortals(this, portals)
                    logger.info("spawnery: a portal in a match's worlds leads only within its set, and one in the holding world nowhere")
                    val respawns = RespawnListener(RespawnRule(matchHosts::seatOf), portals)
                    server.pluginManager.registerEvents(respawns, this)
                    platform.listenToRespawns(this, respawns)
                    logger.info("spawnery: a respawn that would leave the player's match lands at the spawn of the world they died in")
                }

                scheduler = Executors.newSingleThreadScheduledExecutor { runnable ->
                    Thread(runnable, "spawnery-agent").apply { isDaemon = true }
                }

                val session = SessionLoop(
                    // Read per attempt rather than once: see Environment.Configured.
                    channels = {
                        OperatorChannel.build(env.endpoint, Files.readAllBytes(env.caBundlePath))
                    },
                    credentials = BearerCredentials.of(TokenSource(env.tokenPath)),
                    role = role,
                    scheduler = scheduler,
                    version = pluginMeta.version,
                    // SessionLoop retries forever and never escalates; WARNING keeps
                    // an unreachable operator visible without calling the server
                    // itself unhealthy.
                    log = { message, error -> logger.log(Level.WARNING, message, error) },
                    // The operator retires a displaced stream on its own
                    // schedule, so a renewal is routine.
                    note = { message -> logger.log(Level.INFO, message) },
                    // The connector fails what is in flight rather than resending,
                    // since only the caller knows whether a repeat is safe; the
                    // interest is forgotten because the operator assumes "no" for
                    // a new session.
                    onStreamChanged = {
                        connector.onStreamChanged()
                        lastInterest = null
                        // Even when empty: the operator waits on a server it has not heard a report from.
                        matchMessages.report()
                    },
                    expireRequests = connector::expire,
                )
                loop = session

                server.pluginManager.registerEvents(this, this)

                features.guard("tick reports") {
                    logger.info("spawnery tick reports from ${platform.javaClass.name}")
                }

                // Bukkit.getOnlinePlayers() is not thread-safe, so the count is
                // sampled on the global region thread.
                server.globalRegionScheduler.runAtFixedRate(this, {
                    state.sample(Bukkit.getOnlinePlayers().size, Bukkit.getMaxPlayers())
                    features.guard("the login gate") { updateLoginGate() }
                    tickSampler.sample()
                    // Recomputed every tick rather than subscribing to joins,
                    // leaves and permission changes separately.
                    reportInterest(tickChatFeed(features, feed, events.size()))
                    matchHosts.tick()
                    if (matchHosts.listsGames) worldKeeper.tick()
                }, 1L, SAMPLE_TICKS)

                if (matchHosts.listsGames) {
                    server.globalRegionScheduler.runAtFixedRate(
                        this,
                        { worldKeeper.sweep() },
                        MatchWorldKeeper.SWEEP_TICKS,
                        MatchWorldKeeper.SWEEP_TICKS,
                    )
                }

                // The timer's first run comes after onEnable returns, and the
                // operator asks for a report at once; unsampled, a fresh server
                // would announce zero free slots.
                state.sample(Bukkit.getOnlinePlayers().size, Bukkit.getMaxPlayers())

                // Before the session: its Hello says whether this server can show its worlds.
                features.guard(WORLD_VIEW) { startWorldView() }

                session.start()
                logger.info("spawnery agent connecting to ${env.endpoint}")
                features.guard(WORLD_SNAPSHOTS) { startSnapshots() }
            }
        }
    }

    // On the global region. The server retires a task that comes due while its player is removed from the
    // world, as a dead one is from the end of the death animation to the respawn.
    private fun onRegionOf(player: UUID, task: Runnable) {
        server.getPlayer(player)?.scheduler?.run(this, { task.run() }) { later(player, 20L, task) }
    }

    private fun later(player: UUID, ticks: Long, task: Runnable) {
        server.globalRegionScheduler.runDelayed(this, { onRegionOf(player, task) }, ticks)
    }

    private fun holdIn(main: World) {
        // The spawn is a block position; vanilla stands a player in the middle of it.
        val holding = HoldingWorld(main.name) { main.spawnLocation.add(0.5, 0.0, 0.5) }
        this.holding = holding
        server.globalRegionScheduler.execute(this) { main.setGameRule(GameRules.RESPAWN_RADIUS, 0) }
        val sight = VisibilityListener(this, holding, matchHosts::seatOf, logger, sameWorld = !platform.showsAcrossWorlds)
        this.sight = sight
        server.pluginManager.registerEvents(sight, this)
        val replay = SwitchReplay(name, switchSkip) { message, error -> logger.log(Level.WARNING, message, error) }
        bukkitSwitching = BukkitSwitching(this, holding, replay, sight, ::onRegionOf, ::later)
        val missing = BukkitSwitching.missingEvents()
        if (missing.isNotEmpty()) {
            val events = if (missing.size == 1) "that event" else "these events"
            logger.warning("spawnery: this server has no constructor ${missing.joinToString(" and ")}; a match switch will not replay $events")
        }
        if (switchSkip.isNotEmpty()) {
            logger.info("spawnery: a match switch replays quit and join to every plugin but this agent and ${switchSkip.sorted().joinToString(", ")}")
        }
        val rules = HoldingWorldListener(
            this,
            holding,
            wayOut,
            seated = matchHosts::seatedHere,
            somewhereToGo = {
                WayOut.somewhereToGo(
                    mirror.servers(), mirror.closedDoors(), mirror::hostsMatches, mirror.proxyFallbacks().values, mirror::knowsGroup,
                )
            },
            log = logger::info,
            eachSecond = sight::check,
        )
        server.pluginManager.registerEvents(rules, this)
        server.globalRegionScheduler.runAtFixedRate(this, { rules.everySecond() }, 20L, 20L)
        logger.info("spawnery: ${main.name} is the holding world; a player without a seat is kicked for the proxy to move on")
        logger.info("spawnery: players see only those seated in their own match")
    }

    // No match is live before the session starts, so every folder with a match prefix is a leftover.
    private fun keepMatchWorlds(main: World) {
        worldKeeper.sweepFoldersOf(main.worldFolder.toPath())
        val worlds = MatchWorldListener(worldKeeper)
        server.pluginManager.registerEvents(worlds, this)
        platform.listenToTeleports(this, worlds)
        platform.listenToUnloads(this, worlds)
        platform.listenToSpawns(this)
        logger.info("spawnery: a match's worlds are not saved, and are unloaded and deleted after the match")
    }

    /** Sent only when the answer changes: EventInterest is a state. */
    private fun reportInterest(wanted: Boolean) {
        if (lastInterest == wanted) return
        val loop = this.loop ?: return
        lastInterest = wanted
        loop.send(
            ServerMessage.newBuilder()
                .setEventInterest(EventInterest.newBuilder().setWanted(wanted))
                .build(),
        )
    }

    override fun onDisable() {
        // First: install refuses a second implementation, so a re-enable
        // would throw and take the agent down.
        Spawnery.uninstall()
        wayOut.shutDown()
        if (matchHosts.listsGames) worldKeeper.shutDown()
        matchHosts.shutDown()
        loop?.stop()
        if (::scheduler.isInitialized) {
            scheduler.shutdownNow()
            scheduler.awaitTermination(2, TimeUnit.SECONDS)
            viewedWorlds.shutDown()
        }
    }

    private fun updateLoginGate() {
        val group = System.getenv("SPAWNERY_GROUP") ?: return
        val wanted = mirror.admission(group)?.enforce == true || mirror.joinRule(group) != null
        when (loginGate.update(wanted)) {
            LoginGateSwitch.Change.REGISTERED ->
                logger.info("group $group enforces playable slots or a join permission; login check registered")
            LoginGateSwitch.Change.UNREGISTERED ->
                logger.info("group $group no longer enforces playable slots or a join permission; login check removed")
            LoginGateSwitch.Change.NONE -> Unit
        }
    }

    // MONITOR so every other plugin's ServerLoadEvent handler has run first.
    @EventHandler(priority = EventPriority.MONITOR)
    fun onServerLoad(event: ServerLoadEvent) {
        if (event.type != ServerLoadEvent.LoadType.STARTUP) return
        state.sample(Bukkit.getOnlinePlayers().size, Bukkit.getMaxPlayers())
        // The operator never learns a hold's reason, so this log line is the
        // only place a plugin that never finishes is named.
        val waiting = readiness.openReasons()
        if (waiting.isNotEmpty()) {
            logger.info("not ready yet, waiting for: ${waiting.joinToString(", ")}")
        }
        readiness.serverLoaded()
        val loaded = server.pluginManager.plugins.mapTo(HashSet()) { it.name }
        val unknown = switchSkip.filterNot(loaded::contains).sorted()
        if (unknown.isNotEmpty()) {
            logger.warning(
                "spawnery: switchSkipPlugins names ${unknown.joinToString(", ")}, which no loaded plugin is called; " +
                    "names are compared exactly, with a space in a plugin.yml name read as _",
            )
        }
        if (matchHosts.listsGames) {
            val listening = listOf(PlayerQuitEvent.getHandlerList(), PlayerJoinEvent.getHandlerList())
                .flatMap { it.registeredListeners.asList() }
                .filter { it.plugin.isEnabled }
                .map { it.plugin.name }
            val heard = SwitchReplay.heardBy(name, switchSkip, listening)
            if (heard.isNotEmpty()) {
                logger.info(
                    "spawnery: ${heard.joinToString(", ")} listen to quits or joins and hear them replayed at a match switch; " +
                        "spec.matches.switchSkipPlugins leaves a plugin out",
                )
            }
        }
    }

    private companion object {
        // internal/podspec.AgentMountPath.
        const val AGENT_DIR = "/var/run/spawnery"

        // One second at 20 ticks.
        const val SAMPLE_TICKS = 20L

        const val SNAPSHOT_WAIT_MILLIS = 60 * 1000L

        const val WORLD_VIEW = "the world view"
        const val WORLD_SNAPSHOTS = "world snapshots"
        const val CLOUD_COMMAND = "the /cloud command"
        const val DEFAULT_SNAPSHOT_MILLIS = 5 * 60 * 1000L
    }
}

private fun monotonicMillis() = System.nanoTime() / 1_000_000
