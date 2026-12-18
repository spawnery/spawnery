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
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/software"
	"github.com/spawnery/spawnery/internal/testenv"
)

const (
	testOperatorNamespace = "spawnery-system"
	testServerImage       = "ghcr.io/spawnery/server:0.38.1"
	testProxyImage        = "ghcr.io/spawnery/proxy:0.38.1"
	testDepotEndpoint     = "http://spawnery-depot.spawnery-system.svc:8080"
)

type fakeUpstream struct {
	mu       sync.Mutex
	releases map[software.Ref]software.Release
	err      error
	calls    int
}

func (u *fakeUpstream) Lookup(_ context.Context, r software.Ref) (software.Release, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls++
	if u.err != nil {
		return software.Release{}, u.err
	}
	rel, ok := u.releases[r]
	if !ok {
		return software.Release{}, fmt.Errorf("%w: %s %s %s", software.ErrBuildNotFound, r.Type, r.Version, r.Build)
	}
	return rel, nil
}

// answer makes asked (a build or latest) resolve to build, published with sha.
func (u *fakeUpstream) answer(t software.Type, version, asked, build, sha string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.releases == nil {
		u.releases = map[software.Ref]software.Release{}
	}
	u.releases[software.Ref{Type: t, Version: version, Build: asked}] = software.Release{
		Ref:    software.Ref{Type: t, Version: version, Build: build},
		URL:    fmt.Sprintf("https://upstream.example/%s/%s/%s.jar", t, version, build),
		SHA256: sha,
	}
}

func (u *fakeUpstream) fail(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.err = err
}

type fakeDepot struct {
	mu        sync.Mutex
	manifests map[string]depot.Manifest
	err       error
	calls     map[string]int
	// slow runs inside every read, as a depot that answers late would.
	slow func(ctx context.Context)
}

func (d *fakeDepot) Manifest(ctx context.Context, key string) (depot.Manifest, bool, error) {
	d.mu.Lock()
	if d.calls == nil {
		d.calls = map[string]int{}
	}
	d.calls[key]++
	slow := d.slow
	d.mu.Unlock()
	if slow != nil {
		slow(ctx)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return depot.Manifest{}, false, d.err
	}
	m, ok := d.manifests[key]
	return m, ok, nil
}

func (d *fakeDepot) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
	d.calls = nil
}

func (d *fakeDepot) callsFor(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[key]
}

func (d *fakeDepot) put(t software.Type, version, build, upstreamSHA string) depot.Manifest {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.manifests == nil {
		d.manifests = map[string]depot.Manifest{}
	}
	m := depot.Manifest{
		Type: string(t), Version: version, Build: build, UpstreamSHA256: upstreamSHA,
		Files: []depot.File{{Path: "server.jar", SHA256: strings.Repeat("c", 64), Size: 1}},
	}
	d.manifests[m.Key()] = m
	return m
}

func (d *fakeDepot) lose(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.manifests, key)
}

func digestOf(t *testing.T, m depot.Manifest) string {
	t.Helper()
	d, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var shaA, shaB = strings.Repeat("a", 64), strings.Repeat("b", 64)

type softwareFixture struct {
	*fixture
	upstream *fakeUpstream
	depot    *fakeDepot
	resolver *SoftwareResolver
	rec      *nonBlockingRecorder
	groups   *ServerGroupReconciler
}

// newSoftwareFixture turns the fixture's group into one running purpur 26.3
// latest, with an upstream that answers 2661 and an empty depot.
func newSoftwareFixture(t *testing.T) *softwareFixture {
	t.Helper()
	f := newFixture(t)
	grantOperatorNamespaceRole(t, f)
	t.Cleanup(func() {
		_ = f.c.DeleteAllOf(f.ctx, &batchv1.Job{}, client.InNamespace(testOperatorNamespace),
			client.MatchingLabels(podspec.PrepareJobLabels()),
			client.PropagationPolicy(metav1.DeletePropagationBackground))
	})

	up := &fakeUpstream{}
	up.answer(software.Purpur, "26.3", software.Latest, "2661", "")
	dp := &fakeDepot{}
	rec := newRecorder()
	resolver := &SoftwareResolver{
		Client: f.rc, Upstream: up, Depot: dp, Recorder: rec,
		OperatorNamespace: testOperatorNamespace, DepotEndpoint: testDepotEndpoint,
		ServerImage: testServerImage, ProxyImage: testProxyImage,
		Refresh: time.Hour, Clock: f.clock.Now,
	}
	groups := groupReconciler(f)
	groups.Recorder = rec
	groups.Software = resolver

	f.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) {
		g.Spec.Image = ""
		g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
			Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: software.Latest,
		}
	})
	return &softwareFixture{fixture: f, upstream: up, depot: dp, resolver: resolver, rec: rec, groups: groups}
}

