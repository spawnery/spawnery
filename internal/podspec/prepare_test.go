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
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/spawnery/spawnery/internal/software"
)

func prepareRelease() software.Release {
	return software.Release{
		Ref:    software.Ref{Type: software.Purpur, Version: "26.3", Build: "2661"},
		URL:    "https://example.test/purpur-26.3-2661.jar",
		SHA256: "aa",
		MD5:    "bb",
	}
}

func TestThePrepareJobRunsTheCommandWithEveryDigest(t *testing.T) {
	rel := prepareRelease()
	proxy := []corev1.EnvVar{{Name: "HTTPS_PROXY", Value: "http://proxy:3128"}}
	job := BuildPrepareJob(rel, "cc", testServerImage, "spawnery-system", "http://spawnery-depot:8080",
		[]corev1.LocalObjectReference{{Name: "pull"}}, proxy)

	if job.Name != rel.Ref.JobName() || job.Namespace != "spawnery-system" {
		t.Fatalf("job is %s/%s", job.Namespace, job.Name)
	}
	wantLabels := map[string]string{
		"app.kubernetes.io/name":      "spawnery",
		"app.kubernetes.io/component": "prepare",
	}
	for what, got := range map[string]map[string]string{"job": job.Labels, "pod": job.Spec.Template.Labels} {
		if !reflect.DeepEqual(got, wantLabels) {
			t.Errorf("%s labels = %v", what, got)
		}
	}
	for what, got := range map[string]map[string]string{"job": job.Annotations, "pod": job.Spec.Template.Annotations} {
		if got["spawnery.cloud/software-key"] != "purpur/26.3/2661" {
			t.Errorf("%s annotations = %v", what, got)
		}
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 2 || job.Spec.TTLSecondsAfterFinished != nil {
		t.Errorf("backoff %v, ttl %v", job.Spec.BackoffLimit, job.Spec.TTLSecondsAfterFinished)
	}
	if d := job.Spec.ActiveDeadlineSeconds; d == nil || *d != 900 {
		t.Errorf("activeDeadlineSeconds = %v, want 900: a stalled download must end the Job", d)
	}

	pod := job.Spec.Template.Spec
	if pod.RestartPolicy != corev1.RestartPolicyNever || pod.ServiceAccountName != PrepareServiceAccountName ||
		pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Errorf("restart %q, account %q, automount %v", pod.RestartPolicy, pod.ServiceAccountName, pod.AutomountServiceAccountToken)
	}
	if !reflect.DeepEqual(pod.ImagePullSecrets, []corev1.LocalObjectReference{{Name: "pull"}}) {
		t.Errorf("pull secrets = %v", pod.ImagePullSecrets)
	}
	if sc := pod.SecurityContext; sc == nil || sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot ||
		sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("pod security context = %+v", sc)
	}

	if len(pod.Containers) != 1 || len(pod.InitContainers) != 0 {
		t.Fatalf("%d containers, %d init containers", len(pod.Containers), len(pod.InitContainers))
	}
	c := pod.Containers[0]
	if c.Image != testServerImage {
		t.Errorf("image = %q", c.Image)
	}
	want := []string{
		"/usr/local/bin/spawnery-software", "prepare",
		"--type", "purpur", "--version", "26.3", "--build", "2661",
		"--url", rel.URL, "--sha256", "aa", "--md5", "bb", "--pin", "cc",
		"--upload", "http://spawnery-depot:8080",
	}
	if !reflect.DeepEqual(append(c.Command, c.Args...), want) {
		t.Errorf("command = %v", append(c.Command, c.Args...))
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if env["HTTPS_PROXY"] != "http://proxy:3128" || env["TMPDIR"] != "/work" {
		t.Errorf("env = %v", c.Env)
	}
	if sc := c.SecurityContext; sc == nil || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem ||
		sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
		sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Errorf("container security context = %+v", sc)
	}
	if c.Resources.Limits.Cpu().Sign() != 0 || c.Resources.Requests.Cpu().MilliValue() != 500 {
		t.Errorf("cpu requests %v limits %v", c.Resources.Requests, c.Resources.Limits)
	}
	if req, lim := c.Resources.Requests.Memory(), c.Resources.Limits.Memory(); req.IsZero() || lim.Value() != 2*req.Value() {
		t.Errorf("memory request %v limit %v", req, lim)
	}

	mounts := map[string]string{}
	for _, m := range c.VolumeMounts {
		mounts[m.MountPath] = m.Name
	}
	if len(mounts) != 3 || mounts["/work"] == "" || mounts["/tmp"] == "" || mounts["/var/run/spawnery/depot"] == "" {
		t.Errorf("mounts = %v", c.VolumeMounts)
	}

	var token *corev1.ServiceAccountTokenProjection
	for _, v := range pod.Volumes {
		if v.Name != mounts["/var/run/spawnery/depot"] {
			continue
		}
		if v.Projected == nil || len(v.Projected.Sources) != 1 {
			t.Fatalf("token volume = %+v", v.VolumeSource)
		}
		token = v.Projected.Sources[0].ServiceAccountToken
	}
	if token == nil || token.Audience != "spawnery-depot" || token.Path != "token" ||
		token.ExpirationSeconds == nil || *token.ExpirationSeconds != 600 {
		t.Errorf("token projection = %+v", token)
	}
	for _, v := range pod.Volumes {
		if v.Name == mounts["/work"] && v.EmptyDir == nil {
			t.Errorf("/work is not an emptyDir: %+v", v.VolumeSource)
		}
	}
}

func TestThePrepareJobLeavesOutDigestsItDoesNotHave(t *testing.T) {
	rel := prepareRelease()
	rel.SHA256, rel.MD5 = "", ""
	job := BuildPrepareJob(rel, "", testServerImage, "ns", "http://depot:8080", nil, nil)
	c := job.Spec.Template.Spec.Containers[0]
	args := append(c.Command, c.Args...)
	for _, a := range args {
		if a == "--sha256" || a == "--md5" || a == "--pin" {
			t.Errorf("%s present in %v", a, args)
		}
	}
	if args[len(args)-2] != "--upload" {
		t.Errorf("args = %v", args)
	}
	for _, e := range c.Env {
		if e.Name != "TMPDIR" {
			t.Errorf("unexpected env %v", e)
		}
	}
}
