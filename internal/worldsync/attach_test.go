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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
)

const levelDat = "worlds/world/level.dat"

func (h *harness) volume(id, vol string) string {
	h.t.Helper()
	target := filepath.Join(h.t.TempDir(), "mount")
	err := h.node(id).PublishVolume(context.Background(), Volume{ID: vol, Source: "ns/g", Keep: []string{"worlds/world"}, Target: target, Pod: "ns/" + vol})
	if err != nil {
		h.t.Fatal(err)
	}
	return target
}

func (h *harness) want(target, key, attempt string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(target, "want", key), []byte(attempt), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) unwant(target, key string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(target, "want", key)); err != nil {
		h.t.Fatal(err)
	}
}

// attach waits until the attempt's world is ready and returns its directory.
func (h *harness) attach(target, key, attempt string) string {
	h.t.Helper()
	h.want(target, key, attempt)
	if got := h.waitFile(target, "worlds/"+key+"/"+ReadyFile); got != attempt {
		h.t.Fatalf("ready = %q, want the attempt %q", got, attempt)
	}
	return filepath.Join(target, "worlds", key)
}

func (h *harness) refusal(target, key string) string {
	h.t.Helper()
	return h.waitFile(target, "refused/"+key)
}

func gone(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}

func (h *harness) settle(id string) {
	for range 3 {
		h.node(id).Settle(context.Background())
	}
}

// restart replaces a node by one over the same root and mounts.
func (h *harness) restart(id string) *Node {
	h.t.Helper()
	old := h.nodes[id]
	n, err := NewNode(old.cfg)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := n.Resume(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.nodes[id] = n
	return n
}

func (h *harness) saved(size int) {
	h.t.Helper()
	m, _, err := ReadManifest(context.Background(), h.st, WorldPrefix("", w))
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range m.Files {
		if f.Path == levelDat && f.Size == int64(size) {
			return
		}
	}
	h.t.Fatalf("the manifest lists %+v, want %s of %d bytes", m.Files, levelDat, size)
}

// saveAsMember runs the world as a member on another node, up to its last save.
func (h *harness) saveAsMember(id string, size int) {
	h.t.Helper()
	member, err := h.publish(id, w, "p1")
	if err != nil {
		h.t.Fatal(err)
	}
	h.waitFile(member, ReadyFile)
	writeFile(h.t, filepath.Join(member, levelDat), size, h.now)
	h.unpublish(id, member)
	h.settle(id)
	h.saved(size)
}

func (h *harness) neverSaved() {
	h.t.Helper()
	if _, _, err := ReadManifest(context.Background(), h.st, WorldPrefix("", w)); !errors.Is(err, ErrNotFound) {
		h.t.Fatalf("ReadManifest: %v, want no manifest", err)
	}
}

func (h *harness) leaseFree() {
	h.t.Helper()
	held, err := LeaseIsHeld(context.Background(), h.st, WorldPrefix("", w), StaleAfter)
	if err != nil || held {
		h.t.Fatalf("held = %v, %v; want the lease released", held, err)
	}
}

func TestAnAttachedWorldIsSnapshotDetachedAndAttachedAgainOnAnotherNode(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("a new world holds %v, want the control directory alone", entries)
	}
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	h.request(dir, "1")
	if got := h.waitFile(dir, DoneFile); got != "1" {
		t.Fatalf("done = %q", got)
	}
	h.unwant(vol, "k")
	h.settle("a")
	if !gone(dir) {
		t.Fatal("the detached world is still in the volume")
	}
	if !gone(h.node("a").worldDir(w)) || h.node("a").lookup(w) != nil {
		t.Fatal("the node kept a copy of the detached world")
	}
	h.saved(5)
	h.leaseFree()

	dir = h.attach(h.volume("b", "v2"), "k", "two")
	if b, err := os.ReadFile(filepath.Join(dir, levelDat)); err != nil || len(b) != 5 {
		t.Fatalf("level.dat = %d bytes, %v; want the saved 5", len(b), err)
	}
}

