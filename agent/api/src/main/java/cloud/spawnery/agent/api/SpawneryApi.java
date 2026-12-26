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

package cloud.spawnery.agent.api;

import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.UUID;
import java.util.concurrent.CompletionStage;
import java.util.function.Function;

/**
 * What a plugin can ask the cloud, from either side of the proxy.
 *
 * <p><b>The methods that return a {@link CompletionStage} ask the operator, and
 * can fail; every other method is answered locally.</b> The operator keeps a
 * mirror current in each agent, so a read -- {@link #self()} through
 * {@link #match} -- never crosses a network, blocks, or fails: there is no
 * timeout and no exception to handle. What it returns is the last thing the
 * operator said, which during a reconnect may be a few seconds old and is
 * never wrong about a moment that happened. A proxy is told of a server's
 * lifecycle (created, placed, unschedulable, gone) usually within a second,
 * and so are both sides when a server reports a change to its matches; counts
 * and announcements arrive with the operator's 30 second resync, and a
 * backend's mirror is refreshed by that resync and by such a change of
 * matches. Each stage-returning method says
 * how it can fail; {@link #holdReadiness}, {@link #hostGame},
 * {@link #holdSwitches}, {@link #matchOf} and {@link #matchOfWorld} are local and throw on a proxy.
 *
 * <p><b>Consume this interface; do not implement it.</b> New methods break
 * implementors but no caller. The agent supplies the implementation; a plugin
 * obtains it from {@link Spawnery#api()}.
 *
 * <p>Everything is scoped to this pod's own namespace. No method reaches
 * another network: the agent's credentials are a pod-bound ServiceAccount
 * token, so there is nothing to widen.
 */
public interface SpawneryApi {
    /** What this process is. Use {@code instanceof} to learn which side. */
    Self self();

    /** Every group in this network, in no particular order. The list is unmodifiable. */
    List<Group> groups();

    /** One group by name, empty if this network has none. */
    Optional<Group> group(String name);

    /** Every server in this network, in no particular order. The list is unmodifiable. */
    List<ServerInfo> servers();

    /** One server by name, empty if this network has none. */
    Optional<ServerInfo> server(String name);

    /** Every proxy in this network, in no particular order. The list is unmodifiable. */
    List<ProxyInfo> proxies();

    /** One proxy by name, empty if this network has none. */
    Optional<ProxyInfo> proxy(String name);

    /** Every player on this network, whichever backend they are on. The list is unmodifiable. */
    List<CloudPlayer> players();

    /** One player by UUID, empty if they are not on this network. */
    Optional<CloudPlayer> player(UUID id);

    /**
     * Every match on this network that has not ended, sorted by name. The list
     * is unmodifiable.
     */
    List<MatchInfo> matches();

    /** One match by its id (not its name), empty if no live match has it. */
    Optional<MatchInfo> match(String id);

    /**
     * Whether this player's connection to this proxy is a transfer from
     * another proxy of the network, carrying a cookie this agent verified.
     *
     * <p>For a plugin that announces joins: a player who arrived this way
     * was already online a moment ago, and to their friends nothing happened.
     * A transfer intent alone is not enough for that, because any client can
     * claim one; this is true only when the signed cookie checked out.
     *
     * <p>Known from {@code LoginEvent} on, for a listener that runs after the
     * agent's own (the agent asks for the cookie there and holds the login
     * until it has the answer). Stays true until the player disconnects from
     * this proxy. Always false on a server, and on a proxy whose group does
     * not have {@code spec.update.transfer}.
     *
     * <p>Agents older than 0.19.0 do not have this method.
     */
    boolean arrivedByTransfer(UUID player);

    /**
     * Whether this proxy has sent this player to another proxy of the
     * network, because this proxy is leaving.
     *
     * <p>For a plugin that cleans up after a player: the disconnect that
     * follows is not a quit. True from the moment the transfer is sent until
     * every listener of the player's {@code DisconnectEvent} on this proxy has
     * run. It says the player was sent, not that they arrived; a client that
     * fails to reconnect is gone like any other, so a plugin that keeps state
     * for them should still let it lapse if they do not turn up elsewhere.
     * Always false on a server.
     *
     * <p>Agents older than 0.19.0 do not have this method.
     */
    boolean leavingByTransfer(UUID player);

