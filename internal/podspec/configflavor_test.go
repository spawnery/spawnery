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
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/testenv"
)

// Spelled out rather than taken from the constant: image/entrypoint.sh reads
// this name, and TestTheEntrypointReadsTheConfigFlavor pins that side.
const configFlavorVar = "SPAWNERY_CONFIG_FLAVOR"

// softwareEnvGolden is read by hack/generic-image-test.sh, which starts each
// build with the variables a pod of that software type gets from the operator.
const softwareEnvGolden = "internal/podspec/testdata/software-env.json"

var updateSoftwareEnv = flag.Bool("update-software-env", false, "rewrite "+softwareEnvGolden+" from BuildServerPod and BuildProxyPod")

func withServerSoftwareType(spec, status spawneryv1alpha1.SoftwareType) func(*spawneryv1alpha1.Network, *spawneryv1alpha1.ServerGroup) {
	return func(_ *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) {
		withServerSoftware(g)
		g.Spec.Software.Type = spec
		g.Status.Software.Type = status
	}
}

func TestTheConfigFlavorFollowsTheSoftwareType(t *testing.T) {
	for _, tc := range []struct {
		software spawneryv1alpha1.SoftwareType
		want     string
	}{
		{spawneryv1alpha1.SoftwarePaper, ""},
		{spawneryv1alpha1.SoftwarePurpur, ""},
		{spawneryv1alpha1.SoftwareCanvas, "canvas"},
		{spawneryv1alpha1.SoftwareFolia, "canvas"},
	} {
		t.Run(string(tc.software), func(t *testing.T) {
			pod := build(t, withServerSoftwareType(tc.software, tc.software))
			got, set := lookupEnv(pod, configFlavorVar)
			switch {
			case tc.want == "" && set:
				t.Errorf("%s = %q on a %s group, want it unset so the entrypoint's paper default applies "+
					"and the group's pod hash stays where it was", configFlavorVar, got, tc.software)
			case tc.want != "" && got != tc.want:
				t.Errorf("%s = %q (set: %t) on a %s group, want %q", configFlavorVar, got, set, tc.software, tc.want)
			}
		})
	}
}

func TestAGroupWithAnImageGetsNoConfigFlavor(t *testing.T) {
	if got, set := lookupEnv(build(t, nil), configFlavorVar); set {
		t.Errorf("%s = %q on a group with spec.image, want it unset: the image decides", configFlavorVar, got)
	}
}

// The flavor has to match the build the fetch container puts under
// /opt/server, and that is status.software's, not spec.software's.
func TestTheConfigFlavorFollowsTheResolvedBuild(t *testing.T) {
	pod := build(t, withServerSoftwareType(spawneryv1alpha1.SoftwareCanvas, spawneryv1alpha1.SoftwarePurpur))
	if got, set := lookupEnv(pod, configFlavorVar); set {
		t.Errorf("%s = %q while status.software is still purpur, want it unset", configFlavorVar, got)
	}

	pod = build(t, withServerSoftwareType(spawneryv1alpha1.SoftwarePurpur, spawneryv1alpha1.SoftwareCanvas))
	if got, _ := lookupEnv(pod, configFlavorVar); got != "canvas" {
		t.Errorf("%s = %q with status.software canvas, want %q", configFlavorVar, got, "canvas")
	}
}

func TestTheConfigFlavorSitsWithTheOperatorsOwn(t *testing.T) {
	pod := build(t, func(net *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) {
		withServerSoftwareType(spawneryv1alpha1.SoftwareCanvas, spawneryv1alpha1.SoftwareCanvas)(net, g)
		g.Spec.Env = []corev1.EnvVar{{Name: "GAME_MODE", Value: "solo"}}
	})
	names := envNames(pod)
	flavor, user := slices.Index(names, configFlavorVar), slices.Index(names, "GAME_MODE")
	if flavor < 0 || user < 0 || flavor > user {
		t.Errorf("env = %v, want %s before the group's own GAME_MODE", names, configFlavorVar)
	}
	if !strings.HasPrefix(configFlavorVar, spawneryv1alpha1.ReservedEnvPrefix) {
		t.Errorf("%s is outside the reserved prefix %s, so a group's spec.env could shadow it",
			configFlavorVar, spawneryv1alpha1.ReservedEnvPrefix)
	}
}

// Leaving paper and purpur unset is only right while the entrypoint's own
// default is paper.
func TestTheEntrypointReadsTheConfigFlavor(t *testing.T) {
	raw, err := os.ReadFile(testenv.RepoPath(t, "image/entrypoint.sh"))
	if err != nil {
		t.Fatalf("read the entrypoint: %v", err)
	}
	want := `spawnery-config --flavor "${` + configFlavorVar + `:-paper}"`
	if !strings.Contains(string(raw), want) {
		t.Errorf("image/entrypoint.sh no longer contains %s; the operator sets %s for canvas and folia "+
			"and relies on the paper default for the rest", want, configFlavorVar)
	}
}

func softwareEnvOf(t *testing.T) map[string][]corev1.EnvVar {
	t.Helper()
	extra := func(with, without []corev1.EnvVar) []corev1.EnvVar {
		out := []corev1.EnvVar{}
		for _, e := range with {
			if !slices.ContainsFunc(without, func(o corev1.EnvVar) bool { return reflect.DeepEqual(o, e) }) {
				out = append(out, e)
			}
		}
		return out
	}

	got := map[string][]corev1.EnvVar{}
	plain := build(t, nil).Spec.Containers[0].Env
	for _, typ := range []spawneryv1alpha1.SoftwareType{
		spawneryv1alpha1.SoftwarePaper, spawneryv1alpha1.SoftwarePurpur,
		spawneryv1alpha1.SoftwareFolia, spawneryv1alpha1.SoftwareCanvas,
	} {
		pod := build(t, withServerSoftwareType(typ, typ))
		got[string(typ)] = extra(pod.Spec.Containers[0].Env, plain)
	}

	net := testNetwork()
	plainProxy, err := BuildProxyPod(net, testProxyGroup(), "gateway-abcd", testEndpoint, nil)
	if err != nil {
		t.Fatalf("BuildProxyPod: %v", err)
	}
	proxy := testProxyGroup()
	withProxySoftware(proxy)
	softwareProxy, err := BuildProxyPod(net, proxy, "gateway-abcd", testEndpoint, nil)
	if err != nil {
		t.Fatalf("BuildProxyPod: %v", err)
	}
	got[string(spawneryv1alpha1.SoftwareVelocity)] = extra(softwareProxy.Spec.Containers[0].Env, plainProxy.Spec.Containers[0].Env)
	return got
}

func TestTheSoftwareEnvGoldenMatchesThePods(t *testing.T) {
	encoded, err := json.MarshalIndent(softwareEnvOf(t), "", "  ")
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	encoded = append(encoded, '\n')

	path := testenv.RepoPath(t, softwareEnvGolden)
	if *updateSoftwareEnv {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", softwareEnvGolden, err)
		}
		return
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", softwareEnvGolden, err)
	}
	if !bytes.Equal(golden, encoded) {
		t.Errorf("%s is not what the operator sets for each software type:\n--- golden\n%s--- pods\n%s\n"+
			"hack/generic-image-test.sh starts each build with the golden's variables. If the change is meant, "+
			"rerun with -update-software-env and commit the file.", softwareEnvGolden, golden, encoded)
	}
}
