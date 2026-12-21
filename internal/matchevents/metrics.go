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

package matchevents

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/spawnery/spawnery/internal/leaderonly"
	"github.com/spawnery/spawnery/internal/match"
)

var Ended = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_matches_ended_total",
		Help: "Matches that ended, by reason: finished, ended by request, server lost, retired or surplus.",
	},
	[]string{"reason"},
)

func init() {
	metrics.Registry.MustRegister(leaderonly.Wrap(Ended))
	for _, r := range []match.EndReason{
		match.EndFinished, match.EndRequested, match.EndServerLost, match.EndRetired, match.EndSurplus,
	} {
		Ended.WithLabelValues(string(r))
	}
}
