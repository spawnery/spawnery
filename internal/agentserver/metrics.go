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
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/spawnery/spawnery/internal/leaderonly"
)

var OpenStreams = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "spawnery_agent_open_streams",
		Help: "Open agent streams, by role.",
	},
	[]string{"role"},
)

var RejectedReports = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_agent_rejected_reports_total",
		Help: "Agent reports discarded as implausible, by role.",
	},
	[]string{"role"},
)

// No pod, namespace or player label: cardinality, and a player's name does not
// belong in the monitoring stack's retention.
var RequestsRefused = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_agent_requests_refused_total",
		Help: "Agent requests the operator declined, by reason.",
	},
	[]string{"reason"},
)

var AnswersDropped = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "spawnery_agent_answers_dropped_total",
		Help: "Answers to agent requests dropped because the pod's mailbox was full.",
	},
)

var OpenConnections = prometheus.NewGauge(
	prometheus.GaugeOpts{
		Name: "spawnery_agent_open_connections",
		Help: "Connections open on the agent endpoint.",
	},
)

// ExpectedAgents is a ceiling, not a target: Pending pods count. It is absent,
// not zero, until the first count succeeds.
var ExpectedAgents = prometheus.NewGauge(
	prometheus.GaugeOpts{
		Name: "spawnery_agents_expected",
		Help: "Managed pods that ought to hold an agent connection.",
	},
)

// No peer label: its values would be pod IPs, a cardinality the attacker
// chooses. The peer is in the log line instead.
var ConnectionsRefused = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_agent_connections_refused_total",
		Help: "Connections refused for exceeding a connection bound, by bound.",
	},
	[]string{"bound"},
)

var WorldRestores = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_world_restores_total",
		Help: "World restores plugins asked for, by result: restored, refused, unavailable or failed.",
	},
	[]string{"result"},
)

// One per refused request, not per server that refused it.
var MatchStartsRefused = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_match_starts_refused_total",
		Help: "Match starts the operator refused, by reason: unknown_game, bad_attributes, awaiting_reports, " +
			"game_full, no_server, all_refused or unavailable.",
	},
	[]string{"reason"},
)

const (
	startRefusedUnknownGame     = "unknown_game"
	startRefusedBadAttributes   = "bad_attributes"
	startRefusedAwaitingReports = "awaiting_reports"
	startRefusedGameFull        = "game_full"
	startRefusedNoServer        = "no_server"
	startRefusedAllRefused      = "all_refused"
	startRefusedUnavailable     = "unavailable"
)

var matchStartRefusals = []string{
	startRefusedUnknownGame, startRefusedBadAttributes, startRefusedAwaitingReports, startRefusedGameFull,
	startRefusedNoServer, startRefusedAllRefused, startRefusedUnavailable,
}

// One per order a server did not take, whether or not another server then took
// the match.
var MatchOrdersRefused = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_match_orders_refused_total",
		Help: "Match start orders a single server did not take, by reason: low_heap, shutting_down, no_host, " +
			"no_answer, not_sent or other.",
	},
	[]string{"reason"},
)

const (
	orderRefusedLowHeap      = "low_heap"
	orderRefusedShuttingDown = "shutting_down"
	orderRefusedNoHost       = "no_host"
	orderRefusedNoAnswer     = "no_answer"
	orderRefusedNotSent      = "not_sent"
	orderRefusedOther        = "other"
)

var matchOrderRefusals = []string{
	orderRefusedLowHeap, orderRefusedShuttingDown, orderRefusedNoHost, orderRefusedNoAnswer, orderRefusedNotSent,
	orderRefusedOther,
}

// One per round the keeper started; a startMatch of a plugin does not count.
var MatchesKeptOpen = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_matches_kept_open_total",
		Help: "Matches the operator started to keep openMatches of a game waiting, by namespace and game.",
	},
	[]string{"namespace", "game"},
)

// No pod or player label; reason is one of agent.VoiceReasons.
var VoicePackets = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "spawnery_voice_packets_total",
		Help: "Voice chat packets the proxies' relays handled, by namespace and proxy group and by what became of them.",
	},
	[]string{"namespace", "group", "reason"},
)

const (
	BoundPeer  = "peer"
	BoundFleet = "fleet"
)

func init() {
	metrics.Registry.MustRegister(leaderonly.Wrap(
		RequestsRefused,
		OpenStreams, RejectedReports, OpenConnections, ExpectedAgents, ConnectionsRefused,
		WorldRestores, VoicePackets, AnswersDropped, MatchStartsRefused, MatchOrdersRefused,
		MatchesKeptOpen,
	))
	// A labelled counter does not exist until incremented, and increase() over
	// a series born mid-window has nothing to subtract from.
	ConnectionsRefused.WithLabelValues(BoundPeer)
	ConnectionsRefused.WithLabelValues(BoundFleet)
	for _, r := range []string{"restored", "refused", "unavailable", "failed"} {
		WorldRestores.WithLabelValues(r)
	}
	for _, r := range matchStartRefusals {
		MatchStartsRefused.WithLabelValues(r)
	}
	for _, r := range matchOrderRefusals {
		MatchOrdersRefused.WithLabelValues(r)
	}
}
