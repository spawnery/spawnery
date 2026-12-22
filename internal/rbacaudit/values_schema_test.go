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

package rbacaudit_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"github.com/spawnery/spawnery/internal/testenv"
)

// helmTemplate does not memoise, unlike renderChart: every case has
// different values.
func helmTemplate(t *testing.T, args ...string) (string, bool) {
	t.Helper()
	full := append([]string{
		"template", "spawnery", testenv.RepoPath(t, "charts/spawnery"),
		"--namespace", renderNamespace,
	}, args...)
	cmd := exec.Command("helm", full...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err == nil
}

// Without the schema a wrong value surfaces as a crash-looping operator naming
// a flag. Each case checks that helm refuses and names the key.
func TestTheValuesSchemaRefusesWhatTheFlagParserUsedTo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		names string
		why   string
	}{
		{
			name:  "a startup deadline with no unit",
			args:  []string{"--set-string", "operator.startupDeadline=30"},
			names: "startupDeadline",
			why:   "the container exited with `invalid value \"30\" for flag -startup-deadline`",
		},
		{
			name:  "a startup deadline that YAML reads as a number",
			args:  []string{"--set", "operator.startupDeadline=30"},
			names: "startupDeadline",
			why:   "unquoted 30 is a number, and the flag takes a duration string",
		},
		{
			name:  "leaderElect as a YAML string",
			args:  []string{"--set", "operator.leaderElect=yes"},
			names: "leaderElect",
			why:   "the container exited with `invalid boolean value \"yes\"`",
		},
		{
			name:  "neither a tag nor a digest",
			args:  []string{"--set", "image.tag=", "--set", "image.digest="},
			names: "tag",
			why: "helm's own error was a YAML parse failure inside deployment.yaml, " +
				"naming neither the value nor the key",
		},
		{
			name:  "a digest without its algorithm",
			args:  []string{"--set", "image.digest=4c2c28592d9ccf60ecede425d6503c58aa293c9ee565d43e30e09ebd90dde42e"},
			names: "digest",
			why:   "a bare hex string is the shape somebody reaches for first",
		},
		{
			name:  "a pull policy that is not one",
			args:  []string{"--set", "image.pullPolicy=Sometimes"},
			names: "pullPolicy",
			why:   "the API server refuses it, one apply later",
		},
		{
			name:  "a mistyped key",
			args:  []string{"--set", "operator.startupDeadlien=5m"},
			names: "startupDeadlien",
			why: "a typo in a --set key silently did nothing at all, and the operator " +
				"ran with the default the user thought they had overridden",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, ok := helmTemplate(t, tc.args...)
			if ok {
				t.Fatalf("helm accepted it. %s", tc.why)
			}
			if !strings.Contains(out, tc.names) {
				t.Errorf("helm refused it without naming %q, so a reader cannot tell which "+
					"value to fix:\n%s", tc.names, out)
			}
		})
	}
}

// A schema that breaks the e2e install should fail here, in seconds.
func TestTheValuesSchemaAcceptsWhatIsActuallyUsed(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"the defaults", nil},
		{
			// Copied from hack/e2e.sh's helm install, values changed but shapes kept.
			name: "what hack/e2e.sh sets",
			args: []string{
				"--set", "image.repository=localhost/spawnery-operator",
				"--set", "image.tag=e2e",
				"--set", "image.digest=",
				"--set", "image.pullPolicy=Never",
				"--set", "operator.startupDeadline=20s",
			},
		},
		{"a compound duration", []string{"--set", "operator.startupDeadline=1h30m"}},
		{"sub-second durations", []string{"--set", "operator.startupDeadline=1500ms"}},
		{
			name: "a digest instead of a tag",
			args: []string{
				"--set", "image.tag=",
				"--set", "image.digest=sha256:4c2c28592d9ccf60ecede425d6503c58aa293c9ee565d43e30e09ebd90dde42e",
			},
		},
		{
			name: "both monitoring objects on",
			args: []string{
				"--set", "metrics.serviceMonitor.enabled=true",
				"--set", "metrics.prometheusRule.enabled=true",
				"--set", "metrics.serviceMonitor.interval=1m",
				"--set", "metrics.prometheusRule.caExpiryWarningDays=30",
			},
		},
		{"the network policy off", []string{"--set", "networkPolicy.enabled=false"}},
		{
			name: "pass-through values the schema deliberately does not model",
			args: []string{
				"--set", "nodeSelector.kubernetes\\.io/os=linux",
				"--set", "tolerations[0].key=node-role.kubernetes.io/control-plane",
				"--set", "tolerations[0].operator=Exists",
				"--set", "resources.limits.cpu=500m",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out, ok := helmTemplate(t, tc.args...); !ok {
				t.Errorf("helm refused values that are meant to work:\n%s", out)
			}
		})
	}
}

func TestTheChartRefusesStandbysWithoutLeaderElection(t *testing.T) {
	out, ok := helmTemplate(t, "--set", "operator.leaderElect=false", "--set", "operator.replicas=2")
	if ok {
		t.Fatal("helm rendered two replicas with leader election off: both would run the " +
			"controllers and overwrite each other's agent endpoint")
	}
	for _, key := range []string{"operator.leaderElect", "operator.replicas"} {
		if !strings.Contains(out, key) {
			t.Errorf("helm refused it without naming %q:\n%s", key, out)
		}
	}
	if out, ok := helmTemplate(t, "--set", "operator.leaderElect=false", "--set", "operator.replicas=1"); !ok {
		t.Errorf("helm refused one replica with leader election off, which is meant to work:\n%s", out)
	}
}

func TestWebValuesValidationAndFailGuards(t *testing.T) {
	validRole := `--set-json=web.auth.roles=[{"role":"console","groups":["admins"]}]`
	validFrom := `--set-json=web.networkPolicy.from=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"traefik"}}}]`

	for _, tc := range []struct {
		name  string
		args  []string
		names string
	}{
		{
			name:  "web enabled without roles",
			args:  []string{"--set", "web.enabled=true", validFrom},
			names: "web.auth.roles",
		},
		{
			name:  "web enabled with networkPolicy on and empty from",
			args:  []string{"--set", "web.enabled=true", validRole},
			names: "web.networkPolicy.from",
		},
		{
			name:  "web ingress enabled without hosts",
			args:  []string{"--set", "web.enabled=true", validRole, validFrom, "--set", "web.ingress.enabled=true"},
			names: "web.ingress.hosts",
		},
		{
			name:  "invalid role name",
			args:  []string{"--set", "web.enabled=true", `--set-json=web.auth.roles=[{"role":"admin","groups":["admins"]}]`, validFrom},
			names: "role",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, ok := helmTemplate(t, tc.args...)
			if ok {
				t.Fatalf("helm accepted invalid web configuration")
			}
			if !strings.Contains(out, tc.names) {
				t.Errorf("helm refused without naming %q:\n%s", tc.names, out)
			}
		})
	}

	if out, ok := helmTemplate(t, "--set", "web.enabled=true", validRole, "--set", "networkPolicy.enabled=false"); !ok {
		t.Errorf("helm refused web.enabled=true with networkPolicy.enabled=false:\n%s", out)
	}

	out, ok := helmTemplate(t)
	if !ok {
		t.Fatalf("helm failed on defaults:\n%s", out)
	}
	for _, absent := range []string{"spawnery-operator-web", "--web-bind-address"} {
		if strings.Contains(out, absent) {
			t.Errorf("default render (web.enabled=false) contains %q", absent)
		}
	}
}
