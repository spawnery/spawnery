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

package v1alpha1_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/testenv"
)

func ephemeralGroup(ns, name string) *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
			Type:       spawneryv1alpha1.ServerGroupEphemeral,
			Image:      "ghcr.io/spawnery/paper:1.21.4-0.1.0",
			MaxPlayers: 100,
			Scaling: &spawneryv1alpha1.ScalingSpec{
				MinReplicas: 1,
				MaxReplicas: 10,
				SpareSlots:  40,
			},
		},
	}
}

func persistentGroup(ns, name string) *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
			Type:       spawneryv1alpha1.ServerGroupPersistent,
			Image:      "ghcr.io/spawnery/paper:1.21.4-0.1.0",
			MaxPlayers: 40,
			Replicas:   ptr.To[int32](1),
			Storage: &spawneryv1alpha1.StorageSpec{
				Size:             resource.MustParse("20Gi"),
				StorageClassName: ptr.To("longhorn"),
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
		},
	}
}

func onDemandGroup(ns, name string) *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef:   spawneryv1alpha1.ObjectRef{Name: "production"},
			Type:         spawneryv1alpha1.ServerGroupOnDemand,
			Image:        "ghcr.io/spawnery/paper:1.21.4-0.1.0",
			MaxPlayers:   10,
			MaxInstances: ptr.To[int32](50),
			Storage: &spawneryv1alpha1.StorageSpec{
				Size:             resource.MustParse("2Gi"),
				StorageClassName: ptr.To("longhorn"),
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
		},
	}
}

func TestServerGroupOnDemandAccepted(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	if err := c.Create(ctx, onDemandGroup(ns, "private-servers")); err != nil {
		t.Fatalf("create on-demand group: %v", err)
	}
}

func TestServerGroupOnDemandRefusesSizingFields(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	tests := map[string]func(*spawneryv1alpha1.ServerGroup){
		"scaling": func(g *spawneryv1alpha1.ServerGroup) {
			g.Spec.Scaling = &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 2, SpareSlots: 1}
		},
		"replicas": func(g *spawneryv1alpha1.ServerGroup) {
			g.Spec.Replicas = ptr.To[int32](1)
		},
		"update": func(g *spawneryv1alpha1.ServerGroup) {
			g.Spec.Update = &spawneryv1alpha1.UpdateSpec{MaxUnavailable: 1}
		},
	}
	for field, mutate := range tests {
		t.Run(field, func(t *testing.T) {
			g := onDemandGroup(ns, "refuses-"+field)
			mutate(g)
			if err := c.Create(ctx, g); err == nil {
				t.Fatalf("spec.%s was accepted for type OnDemand", field)
			}
		})
	}
}

func TestServerGroupOnDemandRefusesChangeoverStage(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := onDemandGroup(ns, "od-stage")
	g.Spec.ChangeoverStage = 5
	err := c.Create(ctx, g)
	if err == nil || !strings.Contains(err.Error(), "spec.changeoverStage is not allowed for type OnDemand") {
		t.Fatalf("create = %v, want the changeoverStage refusal", err)
	}
}

func TestServerGroupOnDemandRequiresStorageAndCeiling(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	noStorage := onDemandGroup(ns, "no-storage")
	noStorage.Spec.Storage = nil
	if err := c.Create(ctx, noStorage); err == nil {
		t.Fatal("an on-demand group without spec.storage was accepted")
	}

	noCeiling := onDemandGroup(ns, "no-ceiling")
	noCeiling.Spec.MaxInstances = nil
	if err := c.Create(ctx, noCeiling); err == nil {
		t.Fatal("an on-demand group without spec.maxInstances was accepted")
	}
}

func TestMaxInstancesIsOnDemandOnly(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := ephemeralGroup(ns, "lobby-with-ceiling")
	g.Spec.MaxInstances = ptr.To[int32](5)
	if err := c.Create(ctx, g); err == nil {
		t.Fatal("spec.maxInstances was accepted on an ephemeral group")
	}
}

func TestMaxInstancesZeroIsLegalAndNegativeIsNot(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	closed := onDemandGroup(ns, "closed")
	closed.Spec.MaxInstances = ptr.To[int32](0)
	if err := c.Create(ctx, closed); err != nil {
		t.Fatalf("maxInstances: 0 was refused, so a group cannot be closed without deleting it: %v", err)
	}

	negative := onDemandGroup(ns, "negative")
	negative.Spec.MaxInstances = ptr.To[int32](-1)
	if err := c.Create(ctx, negative); err == nil {
		t.Fatal("maxInstances: -1 was accepted")
	}
}

func persistentGroupNoStorageClass(ns, name string) *spawneryv1alpha1.ServerGroup {
	return &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef: spawneryv1alpha1.ObjectRef{Name: "production"},
			Type:       spawneryv1alpha1.ServerGroupPersistent,
			Image:      "ghcr.io/spawnery/paper:1.21.4-0.1.0",
			MaxPlayers: 40,
			Replicas:   ptr.To[int32](1),
			Storage: &spawneryv1alpha1.StorageSpec{
				Size:        resource.MustParse("20Gi"),
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
		},
	}
}

func TestServerGroupEphemeralAccepted(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	if err := c.Create(ctx, ephemeralGroup(ns, "lobby")); err != nil {
		t.Fatalf("create ephemeral group: %v", err)
	}
}

func TestServerGroupPersistentAccepted(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	if err := c.Create(ctx, persistentGroup(ns, "survival")); err != nil {
		t.Fatalf("create persistent group: %v", err)
	}
}

func TestServerGroupCELRejections(t *testing.T) {
	c, ctx := testenv.Client(t)

	cases := []struct {
		name   string
		mutate func(*spawneryv1alpha1.ServerGroup)
		base   func(ns, name string) *spawneryv1alpha1.ServerGroup
	}{
		{
			name: "ephemeral with storage",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Storage = &spawneryv1alpha1.StorageSpec{Size: resource.MustParse("1Gi")}
			},
		},
		{
			name: "ephemeral with replicas",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Replicas = ptr.To[int32](3)
			},
		},
		{
			name: "persistent with scaling",
			base: persistentGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Scaling = &spawneryv1alpha1.ScalingSpec{MinReplicas: 1, MaxReplicas: 2, SpareSlots: 10}
			},
		},
		{
			name: "persistent without storage",
			base: persistentGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Storage = nil
			},
		},
		{
			// Accepted, such a group would run zero servers for good.
			name: "persistent without replicas",
			base: persistentGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Replicas = nil
			},
		},
		{
			name: "ephemeral without scaling",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Scaling = nil
			},
		},
		{
			name: "scaling minReplicas exceeds maxReplicas",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Scaling = &spawneryv1alpha1.ScalingSpec{MinReplicas: 5, MaxReplicas: 2}
			},
		},
		{
			name: "minAvailable equal to maxReplicas",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Update = &spawneryv1alpha1.UpdateSpec{MinAvailable: ptr.To[int32](10)}
			},
		},
		{
			name: "minAvailable zero",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Update = &spawneryv1alpha1.UpdateSpec{MinAvailable: ptr.To[int32](0)}
			},
		},
		{
			name: "WhenEmpty with maxStaleSeconds",
			base: ephemeralGroup,
			mutate: func(g *spawneryv1alpha1.ServerGroup) {
				g.Spec.Update = &spawneryv1alpha1.UpdateSpec{
					Strategy: spawneryv1alpha1.UpdateWhenEmpty, MaxStaleSeconds: 60,
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns := testenv.Namespace(t, ctx, c)
			g := tc.base(ns, "group")
			tc.mutate(g)
			if err := c.Create(ctx, g); err == nil {
				t.Fatalf("create succeeded, want CEL rejection")
			}
		})
	}
}

