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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/spawnery/spawnery/internal/instance"
	"github.com/spawnery/spawnery/internal/prune"
)

// An attach volume is a directory a running pod asks for worlds of one group
// in: it writes want/<key> holding an id of its attempt, and gets
// worlds/<key>, or refused/<key> with that id and the reason. Only want/ and
// what lies below worlds/<key>/ is the pod's to write.
const (
	WantDir    = "want"
	WorldsDir  = "worlds"
	RefusedDir = "refused"

	// maxAttached bounds a volume's attached worlds: the node agent keeps the
	// file list of each in memory.
	maxAttached = 8
	maxRefused  = 64
	// maxWantNames bounds the names read of a want/ the pod fills at will.
	maxWantNames = 4 * maxRefused

	// lostShown is how long a lost world's failed file stays although the pod
	// wants the world no more: without it the pod would take a loss just then
	// for a finished detach. A server that hangs for a minute ends itself.
	lostShown = 2 * time.Minute
)

var (
	errNotKept   = errors.New("this server's storage.keep leaves out files of the saved world")
	errOnlyLocal = errors.New("the member left a world on this node that storage.keep did not list when it ran here")
)

var (
	volumeID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
	attemptID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// Volume is one attach volume, persisted as state.json beside its mount.
type Volume struct {
	ID string `json:"id"`
	// Source is the <namespace>/<group> whose worlds the pod may attach.
	Source string   `json:"source"`
	Keep   []string `json:"keep"`
	Target string   `json:"target"`
	Pod    string   `json:"pod"`
	Group  *int     `json:"group,omitempty"`
}

func (v *Volume) gid() int {
	if v.Group == nil {
		return -1
	}
	return *v.Group
}

func (n *Node) volumeDir(id string) string { return filepath.Join(n.cfg.Root, "attach", id) }

func (n *Node) mountDir(id string) string { return filepath.Join(n.volumeDir(id), "mount") }

// volumeLock names a volume's lock among the worlds', which have three segments.
func volumeLock(id string) string { return "attach/" + id }

func (n *Node) hasVolume(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, v := range n.volumes {
		if v.ID == id {
			return true
		}
	}
	return false
}

func (n *Node) attachedTo(id string) []*worldState {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []*worldState
	for _, s := range n.worlds {
		if s.Attach == id {
			out = append(out, s)
		}
	}
	return out
}

func (n *Node) loadVolumes() error {
	paths, err := filepath.Glob(filepath.Join(n.cfg.Root, "attach", "*", "state.json"))
	if err != nil {
		return err
	}
	for _, p := range paths {
		var v Volume
		if err := readJSON(p, &v); err != nil {
			n.cfg.Log.Error(err, "skipping an unreadable attach volume", "path", p)
			continue
		}
		if filepath.Dir(p) != n.volumeDir(v.ID) {
			n.cfg.Log.Error(nil, "skipping an attach volume that names another", "path", p, "volume", v.ID)
			continue
		}
		n.mu.Lock()
		n.volumes[v.Target] = &v
		n.mu.Unlock()
	}
	return nil
}

func checkVolume(v Volume) error {
	if !volumeID.MatchString(v.ID) {
		return fmt.Errorf("worldsync: volume id %q is not a file name", v.ID)
	}
	if strings.Count(v.Source, "/") != 1 || checkWorld(v.Source+"/key") != nil {
		return fmt.Errorf("worldsync: %q is not <namespace>/<group>", v.Source)
	}
	_, err := prune.ParseKeep(v.Keep)
	return err
}

func (n *Node) PublishVolume(ctx context.Context, v Volume) error {
	if err := checkVolume(v); err != nil {
		return err
	}
	unlock, err := n.lockCtx(ctx, volumeLock(v.ID))
	if err != nil {
		return fmt.Errorf("%w: the volume is busy: %v", ErrUnavailable, err)
	}
	defer unlock()
	mount := n.mountDir(v.ID)
	for _, d := range []string{mount, filepath.Join(mount, WorldsDir), filepath.Join(mount, RefusedDir)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	if err := shareDir(mount, WantDir, v.gid()); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(n.volumeDir(v.ID), "state.json"), v); err != nil {
		return err
	}
	// Before the bind, so that an unpublish after a failed one finds it.
	n.mu.Lock()
	n.volumes[v.Target] = &v
	n.mu.Unlock()
	return n.rebind(mount, v.Target)
}

// unpublishVolume runs after the pod's containers ended. What they had not
// asked to be saved may be half written, so nothing but a request already on
// disk makes a snapshot.
func (n *Node) unpublishVolume(ctx context.Context, v *Volume) error {
	unlock, err := n.lockCtx(ctx, volumeLock(v.ID))
	if err != nil {
		return fmt.Errorf("worldsync: the volume is busy: %w", err)
	}
	defer unlock()
	if err := n.cfg.Mounter.Unmount(v.Target); err != nil && !notMounted(err) {
		return err
	}
	for _, s := range n.attachedTo(v.ID) {
		if err := n.detach(ctx, s.World, v.ID, true); err != nil {
			return err
		}
	}
	// state.json goes last: a removal cut short is found and finished again.
	for _, d := range []string{n.mountDir(v.ID), filepath.Join(n.volumeDir(v.ID), "trash"), n.volumeDir(v.ID)} {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	n.mu.Lock()
	delete(n.volumes, v.Target)
	n.mu.Unlock()
	return nil
}

// syncVolumes starts one worker per volume whose last one is done, so that a
// hung store call holds up no other pod's attach.
func (n *Node) syncVolumes(ctx context.Context) {
	n.mu.Lock()
	volumes := make([]*Volume, 0, len(n.volumes))
	for _, v := range n.volumes {
		volumes = append(volumes, v)
	}
	n.mu.Unlock()
	for _, v := range volumes {
		unlock, ok := n.tryLock(volumeLock(v.ID))
		if !ok {
			continue
		}
		n.workers.Add(1)
		go func() {
			defer n.workers.Done()
			defer unlock()
			n.syncVolume(ctx, v)
		}()
	}
}

// syncVolume brings a volume in line with its want/. It attaches one world at
// most per run: every new name costs store calls and a lock kept in memory.
func (n *Node) syncVolume(ctx context.Context, v *Volume) {
	if !n.hasVolume(v.ID) {
		return
	}
	mount := n.mountDir(v.ID)
	held := map[string]bool{}
	for _, s := range n.attachedTo(v.ID) {
		key := path.Base(s.World)
		held[key] = true
		// Only a want file that is gone or names another attempt gives the
		// world up; one that cannot be read says nothing.
		got, err := n.wanted(v, key)
		if errors.Is(err, fs.ErrNotExist) || err == nil && got != s.Attempt {
			if err := n.detach(ctx, s.World, v.ID, false); err != nil {
				n.cfg.Log.Error(err, "could not detach a world; retrying", "world", s.World)
			}
		}
	}
	refused, err := namesIn(mount, RefusedDir, maxWantNames)
	if err != nil {
		n.cfg.Log.Error(err, "could not list a volume's refusals", "volume", v.ID)
		return
	}
	for _, key := range refused {
		if _, err := n.wanted(v, key); errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(filepath.Join(mount, RefusedDir, key))
		}
	}
	names, err := namesIn(mount, WantDir, maxWantNames)
	if err != nil {
		n.cfg.Log.Error(err, "could not list the worlds a pod wants", "volume", v.ID)
		return
	}
	for _, key := range names {
		if held[key] || len(validation.IsDNS1123Label(key)) > 0 {
			continue
		}
		attempt, err := n.wanted(v, key)
		if err != nil {
			continue
		}
		last, err := readSmall(mount, RefusedDir+"/"+key, 128)
		if err == nil && strings.HasPrefix(string(last), attempt+" ") {
			continue
		}
		if err != nil && len(refused) >= maxRefused {
			continue
		}
		err = fmt.Errorf("%w: this server has %d worlds attached already", ErrUnavailable, len(held))
		if len(held) < maxAttached {
			err = n.attach(ctx, v, key, attempt)
		}
		if err != nil && ctx.Err() == nil {
			n.refuse(v, key, attempt, err)
		}
		return
	}
}

func (n *Node) wanted(v *Volume, key string) (string, error) {
	b, err := readSmall(n.mountDir(v.ID), WantDir+"/"+key, 128)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if !attemptID.MatchString(id) {
		return "", fmt.Errorf("worldsync: %s/%s holds no attempt id", WantDir, key)
	}
	return id, nil
}

func namesIn(root, dir string, limit int) ([]string, error) {
	fd, err := openDir(root, []string{dir}, false, -1)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(fd), dir)
	defer func() { _ = d.Close() }()
	names, err := d.Readdirnames(limit)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	slices.Sort(names)
	return names, err
}

