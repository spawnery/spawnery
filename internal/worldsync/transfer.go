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

// packCap bounds the tar bytes of one pack, which is built and uploaded from
// memory. A game decides how much its small files add up to.
var packCap int64 = 8 << 20

const (
	// packsInFlight bounds the packs built or uploading at once across all
	// of a node's worlds: 4 × 8 MiB against the node plugin's 512Mi limit.
	packsInFlight = 4
	// packRoom is the most one file below PackBelow adds to a tar: header,
	// a PAX record for a path up to PATH_MAX, padding, end of archive.
	packRoom = PackBelow + 16<<10
)

// packBody is the most a gzip of n tar bytes takes: deflate stores
// incompressible input with 5 bytes per 64 KiB block.
func packBody(n int64) int64 { return n + n/1024 + 4<<10 }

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
	// The caller took or read the snapshot under its own limit.
	snap, err := ReadSnap(snapDir, 0)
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
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(uploadParallel)
	m.Files = make([]FileEntry, len(snap.Files))
	g.Go(func() error { return putFiles(gctx, g, st, prefix, snapDir, m.Generation, snap.Files, m.Files) })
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

// putFiles fills out with the object of each file and starts its upload in g.
func putFiles(ctx context.Context, g *errgroup.Group, st Store, prefix, snapDir string, generation int64, files []SnapFile, out []FileEntry) error {
	p := &packer{ctx: ctx, g: g, st: st, prefix: prefix, generation: generation}
	defer p.abort()
	for _, f := range files {
		if f.Copied && f.Size < PackBelow {
			p.left += f.Size + 1024
		}
	}
	for i, f := range files {
		e := f.FileEntry
		switch {
		case !f.Copied:
		case e.Size < PackBelow:
			b, err := os.ReadFile(filepath.Join(snapDir, e.Path))
			if err != nil {
				return err
			}
			if e.Object, err = p.add(e, b); err != nil {
				return err
			}
		default:
			sum, err := hashFile(filepath.Join(snapDir, e.Path))
			if err != nil {
				return err
			}
			e.Object = ObjectsDir + sum
			key, src := prefix+e.Object, filepath.Join(snapDir, e.Path)
			g.Go(func() error {
				if _, err := st.Head(ctx, key); err == nil {
					return nil
				} else if !errors.Is(err, ErrNotFound) {
					return err
				}
				f, err := os.Open(src)
				if err != nil {
					return err
				}
				defer func() { _ = f.Close() }()
				_, err = st.Put(ctx, key, f, PutCondition{})
				return err
			})
		}
		out[i] = e
	}
	return p.flush()
}

var packSlots = make(chan struct{}, packsInFlight)

// packer cuts a snapshot's small files into packs of at most packCap tar
// bytes. An open pack holds one of packSlots until its upload ends.
type packer struct {
	ctx        context.Context
	g          *errgroup.Group
	st         Store
	prefix     string
	generation int64
	// left estimates the tar bytes still to come, so that the last pack's
	// buffer is no larger than what it will hold.
	left int64

	key string
	buf *bytes.Buffer
	gz  *gzip.Writer
	tw  *tar.Writer
	tar counter
}

type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
}

func (p *packer) add(e FileEntry, b []byte) (string, error) {
	if p.tw != nil && p.tar.n+packRoom > packCap {
		if err := p.flush(); err != nil {
			return "", err
		}
	}
	if p.tw == nil {
		if err := p.open(); err != nil {
			return "", err
		}
	}
	if err := p.tw.WriteHeader(&tar.Header{Name: e.Path, Mode: int64(e.Mode), Size: int64(len(b)), ModTime: time.Unix(0, e.MTime)}); err != nil {
		return "", err
	}
	if _, err := p.tw.Write(b); err != nil {
		return "", err
	}
	if err := p.tw.Flush(); err != nil {
		return "", err
	}
	p.left -= e.Size + 1024
	return p.key, nil
}

func (p *packer) open() error {
	select {
	case packSlots <- struct{}{}:
	case <-p.ctx.Done():
		return p.ctx.Err()
	}
	p.key = newPackKey(p.generation)
	p.buf = bytes.NewBuffer(make([]byte, 0, packBody(min(max(p.left, 0)+1024, packCap))))
	p.gz = gzip.NewWriter(p.buf)
	p.tar = counter{w: p.gz}
	p.tw = tar.NewWriter(&p.tar)
	return nil
}

// flush hands the open pack, if any, and its slot to an upload.
func (p *packer) flush() error {
	if p.tw == nil {
		return nil
	}
	if err := p.tw.Close(); err != nil {
		return err
	}
	if err := p.gz.Close(); err != nil {
		return err
	}
	key, body := p.prefix+p.key, p.buf.Bytes()
	p.tw, p.gz, p.buf = nil, nil, nil
	p.g.Go(func() error {
		defer func() { <-packSlots }()
		_, err := p.st.Put(p.ctx, key, bytes.NewReader(body), PutCondition{})
		return err
	})
	return nil
}

func (p *packer) abort() {
	if p.tw != nil {
		p.tw, p.gz, p.buf = nil, nil, nil
		<-packSlots
	}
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
