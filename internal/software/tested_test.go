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
package software

import (
	"regexp"
	"testing"
)

func TestThePinsAreTheTestedList(t *testing.T) {
	want := []Pin{
		{Type: Paper, Version: "26.3", Build: "271"},
		{Type: Purpur, Version: "26.3", Build: "2661"},
		{Type: Paper, Version: "1.21.11", Build: "132"},
		{Type: Purpur, Version: "1.21.11", Build: "2568"},
		{Type: Canvas, Version: "26.3", Build: "991"},
		{Type: Velocity, Version: "4.3.2-SNAPSHOT", Build: "59"},
	}
	got := Pins()
	if len(got) != len(want) {
		t.Fatalf("Pins() holds %d entries, want %d: %v", len(got), len(want), got)
	}
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, w := range want {
		found := false
		for _, g := range got {
			if g.Type == w.Type && g.Version == w.Version && g.Build == w.Build {
				found = true
				if !sha.MatchString(g.SHA256) {
					t.Errorf("%v: sha256 %q is not 64 lowercase hex chars", w, g.SHA256)
				}
			}
		}
		if !found {
			t.Errorf("Pins() lacks %v", w)
		}
	}

	if !Tested(Paper, "1.21.11") || Tested(Paper, "1.21.10") || Tested(Folia, "26.3") {
		t.Error("Tested() does not follow the list")
	}
	if got := TestedSummary(Paper); got != "26.3, 1.21.11" {
		t.Errorf("TestedSummary(Paper) = %q", got)
	}
}
