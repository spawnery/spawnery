# Test-only and in no image: the real LuckPerms Bukkit jar, which
# hack/e2e-matches-luckperms.sh puts beside the stand-in game plugin to see
# what a permissions plugin does with the quit and join a match switch
# replays. LuckPerms is MIT-licensed; the jar is fetched here and never
# committed. URL and build number from https://metadata.luckperms.net/data/all.
{ fetchurl
, lib
, runCommand
}:

let
  central = path: "https://repo1.maven.org/maven2/${path}";

  # What LuckPerms downloads into plugins/LuckPerms/libs/ at its first start on
  # Bukkit with H2 storage, under the file names it looks for there, which a
  # pod without a way out cannot fetch. It takes a file that exists without
  # checking it; each hash is the checksum its Dependency enum downloads
  # against. It writes the -remapped jars beside them itself, offline, with
  # asm, asm-commons and jar-relocator; they differ from one start to the
  # next, so they cannot be pinned.
  libraries = {
    "adventure-4.21.1.jar" = {
      path = "me/lucko/adventure-api/4.21.1/adventure-api-4.21.1.jar";
      hash = "sha256-kQJlZ0gUxdTRRkskT43qiy2kpt9s654LvB0nqoCP6YE=";
    };
    "adventure-platform-4.21.1.jar" = {
      path = "me/lucko/adventure-platform-api/4.21.1/adventure-platform-api-4.21.1.jar";
      hash = "sha256-Kk8IkEMVa9ITBfC3yocpcXQiZ9CwN9VxeWjKUD8I0n0=";
    };
    "adventure-platform-bukkit-4.21.1.jar" = {
      path = "me/lucko/adventure-platform-bukkit/4.21.1/adventure-platform-bukkit-4.21.1.jar";
      hash = "sha256-NffwBnfT/Mc6VpsmTcaXPvckv9T4vPJD83adt0C8vao=";
    };
    "asm-9.8.jar" = {
      path = "org/ow2/asm/asm/9.8/asm-9.8.jar";
      hash = "sha256-h26raoPa7K1cpn65/KuwY8l7WuuM8fynqYns3hdSIFE=";
    };
    "asm-commons-9.8.jar" = {
      path = "org/ow2/asm/asm-commons/9.8/asm-commons-9.8.jar";
      hash = "sha256-MwGhwctMWfzFKSZI2sHXxa7UwPBn376IhzuM3+d0BPQ=";
    };
    "bytebuddy-1.15.11.jar" = {
      path = "net/bytebuddy/byte-buddy/1.15.11/byte-buddy-1.15.11.jar";
      hash = "sha256-+giZiq4ee9roO94HEsUOhETXHA4MGWuyJHrejUrQ65A=";
    };
    "caffeine-3.2.0.jar" = {
      path = "com/github/ben-manes/caffeine/caffeine/3.2.0/caffeine-3.2.0.jar";
      hash = "sha256-7EEd/fDAPyUhhkjOiYYWMLcWgOWFippyeOusjlXKs9c=";
    };
    "commodore-2.3.jar" = {
      path = "me/lucko/commodore/2.3/commodore-2.3.jar";
      hash = "sha256-iqOEgGY51q1qkrydD9jgUncfOxKQCxig2N2XtmI5sL4=";
    };
    "commodore-file-1.1.jar" = {
      path = "me/lucko/commodore-file/1.1/commodore-file-1.1.jar";
      hash = "sha256-PzE88NE5m4523LkXWeXRArB1lMIaRsdJm8/Oy4wo+5c=";
    };
    "event-3.0.0.jar" = {
      path = "net/kyori/event-api/3.0.0/event-api-3.0.0.jar";
      hash = "sha256-yjvdTdAyktl3iFEQFLHC3qYwwt7/DbCd7Zc8Q4SlIag=";
    };
    "h2-driver-2.1.214.jar" = {
      path = "com/h2database/h2/2.1.214/h2-2.1.214.jar";
      hash = "sha256-1iPNwPYdIYz1SajQnxw5H/kQlhFrIuJHVHX85PvnK9A=";
    };
    "jar-relocator-1.7.jar" = {
      path = "me/lucko/jar-relocator/1.7/jar-relocator-1.7.jar";
      hash = "sha256-b30RhOF6kHiHl+O5suNLh/+eAr1iOFEFLXhwkHHDu4I=";
    };
    "okhttp-3.14.9.jar" = {
      path = "com/squareup/okhttp3/okhttp/3.14.9/okhttp-3.14.9.jar";
      hash = "sha256-JXD6tVUVy/iB16TO70n8UVSQvAJwV+Zmd2ooMkZa7KA=";
    };
    "okio-1.17.6.jar" = {
      path = "com/squareup/okio/okio/1.17.6/okio-1.17.6.jar";
      hash = "sha256-joiwVVI8yAYT37hE1Zh0DhCtpi9L2YMEzdFAxYVMw7Y=";
    };
  };
in
rec {
  luckpermsVersion = "5.5.96";
  luckpermsBuild = "1683";

  jar = fetchurl {
    url = "https://download.luckperms.net/${luckpermsBuild}/bukkit/loader/LuckPerms-Bukkit-${luckpermsVersion}.jar";
    hash = "sha256-dDTM2ead2EQ/bI/xQR9UyGkFjsbQSc/OyFZYnFf24Mw=";
  };

  # The libraries of this version, as files and not links: they are copied
  # onto a kind node. A version bump has to take the new list.
  libs = runCommand "luckperms-${luckpermsVersion}-libs" { } (''
    mkdir -p $out
  '' + lib.concatStrings (lib.mapAttrsToList
    (name: dep: ''
      cp ${fetchurl { url = central dep.path; inherit (dep) hash; }} $out/${name}
    '')
    libraries));
}