func TestAMembersWorldIsAttachedAndStartsAsAMemberAgain(t *testing.T) {
	h := newHarness(t)
	member, _ := h.publish("a", w, "p1")
	writeFile(t, filepath.Join(member, levelDat), 5, h.now)
	h.unpublish("a", member)
	h.settle("a")

	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 7, h.now)
	h.request(dir, "1")
	h.waitFile(dir, DoneFile)
	h.unwant(vol, "k")
	h.settle("a")

	member, err := h.publish("a", w, "p2")
	if err != nil {
		t.Fatal(err)
	}
	h.waitFile(member, ReadyFile)
	if b, err := os.ReadFile(filepath.Join(member, levelDat)); err != nil || len(b) != 7 {
		t.Fatalf("level.dat = %d bytes, %v; want the 7 the match saved", len(b), err)
	}
}

func TestAMemberNeverTakesAnAttachedWorld(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	for _, node := range []string{"a", "b"} {
		if _, err := h.publish(node, w, "p1"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("publish on %s = %v, want ErrUnavailable", node, err)
		}
	}
	h.settle("a")
	if _, err := os.Stat(filepath.Join(dir, levelDat)); err != nil {
		t.Fatalf("the refused publish touched the attached world: %v", err)
	}
	h.request(dir, "1")
	if got := h.waitFile(dir, DoneFile); got != "1" {
		t.Fatalf("done = %q: the attached world no longer saves", got)
	}
}

func TestAMemberWaitsForTheUploadsOfADetachedWorld(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	h.st.SetOutage(errors.New("down"))
	h.request(dir, "1")
	h.waitFile(dir, DoneFile)
	h.unwant(vol, "k")
	h.settle("a")
	if gone(dir) {
		t.Fatal("the pod was told of a finished detach while nothing was uploaded")
	}
	h.st.SetOutage(nil)
	if _, err := h.publish("a", w, "p1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("publish = %v, want ErrUnavailable until the queued snapshot is up", err)
	}
	h.now = h.now.Add(2 * time.Minute)
	h.settle("a")
	h.saved(5)
	if !gone(dir) {
		t.Fatal("the detach never finished")
	}
	member, err := h.publish("a", w, "p1")
	if err != nil {
		t.Fatal(err)
	}
	h.waitFile(member, ReadyFile)
}

func TestAWorldInUseIsNotAttached(t *testing.T) {
	for name, use := range map[string]func(h *harness){
		"a member on this node":    func(h *harness) { _, _ = h.publish("a", w, "p1") },
		"a member on another node": func(h *harness) { _, _ = h.publish("b", w, "p1") },
		"another pod on this node": func(h *harness) { h.attach(h.volume("a", "v0"), "k", "zero") },
		"another pod on another":   func(h *harness) { h.attach(h.volume("b", "v0"), "k", "zero") },
		"a stopped one's last save": func(h *harness) {
			target, _ := h.publish("a", w, "p1")
			writeFile(h.t, filepath.Join(target, levelDat), 5, h.now)
			h.unpublish("a", target)
			s := h.node("a").lookup(w)
			s.retryAt = h.now.Add(time.Hour)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			use(h)
			vol := h.volume("a", "v1")
			h.want(vol, "k", "one")
			if got := h.refusal(vol, "k"); !strings.HasPrefix(got, "one UNAVAILABLE: ") {
				t.Fatalf("refused = %q", got)
			}
			if !gone(filepath.Join(vol, "worlds", "k")) {
				t.Fatal("the refused world has a directory")
			}
		})
	}
}

func TestAWorldWhoseCancelledUploadStillRunsIsNotAttached(t *testing.T) {
	h := newHarness(t)
	n := h.node("a")
	n.uploads[w] = &upload{cancel: func() {}, done: make(chan struct{})}
	vol := h.volume("a", "v1")
	h.want(vol, "k", "one")
	if got := h.refusal(vol, "k"); !strings.HasPrefix(got, "one UNAVAILABLE: ") {
		t.Fatalf("refused = %q", got)
	}
}

