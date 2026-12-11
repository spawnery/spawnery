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

package match

import (
	"maps"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

func hosting(name string, age time.Duration, games ...string) spawneryv1alpha1.ServerGroup {
	g := spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(-age)),
		},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			Type:    spawneryv1alpha1.ServerGroupEphemeral,
			Matches: &spawneryv1alpha1.MatchesSpec{PerServer: 4},
		},
	}
	for _, game := range games {
		g.Spec.Matches.Games = append(g.Spec.Matches.Games, spawneryv1alpha1.GameSpec{Name: game, MaxPlayers: 8})
	}
	return g
}

func TestTheOlderGroupOwnsAGameTwoGroupsList(t *testing.T) {
	tests := []struct {
		name   string
		groups []spawneryv1alpha1.ServerGroup
		want   map[string]string
	}{
		{
			name: "the older group wins over the lower name",
			groups: []spawneryv1alpha1.ServerGroup{
				hosting("alpha", time.Hour, "skyduel"),
				hosting("beta", 2*time.Hour, "skyduel", "tower"),
			},
			want: map[string]string{"skyduel": "beta", "tower": "beta"},
		},
		{
			name: "a tie goes to the lower name",
			groups: []spawneryv1alpha1.ServerGroup{
				hosting("beta", time.Hour, "skyduel"),
				hosting("alpha", time.Hour, "skyduel"),
			},
			want: map[string]string{"skyduel": "alpha"},
		},
		{
			name: "of two groups being deleted the older wins",
			groups: []spawneryv1alpha1.ServerGroup{
				beingDeleted(hosting("alpha", time.Hour, "skyduel")),
				beingDeleted(hosting("beta", 2*time.Hour, "skyduel")),
			},
			want: map[string]string{"skyduel": "beta"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Owners(tt.groups); !maps.Equal(got, tt.want) {
				t.Errorf("Owners() = %v, want %v", got, tt.want)
			}
			slices.Reverse(tt.groups)
			if got := Owners(tt.groups); !maps.Equal(got, tt.want) {
				t.Errorf("Owners() of the reversed list = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAGroupThatDoesNotHostMatchesOwnsNothing(t *testing.T) {
	plain := hosting("plain", 3*time.Hour)
	plain.Spec.Matches = nil
	persistent := hosting("persistent", 2*time.Hour, "skyduel")
	persistent.Spec.Type = spawneryv1alpha1.ServerGroupPersistent

	groups := []spawneryv1alpha1.ServerGroup{plain, persistent, hosting("arena", time.Hour, "skyduel")}

	if got, want := Owners(groups), map[string]string{"skyduel": "arena"}; !maps.Equal(got, want) {
		t.Errorf("Owners() = %v, want %v", got, want)
	}
	if got := Conflicts(groups, "persistent"); len(got) != 0 {
		t.Errorf("Conflicts() of a group that hosts none = %v, want nothing", got)
	}
}

func beingDeleted(g spawneryv1alpha1.ServerGroup) spawneryv1alpha1.ServerGroup {
	g.DeletionTimestamp = &metav1.Time{Time: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
	return g
}

func TestAGroupBeingDeletedKeepsAGameNobodyElseLists(t *testing.T) {
	groups := []spawneryv1alpha1.ServerGroup{
		beingDeleted(hosting("going", 2*time.Hour, "skyduel", "tower")),
		hosting("staying", time.Hour, "skyduel"),
	}

	if got, want := Owners(groups), map[string]string{"skyduel": "staying", "tower": "going"}; !maps.Equal(got, want) {
		t.Errorf("Owners() = %v, want %v", got, want)
	}
}

func TestAYoungerLiveGroupTakesAGameFromAnOlderOneBeingDeleted(t *testing.T) {
	groups := []spawneryv1alpha1.ServerGroup{
		beingDeleted(hosting("going", 2*time.Hour, "skyduel")),
		hosting("staying", time.Hour, "skyduel"),
	}

	for range 2 {
		if got, want := Owners(groups), map[string]string{"skyduel": "staying"}; !maps.Equal(got, want) {
			t.Errorf("Owners() = %v, want %v", got, want)
		}
		if got := Conflicts(groups, "staying"); len(got) != 0 {
			t.Errorf("Conflicts(staying) = %v, want nothing", got)
		}
		slices.Reverse(groups)
	}
}

func TestConflictsNameTheGamesAGroupLost(t *testing.T) {
	groups := []spawneryv1alpha1.ServerGroup{
		hosting("first", 2*time.Hour, "tower", "skyduel"),
		hosting("second", time.Hour, "tower", "maze", "skyduel"),
	}

	if got, want := Conflicts(groups, "second"), []string{"skyduel", "tower"}; !slices.Equal(got, want) {
		t.Errorf("Conflicts(second) = %v, want %v", got, want)
	}
	if got := Conflicts(groups, "first"); len(got) != 0 {
		t.Errorf("Conflicts(first) = %v, want nothing", got)
	}
}
