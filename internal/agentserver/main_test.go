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

package agentserver_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/testenv"
)

func TestMain(m *testing.M) {
	// Before m.Run, since the tests create the series themselves.
	if n := testutil.CollectAndCount(agentserver.MatchStartsRefused); n != 7 {
		fmt.Fprintf(os.Stderr, "%d match start refusal series at init, want the seven reasons\n", n)
		os.Exit(1)
	}
	if n := testutil.CollectAndCount(agentserver.MatchOrdersRefused); n != 6 {
		fmt.Fprintf(os.Stderr, "%d match order refusal series at init, want the six reasons\n", n)
		os.Exit(1)
	}
	code := m.Run()
	_ = testenv.Stop()
	os.Exit(code)
}
