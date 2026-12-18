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
	"slices"
	"sync"

	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/serverreg"
)

// maxEndsInFlight bounds the id-less EndMatch orders on a pod's stream whose
// matches its reports still list. The agent reports after every end, and a
// report is handled on the loop that empties the outbox, so ordering every
// listed end again with each report outgrows the outbox and cuts the session.
const maxEndsInFlight = serverreg.DefaultOutboxSize / 2

// endsInFlight is, per pod UID, the matches whose end was ordered on the pod's
// current stream and which its reports still list.
type endsInFlight struct {
	mu   sync.Mutex
	pods map[string]map[string]bool
}

func newEndsInFlight() *endsInFlight {
	return &endsInFlight{pods: make(map[string]map[string]bool)}
}

// reset forgets the pod's orders: what its last stream still held in the
// outbox went with it.
func (e *endsInFlight) reset(podUID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.pods, podUID)
}

// settle keeps only the orders whose match the pod's report still lists.
func (e *endsInFlight) settle(podUID string, listed []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	pod := e.pods[podUID]
	for id := range pod {
		if !slices.Contains(listed, id) {
			delete(pod, id)
		}
	}
	e.prune(podUID)
}

// take returns, in order, the ids of want not yet under way that fit beside
// those that are, and counts them as under way.
func (e *endsInFlight) take(podUID string, want []string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	pod := e.pods[podUID]
	if pod == nil {
		pod = make(map[string]bool)
		e.pods[podUID] = pod
	}
	var taken []string
	for _, id := range want {
		if len(pod) >= maxEndsInFlight {
			break
		}
		if !pod[id] {
			pod[id] = true
			taken = append(taken, id)
		}
	}
	e.prune(podUID)
	return taken
}

func (e *endsInFlight) giveBack(podUID string, ids []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range ids {
		delete(e.pods[podUID], id)
	}
	e.prune(podUID)
}

// Callers hold e.mu.
func (e *endsInFlight) prune(podUID string) {
	if len(e.pods[podUID]) == 0 {
		delete(e.pods, podUID)
	}
}

// orderEnds sends an id-less EndMatch for each of ids the bound lets through,
// in order, and returns those that went out. reachable is false once the pod's
// stream refused one; nothing is tried after that.
func (s *Server) orderEnds(podUID string, ids []string) (sent []string, reachable bool) {
	taken := s.ends.take(podUID, ids)
	for i, id := range taken {
		if !s.opts.Servers.Send(podUID, &agentpb.OperatorToServer{
			Message: &agentpb.OperatorToServer_EndMatch{EndMatch: &agentpb.EndMatch{MatchId: id}},
		}) {
			s.ends.giveBack(podUID, taken[i:])
			return sent, false
		}
		sent = append(sent, id)
	}
	return sent, true
}
