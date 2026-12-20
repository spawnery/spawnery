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
	"errors"

	corev1 "k8s.io/api/core/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/software"
)

const (
	SoftwareVolumeName = "software"
	// SoftwareMountPath is SPAWNERY_PAPER_HOME and SPAWNERY_VELOCITY_HOME in the
	// generic images (nix/server-image.nix, nix/proxy-image.nix).
	SoftwareMountPath  = "/opt/server"
	FetchContainerName = "fetch-software"
	EnvDepotEndpoint   = "SPAWNERY_DEPOT"
	EnvConfigFlavor    = "SPAWNERY_CONFIG_FLAVOR"
	// DepotPort must match the depot's container port in
	// charts/spawnery/templates/depot.yaml.
	DepotPort int32 = 8080

	softwareBinary = "/usr/local/bin/spawnery-software"
)

var ErrSoftwareUnresolved = errors.New("software not resolved yet")

// DepotPodLabels are spawnery.depotSelectorLabels in the chart's _helpers.tpl.
func DepotPodLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "spawnery",
		"app.kubernetes.io/component": "depot",
	}
}

func resolvedSoftware(
	spec *spawneryv1alpha1.SoftwareSpec,
	status *spawneryv1alpha1.SoftwareStatus,
) (*spawneryv1alpha1.SoftwareStatus, error) {
	if spec == nil {
		return nil, nil
	}
	if status == nil || status.TreeDigest == "" || status.Image == "" ||
		!softwareRef(status).Resolved() {
		return nil, ErrSoftwareUnresolved
	}
	return status, nil
}

func softwareRef(status *spawneryv1alpha1.SoftwareStatus) software.Ref {
	return software.Ref{Type: software.Type(status.Type), Version: status.Version, Build: status.Build}
}

// Folia gets canvas because Canvas's key trees declare all Folia adds to
// Paper's: threaded-regions in paper-global.yml. Paper and Purpur get nothing
// rather than "paper", the entrypoint's default, so their pods do not roll.
func configFlavorEnv(sw *spawneryv1alpha1.SoftwareStatus) []corev1.EnvVar {
	if sw == nil {
		return nil
	}
	switch sw.Type {
	case spawneryv1alpha1.SoftwareCanvas, spawneryv1alpha1.SoftwareFolia:
		return []corev1.EnvVar{{Name: EnvConfigFlavor, Value: "canvas"}}
	}
	return nil
}

func withSoftware(pod *corev1.Pod, sw *spawneryv1alpha1.SoftwareStatus) {
	main := &pod.Spec.Containers[0]
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
		Name:         SoftwareVolumeName,
		VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	})
	main.VolumeMounts = append(main.VolumeMounts, corev1.VolumeMount{
		Name:      SoftwareVolumeName,
		MountPath: SoftwareMountPath,
		ReadOnly:  true,
	})
	pod.Spec.InitContainers = append(pod.Spec.InitContainers, corev1.Container{
		Name:  FetchContainerName,
		Image: main.Image,
		Command: []string{
			softwareBinary, "fetch",
			"--key", softwareRef(sw).Key(),
			"--tree-digest", sw.TreeDigest,
			"--dest", SoftwareMountPath,
		},
		VolumeMounts: []corev1.VolumeMount{{
			Name:      SoftwareVolumeName,
			MountPath: SoftwareMountPath,
		}},
		Resources:       *main.Resources.DeepCopy(),
		SecurityContext: main.SecurityContext.DeepCopy(),
	})
}

// WithDepot runs after the hash is taken, so moving the depot does not roll
// every group.
func WithDepot(pod *corev1.Pod, endpoint string) {
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		if c.Name == FetchContainerName {
			c.Env = append(c.Env, corev1.EnvVar{Name: EnvDepotEndpoint, Value: endpoint})
			return
		}
	}
}