func (n *Node) refuse(v *Volume, key, attempt string, cause error) {
	n.cfg.Log.Info("refused to attach a world", "world", v.Source+"/"+key, "pod", v.Pod, "reason", cause.Error())
	code := "UNAVAILABLE"
	if errors.Is(cause, instance.ErrBadKey) || errors.Is(cause, errNotKept) || errors.Is(cause, errOnlyLocal) {
		code = "REFUSED"
	}
	answer := fmt.Sprintf("%s %s: %v", attempt, code, cause)
	if err := place(n.mountDir(v.ID), RefusedDir+"/"+key, strings.NewReader(answer), 0o644, time.Now().UnixNano(), -1); err != nil {
		n.cfg.Log.Error(err, "could not refuse to attach a world", "world", v.Source+"/"+key)
	}
}

func (n *Node) attach(ctx context.Context, v *Volume, key, attempt string) error {
	world := v.Source + "/" + key
	_, group := groupOf(world)
	if _, err := instance.Name(group, key); err != nil {
		return err
	}
	s := &worldState{World: world, Keep: v.Keep, Pod: v.Pod, Group: v.Group, Attach: v.ID, Attempt: attempt, Incomplete: true}
	if err := n.refuseServed(s); err != nil {
		return err
	}
	c, cancel := n.call(ctx)
	defer cancel()
	unlock, err := n.lockCtx(c, world)
	if err != nil {
		return fmt.Errorf("%w: the world is busy: %v", ErrUnavailable, err)
	}
	defer unlock()
	// The lease admits this node again, so only the local state keeps two
	// writers on one node apart.
	old := n.lookup(world)
	if old != nil && !idle(old) || n.uploadOf(world) != nil {
		return fmt.Errorf("%w: a server on this node has the world, or its last upload still runs", ErrUnavailable)
	}
	if err := n.refuseDeleted(ctx, world); err != nil {
		return err
	}
	cache := old
	if cache == nil {
		cache = &worldState{World: world, Keep: v.Keep}
	}
	if err := n.refuseOnlyLocal(cache); err != nil {
		return err
	}
	leftover, err := n.trash(s)
	if err != nil {
		return err
	}
	n.discard(leftover)
	if err := shareDir(filepath.Join(n.mountDir(v.ID), WorldsDir), key, v.gid()); err != nil {
		return err
	}
	if err := n.hold(ctx, s); err != nil {
		unused, _ := n.trash(s)
		n.discard(unused)
		return err
	}
	n.mu.Lock()
	n.worlds[world] = s
	n.mu.Unlock()
	var fetch *Manifest
	var metag string
	// ponytail: a member's cache is dropped and the world downloaded again;
	// move the cache into the volume if attaches on its node turn out slow.
	// Saved as incomplete first: a restart from here on fails the attach.
	err = n.saveState(s)
	if err == nil {
		err = os.RemoveAll(n.dataDir(world))
	}
	if err == nil {
		err = os.RemoveAll(filepath.Join(n.worldDir(world), "snapshots"))
	}
	if err == nil {
		fetch, metag, err = n.settleContent(ctx, s, false)
	}
	if err == nil && fetch != nil {
		if err = checkKept(*fetch, v.Keep); err == nil {
			n.startDownload(s, *fetch, metag)
		}
	}
	if err == nil {
		err = n.saveState(s)
	}
	if err != nil {
		n.stopDownload(s)
		s.Detaching = true
		n.save(s)
	}
	return err
}

