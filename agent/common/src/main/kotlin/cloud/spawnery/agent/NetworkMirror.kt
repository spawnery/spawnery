package cloud.spawnery.agent

import cloud.spawnery.agent.api.CloudPlayer
import cloud.spawnery.agent.api.Group
import cloud.spawnery.agent.api.MatchInfo
import cloud.spawnery.agent.api.ProxyInfo
import cloud.spawnery.agent.api.ServerInfo
import cloud.spawnery.agent.api.ServerPhase
import cloud.spawnery.agent.pb.GroupState
import cloud.spawnery.agent.pb.NetworkState
import java.time.Instant
import java.util.Collections
import java.util.Optional
import java.util.UUID

/** For the agent's login check; not published through the plugin API. */
data class GroupAdmission(val playableSlots: Int, val enforce: Boolean)

enum class Routing { SPREAD, FILL }

data class FillView(val players: Int, val slots: Int, val line: Int, val stale: Boolean, val number: Int)

class NetworkMirror(private val clock: () -> Long = System::nanoTime) {
    private data class Snapshot(
        val groups: List<Group>,
        val servers: List<ServerInfo>,
        val proxies: List<ProxyInfo>,
        val players: List<CloudPlayer>,
        /** Blank before the first state and from an older operator; [Feed] then uses its default. */
        val feedFormat: String,
        val admissions: Map<String, GroupAdmission> = emptyMap(),
        val closedDoors: Set<String> = emptySet(),
        val acceptingTransfers: Set<String> = emptySet(),
        val joinRules: Map<String, JoinRule> = emptyMap(),
        val playersById: Map<UUID, CloudPlayer> = emptyMap(),
        val groupNames: Set<String> = emptySet(),
        val routings: Map<String, Routing> = emptyMap(),
        val fillViews: Map<String, FillView> = emptyMap(),
        val appliedAtNanos: Long = 0L,
        val matches: List<MatchInfo> = emptyList(),
        val matchesById: Map<String, MatchInfo> = emptyMap(),
        val matchGroups: Set<String> = emptySet(),
        val games: List<String> = emptyList(),
        val proxyFallbacks: Map<String, List<String>> = emptyMap(),
    )

    // Swapped whole and never locked, so a read never mixes two states and never blocks.
    @Volatile
    private var snapshot = Snapshot(emptyList(), emptyList(), emptyList(), emptyList(), "")

    fun apply(state: NetworkState) {
        val players = state.playersList.mapNotNull { entry ->
            val id = runCatching { UUID.fromString(entry.uuid) }.getOrNull() ?: return@mapNotNull null
            CloudPlayer(
                id,
                entry.name,
                if (entry.server.isEmpty()) Optional.empty() else Optional.of(entry.server),
            )
        }
        val matches = state.matchesList.map(::toMatchInfo)
        snapshot = Snapshot(
            matches = matches.unmodifiable(),
            matchesById = matches.associateBy { it.id() },
            matchGroups = state.groupsList.filter { it.hostsMatches }.mapTo(HashSet()) { it.name },
            games = state.groupsList.flatMap { g -> g.gamesList.map { it.name } }.distinct().sorted().unmodifiable(),
            proxyFallbacks = state.proxyFallbacksList.associate { it.proxyGroup to it.groupsList.toList() },
            feedFormat = state.feedFormat,
            admissions = state.groupsList.associate { it.name to GroupAdmission(it.playableSlots, it.enforcePlayableSlots) },
            closedDoors = state.serversList.filter { it.joinsClosed }.mapTo(mutableSetOf()) { it.name },
            acceptingTransfers = state.proxiesList.filter { it.acceptsTransfers }.mapTo(mutableSetOf()) { it.name },
            joinRules = state.groupsList
                .filter { it.joinPermission.isNotEmpty() }
                .associate { it.name to JoinRule(it.joinPermission, it.joinPermissionDenyOnly) },
            groups = state.groupsList.map {
                Group(
                    it.name,
                    kindOf(it.kind),
                    it.replicas,
                    it.readyReplicas,
                    it.onlinePlayers,
                    it.freeSlots,
                    it.attributesMap,
                    it.displayName,
                    it.pinned,
                    it.pinnedReplicas,
                    if (it.pinned && it.pinnedUntilUnix > 0) Instant.ofEpochSecond(it.pinnedUntilUnix) else null,
                )
            }.unmodifiable(),
            servers = state.serversList.map {
                ServerInfo(
                    it.name,
                    it.group,
                    // Not valueOf: an older agent must read a new phase as unknown, not throw.
                    ServerPhase.fromWire(it.phase),
                    it.players,
                    it.slots,
                    it.registered,
                    it.state,
                    // Copied by ServerInfo.
                    it.attributesMap,
                    it.incarnation,
                    it.number,
                    it.held,
                    it.node,
                    it.playableSlots,
                    toServerResources(it.resources),
                    it.unschedulable,
                )
            }.unmodifiable(),
            proxies = state.proxiesList.map {
                ProxyInfo(it.name, it.group, it.ready, it.draining, it.players, it.node)
            }.unmodifiable(),
            routings = state.groupsList.associate {
                it.name to if (it.routingStrategy == GroupState.RoutingStrategy.ROUTING_FILL) Routing.FILL else Routing.SPREAD
            },
            fillViews = state.serversList.associate {
                val line = if (it.playableSlots in 1..it.slots) it.playableSlots else it.slots
                it.name to FillView(it.players, it.slots, line, it.stale, it.number)
            },
            appliedAtNanos = clock(),
            groupNames = state.groupsList.mapTo(HashSet()) { it.name },
            players = players.unmodifiable(),
            playersById = HashMap<UUID, CloudPlayer>(players.size * 2).apply {
                for (p in players) putIfAbsent(p.id(), p)
            },
        )
    }

