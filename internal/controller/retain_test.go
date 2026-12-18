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

package controller

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/testenv"
)

type recordingRetainer struct {
	mu    sync.Mutex
	calls [][]string
	err   error
}

func (d *recordingRetainer) Retain(_ context.Context, keys []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, slices.Clone(keys))
	return d.err
}

func (d *recordingRetainer) sent() [][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

func swStatus(typ, version, build string) *spawneryv1alpha1.SoftwareStatus {
	return &spawneryv1alpha1.SoftwareStatus{Type: spawneryv1alpha1.SoftwareType(typ), Version: version, Build: build}
}

func retainGroup(ns, name string, sw *spawneryv1alpha1.SoftwareStatus) *spawneryv1alpha1.ServerGroup {
	g := &spawneryv1alpha1.ServerGroup{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	g.Status.Software = sw
	return g
}

func retainProxyGroup(ns, name string, sw *spawneryv1alpha1.SoftwareStatus) *spawneryv1alpha1.ProxyGroup {
	g := &spawneryv1alpha1.ProxyGroup{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	g.Status.Software = sw
	return g
}

func fetchPod(ns, name, key string, managed bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: "other", Command: []string{"true", "--key", "not/a/build"}},
				{
					Name: podspec.FetchContainerName,
					Command: []string{
						"/usr/local/bin/spawnery-software", "fetch",
						"--key", key, "--tree-digest", "sha256:x", "--dest", "/opt/server",
					},
				},
			},
			Containers: []corev1.Container{{Name: "server", Image: "x"}},
		},
	}
	if managed {
		p.Labels = map[string]string{podspec.LabelManagedBy: podspec.ManagedByValue}
	}
	return p
}

func retainerFor(t *testing.T, d *recordingRetainer, fc client.Client) *Retainer {
	t.Helper()
	return &Retainer{Client: fc, Depot: d, Interval: time.Hour}
}

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testenv.Scheme(t)).WithObjects(objs...).Build()
}

func TestRetainSendsEveryKeyInUse(t *testing.T) {
	fc := fakeClient(t,
		retainGroup("a", "lobby", swStatus("paper", "26.3", "271")),
		retainProxyGroup("b", "edge", swStatus("velocity", "3.4.0", "9")),
		retainGroup("a", "twin", swStatus("paper", "26.3", "271")),
		retainGroup("a", "unresolved", swStatus("paper", "26.3", "latest")),
		retainGroup("a", "none", nil),
		fetchPod("a", "lobby-1", "paper/26.2/250", true),
		fetchPod("a", "lobby-2", "paper/26.3/271", true),
		fetchPod("a", "foreign", "paper/1.0/1", false),
	)
	d := &recordingRetainer{}

	if err := retainerFor(t, d, fc).Send(context.Background()); err != nil {
		t.Fatalf("Send: %v", err)
	}

	want := []string{"paper/26.2/250", "paper/26.3/271", "velocity/3.4.0/9"}
	if got := d.sent(); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Errorf("Retain calls = %v, want one call with %v", got, want)
	}
}

func TestRetainSendsTheEmptySetToo(t *testing.T) {
	d := &recordingRetainer{}

	if err := retainerFor(t, d, fakeClient(t)).Send(context.Background()); err != nil {
		t.Fatalf("Send: %v", err)
	}

	got := d.sent()
	if len(got) != 1 || got[0] == nil || len(got[0]) != 0 {
		t.Errorf("Retain calls = %#v, want one call with an empty, non-nil list", got)
	}
}

func TestRetainSendsNothingWhenAListFails(t *testing.T) {
	for _, kind := range []string{"ServerGroupList", "ProxyGroupList", "PodList"} {
		t.Run(kind, func(t *testing.T) {
			fc := fake.NewClientBuilder().WithScheme(testenv.Scheme(t)).
				WithObjects(retainGroup("a", "lobby", swStatus("paper", "26.3", "271"))).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						switch list.(type) {
						case *spawneryv1alpha1.ServerGroupList:
							if kind == "ServerGroupList" {
								return errors.New("cache not synced")
							}
						case *spawneryv1alpha1.ProxyGroupList:
							if kind == "ProxyGroupList" {
								return errors.New("cache not synced")
							}
						case *corev1.PodList:
							if kind == "PodList" {
								return errors.New("cache not synced")
							}
						}
						return c.List(ctx, list, opts...)
					},
				}).Build()
			d := &recordingRetainer{}

			if err := retainerFor(t, d, fc).Send(context.Background()); err == nil {
				t.Error("Send returned nil although a list failed")
			}
			if got := d.sent(); len(got) != 0 {
				t.Errorf("Retain calls = %v, want none: a partial set would age builds still in use", got)
			}
		})
	}
}

func TestRetainerSendsAtStartThenEveryInterval(t *testing.T) {
	d := &recordingRetainer{err: errors.New("depot down")}
	r := &Retainer{Client: fakeClient(t), Depot: d, Interval: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Start(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for len(d.sent()) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("Retain calls = %d, want at least 3: a failed call must not stop the loop", len(d.sent()))
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Start returned %v on cancel, want nil", err)
	}
}

func TestRetainerSendsRightAfterStartNotAfterOneInterval(t *testing.T) {
	d := &recordingRetainer{}
	r := &Retainer{Client: fakeClient(t), Depot: d, Interval: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = r.Start(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for len(d.sent()) < 1 {
		if time.Now().After(deadline) {
			t.Fatal("no Retain call within 5 s of Start with a one-hour interval")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRetainerRunsOnTheLeaderOnly(t *testing.T) {
	if !(&Retainer{}).NeedLeaderElection() {
		t.Error("NeedLeaderElection() = false: a standby would send a set from a cache it may not have synced")
	}
}