    /**
     * Asks the operator to move a player.
     *
     * <p><b>Asynchronous on both platforms</b>, although a proxy could answer
     * locally, so that the same code compiles on either side.
     *
     * <p>For a {@link Target.Group}, the group's {@code spec.routing.strategy}
     * decides which server: {@code Spread} (the default) takes the one with the
     * most free playable seats, {@code Fill} the fullest one still below its
     * playable slots. A server that has closed its door with
     * {@link #acceptJoins} is not picked unless the player is on it; when
     * every registered member has and the player is on none of them, the
     * stage fails with {@code UNAVAILABLE}, and the same request works once
     * one of them opens it again.
     *
     * <p><b>A {@link Target.Match} or a {@link Target.Game} seats the player
     * before it moves them.</b> The match's server grants the seat, then the
     * move is ordered, and the stage completes with both done, which is not the
     * player's arrival. {@link ConnectResult#match()} says which match. A
     * player already on that server keeps their connection: the move is
     * ordered all the same, and the proxy leaves it undone. When they are
     * seated in another match there or in none, the agent switches them into
     * the match inside the server and replays their quit and join to every
     * plugin but the agent, see {@link MatchHost#onJoin}; a seat in the match
     * they already hold changes nothing. A match is joined by id while it is open or
     * running; for a game the operator picks among the open matches,
     * see {@link Target#game}. A seat the player holds in a match on another
     * server ends once they are seated: at once if they are away from it, at
     * their quit if they are still there.
     *
     * <p>A refusal fails the stage with an {@link IllegalStateException} of the
     * shape {@link #startServer} describes. For matches the reasons are:
     * <ul>
     *   <li>{@code NOT_FOUND} for a player who is not on this network, a match
     *       the operator does not know or whose server no longer runs it, a
     *       game no group of this network lists, and from an operator older
     *       than these two targets.</li>
     *   <li>{@code REFUSED} for a match, named by id, that is still starting,
     *       in the operator's picture or on its server, or is full for a
     *       player without the permission {@link Target#match} names, and for
     *       one whose server has closed its door with {@link #acceptJoins};
     *       also for a {@link Target.Server} or {@link Target.Group} naming a
     *       server that hosts matches or its group.</li>
     *   <li>{@code UNAVAILABLE}, for a match named by id, when its server is
     *       not on the network just now or a new pod has replaced the one
     *       that ran it, has no agent connected, does not answer within 2.5
     *       seconds, is shutting down, or refuses for a reason the operator
     *       does not know, and when its server is no longer registered with
     *       the proxies (it is being drained or has lost readiness) and the
     *       player is not on it already. A retiring server that still runs
     *       the match stays registered.</li>
     *   <li>{@code UNAVAILABLE}, for a game, when no match meets the
     *       conditions {@link Target#game} names, when none of the matches
     *       asked could seat the player, and in the first 45 seconds after an
     *       operator restart while a server of the game's group has not yet
     *       reported its matches. Starting a match is your decision, see
     *       {@link #startMatch}.</li>
     *   <li>{@code UNAVAILABLE} for either when the operator cannot read the
     *       network just now or runs no matches.</li>
     * </ul>
     *
     * <p>The operator does not know permissions. A player sent to a group
     * whose join permission refuses them is still answered {@code ordered},
     * and is then refused by the proxy or the server.
     *
     * <p>The stage fails rather than returning a result when the operator
     * refuses or cannot answer. A request in flight while the stream is
     * renewed is answered on the new stream; one lost on the wire fails at
     * its deadline and is not retried, because only you know whether moving
     * that player twice is safe.
     *
     * <p>A player who logged out between your call and the operator reading it
     * is an ordinary failure and not a bug. So is a target that is not
     * routable yet.
     */
    CompletionStage<ConnectResult> connect(UUID player, Target to);

    /**
     * Asks that one server stop taking joins and empty out.
     *
     * <p>Retiring is not stopping. The server takes no further joins, except
     * into a match it still runs (below), the players on it finish in their
     * own time, and nobody is moved or disconnected. Emptied, it is taken down
     * by the same rules that take down any server its group no longer needs.
     *
     * <p>A server that holds a match when it is retired stays registered until
     * its last match has ended, unless its group's
     * {@code spec.update.maxStaleSeconds} ends the matches first. Meanwhile it
     * takes no new match, and its matches are joined by id only.
     *
     * <p>The stage completes with no value. It fails when the operator
     * refuses, and <b>asking for a server that is already retiring is a
     * failure</b>, so a caller can tell "you retired it" from "somebody had
     * already asked".
     */
    CompletionStage<Void> retire(String server);

    /**
     * Takes a server's retirement back. It takes joins again, and nothing
     * automatic removes it any more; it stays until it ends by itself.
     *
     * <p>Fails for a server that is already stopping or is not retiring, with
     * the operator's reason.
     */
    CompletionStage<Void> unretire(String server);

