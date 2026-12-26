package cloud.spawnery.standin.match;

import cloud.spawnery.agent.api.Match;
import cloud.spawnery.agent.api.MatchHost;
import cloud.spawnery.agent.api.Spawnery;
import io.papermc.paper.event.player.AbstractRespawnEvent;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Random;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import java.util.function.Consumer;
import net.kyori.adventure.text.Component;
import org.bukkit.Axis;
import org.bukkit.Bukkit;
import org.bukkit.Location;
import org.bukkit.Material;
import org.bukkit.NamespacedKey;
import org.bukkit.World;
import org.bukkit.advancement.Advancement;
import org.bukkit.advancement.AdvancementProgress;
import org.bukkit.WorldCreator;
import org.bukkit.block.data.Orientable;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.entity.EntityType;
import org.bukkit.entity.Player;
import org.bukkit.event.Cancellable;
import org.bukkit.event.Event;
import org.bukkit.event.EventHandler;
import org.bukkit.event.EventPriority;
import org.bukkit.event.Listener;
import org.bukkit.event.entity.EntitySpawnEvent;
import org.bukkit.event.player.PlayerChangedWorldEvent;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.event.player.AsyncPlayerPreLoginEvent;
import org.bukkit.event.player.PlayerPortalEvent;
import org.bukkit.event.player.PlayerQuitEvent;
import org.bukkit.event.player.PlayerRespawnEvent;
import org.bukkit.event.world.WorldEvent;
import org.bukkit.event.world.WorldUnloadEvent;
import org.bukkit.generator.ChunkGenerator;
import org.bukkit.generator.WorldInfo;
import org.bukkit.permissions.PermissionAttachment;
import org.bukkit.plugin.java.JavaPlugin;
import org.bukkit.scoreboard.Scoreboard;
import org.bukkit.scoreboard.Team;

public final class MatchStandIn extends JavaPlugin implements Listener {
    private static final String ARENA = "arena";
    // test/e2e's matchesManager.
    private static final String MANAGER = "matchadmin";
    private static final String JOIN_NODE = "spawnery.cloud.match.join";
    private static final List<String> MANAGER_NODES = List.of(
            "spawnery.cloud.match.manage", "spawnery.cloud.read", "spawnery.cloud.status");
    // test/e2e's fullBypasser and matchesGroup.
    private static final String BYPASSER = "full_bypass";
    private static final String BYPASS_NODE = "spawnery.join.full.duels";
    // The games of test/e2e/manifests/matches.yaml; a group that lists only skyduel refuses sprint.
    private static final List<String> GAMES = List.of("skyduel", "sprint");
    // The match attribute that asks for siblings: "nether", "end" or both, comma-separated.
    private static final String WORLDS = "worlds";
    // Longer than a player's portal cooldown, which a player standing in a portal keeps renewing.
    private static final long PORTAL_STEP_IN_TICKS = 60;
    // Canvas fires these instead of PlayerRespawnEvent and WorldUnloadEvent.
    private static final String CANVAS_RESPAWN = "io.canvasmc.canvas.event.PlayerRespawnAsyncEvent";
    private static final String CANVAS_UNLOAD = "io.canvasmc.canvas.event.world.WorldUnloadAsyncEvent";
    // Canvas's unload ends 0.4 to 1.7 s after its event; past this the line reports the world still loaded.
    private static final long UNLOAD_WAIT_TICKS = 600;

    private final Map<String, Match> arenas = new ConcurrentHashMap<>();
    private final Map<UUID, PermissionAttachment> attachments = new ConcurrentHashMap<>();
    private final Set<String> heldUnloads = ConcurrentHashMap.newKeySet();
    private final Set<String> dragonsRefused = ConcurrentHashMap.newKeySet();
    // Players whose next onJoin leaves them where they stand.
    private final Set<UUID> lingering = ConcurrentHashMap.newKeySet();
    private final Map<UUID, String> worldOf = new ConcurrentHashMap<>();
    private final Set<String> refused = ConcurrentHashMap.newKeySet();