func TestAWorldWithFilesTheVolumeDoesNotKeepIsRefused(t *testing.T) {
	h := newHarness(t)
	member := filepath.Join(t.TempDir(), "mount")
	if err := h.node("b").Publish(context.Background(), PublishRequest{World: w, Keep: []string{"worlds/world", "plugins/x"}, Target: member}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(member, levelDat), 5, h.now)
	writeFile(t, filepath.Join(member, "plugins/x/data.yml"), 5, h.now)
	h.unpublish("b", member)
	h.settle("b")

	vol := h.volume("a", "v1")
	h.want(vol, "k", "one")
	if got := h.refusal(vol, "k"); !strings.HasPrefix(got, "one REFUSED: ") || !strings.HasSuffix(got, " plugins/x/data.yml") {
		t.Fatalf("refused = %q", got)
	}
	h.settle("a")
	if !gone(filepath.Join(vol, "worlds", "k")) || h.node("a").lookup(w) != nil {
		t.Fatal("the refused world is still on the node")
	}
	h.leaseFree()
	h.saved(5)

	wide := filepath.Join(t.TempDir(), "mount")
	if err := h.node("a").PublishVolume(context.Background(), Volume{ID: "v2", Source: "ns/g", Keep: []string{"worlds/world", "plugins"}, Target: wide}); err != nil {
		t.Fatal(err)
	}
	dir := h.attach(wide, "k", "two")
	if _, err := os.Stat(filepath.Join(dir, "plugins/x/data.yml")); err != nil {
		t.Fatal(err)
	}
}

func TestAnAttachKeepsAWorldThatNeverLeftTheNode(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held elsewhere %v", held), func(t *testing.T) {
			h := newHarness(t)
			member, err := h.publish("a", w, "p1")
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(member, levelDat), 5, h.now)
			writeFile(t, filepath.Join(member, "worlds/nether/level.dat"), 7, h.now)
			h.unpublish("a", member)
			h.settle("a")
			h.saved(5)
			nether := filepath.Join(h.node("a").dataDir(w), "worlds/nether/level.dat")
			if gone(nether) {
				t.Fatal("the stop deleted a world storage.keep leaves out")
			}
			if held {
				if _, err := h.publish("b", w, "p2"); err != nil {
					t.Fatal(err)
				}
			}

			vol := h.volume("a", "v1")
			h.want(vol, "k", "one")
			got := h.refusal(vol, "k")
			h.settle("a")
			if gone(nether) {
				t.Fatal("the attach deleted the only copy of a world")
			}
			if !strings.HasPrefix(got, "one REFUSED: ") || !strings.Contains(got, "worlds/nether") {
				t.Fatalf("refused = %q, want it to name worlds/nether", got)
			}
			if !held {
				h.leaseFree()
			}

			if held {
				return
			}
			again, err := h.publish("a", w, "p3")
			if err != nil {
				t.Fatal(err)
			}
			if gone(filepath.Join(again, "worlds/nether/level.dat")) {
				t.Fatal("the member lost the world at its next start")
			}
		})
	}
}

func TestAnAttachThatFindsTheWorldHeldKeepsTheCache(t *testing.T) {
	h := newHarness(t)
	h.saveAsMember("a", 5)
	if _, err := h.publish("b", w, "p2"); err != nil {
		t.Fatal(err)
	}
	vol := h.volume("a", "v1")
	h.want(vol, "k", "one")
	if got := h.refusal(vol, "k"); !strings.HasPrefix(got, "one UNAVAILABLE: ") {
		t.Fatalf("refused = %q", got)
	}
	if gone(filepath.Join(h.node("a").dataDir(w), levelDat)) || h.node("a").lookup(w) == nil {
		t.Fatal("the refused attach dropped the member's cache")
	}
}

