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
	"github.com/spawnery/spawnery/internal/admission"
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
	// A build found in the depot is believed this long, which spares the depot
	// a GET per group on every 5 s resync.
	depotRecheck = 30 * time.Second
	// A manifest is a small JSON GET inside the cluster; the worker waits on
	// it, so a depot that does not answer must cost little. A failed read is
	// believed for preparingRequeue, which must not be shorter than this.
	depotReadTimeout = 2 * time.Second
	// A failed Job is kept this long for its logs, then deleted and retried.
	failedJobCooldown = 10 * time.Minute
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

	mu         sync.Mutex
	lookups    map[software.Ref]lookupResult
	depotReads map[string]depotResult
}

type lookupResult struct {
	rel software.Release
	err error
	at  time.Time
}

// depotResult is a found manifest or an error; a miss is never kept.
type depotResult struct {
	m   depot.Manifest
	err error
	at  time.Time
}

// Reconcile updates *status and *conds in place; ready means pods may be
// built, from *status, and is what SoftwareReady says. A nil resolver leaves
// both alone.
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
		return admission.SoftwareServes(spec, *status), 0, nil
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
	serves := admission.SoftwareServes(spec, old)
	wasReady := meta.IsStatusConditionTrue(*conds, spawneryv1alpha1.ConditionSoftwareReady)

	type depotRead struct {
		m     depot.Manifest
		found bool
		err   error
	}
	reads := map[string]depotRead{}
	read := func(key string) (depot.Manifest, bool, error) {
		r, ok := reads[key]
		if !ok {
			r.m, r.found, r.err = s.manifest(ctx, key)
			reads[key] = r
		}
		return r.m, r.found, r.err
	}

	// keep ends a pass that leaves *status as it was. Its pods may still be
	// built while it answers spec and its build is in the depot; a depot that
	// cannot be read keeps the last decision.
	keep := func(reason, message string, requeue time.Duration) (bool, time.Duration, error) {
		ready := false
		if serves {
			_, found, err := read(softwareRef(old).Key())
			ready = found || (err != nil && wasReady)
		}
		setSoftwareReady(conds, ready, reason, keptMessage(message, old, ready))
		return ready, requeue, nil
	}

	var target software.Release
	var lookedUpAt time.Time
	if s.lookupDue(spec, old) {
		rel, at, err := s.lookup(ctx, want)
		if err != nil {
			return keep(lookupReason(err), err.Error(), lookupRetry)
		}
		target, lookedUpAt = rel, at
	} else {
		target.Ref = softwareRef(old)
	}
	key := target.Ref.Key()
	if spec.SHA256 != "" && target.SHA256 != "" && target.SHA256 != spec.SHA256 {
		return keep(spawneryv1alpha1.ReasonDigestMismatch, pinMessage(target.Ref, target.SHA256, spec.SHA256), 0)
	}

	manifest, found, err := read(key)
	if err != nil {
		return keep(spawneryv1alpha1.ReasonDepotUnreachable,
			fmt.Sprintf("reading %s from the depot: %v", key, err), preparingRequeue)
	}
	if !found {
		if target.URL == "" {
			rel, _, err := s.lookup(ctx, target.Ref)
			if err != nil {
				return keep(lookupReason(err), err.Error(), lookupRetry)
			}
			target = rel
		}
		return keep(s.prepare(ctx, target))
	}
	s.dropCompletedJob(ctx, target.Ref)
	if target.SHA256 != "" && manifest.UpstreamSHA256 != target.SHA256 {
		return keep(spawneryv1alpha1.ReasonDigestMismatch, fmt.Sprintf(
			"the depot holds %s with upstream SHA-256 %s; upstream publishes %s",
			key, manifest.UpstreamSHA256, target.SHA256), 0)
	}
	if spec.SHA256 != "" && manifest.UpstreamSHA256 != spec.SHA256 {
		return keep(spawneryv1alpha1.ReasonDigestMismatch, pinMessage(target.Ref, manifest.UpstreamSHA256, spec.SHA256), 0)
	}
	digest, err := manifest.Digest()
	if err != nil {
		return false, 0, fmt.Errorf("digest of the manifest of %s: %w", key, err)
	}

	next := &spawneryv1alpha1.SoftwareStatus{
		Type:       spec.Type,
		Version:    target.Ref.Version,
		Build:      target.Ref.Build,
		SHA256:     manifest.UpstreamSHA256,
		TreeDigest: digest,
		Image:      runImage,
		Tested:     software.Tested(target.Ref.Type, target.Ref.Version),
	}
	switch {
	case !lookedUpAt.IsZero():
		at := metav1.NewTime(lookedUpAt)
		next.ResolvedAt = &at
	case old != nil:
		next.ResolvedAt = old.ResolvedAt
	}
	*status = next
	if !next.Tested && (old == nil || softwareRef(old) != target.Ref) {
		s.Recorder.Eventf(owner, nil, corev1.EventTypeWarning, spawneryv1alpha1.EventUntestedSoftware, actionSyncStatus,
			"%s", untestedMessage(target.Ref.Type))
	}
	setSoftwareReady(conds, true, spawneryv1alpha1.ReasonSoftwareInDepot, fmt.Sprintf("%s is in the depot", key))
	return true, 0, nil
}