    fun groups(): List<Group> = snapshot.groups

    fun servers(): List<ServerInfo> = snapshot.servers
    fun proxies(): List<ProxyInfo> = snapshot.proxies

    fun players(): List<CloudPlayer> = snapshot.players

    /** The first entry with [id], as a scan of [players] would find it. */
    fun player(id: UUID): CloudPlayer? = snapshot.playersById[id]

    fun matches(): List<MatchInfo> = snapshot.matches

    fun match(id: String): MatchInfo? = snapshot.matchesById[id]

    fun hostsMatches(group: String): Boolean = group in snapshot.matchGroups

    /** Not published through the plugin API. */
    fun games(): List<String> = snapshot.games

    /** Each proxy group's fallback list. Not published through the plugin API; empty from an operator that does not send them. */
    fun proxyFallbacks(): Map<String, List<String>> = snapshot.proxyFallbacks

    fun feedFormat(): String = snapshot.feedFormat

    fun admission(group: String): GroupAdmission? = snapshot.admissions[group]

    fun closedDoors(): Set<String> = snapshot.closedDoors

    fun doorClosed(server: String): Boolean = snapshot.closedDoors.any { it.equals(server, ignoreCase = true) }

    fun acceptingTransfers(): Set<String> = snapshot.acceptingTransfers

    fun joinRule(group: String): JoinRule? = snapshot.joinRules[group]

    /** Whether [joinRule]'s null means "no rule" rather than "not in the picture". */
    fun knowsGroup(group: String): Boolean = group in snapshot.groupNames

    fun routing(group: String): Routing = snapshot.routings[group] ?: Routing.SPREAD

    fun fillView(name: String): FillView? = snapshot.fillViews[name]

    fun appliedAtNanos(): Long = snapshot.appliedAtNanos

    fun groupKind(name: String): Group.Kind =
        snapshot.groups.firstOrNull { it.name() == name }?.kind() ?: Group.Kind.UNKNOWN
}

/** The snapshot's lists reach third-party plugins through the API. */
private fun <T> List<T>.unmodifiable(): List<T> = Collections.unmodifiableList(this)

internal fun kindOf(kind: GroupState.Kind): Group.Kind =
    when (kind) {
        GroupState.Kind.EPHEMERAL -> Group.Kind.EPHEMERAL
        GroupState.Kind.PERSISTENT -> Group.Kind.PERSISTENT
        GroupState.Kind.PROXY -> Group.Kind.PROXY
        GroupState.Kind.ON_DEMAND -> Group.Kind.ON_DEMAND
        // Both the operator's explicit "I do not know" and what proto3
        // hands an agent older than a value it was sent.
        else -> Group.Kind.UNKNOWN
    }