// grantOperatorNamespaceRole binds the generated namespaced Role, which
// testenv.RestrictedClient leaves out, so the Job verbs are the marker's.
func grantOperatorNamespaceRole(t *testing.T, f *fixture) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testOperatorNamespace}}
	if err := f.c.Create(f.ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	file, err := os.Open(testenv.RepoPath(t, "config/rbac/role.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	docs := utilyaml.NewYAMLReader(bufio.NewReader(file))
	var role *rbacv1.Role
	for {
		raw, err := docs.Read()
		if err != nil {
			break
		}
		var probe metav1.TypeMeta
		if yaml.Unmarshal(raw, &probe) != nil || probe.Kind != "Role" {
			continue
		}
		role = &rbacv1.Role{}
		if err := yaml.Unmarshal(raw, role); err != nil {
			t.Fatal(err)
		}
	}
	if role == nil {
		t.Fatal("config/rbac/role.yaml holds no namespaced Role")
	}
	existing := &rbacv1.Role{}
	switch err := f.c.Get(f.ctx, types.NamespacedName{Namespace: role.Namespace, Name: role.Name}, existing); {
	case apierrors.IsNotFound(err):
		if err := f.c.Create(f.ctx, role); err != nil {
			t.Fatal(err)
		}
	case err != nil:
		t.Fatal(err)
	default:
		existing.Rules = role.Rules
		if err := f.c.Update(f.ctx, existing); err != nil {
			t.Fatal(err)
		}
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "spawnery-operator-testenv", Namespace: role.Namespace},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: testenv.OperatorUser}},
	}
	if err := f.c.Create(f.ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func (sf *softwareFixture) reconcileNamed(t *testing.T, name string) ctrlreconcile.Result {
	t.Helper()
	res, err := sf.groups.Reconcile(sf.ctx, ctrlreconcile.Request{
		NamespacedName: types.NamespacedName{Name: name, Namespace: sf.ns},
	})
	if err != nil {
		t.Fatalf("reconcile group %s: %v", name, err)
	}
	return res
}

func (sf *softwareFixture) groupNamed(t *testing.T, name string) *spawneryv1alpha1.ServerGroup {
	t.Helper()
	g := &spawneryv1alpha1.ServerGroup{}
	if err := sf.c.Get(sf.ctx, types.NamespacedName{Name: name, Namespace: sf.ns}, g); err != nil {
		t.Fatalf("get group %s: %v", name, err)
	}
	return g
}

func (sf *softwareFixture) prepareJobs(t *testing.T) []batchv1.Job {
	t.Helper()
	list := &batchv1.JobList{}
	if err := sf.c.List(sf.ctx, list, client.InNamespace(testOperatorNamespace),
		client.MatchingLabels(podspec.PrepareJobLabels())); err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	var live []batchv1.Job
	for _, j := range list.Items {
		if j.DeletionTimestamp.IsZero() {
			live = append(live, j)
		}
	}
	return live
}

func (sf *softwareFixture) job(t *testing.T, ref software.Ref) *batchv1.Job {
	t.Helper()
	job := &batchv1.Job{}
	err := sf.c.Get(sf.ctx, types.NamespacedName{Namespace: testOperatorNamespace, Name: ref.JobName()}, job)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func softwareReady(t *testing.T, g *spawneryv1alpha1.ServerGroup) *metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionSoftwareReady)
	if c == nil {
		t.Fatalf("group %s has no SoftwareReady condition; conditions = %+v", g.Name, g.Status.Conditions)
	}
	return c
}

