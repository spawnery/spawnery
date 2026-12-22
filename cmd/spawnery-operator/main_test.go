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

package main

import (
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/controller"
	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/testenv"
	"github.com/spawnery/spawnery/internal/webserver"
)

// certs.ServingDNSNames issues exactly this name among its four.
func TestAgentEndpointMatchesTheServingName(t *testing.T) {
	got := agentEndpoint("spawnery-system")
	if want := "spawnery-operator.spawnery-system.svc:9443"; got != want {
		t.Errorf("agentEndpoint = %q, want %q", got, want)
	}
}

func TestValidateAgentFlags(t *testing.T) {
	tests := []struct {
		name         string
		namespace    string
		renewAfter   time.Duration
		hardDeadline time.Duration
		wantErr      bool
	}{
		{"the deployment defaults", "spawnery-system", 8 * time.Minute, 10 * time.Minute, false},
		{"no namespace", "", 8 * time.Minute, 10 * time.Minute, true},
		{"renewal at the deadline", "spawnery-system", 10 * time.Minute, 10 * time.Minute, true},
		{"renewal past the deadline", "spawnery-system", 12 * time.Minute, 10 * time.Minute, true},
		{"a deadline past the token's lifetime", "spawnery-system", 8 * time.Minute, 24 * time.Hour, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAgentFlags(tc.namespace, tc.renewAfter, tc.hardDeadline)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateAgentFlags = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestSoftwareFlags(t *testing.T) {
	const img, proxy = "ghcr.io/spawnery/server:0.38.1", "ghcr.io/spawnery/proxy:0.38.1"
	tests := []struct {
		name     string
		endpoint string
		set      bool
		server   string
		proxy    string
		refresh  time.Duration
		want     string
	}{
		{"unset derives from the namespace", "", false, img, proxy, time.Hour, "http://spawnery-depot.spawnery-system.svc:8080"},
		{"set wins", "http://depot.example:8080", true, img, proxy, time.Hour, "http://depot.example:8080"},
		{"set to empty", "", true, img, proxy, time.Hour, ""},
		{"no server image", "", false, "", proxy, time.Hour, ""},
		{"no proxy image", "", false, img, "", time.Hour, ""},
		{"no refresh interval", "", false, img, proxy, 0, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := softwareFlags(tc.endpoint, tc.set, "spawnery-system", tc.server, tc.proxy, tc.refresh)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("softwareFlags = %q, want a refusal", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("softwareFlags = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestTheChartProjectsTheDepotTokenWhereTheOperatorReadsIt(t *testing.T) {
	raw, err := os.ReadFile(testenv.RepoPath(t, "charts/spawnery/templates/deployment.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"mountPath: " + filepath.Dir(operatorDepotToken),
		"path: " + filepath.Base(operatorDepotToken),
		"audience: " + depot.TokenAudience,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("charts/spawnery/templates/deployment.yaml lacks %q; the operator reads its depot token at %s",
				want, operatorDepotToken)
		}
	}
}

// The Role grants Jobs in the operator's namespace only, so an informer
// anywhere else would retry forbidden lists forever.
func TestThePrepareJobCacheStaysInTheOperatorNamespace(t *testing.T) {
	opts := managerOptions(managerFlags{operatorNamespace: "spawnery-system", watchNamespace: "minecraft"})
	for obj, by := range opts.Cache.ByObject {
		if _, ok := obj.(*batchv1.Job); !ok {
			continue
		}
		if !reflect.DeepEqual(slices.Collect(maps.Keys(by.Namespaces)), []string{"spawnery-system"}) {
			t.Errorf("the Job cache covers %v, want only spawnery-system", slices.Collect(maps.Keys(by.Namespaces)))
		}
		if by.Label == nil || !by.Label.Matches(labels.Set(podspec.PrepareJobLabels())) {
			t.Errorf("the Job cache selects %v, want the prepare Jobs", by.Label)
		}
		return
	}
	t.Fatal("the manager's cache has no entry for Jobs; it would watch them cluster-wide")
}

func TestTheManagerReleasesTheLeaseWithinTheGracePeriod(t *testing.T) {
	opts := managerOptions(managerFlags{leaderElect: true, operatorNamespace: "spawnery-system"})
	if !opts.LeaderElectionReleaseOnCancel {
		t.Error("LeaderElectionReleaseOnCancel is off: a stopping leader keeps the lease and " +
			"the standby waits out its whole duration before it takes over")
	}
	if opts.GracefulShutdownTimeout == nil || *opts.GracefulShutdownTimeout != 7*time.Second {
		t.Errorf("GracefulShutdownTimeout = %v, want 7s. The lease is released only after the "+
			"runnables have stopped, and the chart's terminationGracePeriodSeconds: 10 sends "+
			"SIGKILL after ten seconds; controller-runtime's 30s default would let SIGKILL "+
			"come first, so the lease would never be released", opts.GracefulShutdownTimeout)
	}
}

func TestAStandbyWarmsItsControllers(t *testing.T) {
	opts := managerOptions(managerFlags{leaderElect: true, operatorNamespace: "spawnery-system"})
	if opts.Controller.EnableWarmup == nil || !*opts.Controller.EnableWarmup {
		t.Error("Controller.EnableWarmup is not on: a standby's cache holds no informer, and a " +
			"takeover lists every watched type afresh before the first agent is admitted")
	}
}

func TestTheLeaseGuardChecksTheManagersLease(t *testing.T) {
	opts := managerOptions(managerFlags{leaderElect: true, operatorNamespace: "spawnery-system"})
	g := leaseGuard(nil, "spawnery-system", "op-a")
	if g.Lease != opts.LeaderElectionID {
		t.Errorf("the lease guard reads Lease %q, the manager holds %q: the guard would "+
			"never find this process as holder and would stop the manager", g.Lease, opts.LeaderElectionID)
	}
	if g.Namespace != opts.LeaderElectionNamespace {
		t.Errorf("the lease guard looks for the Lease in %q, the manager writes it to %q",
			g.Namespace, opts.LeaderElectionNamespace)
	}
}

func TestThePublisherChecksTheManagersLease(t *testing.T) {
	opts := managerOptions(managerFlags{leaderElect: true, operatorNamespace: "spawnery-system"})
	p := agentPublisher(nil, "spawnery-system", agentendpoint.Identity{}, nil, true)
	if p.Lease != opts.LeaderElectionID {
		t.Errorf("the publisher reads Lease %q, the manager holds %q: the publisher would never "+
			"see itself as the holder and would publish nothing, without an error anywhere "+
			"but its log", p.Lease, opts.LeaderElectionID)
	}
	if p.Namespace != opts.LeaderElectionNamespace {
		t.Errorf("the publisher looks for the Lease in %q, the manager writes it to %q",
			p.Namespace, opts.LeaderElectionNamespace)
	}
}

func TestWithoutLeaderElectionThePublisherReadsNoLease(t *testing.T) {
	if p := agentPublisher(nil, "spawnery-system", agentendpoint.Identity{}, nil, false); p.Lease != "" {
		t.Errorf("the publisher reads Lease %q with leader election off: no Lease exists then, "+
			"so the agent Service would never get an endpoint", p.Lease)
	}
}

func TestPodIdentityNeedsTheDownwardAPI(t *testing.T) {
	full := map[string]string{
		"POD_NAME":  "spawnery-operator-7d9f-abcde",
		"POD_UID":   "0b6c2a8e-1111-2222-3333-444455556666",
		"POD_IPS":   "10.244.1.7,fd00::7",
		"NODE_NAME": "worker-1",
	}
	for _, missing := range []string{"POD_NAME", "POD_UID", "POD_IPS"} {
		t.Run("without "+missing, func(t *testing.T) {
			env := maps.Clone(full)
			delete(env, missing)
			_, err := podIdentity(func(k string) string { return env[k] })
			if err == nil {
				t.Fatalf("podIdentity without %s returned no error", missing)
			}
			if !strings.Contains(err.Error(), missing) {
				t.Errorf("error = %q, want it to name %s", err, missing)
			}
		})
	}

	t.Run("with everything", func(t *testing.T) {
		got, err := podIdentity(func(k string) string { return full[k] })
		if err != nil {
			t.Fatalf("podIdentity: %v", err)
		}
		hostname, err := os.Hostname()
		if err != nil {
			t.Fatalf("os.Hostname: %v", err)
		}
		want := agentendpoint.Identity{
			Name:     "spawnery-operator-7d9f-abcde",
			Hostname: hostname,
			Node:     "worker-1",
			UID:      types.UID("0b6c2a8e-1111-2222-3333-444455556666"),
			IPs:      []string{"10.244.1.7", "fd00::7"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("podIdentity = %+v, want %+v", got, want)
		}
	})

	t.Run("with an address that is none", func(t *testing.T) {
		env := maps.Clone(full)
		env["POD_IPS"] = "10.244.1.7,not-an-ip"
		if _, err := podIdentity(func(k string) string { return env[k] }); err == nil ||
			!strings.Contains(err.Error(), "POD_IPS") {
			t.Errorf("podIdentity with a bad POD_IPS = %v, want an error naming POD_IPS", err)
		}
	})
}

func TestTaintKeysSetRejectsEmpty(t *testing.T) {
	var keys taintKeys
	if err := keys.Set(""); err == nil {
		t.Error("Set(\"\") returned no error; an empty taint key would match nothing")
	}
	if len(keys) != 0 {
		t.Errorf("Set(\"\") appended anyway: %v", keys)
	}

	if err := keys.Set("node.kubernetes.io/unreachable"); err != nil {
		t.Fatalf("Set of a real key failed: %v", err)
	}
	if got, want := keys.String(), "node.kubernetes.io/unreachable"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestTaintKeysSetRejectsAWholeTaint(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"a whole taint", "node.kubernetes.io/unreachable=true:NoExecute"},
		{"a key and an effect", "node.kubernetes.io/unreachable:NoExecute"},
		{"a key and a value", "node.kubernetes.io/unreachable=true"},
		{"a key with a space", "node.kubernetes.io/un reachable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys taintKeys
			err := keys.Set(tc.value)
			if err == nil {
				t.Fatalf("Set(%q) was accepted; it matches no taint that exists, so the "+
					"operator would never drain and never say why", tc.value)
			}
			if !strings.Contains(err.Error(), "takes the key alone") {
				t.Errorf("error = %q, want it to say what this flag takes", err)
			}
			if len(keys) != 0 {
				t.Errorf("keys = %v after a refusal, want none kept", keys)
			}
		})
	}
}

func TestTaintKeysSetAcceptsRealKeys(t *testing.T) {
	for _, value := range []string{
		"node.kubernetes.io/unreachable",
		"node.kubernetes.io/unschedulable",
		"ToBeDeletedByClusterAutoscaler",
		"cloud.google.com/impending-node-termination",
		"a",
	} {
		var keys taintKeys
		if err := keys.Set(value); err != nil {
			t.Errorf("Set(%q) was refused: %v. That is a taint key a real cluster uses", value, err)
		}
	}
}

func TestTheLeaderElectionLeaseLandsInTheOperatorNamespace(t *testing.T) {
	opts := managerOptions(managerFlags{operatorNamespace: "spawnery-system"})
	if opts.LeaderElectionNamespace != "spawnery-system" {
		t.Errorf("LeaderElectionNamespace = %q, want the operator's own namespace. Empty is "+
			"what makes a local run fail at startup: controller-runtime then looks for a "+
			"ServiceAccount mount that only exists in a pod",
			opts.LeaderElectionNamespace)
	}

	// --namespace narrows the cache, not where the lock lives.
	scoped := managerOptions(managerFlags{operatorNamespace: "spawnery-system", watchNamespace: "minecraft"})
	if scoped.LeaderElectionNamespace != "spawnery-system" {
		t.Errorf("LeaderElectionNamespace = %q with --namespace set, want the operator's own",
			scoped.LeaderElectionNamespace)
	}
	if _, ok := scoped.Cache.DefaultNamespaces["minecraft"]; !ok {
		t.Errorf("cache namespaces = %v, want minecraft; --namespace stopped reaching the cache",
			scoped.Cache.DefaultNamespaces)
	}
	if len(opts.Cache.DefaultNamespaces) != 0 {
		t.Errorf("cache namespaces = %v with no --namespace, want the whole cluster",
			opts.Cache.DefaultNamespaces)
	}
}

// TestRescueWindowWarning covers the three readings, above all that the default
// is silent.
func TestRescueWindowWarning(t *testing.T) {
	for _, tc := range []struct {
		what           string
		reportInterval time.Duration
		wantWarning    bool
		wantPhrase     string
	}{
		{
			what:           "the operator's own default, which must say nothing",
			reportInterval: 5 * time.Second,
		},
		{
			what:           "thirteen seconds, which leaves four -- above zero, below a resync",
			reportInterval: 13 * time.Second,
			wantWarning:    true,
			wantPhrase:     "less than the",
		},
		{
			what:           "fifteen, the boundary at which the window closes exactly",
			reportInterval: 15 * time.Second,
			wantWarning:    true,
			wantPhrase:     "no room at all",
		},
		{
			what:           "twenty, where the operator is later than the kick",
			reportInterval: 20 * time.Second,
			wantWarning:    true,
			wantPhrase:     "no room at all",
		},
	} {
		t.Run(tc.what, func(t *testing.T) {
			got := rescueWindowWarning(tc.reportInterval)
			if !tc.wantWarning {
				if got != "" {
					t.Errorf("warned about a report interval of %s: %q", tc.reportInterval, got)
				}
				return
			}
			if got == "" {
				t.Fatalf("said nothing about a report interval of %s", tc.reportInterval)
			}
			if !strings.Contains(got, tc.wantPhrase) {
				t.Errorf("the warning is %q, which does not carry %q -- the two readings need "+
					"different responses and the message is what tells them apart",
					got, tc.wantPhrase)
			}
			if !strings.Contains(got, tc.reportInterval.String()) {
				t.Errorf("the warning is %q and does not name the flag's value; somebody has "+
					"to know which number to change", got)
			}
		})
	}
}

func TestTheRescueWindowThresholdIsTheResyncInterval(t *testing.T) {
	// The largest report interval whose window still clears a resync.
	ok := (phase.VelocityReadTimeout - controller.ResyncInterval) / 2
	if got := rescueWindowWarning(ok); got != "" {
		t.Errorf("warned at a report interval of %s, whose window is exactly the %s resync: %q",
			ok, controller.ResyncInterval, got)
	}
	if got := rescueWindowWarning(ok + time.Second); got == "" {
		t.Errorf("said nothing at a report interval of %s, one second past the boundary", ok+time.Second)
	}
}

func TestValidateWebFlags(t *testing.T) {
	validAuth := webserver.AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants:          []webserver.Grant{{Role: webserver.RoleView, Group: "viewers"}},
	}

	tests := []struct {
		name     string
		bindAddr string
		auth     webserver.AuthConfig
		wantPort int32
		wantErr  bool
	}{
		{
			name:     "empty bind address allows empty roles",
			bindAddr: "",
			auth:     webserver.AuthConfig{},
			wantPort: 0,
		},
		{
			name:     "valid bind address and auth",
			bindAddr: ":8082",
			auth:     validAuth,
			wantPort: 8082,
		},
		{
			name:     "host and port bind address",
			bindAddr: "127.0.0.1:9090",
			auth:     validAuth,
			wantPort: 9090,
		},
		{
			name:     "bind address without roles",
			bindAddr: ":8082",
			auth: webserver.AuthConfig{
				UserHeader:   "X-authentik-username",
				GroupsHeader: "X-authentik-groups",
			},
			wantErr: true,
		},
		{
			name:     "bind address with empty user header",
			bindAddr: ":8082",
			auth: webserver.AuthConfig{
				UserHeader:   "",
				GroupsHeader: "X-authentik-groups",
				Grants:       validAuth.Grants,
			},
			wantErr: true,
		},
		{
			name:     "bind address with empty groups header",
			bindAddr: ":8082",
			auth: webserver.AuthConfig{
				UserHeader:   "X-authentik-username",
				GroupsHeader: "",
				Grants:       validAuth.Grants,
			},
			wantErr: true,
		},
		{
			name:     "bind address without port",
			bindAddr: "127.0.0.1",
			auth:     validAuth,
			wantErr:  true,
		},
		{
			name:     "bind address with out-of-range port",
			bindAddr: ":70000",
			auth:     validAuth,
			wantErr:  true,
		},
		{
			name:     "bind address with port zero",
			bindAddr: ":0",
			auth:     validAuth,
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			port, err := validateWebFlags(tc.bindAddr, tc.auth)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateWebFlags(%q) = (%d, %v), wantErr %v", tc.bindAddr, port, err, tc.wantErr)
			}
			if !tc.wantErr && port != tc.wantPort {
				t.Errorf("port = %d, want %d", port, tc.wantPort)
			}
		})
	}
}

func TestRoleGrantsFlag(t *testing.T) {
	var grants roleGrants
	if err := grants.Set("view:viewers"); err != nil {
		t.Fatalf("Set valid grant: %v", err)
	}
	if err := grants.Set("console@prod:admins"); err != nil {
		t.Fatalf("Set namespaced grant: %v", err)
	}
	if err := grants.Set("bogus:admins"); err == nil {
		t.Error("Set invalid role returned nil error")
	}
	if len(grants) != 2 {
		t.Fatalf("got %d grants, want 2: %+v", len(grants), grants)
	}
	if grants[1].Namespace != "prod" || grants[1].Role != webserver.RoleConsole || grants[1].Group != "admins" {
		t.Errorf("grants[1] = %+v, want console@prod:admins", grants[1])
	}
	if got := grants.String(); got != "view:viewers,console@prod:admins" {
		t.Errorf("String() = %q, want %q", got, "view:viewers,console@prod:admins")
	}
}

func TestCIDRListFlag(t *testing.T) {
	var cidrs cidrList
	if err := cidrs.Set("10.0.0.1"); err != nil {
		t.Fatalf("Set IPv4 address: %v", err)
	}
	if err := cidrs.Set("fd00::1"); err != nil {
		t.Fatalf("Set IPv6 address: %v", err)
	}
	if err := cidrs.Set("10.244.0.0/16"); err != nil {
		t.Fatalf("Set CIDR: %v", err)
	}
	if err := cidrs.Set("not-an-ip"); err == nil {
		t.Error("Set invalid CIDR returned nil error")
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.1/32"),
		netip.MustParsePrefix("fd00::1/128"),
		netip.MustParsePrefix("10.244.0.0/16"),
	}
	if !reflect.DeepEqual([]netip.Prefix(cidrs), want) {
		t.Errorf("cidrs = %v, want %v", cidrs, want)
	}
	if got := cidrs.String(); got != "10.0.0.1/32,fd00::1/128,10.244.0.0/16" {
		t.Errorf("String() = %q", got)
	}
}

func TestWebPublisherMatchesServiceAndLease(t *testing.T) {
	opts := managerOptions(managerFlags{leaderElect: true, operatorNamespace: "spawnery-system"})
	p := webPublisher(nil, "spawnery-system", 8082, agentendpoint.Identity{}, nil, true)
	if p.Service != podspec.WebServiceName {
		t.Errorf("Service = %q, want %q", p.Service, podspec.WebServiceName)
	}
	if p.PortName != "web" {
		t.Errorf("PortName = %q, want %q", p.PortName, "web")
	}
	if p.Port != 8082 {
		t.Errorf("Port = %d, want 8082", p.Port)
	}
	if p.Lease != opts.LeaderElectionID {
		t.Errorf("Lease = %q, want %q", p.Lease, opts.LeaderElectionID)
	}
	if p2 := webPublisher(nil, "spawnery-system", 8082, agentendpoint.Identity{}, nil, false); p2.Lease != "" {
		t.Errorf("Lease with leaderElect=false = %q, want empty", p2.Lease)
	}
}
