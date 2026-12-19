/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package agentserver

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/spawnery/spawnery/internal/testenv"
)

func TestTheSeatBoundAgreesWithThePaperAgent(t *testing.T) {
	const source = "agent/paper/src/main/kotlin/cloud/spawnery/agent/paper/MatchSeats.kt"
	raw, err := os.ReadFile(testenv.RepoPath(t, source))
	if err != nil {
		t.Fatalf("read the Paper agent's source: %v", err)
	}
	m := regexp.MustCompile(`(?m)^\s*const val MAX_SEATS\s*=\s*([\d_]+)\s*$`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("no `const val MAX_SEATS = <number>` in %s. Either it was renamed, in which "+
			"case this test has to follow it, or it is gone, and nothing bounds the seats a "+
			"server reports", source)
	}
	got, err := strconv.Atoi(strings.ReplaceAll(string(m[1]), "_", ""))
	if err != nil {
		t.Fatalf("MAX_SEATS = %q, which is not a number: %v", m[1], err)
	}
	if got != MaxSeatsPerServer {
		t.Errorf("%s declares MAX_SEATS = %d, MaxSeatsPerServer = %d.\n"+
			"Above the operator's bound, a server that grants every seat it may sends a "+
			"report the operator discards whole, and its matches vanish from the network "+
			"picture. Below it, the server refuses FULL seats the operator counts as free.",
			source, got, MaxSeatsPerServer)
	}
}