func TestAnAttachThatFailedGivesTheLeaseBack(t *testing.T) {
	h := newHarness(t)
	if _, err := h.st.Put(context.Background(), WorldPrefix("", w)+ManifestName, strings.NewReader("no manifest"), PutCondition{}); err != nil {
		t.Fatal(err)
	}
	vol := h.volume("a", "v1")
	h.want(vol, "k", "one")
	if got := h.refusal(vol, "k"); !strings.HasPrefix(got, "one UNAVAILABLE: ") {
		t.Fatalf("refused = %q", got)
	}
	h.settle("a")
	h.leaseFree()
	if !gone(filepath.Join(vol, "worlds", "k")) || h.node("a").lookup(w) != nil {
		t.Fatal("the node still holds the world")
	}
}

func TestTheLeaseTellsAnAttachedWorldFromAMembers(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	worlds := BucketWorlds{Store: h.st}
	attached := func(want bool, when string) {
		t.Helper()
		if got, err := worlds.Attached(ctx, w); err != nil || got != want {
			t.Fatalf("attached %s = %v, %v; want %v", when, got, err, want)
		}
	}
	attached(false, "before the world exists")
	vol := h.volume("a", "v1")
	h.attach(vol, "k", "one")
	attached(true, "on a match server")
	h.node("a").renewAll(ctx)
	attached(true, "after a renewal")
	h.unwant(vol, "k")
	h.settle("a")
	attached(false, "after the detach")
	if _, err := h.publish("a", w, "p1"); err != nil {
		t.Fatal(err)
	}
	attached(false, "under its member")
}

func TestADetachEndsOnlyOnceTheLeaseIsReleased(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	h.st.SetOutage(errors.New("down"))
	h.unwant(vol, "k")
	h.settle("a")
	if gone(dir) || h.node("a").lookup(w) == nil {
		t.Fatal("the pod was told of a finished detach while the lease is held")
	}
	h.st.SetOutage(nil)
	h.now = h.now.Add(2 * time.Minute)
	h.settle("a")
	h.leaseFree()
	if !gone(dir) {
		t.Fatal("the detach never finished")
	}
}

func TestADetachThatWaitsWritesItsStateOnce(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	h.attach(vol, "k", "one")
	h.st.SetOutage(errors.New("down"))
	h.unwant(vol, "k")
	n := h.node("a")
	state := filepath.Join(n.worldDir(w), "state.json")
	var first os.FileInfo
	for i := range 5 {
		n.syncVolumes(context.Background())
		n.workers.Wait()
		st, err := os.Stat(state)
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = st
		} else if !os.SameFile(first, st) {
			t.Fatalf("poll %d replaced state.json again", i+1)
		}
	}
	if s := n.lookup(w); s == nil || !s.Detaching {
		t.Fatal("the world is not detaching")
	}
}

func TestADetachStopsTheDownload(t *testing.T) {
	h := newHarness(t)
	g := h.gate(func(op, key string) bool { return op == "get" && strings.Contains(key, PacksDir) }, false)
	h.saveAsMember("b", 5)
	vol := h.volume("a", "v1")
	g.armed.Store(true)
	h.want(vol, "k", "one")
	h.node("a").Settle(context.Background())
	<-g.held
	d := h.node("a").lookup(w).download
	h.unwant(vol, "k")
	h.settle("a")
	select {
	case <-d.done:
	default:
		t.Fatal("the download still writes")
	}
	h.leaseFree()
	if !gone(filepath.Join(vol, "worlds", "k")) {
		t.Fatal("the detached world is still in the volume")
	}
}

func TestAnAttachStartsInAnEmptyDirectory(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, "scratch/notes.txt"), 5, h.now)
	h.now = h.now.Add(StaleAfter + time.Minute)
	h.saveAsMember("b", 9)
	h.waitFile(dir, FailedFile)
	h.restart("a")
	h.attach(vol, "k", "two")
	if !gone(filepath.Join(dir, "scratch")) {
		t.Fatal("the second attempt got what the first one left")
	}
}