func TestServerGroupAcceptsAFloorAndWhenEmpty(t *testing.T) {
	c, ctx := testenv.Client(t)
	for _, tc := range []struct {
		name   string
		update *spawneryv1alpha1.UpdateSpec
	}{
		{"a floor one below the ceiling", &spawneryv1alpha1.UpdateSpec{MinAvailable: ptr.To[int32](9)}},
		{"WhenEmpty", &spawneryv1alpha1.UpdateSpec{Strategy: spawneryv1alpha1.UpdateWhenEmpty}},
		{"WhenEmpty with a floor", &spawneryv1alpha1.UpdateSpec{
			Strategy: spawneryv1alpha1.UpdateWhenEmpty, MinAvailable: ptr.To[int32](2),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ns := testenv.Namespace(t, ctx, c)
			g := ephemeralGroup(ns, "group")
			g.Spec.Update = tc.update
			if err := c.Create(ctx, g); err != nil {
				t.Fatalf("create: %v", err)
			}
			if g.Spec.Update.Strategy == "" {
				t.Errorf("strategy was not defaulted")
			}
		})
	}
}

func TestServerGroupImmutableFields(t *testing.T) {
	c, ctx := testenv.Client(t)

	t.Run("type is immutable", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := ephemeralGroup(ns, "lobby")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Type = spawneryv1alpha1.ServerGroupPersistent
		g.Spec.Scaling = nil
		g.Spec.Storage = &spawneryv1alpha1.StorageSpec{Size: resource.MustParse("1Gi")}
		if err := c.Update(ctx, g); err == nil {
			t.Fatal("update changed spec.type, want rejection")
		}
	})

	t.Run("storageClassName is immutable", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroup(ns, "survival")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.StorageClassName = ptr.To("ceph")
		if err := c.Update(ctx, g); err == nil {
			t.Fatal("update changed storageClassName, want rejection")
		}
	})

	t.Run("storage size may grow", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroup(ns, "survival")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.Size = resource.MustParse("30Gi")
		if err := c.Update(ctx, g); err != nil {
			t.Fatalf("growing storage.size rejected: %v", err)
		}
	})

	t.Run("storage size may be lowered", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroup(ns, "survival")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.Size = resource.MustParse("10Gi")
		if err := c.Update(ctx, g); err != nil {
			t.Fatalf("lowering storage.size rejected: %v", err)
		}
	})

	t.Run("an on-demand storage size may be lowered", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := onDemandGroup(ns, "private-servers")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.Size = resource.MustParse("1Gi")
		if err := c.Update(ctx, g); err != nil {
			t.Fatalf("lowering storage.size rejected: %v", err)
		}
	})

	t.Run("storage annotations round-trip", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroup(ns, "survival")
		g.Spec.Storage.Annotations = map[string]string{"resize.topolvm.io/storage_limit": "20Gi"}
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		var got spawneryv1alpha1.ServerGroup
		if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
			t.Fatalf("get: %v", err)
		}
		if v := got.Spec.Storage.Annotations["resize.topolvm.io/storage_limit"]; v != "20Gi" {
			t.Fatalf("annotations = %v, want the limit kept", got.Spec.Storage.Annotations)
		}
	})

	t.Run("annotation keys must be valid annotation keys", func(t *testing.T) {
		long := strings.Repeat("a", 64)
		for name, key := range map[string]string{
			"space":                "bad key",
			"empty name":           "example.com/",
			"name too long":        long,
			"underscore in prefix": "ex_ample.com/key",
		} {
			ns := testenv.Namespace(t, ctx, c)
			g := persistentGroup(ns, "survival")
			g.Spec.Storage.Annotations = map[string]string{key: "x"}
			if err := c.Create(ctx, g); err == nil {
				t.Errorf("%s: key %q accepted, want rejection", name, key)
			}
		}
	})

	t.Run("annotations are capped", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroup(ns, "survival")
		g.Spec.Storage.Annotations = map[string]string{}
		for i := range 65 {
			g.Spec.Storage.Annotations[fmt.Sprintf("key-%d", i)] = "x"
		}
		if err := c.Create(ctx, g); err == nil {
			t.Fatal("65 annotations accepted, want rejection")
		}
	})

	t.Run("accessModes is immutable", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroup(ns, "survival")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
		if err := c.Update(ctx, g); err == nil {
			t.Fatal("update changed accessModes, want rejection")
		}
	})

	t.Run("storageClassName unset may still grow storage.size", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroupNoStorageClass(ns, "survival")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.Size = resource.MustParse("30Gi")
		if err := c.Update(ctx, g); err != nil {
			t.Fatalf("growing storage.size rejected: %v", err)
		}
	})

	t.Run("storageClassName may not be set after creation without one", func(t *testing.T) {
		ns := testenv.Namespace(t, ctx, c)
		g := persistentGroupNoStorageClass(ns, "survival")
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("create: %v", err)
		}
		g.Spec.Storage.StorageClassName = ptr.To("longhorn")
		if err := c.Update(ctx, g); err == nil {
			t.Fatal("update set storageClassName, want rejection")
		}
	})
}

const playableSlotsRule = "spec.playableSlots must be between 1 and spec.maxPlayers"

func TestPlayableSlotsIsBoundedByMaxPlayers(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, tc := range map[string]struct {
		playable *int32
		ok       bool
	}{
		"absent":              {nil, true},
		"one":                 {ptr.To[int32](1), true},
		"equal to maxPlayers": {ptr.To[int32](100), true},
		"zero":                {ptr.To[int32](0), false},
		"above maxPlayers":    {ptr.To[int32](101), false},
	} {
		t.Run(name, func(t *testing.T) {
			g := ephemeralGroup(ns, "playable-"+strings.ToLower(strings.ReplaceAll(name, " ", "-")))
			g.Spec.PlayableSlots = tc.playable
			err := c.Create(ctx, g)
			if tc.ok && err != nil {
				t.Fatalf("playableSlots %v was refused: %v", tc.playable, err)
			}
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), playableSlotsRule)) {
				t.Fatalf("playableSlots %v: err = %v, want the playableSlots rule", ptr.Deref(tc.playable, -1), err)
			}
		})
	}
}

