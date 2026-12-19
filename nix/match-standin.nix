# Test-only and in no image: a Paper plugin that hosts the game skyduel, gives
# every match it is given a one-block world and opens it, sends each player
# who joins into that world, and logs what it did and what the agent told it,
# for test/e2e/matches_test.go. Compiled against the plugin API's sources, which
# stay out of the jar: the agent provides them at runtime, and a second copy
# would be a second SpawneryApi type.
{ lib
, stdenvNoCC
, jdk25_headless
, paper
  # hack/match-playground is built the same way, for the checks by hand.
, plugin ? "match-standin"
}:

stdenvNoCC.mkDerivation {
  pname = plugin;
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      (../hack + "/${plugin}")
      ../agent/api/src/main/java
    ];
  };

  nativeBuildInputs = [ jdk25_headless ];

  buildPhase = ''
    runHook preBuild
    paperClasspath=$(find ${paper.repo}/libraries -name '*.jar' | tr '\n' ':')
    mkdir -p classes/api classes/standin
    javac --release 21 -d classes/api $(find agent/api/src/main/java -name '*.java')
    javac --release 21 -d classes/standin -cp "classes/api:$paperClasspath" \
      $(find hack/${plugin} -name '*.java')
    cp hack/${plugin}/paper-plugin.yml classes/standin/
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    mkdir -p $out
    jar --create --file $out/${plugin}.jar -C classes/standin .
    runHook postInstall
  '';

  meta.platforms = lib.platforms.all;
}
