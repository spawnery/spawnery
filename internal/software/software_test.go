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
package software

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

var dns1123 = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func TestKeyAndJobNameAreDNSSafeAndDistinct(t *testing.T) {
	refs := []struct {
		ref Ref
		key string
	}{
		{Ref{Paper, "26.3", "271"}, "paper/26.3/271"},
		{Ref{Paper, "1.21.11-rc3", "5"}, "paper/1.21.11-rc3/5"},
		{Ref{Velocity, "4.2.0-SNAPSHOT", "30"}, "velocity/4.2.0-SNAPSHOT/30"},
		{Ref{Purpur, "26.4", "1"}, "purpur/26.4/1"},
	}
	seen := map[string]bool{}
	for _, c := range refs {
		if got := c.ref.Key(); got != c.key {
			t.Errorf("Key() = %q, want %q", got, c.key)
		}
		name := c.ref.JobName()
		if !dns1123.MatchString(name) || len(name) > 63 || !strings.HasPrefix(name, "prepare-") {
			t.Errorf("JobName() = %q is not a prepare- DNS-1123 label of at most 63 chars", name)
		}
		seen[name] = true
	}
	if len(seen) != len(refs) {
		t.Errorf("job names are not distinct: %v", seen)
	}

	a := Ref{Paper, "26.3", "271"}.JobName()
	b := Ref{Paper, "26-3", "271"}.JobName()
	if a == b {
		t.Errorf("26.3 and 26-3 share the job name %q", a)
	}

	long := Ref{Paper, strings.Repeat("1.", 60) + "1", "271"}.JobName()
	if !dns1123.MatchString(long) || len(long) > 63 {
		t.Errorf("JobName() for a long version = %q (%d chars)", long, len(long))
	}
}

func TestKeyPanicsUnlessResolved(t *testing.T) {
	for _, build := range []string{"", "latest", "12a"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Key() with build %q did not panic", build)
				}
			}()
			Ref{Paper, "26.3", build}.Key()
		}()
	}
	if !(Ref{Paper, "26.3", "271"}).Resolved() {
		t.Error("a numeric build is not Resolved")
	}
}

func TestProxyIsOnlyVelocity(t *testing.T) {
	for _, typ := range []Type{Paper, Purpur, Folia, Canvas} {
		if typ.Proxy() {
			t.Errorf("%s reports Proxy()", typ)
		}
	}
	if !Velocity.Proxy() {
		t.Error("velocity does not report Proxy()")
	}
}

func TestCheckSupported(t *testing.T) {
	for _, r := range []Ref{
		{Paper, "1.21", "1"}, {Purpur, "1.21.11", "1"}, {Paper, "26.3", "1"}, {Velocity, "3.4.0", "1"},
	} {
		if err := CheckSupported(r); err != nil {
			t.Errorf("CheckSupported(%v) = %v, want nil", r, err)
		}
	}
	for _, r := range []Ref{
		{Paper, "1.20.6", "1"}, {Purpur, "1.8.8", "1"}, {Paper, "banana", "1"},
		{Paper, Latest, Latest}, {Velocity, Latest, "1"},
	} {
		err := CheckSupported(r)
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("CheckSupported(%v) = %v, want ErrUnsupported", r, err)
		}
	}
	if err := CheckSupported(Ref{Paper, "1.20.6", "1"}); err == nil || !strings.Contains(err.Error(), "1.21") {
		t.Errorf("the message for 1.20.6 does not name the floor: %v", err)
	}
}
