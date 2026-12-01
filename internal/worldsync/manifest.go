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

package worldsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
	MTime  int64  `json:"mtime"`
	Object string `json:"object"`
}

type Manifest struct {
	WorldID    string `json:"worldId"`
	Generation int64  `json:"generation"`
	// Taken is the node's clock in unix milliseconds when it took the
	// snapshot; manifests written before it existed have none.
	Taken        int64 `json:"taken,omitempty"`
	RestoredFrom int64 `json:"restoredFrom,omitempty"`
	// RestoredTaken is the Taken of RestoredFrom; restores before it existed
	// wrote none.
	RestoredTaken int64       `json:"restoredTaken,omitempty"`
	Files         []FileEntry `json:"files"`
}

func (m Manifest) TakenAt(lastModified time.Time) time.Time {
	if m.Taken > 0 {
		return time.UnixMilli(m.Taken).UTC()
	}
	return lastModified.UTC()
}

// readCurrent returns the manifest's bytes too, for a copy into history/.
func readCurrent(ctx context.Context, st Store, prefix string) ([]byte, Manifest, ObjectInfo, error) {
	b, info, err := readObject(ctx, st, prefix+ManifestName)
	if err != nil {
		return nil, Manifest{}, ObjectInfo{}, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, Manifest{}, ObjectInfo{}, fmt.Errorf("decode %s%s: %w", prefix, ManifestName, err)
	}
	return b, m, info, nil
}

func ReadManifest(ctx context.Context, st Store, prefix string) (Manifest, string, error) {
	return readManifestUpTo(ctx, st, prefix, 0)
}

func readManifestUpTo(ctx context.Context, st Store, prefix string, maxFiles int) (Manifest, string, error) {
	rc, info, err := st.Get(ctx, prefix+ManifestName)
	if err != nil {
		return Manifest{}, "", err
	}
	defer func() { _ = rc.Close() }()
	var m Manifest
	if err := decodeListing(rc, maxFiles, &m, func(e FileEntry) { m.Files = append(m.Files, e) }); err != nil {
		return Manifest{}, "", fmt.Errorf("decode %s%s: %w", prefix, ManifestName, err)
	}
	return m, info.ETag, nil
}

type listed interface{ listedPath() string }

func (e FileEntry) listedPath() string { return e.Path }

// decodeListing decodes the JSON object in r into v, except for its files,
// which it hands to add one at a time and counts against maxFiles.
func decodeListing[E listed](r io.Reader, maxFiles int, v any, add func(E)) error {
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil {
		return err
	} else if tok != json.Delim('{') {
		return fmt.Errorf("want an object, got %v", tok)
	}
	rest := map[string]json.RawMessage{}
	count := tally{max: maxFiles}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		// encoding/json matches field names without regard to case.
		if !strings.EqualFold(key, "files") {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return err
			}
			rest[key] = raw
			continue
		}
		if tok, err = dec.Token(); err != nil {
			return err
		} else if tok == nil {
			continue
		} else if tok != json.Delim('[') {
			return fmt.Errorf("want a list of files, got %v", tok)
		}
		for dec.More() {
			var e E
			if err := dec.Decode(&e); err != nil {
				return err
			}
			if err := count.add(e.listedPath()); err != nil {
				return err
			}
			add(e)
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	}
	// More is false at the end of the input as well as at the closing brace.
	if tok, err := dec.Token(); errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	} else if err != nil {
		return err
	} else if tok != json.Delim('}') {
		return fmt.Errorf("want the end of the object, got %v", tok)
	}
	b, err := json.Marshal(rest)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
