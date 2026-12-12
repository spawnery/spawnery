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
	"fmt"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/software"
)

// Preparation Jobs live in the operator's namespace. spawnery-system is the
// placeholder hack/chart-templates.sh rewrites, as for the leases.
// +kubebuilder:rbac:groups=batch,namespace=spawnery-system,resources=jobs,verbs=get;list;watch;create;delete

const (
	preparingRequeue = 10 * time.Second
	// Every group asking for one build shares the answer, and a reconcile
	// waits on the lookup, so a failure is not asked again sooner than this.
	lookupRetry   = time.Minute
	lookupTimeout = 10 * time.Second
)

type DepotReader interface {
	Manifest(ctx context.Context, key string) (depot.Manifest, bool, error)
}

// SoftwareResolver turns a group's spec.software into the status.software its
// pods are built from: it resolves latest upstream, makes sure the build is in
// the depot, and creates the Job that prepares it when it is not.
type SoftwareResolver struct {
	Client   client.Client
	Upstream software.Upstream
	Depot    DepotReader
	Recorder events.EventRecorder

	OperatorNamespace, DepotEndpoint, ServerImage, ProxyImage string
	// ProxyEnv is passed to every preparation Job unchanged.
	ProxyEnv []corev1.EnvVar

	Refresh time.Duration
	Clock   func() time.Time

	mu      sync.Mutex
	lookups map[software.Ref]lookupResult
}

type lookupResult struct {
	rel software.Release
	err error
	at  time.Time
}

// Reconcile updates *status and *conds in place; ready means pods may be
// built, from *status. A nil resolver leaves both alone.
func (s *SoftwareResolver) Reconcile(
	ctx context.Context,
	owner client.Object,
	spec *spawneryv1alpha1.SoftwareSpec,
	image string,
	status **spawneryv1alpha1.SoftwareStatus,
	conds *[]metav1.Condition,
) (bool, time.Duration, error) {
	if spec == nil {
		if s != nil {
			*status = nil
			meta.RemoveStatusCondition(conds, spawneryv1alpha1.ConditionSoftwareReady)
			meta.RemoveStatusCondition(conds, spawneryv1alpha1.ConditionSoftwareTested)
		}
		return true, 0, nil
	}
	if s == nil {
		return softwareServes(spec, *status), 0, nil
	}

	want := software.Ref{Type: software.Type(spec.Type), Version: spec.Version, Build: specBuild(spec)}
	setSoftwareTested(conds, want)
	if err := software.CheckSupported(want); err != nil {
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonVersionUnsupported, err.Error())
		return false, 0, nil
	}

	runImage := image
	if runImage == "" {
		runImage = s.ServerImage
		if want.Type.Proxy() {
			runImage = s.ProxyImage
		}
	}
	old := *status
	if old != nil {
		old.Image = runImage
		old.Tested = software.Tested(software.Type(old.Type), old.Version)
	}
	ready := func() bool { return softwareServes(spec, *status) }

	if !s.lookupDue(spec, old) {
		if spec.SHA256 != "" && old.SHA256 != spec.SHA256 {
			setSoftwareReady(conds, false, spawneryv1alpha1.ReasonDigestMismatch, pinMessage(softwareRef(old), old.SHA256, spec.SHA256))
			return false, 0, nil
		}
		setSoftwareReady(conds, true, spawneryv1alpha1.ReasonSoftwareInDepot,
			fmt.Sprintf("%s is in the depot", softwareRef(old).Key()))
		return true, 0, nil
	}

	rel, err := s.lookup(ctx, want)
	switch {
	case errors.Is(err, software.ErrBuildNotFound):
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonBuildNotFound, keptMessage(err.Error(), old))
		return ready(), lookupRetry, nil
	case err != nil:
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonUpstreamUnreachable, keptMessage(err.Error(), old))
		return ready(), lookupRetry, nil
	}
	key := rel.Ref.Key()
	if spec.SHA256 != "" && rel.SHA256 != "" && rel.SHA256 != spec.SHA256 {
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonDigestMismatch, pinMessage(rel.Ref, rel.SHA256, spec.SHA256))
		return ready(), 0, nil
	}

	manifest, found, err := s.Depot.Manifest(ctx, key)
	if err != nil {
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonDepotUnreachable,
			keptMessage(fmt.Sprintf("reading %s from the depot: %v", key, err), old))
		return ready(), preparingRequeue, nil
	}
	if !found {
		requeue, err := s.prepare(ctx, rel, conds, old)
		return ready(), requeue, err
	}
	if spec.SHA256 != "" && manifest.UpstreamSHA256 != spec.SHA256 {
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonDigestMismatch, pinMessage(rel.Ref, manifest.UpstreamSHA256, spec.SHA256))
		return ready(), 0, nil
	}
	digest, err := manifest.Digest()
	if err != nil {
		return ready(), 0, fmt.Errorf("digest of the manifest of %s: %w", key, err)
	}

	now := metav1.NewTime(s.Clock())
	next := &spawneryv1alpha1.SoftwareStatus{
		Type:       spec.Type,
		Version:    rel.Ref.Version,
		Build:      rel.Ref.Build,
		SHA256:     manifest.UpstreamSHA256,
		TreeDigest: digest,
		Image:      runImage,
		Tested:     software.Tested(rel.Ref.Type, rel.Ref.Version),
		ResolvedAt: &now,
	}
	*status = next
	if !next.Tested && (old == nil || softwareRef(old) != rel.Ref) {
		s.Recorder.Eventf(owner, nil, corev1.EventTypeWarning, spawneryv1alpha1.EventUntestedSoftware, actionSyncStatus,
			"%s", untestedMessage(rel.Ref.Type))
	}
	setSoftwareReady(conds, true, spawneryv1alpha1.ReasonSoftwareInDepot, fmt.Sprintf("%s is in the depot", key))
	return true, 0, nil
}

