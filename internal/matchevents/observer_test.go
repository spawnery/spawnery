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
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/cloudevent"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/testenv"
)

var _ match.Observer = Observer{}

type recorded struct {
	kind, name                      string
	eventtype, reason, action, note string
}

type fakeRecorder struct {
	events  []recorded
	related []runtime.Object
}

func (f *fakeRecorder) Eventf(
	regarding runtime.Object, related runtime.Object,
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
	f.related = append(f.related, related)
}

type published struct {
	namespace string
	event     *agentpb.CloudEvent
	private   bool
}

type sink struct{ published []published }

func (s *sink) Publish(namespace string, ev *agentpb.CloudEvent, private bool) {
	s.published = append(s.published, published{namespace, ev, private})
}

func fixture(t *testing.T, objects ...client.Object) (Observer, *fakeRecorder, *sink) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	rec, out := &fakeRecorder{}, &sink{}
	return Observer{
		Reader:   fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
		Recorder: rec,
		Sink:     out,
		Log:      logr.Discard(),
	}, rec, out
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

func expectPublished(t *testing.T, out *sink, want ...published) {
	t.Helper()
	if len(out.published) != len(want) {
		t.Fatalf("published %d cloud events %v, want %d", len(out.published), out.published, len(want))
	}
	for i, w := range want {
		got := out.published[i]
		if got.namespace != w.namespace || got.private != w.private || !proto.Equal(got.event, w.event) {
			t.Errorf("cloud event %d = %s %v %v, want %s %v %v", i,
				got.namespace, got.private, got.event, w.namespace, w.private, w.event)
		}
	}
}

// Before m.Run, since the tests create the series themselves.
func TestMain(m *testing.M) {
	if n := testutil.CollectAndCount(Ended); n != 5 {
		fmt.Fprintf(os.Stderr, "%d end reason series at init, want the five end reasons\n", n)
		os.Exit(1)
	}
	code := m.Run()
	_ = testenv.Stop()
	os.Exit(code)
}

func TestAStartIsRecordedOnTheServer(t *testing.T) {
	o, rec, _ := fixture(t, duelsGroup(), duelsServer())

	o.MatchStarted(skyduel())

	expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchStarted, "StartMatch",
		"match skyduel-1 of skyduel started"})
}

func TestAnEndIsRecordedOnTheServerWithItsReason(t *testing.T) {
	o, rec, _ := fixture(t, duelsGroup(), duelsServer())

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
		match.EndSurplus:     "EndMatchSurplus",
		match.EndReason("x"): "EndMatch",
	} {
		t.Run(string(reason), func(t *testing.T) {
			o, rec, _ := fixture(t, duelsGroup(), duelsServer())

			o.MatchEnded(skyduel(), reason)

			expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchEnded, action,
				"match skyduel-1 of skyduel ended: " + string(reason)})
		})
	}
}

func TestTwoEndsOnOneServerAreTwoEvents(t *testing.T) {
	o, rec, _ := fixture(t, duelsGroup(), duelsServer())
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

// client-go folds events on one key, and the related object is part of it.
func TestTwoEndsOnOneServerNameTwoRelatedMatches(t *testing.T) {
	o, rec, _ := fixture(t, duelsGroup(), duelsServer())
	second := skyduel()
	second.ID, second.Number = "m2", 2

	o.MatchStarted(skyduel())
	o.MatchEnded(skyduel(), match.EndServerLost)
	o.MatchEnded(second, match.EndServerLost)

	first := &corev1.ObjectReference{Kind: "Match", Namespace: "games", Name: "skyduel-1", UID: "m1"}
	want := []runtime.Object{
		first,
		first,
		&corev1.ObjectReference{Kind: "Match", Namespace: "games", Name: "skyduel-2", UID: "m2"},
	}
	if len(rec.related) != len(want) {
		t.Fatalf("related = %v, want %v", rec.related, want)
	}
	for i := range want {
		got, ok := rec.related[i].(*corev1.ObjectReference)
		if !ok || *got != *want[i].(*corev1.ObjectReference) {
			t.Errorf("related %d = %#v, want %#v", i, rec.related[i], want[i])
		}
	}
}

func TestWithTheServerGoneTheEventIsOnTheGroup(t *testing.T) {
	o, rec, _ := fixture(t, duelsGroup())

	o.MatchEnded(skyduel(), match.EndServerLost)

	expectOne(t, rec, recorded{"ServerGroup", "duels", corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchServerLost",
		"match skyduel-1 of skyduel ended: server lost"})
	if ref, ok := rec.related[0].(*corev1.ObjectReference); !ok || ref.Name != "skyduel-1" || ref.UID != "m1" {
		t.Errorf("related = %#v, want the match", rec.related[0])
	}
}

func TestWithServerAndGroupGoneNothingIsRecordedButTheEndCounts(t *testing.T) {
	o, rec, out := fixture(t)
	before := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndServerLost)))

	o.MatchStarted(skyduel())
	o.MatchEnded(skyduel(), match.EndServerLost)

	if len(rec.events) != 0 {
		t.Errorf("events = %+v, want none", rec.events)
	}
	expectPublished(t, out)
	if got := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndServerLost))); got != before+1 {
		t.Errorf("ended (server lost) = %v, want %v", got, before+1)
	}
}

