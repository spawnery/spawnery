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

import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.time.Duration;
import java.util.Optional;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CompletionStage;
import java.util.function.Function;

/** An implementation that answers nothing, for tests about the holder. */
class FakeApi implements SpawneryApi {
    @Override
    public Self self() {
        return new ProxySelf() {
            @Override public String name() { return "gateway-0"; }
            @Override public String group() { return "gateway"; }
            @Override public String network() { return "production"; }
        };
    }

    @Override public List<Group> groups() { return List.of(); }
    @Override public Optional<Group> group(String name) { return Optional.empty(); }
    @Override public List<ServerInfo> servers() { return List.of(); }
    @Override public Optional<ServerInfo> server(String name) { return Optional.empty(); }
    @Override public List<ProxyInfo> proxies() { return List.of(); }
    @Override public Optional<ProxyInfo> proxy(String name) { return Optional.empty(); }
    @Override public List<CloudPlayer> players() { return List.of(); }
    @Override public Optional<CloudPlayer> player(UUID id) { return Optional.empty(); }
    @Override public List<MatchInfo> matches() { return List.of(); }
    @Override public Optional<MatchInfo> match(String id) { return Optional.empty(); }

    @Override
    public CompletionStage<MatchInfo> startMatch(String game, Map<String, String> attributes) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> endMatch(String id) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public GameHosting hostGame(String game, MatchHost host) {
        return () -> { };
    }
    @Override public AutoCloseable holdSwitches(Function<UUID, Duration> hold) { return () -> { }; }
    @Override public Optional<Match> matchOf(UUID player) { return Optional.empty(); }
    @Override public Optional<Match> matchOfWorld(String worldName) { return Optional.empty(); }
    @Override public boolean arrivedByTransfer(UUID player) { return false; }
    @Override public boolean leavingByTransfer(UUID player) { return false; }

    @Override
    public CompletionStage<ConnectResult> connect(UUID player, Target to) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> retire(String server) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> unretire(String server) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<NetworkStatus> status() {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<NetworkStatus> status(String target) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<BoostResult> boost(String group, int replicas, Duration forHowLong) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<StartedServer> startServer(String group, String key) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<StartedServer> startServer(String group, String key, StartOptions options) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> stopServer(String server) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> deleteServer(String group, String key) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<RestorePoints> restorePoints(String group, String key) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<RestoredWorld> restoreWorld(String group, String key, long generation) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Integer> stopBoosts(String group) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<ScaleResult> scale(String group, int replicas, Duration forHowLong) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Integer> resetScale(String group) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> acceptJoins(boolean accept) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    @Override
    public CompletionStage<Void> endRound() {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    final List<Integer> playable = new ArrayList<>();

    @Override
    public void playableSlots(int slots) {
        playable.add(slots);
    }

    @Override
    public CompletionStage<Void> announce(String state, Map<String, String> attributes) {
        return CompletableFuture.failedFuture(new UnsupportedOperationException("fake"));
    }

    private final List<String> held = new ArrayList<>();

    @Override
    public ReadinessHold holdReadiness(String reason) {
        held.add(reason);
        return new ReadinessHold() {
            private boolean released;

            @Override
            public void close() {
                if (!released) {
                    released = true;
                    held.remove(reason);
                }
            }
        };
    }

    List<String> heldReasons() {
        return List.copyOf(held);
    }

    @Override
    public EventBus events() {
        return listener -> () -> { };
    }
}