    /**
     * How this network is doing: CPU and memory of its pods against what they
     * asked for, per group, and each server's tick rate. Asks the operator;
     * never anything outside this network's namespace.
     */
    CompletionStage<NetworkStatus> status();

    /**
     * {@link #status()} for one server group, proxy group, server or proxy,
     * looked up in that order. Fails when nothing on this network has the name.
     */
    CompletionStage<NetworkStatus> status(String target);

    /**
     * Asks for extra capacity on a group, for a while.
     *
     * <p><b>It adds to what the group tries for and never to what it may
     * reach.</b> The group's own {@code maxReplicas} still binds. A request
     * for more than the ceiling leaves is refused rather than trimmed.
     *
     * <p><b>It expires.</b> Pass {@code null} for the operator's default,
     * which is an hour. The operator also bounds how long you may ask for; a
     * lasting need belongs in the group's own definition.
     *
     * <p>Boosts add rather than replace: two calls make two boosts.
     *
     * <p>The stage fails when the operator refuses: a group it does not have,
     * a group sized by a fixed replica count rather than by scaling, more than
     * the ceiling leaves, a negative duration, or longer than it allows. Each
     * says which.
     *
     * @param forHowLong how long the boost should run, or {@code null} for the
     *     operator's default.
     * @deprecated use {@link #scale}, which sets the size rather than adding to it; this keeps working.
     */
    @Deprecated
    CompletionStage<BoostResult> boost(String group, int replicas, Duration forHowLong);

    /**
     * Ends every boost on a group and reports how many there were.
     *
     * <p>Every one, not the newest. Zero is an ordinary answer -- the group
     * had no boosts -- and not a failure.
     *
     * @deprecated use {@link #resetScale}; this keeps working.
     */
    @Deprecated
    CompletionStage<Integer> stopBoosts(String group);

    /**
     * Holds an ephemeral group at exactly this many servers for a while.
     *
     * <p>Unlike {@link #boost}, which adds to the floor, a pin is both the
     * floor and the ceiling. Empty servers above the number are deleted and
     * occupied ones are retired: no new joins, and the players stay until
     * they leave. A server that holds a match is retired as {@link #retire}
     * describes. 0 is allowed, but a pin below the group's
     * {@code minReplicas} is refused unless the caller is a proxy, and a pin
     * above its {@code maxReplicas} is always refused. Of several pins on one
     * group the newest wins, and boosts do not count while one holds.
     *
     * <p>The stage fails when the operator refuses: a group it does not have,
     * a group that is not ephemeral, more than {@code maxReplicas}, fewer
     * than {@code minReplicas} from a caller that is not a proxy, a negative
     * duration, or longer than seven days. Each says which.
     *
     * @param forHowLong how long the pin holds, or {@code null} for the
     *     operator's default of an hour.
     */
    CompletionStage<ScaleResult> scale(String group, int replicas, Duration forHowLong);

    /**
     * Ends every pin and every boost on a group and reports how many there
     * were. Zero is an ordinary answer.
     */
    CompletionStage<Integer> resetScale(String group);

    /**
     * Asks for the private server that carries this key.
     *
     * <p>The key names a world and not a server: the operator composes the
     * server's name from the group and the key, and the same key later finds
     * the same world. Only a group of type {@code OnDemand} has members to
     * ask for; anything else fails.
     *
     * <p><b>The stage completing means the server was asked for, not that it
     * can take players.</b> It starts out as any server does; watch
     * {@link ServerInfo#phase()} or the events for {@link ServerPhase#READY}
     * before sending anybody there.
     *
     * <p>Asking for one that is already running succeeds with
     * {@link StartedServer#alreadyRunning()} set, so a player pressing a
     * button twice needs no lock on your side. That flag says the server
     * exists and nothing about its being ready.
     *
     * <p><b>How it fails.</b> When the operator answers no, the stage fails
     * with an {@link IllegalStateException} whose message is
     * {@code <REASON>: <message>} -- the operator's reason, then its own
     * sentence. {@code handle}, {@code exceptionally} and {@code whenComplete}
     * called directly on this stage receive that exception itself. A stage
     * derived from it with {@code thenApply} or {@code thenCompose} delivers
     * it wrapped in a {@code CompletionException}, and {@code get()} wraps it
     * in an {@code ExecutionException}; unwrap with {@code getCause()} only
     * when what you caught is one of those wrappers. The reasons:
     * <ul>
     *   <li>{@code REFUSED} for a key that cannot be part of a name, for a name
     *       longer than 63 characters once the group and the key are composed,
     *       for a group that is not on-demand, for a name that another group's
     *       server already has, for a group that is genuinely at its
     *       {@code spec.maxInstances}, and for a group the operator does not
     *       accept (a claim it may not mount, scheduling its network does not
     *       allow); the message then carries the group's own reason.</li>
     *   <li>{@code NOT_FOUND} for a group this network does not have.</li>
     *   <li>{@code UNAVAILABLE} for a member of that key that is still
     *       stopping, and for a group that is at its {@code maxInstances}
     *       only because one of its members is stopping. Neither is a refusal:
     *       the same request succeeds once that member is gone, so ask
     *       again. The same for a key whose world a match server has
     *       attached, until it gives the world back, for a group the operator
     *       has not yet judged since it was created or edited, and for one
     *       whose network is missing or not accepted.</li>
     * </ul>
     *
     * <p>One failure is not the operator's answer and carries no reason: the
     * stage fails with a {@link java.util.concurrent.TimeoutException} when no
     * answer arrives within ten seconds. That includes a request lost while
     * the stream was renewed; it is not retried, because only you know whether
     * asking twice is safe. For a start it is: one that was in fact carried out
     * is answered {@code alreadyRunning} the second time.
     */
    CompletionStage<StartedServer> startServer(String group, String key);

