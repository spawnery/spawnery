package cloud.spawnery.playground.match;

import cloud.spawnery.agent.api.Match;
import cloud.spawnery.agent.api.MatchHost;
import cloud.spawnery.agent.api.MatchInfo;
import cloud.spawnery.agent.api.Spawnery;
import cloud.spawnery.agent.api.SpawneryApi;
import cloud.spawnery.agent.api.Target;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.UUID;
import java.util.concurrent.CompletionStage;
import org.bukkit.Bukkit;
import org.bukkit.GameMode;
import org.bukkit.Material;
import org.bukkit.NamespacedKey;
import org.bukkit.World;
import org.bukkit.WorldCreator;
import org.bukkit.WorldType;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.entity.Player;
import org.bukkit.event.EventHandler;
import org.bukkit.event.EventPriority;
import org.bukkit.event.Listener;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.event.player.PlayerQuitEvent;
import org.bukkit.inventory.ItemStack;
import org.bukkit.plugin.java.JavaPlugin;

public final class MatchPlayground extends JavaPlugin implements Listener {
    private static final String GAME_ENV = "PLAYGROUND_GAME";
    private static final String ARENA = "arena";
    private static final String NETHER = "arena_nether";
    private static final String SEND_ON = "sendOn";

    @Override
    public void onEnable() {
        getServer().getCommandMap().register("playground", new Mp());
        getServer().getPluginManager().registerEvents(this, this);
        SpawneryApi api = Spawnery.api();
        String game = System.getenv(GAME_ENV);
        if (game == null) {
            return;
        }
        api.hostGame(game, new MatchHost() {
            @Override
            public void onStart(Match match) {
                World arena = new WorldCreator(match.worldName(ARENA)).type(WorldType.FLAT).createWorld();
                new WorldCreator(match.worldName(NETHER)).environment(World.Environment.NETHER).createWorld();
                getLogger().info("onStart match=" + match.info().id() + " arena=" + arena.getName()
                        + " worldNames=" + match.worldNames());
                match.open();
            }

            @Override
            public void onEnd(Match match) {
                getLogger().info("onEnd match=" + match.info().id() + " players=" + match.players()
                        + " attributes=" + match.info().attributes());
                String to = match.info().attributes().get(SEND_ON);
                if (to == null) {
                    return;
                }
                for (UUID player : match.players()) {
                    api.connect(player, Target.group(to)).whenComplete((result, failure) -> getLogger().info(
                            "sent on player=" + player + " to=" + to + " result=" + result + " failure=" + failure));
                }
            }

            @Override
            public void onJoin(Match match, UUID player) {
                getLogger().info("onJoin match=" + match.info().id() + " player=" + player);
                Player p = Bukkit.getPlayer(player);
                World arena = Bukkit.getWorld(NamespacedKey.minecraft(match.worldName(ARENA)));
                if (p == null || arena == null) {
                    return;
                }
                p.getScheduler().run(MatchPlayground.this, task -> {
                    p.setGameMode(GameMode.SURVIVAL);
                    p.getInventory().clear();
                    p.getInventory().addItem(new ItemStack(Material.OBSIDIAN, 14),
                            new ItemStack(Material.FLINT_AND_STEEL), new ItemStack(Material.IRON_SWORD),
                            new ItemStack(Material.COOKED_BEEF, 16));
                    p.teleportAsync(arena.getSpawnLocation()).thenAccept(ok -> getLogger().info(
                            "teleported player=" + player + " to=" + arena.getName() + " ok=" + ok));
                }, null);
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

    private static String matchOf(Player player) {
        return Spawnery.api().matchOf(player.getUniqueId()).map(m -> m.info().id()).orElse("none");
    }

    private final class Mp extends Command {
        Mp() {
            super("mp");
            setDescription("start <game> [sendOn-group] | list | join <id> | play <game> | end <id> | lobby | die | who");
        }

        @Override
        public boolean execute(CommandSender sender, String label, String[] args) {
            SpawneryApi api = Spawnery.api();
            String verb = args.length == 0 ? "" : args[0];
            String arg = args.length > 1 ? args[1] : "";
            if (arg.isEmpty() && (verb.equals("start") || verb.equals("play"))) {
                verb = "";
            }
            switch (verb) {
                case "start" -> report(sender, "start", api.startMatch(arg,
                        args.length > 2 ? Map.of(SEND_ON, args[2]) : Map.of()));
                case "list" -> {
                    List<MatchInfo> matches = api.matches();
                    sender.sendMessage(matches.size() + " matches");
                    for (MatchInfo m : matches) {
                        sender.sendMessage(m.id() + " " + m.name() + " " + m.state() + " on " + m.server()
                                + " players=" + m.players().size() + "/" + m.maxPlayers());
                    }
                }
                case "join" -> find(api, arg).ifPresentOrElse(
                        m -> player(sender).ifPresent(p -> report(sender, "join " + m.name(),
                                api.connect(p.getUniqueId(), Target.match(m.id())))),
                        () -> sender.sendMessage("no match whose id or name starts with '" + arg + "'"));
                case "play" -> player(sender).ifPresent(p -> report(sender, "play",
                        api.connect(p.getUniqueId(), Target.game(arg))));
                case "end" -> find(api, arg).ifPresentOrElse(
                        m -> report(sender, "end " + m.name(), api.endMatch(m.id())),
                        () -> sender.sendMessage("no match whose id or name starts with '" + arg + "'"));
                case "lobby" -> player(sender).ifPresent(p -> report(sender, "lobby",
                        api.connect(p.getUniqueId(), Target.group("lobby"))));
                case "die" -> player(sender).ifPresent(p -> p.setHealth(0));
                case "who" -> player(sender).ifPresent(p -> {
                    sender.sendMessage("you: world=" + p.getWorld().getName()
                            + " match=" + api.matchOf(p.getUniqueId()).map(m -> m.info().name()).orElse("none"));
                    for (Player other : Bukkit.getOnlinePlayers()) {
                        if (!other.equals(p)) {
                            sender.sendMessage(other.getName() + ": canSee=" + p.canSee(other)
                                    + " world=" + other.getWorld().getName() + " match="
                                    + api.matchOf(other.getUniqueId()).map(m -> m.info().name()).orElse("none"));
                        }
                    }
                });
                default -> sender.sendMessage("/mp " + getDescription());
            }
            return true;
        }

        private Optional<MatchInfo> find(SpawneryApi api, String prefix) {
            if (prefix.isEmpty()) {
                return Optional.empty();
            }
            return api.matches().stream()
                    .filter(m -> m.id().startsWith(prefix) || m.name().startsWith(prefix))
                    .findFirst();
        }

        private Optional<Player> player(CommandSender sender) {
            if (sender instanceof Player p) {
                return Optional.of(p);
            }
            sender.sendMessage("only a player can do that");
            return Optional.empty();
        }

        private void report(CommandSender sender, String what, CompletionStage<?> stage) {
            stage.whenComplete((result, failure) -> {
                String line = what + ": " + (failure == null ? String.valueOf(result) : "failed: " + failure);
                getLogger().info(line);
                sender.sendMessage(line);
            });
        }
    }
}
