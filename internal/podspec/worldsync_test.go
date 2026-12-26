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

package podspec

import (
	"maps"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

func objectStoreGroup(_ *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) {
	g.Spec.Type = spawneryv1alpha1.ServerGroupOnDemand
	g.Spec.Scaling = nil
	g.Spec.Storage = &spawneryv1alpha1.StorageSpec{
		Size: resource.MustParse("6Gi"), Backend: spawneryv1alpha1.StorageBackendObjectStore,
		Keep: []string{"worlds/world", "plugins/Example/data"},
	}
}

func envValue(pod *corev1.Pod, name string) string {
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

func TestAnObjectStoreMemberGetsTheCSIVolume(t *testing.T) {
	net, group := testNetwork(), testGroup()
	objectStoreGroup(net, group)
	srv := testServer()
	srv.Spec.Key = "c0ffee"
	pod, err := BuildServerPod(net, group, srv, testEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	v := volumeNamed(pod, DataVolumeName)
	if v == nil || v.CSI == nil {
		t.Fatalf("data volume = %+v, want a CSI inline volume", v)
	}
	if v.CSI.Driver != WorldSyncDriver {
		t.Errorf("driver = %q", v.CSI.Driver)
	}
	if got, want := v.CSI.VolumeAttributes["world"], srv.Namespace+"/"+group.Name+"/c0ffee"; got != want {
		t.Errorf("world = %q, want %q", got, want)
	}
	if got := v.CSI.VolumeAttributes["keep"]; got != "worlds/world\nplugins/Example/data" {
		t.Errorf("keep = %q", got)
	}
	if _, ok := v.CSI.VolumeAttributes["replace"]; ok {
		t.Error("a group without replace renders a replace attribute")
	}
	if envValue(pod, EnvWorldSync) != "1" {
		t.Error("SPAWNERY_WORLD_SYNC is not set")
	}
}

func TestTheNodeAgentLearnsReplace(t *testing.T) {
	pod := build(t, func(n *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) {
		objectStoreGroup(n, g)
		g.Spec.Storage.Replace = []string{"worlds/world/datapacks", "lobby"}
	})
	v := volumeNamed(pod, DataVolumeName)
	if got := v.CSI.VolumeAttributes["replace"]; got != "worlds/world/datapacks\nlobby" {
		t.Errorf("replace = %q", got)
	}
}

func TestAClaimMemberIsUnchanged(t *testing.T) {
	pod := build(t, func(n *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) {
		objectStoreGroup(n, g)
		g.Spec.Storage.Backend = ""
	})
	if v := volumeNamed(pod, DataVolumeName); v == nil || v.PersistentVolumeClaim == nil {
		t.Fatalf("data volume = %+v, want the claim", v)
	}
	if envValue(pod, EnvWorldSync) != "" {
		t.Error("a claim member carries SPAWNERY_WORLD_SYNC")
	}
}

func TestTheIntervalIsAddedAfterTheHash(t *testing.T) {
	pod := build(t, objectStoreGroup)
	WithWorldSyncInterval(pod, 5*time.Minute)
	if got := envValue(pod, EnvWorldSyncInterval); got != "5m0s" {
		t.Fatalf("interval = %q", got)
	}
}

func TestAClaimPodGetsNoInterval(t *testing.T) {
	pod := build(t, nil)
	WithWorldSyncInterval(pod, time.Minute)
	if envValue(pod, EnvWorldSyncInterval) != "" {
		t.Error("a claim pod carries the interval")
	}
}

func persistentObjectStoreGroup(g *spawneryv1alpha1.ServerGroup) {
	g.Spec.Type = spawneryv1alpha1.ServerGroupPersistent
	g.Spec.Scaling = nil
	g.Spec.Storage = &spawneryv1alpha1.StorageSpec{
		Size: resource.MustParse("6Gi"), Backend: spawneryv1alpha1.StorageBackendObjectStore,
		Keep: []string{"world"},
	}
}

func TestAPersistentObjectStoreServerNamesItsWorldByOrdinal(t *testing.T) {
	net, group := testNetwork(), testGroup()
	persistentObjectStoreGroup(group)
	srv := testServer()
	srv.Spec.Ordinal = ptr.To[int32](3)
	pod, err := BuildServerPod(net, group, srv, testEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	v := volumeNamed(pod, DataVolumeName)
	if v == nil || v.CSI == nil {
		t.Fatalf("data volume = %+v, want a CSI inline volume", v)
	}
	if got, want := v.CSI.VolumeAttributes["world"], srv.Namespace+"/"+group.Name+"/3"; got != want {
		t.Errorf("world = %q, want %q", got, want)
	}
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim != nil {
			t.Errorf("volume %s is a claim", vol.Name)
		}
	}
	if envValue(pod, EnvWorldSync) != "1" {
		t.Error("SPAWNERY_WORLD_SYNC is not set")
	}
}

func TestWorldKey(t *testing.T) {
	tests := []struct {
		name string
		spec spawneryv1alpha1.ServerSpec
		want string
	}{
		{"key", spawneryv1alpha1.ServerSpec{Key: "c0ffee"}, "c0ffee"},
		{"ordinal zero", spawneryv1alpha1.ServerSpec{Ordinal: ptr.To[int32](0)}, "0"},
		{"ordinal twelve", spawneryv1alpha1.ServerSpec{Ordinal: ptr.To[int32](12)}, "12"},
		{"neither", spawneryv1alpha1.ServerSpec{}, ""},
		{"both", spawneryv1alpha1.ServerSpec{Key: "c0ffee", Ordinal: ptr.To[int32](1)}, "c0ffee"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := WorldKey(&spawneryv1alpha1.Server{Spec: tt.spec}); got != tt.want {
				t.Errorf("WorldKey = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAPersistentObjectStoreHashIgnoresTheOrdinal(t *testing.T) {
	net, group := testNetwork(), testGroup()
	persistentObjectStoreGroup(group)
	a, err := DesiredServerHash(net, group, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := DesiredServerHash(net, group, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Errorf("hash differs between calls: %s, %s", a, b)
	}
	claim := testGroup()
	claim.Spec.Type = spawneryv1alpha1.ServerGroupPersistent
	claim.Spec.Scaling = nil
	claim.Spec.Storage = &spawneryv1alpha1.StorageSpec{Size: resource.MustParse("6Gi")}
	c, err := DesiredServerHash(net, claim, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a == c {
		t.Error("ObjectStore and Claim groups hash alike")
	}
}

func attachingGroup() (*spawneryv1alpha1.Network, *spawneryv1alpha1.ServerGroup, *spawneryv1alpha1.ServerGroup) {
	net, group, source := testNetwork(), testGroup(), testGroup()
	group.Spec.Matches = &spawneryv1alpha1.MatchesSpec{
		PerServer: 4, Games: []spawneryv1alpha1.GameSpec{{Name: "rounds", MaxPlayers: 4}}, AttachWorldsOf: "saved-rounds",
	}
	source.Name = "saved-rounds"
	objectStoreGroup(net, source)
	return net, group, source
}

func TestAServerThatAttachesWorldsGetsTheVolume(t *testing.T) {
	net, group, source := attachingGroup()
	pod, err := BuildServerPod(net, group, testServer(), testEndpoint, source)
	if err != nil {
		t.Fatal(err)
	}
	v := volumeNamed(pod, AttachVolumeName)
	if v == nil || v.CSI == nil || v.CSI.Driver != WorldSyncDriver {
		t.Fatalf("volume = %+v, want an inline volume of the world sync driver", v)
	}
	want := map[string]string{"attach": "minecraft/saved-rounds", "keep": "worlds/world\nplugins/Example/data"}
	if !maps.Equal(v.CSI.VolumeAttributes, want) {
		t.Errorf("attributes = %v, want %v", v.CSI.VolumeAttributes, want)
	}
	if v.CSI.ReadOnly != nil && *v.CSI.ReadOnly {
		t.Error("the volume is read-only")
	}
	mounted := false
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		mounted = mounted || m.Name == AttachVolumeName && m.MountPath == "/spawnery/worlds" && !m.ReadOnly
	}
	if !mounted {
		t.Errorf("mounts = %+v, want the volume at /spawnery/worlds", pod.Spec.Containers[0].VolumeMounts)
	}
	if got := envValue(pod, EnvAttachWorlds); got != "/spawnery/worlds" {
		t.Errorf("%s = %q", EnvAttachWorlds, got)
	}
	if envValue(pod, EnvWorldSync) != "" {
		t.Error("the server waits for a world of its own")
	}
}

func TestTheHashFollowsTheKeepListOfTheAttachedGroup(t *testing.T) {
	net, group, source := attachingGroup()
	hash := func() string {
		t.Helper()
		h, err := DesiredServerHash(net, group, nil, source)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	first := hash()
	source.Spec.Storage.Replace = []string{"worlds/world/datapacks"}
	if hash() != first {
		t.Error("an edit the volume does not carry restarts the servers")
	}
	source.Spec.Storage.Keep = []string{"worlds/world"}
	if hash() == first {
		t.Error("a changed keep list leaves the servers on the old one")
	}
}

func TestAGroupIsNotRenderedWithoutWorldsItCanAttach(t *testing.T) {
	for name, edit := range map[string]func(group, source *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup{
		"no such group": func(_, _ *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup { return nil },
		"another group": func(_, s *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup { s.Name = "x"; return s },
		"another network": func(_, s *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup {
			s.Spec.NetworkRef.Name = "x"
			return s
		},
		"persistent": func(_, s *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup {
			s.Spec.Type = spawneryv1alpha1.ServerGroupPersistent
			return s
		},
		"claims": func(_, s *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup {
			s.Spec.Storage.Backend = ""
			return s
		},
		"a mount of that name": func(g, s *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup {
			g.Spec.Mounts = []spawneryv1alpha1.Mount{{Name: AttachVolumeName, MountPath: "/srv"}}
			return s
		},
		"a mount below the path": func(g, s *spawneryv1alpha1.ServerGroup) *spawneryv1alpha1.ServerGroup {
			g.Spec.Mounts = []spawneryv1alpha1.Mount{{Name: "x", MountPath: "/spawnery/worlds/want"}}
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			net, group, source := attachingGroup()
			source = edit(group, source)
			if _, err := BuildServerPod(net, group, testServer(), testEndpoint, source); err == nil {
				t.Error("rendered a pod")
			}
		})
	}
	net, group, _ := attachingGroup()
	if _, err := BuildServerPod(net, group, testServer(), testEndpoint); err == nil {
		t.Error("rendered a pod without being given the group")
	}
}
