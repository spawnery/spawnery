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

// Package matchevents turns the match registry's starts and ends into events
// and counts.
package matchevents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/cloudevent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/openmatches"
)

const (
	ReasonMatchStarted = "MatchStarted"
	ReasonMatchEnded   = "MatchEnded"

	actionStartMatch = "StartMatch"
	actionEndMatch   = "EndMatch"
)

var endActions = map[match.EndReason]string{
	match.EndFinished:   "EndMatchFinished",
	match.EndRequested:  "EndMatchRequested",
	match.EndServerLost: "EndMatchServerLost",
	match.EndRetired:    "EndMatchRetired",
	match.EndSurplus:    "EndMatchSurplus",
}

func endAction(reason match.EndReason) string {
	if action, ok := endActions[reason]; ok {
		return action
	}
	return actionEndMatch
}

// readTimeout bounds a read of the cached client, which waits only while its
// informer has not synced.
const readTimeout = time.Second

// Observer records each start and end on the match's Server, or on its
// ServerGroup when the Server is gone, and publishes the same event to Sink
// with the match's id and end reason. Reader should be the manager's cached
// client. A nil Sink publishes nothing.
type Observer struct {
	Reader   client.Reader
	Recorder events.EventRecorder
	Sink     cloudevent.Sink
	Log      logr.Logger
}

func (o Observer) MatchStarted(m match.Match) {
	note := "match %s of %s started"
	if m.Attributes[openmatches.Marker] == openmatches.MarkerValue {
		note += " to keep a round waiting"
	}
	o.record(m, ReasonMatchStarted, actionStartMatch, "", note, m.Name(), m.Game)
}

// Normal for server lost too: a Warning prints in chat at every level, beside the server's PodLost.
func (o Observer) MatchEnded(m match.Match, reason match.EndReason) {
	Ended.WithLabelValues(string(reason)).Inc()
	o.record(m, ReasonMatchEnded, endAction(reason), reason, "match %s of %s ended: %s", m.Name(), m.Game, reason)
}

func (o Observer) record(m match.Match, reason, action string, ended match.EndReason, note string, args ...any) {
	const eventtype = corev1.EventTypeNormal
	regarding := o.regarding(m, reason)
	if regarding == nil {
		return
	}
	// Part of the key client-go folds events on, so each match is its own series. No Match object exists.
	related := &corev1.ObjectReference{Kind: "Match", Namespace: m.Namespace, Name: m.Name(), UID: types.UID(m.ID)}
	o.Recorder.Eventf(regarding, related, eventtype, reason, action, note, args...)
	if o.Sink == nil {
		return
	}
	namespace, ev, ok := cloudevent.Derive(regarding, eventtype, reason, fmt.Sprintf(note, args...))
	if !ok {
		return
	}
	ev.Reason, ev.Match = string(ended), m.ID
	o.Sink.Publish(namespace, ev, cloudevent.Private(regarding))
}

// regarding is the match's Server, or its ServerGroup when the Server is gone,
// and nil when neither can be read.
func (o Observer) regarding(m match.Match, reason string) client.Object {
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()

	var server spawneryv1alpha1.Server
	serverErr := o.Reader.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Server}, &server)
	if serverErr == nil {
		return &server
	}
	var group spawneryv1alpha1.ServerGroup
	groupErr := o.Reader.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Group}, &group)
	if groupErr == nil {
		return &group
	}
	keys := []any{"match", m.Name(), "namespace", m.Namespace, "server", m.Server, "group", m.Group, "event", reason}
	if apierrors.IsNotFound(serverErr) && apierrors.IsNotFound(groupErr) {
		o.Log.V(1).Info("the match's server and group are gone; no event recorded", keys...)
		return nil
	}
	o.Log.Error(errors.Join(serverErr, groupErr), "could not read the match's server or group; no event recorded",
		keys...)
	return nil
}
