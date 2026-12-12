# The pinned Velocity artifact, a fat jar that needs no build-time patching.
# The 4.x line because 3.x never learned Minecraft 26.3, and a 4.3.2 snapshot
# because no release carries 26.4 yet (it arrived in build 54); its classes are
# major 69, so the agents' tests need Java 25 (see nix/agents.nix).
{ fetchurl }:

rec {
  velocityVersion = "4.3.2-SNAPSHOT";
  velocityBuild = "59";

  jar = fetchurl {
    url = "https://fill-data.papermc.io/v1/objects/6622980619aead6af068aa92cc4d0b2078c1e1e58720d17afde213149397c9df/velocity-${velocityVersion}-${velocityBuild}.jar";
    hash = "sha256-ZiKYBhmurWrwaKqSzE0LIHjB4eWHINF6/eITFJOXyd8=";
  };

  # On a version bump, refresh internal/render/defaults/velocity.default.toml
  # (and the config-version the renderer writes) from the pinned jar:
  #
  #   JAR=$(nix build .#velocity-jar --no-link --print-out-paths)
  #   jar xf "$JAR" default-velocity.toml && cat default-velocity.toml
  #
  # Velocity otherwise migrates a rendered velocity.toml on first start.
}