func podHashes(servers []spawneryv1alpha1.Server) []string {
	var out []string
	for _, s := range servers {
		out = append(out, s.Spec.PodHash)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var purpur2661 = software.Ref{Type: software.Purpur, Version: "26.3", Build: "2661"}

// resolved brings the fixture's group onto purpur 26.3 build 2661.
func (sf *softwareFixture) resolved(t *testing.T) *spawneryv1alpha1.ServerGroup {
	t.Helper()
	sf.depot.put(software.Purpur, "26.3", "2661", shaA)
	sf.reconcileNamed(t, "lobby")
	g := sf.groupNamed(t, "lobby")
	if g.Status.Software == nil || g.Status.Software.Build != "2661" {
		t.Fatalf("status.software = %+v, want build 2661 to start from", g.Status.Software)
	}
	if len(sf.listServers(t)) == 0 {
		t.Fatal("a resolved group created no servers to start from")
	}
	return g
}

func TestALatestGroupResolvesPreparesAndBecomesReady(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolver.ProxyEnv = []corev1.EnvVar{{Name: "HTTPS_PROXY", Value: "http://proxy:3128"}}

	sf.reconcileNamed(t, "lobby")

	job := sf.job(t, purpur2661)
	if job == nil {
		t.Fatalf("no job %s/%s after the first pass", testOperatorNamespace, purpur2661.JobName())
	}
	ctr := job.Spec.Template.Spec.Containers[0]
	if ctr.Image != testServerImage {
		t.Errorf("job image = %q, want the operator's default server image %q", ctr.Image, testServerImage)
	}
	cmd := strings.Join(ctr.Command, " ")
	if !strings.Contains(cmd, "--build 2661") || !strings.Contains(cmd, "--upload "+testDepotEndpoint) {
		t.Errorf("job command = %q, want build 2661 uploaded to %s", cmd, testDepotEndpoint)
	}
	if strings.Contains(cmd, "--pin") {
		t.Errorf("job command = %q carries a pin; each group checks its own", cmd)
	}
	if !slices.Contains(ctr.Env, corev1.EnvVar{Name: "HTTPS_PROXY", Value: "http://proxy:3128"}) {
		t.Errorf("job env = %v, want the operator's HTTPS_PROXY", ctr.Env)
	}
	g := sf.groupNamed(t, "lobby")
	if c := softwareReady(t, g); c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonSoftwarePreparing {
		t.Errorf("SoftwareReady = %s/%s, want False/Preparing", c.Status, c.Reason)
	}
	if g.Status.Software != nil {
		t.Errorf("status.software = %+v before the build is in the depot, want none", g.Status.Software)
	}
	if n := len(sf.listServers(t)); n != 0 {
		t.Fatalf("servers = %d before the build is in the depot, want 0", n)
	}
	if c := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionScalingLimited); c == nil ||
		c.Message != "scaling is not being decided: the group's software is not ready" {
		t.Errorf("ScalingLimited = %+v, want it to name the software as why nothing is decided", c)
	}

	m := sf.depot.put(software.Purpur, "26.3", "2661", shaA)
	sf.reconcileNamed(t, "lobby")

	g = sf.groupNamed(t, "lobby")
	sw := g.Status.Software
	if sw == nil || sw.Build != "2661" || sw.TreeDigest != digestOf(t, m) || sw.SHA256 != shaA ||
		sw.Image != testServerImage || sw.ResolvedAt == nil {
		t.Fatalf("status.software = %+v, want build 2661, the manifest's digest, its sha and the default image", sw)
	}
	if c := softwareReady(t, g); c.Status != metav1.ConditionTrue || c.Reason != spawneryv1alpha1.ReasonSoftwareInDepot {
		t.Errorf("SoftwareReady = %s/%s, want True/InDepot", c.Status, c.Reason)
	}
	if n := len(sf.listServers(t)); n == 0 {
		t.Error("no servers once the build is in the depot")
	}
}

func TestUpstreamDownBeforeTheFirstResolution(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.upstream.fail(errors.New("dial tcp: connection refused"))

	sf.reconcileNamed(t, "lobby")

	if jobs := sf.prepareJobs(t); len(jobs) != 0 {
		t.Errorf("jobs = %d with upstream down, want none", len(jobs))
	}
	if n := len(sf.listServers(t)); n != 0 {
		t.Errorf("servers = %d with upstream down, want none", n)
	}
	g := sf.groupNamed(t, "lobby")
	if c := softwareReady(t, g); c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonUpstreamUnreachable {
		t.Errorf("SoftwareReady = %s/%s, want False/UpstreamUnreachable", c.Status, c.Reason)
	}

	ready, requeue, err := sf.resolver.Reconcile(sf.ctx, g, g.Spec.Software, g.Spec.Image, &g.Status.Software, &g.Status.Conditions)
	if err != nil || ready || requeue <= 0 {
		t.Errorf("resolver = ready %v, requeue %s, err %v; want not ready with a requeue", ready, requeue, err)
	}
}

func TestUpstreamDownLaterKeepsTheBuild(t *testing.T) {
	sf := newSoftwareFixture(t)
	before := sf.resolved(t).Status.Software

	sf.upstream.fail(errors.New("upstream answered 503 Service Unavailable"))
	sf.clock.Advance(2 * time.Hour)
	sf.setMinReplicas(t, 2)
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	if after := g.Status.Software; after == nil || after.Build != before.Build ||
		after.TreeDigest != before.TreeDigest || !after.ResolvedAt.Equal(before.ResolvedAt) {
		t.Errorf("status.software = %+v after a failed refresh, want it unchanged from %+v", after, before)
	}
	if c := softwareReady(t, g); c.Reason != spawneryv1alpha1.ReasonUpstreamUnreachable {
		t.Errorf("SoftwareReady reason = %s, want UpstreamUnreachable", c.Reason)
	}
	if n := len(sf.listServers(t)); n != 2 {
		t.Errorf("servers = %d after raising minReplicas to 2, want 2: the group keeps its build and keeps sizing", n)
	}
}

// jobBlindClient answers NotFound for every Job, as a cache that has not seen
// another group's create yet would.
type jobBlindClient struct{ client.Client }

func (c jobBlindClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*batchv1.Job); ok {
		return apierrors.NewNotFound(batchv1.Resource("jobs"), key.Name)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestTwoGroupsOneJob(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolver.Client = jobBlindClient{sf.rc}
	second := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "survival", Namespace: sf.ns},
		Spec:       *sf.group.Spec.DeepCopy(),
	}
	if err := sf.c.Create(sf.ctx, second); err != nil {
		t.Fatal(err)
	}

	sf.reconcileNamed(t, "lobby")
	sf.reconcileNamed(t, "survival")

	if jobs := sf.prepareJobs(t); len(jobs) != 1 || jobs[0].Name != purpur2661.JobName() {
		t.Errorf("jobs = %d, want exactly %s", len(jobs), purpur2661.JobName())
	}
	for _, name := range []string{"lobby", "survival"} {
		if c := softwareReady(t, sf.groupNamed(t, name)); c.Reason != spawneryv1alpha1.ReasonSoftwarePreparing {
			t.Errorf("%s: SoftwareReady reason = %s, want Preparing", name, c.Reason)
		}
	}
}

func (sf *softwareFixture) markJob(t *testing.T, job *batchv1.Job, complete bool) {
	t.Helper()
	now := metav1.NewTime(sf.clock.Now())
	job.Status.StartTime = &now
	if complete {
		job.Status.Succeeded = 1
		job.Status.CompletionTime = &now
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue, Reason: "CompletionsReached", LastTransitionTime: now},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, Reason: "CompletionsReached", LastTransitionTime: now},
		}
	} else {
		job.Status.Failed = 3
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastTransitionTime: now},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastTransitionTime: now},
		}
	}
	if err := sf.c.Status().Update(sf.ctx, job); err != nil {
		t.Fatalf("mark the job complete=%v: %v", complete, err)
	}
}

func TestAFailedJobIsKeptForItsLogsThenRetried(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.reconcileNamed(t, "lobby")
	job := sf.job(t, purpur2661)
	if job == nil {
		t.Fatal("no job after the first pass")
	}
	sf.markJob(t, job, false)
	failedAt := sf.job(t, purpur2661).Status.Conditions[1].LastTransitionTime.Time

	sf.reconcileNamed(t, "lobby")
	sf.clock.Advance(9 * time.Minute)
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	c := softwareReady(t, g)
	logs := fmt.Sprintf("kubectl logs -n %s job/%s", testOperatorNamespace, purpur2661.JobName())
	retry := failedAt.Add(10 * time.Minute).UTC().Format(time.RFC3339)
	if c.Reason != spawneryv1alpha1.ReasonPreparationFailed || !strings.Contains(c.Message, logs) ||
		!strings.Contains(c.Message, "tried again at "+retry) {
		t.Errorf("SoftwareReady = %s: %q, want PreparationFailed naming %q and the retry at %s", c.Reason, c.Message, logs, retry)
	}
	if after := sf.job(t, purpur2661); after == nil || after.UID != job.UID || !after.DeletionTimestamp.IsZero() {
		t.Error("the failed job was deleted or recreated inside its cooldown; it is kept for its logs")
	}
	if n := len(sf.listServers(t)); n != 0 {
		t.Errorf("servers = %d with the preparation failed, want 0", n)
	}

	sf.clock.Advance(time.Minute)
	sf.reconcileNamed(t, "lobby")
	if after := sf.job(t, purpur2661); after != nil && after.UID == job.UID && after.DeletionTimestamp.IsZero() {
		t.Fatal("the failed job is still there ten minutes after it failed")
	}
	if c := softwareReady(t, sf.groupNamed(t, "lobby")); c.Reason != spawneryv1alpha1.ReasonSoftwarePreparing {
		t.Errorf("SoftwareReady reason = %s after the failed job was deleted, want Preparing", c.Reason)
	}

	sf.reconcileNamed(t, "lobby")
	if again := sf.job(t, purpur2661); again == nil || again.UID == job.UID {
		t.Error("no new job prepares the build after the failed one was deleted")
	}
}

