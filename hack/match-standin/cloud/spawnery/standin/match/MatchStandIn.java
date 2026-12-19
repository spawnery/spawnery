package cloud.spawnery.standin.match;

import cloud.spawnery.agent.api.Match;
import cloud.spawnery.agent.api.MatchHost;
import cloud.spawnery.agent.api.Spawnery;
import java.util.UUID;
import org.bukkit.plugin.java.JavaPlugin;

public final class MatchStandIn extends JavaPlugin {
    @Override
    public void onEnable() {
        Spawnery.api().hostGame("skyduel", new MatchHost() {
            @Override
            public void onStart(Match match) {
                match.open();
            }

            @Override
            public void onEnd(Match match) {
            }

            @Override
            public void onJoin(Match match, UUID player) {
                getLogger().info("onJoin match=" + match.info().id() + " player=" + player);
            }

            @Override
            public void onLeave(Match match, UUID player) {
                getLogger().info("onLeave match=" + match.info().id() + " player=" + player);
            }
        });
    }
}
