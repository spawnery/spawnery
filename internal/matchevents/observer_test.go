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
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/cloudevent"
	"github.com/spawnery/spawnery/internal/match"
)

var _ match.Observer = Observer{}

type recorded struct {
	kind, name                      string
	eventtype, reason, action, note string
}

type fakeRecorder struct{ events []recorded }

func (f *fakeRecorder) Eventf(
	regarding runtime.Object, _ runtime.Object,
	eventtype, reason, action, note string, args ...interface{},
) {
	var kind, name string
	switch o := regarding.(type) {
	case *spawneryv1alpha1.Server:
		kind, name = "Server", o.Name
	case *spawneryv1alpha1.ServerGroup:
		kind, name = "ServerGroup", o.Name
	default:
		kind = fmt.Sprintf("%T", regarding)
	}
	f.events = append(f.events, recorded{kind, name, eventtype, reason, action, fmt.Sprintf(note, args...)})
}

func fixture(t *testing.T, objects ...client.Object) (Observer, *fakeRecorder) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	rec := &fakeRecorder{}
	return Observer{
		Reader:   fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
		Recorder: rec,
		Log:      logr.Discard(),
	}, rec
}

func duelsGroup() *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{ObjectMeta: metav1.ObjectMeta{Name: "duels", Namespace: "games"}}
}

func duelsServer() *spawneryv1alpha1.Server {
	return &spawneryv1alpha1.Server{
		ObjectMeta: metav1.ObjectMeta{Name: "duels-a", Namespace: "games"},
		Spec:       spawneryv1alpha1.ServerSpec{GroupRef: spawneryv1alpha1.ObjectRef{Name: "duels"}},
	}
}

func skyduel() match.Match {
	return match.Match{
		ID: "m1", Game: "skyduel", Number: 1, Namespace: "games", Server: "duels-a", PodUID: "pod-a", Group: "duels",
	}
}

func expectOne(t *testing.T, rec *fakeRecorder, want recorded) {
	t.Helper()
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Errorf("events = %+v, want exactly %+v", rec.events, want)
	}
}

// Before m.Run, since the tests create the series themselves.
func TestMain(m *testing.M) {
	if n := testutil.CollectAndCount(Ended); n != 4 {
		fmt.Fprintf(os.Stderr, "%d end reason series at init, want the four end reasons\n", n)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestAStartIsRecordedOnTheServer(t *testing.T) {
	o, rec := fixture(t, duelsGroup(), duelsServer())

	o.MatchStarted(skyduel())

	expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchStarted, "StartMatch",
		"match skyduel-1 of skyduel started"})
}

func TestAnEndIsRecordedOnTheServerWithItsReason(t *testing.T) {
	o, rec := fixture(t, duelsGroup(), duelsServer())

	o.MatchEnded(skyduel(), match.EndFinished)

	expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchFinished",
		"match skyduel-1 of skyduel ended: finished"})
}

func TestEveryEndIsNormalWithAnActionForItsReason(t *testing.T) {
	for reason, action := range map[match.EndReason]string{
		match.EndFinished:    "EndMatchFinished",
		match.EndRequested:   "EndMatchRequested",
		match.EndServerLost:  "EndMatchServerLost",
		match.EndRetired:     "EndMatchRetired",
		match.EndReason("x"): "EndMatch",
	} {
		t.Run(string(reason), func(t *testing.T) {
			o, rec := fixture(t, duelsGroup(), duelsServer())

			o.MatchEnded(skyduel(), reason)

			expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchEnded, action,
				"match skyduel-1 of skyduel ended: " + string(reason)})
		})
	}
}

// client-go's broadcaster folds these into one series; the observer records each.
func TestTwoEndsOnOneServerAreTwoEvents(t *testing.T) {
	o, rec := fixture(t, duelsGroup(), duelsServer())
	second := skyduel()
	second.ID, second.Number = "m2", 2

	o.MatchEnded(skyduel(), match.EndServerLost)
	o.MatchEnded(second, match.EndServerLost)

	want := []recorded{
		{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchServerLost",
			"match skyduel-1 of skyduel ended: server lost"},
		{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchServerLost",
			"match skyduel-2 of skyduel ended: server lost"},
	}
	if !slices.Equal(rec.events, want) {
		t.Errorf("events = %+v, want %+v", rec.events, want)
	}
}