func TestACompletedJobGoesOnceItsBuildIsInTheDepot(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.reconcileNamed(t, "lobby")
	job := sf.job(t, purpur2661)
	if job == nil {
		t.Fatal("no job after the first pass")
	}
	sf.markJob(t, job, true)
	sf.depot.put(software.Purpur, "26.3", "2661", shaA)

	sf.reconcileNamed(t, "lobby")

	if after := sf.job(t, purpur2661); after != nil && after.DeletionTimestamp.IsZero() {
		t.Error("the completed job is still there once the depot holds its build")
	}
	if c := softwareReady(t, sf.groupNamed(t, "lobby")); c.Reason != spawneryv1alpha1.ReasonSoftwareInDepot {
		t.Errorf("SoftwareReady reason = %s, want InDepot", c.Reason)
	}
}

func TestARunningJobStaysWhenItsBuildIsInTheDepot(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.reconcileNamed(t, "lobby")
	job := sf.job(t, purpur2661)
	if job == nil {
		t.Fatal("no job after the first pass")
	}
	sf.depot.put(software.Purpur, "26.3", "2661", shaA)

	sf.reconcileNamed(t, "lobby")

	if after := sf.job(t, purpur2661); after == nil || after.UID != job.UID || !after.DeletionTimestamp.IsZero() {
		t.Error("a job that has not finished was deleted")
	}
}

// jobRefusingClient refuses every Job create, as an admission webhook or a
// ResourceQuota would.
type jobRefusingClient struct{ client.Client }

func (c jobRefusingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if _, ok := obj.(*batchv1.Job); ok {
		return apierrors.NewForbidden(batchv1.Resource("jobs"), obj.GetName(), errors.New("exceeded quota: jobs"))
	}
	return c.Client.Create(ctx, obj, opts...)
}

func TestARefusedJobStillReconcilesTheGroup(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolver.Client = jobRefusingClient{sf.rc}

	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	c := softwareReady(t, g)
	if c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonPreparationRefused ||
		!strings.Contains(c.Message, "exceeded quota: jobs") || !strings.Contains(c.Message, purpur2661.JobName()) {
		t.Errorf("SoftwareReady = %s/%s: %q, want False/PreparationRefused naming the job and the error", c.Status, c.Reason, c.Message)
	}
	if g.Status.ObservedGeneration != g.Generation {
		t.Errorf("status.observedGeneration = %d, want %d: the pass went on to write the status", g.Status.ObservedGeneration, g.Generation)
	}
	if meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionAccepted) == nil {
		t.Error("no Accepted condition: the pass stopped before judging the group")
	}
}

