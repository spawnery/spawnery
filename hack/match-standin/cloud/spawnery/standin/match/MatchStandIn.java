package cloud.spawnery.standin.match;

import cloud.spawnery.agent.api.Match;
import cloud.spawnery.agent.api.MatchHost;
import cloud.spawnery.agent.api.Spawnery;
import java.util.Map;
import java.util.Random;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import org.bukkit.Bukkit;
import org.bukkit.Location;
import org.bukkit.Material;
import org.bukkit.NamespacedKey;
import org.bukkit.World;
import org.bukkit.WorldCreator;
import org.bukkit.entity.Player;
import org.bukkit.event.EventHandler;
import org.bukkit.event.EventPriority;
import org.bukkit.event.Listener;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.event.player.PlayerQuitEvent;
import org.bukkit.event.world.WorldUnloadEvent;
import org.bukkit.generator.ChunkGenerator;
import org.bukkit.generator.WorldInfo;
import org.bukkit.plugin.java.JavaPlugin;

public final class MatchStandIn extends JavaPlugin implements Listener {
    private static final String ARENA = "arena";

    private final Map<String, Match> arenas = new ConcurrentHashMap<>();

    @Override
    public void onEnable() {
        getServer().getPluginManager().registerEvents(this, this);
        Spawnery.api().hostGame("skyduel", new MatchHost() {
            @Override
            public void onStart(Match match) {
                String name = match.worldName(ARENA);
                World world = new WorldCreator(name).generator(new OneBlock()).createWorld();
                arenas.put(name, match);
                getLogger().info("world=" + name + " folder=" + world.getWorldFolder().toPath().normalize()
                        + " owner=" + owner(name) + " autosave=" + world.isAutoSave()
                        + " worldNames=" + match.worldNames());
                match.open();
            }

            @Override
            public void onEnd(Match match) {
                getLogger().info("onEnd match=" + match.info().id() + " worldNames=" + match.worldNames()
                        + " players=" + match.players());
            }

            @Override
            public void onJoin(Match match, UUID player) {
                getLogger().info("onJoin match=" + match.info().id() + " player=" + player);
                Player p = Bukkit.getPlayer(player);
                if (p == null) {
                    return;
                }
                Location at = p.getLocation();
                Location spawn = Bukkit.getWorlds().get(0).getSpawnLocation();
                getLogger().info("landed match=" + match.info().id() + " player=" + player
                        + " world=" + at.getWorld().getName()
                        + " block=" + at.getBlockX() + "," + at.getBlockY() + "," + at.getBlockZ()
                        + " holding=" + spawn.getWorld().getName()
                        + " spawn=" + spawn.getBlockX() + "," + spawn.getBlockY() + "," + spawn.getBlockZ());
                World arena = Bukkit.getWorld(NamespacedKey.minecraft(match.worldName(ARENA)));
                if (arena == null) {
                    return;
                }
                p.getScheduler().run(MatchStandIn.this, task -> p.teleportAsync(arena.getSpawnLocation())
                        .thenAccept(ok -> getLogger().info(
                                "teleported player=" + player + " to=" + arena.getName() + " ok=" + ok)), null);
            }

            @Override
            public void onLeave(Match match, UUID player) {
                getLogger().info("onLeave match=" + match.info().id() + " player=" + player);
            }
        });
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onQuit(PlayerQuitEvent event) {
        getLogger().info("heard quit player=" + event.getPlayer().getUniqueId() + " match=" + matchOf(event.getPlayer()));
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onJoin(PlayerJoinEvent event) {
        getLogger().info("heard join player=" + event.getPlayer().getUniqueId() + " match=" + matchOf(event.getPlayer()));
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onUnload(WorldUnloadEvent event) {
        String name = event.getWorld().getName();
        Match match = arenas.remove(name);
        if (match == null) {
            return;
        }
        Bukkit.getGlobalRegionScheduler().run(this, task -> getLogger().info("unloaded world=" + name
                + " loaded=" + (Bukkit.getWorld(NamespacedKey.minecraft(name)) != null)
                + " owner=" + owner(name) + " worldNames=" + match.worldNames()));
    }

    private static String matchOf(Player player) {
        return Spawnery.api().matchOf(player.getUniqueId()).map(m -> m.info().id()).orElse("none");
    }

    private static String owner(String world) {
        return Spawnery.api().matchOfWorld(world).map(m -> m.info().id()).orElse("none");
    }

    private static final class OneBlock extends ChunkGenerator {
        @Override
        public void generateNoise(WorldInfo info, Random random, int chunkX, int chunkZ, ChunkData data) {
            if (chunkX == 0 && chunkZ == 0) {
                data.setBlock(0, 64, 0, Material.BEDROCK);
            }
        }

        @Override
        public Location getFixedSpawnLocation(World world, Random random) {
            return new Location(world, 0.5, 65, 0.5);
        }
    }
}