func TestEndsAreCountedByReason(t *testing.T) {
	o, _, _ := fixture(t, duelsGroup(), duelsServer())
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

func TestTheCloudEventOfAStartNamesItsMatch(t *testing.T) {
	o, _, out := fixture(t, duelsGroup(), duelsServer())

	o.MatchStarted(skyduel())

	expectPublished(t, out, published{"games", &agentpb.CloudEvent{
		Kind: "MatchStarted", Subject: "duels-a", Group: "duels", Message: "match skyduel-1 of skyduel started",
		Match: "m1",
	}, false})
}

func TestTheCloudEventOfAnEndCarriesItsReasonAndItsMatch(t *testing.T) {
	for _, reason := range []match.EndReason{
		match.EndFinished, match.EndRequested, match.EndServerLost, match.EndRetired, match.EndSurplus,
	} {
		t.Run(string(reason), func(t *testing.T) {
			o, _, out := fixture(t, duelsGroup(), duelsServer())

			o.MatchEnded(skyduel(), reason)

			expectPublished(t, out, published{"games", &agentpb.CloudEvent{
				Kind: "MatchEnded", Subject: "duels-a", Group: "duels",
				Message: "match skyduel-1 of skyduel ended: " + string(reason),
				Reason:  string(reason), Match: "m1",
			}, false})
		})
	}
}

func TestWithTheServerGoneTheCloudEventNamesTheGroup(t *testing.T) {
	o, _, out := fixture(t, duelsGroup(), duelsServer())

	o.MatchStarted(skyduel())
	if err := o.Reader.(client.Client).Delete(context.Background(), duelsServer()); err != nil {
		t.Fatal(err)
	}
	o.MatchEnded(skyduel(), match.EndServerLost)

	expectPublished(t, out,
		published{"games", &agentpb.CloudEvent{
			Kind: "MatchStarted", Subject: "duels-a", Group: "duels", Message: "match skyduel-1 of skyduel started",
			Match: "m1",
		}, false},
		published{"games", &agentpb.CloudEvent{
			Kind: "MatchEnded", Subject: "duels", Group: "duels", Message: "match skyduel-1 of skyduel ended: server lost",
			Reason: "server lost", Match: "m1",
		}, false},
	)
}

func TestTheCloudEventIsWhatDeriveGivesWithTheTwoFields(t *testing.T) {
	for name, regarding := range map[string]client.Object{"server": duelsServer(), "group": duelsGroup()} {
		t.Run(name, func(t *testing.T) {
			objects := []client.Object{duelsGroup()}
			if name == "server" {
				objects = append(objects, duelsServer())
			}
			o, _, out := fixture(t, objects...)

			o.MatchEnded(skyduel(), match.EndRetired)

			note := "match skyduel-1 of skyduel ended: retired"
			namespace, want, ok := cloudevent.Derive(regarding, corev1.EventTypeNormal, ReasonMatchEnded, note)
			if !ok {
				t.Fatal("Derive refused the object")
			}
			want.Reason, want.Match = "retired", "m1"
			expectPublished(t, out, published{namespace, want, false})
		})
	}
}

func TestAnOnDemandMembersEventsArePrivate(t *testing.T) {
	group := duelsGroup()
	group.Spec.Type = spawneryv1alpha1.ServerGroupOnDemand
	server := duelsServer()
	server.Spec.Key = "c0ffee"
	o, _, out := fixture(t, group, server)

	o.MatchStarted(skyduel())
	if err := o.Reader.(client.Client).Delete(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	o.MatchEnded(skyduel(), match.EndServerLost)

	if len(out.published) != 2 {
		t.Fatalf("published %v, want a start and an end", out.published)
	}
	for i, p := range out.published {
		if !p.private {
			t.Errorf("cloud event %d (%v) is public, want private", i, p.event)
		}
	}
}

func TestWithoutASinkKubernetesStillHearsOfIt(t *testing.T) {
	o, rec, _ := fixture(t, duelsGroup(), duelsServer())
	o.Sink = nil

	o.MatchEnded(skyduel(), match.EndFinished)

	expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchEnded, "EndMatchFinished",
		"match skyduel-1 of skyduel ended: finished"})
}

type failingReader struct{ client.Reader }

func (failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return fmt.Errorf("the cache is not synced")
}

func TestAFailedReadRecordsNothingButTheEndCounts(t *testing.T) {
	rec, out := &fakeRecorder{}, &sink{}
	o := Observer{Reader: failingReader{}, Recorder: rec, Sink: out, Log: logr.Discard()}
	before := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndFinished)))

	o.MatchEnded(skyduel(), match.EndFinished)

	if len(rec.events) != 0 {
		t.Errorf("events = %+v, want none", rec.events)
	}
	expectPublished(t, out)
	if got := testutil.ToFloat64(Ended.WithLabelValues(string(match.EndFinished))); got != before+1 {
		t.Errorf("ended (finished) = %v, want %v", got, before+1)
	}
}

func TestAKeptRoundsStartSaysSo(t *testing.T) {
	o, rec, out := fixture(t, duelsGroup(), duelsServer())
	kept := skyduel()
	kept.Number = 2
	kept.Attributes = map[string]string{"spawnery.cloud/kept-open": "true"}

	o.MatchStarted(kept)

	const note = "match skyduel-2 of skyduel started to keep a round waiting"
	expectOne(t, rec, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchStarted, "StartMatch", note})
	if len(out.published) != 1 || out.published[0].event.GetMessage() != note {
		t.Errorf("published = %v, want one event with the note %q", out.published, note)
	}

	o2, rec2, _ := fixture(t, duelsGroup(), duelsServer())
	plain := skyduel()
	plain.Number = 2
	plain.Attributes = map[string]string{"map": "islands"}
	o2.MatchStarted(plain)
	expectOne(t, rec2, recorded{"Server", "duels-a", corev1.EventTypeNormal, ReasonMatchStarted, "StartMatch",
		"match skyduel-2 of skyduel started"})
}