func TestAVolumeThatIsBusyOrEndedIsNotSynced(t *testing.T) {
	h := newHarness(t)
	target := h.volume("a", "v1")
	h.want(target, "k", "one")
	n := h.node("a")
	v := n.volumes[target]
	unlock := n.lock(volumeLock("v1"))
	h.settle("a")
	if n.lookup(w) != nil {
		t.Fatal("a second worker ran on the volume")
	}
	unlock()

	h.unpublish("a", target)
	n.cfg.Log = funcr.New(func(_, args string) { t.Errorf("logged %s", args) }, funcr.Options{})
	n.syncVolume(context.Background(), v)
}

func TestARefusalEndsWithItsAttempt(t *testing.T) {
	h := newHarness(t)
	member, _ := h.publish("a", w, "p1")
	vol := h.volume("a", "v1")
	h.want(vol, "k", "one")
	h.refusal(vol, "k")
	h.unpublish("a", member)
	h.settle("a")
	if !gone(filepath.Join(vol, "worlds", "k")) {
		t.Fatal("a refused attempt was attached later, when nobody waits for it")
	}
	h.attach(vol, "k", "two")
	h.unwant(vol, "k")
	h.settle("a")
	if !gone(filepath.Join(vol, "refused", "k")) {
		t.Fatal("the refusal outlived its want file")
	}
}

func TestANewAttemptReplacesTheOldOne(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	h.want(vol, "k", "two")
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.settle("a")
		if b, _ := os.ReadFile(filepath.Join(dir, ReadyFile)); string(b) == "two" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second attempt was never answered")
		}
	}
	if !gone(filepath.Join(dir, levelDat)) {
		t.Fatal("the second attempt got what the first left unsaved")
	}
}

func TestWhatNobodyAskedToSaveIsNeverUploaded(t *testing.T) {
	for name, end := range map[string]func(h *harness, vol string){
		"detach":  func(h *harness, vol string) { h.unwant(vol, "k") },
		"pod end": func(h *harness, vol string) { h.unpublish("a", vol) },
		"pod end after a restart of the node agent": func(h *harness, vol string) {
			h.restart("a")
			h.unpublish("a", vol)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			vol := h.volume("a", "v1")
			dir := h.attach(vol, "k", "one")
			writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
			end(h, vol)
			h.settle("a")
			h.neverSaved()
			h.leaseFree()
			if !gone(dir) || h.node("a").lookup(w) != nil {
				t.Fatal("the world is still on the node")
			}
		})
	}
}

func TestARequestWrittenBeforeTheEndIsAnswered(t *testing.T) {
	for name, end := range map[string]func(h *harness, vol string){
		"detach":  func(h *harness, vol string) { h.unwant(vol, "k"); h.node("a").syncVolumes(context.Background()) },
		"pod end": func(h *harness, vol string) { h.unpublish("a", vol) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			vol := h.volume("a", "v1")
			dir := h.attach(vol, "k", "one")
			writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
			h.deadline(dir, 1, h.now.Add(time.Minute))
			h.request(dir, "1")
			end(h, vol)
			h.settle("a")
			h.saved(5)
		})
	}
}

func TestARequestPastItsDeadlineIsNotSavedAtThePodsEnd(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	h.deadline(dir, 1, h.now.Add(time.Minute))
	h.request(dir, "1")
	h.now = h.now.Add(2 * time.Minute)
	h.unpublish("a", vol)
	h.settle("a")
	h.neverSaved()
}

func TestTheNodeKeepsNothingOfAnEndedVolume(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	h.attach(vol, "k", "one")
	h.attach(vol, "l", "one")
	h.unpublish("a", vol)
	if len(h.mnt["a"].binds) != 0 {
		t.Fatal("the volume is still mounted")
	}
	h.unpublish("a", vol)
	h.settle("a")
	n := h.node("a")
	if !gone(n.volumeDir("v1")) || len(n.volumes) != 0 || len(n.worlds) != 0 {
		t.Fatalf("left: volumes %v, worlds %v", n.volumes, n.worlds)
	}
}

