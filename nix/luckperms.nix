# Test-only and in no image: the real LuckPerms Bukkit jar, which
# hack/e2e-matches-luckperms.sh puts beside the stand-in game plugin to see
# what a permissions plugin does with the quit and join a match switch
# replays. LuckPerms is MIT-licensed; the jar is fetched here and never
# committed. URL and build number from https://metadata.luckperms.net/data/all.
{ fetchurl }:

rec {
  luckpermsVersion = "5.5.96";
  luckpermsBuild = "1683";

  jar = fetchurl {
    url = "https://download.luckperms.net/${luckpermsBuild}/bukkit/loader/LuckPerms-Bukkit-${luckpermsVersion}.jar";
    hash = "sha256-dDTM2ead2EQ/bI/xQR9UyGkFjsbQSc/OyFZYnFf24Mw=";
  };
}