    @Override
    public void onEnable() {
        getServer().getPluginManager().registerEvents(this, this);
        listenOnCanvas();
        getServer().getCommandMap().register("standin", new StandInCommand());
        Spawnery.api().events().subscribe(event -> {
            if (event.kind().startsWith("Match")) {
                getLogger().info("cloud event kind=" + event.kind() + " subject=" + event.subject()
                        + " match=" + event.match() + " reason=" + event.reason());
            }
        });
        MatchHost host = new MatchHost() {
            @Override
            public void onStart(Match match) {
                String name = match.worldName(ARENA);
                World world = new WorldCreator(name).generator(new OneBlock()).createWorld();
                arenas.put(name, match);
                getLogger().info("world=" + name + " folder=" + world.getWorldFolder().toPath().normalize()
                        + " owner=" + owner(name) + " autosave=" + world.isAutoSave()
                        + " worldNames=" + match.worldNames());
                String asked = match.info().attributes().getOrDefault(WORLDS, "");
                if (asked.contains("nether")) {
                    sibling(match, ARENA + "_nether", World.Environment.NETHER);
                }
                if (asked.contains("end")) {
                    sibling(match, ARENA + "_the_end", World.Environment.THE_END);
                }
                match.open();
            }

            @Override
            public void onEnd(Match match) {
                getLogger().info("onEnd match=" + match.info().id() + " worldNames=" + match.worldNames()
                        + " players=" + match.players());
                for (UUID player : match.players()) {
                    Player p = Bukkit.getPlayer(player);
                    getLogger().info("onEnd where match=" + match.info().id() + " player=" + player
                            + " world=" + (p == null ? "offline" : p.getWorld().getName()));
                }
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
                if (lingering.remove(player)) {
                    getLogger().info("lingering match=" + match.info().id() + " player=" + player
                            + " world=" + p.getWorld().getName());
                    return;
                }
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
        };
        for (String game : GAMES) {
            try {
                Spawnery.api().hostGame(game, host);
            } catch (RuntimeException e) {
                getLogger().info("hosts no " + game + " here: " + e.getMessage());
            }
        }
    }

    private void sibling(Match match, String base, World.Environment environment) {
        String name = match.worldName(base);
        new WorldCreator(name).environment(environment).generator(new OneBlock()).createWorld();
        getLogger().info("sibling world=" + name + " environment=" + environment + " owner=" + owner(name));
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onQuit(PlayerQuitEvent event) {
        UUID id = event.getPlayer().getUniqueId();
        getLogger().info("heard quit player=" + id + " match=" + matchOf(event.getPlayer()));
        PermissionAttachment attachment = attachments.remove(id);
        if (attachment != null) {
            event.getPlayer().removeAttachment(attachment);
        }
        // A switch between two matches replays the quit with the player still online.
        Bukkit.getGlobalRegionScheduler().runDelayed(this, task -> {
            if (Bukkit.getPlayer(id) == null) {
                lingering.remove(id);
            }
        }, 1);
    }

    // Before the agent's seat check at HIGH, which then leaves the seat as never logged in for.
    @EventHandler(priority = EventPriority.LOWEST)
    public void onPreLogin(AsyncPlayerPreLoginEvent event) {
        if (refused.contains(event.getName())) {
            event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, Component.text("refused by the stand-in"));
            getLogger().info("refused login player=" + event.getName());
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onJoin(PlayerJoinEvent event) {
        Player p = event.getPlayer();
        getLogger().info("heard join player=" + p.getUniqueId() + " match=" + matchOf(p));
        PermissionAttachment attachment = p.addAttachment(this);
        attachment.setPermission(JOIN_NODE, true);
        boolean manage = p.getName().equals(MANAGER);
        if (manage) {
            MANAGER_NODES.forEach(node -> attachment.setPermission(node, true));
        }
        boolean full = p.getName().equals(BYPASSER);
        if (full) {
            attachment.setPermission(BYPASS_NODE, true);
        }
        PermissionAttachment earlier = attachments.put(p.getUniqueId(), attachment);
        if (earlier != null) {
            p.removeAttachment(earlier);
        }
        p.updateCommands();
        getLogger().info("permissions player=" + p.getName() + " join=true manage=" + manage + " full=" + full);
    }

    private void listenOnCanvas() {
        Class<? extends Event> respawn;
        Class<? extends Event> unload;
        try {
            respawn = Class.forName(CANVAS_RESPAWN).asSubclass(Event.class);
            unload = Class.forName(CANVAS_UNLOAD).asSubclass(Event.class);
        } catch (ClassNotFoundException e) {
            getLogger().info("not on Canvas: no " + e.getMessage());
            return;
        }
        on(respawn, EventPriority.MONITOR, false, event -> respawned((AbstractRespawnEvent) event));
        on(unload, EventPriority.HIGH, false, event -> refuseHeld(((WorldEvent) event).getWorld().getName(),
                (Cancellable) event));
        on(unload, EventPriority.MONITOR, true, event -> awaitUnload(((WorldEvent) event).getWorld().getName()));
        // Canvas fires no PlayerChangedWorldEvent for teleportAsync.
        Bukkit.getGlobalRegionScheduler().runAtFixedRate(this, task -> watchWorlds(), 1, 1);
        getLogger().info("on Canvas: listening to " + respawn.getSimpleName() + " and " + unload.getSimpleName());
    }

    private void on(Class<? extends Event> type, EventPriority priority, boolean ignoreCancelled,
            Consumer<Event> handler) {
        getServer().getPluginManager().registerEvent(type, this, priority, (listener, event) -> {
            if (type.isInstance(event)) {
                handler.accept(event);
            }
        }, this, ignoreCancelled);
    }

    @EventHandler(priority = EventPriority.HIGH)
    public void onUnloadAsked(WorldUnloadEvent event) {
        refuseHeld(event.getWorld().getName(), event);
    }

    private void refuseHeld(String name, Cancellable event) {
        for (String match : heldUnloads) {
            if (name.startsWith(match + "_")) {
                event.setCancelled(true);
                getLogger().info("refused unload world=" + name);
                return;
            }
        }
    }

    @EventHandler(priority = EventPriority.MONITOR, ignoreCancelled = true)
    public void onUnload(WorldUnloadEvent event) {
        String name = event.getWorld().getName();
        Match match = arenas.remove(name);
        if (match != null) {
            Bukkit.getGlobalRegionScheduler().run(this, task -> logUnloaded(name, match));
        }
    }

    private void awaitUnload(String name) {
        Match match = arenas.remove(name);
        if (match == null) {
            return;
        }
        long[] waited = {0};
        Bukkit.getGlobalRegionScheduler().runAtFixedRate(this, task -> {
            if (loaded(name) && ++waited[0] < UNLOAD_WAIT_TICKS) {
                return;
            }
            task.cancel();
            Bukkit.getGlobalRegionScheduler().run(this, next -> logUnloaded(name, match));
        }, 1, 1);
    }

    private void logUnloaded(String name, Match match) {
        getLogger().info("unloaded world=" + name + " loaded=" + loaded(name) + " owner=" + owner(name)
                + " worldNames=" + match.worldNames());
    }

    private static boolean loaded(String name) {
        return Bukkit.getWorld(NamespacedKey.minecraft(name)) != null;
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onPortal(PlayerPortalEvent event) {
        Location to = event.getTo();
        getLogger().info("portal event player=" + event.getPlayer().getUniqueId() + " cause=" + event.getCause()
                + " from=" + event.getFrom().getWorld().getName()
                + " to=" + (to == null || to.getWorld() == null ? "none" : to.getWorld().getName())
                + " cancelled=" + event.isCancelled());
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onChangedWorld(PlayerChangedWorldEvent event) {
        changedWorld(event.getPlayer().getUniqueId(), event.getFrom().getName(), event.getPlayer().getWorld().getName());
    }

    private void watchWorlds() {
        Set<UUID> online = new HashSet<>();
        for (Player p : Bukkit.getOnlinePlayers()) {
            online.add(p.getUniqueId());
            String now = p.getWorld().getName();
            // Canvas names the new world before it places the player there, and isValid is false until it has.
            if (!p.isValid()) {
                continue;
            }
            String before = worldOf.put(p.getUniqueId(), now);
            if (before != null && !before.equals(now)) {
                changedWorld(p.getUniqueId(), before, now);
            }
        }
        worldOf.keySet().retainAll(online);
    }

    private void changedWorld(UUID player, String from, String to) {
        getLogger().info("changed world player=" + player + " from=" + from + " to=" + to);
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onRespawn(PlayerRespawnEvent event) {
        respawned(event);
    }

    private void respawned(AbstractRespawnEvent event) {
        getLogger().info("respawn player=" + event.getPlayer().getUniqueId() + " reason=" + event.getRespawnReason()
                + " world=" + event.getRespawnLocation().getWorld().getName());
    }

    // A dragon fight starts in every world of the end's dimension type, a match's end too.
    @EventHandler(priority = EventPriority.HIGHEST)
    public void onSpawn(EntitySpawnEvent event) {
        String world = event.getLocation().getWorld().getName();
        if (event.getEntityType() != EntityType.ENDER_DRAGON || Spawnery.api().matchOfWorld(world).isEmpty()) {
            return;
        }
        event.setCancelled(true);
        if (dragonsRefused.add(world)) {
            getLogger().info("refused a dragon in world=" + world);
        }
    }

    private static String matchOf(Player player) {
        try {
            return Spawnery.api().matchOf(player.getUniqueId()).map(m -> m.info().id()).orElse("none");
        } catch (RuntimeException e) {
            return "none";
        }
    }

    private static String owner(String world) {
        return Spawnery.api().matchOfWorld(world).map(m -> m.info().id()).orElse("none");
    }

    private final class StandInCommand extends Command {
        StandInCommand() {
            super("standin");
            setDescription("ping <token> | die | to <world|holding> | linger | portal nether|end | team [name]"
                    + " | door open|close | hold <match> | release <match> | refuse <name> | admit <name>"
                    + " | end | running <match> | advance | has <node>");
        }

        @Override
        public boolean execute(CommandSender sender, String label, String[] args) {
            String verb = args.length == 0 ? "" : args[0];
            String arg = args.length > 1 ? args[1] : "";
            switch (verb) {
                case "ping" -> asPlayer(sender, p -> p.getScheduler().runDelayed(MatchStandIn.this,
                        task -> p.sendMessage("pong " + arg), null, 10));
                case "die" -> asPlayer(sender, p -> {
                    getLogger().info("die player=" + p.getUniqueId() + " world=" + p.getWorld().getName());
                    p.setHealth(0);
                });
                case "to" -> asPlayer(sender, p -> to(p, arg));
                case "linger" -> asPlayer(sender, p -> {
                    lingering.add(p.getUniqueId());
                    getLogger().info("linger player=" + p.getUniqueId());
                });
                case "portal" -> asPlayer(sender, p -> portal(p, arg));
                // Canvas registers and removes teams on the global tick only.
                case "team" -> asPlayer(sender, p -> Bukkit.getGlobalRegionScheduler().run(MatchStandIn.this,
                        task -> team(p, arg)));
                case "door" -> {
                    boolean open = arg.equals("open");
                    Spawnery.api().acceptJoins(open).whenComplete((done, failure) ->
                            getLogger().info("door accept=" + open + " failure=" + failure));
                }
                case "hold" -> {
                    heldUnloads.add(arg);
                    getLogger().info("holding unloads match=" + arg);
                }
                case "release" -> {
                    heldUnloads.remove(arg);
                    getLogger().info("released unloads match=" + arg);
                }
                case "end" -> asPlayer(sender, p -> Spawnery.api().matchOf(p.getUniqueId()).ifPresentOrElse(m -> {
                    getLogger().info("end asked match=" + m.info().id() + " player=" + p.getUniqueId());
                    m.end();
                }, () -> getLogger().info("end asked player=" + p.getUniqueId() + " match=none")));
                case "running" -> arenas.values().stream().filter(m -> m.info().id().equals(arg)).findFirst()
                        .ifPresentOrElse(m -> {
                            m.running();
                            getLogger().info("running match=" + arg);
                        }, () -> getLogger().info("running match=" + arg + " unknown"));
                case "advance" -> asPlayer(sender, p -> {
                    Advancement advancement = Bukkit.getAdvancement(NamespacedKey.minecraft("story/mine_stone"));
                    AdvancementProgress progress = p.getAdvancementProgress(advancement);
                    progress.getAwardedCriteria().forEach(progress::revokeCriteria);
                    progress.getRemainingCriteria().forEach(progress::awardCriteria);
                    getLogger().info("advanced player=" + p.getUniqueId() + " done=" + progress.isDone());
                });
                case "refuse" -> {
                    refused.add(arg);
                    getLogger().info("refusing logins player=" + arg);
                }
                case "admit" -> {
                    refused.remove(arg);
                    getLogger().info("admitting logins player=" + arg);
                }
                case "has" -> asPlayer(sender, p -> {
                    boolean value = p.hasPermission(arg);
                    getLogger().info("has player=" + p.getUniqueId() + " node=" + arg + " value=" + value);
                    p.sendMessage("has " + arg + " " + value);
                });
                default -> sender.sendMessage("/standin " + getDescription());
            }
            return true;
        }

        private void asPlayer(CommandSender sender, java.util.function.Consumer<Player> action) {
            if (sender instanceof Player p) {
                action.accept(p);
            } else {
                sender.sendMessage("only a player can do that");
            }
        }
    }

    private void to(Player p, String name) {
        World world = name.equals("holding") ? Bukkit.getWorlds().get(0) : Bukkit.getWorld(NamespacedKey.minecraft(name));
        if (world == null) {
            getLogger().info("standin to player=" + p.getUniqueId() + " world=" + name + " missing");
            return;
        }
        p.teleportAsync(world.getSpawnLocation()).thenAccept(ok -> {
            Location at = p.getLocation();
            getLogger().info("standin to player=" + p.getUniqueId() + " world=" + world.getName() + " ok=" + ok
                    + " at=" + at.getWorld().getName() + "," + at.getBlockX() + "," + at.getBlockY() + "," + at.getBlockZ());
        });
    }

    /**
     * Builds a portal five blocks east of the player, stands them beside it, and steps them in once
     * the cooldown of an arrival through a portal has run out.
     */
    private void portal(Player p, String kind) {
        Material material = switch (kind) {
            case "nether" -> Material.NETHER_PORTAL;
            case "end" -> Material.END_PORTAL;
            default -> null;
        };
        if (material == null) {
            p.sendMessage("/standin portal nether|end");
            return;
        }
        Location here = p.getLocation();
        World world = here.getWorld();
        int x = here.getBlockX() + 5;
        int y = here.getBlockY();
        int z = here.getBlockZ();
        for (int dx = -1; dx <= 2; dx++) {
            for (int dz = -1; dz <= 3; dz++) {
                world.getBlockAt(x + dx, y - 1, z + dz).setType(Material.OBSIDIAN, false);
                for (int dy = 0; dy <= 3; dy++) {
                    world.getBlockAt(x + dx, y + dy, z + dz).setType(Material.AIR, false);
                }
            }
        }
        if (material == Material.NETHER_PORTAL) {
            for (int dy = 0; dy <= 3; dy++) {
                world.getBlockAt(x - 1, y + dy, z).setType(Material.OBSIDIAN, false);
                world.getBlockAt(x + 2, y + dy, z).setType(Material.OBSIDIAN, false);
            }
            for (int dx = 0; dx <= 1; dx++) {
                world.getBlockAt(x + dx, y + 3, z).setType(Material.OBSIDIAN, false);
                for (int dy = 0; dy <= 2; dy++) {
                    Orientable portal = (Orientable) Material.NETHER_PORTAL.createBlockData();
                    portal.setAxis(Axis.X);
                    world.getBlockAt(x + dx, y + dy, z).setBlockData(portal, false);
                }
            }
        } else {
            world.getBlockAt(x, y, z).setType(Material.END_PORTAL, false);
        }
        Location beside = new Location(world, x + 0.5, y, z + 2.5);
        Location inside = new Location(world, x + 0.5, y, z + 0.5);
        p.teleportAsync(beside).thenAccept(ok -> {
            getLogger().info("portal built player=" + p.getUniqueId() + " kind=" + kind + " world=" + world.getName()
                    + " at=" + x + "," + y + "," + z + " beside=" + ok);
            p.getScheduler().runDelayed(this, task -> p.teleportAsync(inside).thenAccept(in -> getLogger().info(
                    "portal entered player=" + p.getUniqueId() + " kind=" + kind + " world=" + world.getName()
                            + " ok=" + in)), null, PORTAL_STEP_IN_TICKS);
        });
    }

    private void team(Player p, String name) {
        Scoreboard board = Bukkit.getScoreboardManager().getMainScoreboard();
        Team current = board.getEntryTeam(p.getName());
        if (current != null) {
            current.removeEntry(p.getName());
            if (current.getEntries().isEmpty()) {
                current.unregister();
            }
        }
        if (!name.isEmpty()) {
            Team team = board.getTeam(name);
            if (team == null) {
                team = board.registerNewTeam(name);
            }
            team.addEntry(p.getName());
        }
        getLogger().info("team player=" + p.getName() + " team=" + (name.isEmpty() ? "none" : name));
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
