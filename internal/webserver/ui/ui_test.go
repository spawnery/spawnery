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
	"path/filepath"
	"strings"
	"testing"

	"github.com/spawnery/spawnery/internal/webserver/ui"
)

func TestEmbeddedAssetsAreSelfContained(t *testing.T) {
	fsys := ui.FS()

	required := []string{
		"index.html",
		"zen.css",
		"api.js",
		"app.js",
		"console.js",
		"favicon.svg",
		"fonts/jetbrains-mono-latin-wght-normal.woff2",
		"fonts/ibm-plex-sans-latin-400-normal.woff2",
		"fonts/ibm-plex-sans-latin-500-normal.woff2",
		"fonts/ibm-plex-sans-latin-600-normal.woff2",
	}

	for _, name := range required {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			t.Errorf("missing embedded asset %q: %v", name, err)
			continue
		}
		if len(data) == 0 {
			t.Errorf("embedded asset %q is empty", name)
		}
	}

	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".html" && ext != ".css" && ext != ".js" {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		text := string(data)
		lower := strings.ToLower(text)
		if strings.Contains(lower, "http://") || strings.Contains(lower, "https://") {
			t.Errorf("%s contains an external URL reference", path)
		}
		if ext == ".js" {
			if strings.Contains(text, ".innerHTML") || strings.Contains(text, "insertAdjacentHTML") {
				t.Errorf("%s uses innerHTML or insertAdjacentHTML", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded assets: %v", err)
	}
}
