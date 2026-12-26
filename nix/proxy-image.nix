# The generic proxy image: no proxy software, see server-image.nix.
{ bash
, buildEnv
, coreutils
, findutils
, lib
, openssl
, jdk25_headless
, runCommand
, spawnery-config
, spawnery-software
, agents
, imageVersion
, oci-common
}:

let
  agent = runCommand "proxy-agent-image-path" { } ''
    install -Dm644 ${agents}/share/spawnery/velocity/spawnery-agent.jar \
      $out/opt/spawnery/agent/spawnery-agent.jar
  '';
in
oci-common.layeredImage {
  name = "ghcr.io/spawnery/proxy";
  tag = imageVersion;

  contents = [
    (buildEnv {
      name = "proxy-tools";
      # The full JDK, as in the server image: velocity-jre is cut to the
      # modules of the Velocity build it was made for, not of any build.
      paths = [ bash coreutils findutils jdk25_headless ];
      pathsToLink = [ "/bin" ];
    })
    oci-common.passwd
    oci-common.group
    agent
    (oci-common.binIn { package = spawnery-config; name = "spawnery-config"; })
    (oci-common.binIn { package = spawnery-software; name = "spawnery-software"; })
    (oci-common.entrypointFrom ../image/velocity-entrypoint.sh)
  ];

  config = {
    Env = [
      "HOME=/data"
      "PATH=/bin:/usr/local/bin"
      # Geyser's NetherNet transport loads a native library that links against
      # OpenSSL 3. Without it only that listener fails and the proxy turns Ready.
      "LD_LIBRARY_PATH=${lib.makeLibraryPath [ openssl ]}"
      "SPAWNERY_VELOCITY_HOME=/opt/server"
      "SPAWNERY_AGENT_JAR=/opt/spawnery/agent/spawnery-agent.jar"
    ];
    ExposedPorts = { "25565/tcp" = { }; };
    Entrypoint = [ "/usr/local/bin/spawnery-entrypoint" ];
    Labels = {
      "org.opencontainers.image.title" = "Spawnery proxy image";
      "org.opencontainers.image.version" = imageVersion;
      "org.opencontainers.image.source" = "https://github.com/spawnery/spawnery";
    };
  };
}
