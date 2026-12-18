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
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/software"
)

// The depot deletes a build whose retained marker is 7 days old, so a few
// missed rounds cost nothing.
const DefaultRetainInterval = 10 * time.Minute

type DepotRetainer interface {
	Retain(ctx context.Context, keys []string) error
}

// Retainer tells the depot which builds are still in use: the build in every
// group's status, and the one each managed pod fetched, which can be older.
type Retainer struct {
	Client   client.Client
	Depot    DepotRetainer
	Interval time.Duration
}

func (r *Retainer) NeedLeaderElection() bool { return true }

func (r *Retainer) Start(ctx context.Context) error {
	interval := r.Interval
	if interval <= 0 {
		interval = DefaultRetainInterval
	}
	logger := log.FromContext(ctx).WithName("retain")

	send := func() {
		if err := r.Send(ctx); err != nil && ctx.Err() == nil {
			logger.Error(err, "could not retain the builds in use; trying again next round")
		}
	}
	send()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			send()
		}
	}
}

// Send sends nothing when any list fails: a partial set would let the depot
// age a build that is still in use.
func (r *Retainer) Send(ctx context.Context) error {
	keys := []string{}
	add := func(sw *spawneryv1alpha1.SoftwareStatus) {
		ref := software.Ref{Type: software.Type(sw.Type), Version: sw.Version, Build: sw.Build}
		if ref.Resolved() {
			keys = append(keys, ref.Key())
		}
	}

	servers := &spawneryv1alpha1.ServerGroupList{}
	if err := r.Client.List(ctx, servers); err != nil {
		return fmt.Errorf("list server groups: %w", err)
	}
	for i := range servers.Items {
		if sw := servers.Items[i].Status.Software; sw != nil {
			add(sw)
		}
	}

	proxies := &spawneryv1alpha1.ProxyGroupList{}
	if err := r.Client.List(ctx, proxies); err != nil {
		return fmt.Errorf("list proxy groups: %w", err)
	}
	for i := range proxies.Items {
		if sw := proxies.Items[i].Status.Software; sw != nil {
			add(sw)
		}
	}

	pods := &corev1.PodList{}
	if err := r.Client.List(ctx, pods, client.MatchingLabels{
		podspec.LabelManagedBy: podspec.ManagedByValue,
	}); err != nil {
		return fmt.Errorf("list pods: %w", err)
	}
	for i := range pods.Items {
		if key := fetchedKey(&pods.Items[i]); key != "" {
			keys = append(keys, key)
		}
	}

	slices.Sort(keys)
	keys = slices.Compact(keys)
	if err := r.Depot.Retain(ctx, keys); err != nil {
		return fmt.Errorf("retain %d builds: %w", len(keys), err)
	}
	return nil
}

func fetchedKey(pod *corev1.Pod) string {
	for i := range pod.Spec.InitContainers {
		c := &pod.Spec.InitContainers[i]
		if c.Name != podspec.FetchContainerName {
			continue
		}
		argv := append(slices.Clone(c.Command), c.Args...)
		for j, a := range argv {
			if a == "--key" && j+1 < len(argv) {
				return argv[j+1]
			}
			if v, ok := strings.CutPrefix(a, "--key="); ok {
				return v
			}
		}
	}
	return ""
}