func (s *SoftwareResolver) lookupDue(spec *spawneryv1alpha1.SoftwareSpec, old *spawneryv1alpha1.SoftwareStatus) bool {
	if old == nil || old.TreeDigest == "" || old.Type != spec.Type || old.Version != spec.Version {
		return true
	}
	if b := specBuild(spec); b != software.Latest {
		return old.Build != b
	}
	return old.ResolvedAt == nil || s.Clock().Sub(old.ResolvedAt.Time) >= s.Refresh
}

func (s *SoftwareResolver) lookup(ctx context.Context, ref software.Ref) (software.Release, error) {
	now := s.Clock()
	s.mu.Lock()
	cached, ok := s.lookups[ref]
	s.mu.Unlock()
	if ok {
		keep := s.Refresh
		if cached.err != nil {
			keep = lookupRetry
		}
		if now.Sub(cached.at) < keep {
			return cached.rel, cached.err
		}
	}

	lookupCtx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	rel, err := s.Upstream.Lookup(lookupCtx, ref)
	if err == nil && !rel.Ref.Resolved() {
		err = fmt.Errorf("upstream answered %s %s %s with build %q", ref.Type, ref.Version, ref.Build, rel.Ref.Build)
	}
	if err != nil {
		err = fmt.Errorf("looking up %s %s build %s: %w", ref.Type, ref.Version, ref.Build, err)
	}

	s.mu.Lock()
	if s.lookups == nil {
		s.lookups = map[software.Ref]lookupResult{}
	}
	s.lookups[ref] = lookupResult{rel: rel, err: err, at: now}
	s.mu.Unlock()
	return rel, err
}

