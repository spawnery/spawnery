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
package prepare

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "server.jar")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func touch(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
		t.Fatal(err)
	}
}

func bundler() map[string]string {
	return map[string]string{
		"META-INF/versions.list":  "aaaa\tio.papermc.paper:paper:26.3\tpaper-26.3.jar\n",
		"META-INF/libraries.list": "bbbb\tcom.example:a:1\ta.jar\ncccc\tcom.example:b:1\tb.jar\n",
		"META-INF/main-class":     "io.papermc.paper.PaperBootstrap",
	}
}

func TestWriteLaunchMatchesTheNixDerivation(t *testing.T) {
	jar := writeZip(t, bundler())
	work := t.TempDir()
	touch(t, work, "versions/paper-26.3.jar")
	touch(t, work, "libraries/a.jar")
	touch(t, work, "libraries/b.jar")

	if err := WriteLaunch(jar, work, "/opt/server"); err != nil {
		t.Fatal(err)
	}

	cp, err := os.ReadFile(filepath.Join(work, "launch.classpath"))
	if err != nil {
		t.Fatal(err)
	}
	want := "/opt/server/versions/paper-26.3.jar:/opt/server/libraries/a.jar:/opt/server/libraries/b.jar\n"
	if string(cp) != want {
		t.Errorf("launch.classpath = %q, want %q", cp, want)
	}
	main, err := os.ReadFile(filepath.Join(work, "launch.main"))
	if err != nil {
		t.Fatal(err)
	}
	if string(main) != "io.papermc.paper.PaperBootstrap" {
		t.Errorf("launch.main = %q", main)
	}
}

func TestWriteLaunchRefusesAMissingLibrary(t *testing.T) {
	jar := writeZip(t, bundler())
	work := t.TempDir()
	touch(t, work, "versions/paper-26.3.jar")
	touch(t, work, "libraries/a.jar")

	err := WriteLaunch(jar, work, "/opt/server")
	if err == nil || !strings.Contains(err.Error(), "b.jar") || !strings.Contains(err.Error(), "libraries") {
		t.Fatalf("err = %v, want one naming libraries/b.jar", err)
	}
	for _, f := range []string{"launch.classpath", "launch.main"} {
		if _, statErr := os.Stat(filepath.Join(work, f)); statErr == nil {
			t.Errorf("%s was written although the build is incomplete", f)
		}
	}
}

func TestWriteLaunchRefusesAListedPathThatLeavesTheRepo(t *testing.T) {
	m := bundler()
	m["META-INF/libraries.list"] = "bbbb\tcom.example:a:1\t../versions/paper-26.3.jar\n"
	jar := writeZip(t, m)
	work := t.TempDir()
	touch(t, work, "versions/paper-26.3.jar")

	if err := WriteLaunch(jar, work, "/opt/server"); err == nil {
		t.Fatal("a path with .. was accepted")
	}
}

func TestAJarWithoutBundlerManifestsIsNotBundler(t *testing.T) {
	jar := writeZip(t, map[string]string{"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\n"})
	err := WriteLaunch(jar, t.TempDir(), "/opt/server")
	if !errors.Is(err, ErrNotBundler) {
		t.Fatalf("err = %v, want ErrNotBundler", err)
	}
}

func TestWriteLaunchRefusesAnEmptyMainClass(t *testing.T) {
	m := bundler()
	m["META-INF/main-class"] = ""
	jar := writeZip(t, m)
	work := t.TempDir()
	touch(t, work, "versions/paper-26.3.jar")
	touch(t, work, "libraries/a.jar")
	touch(t, work, "libraries/b.jar")

	if err := WriteLaunch(jar, work, "/opt/server"); err == nil {
		t.Fatal("an empty main class was accepted")
	}
}