    /**
     * Asks for the private server that carries this key, with resources of
     * your choosing for it.
     *
     * <p>Like {@link #startServer(String, String)}, which uses the group's
     * values. What {@code options} sets replaces the group's value for this
     * member. The operator answers {@code REFUSED} for values the group does
     * not allow, and for any value at all when the group has no
     * {@code memberResources}.
     *
     * <p>A member that is already running keeps the values it started with:
     * the stage succeeds with {@link StartedServer#alreadyRunning()} set and
     * {@link StartedServer#resources()} says what it runs with; compare only
     * the fields you set.
     *
     * <p>An operator that predates per-start resources would start the member
     * with the group's values and say nothing. The stage therefore fails with
     * an {@link IllegalStateException} when options were set and the operator
     * did not acknowledge them; the member keeps running with the group's
     * values, started that way or already running.
     *
     * <p>Agents older than 0.33.0 do not have this method.
     */
    CompletionStage<StartedServer> startServer(String group, String key, StartOptions options);

    /**
     * Stops one private server and leaves its world where it is.
     *
     * <p>Not {@link #retire}: retiring closes a server's door and lets it
     * empty in its own time, while this says its owner is done with it — the
     * players on it are moved through the proxies and the pod goes. The world
     * is on a claim nothing deletes, so the next {@link #startServer} of the
     * same key finds it.
     *
     * <p>The stage completes with no value. Stopping a server that is already
     * on its way out succeeds too, so a second press of the same button is not
     * an error.
     *
     * <p>It fails with {@code REFUSED} for a server that is not a member of an
     * on-demand group, which is what keeps a wrong name from taking down a
     * lobby, and with {@code NOT_FOUND} for a name this network does not have.
     * The failure has the shape {@link #startServer} describes, the timeout and
     * the renewed stream included. Asking again after either is safe, but a
     * stop that was in fact carried out may answer {@code NOT_FOUND} the second
     * time, once the server is gone.
     */
    CompletionStage<Void> stopServer(String server);

    /**
     * Deletes one private server for good: stops it if it is running, as
     * {@link #stopServer} does, and deletes its world. There is no undo.
     *
     * <p>Group and key as {@link #startServer} takes them, because a stopped
     * server's world is all that is left of it. The stage completes when the
     * deletion is under way; a {@link #startServer} of the same key answers
     * {@code UNAVAILABLE} until the world is gone, and then starts an empty
     * one.
     *
     * <p>It fails with {@code NOT_FOUND} for a group this network does not have
     * or a key with neither a server nor a world, and with {@code REFUSED} for
     * a group that is not on-demand, a key no name can be built from, or a
     * world this operator did not make. The failure has the shape
     * {@link #startServer} describes, the timeout and the renewed stream
     * included; asking again is safe, and answers {@code NOT_FOUND} once the
     * world is gone.
     */
    CompletionStage<Void> deleteServer(String group, String key);