func TestAnAttachedWorldOutlivesTheNodeAgent(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	h.restart("a")
	h.settle("a")
	if !gone(filepath.Join(vol, "refused", "k")) || !gone(filepath.Join(dir, FailedFile)) {
		t.Fatal("the restart took the world from the pod")
	}
	if _, err := h.publish("a", w, "p1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("publish after the restart = %v, want ErrUnavailable", err)
	}
	h.request(dir, "1")
	if got := h.waitFile(dir, DoneFile); got != "1" {
		t.Fatalf("done = %q", got)
	}
	h.unwant(vol, "k")
	h.settle("a")
	h.saved(5)
	h.leaseFree()
}

func TestAWorldWhoseVolumeIsGoneIsReleasedAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.attach(h.volume("a", "v1"), "k", "one")
	if err := os.RemoveAll(h.node("a").volumeDir("v1")); err != nil {
		t.Fatal(err)
	}
	h.restart("a")
	h.settle("a")
	h.leaseFree()
	if _, err := h.publish("a", w, "p1"); err != nil {
		t.Fatal(err)
	}
}

func TestAnAttachCutOffByARestartFails(t *testing.T) {
	h := newHarness(t)
	g := h.gate(func(op, key string) bool { return op == "get" && strings.Contains(key, PacksDir) }, false)
	member, _ := h.publish("b", w, "p1")
	writeFile(t, filepath.Join(member, levelDat), 5, h.now)
	h.unpublish("b", member)
	h.settle("b")
	vol := h.volume("a", "v1")
	g.armed.Store(true)
	h.want(vol, "k", "one")
	h.node("a").Settle(context.Background())
	<-g.held
	old := h.node("a")
	unlock := old.lock(w)
	old.stopDownload(old.lookup(w))
	unlock()
	h.restart("a")
	dir := filepath.Join(vol, "worlds", "k")
	if got := h.waitFile(dir, FailedFile); !strings.Contains(got, "restarted") {
		t.Fatalf("failed = %q", got)
	}
	h.request(dir, "1")
	if got := h.waitFile(dir, DoneFile); !strings.HasPrefix(got, "failed 1 ") {
		t.Fatalf("done = %q: half a world was saved", got)
	}
}

func TestALostLeaseFailsTheAttachedWorld(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	h.now = h.now.Add(StaleAfter + time.Minute)
	if _, err := h.publish("b", w, "p1"); err != nil {
		t.Fatal(err)
	}
	h.waitFile(dir, FailedFile)
	h.request(dir, "1")
	if got := h.waitFile(dir, DoneFile); !strings.HasPrefix(got, "failed 1 ") {
		t.Fatalf("done = %q", got)
	}
	h.unwant(vol, "k")
	h.now = h.now.Add(lostShown)
	h.settle("a")
	if !gone(dir) || h.node("a").lookup(w) != nil {
		t.Fatal("the lost world is still on the node")
	}
}