func TestARefusedJobKeepsAResolvedGroupsServers(t *testing.T) {
	sf := newSoftwareFixture(t)
	before := sf.resolved(t).Status.Software
	servers := len(sf.listServers(t))
	sf.resolver.Client = jobRefusingClient{sf.rc}
	sf.upstream.answer(software.Purpur, "26.3", software.Latest, "2662", "")
	sf.clock.Advance(2 * time.Hour)
	sf.setMinReplicas(t, int32(servers+1))

	res := sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	if after := g.Status.Software; after == nil || after.Build != before.Build || after.TreeDigest != before.TreeDigest {
		t.Errorf("status.software = %+v, want it kept at %+v", after, before)
	}
	if c := softwareReady(t, g); c.Status != metav1.ConditionTrue || c.Reason != spawneryv1alpha1.ReasonPreparationRefused {
		t.Errorf("SoftwareReady = %s/%s: %q, want True/PreparationRefused while 2661 serves", c.Status, c.Reason, c.Message)
	}
	if n := len(sf.listServers(t)); n != servers+1 {
		t.Errorf("servers = %d, want %d: the group keeps sizing on its old build", n, servers+1)
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > preparingRequeue {
		t.Errorf("requeue = %s, want at most %s to try the job again", res.RequeueAfter, preparingRequeue)
	}
}

func TestADepotBuildUpstreamDisownsIsNotStarted(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.upstream.answer(software.Purpur, "26.3", software.Latest, "2661", shaB)
	sf.depot.put(software.Purpur, "26.3", "2661", shaA)

	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	c := softwareReady(t, g)
	if c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonDigestMismatch ||
		!strings.Contains(c.Message, shaA) || !strings.Contains(c.Message, shaB) {
		t.Errorf("SoftwareReady = %s/%s: %q, want False/DigestMismatch naming both digests", c.Status, c.Reason, c.Message)
	}
	if g.Status.Software != nil {
		t.Errorf("status.software = %+v, want none for a build upstream does not publish", g.Status.Software)
	}
	if n := len(sf.listServers(t)); n != 0 {
		t.Errorf("servers = %d, want 0", n)
	}
}

func TestLatestMovesOnlyOnceTheNewBuildIsInTheDepot(t *testing.T) {
	sf := newSoftwareFixture(t)
	before := sf.resolved(t).Status.Software
	hashes := podHashes(sf.listServers(t))

	sf.upstream.answer(software.Purpur, "26.3", software.Latest, "2662", "")
	sf.clock.Advance(time.Hour + time.Minute)
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	if g.Status.Software.Build != "2661" || g.Status.Software.TreeDigest != before.TreeDigest {
		t.Errorf("status.software = %+v while 2662 is not in the depot, want 2661 kept", g.Status.Software)
	}
	if sf.job(t, software.Ref{Type: software.Purpur, Version: "26.3", Build: "2662"}) == nil {
		t.Error("no job prepares 2662")
	}
	if got := podHashes(sf.listServers(t)); !slices.Equal(got, hashes) {
		t.Errorf("server hashes = %v while 2662 is prepared, want them unchanged at %v", got, hashes)
	}

	m := sf.depot.put(software.Purpur, "26.3", "2662", shaB)
	sf.reconcileNamed(t, "lobby")

	g = sf.groupNamed(t, "lobby")
	if g.Status.Software.Build != "2662" || g.Status.Software.TreeDigest != digestOf(t, m) {
		t.Errorf("status.software = %+v once 2662 is in the depot, want 2662", g.Status.Software)
	}
}

func TestAVersionChangeKeepsTheOldBuildUntilTheNewOneIsInTheDepot(t *testing.T) {
	sf := newSoftwareFixture(t)
	before := sf.resolved(t).Status.Software
	hashes := podHashes(sf.listServers(t))
	servers := len(sf.listServers(t))

	sf.upstream.answer(software.Purpur, "1.21.11", software.Latest, "2568", "")
	sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) {
		g.Spec.Software.Version = "1.21.11"
		g.Spec.Scaling.MinReplicas = int32(servers) + 1
	})
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	if g.Status.Software.Version != "26.3" || g.Status.Software.TreeDigest != before.TreeDigest {
		t.Errorf("status.software = %+v while 1.21.11 is not in the depot, want 26.3 build 2661 kept", g.Status.Software)
	}
	if got := podHashes(sf.listServers(t)); !slices.Equal(got, hashes) {
		t.Errorf("server hashes = %v, want them unchanged at %v", got, hashes)
	}
	if n := len(sf.listServers(t)); n != servers {
		t.Errorf("servers = %d, want %d: no server is built from the old version for a group that asks for another", n, servers)
	}
	if sf.job(t, software.Ref{Type: software.Purpur, Version: "1.21.11", Build: "2568"}) == nil {
		t.Error("no job prepares 1.21.11 build 2568")
	}

	sf.depot.put(software.Purpur, "1.21.11", "2568", shaB)
	sf.reconcileNamed(t, "lobby")

	g = sf.groupNamed(t, "lobby")
	if g.Status.Software.Version != "1.21.11" || g.Status.Software.Build != "2568" {
		t.Errorf("status.software = %+v once 1.21.11 is in the depot, want 1.21.11 build 2568", g.Status.Software)
	}
}

func TestAPinnedDigestThatDoesNotMatchStopsTheGroup(t *testing.T) {
	t.Run("upstream publishes the digest", func(t *testing.T) {
		sf := newSoftwareFixture(t)
		sf.upstream.answer(software.Paper, "26.3", software.Latest, "271", shaB)
		sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) {
			g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
				Type: spawneryv1alpha1.SoftwarePaper, Version: "26.3", Build: software.Latest, SHA256: shaA,
			}
		})

		sf.reconcileNamed(t, "lobby")

		if c := softwareReady(t, sf.groupNamed(t, "lobby")); c.Reason != spawneryv1alpha1.ReasonDigestMismatch {
			t.Errorf("SoftwareReady reason = %s, want DigestMismatch", c.Reason)
		}
		if jobs := sf.prepareJobs(t); len(jobs) != 0 {
			t.Errorf("jobs = %d for a build the pin refuses, want none", len(jobs))
		}
		if n := len(sf.listServers(t)); n != 0 {
			t.Errorf("servers = %d, want 0", n)
		}
	})
	t.Run("only the depot knows the digest", func(t *testing.T) {
		sf := newSoftwareFixture(t)
		sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) { g.Spec.Software.SHA256 = shaA })
		sf.depot.put(software.Purpur, "26.3", "2661", shaB)

		sf.reconcileNamed(t, "lobby")

		g := sf.groupNamed(t, "lobby")
		if c := softwareReady(t, g); c.Reason != spawneryv1alpha1.ReasonDigestMismatch {
			t.Errorf("SoftwareReady reason = %s, want DigestMismatch", c.Reason)
		}
		if g.Status.Software != nil {
			t.Errorf("status.software = %+v, want none for a refused build", g.Status.Software)
		}
		if n := len(sf.listServers(t)); n != 0 {
			t.Errorf("servers = %d, want 0", n)
		}
	})
}

func TestAnUntestedVersionWarnsOnce(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.upstream.answer(software.Folia, "26.3", software.Latest, "7", shaA)
	sf.depot.put(software.Folia, "26.3", "7", shaA)
	sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) {
		g.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
			Type: spawneryv1alpha1.SoftwareFolia, Version: "26.3", Build: software.Latest,
		}
	})

	sf.reconcileNamed(t, "lobby")
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	c := meta.FindStatusCondition(g.Status.Conditions, spawneryv1alpha1.ConditionSoftwareTested)
	want := "spawnery tests no version of folia; this version is untested and nothing is guaranteed"
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonUntested || c.Message != want {
		t.Errorf("SoftwareTested = %+v, want False/Untested %q", c, want)
	}
	if g.Status.Software == nil || g.Status.Software.Tested {
		t.Errorf("status.software = %+v, want tested false", g.Status.Software)
	}
	if n := scalingEvents(sf.rec, spawneryv1alpha1.EventUntestedSoftware); n != 1 {
		t.Errorf("UntestedSoftware events = %d over two passes, want 1", n)
	}
}

