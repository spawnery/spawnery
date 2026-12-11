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
	"slices"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

// Owners maps each game to the name of the group that hosts its matches. Pass
// the groups of one namespace. Of two groups listing one game the older one
// owns it, and on equal age the one with the lower name. A group being deleted
// ranks below every other: a finalizer must not keep a game from a live group,
// while the matches on its draining servers stay in the picture until one takes
// the game.
func Owners(groups []spawneryv1alpha1.ServerGroup) map[string]string {
	best := make(map[string]*spawneryv1alpha1.ServerGroup)
	for i := range groups {
		g := &groups[i]
		if !g.HostsMatches() {
			continue
		}
		for _, game := range g.Spec.Matches.Games {
			if held := best[game.Name]; held == nil || outranks(g, held) {
				best[game.Name] = g
			}
		}
	}

	owners := make(map[string]string, len(best))
	for game, g := range best {
		owners[game] = g.Name
	}
	return owners
}

// Conflicts names the games the group lists and another group owns, sorted.
func Conflicts(groups []spawneryv1alpha1.ServerGroup, group string) []string {
	owners := Owners(groups)

	var lost []string
	for i := range groups {
		g := &groups[i]
		if g.Name != group || !g.HostsMatches() {
			continue
		}
		for _, game := range g.Spec.Matches.Games {
			if owners[game.Name] != group {
				lost = append(lost, game.Name)
			}
		}
	}
	slices.Sort(lost)
	return lost
}

func outranks(a, b *spawneryv1alpha1.ServerGroup) bool {
	if a.DeletionTimestamp.IsZero() != b.DeletionTimestamp.IsZero() {
		return a.DeletionTimestamp.IsZero()
	}
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}