// The pod's old handle writes to the path a new attach would fill: were its
// attempt served again, its next snapshot would replace what others saved.
func TestAnAttemptIsNotServedAgainAfterTheNodeLostTheWorld(t *testing.T) {
	for name, lose := range map[string]func(h *harness, dir string){
		"a lost lease, then a restart": func(h *harness, dir string) {
			h.now = h.now.Add(StaleAfter + time.Minute)
			h.saveAsMember("b", 9)
			h.waitFile(dir, FailedFile)
		},
		"a loss that was never reported": func(h *harness, dir string) {
			h.now = h.now.Add(StaleAfter + time.Minute)
			h.saveAsMember("b", 9)
			h.waitFile(dir, FailedFile)
			if err := os.Remove(filepath.Join(dir, FailedFile)); err != nil {
				h.t.Fatal(err)
			}
		},
		// It knows no attach volumes, so it takes the world for a stopped one.
		"an older node agent in between": func(h *harness, _ string) {
			a := h.node("a")
			s := a.lookup(w)
			a.release(context.Background(), s)
			s.Attach, s.Attempt = "", ""
			a.save(s)
			delete(h.nodes, "a")
			h.saveAsMember("b", 9)
			h.nodes["a"] = a
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			vol := h.volume("a", "v1")
			dir := h.attach(vol, "k", "one")
			writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
			h.request(dir, "1")
			h.waitFile(dir, DoneFile)
			h.settle("a")
			h.saved(5)

			lose(h, dir)
			h.restart("a")
			if got := h.refusal(vol, "k"); !strings.HasPrefix(got, "one UNAVAILABLE: ") {
				t.Fatalf("refused = %q", got)
			}
			if gone(filepath.Join(dir, FailedFile)) {
				t.Fatal("the pod is not told that its world is lost")
			}
			h.request(dir, "2")
			h.settle("a")
			h.saved(9)

			dir = h.attach(vol, "k", "two")
			if b, err := os.ReadFile(filepath.Join(dir, levelDat)); err != nil || len(b) != 9 {
				t.Fatalf("level.dat = %d bytes, %v; want the 9 the member saved", len(b), err)
			}
		})
	}
}

func TestALeaseLostDuringADetachIsNotReportedAsDone(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	writeFile(t, filepath.Join(dir, levelDat), 5, h.now)
	h.st.SetOutage(errors.New("down"))
	h.request(dir, "1")
	h.waitFile(dir, DoneFile)
	h.unwant(vol, "k")
	h.settle("a")
	h.st.SetOutage(nil)
	h.now = h.now.Add(StaleAfter + time.Minute)
	if _, err := h.publish("b", w, "p1"); err != nil {
		t.Fatal(err)
	}
	h.settle("a")
	if _, err := os.Stat(filepath.Join(dir, FailedFile)); err != nil {
		t.Fatalf("the pod is not told that its last snapshot is lost: %v", err)
	}
	if h.orphans("a") != 1 {
		t.Fatal("the snapshot that never uploaded is not kept")
	}
	h.unpublish("a", vol)
	h.settle("a")
	if n := h.node("a"); len(n.worlds) != 0 || !gone(n.volumeDir("v1")) {
		t.Fatalf("left after the pod's end: %v", n.worlds)
	}
}

func TestAWorldBeingDeletedIsNotAttached(t *testing.T) {
	h := newHarness(t)
	mustPut(t, h.st, DeletionKey("", w))
	vol := h.volume("a", "v1")
	h.want(vol, "k", "one")
	if got := h.refusal(vol, "k"); !strings.Contains(got, "being deleted") {
		t.Fatalf("refused = %q", got)
	}
	h.leaseFree()
}