func TestLoweringMaxPlayersBelowPlayableSlotsIsRefused(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := ephemeralGroup(ns, "duels")
	g.Spec.PlayableSlots = ptr.To[int32](12)
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	g.Spec.MaxPlayers = 10
	if err := c.Update(ctx, g); err == nil || !strings.Contains(err.Error(), playableSlotsRule) {
		t.Fatalf("maxPlayers 10 below playableSlots 12: err = %v, want the playableSlots rule", err)
	}
}

func TestPlayableSlotsIsAllowedOnEveryType(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	p := persistentGroup(ns, "persistent-playable")
	p.Spec.PlayableSlots = ptr.To[int32](10)
	if err := c.Create(ctx, p); err != nil {
		t.Fatalf("persistent: %v", err)
	}
	o := onDemandGroup(ns, "ondemand-playable")
	o.Spec.PlayableSlots = ptr.To[int32](5)
	if err := c.Create(ctx, o); err != nil {
		t.Fatalf("on-demand: %v", err)
	}
}

func TestServerGroupStorageKeepAccepted(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	keep := []string{"world", "plugins/ExampleGame/state", "world/level.dat*", "a?"}

	od := onDemandGroup(ns, "keeps-on-demand")
	od.Spec.Storage.Keep = keep
	if err := c.Create(ctx, od); err != nil {
		t.Fatalf("create on-demand group with keep: %v", err)
	}
	p := persistentGroup(ns, "keeps-persistent")
	p.Spec.Storage.Keep = keep
	if err := c.Create(ctx, p); err != nil {
		t.Fatalf("create persistent group with keep: %v", err)
	}
}

func TestServerGroupStorageKeepRefusesBadEntries(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	tests := map[string][]string{
		"absolute":       {"/x"},
		"parent segment": {"a/../b"},
		"dot segment":    {"a/./b"},
		"empty segment":  {"a//b"},
		"trailing slash": {"a/"},
		"bracket":        {"a[b"},
		"closing":        {"a]b"},
		"backslash":      {`a\b`},
		"too long":       {strings.Repeat("a", 257)},
		"newline":        {"a\nb"},
		"carriage":       {"a\rb"},
		"one bad entry":  {"world", "a//b"},
	}
	for name, keep := range tests {
		t.Run(name, func(t *testing.T) {
			g := onDemandGroup(ns, "keep-"+strings.ReplaceAll(name, " ", "-"))
			g.Spec.Storage.Keep = keep
			err := c.Create(ctx, g)
			if err == nil {
				t.Fatalf("keep %q was accepted", keep)
			}
			if name != "too long" && !strings.Contains(err.Error(), "a keep entry is a relative path") {
				t.Errorf("err = %v, want the keep entry message", err)
			}
		})
	}
}

// keep is omitempty, so an empty list cannot be sent through the typed client.
func TestServerGroupStorageKeepRefusesAnEmptyList(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(onDemandGroup(ns, "keeps-nothing"))
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: raw}
	u.SetGroupVersionKind(spawneryv1alpha1.GroupVersion.WithKind("ServerGroup"))
	if err := unstructured.SetNestedSlice(u.Object, []any{}, "spec", "storage", "keep"); err != nil {
		t.Fatal(err)
	}
	err = c.Create(ctx, u)
	if err == nil {
		t.Fatal("an empty keep list was accepted")
	}
	if !strings.Contains(err.Error(), "spec.storage.keep") {
		t.Errorf("err = %v, want it to name spec.storage.keep", err)
	}
}

func TestJoinPermissionModeDefaultsToRequired(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := ephemeralGroup(ns, "vip")
	g.Spec.JoinPermission = &spawneryv1alpha1.JoinPermission{}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Spec.JoinPermission == nil || got.Spec.JoinPermission.Mode != spawneryv1alpha1.JoinPermissionRequired {
		t.Errorf("joinPermission = %+v, want mode Required", got.Spec.JoinPermission)
	}
}

func TestJoinPermissionRefusesABadNodeOrMode(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	for i, jp := range []spawneryv1alpha1.JoinPermission{
		{Node: "Network.VIP"},
		{Node: "network vip"},
		{Node: strings.Repeat("a", 129)},
		{Mode: "Sometimes"},
	} {
		g := ephemeralGroup(ns, fmt.Sprintf("bad-%d", i))
		g.Spec.JoinPermission = &jp
		err := c.Create(ctx, g)
		if err == nil {
			t.Errorf("%+v was accepted", jp)
			continue
		}
		if !strings.Contains(err.Error(), "spec.joinPermission") {
			t.Errorf("err = %v, want it to name spec.joinPermission", err)
		}
	}
}

func TestJoinPermissionIsAllowedOnEveryType(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	p := persistentGroup(ns, "persistent-join")
	p.Spec.JoinPermission = &spawneryv1alpha1.JoinPermission{Node: "network.build"}
	if err := c.Create(ctx, p); err != nil {
		t.Fatalf("persistent: %v", err)
	}
	o := onDemandGroup(ns, "ondemand-join")
	o.Spec.JoinPermission = &spawneryv1alpha1.JoinPermission{Mode: spawneryv1alpha1.JoinPermissionDenyOnly}
	if err := c.Create(ctx, o); err != nil {
		t.Fatalf("on-demand: %v", err)
	}
}

// Zero is a pin and absent is none; omitempty on a plain int32 would lose the difference.
func TestAPinToZeroSurvivesTheStatusWrite(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := ephemeralGroup(ns, "lobby")
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	until := metav1.NewTime(time.Now().Add(time.Hour).Truncate(time.Second))
	g.Status.PinnedReplicas = ptr.To[int32](0)
	g.Status.PinnedUntil = &until
	if err := c.Status().Update(ctx, g); err != nil {
		t.Fatalf("status update: %v", err)
	}
	got := &spawneryv1alpha1.ServerGroup{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), got); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status.PinnedReplicas == nil || *got.Status.PinnedReplicas != 0 {
		t.Errorf("pinnedReplicas = %v, want a present 0", got.Status.PinnedReplicas)
	}
	if got.Status.PinnedUntil == nil || !got.Status.PinnedUntil.Time.Equal(until.Time) {
		t.Errorf("pinnedUntil = %v, want %v", got.Status.PinnedUntil, until)
	}
}

func TestServerGroupStorageReplaceAccepted(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := onDemandGroup(ns, "replaces-on-demand")
	g.Spec.Storage.Keep = []string{"world"}
	g.Spec.Storage.Replace = []string{"worlds/templates", "worlds/arena-*"}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create on-demand group with replace: %v", err)
	}
}