    /**
     * Lists the generations of a private server's world that
     * {@link #restoreWorld} can go back to, newest first. The first is the
     * world as it stands and says {@link RestorePoint#current()}.
     *
     * <p>{@link RestorePoints#settling()} says whether the world may still
     * change. It is true while the member runs, while it is being stopped, and
     * after a stop until its node has uploaded the final state of the world,
     * which can take some seconds more; also while a restore is being
     * written. Until it turns false, the list can miss the newest state and a
     * {@link #restoreWorld} fails with {@code UNAVAILABLE} or
     * {@code REFUSED}.
     *
     * <p>Only for a group whose worlds live in the object store
     * ({@code storage.backend: ObjectStore}). Which older generations stay is
     * the group's {@code storage.retention}; without one the list holds the
     * current generation alone. A member that runs adds a generation about
     * every five minutes, and one more when it stops.
     *
     * <p>It answers while the member runs and while its world is being
     * deleted; it only reads. The list is what the bucket held at that moment:
     * an upload right after it can drop a listed generation, and a restore of
     * that one then fails with {@code NOT_FOUND}.
     *
     * <p>It fails with {@code NOT_FOUND} for a group this network does not
     * have or a key without a world; with {@code REFUSED} for a group that is
     * not on-demand or keeps its worlds on claims, a key no name can be built
     * from, and when the operator runs without world sync; and with
     * {@code UNAVAILABLE} when the operator could not read the bucket just
     * now. The failure has the shape {@link #startServer} describes, except
     * that the operator may take up to a minute to answer, so the stage times
     * out after 75 seconds rather than ten. Asking again after a timeout is
     * safe.
     */
    CompletionStage<RestorePoints> restorePoints(String group, String key);

    /**
     * The points of {@link #restorePoints}, without whether the world is
     * settling.
     */
    default CompletionStage<List<RestorePoint>> listRestorePoints(String group, String key) {
        return restorePoints(group, key).thenApply(RestorePoints::points);
    }

    /**
     * Makes an older generation of a private server's world its current
     * world, as a new generation. The generation that was current stays a
     * restore point, so a restore can itself be undone before the member
     * runs again; after its next upload, only while the group's retention
     * keeps it. The next {@link #startServer} of the key starts on the
     * restored world.
     *
     * <p>Who may restore, and what a restore means for the players, is your
     * plugin's decision; the operator asks nobody.
     *
     * <p>Only while the member is stopped. It fails with:
     * <ul>
     *   <li>{@code NOT_FOUND} for a group this network does not have, a key
     *       without a world, or a generation the world does not keep.</li>
     *   <li>{@code REFUSED} for a group that is not on-demand or keeps its
     *       worlds on claims, an operator that runs without world sync, a
     *       member that is running, a world that is being deleted, and the
     *       current generation.</li>
     *   <li>{@code UNAVAILABLE} while the member is still stopping, while
     *       its world is being written, and when the operator could not reach
     *       the bucket just now. Right after a stop it is the final upload of
     *       the world: ask again a few seconds later.</li>
     * </ul>
     * The failure has the shape {@link #startServer} describes, the renewed
     * stream included. The operator answers once the restore is written,
     * which can take up to a minute. The stage therefore times out after 75
     * seconds instead of ten, and after a timeout you cannot tell whether the
     * restore happened. Asking again after either is safe: if the restore was
     * carried out and the member has not run since, the answer is the
     * generation it made, even once the world no longer keeps the generation it
     * restored.
     */
    CompletionStage<RestoredWorld> restoreWorld(String group, String key, long generation);

    /**
     * Brings one saved world of the group this server's group names in
     * {@code spec.matches.attachWorldsOf} onto this server, as a directory. It
     * is the world the member of that group with this key would start on:
     * until {@link AttachedWorld#detach} is done, no such member starts and no
     * other server attaches the world. A key without a saved world gives an
     * empty directory, and the first snapshot creates the world.
     *
     * <p>Whether the key may be attached, and what is loaded from the
     * directory, is your plugin's decision.
     *
     * <p>It fails with an {@link IllegalStateException} whose message starts
     * with the reason and a colon:
     * <ul>
     *   <li>{@code REFUSED} when this server's group names no group to attach
     *       from, for a key no member of that group could have, and for a
     *       world that holds a file outside the {@code storage.keep} this
     *       server started with, because a snapshot would drop it. Also when
     *       the member left a world on this node that its
     *       {@code storage.keep} does not list, because the attach would
     *       delete the only copy.</li>
     *   <li>{@code UNAVAILABLE} while a member with this key or another server
     *       has the world, while its last upload still runs, while the world
     *       is being deleted or restored, when this server has 8 worlds
     *       attached, and when the download failed. Asking again later is
     *       safe.</li>
     * </ul>
     * The download takes as long as the world is large; the stage gives up
     * after ten minutes. If you stop waiting earlier, still detach what a
     * late completion brings, or the world stays with this server until it
     * ends. The stage completes on a thread of the agent, but a callback added
     * to it once it is complete runs on the thread that adds it: use the
     * {@code Async} methods with an executor of your own.
     *
     * <p>Servers only: on a proxy this throws
     * {@link UnsupportedOperationException}. Agents older than 0.46.0 do not
     * have this method.
     */
    default CompletionStage<AttachedWorld> attachWorld(String key) {
        throw new UnsupportedOperationException("this agent attaches no worlds");
    }