func TestTheUntestedMessageNamesTheTestedVersions(t *testing.T) {
	want := "spawnery tests paper on " + software.TestedSummary(software.Paper) +
		"; this version is untested and nothing is guaranteed"
	if got := untestedMessage(software.Paper); got != want || software.TestedSummary(software.Paper) == "" {
		t.Errorf("untestedMessage(paper) = %q, want %q", got, want)
	}
}

func TestAnOperatorUpgradeMovesTheDefaultImage(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolved(t)

	sf.resolver.ServerImage = "ghcr.io/spawnery/server:0.39.0"
	sf.reconcileNamed(t, "lobby")
	if got := sf.groupNamed(t, "lobby").Status.Software.Image; got != "ghcr.io/spawnery/server:0.39.0" {
		t.Errorf("status.software.image = %q after the default moved, want it to follow", got)
	}

	sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) { g.Spec.Image = "registry.example/server:own" })
	sf.reconcileNamed(t, "lobby")
	sf.resolver.ServerImage = "ghcr.io/spawnery/server:0.40.0"
	sf.reconcileNamed(t, "lobby")
	if got := sf.groupNamed(t, "lobby").Status.Software.Image; got != "registry.example/server:own" {
		t.Errorf("status.software.image = %q with spec.image set, want spec.image", got)
	}
}

func TestAGroupWithoutSoftwareGetsNoSoftwareConditions(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolved(t)

	sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) {
		g.Spec.Software = nil
		g.Spec.Image = "ghcr.io/spawnery/paper:1.21.4-0.1.0"
	})
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	if g.Status.Software != nil {
		t.Errorf("status.software = %+v without spec.software, want none", g.Status.Software)
	}
	for _, ct := range []string{spawneryv1alpha1.ConditionSoftwareReady, spawneryv1alpha1.ConditionSoftwareTested} {
		if c := meta.FindStatusCondition(g.Status.Conditions, ct); c != nil {
			t.Errorf("%s = %+v without spec.software, want none", ct, c)
		}
	}
	if sf.upstream.calls != 1 {
		t.Errorf("upstream lookups = %d, want only the one that resolved the group", sf.upstream.calls)
	}
}

func TestTheSoftwareStatusSurvivesTheStatusSubresource(t *testing.T) {
	f := newFixture(t)
	at := metav1.NewTime(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC))
	want := &spawneryv1alpha1.SoftwareStatus{
		Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: "2661",
		SHA256: shaA, TreeDigest: shaB, Image: testServerImage, Tested: true, ResolvedAt: &at,
	}
	group := &spawneryv1alpha1.ServerGroup{}
	if err := f.c.Get(f.ctx, types.NamespacedName{Name: f.group.Name, Namespace: f.ns}, group); err != nil {
		t.Fatal(err)
	}
	group.Status.Software = want.DeepCopy()
	if err := f.c.Status().Update(f.ctx, group); err != nil {
		t.Fatalf("write status.software: %v", err)
	}
	read := &spawneryv1alpha1.ServerGroup{}
	if err := f.c.Get(f.ctx, types.NamespacedName{Name: f.group.Name, Namespace: f.ns}, read); err != nil {
		t.Fatal(err)
	}
	if got := read.Status.Software; got == nil || !got.ResolvedAt.Equal(&at) || got.Type != want.Type ||
		got.Version != want.Version || got.Build != want.Build || got.SHA256 != want.SHA256 ||
		got.TreeDigest != want.TreeDigest || got.Image != want.Image || got.Tested != want.Tested {
		t.Errorf("status.software read back as %+v, want %+v", got, want)
	}

	f.createSoftwareProxyGroup("gateway", &spawneryv1alpha1.SoftwareStatus{
		Type: spawneryv1alpha1.SoftwareVelocity, Version: "3.5.0-SNAPSHOT", Build: "512",
		SHA256: shaA, TreeDigest: shaB, Image: testProxyImage, ResolvedAt: &at,
	})
	if got := f.proxyGroup("gateway").Status.Software; got == nil || got.Build != "512" || got.SHA256 != shaA ||
		got.TreeDigest != shaB || got.Image != testProxyImage || !got.ResolvedAt.Equal(&at) {
		t.Errorf("proxy group status.software read back as %+v", got)
	}
}