func TestServerGroupStorageReplaceRefusals(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	tests := map[string]struct {
		keep, replace []string
		msg           string
	}{
		"without keep":   {nil, []string{"worlds/templates"}, "spec.storage.replace needs spec.storage.keep"},
		"in both lists":  {[]string{"world"}, []string{"world"}, "a path cannot be in both"},
		"absolute":       {[]string{"world"}, []string{"/x"}, "a replace entry is a relative path"},
		"parent segment": {[]string{"world"}, []string{"a/../b"}, "a replace entry is a relative path"},
		"empty segment":  {[]string{"world"}, []string{"a//b"}, "a replace entry is a relative path"},
		"bracket":        {[]string{"world"}, []string{"a[b"}, "a replace entry is a relative path"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			g := onDemandGroup(ns, "replace-"+strings.ReplaceAll(name, " ", "-"))
			g.Spec.Storage.Keep = tc.keep
			g.Spec.Storage.Replace = tc.replace
			err := c.Create(ctx, g)
			if err == nil {
				t.Fatalf("keep %q, replace %q was accepted", tc.keep, tc.replace)
			}
			if !strings.Contains(err.Error(), tc.msg) {
				t.Errorf("err = %v, want %q", err, tc.msg)
			}
		})
	}
}

func TestObjectStoreBackendNeedsAWorldKeepingTypeAndKeep(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	const msg = "storage.backend ObjectStore needs type OnDemand or Persistent, and storage.keep"

	p := persistentGroup(ns, "object-store-persistent")
	p.Spec.Storage.Backend = spawneryv1alpha1.StorageBackendObjectStore
	if err := c.Create(ctx, p); err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("persistent group without keep: err = %v, want %q", err, msg)
	}
	p.Spec.Storage.Keep = []string{"world"}
	if err := c.Create(ctx, p); err != nil {
		t.Fatalf("persistent group with keep: %v", err)
	}

	o := onDemandGroup(ns, "object-store-no-keep")
	o.Spec.Storage.Backend = spawneryv1alpha1.StorageBackendObjectStore
	if err := c.Create(ctx, o); err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("on-demand group without keep: err = %v, want %q", err, msg)
	}

	o.Spec.Storage.Keep = []string{"world"}
	if err := c.Create(ctx, o); err != nil {
		t.Fatalf("on-demand group with keep: %v", err)
	}
}

func TestPersistentBackendIsImmutable(t *testing.T) {
	c, ctx := testenv.Client(t)
	const msg = "storage.backend is immutable for type Persistent"

	cases := []struct {
		name    string
		from    spawneryv1alpha1.StorageBackend
		to      spawneryv1alpha1.StorageBackend
		other   bool
		wantErr bool
	}{
		{name: "Claim to ObjectStore", from: spawneryv1alpha1.StorageBackendClaim, to: spawneryv1alpha1.StorageBackendObjectStore, wantErr: true},
		{name: "ObjectStore to Claim", from: spawneryv1alpha1.StorageBackendObjectStore, to: spawneryv1alpha1.StorageBackendClaim, wantErr: true},
		{name: "absent to ObjectStore", to: spawneryv1alpha1.StorageBackendObjectStore, wantErr: true},
		{name: "absent to Claim", to: spawneryv1alpha1.StorageBackendClaim},
		{name: "ObjectStore, other field changed", from: spawneryv1alpha1.StorageBackendObjectStore, to: spawneryv1alpha1.StorageBackendObjectStore, other: true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns := testenv.Namespace(t, ctx, c)
			g := persistentGroup(ns, fmt.Sprintf("immutable-%d", i))
			g.Spec.Storage.Backend = tc.from
			g.Spec.Storage.Keep = []string{"world"}
			if err := c.Create(ctx, g); err != nil {
				t.Fatalf("create: %v", err)
			}
			g.Spec.Storage.Backend = tc.to
			if tc.other {
				g.Spec.MaxPlayers++
			}
			err := c.Update(ctx, g)
			switch {
			case tc.wantErr && (err == nil || !strings.Contains(err.Error(), msg)):
				t.Fatalf("err = %v, want %q", err, msg)
			case !tc.wantErr && err != nil:
				t.Fatalf("update: %v", err)
			}
		})
	}
}

func TestTheBackendMayChangeBothWays(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	o := onDemandGroup(ns, "switches-backend")
	o.Spec.Storage.Keep = []string{"world"}
	if err := c.Create(ctx, o); err != nil {
		t.Fatalf("create: %v", err)
	}
	for _, b := range []spawneryv1alpha1.StorageBackend{
		spawneryv1alpha1.StorageBackendObjectStore,
		spawneryv1alpha1.StorageBackendClaim,
	} {
		o.Spec.Storage.Backend = b
		if err := c.Update(ctx, o); err != nil {
			t.Fatalf("switching to %s: %v", b, err)
		}
	}
}

func objectStoreGroup(ns, name string) *spawneryv1alpha1.ServerGroup {
	g := onDemandGroup(ns, name)
	g.Spec.Storage.Backend = spawneryv1alpha1.StorageBackendObjectStore
	g.Spec.Storage.Keep = []string{"world"}
	return g
}

func TestRetentionNeedsTheObjectStore(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	const msg = "spec.storage.retention needs spec.storage.backend ObjectStore"

	o := onDemandGroup(ns, "retention-on-claims")
	o.Spec.Storage.Keep = []string{"world"}
	o.Spec.Storage.Retention = &spawneryv1alpha1.RetentionSpec{Last: 3}
	if err := c.Create(ctx, o); err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("retention on claims: err = %v, want %q", err, msg)
	}

	g := objectStoreGroup(ns, "retention-in-the-store")
	g.Spec.Storage.Retention = &spawneryv1alpha1.RetentionSpec{Last: 12, Hourly: 24, Daily: 7, Weekly: 4, Monthly: 3}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("retention in the object store: %v", err)
	}
	g.Spec.Storage.Backend = spawneryv1alpha1.StorageBackendClaim
	if err := c.Update(ctx, g); err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("switching back to Claim with retention set: err = %v, want %q", err, msg)
	}
}

func TestRetentionRefusesANegativeCount(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := objectStoreGroup(ns, "negative-retention")
	g.Spec.Storage.Retention = &spawneryv1alpha1.RetentionSpec{Daily: -1}
	if err := c.Create(ctx, g); err == nil || !strings.Contains(err.Error(), "should be greater than or equal to 0") {
		t.Fatalf("daily -1: err = %v, want a minimum of 0", err)
	}
}

