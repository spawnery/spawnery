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
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/testenv"
)

// The broadcaster controller-runtime's manager builds, writing to a real API server.
func realRecorder(t *testing.T, ctx context.Context) (events.EventRecorder, *kubernetes.Clientset) {
	t.Helper()
	clientset, err := kubernetes.NewForConfig(testenv.Config(t))
	if err != nil {
		t.Fatal(err)
	}
	broadcaster := events.NewBroadcaster(&events.EventSinkImpl{Interface: clientset.EventsV1()})
	if err := broadcaster.StartRecordingToSinkWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broadcaster.Shutdown)
	return broadcaster.NewRecorder(testenv.Scheme(t), "matches"), clientset
}

// eventsOn waits until the API server holds want events about the object or
// the deadline passes, and returns what it holds then.
func eventsOn(t *testing.T, ctx context.Context, clientset *kubernetes.Clientset, ns, name string, want int,
	settled func([]eventsv1.Event) bool,
) []eventsv1.Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		list, err := clientset.EventsV1().Events(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var on []eventsv1.Event
		for _, ev := range list.Items {
			if ev.Regarding.Name == name {
				on = append(on, ev)
			}
		}
		if (len(on) == want && settled(on)) || time.Now().After(deadline) {
			return on
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// firstEventWritten fails the test when the first event of a series is not in the API server within the wait,
// so a slow create does not run into the broadcaster's retry and surface as a different failure.
func firstEventWritten(t *testing.T, ctx context.Context, clientset *kubernetes.Clientset, ns, name string) {
	t.Helper()
	got := eventsOn(t, ctx, clientset, ns, name, 1, func([]eventsv1.Event) bool { return true })
	if len(got) != 1 {
		t.Fatalf("%d events about %s after the wait, want the first one", len(got), name)
	}
}

func TestTwoEndsOnOneServerAreTwoEventsInTheAPIServer(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	recorder, clientset := realRecorder(t, ctx)
	for _, name := range []string{"duels-a", "duels-b"} {
		server := &spawneryv1alpha1.Server{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "duels"}},
		}
		if err := c.Create(ctx, server); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("without a related object the broadcaster folds them", func(t *testing.T) {
		var server spawneryv1alpha1.Server
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: "duels-b"}, &server); err != nil {
			t.Fatal(err)
		}
		end := func(name string) {
			recorder.Eventf(&server, nil, corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchServerLost",
				"match %s of skyduel ended: server lost", name)
		}
		end("skyduel-1")
		// A series that arrives before its first event is written waits for the broadcaster's ten-second retry.
		firstEventWritten(t, ctx, clientset, ns, "duels-b")
		end("skyduel-2")

		got := eventsOn(t, ctx, clientset, ns, "duels-b", 1, func(on []eventsv1.Event) bool {
			return on[0].Series != nil
		})
		if len(got) != 1 || got[0].Series == nil || got[0].Series.Count != 2 {
			t.Fatalf("events = %+v, want one with a series of 2: client-go no longer folds these, "+
				"and the case below proves nothing", got)
		}
	})

	t.Run("with the match as related object each is its own", func(t *testing.T) {
		o := Observer{Reader: c, Recorder: recorder, Log: logr.Discard()}
		first := match.Match{ID: "m1", Game: "skyduel", Number: 1, Namespace: ns, Server: "duels-a", Group: "duels"}
		second := first
		second.ID, second.Number = "m2", 2

		o.MatchEnded(first, match.EndServerLost)
		firstEventWritten(t, ctx, clientset, ns, "duels-a")
		o.MatchEnded(second, match.EndServerLost)

		got := eventsOn(t, ctx, clientset, ns, "duels-a", 2, func([]eventsv1.Event) bool { return true })
		notes := map[string]string{}
		for _, ev := range got {
			if ev.Series != nil {
				t.Errorf("event %q has a series of %d", ev.Note, ev.Series.Count)
			}
			if ev.Related == nil || ev.Related.Kind != "Match" {
				t.Errorf("event %q has related %v, want the match", ev.Note, ev.Related)
				continue
			}
			notes[string(ev.Related.UID)] = ev.Note
		}
		want := map[string]string{
			"m1": "match skyduel-1 of skyduel ended: server lost",
			"m2": "match skyduel-2 of skyduel ended: server lost",
		}
		if len(got) != 2 || len(notes) != 2 || notes["m1"] != want["m1"] || notes["m2"] != want["m2"] {
			t.Errorf("events by related match = %v (%d events), want %v", notes, len(got), want)
		}
	})
}