func TestAWantDirectoryIsUntrusted(t *testing.T) {
	h := newHarness(t)
	_, file := outside(t, "attempt", []byte("one"))
	vol := h.volume("a", "v1")
	want := filepath.Join(vol, "want")
	symlink(t, file, filepath.Join(want, "linked"))
	symlink(t, "/", filepath.Join(want, "root"))
	if err := os.Mkdir(filepath.Join(want, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"UPPER": "one", "dots.dots": "one", ".hidden": "one", "-dash": "one", strings.Repeat("a", 64): "one",
		"empty": "", "spaces": "one two", "long": strings.Repeat("a", 65), "newline": "one\n../../x",
	} {
		h.want(vol, name, content)
	}
	h.settle("a")
	for range 20 {
		h.node("a").Settle(context.Background())
	}
	for _, dir := range []string{"worlds", "refused"} {
		if entries, err := os.ReadDir(filepath.Join(vol, dir)); err != nil || len(entries) != 0 {
			t.Errorf("%s holds %v, %v; want nothing", dir, entries, err)
		}
	}
	if keys := h.st.Keys(); len(keys) != 0 {
		t.Errorf("the store holds %v", keys)
	}
	if n := len(h.node("a").worlds); n != 0 {
		t.Errorf("%d worlds are known", n)
	}
}

func TestAKeyNoMemberCouldHaveIsRefused(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	key := strings.Repeat("a", 63)
	h.want(vol, key, "one")
	if got := h.refusal(vol, key); !strings.HasPrefix(got, "one REFUSED: ") {
		t.Fatalf("refused = %q", got)
	}
}

func TestAWantFileSwappedForASymlinkKeepsTheWorldAttached(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	h.unwant(vol, "k")
	symlink(t, "/nonexistent", filepath.Join(vol, "want", "k"))
	h.settle("a")
	if gone(dir) {
		t.Fatal("an unreadable want file detached the world")
	}
}

func TestAVolumesWorldsAreBounded(t *testing.T) {
	h := newHarness(t)
	vol := h.volume("a", "v1")
	for i := range 2 * maxRefused {
		h.want(vol, fmt.Sprintf("k%03d", i), "one")
	}
	for range 2 * maxRefused {
		h.node("a").Settle(context.Background())
	}
	attached, _ := os.ReadDir(filepath.Join(vol, "worlds"))
	refused, _ := os.ReadDir(filepath.Join(vol, "refused"))
	if len(attached) != maxAttached || len(refused) != maxRefused {
		t.Fatalf("%d attached and %d refused, want %d and %d", len(attached), len(refused), maxAttached, maxRefused)
	}
}

func TestTheVolumesWorldsAreOfItsGroupAlone(t *testing.T) {
	h := newHarness(t)
	agedWorld(t, h.st, "ns/other/k")
	vol := h.volume("a", "v1")
	dir := h.attach(vol, "k", "one")
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("ns/g/k holds %v, want nothing of ns/other/k", entries)
	}
	for _, s := range h.node("a").attachedTo("v1") {
		if s.World != w {
			t.Errorf("attached %s", s.World)
		}
	}
}

func TestAnAttachVolumeThatNamesAPathIsRefused(t *testing.T) {
	h := newHarness(t)
	ok := Volume{ID: "v1", Source: "ns/g", Keep: []string{"world"}, Target: filepath.Join(t.TempDir(), "mount")}
	for name, edit := range map[string]func(*Volume){
		"id with a slash":  func(v *Volume) { v.ID = "../worlds" },
		"id of dots":       func(v *Volume) { v.ID = ".." },
		"no id":            func(v *Volume) { v.ID = "" },
		"group of dots":    func(v *Volume) { v.Source = "ns/.." },
		"no group":         func(v *Volume) { v.Source = "ns" },
		"a key as well":    func(v *Volume) { v.Source = "ns/g/k" },
		"empty namespace":  func(v *Volume) { v.Source = "/g" },
		"keep that climbs": func(v *Volume) { v.Keep = []string{"../x"} },
	} {
		t.Run(name, func(t *testing.T) {
			v := ok
			edit(&v)
			if err := h.node("a").PublishVolume(context.Background(), v); err == nil {
				t.Fatal("published")
			}
		})
	}
}

func TestOnlyWantAndTheWorldsAreThePods(t *testing.T) {
	h := newHarness(t)
	gid := podGroup(t)
	target := filepath.Join(t.TempDir(), "mount")
	if err := h.node("a").PublishVolume(context.Background(), Volume{ID: "v1", Source: "ns/g", Keep: []string{"worlds/world"}, Target: target, Group: &gid}); err != nil {
		t.Fatal(err)
	}
	dir := h.attach(target, "k", "one")
	assertShared(t, filepath.Join(target, "want"), gid)
	assertShared(t, dir, gid)
	mount := h.node("a").mountDir("v1")
	for _, d := range []string{"", "worlds", "refused"} {
		if mode := statOf(t, filepath.Join(mount, d)).Mode & 0o7777; mode != 0o755 {
			t.Errorf("%q has mode %s: the pod could replace what lies in it", d, strconv.FormatUint(uint64(mode), 8))
		}
	}
}
