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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"
)

var ErrConflict = errors.New("worldsync: the world's manifest changed under this writer")

const uploadParallel = 16

func NewWorldID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func newPackKey(generation int64) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return PacksDir + strconv.FormatInt(generation, 10) + "-" + hex.EncodeToString(b[:]) + ".tar.gz"
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func UploadSnapshot(ctx context.Context, st Store, prefix, snapDir string, prev *Manifest, prevETag string, newWorldID func() string) (Manifest, string, error) {
	m, etag, err := CommitSnapshot(ctx, st, prefix, snapDir, prev, prevETag, false, newWorldID)
	if err != nil {
		return Manifest{}, "", err
	}
	_, _ = Prune(ctx, st, prefix, PruneRequest{Current: m, Replaced: prev})
	return m, etag, nil
}

func CommitSnapshot(ctx context.Context, st Store, prefix, snapDir string, prev *Manifest, prevETag string, keepPrev bool, newWorldID func() string) (Manifest, string, error) {
	snap, err := ReadSnap(snapDir)
	if err != nil {
		return Manifest{}, "", err
	}
	if prev != nil && prevETag == "" {
		return Manifest{}, "", errors.New("worldsync: a previous manifest needs its ETag")
	}
	prevObjects := map[string]bool{}
	if prev != nil {
		for _, e := range prev.Files {
			prevObjects[e.Object] = true
		}
	}
	for _, f := range snap.Files {
		if !f.Copied && (f.Object == "" || !prevObjects[f.Object]) {
			return Manifest{}, "", fmt.Errorf("worldsync: unchanged file %s names object %q, which the previous manifest does not", f.Path, f.Object)
		}
	}
	m := Manifest{Generation: 1}
	if prev != nil {
		m.WorldID, m.Generation = prev.WorldID, prev.Generation+1
	} else {
		m.WorldID = newWorldID()
	}
	pack := newPackKey(m.Generation)

	var packBuf bytes.Buffer
	gz := gzip.NewWriter(&packBuf)
	tw := tar.NewWriter(gz)
	packed := 0
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(uploadParallel)
	m.Files = make([]FileEntry, len(snap.Files))
	for i, f := range snap.Files {
		e := f.FileEntry
		switch {
		case !f.Copied:
		case e.Size < PackBelow:
			b, err := os.ReadFile(filepath.Join(snapDir, e.Path))
			if err != nil {
				return Manifest{}, "", err
			}
			if err := tw.WriteHeader(&tar.Header{Name: e.Path, Mode: int64(e.Mode), Size: int64(len(b)), ModTime: time.Unix(0, e.MTime)}); err != nil {
				return Manifest{}, "", err
			}
			if _, err := tw.Write(b); err != nil {
				return Manifest{}, "", err
			}
			e.Object = pack
			packed++
		default:
			sum, err := hashFile(filepath.Join(snapDir, e.Path))
			if err != nil {
				return Manifest{}, "", err
			}
			e.Object = ObjectsDir + sum
			key, src := prefix+e.Object, filepath.Join(snapDir, e.Path)
			g.Go(func() error {
				if _, err := st.Head(gctx, key); err == nil {
					return nil
				} else if !errors.Is(err, ErrNotFound) {
					return err
				}
				f, err := os.Open(src)
				if err != nil {
					return err
				}
				defer func() { _ = f.Close() }()
				_, err = st.Put(gctx, key, f, PutCondition{})
				return err
			})
		}
		m.Files[i] = e
	}
	if err := tw.Close(); err != nil {
		return Manifest{}, "", err
	}
	if err := gz.Close(); err != nil {
		return Manifest{}, "", err
	}
	if packed > 0 {
		g.Go(func() error {
			_, err := st.Put(gctx, prefix+pack, bytes.NewReader(packBuf.Bytes()), PutCondition{})
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return Manifest{}, "", err
	}

	m.Taken = snap.Taken
	if m.Taken == 0 {
		m.Taken = time.Now().UnixMilli()
	}
	if keepPrev && prev != nil {
		if err := putHistory(ctx, st, prefix, *prev); err != nil {
			return Manifest{}, "", err
		}
	}
	body, err := json.Marshal(m)
	if err != nil {
		return Manifest{}, "", err
	}
	cond := PutCondition{IfNoneMatch: prev == nil, IfMatch: prevETag}
	if prev == nil {
		cond.IfMatch = ""
	}
	info, err := putManifest(ctx, st, prefix, body, cond)
	if err != nil {
		return Manifest{}, "", err
	}
	return m, info.ETag, nil
}

// putManifest: the SDK's retryer re-sends a conditional put after a 5xx or a
// reset connection; when the first attempt had committed, the retry fails
// its own condition.
func putManifest(ctx context.Context, st Store, prefix string, body []byte, cond PutCondition) (ObjectInfo, error) {
	info, err := st.Put(ctx, prefix+ManifestName, bytes.NewReader(body), cond)
	if errors.Is(err, ErrPrecondition) || errors.Is(err, ErrNotFound) {
		stored, storedInfo, rerr := readObject(ctx, st, prefix+ManifestName)
		if rerr != nil || !bytes.Equal(stored, body) {
			return ObjectInfo{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return storedInfo, nil
	}
	return info, err
}

// putHistory: a 412 is an earlier attempt of the same upload that already
// wrote the entry.
func putHistory(ctx context.Context, st Store, prefix string, m Manifest) error {
	var lastModified time.Time
	if m.Taken == 0 {
		info, err := st.Head(ctx, prefix+ManifestName)
		if err != nil {
			return fmt.Errorf("worldsync: when was generation %d written: %w", m.Generation, err)
		}
		lastModified = info.LastModified
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = st.Put(ctx, prefix+HistoryKey(m.Generation, m.TakenAt(lastModified)), bytes.NewReader(b), PutCondition{IfNoneMatch: true})
	if errors.Is(err, ErrPrecondition) {
		return nil
	}
	return err
}

func readObject(ctx context.Context, st Store, key string) ([]byte, ObjectInfo, error) {
	rc, info, err := st.Get(ctx, key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	return b, info, err
}

func Download(ctx context.Context, st Store, prefix, dataDir string, m Manifest, parallel, gid int) error {
	packs := map[string]map[string]FileEntry{}
	for _, e := range m.Files {
		if _, err := relParts(e.Path); err != nil {
			return err
		}
		if e.Size < PackBelow {
			if packs[e.Object] == nil {
				packs[e.Object] = map[string]FileEntry{}
			}
			packs[e.Object][e.Path] = e
		}
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(parallel)
	for pack, want := range packs {
		g.Go(func() error { return extractPack(gctx, st, prefix+pack, dataDir, want, gid) })
	}
	for _, e := range m.Files {
		if e.Size < PackBelow {
			continue
		}
		g.Go(func() error {
			rc, _, err := st.Get(gctx, prefix+e.Object)
			if err != nil {
				return fmt.Errorf("get %s for %s: %w", e.Object, e.Path, err)
			}
			defer func() { _ = rc.Close() }()
			return place(dataDir, e.Path, rc, e.Mode, e.MTime, gid)
		})
	}
	return g.Wait()
}

func extractPack(ctx context.Context, st Store, key, dataDir string, want map[string]FileEntry, gid int) error {
	rc, _, err := st.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("get %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	gz, err := gzip.NewReader(rc)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	placed := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			if placed != len(want) {
				return fmt.Errorf("worldsync: %s holds %d of the %d files the manifest names", key, placed, len(want))
			}
			// tar stops at its end-of-archive blocks, before gzip has read
			// the trailer whose CRC and size it checks.
			if _, err := io.Copy(io.Discard, gz); err != nil {
				return fmt.Errorf("worldsync: %s: %w", key, err)
			}
			return gz.Close()
		}
		if err != nil {
			return err
		}
		e, ok := want[h.Name]
		if !ok {
			continue
		}
		if err := place(dataDir, h.Name, tr, e.Mode, e.MTime, gid); err != nil {
			return err
		}
		placed++
	}
}