    /**
     * Asks for one new match of a game, on whichever server of the game's group
     * the operator picks.
     *
     * <p><b>The stage completes with the match in
     * {@link MatchInfo.State#STARTING}, not with one that can be joined.</b> It
     * becomes joinable when its host plugin opens it, which {@link #match} shows
     * once the next picture arrives. Right after the stage completes, that
     * lookup may still be empty.
     *
     * <p>Starting a match moves nobody. Once it is open, send players into it
     * with {@link #connect} and {@link Target#match}.
     *
     * <p>When the operator answers no, the stage fails with an
     * {@link IllegalStateException} of the shape {@link #startServer}
     * describes. The reasons:
     * <ul>
     *   <li>{@code NOT_FOUND} for a game no group of this network lists.</li>
     *   <li>{@code REFUSED} at the game's {@code maxMatches}, and for more than
     *       16 attributes, an empty attribute name, a name longer than 64 bytes,
     *       a value longer than 256, or more than 1024 bytes of names and values
     *       in all, counted in UTF-8, and for an attribute name that starts
     *       with {@code spawnery.cloud/}, which the operator keeps for itself.</li>
     *   <li>{@code UNAVAILABLE} when no server can take a match now. Ask again
     *       later.</li>
     *   <li>{@code RATE_LIMITED} when this pod has asked the operator more
     *       often than it answers, as for any request.</li>
     * </ul>
     * Without an answer within ten seconds the stage fails with a
     * {@link java.util.concurrent.TimeoutException}. The request is not
     * retried, and the match may have been started all the same: look in
     * {@link #matches()} before asking again.
     *
     * @param game the game's name, as a group lists it.
     * @param attributes what the host plugin should know about this match: a
     *     map, a mode, an owner. Null reads as empty. Names starting with
     *     {@code spawnery.cloud/} are reserved for the operator.
     */
    CompletionStage<MatchInfo> startMatch(String game, Map<String, String> attributes);

    /**
     * Ends one match, wherever it runs.
     *
     * <p>The stage completes with no value once the match's server no longer
     * runs it. It fails with {@code NOT_FOUND} for a match the operator does
     * not know, and with {@code UNAVAILABLE} when the match's server cannot be
     * reached, does not answer in time, or answers without ending the match.
     * The failure has the shape {@link #startServer} describes, the timeout
     * and the renewed stream included. Asking again is safe; if the answer to
     * an end that went through was lost, asking again fails with
     * {@code NOT_FOUND}, because the match is gone.
     *
     * <p>A host plugin ends its own match with {@link Match#end()}, which needs
     * no round trip.
     *
     * @param id the match's {@link MatchInfo#id()}, not its name.
     */
    CompletionStage<Void> endMatch(String id);

    /**
     * Registers this server as a host of a game: from now on the operator may
     * place matches of it here, and {@code host} is told of each and of who
     * joins and leaves it.
     *
     * <p>Local, with no stage to wait for; the operator learns of it from the
     * server's next report. Closing the returned handle stops this server from
     * accepting new matches of the game. Matches that already run go on, with
     * the same host.
     *
     * <p>A game another group of the network owns (this group then carries the
     * {@code GameConflict} condition) is accepted here and never gets a match.
     *
     * <p>Servers only.
     *
     * @param game a game this server's group lists in {@code spec.matches}.
     * @param host told of each match of the game placed here.
     * @return the registration.
     * @throws UnsupportedOperationException on a proxy
     * @throws IllegalArgumentException if this server's group does not list the
     *     game
     * @throws IllegalStateException if the game is already hosted on this
     *     server
     */
    GameHosting hostGame(String game, MatchHost host);

