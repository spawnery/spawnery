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

package depot

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	buildsDir    = "builds"
	tmpDir       = ".tmp"
	treeDir      = "tree"
	retainedName = "retained"

	// A paperclip tree lists a few hundred files; these are far above any real build.
	maxManifestSize = 16 << 20
	DefaultMaxFiles = 20000
)

type Store struct {
	Root  string
	Clock func() time.Time
	// MaxFiles caps the files one upload may carry; 0 means DefaultMaxFiles.
	MaxFiles int

	// Reads take no lock: a build appears and vanishes by one rename.
	mu sync.Mutex
}

// Init must run before the store serves: no Put or collection is in flight
// then, so whatever .tmp holds was left by a depot that was killed.
func (s *Store) Init() error {
	tmp := filepath.Join(s.Root, tmpDir)
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	return os.MkdirAll(tmp, 0o755)
}

func (s *Store) maxFiles() int {
	if s.MaxFiles <= 0 {
		return DefaultMaxFiles
	}
	return s.MaxFiles
}

func (s *Store) now() time.Time {
	if s.Clock == nil {
		return time.Now()
	}
	return s.Clock()
}

func (s *Store) buildDir(segs []string) string {
	return filepath.Join(append([]string{s.Root, buildsDir}, segs...)...)
}

func (s *Store) Manifest(key string) (Manifest, bool, error) {
	segs, err := parseKey(key)
	if err != nil {
		return Manifest{}, false, err
	}
	b, err := os.ReadFile(filepath.Join(s.buildDir(segs), ManifestName))
	if errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, false, nil
	}
	if err != nil {
		return Manifest{}, false, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, false, fmt.Errorf("decode manifest of %s: %w", key, err)
	}
	return m, true, nil
}

func (s *Store) Put(key string, tarStream io.Reader) (Manifest, error) {
	segs, err := parseKey(key)
	if err != nil {
		return Manifest{}, err
	}
	tmp := filepath.Join(s.Root, tmpDir)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return Manifest{}, err
	}
	work, err := os.MkdirTemp(tmp, "put-")
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	m, err := receivePut(tarStream, filepath.Join(work, treeDir), s.maxFiles())
	if err != nil {
		return Manifest{}, err
	}
	if m.Key() != key {
		return Manifest{}, fmt.Errorf("%w: manifest names %s, uploaded as %s", ErrInvalidTree, m.Key(), key)
	}
	m = m.sorted()
	b, err := json.Marshal(m)
	if err != nil {
		return Manifest{}, err
	}
	if err := os.WriteFile(filepath.Join(work, ManifestName), b, 0o644); err != nil {
		return Manifest{}, err
	}
	if err := touch(filepath.Join(work, retainedName), s.now()); err != nil {
		return Manifest{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	final := s.buildDir(segs)
	if _, err := os.Lstat(final); err == nil {
		return Manifest{}, fmt.Errorf("%w: %s", ErrExists, key)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, err
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return Manifest{}, err
	}
	if err := os.Rename(work, final); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func receivePut(r io.Reader, tree string, maxFiles int) (Manifest, error) {
	if err := os.Mkdir(tree, 0o755); err != nil {
		return Manifest{}, err
	}
	tr := tar.NewReader(r)
	got := map[string]File{}
	var raw []byte
	for {
		h, name, err := nextEntry(tr)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Manifest{}, err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if name == ManifestName {
			if raw != nil {
				return Manifest{}, fmt.Errorf("%w: %s twice", ErrInvalidTree, ManifestName)
			}
			if h.Size > maxManifestSize {
				return Manifest{}, fmt.Errorf("%w: %s is %d bytes", ErrInvalidTree, ManifestName, h.Size)
			}
			if raw, err = io.ReadAll(tr); err != nil {
				return Manifest{}, fmt.Errorf("%w: %w", ErrInvalidTree, err)
			}
			continue
		}
		if len(got) >= maxFiles {
			return Manifest{}, fmt.Errorf("%w: more than %d files", ErrInvalidTree, maxFiles)
		}
		if _, dup := got[name]; dup {
			return Manifest{}, fmt.Errorf("%w: %s twice", ErrInvalidTree, name)
		}
		sum, size, err := writeFile(filepath.Join(tree, filepath.FromSlash(name)), tr)
		if err != nil {
			return Manifest{}, err
		}
		got[name] = File{Path: name, SHA256: sum, Size: size}
	}
	if raw == nil {
		return Manifest{}, fmt.Errorf("%w: no %s", ErrInvalidTree, ManifestName)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s: %v", ErrInvalidTree, ManifestName, err)
	}
	if err := m.validate(); err != nil {
		return Manifest{}, err
	}
	for _, want := range m.Files {
		f, ok := got[want.Path]
		if !ok {
			return Manifest{}, fmt.Errorf("%w: %s is in the manifest but not in the upload", ErrInvalidTree, want.Path)
		}
		if f != want {
			return Manifest{}, fmt.Errorf("%w: %s is %d bytes with SHA-256 %s, the manifest says %d bytes with %s",
				ErrInvalidTree, want.Path, f.Size, f.SHA256, want.Size, want.SHA256)
		}
	}
	if len(got) != len(m.Files) {
		return Manifest{}, fmt.Errorf("%w: the upload holds %d files the manifest does not list",
			ErrInvalidTree, len(got)-len(m.Files))
	}
	return m, nil
}

func nextEntry(tr *tar.Reader) (*tar.Header, string, error) {
	h, err := tr.Next()
	if errors.Is(err, io.EOF) {
		return nil, "", io.EOF
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalidTree, err)
	}
	name := h.Name
	switch h.Typeflag {
	case tar.TypeReg:
	case tar.TypeDir:
		name = strings.TrimSuffix(name, "/")
	default:
		return nil, "", fmt.Errorf("%w: %s is neither a regular file nor a directory", ErrInvalidTree, h.Name)
	}
	if err := validPath(name); err != nil {
		return nil, "", err
	}
	return h, name, nil
}

func writeFile(dst string, r io.Reader) (string, int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", 0, err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		_ = f.Close()
		return "", 0, err
	}
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (s *Store) WriteTree(key string, w io.Writer) error {
	segs, err := parseKey(key)
	if err != nil {
		return err
	}
	m, ok, err := s.Manifest(key)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s: %w", key, fs.ErrNotExist)
	}
	tree := filepath.Join(s.buildDir(segs), treeDir)
	tw := tar.NewWriter(w)
	for _, f := range m.sorted().Files {
		if err := copyInto(tw, filepath.Join(tree, filepath.FromSlash(f.Path)), f); err != nil {
			return err
		}
	}
	return tw.Close()
}