// checkKept refuses a world of which the next snapshot would drop a file.
func checkKept(m Manifest, entries []string) error {
	keep, err := prune.ParseKeep(entries)
	if err != nil {
		return err
	}
	for _, f := range m.Files {
		if !keep.Holds(f.Path) {
			return fmt.Errorf("%w: %s", errNotKept, f.Path)
		}
	}
	return nil
}

// refuseOnlyLocal refuses to replace a member's copy with a world no other
// copy exists of: dropScratch leaves one behind for the admin to add to keep.
func (n *Node) refuseOnlyLocal(cache *worldState) error {
	rel, err := n.worldNotKept(cache)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: cannot tell whether the member left a world on this node: %v", ErrUnavailable, err)
	}
	if rel != "" {
		return fmt.Errorf("%w: %s", errOnlyLocal, rel)
	}
	return nil
}

// refuseServed refuses an attempt that got its world before. The pod may
// still write to that copy, and would save it over what others saved since
// this node lost the world.
func (n *Node) refuseServed(s *worldState) error {
	served, err := readSmall(n.dataOf(s), ReadyFile, 128)
	if errors.Is(err, fs.ErrNotExist) || err == nil && string(served) != s.Attempt {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: cannot tell whether the server had the world before: %v", ErrUnavailable, err)
	}
	const why = "this node no longer holds the world for the server"
	if _, err := lstatAt(n.dataOf(s), FailedFile); errors.Is(err, fs.ErrNotExist) {
		if err := n.control(s, FailedFile, why); err != nil {
			n.cfg.Log.Error(err, "could not report a lost world", "world", s.World)
		}
	}
	return fmt.Errorf("%w: %s", ErrUnavailable, why)
}

