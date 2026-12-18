# The depot: a static binary serving prepared server builds from a claim at
# /var/lib/spawnery-depot. It takes only the identity from oci-common, as the
# operator image does.
{ dockerTools
, spawnery-depot
, operatorVersion
, oci-common
}:

dockerTools.buildLayeredImage {
  name = "ghcr.io/spawnery/spawnery-depot";
  tag = operatorVersion;
  architecture = "amd64";
  contents = [
    oci-common.passwd
    oci-common.group
    (oci-common.binIn { package = spawnery-depot; name = "spawnery-depot"; })
  ];
  config = {
    User = "${toString oci-common.uid}:${toString oci-common.gid}";
    WorkingDir = "/";
    Entrypoint = [ "/usr/local/bin/spawnery-depot" ];
    ExposedPorts."8080/tcp" = { };
    Labels = {
      "org.opencontainers.image.title" = "Spawnery depot";
      "org.opencontainers.image.version" = operatorVersion;
      "org.opencontainers.image.source" = "https://github.com/spawnery/spawnery";
    };
  };
}