func TestRetentionOptionsDefaultToZero(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := objectStoreGroup(ns, "sparse-retention")
	g.Spec.Storage.Retention = &spawneryv1alpha1.RetentionSpec{Daily: 7}
	if err := c.Create(ctx, g); err != nil {
		t.Fatal(err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Storage.Retention == nil || *got.Spec.Storage.Retention != (spawneryv1alpha1.RetentionSpec{Daily: 7}) {
		t.Fatalf("retention = %+v, want daily 7 and every other option 0", got.Spec.Storage.Retention)
	}
}

func TestRetentionRefusesAMaxAgeOfZero(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := objectStoreGroup(ns, "zero-max-age")
	g.Spec.Storage.Retention = &spawneryv1alpha1.RetentionSpec{Last: 3, MaxAgeDays: 30}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("maxAgeDays 30: %v", err)
	}
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"storage":{"retention":{"maxAgeDays":0}}}}`))
	if err := c.Patch(ctx, g, patch); err == nil || !strings.Contains(err.Error(), "should be greater than or equal to 1") {
		t.Fatalf("maxAgeDays 0: err = %v, want a minimum of 1", err)
	}
}

func TestRetentionRefusesAMaxAgeBeyondAHundredYears(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	g := objectStoreGroup(ns, "huge-max-age")
	g.Spec.Storage.Retention = &spawneryv1alpha1.RetentionSpec{Last: 3, MaxAgeDays: 36500}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("maxAgeDays 36500: %v", err)
	}
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"storage":{"retention":{"maxAgeDays":999999}}}}`))
	if err := c.Patch(ctx, g, patch); err == nil || !strings.Contains(err.Error(), "should be less than or equal to 36500") {
		t.Fatalf("maxAgeDays 999999: err = %v, want a maximum of 36500", err)
	}
}

func TestMemberResourcesIsOnDemandOnly(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	block := &spawneryv1alpha1.MemberResourcesSpec{
		Max: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("16Gi")},
	}

	eph := ephemeralGroup(ns, "lobby-with-member-resources")
	eph.Spec.MemberResources = block.DeepCopy()
	err := c.Create(ctx, eph)
	if err == nil || !strings.Contains(err.Error(), "only allowed for type OnDemand") {
		t.Fatalf("spec.memberResources on an ephemeral group: err = %v, want 'only allowed for type OnDemand'", err)
	}

	od := onDemandGroup(ns, "worlds")
	od.Spec.MemberResources = block.DeepCopy()
	if err := c.Create(ctx, od); err != nil {
		t.Fatalf("memberResources on an on-demand group was refused: %v", err)
	}
	got := &spawneryv1alpha1.ServerGroup{}
	if err := c.Get(ctx, types.NamespacedName{Name: "worlds", Namespace: ns}, got); err != nil {
		t.Fatalf("get group: %v", err)
	}
	if got.Spec.MemberResources == nil || got.Spec.MemberResources.NonHeap == nil {
		t.Fatalf("nonHeap was not defaulted: %+v", got.Spec.MemberResources)
	}
	if want := resource.MustParse("2Gi"); got.Spec.MemberResources.NonHeap.Cmp(want) != 0 {
		t.Errorf("nonHeap = %s, want 2Gi", got.Spec.MemberResources.NonHeap)
	}
}

func TestMemberResourcesNeedsAMemoryCeilingAboveNonHeap(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	cases := []struct {
		name    string
		block   spawneryv1alpha1.MemberResourcesSpec
		wantErr string
	}{
		{
			name: "no memory ceiling",
			block: spawneryv1alpha1.MemberResourcesSpec{
				Max: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8")},
			},
			wantErr: "max.memory is required",
		},
		{
			name: "ceiling equal to nonHeap",
			block: spawneryv1alpha1.MemberResourcesSpec{
				Max:     corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
				NonHeap: ptr.To(resource.MustParse("2Gi")),
			},
			wantErr: "must be above nonHeap",
		},
		{
			name: "ceiling above nonHeap",
			block: spawneryv1alpha1.MemberResourcesSpec{
				Max:     corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("3Gi")},
				NonHeap: ptr.To(resource.MustParse("2Gi")),
			},
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := onDemandGroup(ns, fmt.Sprintf("worlds-%d", i))
			g.Spec.MemberResources = tc.block.DeepCopy()
			err := c.Create(ctx, g)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("create: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestPersistentUpdateTakesOnlyStrategy(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	tests := []struct {
		name    string
		group   func(ns, name string) *spawneryv1alpha1.ServerGroup
		update  *spawneryv1alpha1.UpdateSpec
		wantErr string
	}{
		{"WhenEmpty", persistentGroup, &spawneryv1alpha1.UpdateSpec{Strategy: spawneryv1alpha1.UpdateWhenEmpty}, ""},
		{"RollingUpdate", persistentGroup, &spawneryv1alpha1.UpdateSpec{Strategy: spawneryv1alpha1.UpdateRollingUpdate}, ""},
		{"empty update", persistentGroup, &spawneryv1alpha1.UpdateSpec{}, ""},
		{"maxUnavailable 2", persistentGroup, &spawneryv1alpha1.UpdateSpec{Strategy: spawneryv1alpha1.UpdateWhenEmpty, MaxUnavailable: 2}, "maxUnavailable must be 1 for type Persistent"},
		{"maxStaleSeconds", persistentGroup, &spawneryv1alpha1.UpdateSpec{MaxStaleSeconds: 60}, "maxStaleSeconds must be 0 for type Persistent"},
		{"minAvailable", persistentGroup, &spawneryv1alpha1.UpdateSpec{Strategy: spawneryv1alpha1.UpdateWhenEmpty, MinAvailable: ptr.To[int32](1)}, "minAvailable is not allowed for type Persistent"},
		{"on-demand", onDemandGroup, &spawneryv1alpha1.UpdateSpec{Strategy: spawneryv1alpha1.UpdateWhenEmpty}, "spec.update is not allowed for type OnDemand"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := tt.group(ns, fmt.Sprintf("update-%d", i))
			g.Spec.Update = tt.update
			err := c.Create(ctx, g)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("create: got %v, want error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			var got spawneryv1alpha1.ServerGroup
			if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
				t.Fatalf("get: %v", err)
			}
			if tt.name == "WhenEmpty" && (got.Spec.Update == nil || got.Spec.Update.MaxUnavailable != 1) {
				t.Fatalf("maxUnavailable not defaulted to 1: %+v", got.Spec.Update)
			}
		})
	}
}

func TestRoutingIsRefusedOnAnOnDemandGroup(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := onDemandGroup(ns, "od-routing")
	g.Spec.Routing = &spawneryv1alpha1.ServerRoutingSpec{Strategy: spawneryv1alpha1.RoutingFill}
	err := c.Create(ctx, g)
	if err == nil || !strings.Contains(err.Error(), "spec.routing is not allowed for type OnDemand") {
		t.Fatalf("create = %v, want the routing refusal", err)
	}
}

