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
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
)

const (
	testServerImage = "ghcr.io/spawnery/server:0.30.0"
	testProxyImage  = "ghcr.io/spawnery/proxy:0.30.0"
	testTreeDigest  = "1111111111111111111111111111111111111111111111111111111111111111"
)

func withServerSoftware(g *spawneryv1alpha1.ServerGroup) {
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: "latest",
	}
	g.Status.Software = &spawneryv1alpha1.SoftwareStatus{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: "2661",
		TreeDigest: testTreeDigest, Image: testServerImage,
	}
}

func withProxySoftware(g *spawneryv1alpha1.ProxyGroup) {
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
		Type: spawneryv1alpha1.SoftwareVelocity, Version: "3.5.0-SNAPSHOT", Build: "latest",
	}
	g.Status.Software = &spawneryv1alpha1.SoftwareStatus{
		Type: spawneryv1alpha1.SoftwareVelocity, Version: "3.5.0-SNAPSHOT", Build: "512",
		TreeDigest: testTreeDigest, Image: testProxyImage,
	}
}

func fetchContainer(t *testing.T, pod *corev1.Pod) corev1.Container {
	t.Helper()
	if len(pod.Spec.InitContainers) != 1 {
		t.Fatalf("got %d init containers, want exactly one", len(pod.Spec.InitContainers))
	}
	c := pod.Spec.InitContainers[0]
	if c.Name != FetchContainerName {
		t.Fatalf("init container %q, want %q", c.Name, FetchContainerName)
	}
	return c
}

func assertSoftwarePod(t *testing.T, pod *corev1.Pod, image, key string) {
	t.Helper()
	main := pod.Spec.Containers[0]
	if main.Image != image {
		t.Errorf("main image = %q, want status.software.image %q", main.Image, image)
	}

	fetch := fetchContainer(t, pod)
	if fetch.Image != image {
		t.Errorf("fetch image = %q, want the main container's %q", fetch.Image, image)
	}
	wantCmd := []string{
		"/usr/local/bin/spawnery-software", "fetch",
		"--key", key,
		"--tree-digest", testTreeDigest,
		"--dest", "/opt/server",
	}
	if !reflect.DeepEqual(fetch.Command, wantCmd) {
		t.Errorf("fetch command = %q, want %q", fetch.Command, wantCmd)
	}
	if len(fetch.Args) != 0 {
		t.Errorf("fetch args = %q, want none", fetch.Args)
	}
	if !reflect.DeepEqual(fetch.SecurityContext, main.SecurityContext) {
		t.Errorf("fetch securityContext = %+v, want the main container's %+v", fetch.SecurityContext, main.SecurityContext)
	}
	if fetch.SecurityContext == main.SecurityContext {
		t.Error("fetch shares the main container's securityContext pointer; a later edit to one would move both")
	}
	if len(main.Resources.Requests) == 0 {
		t.Fatal("the fixture's main container has no requests to copy")
	}
	if !reflect.DeepEqual(fetch.Resources, main.Resources) {
		t.Errorf("fetch resources = %+v, want the main container's %+v", fetch.Resources, main.Resources)
	}
	if len(fetch.Env) != 0 {
		t.Errorf("fetch env = %v before WithDepot, want none", fetch.Env)
	}
	if want := []corev1.VolumeMount{{Name: "software", MountPath: "/opt/server"}}; !reflect.DeepEqual(fetch.VolumeMounts, want) {
		t.Errorf("fetch mounts = %+v, want %+v", fetch.VolumeMounts, want)
	}

	var mounted bool
	for _, m := range main.VolumeMounts {
		if m.Name == SoftwareVolumeName {
			mounted = true
			if m.MountPath != "/opt/server" || !m.ReadOnly {
				t.Errorf("main mount of software = %+v, want read-only at /opt/server", m)
			}
		}
	}
	if !mounted {
		t.Error("the main container does not mount the software volume")
	}

	var vol *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == SoftwareVolumeName {
			vol = &pod.Spec.Volumes[i]
		}
	}
	if vol == nil {
		t.Fatal("no software volume")
	}
	if vol.EmptyDir == nil || vol.EmptyDir.Medium != corev1.StorageMediumDefault || vol.EmptyDir.SizeLimit != nil {
		t.Errorf("software volume = %+v, want a plain disk emptyDir", vol.VolumeSource)
	}
}