func copyInto(tw *tar.Writer, src string, f File) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := tw.WriteHeader(&tar.Header{
		Name: f.Path, Typeflag: tar.TypeReg, Mode: 0o644, Size: f.Size, ModTime: time.Unix(0, 0),
	}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, in, f.Size)
	return err
}

func (s *Store) Retain(keys []string) error {
	parsed := make([][]string, 0, len(keys))
	for _, k := range keys {
		segs, err := parseKey(k)
		if err != nil {
			return err
		}
		parsed = append(parsed, segs)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, segs := range parsed {
		dir := s.buildDir(segs)
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := touch(filepath.Join(dir, retainedName), now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CollectGarbage(grace time.Duration) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cutoff := now.Add(-grace)
	keys, err := s.keys()
	if err != nil {
		return nil, err
	}
	var removed []string
	var errs []error
	for _, segs := range keys {
		dir := s.buildDir(segs)
		marker := filepath.Join(dir, retainedName)
		info, err := os.Stat(marker)
		if errors.Is(err, fs.ErrNotExist) {
			// No marker is not proof of age: start the grace now.
			errs = append(errs, touch(marker, now))
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		if err := s.discard(dir); err != nil {
			errs = append(errs, err)
			continue
		}
		_ = os.Remove(filepath.Dir(dir))
		_ = os.Remove(filepath.Dir(filepath.Dir(dir)))
		removed = append(removed, strings.Join(segs, "/"))
	}
	errs = append(errs, s.sweepTmp(cutoff))
	return removed, errors.Join(errs...)
}

// discard renames dir out of builds/ first, so the build vanishes at once
// rather than file by file under a reader.
func (s *Store) discard(dir string) error {
	tmp := filepath.Join(s.Root, tmpDir)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	trash, err := os.MkdirTemp(tmp, "gc-")
	if err != nil {
		return err
	}
	if err := os.Rename(dir, filepath.Join(trash, "build")); err != nil {
		_ = os.Remove(trash)
		return err
	}
	return os.RemoveAll(trash)
}

func (s *Store) sweepTmp(cutoff time.Time) error {
	tmp := filepath.Join(s.Root, tmpDir)
	des, err := os.ReadDir(tmp)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			errs = append(errs, os.RemoveAll(filepath.Join(tmp, de.Name())))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) keys() ([][]string, error) {
	var keys [][]string
	var walk func(prefix []string) error
	walk = func(prefix []string) error {
		des, err := os.ReadDir(s.buildDir(prefix))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, de := range des {
			if !de.IsDir() {
				continue
			}
			segs := append(slices.Clone(prefix), de.Name())
			if len(segs) == 3 {
				keys = append(keys, segs)
				continue
			}
			if err := walk(segs); err != nil {
				return err
			}
		}
		return nil
	}
	return keys, walk(nil)
}

func touch(path string, t time.Time) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, t, t)
}