// detach ends the pod's use of a world; what is queued still uploads, then
// the lease is released and finishDetach removes the copy. With podEnded the
// copy goes at once.
func (n *Node) detach(ctx context.Context, world, volume string, podEnded bool) error {
	unlock, err := n.lockCtx(ctx, world)
	if err != nil {
		return fmt.Errorf("worldsync: the world is busy: %w", err)
	}
	defer unlock()
	s := n.lookup(world)
	if s == nil || s.Attach != volume {
		return nil
	}
	if s.lost {
		if !podEnded && n.cfg.Clock().Sub(s.lostAt) < lostShown {
			return nil
		}
		dst, err := n.trash(s)
		if err != nil {
			return err
		}
		if !podEnded {
			n.discard(dst)
		}
		n.forget(s)
		return nil
	}
	if s.inUse() {
		n.answerRequest(s)
		n.stopDownload(s)
		s.Detaching = true
		if err := n.saveState(s); err != nil {
			s.Detaching = false
			return err
		}
	}
	if podEnded {
		_, err = n.trash(s)
	}
	return err
}

// finishDetach removes a world whose lease is released. The pod reads the
// directory's disappearance as the end of its detach.
func (n *Node) finishDetach(s *worldState) {
	dst, err := n.trash(s)
	if err == nil {
		err = os.RemoveAll(n.worldDir(s.World))
	}
	if err != nil {
		n.retryLater(s, "could not remove a detached world", err)
		return
	}
	n.discard(dst)
	n.forget(s)
}

// loseAttached is orphan's end for an attached world. While its pod lives the
// state stays, so that the pod reads failed.
func (n *Node) loseAttached(s *worldState, why string) {
	if _, err := os.Lstat(n.dataOf(s)); errors.Is(err, fs.ErrNotExist) {
		return
	}
	lost := &worldState{World: s.World, Attach: s.Attach, Attempt: s.Attempt, Group: s.Group, LastRequest: s.LastRequest, lost: true, lostAt: n.cfg.Clock()}
	n.mu.Lock()
	n.worlds[s.World] = lost
	n.mu.Unlock()
	if err := n.control(lost, FailedFile, why); err != nil {
		n.cfg.Log.Error(err, "could not report a lost world", "world", s.World)
	}
}

// trash moves a world's copy out of the pod's reach and returns where to, or
// "" when there is none. A pod that still writes through an open directory
// can hold up its removal for as long as it likes, so that is left to
// discard, outside the world's lock.
func (n *Node) trash(s *worldState) (string, error) {
	data := n.dataOf(s)
	if _, err := os.Lstat(data); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	dir := filepath.Join(n.volumeDir(s.Attach), "trash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst, err := os.MkdirTemp(dir, "")
	if err != nil {
		return "", err
	}
	return dst, os.Rename(data, filepath.Join(dst, "data"))
}

// discard is called by workers only, which n.workers already counts.
func (n *Node) discard(dir string) {
	if dir == "" {
		return
	}
	n.workers.Add(1)
	go func() {
		defer n.workers.Done()
		_ = os.RemoveAll(dir)
	}()
}
