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

package ui_test

import (
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spawnery/spawnery/internal/webserver/ui"
)

// texts returns the embedded assets whose names end in one of exts.
func texts(t *testing.T, exts ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := fs.WalkDir(ui.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !slices.Contains(exts, path.Ext(name)) {
			return err
		}
		data, err := fs.ReadFile(ui.FS(), name)
		out[name] = string(data)
		return err
	})
	if err != nil {
		t.Fatalf("walk embedded assets: %v", err)
	}
	if len(out) == 0 {
		t.Fatalf("no embedded asset ends in %v", exts)
	}
	return out
}

// A missing file shows up only in a browser, as a blank page or a wrong font.
func TestEveryReferencedAssetIsEmbedded(t *testing.T) {
	reference := regexp.MustCompile(`["'](\./[^"'$]+\.[a-z0-9]+)["']`)
	found := 0
	for name, text := range texts(t, ".html", ".css", ".js") {
		for _, m := range reference.FindAllStringSubmatch(text, -1) {
			found++
			if info, err := fs.Stat(ui.FS(), path.Join(path.Dir(name), m[1])); err != nil || info.Size() == 0 {
				t.Errorf("%s refers to %s, which is missing or empty: %v", name, m[1], err)
			}
		}
	}
	if found < 20 {
		t.Errorf("found only %d references, so the pattern no longer matches how the assets name each other", found)
	}
	for _, name := range []string{"favicon-warn.svg", "favicon-bad.svg"} {
		if _, err := fs.Stat(ui.FS(), name); err != nil {
			t.Errorf("app.js builds the name %s: %v", name, err)
		}
	}
}

func TestAssetsKeepToTheContentSecurityPolicy(t *testing.T) {
	forbidden := map[string]*regexp.Regexp{
		"an external URL":              regexp.MustCompile(`(?i)https?://`),
		"HTML built from a string":     regexp.MustCompile(`\.(inner|outer)HTML|insertAdjacentHTML|document\.write`),
		"code built from a string":     regexp.MustCompile(`\beval\(|new Function\(`),
		"an inline style":              regexp.MustCompile(`(?i)<style|\sstyle="|setAttribute\("style"`),
		"an inline script or listener": regexp.MustCompile(`(?i)<script(?:[^>]*)>[^<]|\son[a-z]+="`),
	}
	for name, text := range texts(t, ".html", ".css", ".js") {
		for what, pattern := range forbidden {
			if m := pattern.FindString(text); m != "" {
				t.Errorf("%s contains %s: %q", name, what, m)
			}
		}
	}
}

// The interface has to know of every condition whether it reports a problem,
// and with which status.
func TestEveryConditionTypeIsClassified(t *testing.T) {
	source, err := os.ReadFile("../../../api/v1alpha1/common_types.go")
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, m := range regexp.MustCompile(`(?m)^\tCondition\w+\s+= "(\w+)"$`).FindAllStringSubmatch(string(source), -1) {
		declared = append(declared, m[1])
	}
	if len(declared) < 10 {
		t.Fatalf("read only %d condition types from the API, the pattern no longer matches", len(declared))
	}

	state := texts(t, ".js")["state.js"]
	block := func(pattern string) string {
		m := regexp.MustCompile(pattern).FindStringSubmatch(state)
		if m == nil {
			t.Fatalf("state.js has nothing that matches %s", pattern)
		}
		return m[1]
	}
	var classified []string
	for _, m := range regexp.MustCompile(`(\w+): \["(?:True|False)", "(?:bad|warn)"\]`).FindAllStringSubmatch(block(`(?s)export const PROBLEMS = \{(.*?)\};`), -1) {
		classified = append(classified, m[1])
	}
	for _, m := range regexp.MustCompile(`"(\w+)"`).FindAllStringSubmatch(block(`(?s)export const ORDINARY = \[(.*?)\];`), -1) {
		classified = append(classified, m[1])
	}

	slices.Sort(declared)
	slices.Sort(classified)
	if !slices.Equal(declared, classified) {
		t.Errorf("api/v1alpha1 declares\n%s\nstate.js classifies\n%s", strings.Join(declared, " "), strings.Join(classified, " "))
	}
}