func TestWithTheServerGoneTheEventIsOnTheGroup(t *testing.T) {
	o, rec := fixture(t, duelsGroup())

	o.MatchEnded(skyduel(), match.EndServerLost)

	expectOne(t, rec, recorded{"ServerGroup", "duels", corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchServerLost",
		"match skyduel-1 of skyduel ended: server lost"})
}

func TestWithServerAndGroupGoneNothingIsRecordedButTheEndCounts(t *testing.T) {
	o, rec := fixture(t)
	before := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndServerLost)))

	o.MatchStarted(skyduel())
	o.MatchEnded(skyduel(), match.EndServerLost)

	if len(rec.events) != 0 {
		t.Errorf("events = %+v, want none", rec.events)
	}
	if got := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndServerLost))); got != before+1 {
		t.Errorf("ended (server lost) = %v, want %v", got, before+1)
	}
}

func TestEndsAreCountedByReason(t *testing.T) {
	o, _ := fixture(t, duelsGroup(), duelsServer())
	reasons := []match.EndReason{match.EndFinished, match.EndRequested, match.EndServerLost, match.EndRetired}
	before := map[match.EndReason]float64{}
	for _, r := range reasons {
		before[r] = testutil.ToFloat64(Ended.WithLabelValues(string(r)))
	}

	o.MatchStarted(skyduel())
	o.MatchEnded(skyduel(), match.EndRetired)
	o.MatchEnded(skyduel(), match.EndRetired)
	o.MatchEnded(skyduel(), match.EndRequested)

	want := map[match.EndReason]float64{match.EndRetired: 2, match.EndRequested: 1}
	for _, r := range reasons {
		if got := testutil.ToFloat64(Ended.WithLabelValues(string(r))) - before[r]; got != want[r] {
			t.Errorf("ended (%s) moved by %v, want %v", r, got, want[r])
		}
	}
}

type sink struct{ events []*agentpb.CloudEvent }

func (s *sink) Publish(_ string, ev *agentpb.CloudEvent, _ bool) { s.events = append(s.events, ev) }

func TestTheCloudEventNamesTheServerOrTheGroup(t *testing.T) {
	o, rec := fixture(t, duelsGroup(), duelsServer())
	published := &sink{}
	o.Recorder = cloudevent.Recorder{Inner: rec, Sink: published}

	o.MatchStarted(skyduel())
	if err := o.Reader.(client.Client).Delete(context.Background(), duelsServer()); err != nil {
		t.Fatal(err)
	}
	o.MatchEnded(skyduel(), match.EndServerLost)

	want := []string{
		"MatchStarted duels-a/duels false: match skyduel-1 of skyduel started",
		"MatchEnded duels/duels false: match skyduel-1 of skyduel ended: server lost",
	}
	var got []string
	for _, ev := range published.events {
		got = append(got, fmt.Sprintf("%s %s/%s %v: %s", ev.GetKind(), ev.GetSubject(), ev.GetGroup(), ev.GetWarning(),
			ev.GetMessage()))
	}
	if !slices.Equal(got, want) {
		t.Errorf("cloud events = %q, want %q", got, want)
	}
}

type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return fmt.Errorf("the cache is not synced")
}

func TestAFailedReadRecordsNothingButTheEndCounts(t *testing.T) {
	rec := &fakeRecorder{}
	o := Observer{Reader: failingReader{}, Recorder: rec, Log: logr.Discard()}
	before := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndFinished)))

	o.MatchEnded(skyduel(), match.EndFinished)

	if len(rec.events) != 0 {
		t.Errorf("events = %+v, want none", rec.events)
	}
	if got := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndFinished))); got != before+1 {
		t.Errorf("ended (finished) = %v, want %v", got, before+1)
	}
}