    /**
     * Holds each switch of a player between two matches on this server, for
     * as long as {@code hold} answers for that player: time to fade a screen
     * in before they are taken out of the old world. Any plugin may ask, not
     * only the one that hosts a game.
     *
     * <p>{@code hold} is called on the player's region, before the first step
     * {@link MatchHost#onJoin} describes, while the player still plays in the
     * old match, or waits in the server's main world after one that ended. It
     * is not called for a player who arrives from another server. A switch
     * waits for the longest answer of all plugins, rounded up to a tick and
     * at most 5 seconds; for {@link Duration#ZERO} it does not wait.
     *
     * <p><b>A held switch may still not happen.</b> The player can quit, be
     * seated back in the old match, or stay there because the new one ended
     * meanwhile. Nothing tells {@code hold}, so a screen shown here has to end
     * on its own as well. A switch ordered after that is asked about again.
     *
     * <p>An answer above the limit is cut to it with a warning in the log. A
     * {@code hold} that throws or answers null is logged and not waited for.
     *
     * <p>Closing the handle is idempotent; a switch already held stays so for
     * the time given. Close it on disable, or {@code hold} outlives the
     * plugin's classloader.
     *
     * <p>Local, with no stage to wait for. Servers only.
     *
     * @param hold told the player's UUID, answers how long to hold their
     *     switch. It must not block.
     * @throws UnsupportedOperationException on a proxy
     */
    SwitchHold holdSwitches(Function<UUID, Duration> hold);

    /**
     * The match this player is in on this server. Empty for a player without a
     * seat here, for one who holds a seat and is not on the server, and for
     * one whose match has ended. While a player is switched between two
     * matches on this server it names the match they leave until its host
     * gets {@link MatchHost#onLeave}, then none until the seat changes, see
     * {@link MatchHost#onJoin}.
     *
     * <p>Local, with no stage to wait for. Servers only.
     *
     * @param player their UUID.
     * @return the same kind of handle {@link MatchHost#onStart} is given.
     * @throws UnsupportedOperationException on a proxy
     */
    Optional<Match> matchOf(UUID player);

    /**
     * The live match a world belongs to on this server. Empty for any other
     * world, and for a world of a match that has ended.
     *
     * <p>The argument is the name {@link Match#worldName} gave, which is also
     * the value of the world's key. A plugin that creates the world under a key
     * of its own namespace passes {@code World.getKey().value()}, the part
     * after the colon, since the world's name then carries the namespace. A
     * full key such as {@code minecraft:<id>_arena} finds nothing.
     *
     * <p>Local, with no stage to wait for. Servers only.
     *
     * @param worldName a name made by {@link Match#worldName}, or the value
     *     of a world's key.
     * @return the same kind of handle {@link MatchHost#onStart} is given.
     * @throws UnsupportedOperationException on a proxy
     */
    Optional<Match> matchOfWorld(String worldName);

    /**
     * Opens or closes this server's own door.
     *
     * <p><b>Closing is not {@link #retire}.</b> Retiring says the server is
     * finished: it stops taking joins, empties out, and is taken down once it
     * is empty. Closing only stops the joins, for as long as you like, and can
     * be taken back.
     *
     * <p><b>Nobody is moved.</b> The players already here go on playing until
     * they leave on their own. What changes is only whether the proxies send
     * anybody new: wherever a proxy picks a server itself, at login, when it
     * rescues a player whose server dropped them, and when it moves players
     * off a draining server, it passes over a closed one. So does the
     * operator when it picks a server for a {@link Target#group} connect.
     *
     * <p><b>The phase does not change, and neither does the routing table.</b>
     * A closed server is still {@link ServerPhase#READY} — the phase is the
     * operator's account of a server's lifecycle, and shutting a door is not a
     * lifecycle event. The server also stays in the proxies' table, so a
     * spectator sent there by name still arrives (unless it hosts matches,
     * where {@link Target} allows no name). What changes is who is sent
     * there unasked: the closed server's empty seats stop counting as
     * capacity, so the next player looking for a game is placed somewhere
     * else. To leave the table as well, say the round is over —
     * {@link #endRound()}.
     *
     * <p>Your group notices. A closed server's empty seats stop counting as
     * the group's free capacity, so a group sized by spare slots builds a
     * replacement rather than sitting at its floor while every server in it
     * has shut its door.
     *
     * <p>The stage fails when the operator refuses — most plainly on a proxy,
     * which is not in anybody's routing table but is the routing table.
     *
     * <p>Like {@link #announce}, it survives a reconnection without being
     * called again: the agent restates the last door state on every new
     * session, because the operator's default for a session it has never seen
     * is open.
     *
     * @param accept {@code false} closes the door, {@code true} opens it.
     */
    CompletionStage<Void> acceptJoins(boolean accept);

