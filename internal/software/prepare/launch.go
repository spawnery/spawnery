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
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var ErrNotBundler = errors.New("jar has no bundler manifests")

// WriteLaunch ports nix/flat-launch.nix; hack/launch-parity-test.sh keeps the two equal.
func WriteLaunch(jar, workDir, home string) error {
	zr, err := zip.OpenReader(jar)
	if err != nil {
		return fmt.Errorf("open %s: %w", jar, err)
	}
	defer func() { _ = zr.Close() }()

	var entries []string
	for _, dir := range []string{"versions", "libraries"} {
		list, err := readEntry(zr, "META-INF/"+dir+".list")
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(list), "\n") {
			if line == "" {
				continue
			}
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) < 3 || fields[2] == "" {
				return fmt.Errorf("META-INF/%s.list: line %q has no path", dir, line)
			}
			p := fields[2]
			if !fs.ValidPath(p) || p == "." {
				return fmt.Errorf("META-INF/%s.list names %q, which leaves %s", dir, p, dir)
			}
			full := filepath.Join(workDir, dir, filepath.FromSlash(p))
			if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("META-INF/%s.list names %s, which %s does not carry", dir, p, filepath.Join(workDir, dir))
			}
			entries = append(entries, home+"/"+dir+"/"+p)
		}
	}

	main, err := readEntry(zr, "META-INF/main-class")
	if err != nil {
		return err
	}
	if len(main) == 0 {
		return errors.New("META-INF/main-class is empty")
	}

	if err := os.WriteFile(filepath.Join(workDir, "launch.classpath"), []byte(strings.Join(entries, ":")+"\n"), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workDir, "launch.main"), main, 0o644)
}

func readEntry(zr *zip.ReadCloser, name string) ([]byte, error) {
	f, err := zr.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: no %s", ErrNotBundler, name)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}
