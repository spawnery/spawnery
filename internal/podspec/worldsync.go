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
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

// Copies of internal/worldsync's names; its agreement test reads them from
// here, so podspec does not import the S3 client.
const (
	WorldSyncDriver      = "worldsync.spawnery.cloud"
	WorldSyncAttrWorld   = "world"
	WorldSyncAttrKeep    = "keep"
	WorldSyncAttrReplace = "replace"
	WorldSyncAttrAttach  = "attach"
	EnvWorldSync         = "SPAWNERY_WORLD_SYNC"
	EnvWorldSyncInterval = "SPAWNERY_WORLD_SYNC_INTERVAL"
	EnvAttachWorlds      = "SPAWNERY_ATTACH_WORLDS"

	AttachVolumeName = "attached-worlds"
	AttachMountPath  = "/spawnery/worlds"
)

func WorldKey(srv *spawneryv1alpha1.Server) string {
	switch {
	case srv.Spec.Key != "":
		return srv.Spec.Key
	case srv.Spec.Ordinal != nil:
		return strconv.Itoa(int(*srv.Spec.Ordinal))
	}
	return ""
}

func worldSyncVolume(group *spawneryv1alpha1.ServerGroup, srv *spawneryv1alpha1.Server) corev1.Volume {
	attrs := map[string]string{
		WorldSyncAttrWorld: srv.Namespace + "/" + group.Name + "/" + WorldKey(srv),
		WorldSyncAttrKeep:  strings.Join(group.Spec.Storage.Keep, "\n"),
	}
	if len(group.Spec.Storage.Replace) > 0 {
		attrs[WorldSyncAttrReplace] = strings.Join(group.Spec.Storage.Replace, "\n")
	}
	return corev1.Volume{
		Name: DataVolumeName,
		VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{
			Driver:           WorldSyncDriver,
			VolumeAttributes: attrs,
		}},
	}
}

// CheckAttachWorlds says why the servers of group, which sets
// spec.matches.attachWorldsOf, cannot attach the worlds of source; source is
// nil when the namespace has no such group.
func CheckAttachWorlds(group, source *spawneryv1alpha1.ServerGroup) error {
	name := group.AttachesWorldsOf()
	switch {
	case source == nil || source.Name != name:
		return fmt.Errorf("spec.matches.attachWorldsOf names group %q, which does not exist in this namespace", name)
	case source.Spec.NetworkRef.Name != group.Spec.NetworkRef.Name:
		return fmt.Errorf("spec.matches.attachWorldsOf names group %q, which belongs to network %q", name, source.Spec.NetworkRef.Name)
	case !source.IsOnDemand() || !source.UsesObjectStore():
		return fmt.Errorf("spec.matches.attachWorldsOf names group %q, which is not of type OnDemand with storage.backend ObjectStore", name)
	}
	for _, m := range group.Spec.Mounts {
		user := path.Clean(m.MountPath)
		if m.Name == AttachVolumeName || user == AttachMountPath || isPathUnder(user, AttachMountPath) || isPathUnder(AttachMountPath, user) {
			return fmt.Errorf("mount %q at %q collides with volume %q at %s, which spec.matches.attachWorldsOf needs",
				m.Name, m.MountPath, AttachVolumeName, AttachMountPath)
		}
	}
	return nil
}

func attachVolume(source *spawneryv1alpha1.ServerGroup) corev1.Volume {
	return corev1.Volume{
		Name: AttachVolumeName,
		VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{
			Driver: WorldSyncDriver,
			VolumeAttributes: map[string]string{
				WorldSyncAttrAttach: source.Namespace + "/" + source.Name,
				WorldSyncAttrKeep:   strings.Join(source.Spec.Storage.Keep, "\n"),
			},
		}},
	}
}

func worldSyncEnv(group *spawneryv1alpha1.ServerGroup) []corev1.EnvVar {
	if group.AttachesWorldsOf() != "" {
		return []corev1.EnvVar{{Name: EnvAttachWorlds, Value: AttachMountPath}}
	}
	if !group.UsesObjectStore() {
		return nil
	}
	return []corev1.EnvVar{{Name: EnvWorldSync, Value: "1"}}
}

// WithWorldSyncInterval runs after BuildServerPod, like WithAOTCache, so
// changing the operator's interval does not restart every world.
func WithWorldSyncInterval(pod *corev1.Pod, d time.Duration) {
	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		for _, e := range c.Env {
			if e.Name == EnvWorldSync {
				c.Env = append(c.Env, corev1.EnvVar{Name: EnvWorldSyncInterval, Value: d.String()})
				break
			}
		}
	}
}