    /**
     * Says this server's round is over.
     *
     * <p>Two things follow, and only the operator can do either: the server
     * leaves the proxies' routing table, so nobody new arrives at a round that
     * has finished, and the pod stopping after this reads as an ending rather
     * than a fault — its group replaces it without counting a failure.
     *
     * <p>It does not stop the server. Call it when the round is over and let
     * the process end as it always did.
     *
     * <p>The stage fails when the operator refuses — most plainly on a proxy,
     * which is not in anybody's routing table but is the routing table.
     *
     * <p>Like {@link #acceptJoins}, it survives a reconnection without being
     * called again: the agent restates it on every new session, because the
     * operator's default for a session it has never seen is that the round
     * has not ended. It is restated together with the door, never apart —
     * a round that ended closed the door too, and the two are never told
     * apart on the wire.
     */
    CompletionStage<Void> endRound();

    /**
     * Sets how many of this server's seats count as capacity, from now until
     * changed: what its group's spare slots, free slots and a connect to the
     * group measure. Players beyond it are still admitted up to the server's
     * limit, and make the server full rather than overfull -- unless the group
     * sets enforcePlayableSlots, in which case it is also the door.
     *
     * <p>It asks the operator nothing. The next periodic report carries it,
     * and every report after that, so a new session restates it without a
     * second call.
     *
     * <p>Servers only; a proxy throws {@link UnsupportedOperationException}.
     *
     * @param slots the playable seats; 0 hands the decision back to the
     *     group's {@code spec.playableSlots}. A figure above the server's
     *     slots counts as its slots.
     * @throws IllegalArgumentException if {@code slots} is negative
     */
    void playableSlots(int slots);

    /**
     * Holds this server back from readiness until the returned hold is closed.
     *
     * <p>For a plugin whose initialisation continues after the server has
     * finished enabling -- a mapping table loaded on its own executor, a
     * database opened in the background. The agent reports readiness when the
     * last hold is released <em>and</em> the server has finished enabling,
     * whichever comes second, so a server that is not finished stays
     * {@code Starting} rather than becoming {@code Ready} with nobody able to
     * play on it.
     *
     * <p><b>It cannot lower a readiness already reported.</b> Readiness is a
     * one-way latch; a hold taken after the agent has reported does nothing
     * but log. To stop new players reaching a server that is already ready,
     * use {@link #acceptJoins}, which is what that method is for.
     *
     * <p>A hold that is never released pins the server in {@code Starting}
     * until the operator's startup deadline fails it. That is the intended
     * outcome -- a plugin that never finishes starting is a broken server --
     * and {@code reason} is what names it in the log.
     *
     * <p>Servers only. A proxy has no readiness of this kind and this throws
     * {@link UnsupportedOperationException} there.
     *
     * @param reason what is being waited for, for the log. Required.
     */
    ReadinessHold holdReadiness(String reason);

    /**
     * Publishes what this server is doing, for every other server to read.
     *
     * <p><b>The cloud carries this and never reads it.</b> No operator
     * decision looks at it. It reaches the other agents in this network as
     * {@link ServerInfo#state()} and {@link ServerInfo#attributes()} and goes
     * no further.
     *
     * <p><b>It is not {@link ServerInfo#phase()}.</b> The phase is the
     * operator's account of a server's lifecycle and no plugin can write it.
     * This is the server's own account of what happens while it is
     * {@code READY}.
     *
     * <p><b>Each call replaces the last one whole.</b> Attributes are not
     * merged: a call with one attribute leaves this server with one, whatever
     * the call before it said. Publish the whole description each time, which
     * is also the only way an attribute can ever be taken back.
     *
     * <p>The stage fails when the operator refuses -- a state or an attribute
     * longer than it carries, more attributes than it carries, or a call from
     * a proxy, which has no per-instance record in the network's picture for
     * an announcement to appear in. Each refusal says which.
     *
     * <p>It survives a reconnection without being called again: the agent
     * holds the last description it published and re-publishes it on every new
     * session.
     *
     * <p>Repeating the description the operator already holds, or is about to,
     * sends nothing; the stage follows the request already sent. The operator
     * limits how many requests a pod may make, and a repeat that sends nothing
     * leaves that budget to starts, stops and connects.
     *
     * @param state what this server is doing, in a word or a short phrase.
     *     Empty clears it.
     * @param attributes anything else worth publishing. Empty clears them.
     */
    CompletionStage<Void> announce(String state, Map<String, String> attributes);

    /**
     * Where to hear about things happening in the cloud.
     *
     * <p>The same object every time, so a plugin may hold it. See
     * {@link EventBus} for what it does and does not promise — most of all
     * that it is a feed and not a ledger.
     */
    EventBus events();
}
