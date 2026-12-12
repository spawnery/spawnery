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

package controller

import (
	"time"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/phase"
)

type matchFacts struct {
	Live          int32
	Unknown       bool
	IdleFor       time.Duration
	HeapExhausted bool
}

func (f matchFacts) holds() bool {
	return f.Live > 0 || f.Unknown
}

func readMatches(
	matches *match.Registry,
	agents *agent.Registry,
	group *spawneryv1alpha1.ServerGroup,
	podUID string,
	wasRegistered, gone bool,
) matchFacts {
	if !group.HostsMatches() || matches == nil || podUID == "" || gone {
		return matchFacts{}
	}
	var serving time.Duration
	inGrace := false
	if agents != nil {
		serving = agents.ServingFor()
		inGrace = serving < phase.ReconnectGrace
	}
	f := matchFacts{
		Live: int32(matches.OnPod(podUID)),
		// The restart gate of agentserver's awaitingReports; the two must agree.
		Unknown:       wasRegistered && !matches.Reported(podUID) && inGrace,
		HeapExhausted: matches.HeapExhausted(podUID),
	}
	if f.holds() {
		return f
	}
	if idle, ok := matches.IdleFor(podUID); ok {
		f.IdleFor = idle
	} else if wasRegistered && agents != nil && !inGrace {
		// Never reported: known matchless only since the grace ended.
		f.IdleFor = serving - phase.ReconnectGrace
	}
	return f
}