func TestASoftwareGroupGetsTheFetchContainer(t *testing.T) {
	t.Run("server", func(t *testing.T) {
		pod := build(t, func(_ *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) {
			withServerSoftware(g)
			g.Spec.Image = "ghcr.io/example/runtime:spec"
		})
		assertSoftwarePod(t, pod, testServerImage, "purpur/26.3/2661")
	})
	t.Run("proxy", func(t *testing.T) {
		group := testProxyGroup()
		withProxySoftware(group)
		pod, err := BuildProxyPod(testNetwork(), group, "gateway-abcd", testEndpoint, nil)
		if err != nil {
			t.Fatalf("BuildProxyPod: %v", err)
		}
		assertSoftwarePod(t, pod, testProxyImage, "velocity/3.5.0-SNAPSHOT/512")
	})
}

func TestAGroupWithoutSoftwareHasNoFetchContainer(t *testing.T) {
	for name, pod := range map[string]*corev1.Pod{"server": build(t, nil), "proxy": buildProxy(t)} {
		if len(pod.Spec.InitContainers) != 0 {
			t.Errorf("%s: init containers = %v, want none", name, pod.Spec.InitContainers)
		}
		for _, v := range pod.Spec.Volumes {
			if v.Name == SoftwareVolumeName {
				t.Errorf("%s: a software volume without spec.software", name)
			}
		}
	}
}

func TestUnresolvedSoftwareBuildsNoPod(t *testing.T) {
	for name, mutate := range map[string]func(**spawneryv1alpha1.SoftwareStatus){
		"no status":          func(s **spawneryv1alpha1.SoftwareStatus) { *s = nil },
		"no build":           func(s **spawneryv1alpha1.SoftwareStatus) { (*s).Build = "" },
		"build still latest": func(s **spawneryv1alpha1.SoftwareStatus) { (*s).Build = "latest" },
		"no tree digest":     func(s **spawneryv1alpha1.SoftwareStatus) { (*s).TreeDigest = "" },
		"no image":           func(s **spawneryv1alpha1.SoftwareStatus) { (*s).Image = "" },
	} {
		t.Run(name, func(t *testing.T) {
			net, group := testNetwork(), testGroup()
			withServerSoftware(group)
			mutate(&group.Status.Software)
			if _, err := BuildServerPod(net, group, testServer(), testEndpoint); !errors.Is(err, ErrSoftwareUnresolved) {
				t.Errorf("BuildServerPod: err = %v, want ErrSoftwareUnresolved", err)
			}
			if _, err := DesiredServerHash(net, group, nil); !errors.Is(err, ErrSoftwareUnresolved) {
				t.Errorf("DesiredServerHash: err = %v, want ErrSoftwareUnresolved", err)
			}

			proxy := testProxyGroup()
			withProxySoftware(proxy)
			mutate(&proxy.Status.Software)
			if _, err := BuildProxyPod(net, proxy, "gateway-abcd", testEndpoint, nil); !errors.Is(err, ErrSoftwareUnresolved) {
				t.Errorf("BuildProxyPod: err = %v, want ErrSoftwareUnresolved", err)
			}
		})
	}
}