func lookupReason(err error) string {
	if errors.Is(err, software.ErrBuildNotFound) {
		return spawneryv1alpha1.ReasonBuildNotFound
	}
	return spawneryv1alpha1.ReasonUpstreamUnreachable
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

// lookup also returns when upstream gave the answer, which may be a cached one.
func (s *SoftwareResolver) lookup(ctx context.Context, ref software.Ref) (software.Release, time.Time, error) {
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
			return cached.rel, cached.at, cached.err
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
	return rel, now, err
}

// manifest never believes a miss, so a lost build is noticed at once. An
// error is believed for preparingRequeue: a depot that hangs would otherwise
// hold every group's pass for the client's whole timeout.
func (s *SoftwareResolver) manifest(ctx context.Context, key string) (depot.Manifest, bool, error) {
	now := s.Clock()
	s.mu.Lock()
	cached, ok := s.depotReads[key]
	s.mu.Unlock()
	switch {
	case ok && cached.err != nil && now.Sub(cached.at) < preparingRequeue:
		return depot.Manifest{}, false, cached.err
	case ok && cached.err == nil && now.Sub(cached.at) < depotRecheck:
		return cached.m, true, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, depotReadTimeout)
	defer cancel()
	m, found, err := s.Depot.Manifest(readCtx, key)
	// Stamped when the read returns: a read that took the whole window would
	// otherwise be stale before it is stored.
	answered := s.Clock()
	s.mu.Lock()
	if s.depotReads == nil {
		s.depotReads = map[string]depotResult{}
	}
	if found || err != nil {
		s.depotReads[key] = depotResult{m: m, err: err, at: answered}
	} else {
		delete(s.depotReads, key)
	}
	s.mu.Unlock()
	return m, found, err
}

// prepare makes sure one Job prepares rel and says how that stands. The
// spec's pin stays out of it: one build serves every group naming it, and
// each compares its own pin with the manifest.
//
// A refused Job is reported, not returned: an error would end the group's pass.
func (s *SoftwareResolver) prepare(ctx context.Context, rel software.Release) (string, string, time.Duration) {
	key := rel.Ref.Key()
	name := rel.Ref.JobName()
	refused := func(format string, err error) (string, string, time.Duration) {
		return spawneryv1alpha1.ReasonPreparationRefused,
			fmt.Sprintf(format, s.OperatorNamespace, name, key, err), preparingRequeue
	}
	job := &batchv1.Job{}
	err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.OperatorNamespace, Name: name}, job)
	switch {
	case apierrors.IsNotFound(err):
		job = podspec.BuildPrepareJob(rel, "", s.ServerImage, s.OperatorNamespace, s.DepotEndpoint, nil, s.ProxyEnv)
		if err := s.Client.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return refused("creating job %s/%s to prepare %s: %v", err)
		}
		log.FromContext(ctx).Info("preparing a build", "build", key, "job", name)
	case err != nil:
		return refused("reading job %s/%s, which prepares %s: %v", err)
	case !job.DeletionTimestamp.IsZero():
		return spawneryv1alpha1.ReasonSoftwarePreparing, fmt.Sprintf(
			"job %s/%s is being removed; %s is prepared again once it is gone",
			s.OperatorNamespace, name, key), preparingRequeue
	case jobHas(job, batchv1.JobFailed):
		retryAt := jobFailedAt(job).Add(failedJobCooldown)
		if wait := retryAt.Sub(s.Clock()); wait > 0 {
			return spawneryv1alpha1.ReasonPreparationFailed, fmt.Sprintf(
				"preparing %s failed; see kubectl logs -n %s job/%s. The job is deleted and tried again at %s",
				key, s.OperatorNamespace, name, retryAt.UTC().Format(time.RFC3339)), wait
		}
		if err := s.Client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
			return refused("deleting failed job %s/%s to prepare %s again: %v", err)
		}
		log.FromContext(ctx).Info("retrying a failed preparation", "build", key, "job", name)
		return spawneryv1alpha1.ReasonSoftwarePreparing, fmt.Sprintf(
			"job %s/%s failed and was deleted; preparing %s again",
			s.OperatorNamespace, name, key), preparingRequeue
	case jobHas(job, batchv1.JobComplete):
		if err := s.Client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
			return refused("deleting finished job %s/%s, whose build %s the depot does not hold: %v", err)
		}
		return spawneryv1alpha1.ReasonSoftwarePreparing, fmt.Sprintf(
			"job %s/%s finished but the depot does not hold %s; preparing it again",
			s.OperatorNamespace, name, key), preparingRequeue
	}
	return spawneryv1alpha1.ReasonSoftwarePreparing,
		fmt.Sprintf("job %s/%s is preparing %s", s.OperatorNamespace, name, key), preparingRequeue
}