// A proxy group waiting for its software keeps removing what must go.
func TestAProxyGroupWaitingForItsSoftwareStillScalesDownAndDrains(t *testing.T) {
	setup := func(t *testing.T) (*fixture, *ProxyGroupReconciler, []corev1.Pod) {
		sf := newSoftwareFixture(t)
		f := sf.fixture
		r := proxyGroupReconciler(f)
		sf.upstream.answer(software.Velocity, "4.3.2-SNAPSHOT", "59", "59", shaA)
		r.Software = &SoftwareResolver{
			Client: f.rc, Upstream: sf.upstream, Depot: sf.depot, Recorder: r.Recorder,
			OperatorNamespace: testOperatorNamespace, DepotEndpoint: testDepotEndpoint,
			ServerImage: testServerImage, ProxyImage: testProxyImage,
			Refresh: time.Hour, Clock: f.clock.Now,
		}
		f.createProxyGroup("gateway")
		f.reconcileProxyGroup(r, "gateway")
		pods := f.proxyPods("gateway")
		if len(pods) != 2 {
			t.Fatalf("proxy pods = %d, want 2 to start from", len(pods))
		}
		sortPodsOldestFirst(pods)

		group := f.proxyGroup("gateway")
		group.Spec.Image = ""
		group.Spec.Software = &spawneryv1alpha1.SoftwareSpec{
			Type: spawneryv1alpha1.SoftwareVelocity, Version: "4.3.2-SNAPSHOT", Build: "59",
		}
		if err := f.c.Update(f.ctx, group); err != nil {
			t.Fatal(err)
		}
		f.reconcileProxyGroup(r, "gateway")
		if c := meta.FindStatusCondition(f.proxyGroup("gateway").Status.Conditions,
			spawneryv1alpha1.ConditionSoftwareReady); c == nil || c.Reason != spawneryv1alpha1.ReasonSoftwarePreparing {
			t.Fatalf("SoftwareReady = %+v, want Preparing", c)
		}
		for _, p := range f.proxyPods("gateway") {
			if _, dated := drainingSince(&p); dated {
				t.Fatalf("pod %s was marked while the group's software is not ready; nothing can replace it", p.Name)
			}
		}
		return f, r, pods
	}

	t.Run("scale-down", func(t *testing.T) {
		f, r, _ := setup(t)
		f.setProxyReplicas("gateway", 1)
		f.reconcileProxyGroup(r, "gateway")

		after := f.proxyPods("gateway")
		if len(after) != 2 {
			t.Errorf("proxy pods = %d, want the 2 there were: none may be created", len(after))
		}
		var marked int
		for _, p := range after {
			if _, dated := drainingSince(&p); dated {
				marked++
			}
		}
		if marked != 1 {
			t.Errorf("marked proxies = %d after scaling to 1, want 1", marked)
		}
	})

	t.Run("departing node", func(t *testing.T) {
		f, r, pods := setup(t)
		going := f.ensureNode(t, "node-going-"+f.ns, false)
		f.bindPodToNode(t, &pods[0], going.Name)
		f.ensureNode(t, going.Name, true)

		f.reconcileProxyGroup(r, "gateway")

		after := f.proxyPods("gateway")
		if len(after) != 2 {
			t.Errorf("proxy pods = %d, want the 2 there were: none may be created", len(after))
		}
		for _, p := range after {
			_, dated := drainingSince(&p)
			if p.Name == pods[0].Name && !dated {
				t.Errorf("the proxy on the departing node carries no draining mark")
			}
			if p.Name != pods[0].Name && dated {
				t.Errorf("proxy %s was marked; only the departing node's should be", p.Name)
			}
		}
	})
}

func TestABuildTheDepotLostIsPreparedAgainBeforeNewServers(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.upstream.answer(software.Purpur, "26.3", "2661", "2661", "")
	sf.editGroup(t, func(g *spawneryv1alpha1.ServerGroup) { g.Spec.Software.Build = "2661" })
	before := sf.resolved(t).Status.Software
	servers := len(sf.listServers(t))

	sf.depot.lose(purpur2661.Key())
	sf.depot.fail(nil)
	sf.clock.Advance(depotRecheck)
	sf.setMinReplicas(t, int32(servers)+1)
	sf.reconcileNamed(t, "lobby")

	g := sf.groupNamed(t, "lobby")
	if c := softwareReady(t, g); c.Status != metav1.ConditionFalse || c.Reason != spawneryv1alpha1.ReasonSoftwarePreparing ||
		!strings.Contains(c.Message, "no new one starts") {
		t.Errorf("SoftwareReady = %s/%s %q with the build gone from the depot, want False/Preparing saying no new server starts",
			c.Status, c.Reason, c.Message)
	}
	if n := sf.depot.callsFor(purpur2661.Key()); n != 1 {
		t.Errorf("depot reads of %s = %d in one pass, want 1", purpur2661.Key(), n)
	}
	if sf.job(t, purpur2661) == nil {
		t.Error("no job prepares the lost build again")
	}
	if g.Status.Software.TreeDigest != before.TreeDigest {
		t.Errorf("status.software = %+v, want the build the running servers use kept", g.Status.Software)
	}
	if n := len(sf.listServers(t)); n != servers {
		t.Errorf("servers = %d, want %d: a new pod could not fetch a build the depot lacks", n, servers)
	}

	sf.depot.put(software.Purpur, "26.3", "2661", shaA)
	sf.reconcileNamed(t, "lobby")

	if c := softwareReady(t, sf.groupNamed(t, "lobby")); c.Status != metav1.ConditionTrue {
		t.Errorf("SoftwareReady = %s/%s once the build is back, want True", c.Status, c.Reason)
	}
	if n := len(sf.listServers(t)); n != servers+1 {
		t.Errorf("servers = %d once the build is back, want %d", n, servers+1)
	}
}

func TestADepotThatCannotBeReadKeepsAReadyGroupReady(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolved(t)
	servers := len(sf.listServers(t))
	key := purpur2661.Key()

	sf.depot.fail(errors.New("dial tcp 10.43.0.9:8080: i/o timeout"))
	sf.clock.Advance(depotRecheck)
	sf.reconcileNamed(t, "lobby")

	first := *softwareReady(t, sf.groupNamed(t, "lobby"))
	if first.Status != metav1.ConditionTrue || first.Reason != spawneryv1alpha1.ReasonDepotUnreachable {
		t.Errorf("SoftwareReady = %s/%s, want True/DepotUnreachable: the running build was in the depot", first.Status, first.Reason)
	}
	if n := sf.depot.callsFor(key); n != 1 {
		t.Errorf("depot reads of %s = %d in one pass, want 1", key, n)
	}

	sf.clock.Advance(preparingRequeue / 2)
	sf.setMinReplicas(t, int32(servers)+1)
	sf.reconcileNamed(t, "lobby")

	second := *softwareReady(t, sf.groupNamed(t, "lobby"))
	if second.Status != metav1.ConditionTrue || !second.LastTransitionTime.Equal(&first.LastTransitionTime) {
		t.Errorf("SoftwareReady = %+v on the second pass, want it unchanged from %+v", second, first)
	}
	if n := sf.depot.callsFor(key); n != 1 {
		t.Errorf("depot reads of %s = %d within the error window, want still 1", key, n)
	}
	if n := len(sf.listServers(t)); n != servers+1 {
		t.Errorf("servers = %d, want %d: the group stays ready", n, servers+1)
	}

	sf.clock.Advance(preparingRequeue)
	sf.reconcileNamed(t, "lobby")
	if n := sf.depot.callsFor(key); n != 2 {
		t.Errorf("depot reads of %s = %d once the error window passed, want 2", key, n)
	}
}

