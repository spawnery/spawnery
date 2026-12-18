# The generic server image: no server software. A pod's init container copies
# the build into /opt/server (spawnery-software fetch) and the entrypoint
# starts it. The pod spec is the one purpur-image.nix names, so this image must
# provide /usr/local/bin/spawnery-slp, port 25565, working directory /data,
# scratch /tmp, a numeric user, and nothing else writable.
{ bash
, buildEnv
, coreutils
, findutils
, jdk25_headless
, runCommand
, unzip
, spawnery-slp
, spawnery-config
, spawnery-software
, agents
, imageVersion
, oci-common
}:

let
  agent = runCommand "server-agent-image-path" { } ''
    install -Dm644 ${agents}/share/spawnery/paper/spawnery-agent.jar \
      $out/opt/spawnery/agent/spawnery-agent.jar
  '';
in
oci-common.layeredImage {
  name = "ghcr.io/spawnery/server";
  tag = imageVersion;

  contents = [
    (buildEnv {
      name = "server-tools";
      # The full JDK: any build the depot serves must find its modules, and
      # spawnery-software prepare runs the bundler with this java.
      paths = [ bash coreutils findutils unzip jdk25_headless ];
      pathsToLink = [ "/bin" ];
    })
    oci-common.passwd
    oci-common.group
    oci-common.caBundle
    agent
    (oci-common.binIn { package = spawnery-slp; name = "spawnery-slp"; })
    (oci-common.binIn { package = spawnery-config; name = "spawnery-config"; })
    (oci-common.binIn { package = spawnery-software; name = "spawnery-software"; })
    (oci-common.entrypointFrom ../image/entrypoint.sh)
  ];

  config = {
    Env = [
      "HOME=/data"
      "PATH=/bin:/usr/local/bin"
      "SPAWNERY_PAPER_HOME=/opt/server"
      "SPAWNERY_AGENT_JAR=/opt/spawnery/agent/spawnery-agent.jar"
    ];
    ExposedPorts = { "25565/tcp" = { }; };
    Entrypoint = [ "/usr/local/bin/spawnery-entrypoint" ];
    Labels = {
      "org.opencontainers.image.title" = "Spawnery server image";
      "org.opencontainers.image.version" = imageVersion;
      "org.opencontainers.image.source" = "https://github.com/spawnery/spawnery";
    };
  };
}