func TestRoutingFillIsAcceptedOnAnEphemeralGroup(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := ephemeralGroup(ns, "fill")
	g.Spec.Routing = &spawneryv1alpha1.ServerRoutingSpec{Strategy: spawneryv1alpha1.RoutingFill}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatal(err)
	}
	if got.RoutingStrategy() != spawneryv1alpha1.RoutingFill {
		t.Fatalf("strategy = %q, want Fill", got.RoutingStrategy())
	}

	bad := ephemeralGroup(ns, "pack")
	bad.Spec.Routing = &spawneryv1alpha1.ServerRoutingSpec{Strategy: "Pack"}
	if err := c.Create(ctx, bad); err == nil {
		t.Fatal("strategy Pack was accepted")
	}
}

func TestRoutingDefaultsToSpread(t *testing.T) {
	g := &spawneryv1alpha1.ServerGroup{}
	if g.RoutingStrategy() != spawneryv1alpha1.RoutingSpread {
		t.Fatalf("nil routing = %q, want Spread", g.RoutingStrategy())
	}
}

func matchesSpec() *spawneryv1alpha1.MatchesSpec {
	return &spawneryv1alpha1.MatchesSpec{
		PerServer:   8,
		MinFreeHeap: ptr.To(resource.MustParse("512Mi")),
		Games: []spawneryv1alpha1.GameSpec{
			{Name: "skyduel", MaxPlayers: 12},
			{Name: "tower", MaxPlayers: 16, MaxMatches: ptr.To[int32](20)},
		},
	}
}

func matchesGroup(ns, name string) *spawneryv1alpha1.ServerGroup {
	g := ephemeralGroup(ns, name)
	g.Spec.MaxPlayers = 120
	g.Spec.Scaling.SpareSlots = 20
	g.Spec.Matches = matchesSpec()
	return g
}

func TestMatchesAreAcceptedOnAnEphemeralGroup(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := matchesGroup(ns, "minigames")
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatal(err)
	}
	if !got.HostsMatches() {
		t.Fatal("HostsMatches() = false on an ephemeral group with spec.matches")
	}
	for _, game := range got.Spec.Matches.Games {
		if ptr.Deref(game.MaxSeconds, -1) != 3600 {
			t.Fatalf("%s: maxSeconds = %v, want the default 3600", game.Name, ptr.Deref(game.MaxSeconds, -1))
		}
	}

	endless := matchesGroup(ns, "endless")
	endless.Spec.Matches.Games[0].MaxSeconds = ptr.To[int32](0)
	if err := c.Create(ctx, endless); err != nil {
		t.Fatalf("create with maxSeconds 0: %v", err)
	}
	if got := endless.Spec.Matches.Games[0].LifetimeSeconds(); got != 0 {
		t.Fatalf("lifetime with maxSeconds 0 = %d, want 0", got)
	}
}

func TestMatchesAreRefusedOutsideEphemeral(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, g := range map[string]*spawneryv1alpha1.ServerGroup{
		"Persistent": persistentGroup(ns, "persistent-matches"),
		"OnDemand":   onDemandGroup(ns, "ondemand-matches"),
	} {
		t.Run(name, func(t *testing.T) {
			g.Spec.Matches = matchesSpec()
			g.Spec.Matches.Games = []spawneryv1alpha1.GameSpec{{Name: "skyduel", MaxPlayers: 2}}
			err := c.Create(ctx, g)
			if err == nil || !strings.Contains(err.Error(), "spec.matches is only allowed for type Ephemeral") {
				t.Fatalf("create = %v, want the matches type rule", err)
			}
		})
	}
}

func TestMatchesRefusePlayableSlots(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	const rule = "spec.playableSlots and spec.enforcePlayableSlots are not allowed with spec.matches: a match's seats are its game's maxPlayers"

	playable := matchesGroup(ns, "matches-playable")
	playable.Spec.PlayableSlots = ptr.To[int32](100)
	if err := c.Create(ctx, playable); err == nil || !strings.Contains(err.Error(), rule) {
		t.Fatalf("playableSlots: create = %v, want the matches rule", err)
	}

	enforced := matchesGroup(ns, "matches-enforced")
	enforced.Spec.EnforcePlayableSlots = true
	if err := c.Create(ctx, enforced); err == nil || !strings.Contains(err.Error(), rule) {
		t.Fatalf("enforcePlayableSlots: create = %v, want the matches rule", err)
	}

	// A typed client drops a false behind omitempty; a manifest spells it out.
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(matchesGroup(ns, "matches-unenforced"))
	if err != nil {
		t.Fatal(err)
	}
	unenforced := &unstructured.Unstructured{Object: m}
	unenforced.SetGroupVersionKind(spawneryv1alpha1.GroupVersion.WithKind("ServerGroup"))
	if err := unstructured.SetNestedField(unenforced.Object, false, "spec", "enforcePlayableSlots"); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, unenforced); err != nil {
		t.Fatalf("enforcePlayableSlots false was refused: %v", err)
	}
}

func TestAGameNameMustBeAShortDNSLabel(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, tc := range map[string]struct {
		game string
		ok   bool
	}{
		"forty":      {strings.Repeat("a", 40), true},
		"forty-one":  {strings.Repeat("a", 41), false},
		"underscore": {"Sky_Duel", false},
		"hyphen-end": {"skyduel-", false},
	} {
		t.Run(name, func(t *testing.T) {
			g := matchesGroup(ns, "game-"+name)
			g.Spec.Matches.Games[0].Name = tc.game
			err := c.Create(ctx, g)
			if tc.ok && err != nil {
				t.Fatalf("game %q was refused: %v", tc.game, err)
			}
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), "spec.matches.games[0].name")) {
				t.Fatalf("game %q: err = %v, want a refusal of the name", tc.game, err)
			}
		})
	}
}

func TestSwitchSkipPluginsAreValidated(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	sixtyFive := make([]string, 65)
	for i := range sixtyFive {
		sixtyFive[i] = fmt.Sprintf("Plugin%d", i)
	}
	for name, tc := range map[string]struct {
		plugins []string
		ok      bool
	}{
		"one":        {[]string{"LuckPerms"}, true},
		"punctuated": {[]string{"Via-Version_2.0"}, true},
		"space":      {[]string{"Luck Perms"}, false},
		"comma":      {[]string{"LuckPerms,ViaVersion"}, false},
		"empty-name": {[]string{""}, false},
		"too-long":   {[]string{strings.Repeat("a", 65)}, false},
		"duplicate":  {[]string{"LuckPerms", "LuckPerms"}, false},
		"sixty-four": {sixtyFive[:64], true},
		"sixty-five": {sixtyFive, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := matchesGroup(ns, "skip-"+name)
			g.Spec.Matches.SwitchSkipPlugins = tc.plugins
			err := c.Create(ctx, g)
			if tc.ok && err != nil {
				t.Fatalf("%q was refused: %v", tc.plugins, err)
			}
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), "switchSkipPlugins")) {
				t.Fatalf("%q: err = %v, want a refusal of spec.matches.switchSkipPlugins", tc.plugins, err)
			}
		})
	}
}