// prepare makes sure one Job prepares rel. The spec's pin stays out of it:
// one build serves every group naming it, and each compares its own pin with
// the manifest.
func (s *SoftwareResolver) prepare(
	ctx context.Context,
	rel software.Release,
	conds *[]metav1.Condition,
	old *spawneryv1alpha1.SoftwareStatus,
) (time.Duration, error) {
	key := rel.Ref.Key()
	name := rel.Ref.JobName()
	job := &batchv1.Job{}
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.OperatorNamespace, Name: name}, job)
	switch {
	case apierrors.IsNotFound(err):
		job = podspec.BuildPrepareJob(rel, "", s.ServerImage, s.OperatorNamespace, s.DepotEndpoint, nil, s.ProxyEnv)
		if err := s.Client.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return 0, fmt.Errorf("create the job preparing %s: %w", key, err)
		}
		log.FromContext(ctx).Info("preparing a build", "build", key, "job", name)
	case err != nil:
		return 0, fmt.Errorf("read the job preparing %s: %w", key, err)
	case jobHas(job, batchv1.JobFailed):
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonPreparationFailed, keptMessage(fmt.Sprintf(
			"preparing %s failed; see kubectl logs -n %s job/%s, and delete the job to try again",
			key, s.OperatorNamespace, name), old))
		return 0, nil
	case jobHas(job, batchv1.JobComplete):
		if err := s.Client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
			return 0, fmt.Errorf("delete the finished job %s, whose build the depot does not hold: %w", name, err)
		}
		setSoftwareReady(conds, false, spawneryv1alpha1.ReasonSoftwarePreparing, keptMessage(fmt.Sprintf(
			"job %s/%s finished but the depot does not hold %s; preparing it again", s.OperatorNamespace, name, key), old))
		return preparingRequeue, nil
	}
	setSoftwareReady(conds, false, spawneryv1alpha1.ReasonSoftwarePreparing, keptMessage(fmt.Sprintf(
		"job %s/%s is preparing %s", s.OperatorNamespace, name, key), old))
	return preparingRequeue, nil
}

func jobHas(job *batchv1.Job, t batchv1.JobConditionType) bool {
	for _, c := range job.Status.Conditions {
		if c.Type == t && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func specBuild(spec *spawneryv1alpha1.SoftwareSpec) string {
	if spec.Build == "" {
		return software.Latest
	}
	return spec.Build
}

// softwareServes is whether pods built from status run what spec asks for.
func softwareServes(spec *spawneryv1alpha1.SoftwareSpec, status *spawneryv1alpha1.SoftwareStatus) bool {
	if status == nil || status.TreeDigest == "" || status.Image == "" ||
		status.Type != spec.Type || status.Version != spec.Version {
		return false
	}
	if b := specBuild(spec); b != software.Latest && status.Build != b {
		return false
	}
	return spec.SHA256 == "" || status.SHA256 == spec.SHA256
}

func softwareRef(status *spawneryv1alpha1.SoftwareStatus) software.Ref {
	return software.Ref{Type: software.Type(status.Type), Version: status.Version, Build: status.Build}
}

func keptMessage(msg string, old *spawneryv1alpha1.SoftwareStatus) string {
	if old == nil || old.TreeDigest == "" {
		return msg
	}
	return fmt.Sprintf("%s; the group keeps %s", msg, softwareRef(old).Key())
}

func pinMessage(ref software.Ref, got, pinned string) string {
	return fmt.Sprintf("%s %s build %s has SHA-256 %s; spec.software.sha256 is %s",
		ref.Type, ref.Version, ref.Build, got, pinned)
}

func untestedMessage(t software.Type) string {
	return "spawnery tests " + string(t) + " on " + software.TestedSummary(t) +
		"; this version is untested and nothing is guaranteed"
}

func setSoftwareReady(conds *[]metav1.Condition, ready bool, reason, message string) {
	status := metav1.ConditionFalse
	if ready {
		status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(conds, metav1.Condition{
		Type: spawneryv1alpha1.ConditionSoftwareReady, Status: status, Reason: reason, Message: message,
	})
}

func setSoftwareTested(conds *[]metav1.Condition, want software.Ref) {
	cond := metav1.Condition{
		Type:    spawneryv1alpha1.ConditionSoftwareTested,
		Status:  metav1.ConditionTrue,
		Reason:  spawneryv1alpha1.ReasonTested,
		Message: fmt.Sprintf("spawnery tests %s %s", want.Type, want.Version),
	}
	if !software.Tested(want.Type, want.Version) {
		cond.Status = metav1.ConditionFalse
		cond.Reason = spawneryv1alpha1.ReasonUntested
		cond.Message = untestedMessage(want.Type)
	}
	meta.SetStatusCondition(conds, cond)
}

// ProxyEnv is the operator's own proxy settings, for the preparation Jobs.
func ProxyEnv(getenv func(string) string) []corev1.EnvVar {
	var env []corev1.EnvVar
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := getenv(name); v != "" {
			env = append(env, corev1.EnvVar{Name: name, Value: v})
		}
	}
	return env
}
