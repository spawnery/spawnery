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
}:

stdenvNoCC.mkDerivation {
  pname = "match-standin";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../hack/match-standin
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
      $(find hack/match-standin -name '*.java')
    cp hack/match-standin/paper-plugin.yml classes/standin/
    runHook postBuild
  '';

  installPhase = ''
    runHook preInstall
    mkdir -p $out
    jar --create --file $out/match-standin.jar -C classes/standin .
    runHook postInstall
  '';

  meta.platforms = lib.platforms.all;
}
