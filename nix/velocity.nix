# The pinned Velocity artifact, a fat jar that needs no build-time patching.
# The 4.x line because 3.x never learned Minecraft 26.3, and 4.4.1 because it
# is the first release that accepts 26.4.1 clients; its classes are major 69,
# so the agents' tests need Java 25 (see nix/agents.nix).
{ fetchurl }:

rec {
  velocityVersion = "4.4.1";
  velocityBuild = "1";

  jar = fetchurl {
    url = "https://fill-data.papermc.io/v1/objects/b42e65870c967e066c4ec464fcebfa115658facb676e0cce6077116b094e0b78/velocity-${velocityVersion}-${velocityBuild}.jar";
    hash = "sha256-tC5lhwyWfgZsTsRk/Ov6EVZY+stnbgzOYHcRawlOC3g=";
  };

  # On a version bump, refresh internal/render/defaults/velocity.default.toml
  # (and the config-version the renderer writes) from the pinned jar:
  #
  #   JAR=$(nix build .#velocity-jar --no-link --print-out-paths)
  #   jar xf "$JAR" default-velocity.toml && cat default-velocity.toml
  #
  # Velocity otherwise migrates a rendered velocity.toml on first start.
}