func TestTwoGamesOfOneNameAreRefused(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := matchesGroup(ns, "twice")
	g.Spec.Matches.Games[1].Name = g.Spec.Matches.Games[0].Name
	err := c.Create(ctx, g)
	if err == nil || !strings.Contains(err.Error(), "Duplicate value") {
		t.Fatalf("create = %v, want a duplicate refusal", err)
	}
}

func TestAGameCannotSeatMoreThanItsServer(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)
	const rule = "a game's maxPlayers must not exceed spec.maxPlayers"

	full := matchesGroup(ns, "full")
	full.Spec.Matches.Games[1].MaxPlayers = full.Spec.MaxPlayers
	if err := c.Create(ctx, full); err != nil {
		t.Fatalf("a game of exactly spec.maxPlayers was refused: %v", err)
	}

	over := matchesGroup(ns, "over")
	over.Spec.Matches.Games[1].MaxPlayers = over.Spec.MaxPlayers + 1
	if err := c.Create(ctx, over); err == nil || !strings.Contains(err.Error(), rule) {
		t.Fatalf("create = %v, want the seat rule", err)
	}

	full.Spec.MaxPlayers--
	if err := c.Update(ctx, full); err == nil || !strings.Contains(err.Error(), rule) {
		t.Fatalf("lowering maxPlayers below a game's: err = %v, want the seat rule", err)
	}
}

func TestMatchesBounds(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	games := func(n int) []spawneryv1alpha1.GameSpec {
		out := make([]spawneryv1alpha1.GameSpec, n)
		for i := range out {
			out[i] = spawneryv1alpha1.GameSpec{Name: fmt.Sprintf("game-%d", i), MaxPlayers: 2}
		}
		return out
	}

	// refused names the field the refusal must be about; empty, the group is
	// accepted.
	for name, tc := range map[string]struct {
		edit    func(*spawneryv1alpha1.MatchesSpec)
		refused string
	}{
		"per-server-256": {func(m *spawneryv1alpha1.MatchesSpec) { m.PerServer = 256 }, ""},
		"per-server-257": {func(m *spawneryv1alpha1.MatchesSpec) { m.PerServer = 257 }, "spec.matches.perServer"},
		"per-server-0":   {func(m *spawneryv1alpha1.MatchesSpec) { m.PerServer = 0 }, "spec.matches.perServer"},
		"games-32":       {func(m *spawneryv1alpha1.MatchesSpec) { m.Games = games(32) }, ""},
		"games-33":       {func(m *spawneryv1alpha1.MatchesSpec) { m.Games = games(33) }, "spec.matches.games"},
		"games-0": {
			func(m *spawneryv1alpha1.MatchesSpec) { m.Games = []spawneryv1alpha1.GameSpec{} }, "spec.matches.games",
		},
		"seats-0": {
			func(m *spawneryv1alpha1.MatchesSpec) { m.Games[0].MaxPlayers = 0 }, "spec.matches.games[0].maxPlayers",
		},
		"max-matches-0": {
			func(m *spawneryv1alpha1.MatchesSpec) { m.Games[0].MaxMatches = ptr.To[int32](0) },
			"spec.matches.games[0].maxMatches",
		},
		"max-seconds-negative": {
			func(m *spawneryv1alpha1.MatchesSpec) { m.Games[0].MaxSeconds = ptr.To[int32](-1) },
			"spec.matches.games[0].maxSeconds",
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := matchesGroup(ns, "bounds-"+name)
			tc.edit(g.Spec.Matches)
			err := c.Create(ctx, g)
			if tc.refused == "" && err != nil {
				t.Fatalf("create = %v, want it accepted", err)
			}
			if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused+":")) {
				t.Fatalf("create = %v, want a refusal of %s", err, tc.refused)
			}
		})
	}
}

func TestRejoinSecondsDefaultsToSixty(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := matchesGroup(ns, "rejoin-default")
	g.Spec.Matches.Games[1].RejoinSeconds = ptr.To[int32](0)
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatal(err)
	}

	for i, want := range []int32{60, 0} {
		game := got.Spec.Matches.Games[i]
		if stored := ptr.Deref(game.RejoinSeconds, -1); stored != want {
			t.Fatalf("%s: rejoinSeconds = %d, want %d", game.Name, stored, want)
		}
		if window := game.RejoinWindowSeconds(); window != want {
			t.Fatalf("%s: rejoin window = %d, want %d", game.Name, window, want)
		}
	}
	if window := (&spawneryv1alpha1.GameSpec{}).RejoinWindowSeconds(); window != 60 {
		t.Fatalf("rejoin window without rejoinSeconds = %d, want 60", window)
	}
}

func TestRejoinSecondsIsBounded(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, tc := range map[string]struct {
		seconds int32
		ok      bool
	}{
		"negative": {-1, false},
		"hour":     {3600, true},
		"too-long": {3601, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := matchesGroup(ns, "rejoin-"+name)
			g.Spec.Matches.Games[0].RejoinSeconds = ptr.To(tc.seconds)
			err := c.Create(ctx, g)
			if tc.ok && err != nil {
				t.Fatalf("create = %v, want %d accepted", err, tc.seconds)
			}
			const field = "spec.matches.games[0].rejoinSeconds:"
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), field)) {
				t.Fatalf("create = %v, want a refusal of %d", err, tc.seconds)
			}
		})
	}
}

func TestOpenMatchesDefaultsToOne(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := matchesGroup(ns, "open-default")
	g.Spec.Matches.Games[1].OpenMatches = ptr.To[int32](0)
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatal(err)
	}

	for i, want := range []int32{1, 0} {
		game := got.Spec.Matches.Games[i]
		if stored := ptr.Deref(game.OpenMatches, -1); stored != want {
			t.Fatalf("%s: openMatches = %d, want %d", game.Name, stored, want)
		}
	}
}

func TestOpenMatchesIsBounded(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, tc := range map[string]struct {
		open int32
		ok   bool
	}{
		"negative": {-1, false},
		"zero":     {0, true},
		"sixteen":  {16, true},
		"too-many": {17, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := matchesGroup(ns, "open-"+name)
			g.Spec.Matches.Games[0].OpenMatches = ptr.To(tc.open)
			err := c.Create(ctx, g)
			if tc.ok && err != nil {
				t.Fatalf("create = %v, want %d accepted", err, tc.open)
			}
			const field = "spec.matches.games[0].openMatches:"
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), field)) {
				t.Fatalf("create = %v, want a refusal of %d", err, tc.open)
			}
		})
	}
}