// dropCompletedJob removes the Job that prepared ref once the depot holds
// ref. A failure is left for the next pass.
func (s *SoftwareResolver) dropCompletedJob(ctx context.Context, ref software.Ref) {
	job := &batchv1.Job{}
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.OperatorNamespace, Name: ref.JobName()}, job); err != nil ||
		!job.DeletionTimestamp.IsZero() || !jobHas(job, batchv1.JobComplete) {
		return
	}
	if err := s.Client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
		log.FromContext(ctx).Info("could not delete a finished preparation job", "job", job.Name, "problem", err.Error())
	}
}

func jobHas(job *batchv1.Job, t batchv1.JobConditionType) bool {
	return jobCondition(job, t) != nil
}

func jobCondition(job *batchv1.Job, t batchv1.JobConditionType) *batchv1.JobCondition {
	for i, c := range job.Status.Conditions {
		if c.Type == t && c.Status == corev1.ConditionTrue {
			return &job.Status.Conditions[i]
		}
	}
	return nil
}

func jobFailedAt(job *batchv1.Job) time.Time {
	if c := jobCondition(job, batchv1.JobFailed); c != nil && !c.LastTransitionTime.IsZero() {
		return c.LastTransitionTime.Time
	}
	return job.CreationTimestamp.Time
}

func specBuild(spec *spawneryv1alpha1.SoftwareSpec) string {
	if spec.Build == "" {
		return software.Latest
	}
	return spec.Build
}

func softwareRef(status *spawneryv1alpha1.SoftwareStatus) software.Ref {
	return software.Ref{Type: software.Type(status.Type), Version: status.Version, Build: status.Build}
}

func keptMessage(msg string, old *spawneryv1alpha1.SoftwareStatus, ready bool) string {
	switch {
	case old == nil || old.TreeDigest == "":
		return msg
	case ready:
		return fmt.Sprintf("%s; the group keeps %s", msg, softwareRef(old).Key())
	}
	return fmt.Sprintf("%s; running servers keep %s, and no new one starts until this clears",
		msg, softwareRef(old).Key())
}

func pinMessage(ref software.Ref, got, pinned string) string {
	return fmt.Sprintf("%s %s build %s has SHA-256 %s; spec.software.sha256 is %s",
		ref.Type, ref.Version, ref.Build, got, pinned)
}

func untestedMessage(t software.Type) string {
	summary := software.TestedSummary(t)
	if summary == "" {
		return "spawnery tests no version of " + string(t) + "; this version is untested and nothing is guaranteed"
	}
	return "spawnery tests " + string(t) + " on " + summary +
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
