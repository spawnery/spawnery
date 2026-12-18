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
	"context"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/match"
)

// A deleted server stays Ready and registered in the network picture until its
// own controller has drained it.
func (s *Server) leavingServers(ctx context.Context, namespace string) (map[string]bool, error) {
	var servers spawneryv1alpha1.ServerList
	if err := s.opts.State.Reader.List(ctx, &servers, client.InNamespace(namespace)); err != nil {
		return nil, err
	}
	leaving := make(map[string]bool)
	for i := range servers.Items {
		if srv := &servers.Items[i]; srv.Spec.Retire || !srv.DeletionTimestamp.IsZero() {
			leaving[srv.Name] = true
		}
	}
	return leaving, nil
}

// EndMatchesOn marks every match the registry holds on the pod as retired,
// ordered ones included, orders the end of as many as maxEndsInFlight lets
// through, and returns how many orders went out. The pod's reports bring the
// orders for the rest. It waits for no answer and releases nothing: the pod's
// reports drop what it ended.
func (s *Server) EndMatchesOn(namespace, podUID string) int {
	if s.opts.Matches == nil {
		return 0
	}
	logger := log.Log.WithName("agentserver").WithValues("namespace", namespace)
	var held []match.Match
	for _, m := range s.opts.Matches.Matches(namespace) {
		if m.PodUID == podUID {
			s.opts.Matches.Ending(m.ID, match.EndRetired)
			held = append(held, m)
		}
	}
	ids := make([]string, len(held))
	for i, m := range held {
		ids[i] = m.ID
	}
	sent, reachable := s.orderEnds(podUID, ids)
	for _, m := range held {
		switch {
		case slices.Contains(sent, m.ID):
			logger.Info("ended a match", "server", m.Server, "match", m.Name(), "reason", "retired")
		case !reachable:
			s.opts.Matches.Unmark(m.ID, match.EndRetired)
			logger.Info("could not reach a server to end its match", "server", m.Server, "match", m.Name(),
				"reason", "retired")
		}
	}
	return len(sent)
}