// The error window starts when the failed read returns, or a read that takes
// as long as the window would never be believed.
func TestASlowFailingDepotIsNotAskedAgainInsideTheWindow(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.resolved(t)
	key := purpur2661.Key()

	sf.depot.fail(errors.New("context deadline exceeded"))
	// The depot client's own timeout in cmd/spawnery-operator.
	sf.depot.slow = func(context.Context) { sf.clock.Advance(10 * time.Second) }
	sf.clock.Advance(depotRecheck)
	sf.reconcileNamed(t, "lobby")
	if n := sf.depot.callsFor(key); n != 1 {
		t.Fatalf("depot reads of %s = %d in one pass, want 1", key, n)
	}

	sf.clock.Advance(preparingRequeue / 2)
	sf.reconcileNamed(t, "lobby")
	if n := sf.depot.callsFor(key); n != 1 {
		t.Errorf("depot reads of %s = %d inside the error window after a slow failure, want still 1", key, n)
	}
}

func TestADepotReadIsCutOffAtItsOwnTimeout(t *testing.T) {
	sf := newSoftwareFixture(t)
	var left time.Duration
	cancelled := false
	sf.depot.slow = func(ctx context.Context) {
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		select {
		case <-ctx.Done():
			cancelled = true
		case <-time.After(3 * depotReadTimeout):
		}
	}

	_, _, _ = sf.resolver.manifest(sf.ctx, purpur2661.Key())

	if !cancelled || left <= 0 || left > depotReadTimeout {
		t.Errorf("the read had %s left and was cancelled = %v, want it cut off within %s", left, cancelled, depotReadTimeout)
	}
}

func TestResolvedAtIsWhenUpstreamAnswered(t *testing.T) {
	sf := newSoftwareFixture(t)
	asked := sf.clock.Now()
	sf.reconcileNamed(t, "lobby")

	sf.clock.Advance(50 * time.Minute)
	sf.depot.put(software.Purpur, "26.3", "2661", shaA)
	sf.reconcileNamed(t, "lobby")

	got := sf.groupNamed(t, "lobby").Status.Software
	if got == nil || got.ResolvedAt == nil || !got.ResolvedAt.Time.Equal(asked) {
		t.Fatalf("status.software = %+v, want resolvedAt %s, when upstream answered", got, asked)
	}
	sf.clock.Advance(10 * time.Minute)
	sf.reconcileNamed(t, "lobby")
	if sf.upstream.calls != 2 {
		t.Errorf("upstream lookups = %d an hour after the first, want the refresh to have asked again", sf.upstream.calls)
	}
}

// The Server controller is the gate for an on-demand member's pod.
func TestAnOnDemandMemberWaitsForItsGroupsSoftware(t *testing.T) {
	sf := newSoftwareFixture(t)
	sf.depot.put(software.Purpur, "26.3", "2661", shaA)
	group := &spawneryv1alpha1.ServerGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "private-servers", Namespace: sf.ns},
		Spec: spawneryv1alpha1.ServerGroupSpec{
			NetworkRef:   spawneryv1alpha1.ObjectRef{Name: sf.network.Name},
			Type:         spawneryv1alpha1.ServerGroupOnDemand,
			MaxPlayers:   10,
			MaxInstances: ptr.To[int32](50),
			Storage:      &spawneryv1alpha1.StorageSpec{Size: resource.MustParse("2Gi")},
			Software: &spawneryv1alpha1.SoftwareSpec{
				Type: spawneryv1alpha1.SoftwarePurpur, Version: "26.3", Build: software.Latest,
			},
		},
	}
	if err := sf.c.Create(sf.ctx, group); err != nil {
		t.Fatal(err)
	}
	sf.reconcileNamed(t, group.Name)
	edit := func(change func(*spawneryv1alpha1.SoftwareSpec)) {
		t.Helper()
		g := sf.groupNamed(t, group.Name)
		change(g.Spec.Software)
		if err := sf.c.Update(sf.ctx, g); err != nil {
			t.Fatal(err)
		}
		sf.reconcileNamed(t, group.Name)
	}
	refused := func(name string) {
		t.Helper()
		sf.reconcile(name)
		if n := sf.podsOf(t, name); n != 0 {
			t.Fatalf("%d pod(s) for %s, want none", n, name)
		}
		cond := meta.FindStatusCondition(sf.server(name).Status.Conditions, spawneryv1alpha1.ConditionAccepted)
		if cond == nil || cond.Reason != ReasonSoftwareNotReady || !strings.Contains(cond.Message, "software is not ready") {
			t.Fatalf("Accepted = %+v, want %s naming the software", cond, ReasonSoftwareNotReady)
		}
	}

	sf.upstream.answer(software.Purpur, "1.21.11", software.Latest, "2568", "")
	edit(func(s *spawneryv1alpha1.SoftwareSpec) { s.Version = "1.21.11" })
	first := sf.createOnDemandMember(t, group, "c0ffee")
	refused(first.Name)

	sf.depot.put(software.Purpur, "1.21.11", "2568", shaA)
	sf.reconcileNamed(t, group.Name)
	sf.reconcile(first.Name)
	if n := sf.podsOf(t, first.Name); n != 1 {
		t.Fatalf("%d pod(s) once 1.21.11 is in the depot, want 1", n)
	}

	edit(func(s *spawneryv1alpha1.SoftwareSpec) { s.SHA256 = shaB })
	second := sf.createOnDemandMember(t, group, "decaf")
	refused(second.Name)
}