func TestWithDepotSetsTheEndpointOnTheFetchContainerOnly(t *testing.T) {
	pod := build(t, func(_ *spawneryv1alpha1.Network, g *spawneryv1alpha1.ServerGroup) { withServerSoftware(g) })
	mainEnv := append([]corev1.EnvVar(nil), pod.Spec.Containers[0].Env...)

	WithDepot(pod, "http://spawnery-depot.spawnery-system.svc:8080")

	want := []corev1.EnvVar{{Name: "SPAWNERY_DEPOT", Value: "http://spawnery-depot.spawnery-system.svc:8080"}}
	if got := fetchContainer(t, pod).Env; !reflect.DeepEqual(got, want) {
		t.Errorf("fetch env = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(pod.Spec.Containers[0].Env, mainEnv) {
		t.Error("WithDepot changed the main container's env")
	}
}

func TestWithDepotLeavesAPodWithoutSoftwareAlone(t *testing.T) {
	pod := build(t, nil)
	before := pod.DeepCopy()
	WithDepot(pod, "http://spawnery-depot.spawnery-system.svc:8080")
	if !reflect.DeepEqual(pod, before) {
		t.Error("WithDepot changed a pod without a fetch container")
	}
}

func TestTheDepotEndpointStaysOutOfTheHash(t *testing.T) {
	net, group := testNetwork(), testGroup()
	withServerSoftware(group)
	want, err := DesiredServerHash(net, group, nil)
	if err != nil {
		t.Fatalf("DesiredServerHash: %v", err)
	}
	for _, endpoint := range []string{"http://a.example:8080", "http://b.example:8080"} {
		pod, err := BuildServerPod(net, group, testServer(), testEndpoint)
		if err != nil {
			t.Fatalf("BuildServerPod: %v", err)
		}
		WithDepot(pod, endpoint)
		if got, _ := DesiredServerHash(net, group, nil); got != want {
			t.Errorf("DesiredServerHash moved to %q with depot %q, want %q", got, endpoint, want)
		}
	}

	proxy := testProxyGroup()
	withProxySoftware(proxy)
	var stamped []string
	for _, endpoint := range []string{"http://a.example:8080", "http://b.example:8080"} {
		pod, err := BuildProxyPod(net, proxy, "gateway-abcd", testEndpoint, nil)
		if err != nil {
			t.Fatalf("BuildProxyPod: %v", err)
		}
		WithDepot(pod, endpoint)
		stamped = append(stamped, pod.Labels[LabelPodHash])
	}
	if stamped[0] != stamped[1] {
		t.Errorf("proxy pod hashes %v differ by depot endpoint alone", stamped)
	}
}

func TestSwitchingToSoftwareAndBackRestoresTheHash(t *testing.T) {
	net := testNetwork()
	hash := func(t *testing.T, g *spawneryv1alpha1.ServerGroup) string {
		t.Helper()
		h, err := DesiredServerHash(net, g, nil)
		if err != nil {
			t.Fatalf("DesiredServerHash: %v", err)
		}
		return h
	}
	group := testGroup()
	before := hash(t, group)

	withServerSoftware(group)
	during := hash(t, group)

	group.Spec.Software = nil
	group.Status.Software = nil
	group.Spec.Image = testGroup().Spec.Image
	after := hash(t, group)

	if during == before {
		t.Errorf("hash with software = hash with image (%q); turning software on would not roll the group", during)
	}
	if after != before {
		t.Errorf("hash after switching back = %q, want the original %q", after, before)
	}
}

func TestAUserMountAtOptServerIsRefused(t *testing.T) {
	for _, mountPath := range []string{"/opt/server", "/opt/server/", "/opt/server/plugins", "/opt"} {
		err := checkMountCollision(spawneryv1alpha1.Mount{
			Name:      "eigenes",
			MountPath: mountPath,
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "meine-cm"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "/opt/server") {
			t.Errorf("a user mount at %q: err = %v, want a refusal naming /opt/server", mountPath, err)
		}
	}
	if err := checkMountCollision(spawneryv1alpha1.Mount{
		Name:      "eigenes",
		MountPath: "/opt/server-extra",
		ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "meine-cm"},
		},
	}); err != nil {
		t.Errorf("a user mount at /opt/server-extra: %v, want it accepted", err)
	}
	if err := checkMountCollision(spawneryv1alpha1.Mount{
		Name:      "software",
		MountPath: "/somewhere/else",
		ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "meine-cm"},
		},
	}); err == nil {
		t.Error("a user mount named software was accepted")
	}
}
