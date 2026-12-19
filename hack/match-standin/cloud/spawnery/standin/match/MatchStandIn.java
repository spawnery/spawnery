package cloud.spawnery.standin.match;

import cloud.spawnery.agent.api.Match;
import cloud.spawnery.agent.api.MatchHost;
import cloud.spawnery.agent.api.Spawnery;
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
        });
    }
}
