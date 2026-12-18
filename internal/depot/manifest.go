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

// Package depot stores prepared server builds inside the cluster: a
// preparation Job uploads a build once, game pods copy it from here and
// check every file against the build's manifest.
package depot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	ManifestName = "manifest.json"

	TokenAudience          = "spawnery-depot"
	PrepareServiceAccount  = "spawnery-prepare"
	OperatorServiceAccount = "spawnery-operator"
)

var (
	ErrInvalidKey   = errors.New("invalid build key")
	ErrInvalidTree  = errors.New("invalid build tree")
	ErrExists       = errors.New("build already in the depot")
	ErrVerification = errors.New("build failed verification")
)

type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Manifest struct {
	Type           string `json:"type"`
	Version        string `json:"version"`
	Build          string `json:"build"`
	UpstreamSHA256 string `json:"upstreamSHA256"`
	Files          []File `json:"files"`
}

func (m Manifest) sorted() Manifest {
	m.Files = slices.Clone(m.Files)
	slices.SortFunc(m.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return m
}

func (m Manifest) Digest() (string, error) {
	b, err := json.Marshal(m.sorted())
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

func (m Manifest) Key() string { return m.Type + "/" + m.Version + "/" + m.Build }

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (m Manifest) validate() error {
	seen := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		if err := validPath(f.Path); err != nil {
			return err
		}
		if f.Path == ManifestName {
			return fmt.Errorf("%w: the manifest lists %s", ErrInvalidTree, ManifestName)
		}
		if seen[f.Path] {
			return fmt.Errorf("%w: %s listed twice", ErrInvalidTree, f.Path)
		}
		seen[f.Path] = true
		if !hexSHA256.MatchString(f.SHA256) {
			return fmt.Errorf("%w: %s has no hex SHA-256", ErrInvalidTree, f.Path)
		}
		if f.Size < 0 {
			return fmt.Errorf("%w: %s has a negative size", ErrInvalidTree, f.Path)
		}
	}
	return nil
}

func (m Manifest) index() map[string]File {
	idx := make(map[string]File, len(m.Files))
	for _, f := range m.Files {
		idx[f.Path] = f
	}
	return idx
}

func validPath(p string) error {
	if p == "" || p == "." || strings.HasPrefix(p, "/") || path.Clean(p) != p ||
		slices.Contains(strings.Split(p, "/"), "..") {
		return fmt.Errorf("%w: path %q leaves the build", ErrInvalidTree, p)
	}
	return nil
}

var keySegment = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*$`)

func parseKey(key string) ([]string, error) {
	segs := strings.Split(key, "/")
	if len(segs) != 3 {
		return nil, fmt.Errorf("%w %q: want <type>/<version>/<build>", ErrInvalidKey, key)
	}
	for _, s := range segs {
		if !keySegment.MatchString(s) {
			return nil, fmt.Errorf("%w %q: segment %q", ErrInvalidKey, key, s)
		}
	}
	return segs, nil
}