func TestWaitingMatchesAppliesTheDefault(t *testing.T) {
	if got := (&spawneryv1alpha1.GameSpec{}).WaitingMatches(); got != 1 {
		t.Fatalf("WaitingMatches without openMatches = %d, want 1", got)
	}
	if got := (&spawneryv1alpha1.GameSpec{OpenMatches: ptr.To[int32](0)}).WaitingMatches(); got != 0 {
		t.Fatalf("WaitingMatches with openMatches 0 = %d, want 0", got)
	}
}

func TestSpareMatchesDefaultsToOne(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, spare := range map[string]*int32{"unset": nil, "zero": ptr.To[int32](0)} {
		g := matchesGroup(ns, "spare-default-"+name)
		g.Spec.Matches.SpareMatches = spare
		if err := c.Create(ctx, g); err != nil {
			t.Fatalf("%s: create: %v", name, err)
		}
		var got spawneryv1alpha1.ServerGroup
		if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
			t.Fatal(err)
		}
		want := int32(1)
		if spare != nil {
			want = *spare
		}
		if stored := ptr.Deref(got.Spec.Matches.SpareMatches, -1); stored != want {
			t.Fatalf("%s: spareMatches = %d, want %d", name, stored, want)
		}
		if places := got.Spec.Matches.SpareMatchPlaces(); places != want {
			t.Fatalf("%s: spare match places = %d, want %d", name, places, want)
		}
	}
	if places := (&spawneryv1alpha1.MatchesSpec{}).SpareMatchPlaces(); places != 1 {
		t.Fatalf("spare match places without spareMatches = %d, want 1", places)
	}
}

func TestSpareMatchesIsBounded(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for name, tc := range map[string]struct {
		spare int32
		ok    bool
	}{
		"negative": {-1, false},
		"maximum":  {1024, true},
		"too-many": {1025, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := matchesGroup(ns, "spare-"+name)
			g.Spec.Matches.SpareMatches = ptr.To(tc.spare)
			err := c.Create(ctx, g)
			if tc.ok && err != nil {
				t.Fatalf("create = %v, want %d accepted", err, tc.spare)
			}
			const field = "spec.matches.spareMatches:"
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), field)) {
				t.Fatalf("create = %v, want a refusal of %d", err, tc.spare)
			}
		})
	}
}

func TestOnlyAnEphemeralGroupWithMatchesHostsThem(t *testing.T) {
	g := &spawneryv1alpha1.ServerGroup{Spec: spawneryv1alpha1.ServerGroupSpec{Type: spawneryv1alpha1.ServerGroupEphemeral}}
	if g.HostsMatches() {
		t.Fatal("an ephemeral group without spec.matches hosts matches")
	}
	g.Spec.Matches = matchesSpec()
	if !g.HostsMatches() {
		t.Fatal("an ephemeral group with spec.matches does not host matches")
	}
	g.Spec.Type = spawneryv1alpha1.ServerGroupPersistent
	if g.HostsMatches() {
		t.Fatal("a persistent group hosts matches")
	}
	if got := (&spawneryv1alpha1.GameSpec{}).LifetimeSeconds(); got != 3600 {
		t.Fatalf("lifetime without maxSeconds = %d, want 3600", got)
	}
}

func TestAServerGroupNeedsSoftwareOrAnImage(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	neither := ephemeralGroup(ns, "neither")
	neither.Spec.Image = ""
	err := c.Create(ctx, neither)
	if err == nil {
		t.Fatal("created a group with neither spec.software nor spec.image")
	}
	if want := "one of spec.software and spec.image must be set"; !strings.Contains(err.Error(), want) {
		t.Fatalf("refused as %q, want it to mention %q", err, want)
	}

	onlySoftware := ephemeralGroup(ns, "only-software")
	onlySoftware.Spec.Image = ""
	onlySoftware.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePurpur, Version: "1.21.11"}
	if err := c.Create(ctx, onlySoftware); err != nil {
		t.Fatalf("create with only spec.software: %v", err)
	}

	if err := c.Create(ctx, ephemeralGroup(ns, "only-image")); err != nil {
		t.Fatalf("create with only spec.image: %v", err)
	}
}

func TestAServerGroupRefusesVelocity(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := ephemeralGroup(ns, "velocity")
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwareVelocity, Version: "3.4.0"}
	err := c.Create(ctx, g)
	if err == nil {
		t.Fatal("created a ServerGroup running velocity")
	}
	if want := "velocity"; !strings.Contains(err.Error(), want) {
		t.Fatalf("refused as %q, want it to mention %q", err, want)
	}
}

func TestTheVersionIsNeverLatest(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	g := ephemeralGroup(ns, "version-latest")
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePaper, Version: "latest"}
	err := c.Create(ctx, g)
	if err == nil {
		t.Fatal("created a group whose software version is latest")
	}
	if want := "latest belongs in build"; !strings.Contains(err.Error(), want) {
		t.Fatalf("refused as %q, want it to mention %q", err, want)
	}
}

func TestBuildDefaultsToLatestAndTakesOnlyDigits(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for build, ok := range map[string]bool{"2661": true, "latest": true, "v2": false, "26a": false} {
		g := ephemeralGroup(ns, "build-"+strings.ToLower(build))
		g.Spec.Image = ""
		g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePaper, Version: "1.21.11", Build: build}
		err := c.Create(ctx, g)
		if ok && err != nil {
			t.Errorf("build %q refused: %v", build, err)
		}
		if !ok && err == nil {
			t.Errorf("build %q accepted", build)
		}
	}

	g := ephemeralGroup(ns, "build-unset")
	g.Spec.Image = ""
	g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePaper, Version: "1.21.11"}
	if err := c.Create(ctx, g); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got spawneryv1alpha1.ServerGroup
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Spec.Software.Build != "latest" {
		t.Fatalf("stored build = %q, want latest", got.Spec.Software.Build)
	}
}

func TestSoftwareVersionIsKeptOutOfPaths(t *testing.T) {
	c, ctx := testenv.Client(t)
	ns := testenv.Namespace(t, ctx, c)

	for i, tc := range []struct {
		version string
		ok      bool
	}{
		{"1.21.11-rc3", true},
		{"4.3.2-SNAPSHOT", true},
		{"26.3", true},
		{"../x", false},
		{"26/3", false},
		{"", false},
		{"-1", false},
		{strings.Repeat("1", 65), false},
	} {
		g := ephemeralGroup(ns, fmt.Sprintf("version-%d", i))
		g.Spec.Image = ""
		g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{Type: spawneryv1alpha1.SoftwarePurpur, Version: tc.version}
		err := c.Create(ctx, g)
		if tc.ok && err != nil {
			t.Errorf("version %q refused: %v", tc.version, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("version %q accepted", tc.version)
		}
	}
}
