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

package agentserver

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/spawnery/spawnery/internal/podspec"
)

type recordingDeleteClient struct {
	client.Client
	grace *int64
}

func (c *recordingDeleteClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	var o client.DeleteOptions
	o.ApplyOptions(opts)
	c.grace = o.GracePeriodSeconds
	return c.Client.Delete(ctx, obj, opts...)
}

type staticLease bool

func (l staticLease) Fresh() bool { return bool(l) }

func TestForceStopProxyDeletesManagedProxyWithOneSecondGrace(t *testing.T) {
	ctx := context.Background()

	gamePod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "lobby-a", Namespace: "ns",
		Labels: map[string]string{
			podspec.LabelManagedBy: podspec.ManagedByValue,
			podspec.LabelRole:      podspec.RoleServer,
		},
	}}
	foreignPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "other-0", Namespace: "ns",
		Labels: map[string]string{podspec.LabelRole: podspec.RoleProxy},
	}}

	base := proxyWriter(t, proxyPod("gateway-abc", nil), gamePod, foreignPod)
	rec := &recordingDeleteClient{Client: base.Client}
	w := base
	w.Client = rec
	w.Lease = staticLease(true)

	if err := w.ForceStopProxy(ctx, "ns", "gateway-abc"); err != nil {
		t.Fatalf("ForceStopProxy(managed proxy) = %v, want nil", err)
	}
	if rec.grace == nil || *rec.grace != 1 {
		t.Errorf("GracePeriodSeconds = %v, want 1", rec.grace)
	}
	var gone corev1.Pod
	if err := rec.Get(ctx, client.ObjectKey{Namespace: "ns", Name: "gateway-abc"}, &gone); !apierrors.IsNotFound(err) {
		t.Errorf("managed proxy after delete: get err = %v, want NotFound", err)
	}

	for _, name := range []string{"lobby-a", "other-0", "nobody"} {
		if err := w.ForceStopProxy(ctx, "ns", name); !errors.Is(err, ErrNoSuchProxy) {
			t.Errorf("ForceStopProxy(%q) = %v, want ErrNoSuchProxy", name, err)
		}
	}

	staleBase := proxyWriter(t, proxyPod("gateway-stale", nil))
	staleBase.Lease = staticLease(false)
	if err := staleBase.ForceStopProxy(ctx, "ns", "gateway-stale"); !errors.Is(err, ErrNotLeader) {
		t.Errorf("ForceStopProxy with stale lease = %v, want ErrNotLeader", err)
	}
	var kept corev1.Pod
	if err := staleBase.Client.Get(ctx, client.ObjectKey{Namespace: "ns", Name: "gateway-stale"}, &kept); err != nil {
		t.Errorf("proxy pod should remain when lease is stale: %v", err)
	}
}

func TestForceStopStillRefusesProxies(t *testing.T) {
	ctx := context.Background()
	w := proxyWriter(t, proxyPod("gateway-abc", nil))
	if err := w.ForceStop(ctx, "ns", "gateway-abc"); !errors.Is(err, ErrNotAServer) {
		t.Errorf("ForceStop(proxy) = %v, want ErrNotAServer", err)
	}
	var kept corev1.Pod
	if err := w.Client.Get(ctx, client.ObjectKey{Namespace: "ns", Name: "gateway-abc"}, &kept); err != nil {
		t.Errorf("proxy pod should remain after ForceStop: %v", err)
	}
}
