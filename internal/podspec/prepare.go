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
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/spawnery/spawnery/internal/software"
)

const (
	// PrepareServiceAccountName and DepotTokenAudience are what the depot
	// requires of a writing pod (internal/depot).
	PrepareServiceAccountName = "spawnery-prepare"
	DepotTokenAudience        = "spawnery-depot"

	AnnotationSoftwareKey = "spawnery.cloud/software-key"

	prepareComponent     = "prepare"
	prepareWorkVolume    = "work"
	prepareWorkPath      = "/work"
	prepareTokenVolume   = "depot-token"
	prepareTokenMount    = "/var/run/spawnery/depot"
	prepareTokenFile     = "token"
	prepareContainerName = "prepare"
	prepareBackoffLimit  = 2
	// Preparations took 3 to 13 s in e2e; 15 min covers a slow link and ends a stalled download.
	prepareDeadlineSeconds int64 = 900
)

func PrepareJobLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "spawnery",
		"app.kubernetes.io/component": prepareComponent,
	}
}

// BuildPrepareJob runs the preparation in the generic server image whatever
// the build's type: it carries the full JDK the bundler needs and the proxy
// image does not. Its tree is built under TMPDIR, so that is the /work volume.
func BuildPrepareJob(
	rel software.Release, pin, image, namespace, depotEndpoint string,
	pullSecrets []corev1.LocalObjectReference, proxyEnv []corev1.EnvVar,
) *batchv1.Job {
	ref := rel.Ref
	args := []string{
		softwareBinary, "prepare",
		"--type", string(ref.Type), "--version", ref.Version, "--build", ref.Build,
		"--url", rel.URL,
	}
	if rel.SHA256 != "" {
		args = append(args, "--sha256", rel.SHA256)
	}
	if rel.MD5 != "" {
		args = append(args, "--md5", rel.MD5)
	}
	if pin != "" {
		args = append(args, "--pin", pin)
	}
	args = append(args, "--upload", depotEndpoint)

	env := append([]corev1.EnvVar{{Name: "TMPDIR", Value: prepareWorkPath}}, proxyEnv...)
	annotations := map[string]string{AnnotationSoftwareKey: ref.Key()}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        ref.JobName(),
			Namespace:   namespace,
			Labels:      PrepareJobLabels(),
			Annotations: annotations,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          ptr.To[int32](prepareBackoffLimit),
			ActiveDeadlineSeconds: ptr.To(prepareDeadlineSeconds),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      PrepareJobLabels(),
					Annotations: map[string]string{AnnotationSoftwareKey: ref.Key()},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					ServiceAccountName:           PrepareServiceAccountName,
					AutomountServiceAccountToken: ptr.To(false),
					ImagePullSecrets:             pullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   ptr.To(true),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
						FSGroup:        ptr.To(FSGroupID),
					},
					Containers: []corev1.Container{{
						Name:    prepareContainerName,
						Image:   image,
						Command: args,
						Env:     env,
						// Peak cgroup memory of purpur 26.3 build 2661 was 751 MB over six runs (2026-12-12); a 640Mi limit fails in the JVM heap.
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("768Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceMemory: resource.MustParse("1536Mi"),
							},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: prepareWorkVolume, MountPath: prepareWorkPath},
							{Name: TmpVolumeName, MountPath: TmpMountPath},
							{Name: prepareTokenVolume, MountPath: prepareTokenMount, ReadOnly: true},
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptr.To(false),
							ReadOnlyRootFilesystem:   ptr.To(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: prepareWorkVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						{Name: TmpVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						{
							Name: prepareTokenVolume,
							VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
								Sources: []corev1.VolumeProjection{{
									ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
										Audience:          DepotTokenAudience,
										ExpirationSeconds: ptr.To(TokenExpirationSeconds),
										Path:              prepareTokenFile,
									},
								}},
							}},
						},
					},
				},
			},
		},
	}
}
