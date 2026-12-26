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

package v1alpha1

import "testing"

func TestBedrockPort(t *testing.T) {
	cases := []struct {
		name string
		spec *ProxyBedrockSpec
		port int32
		on   bool
	}{
		{"off without the block", nil, 0, false},
		{"the default for an object that skipped defaulting", &ProxyBedrockSpec{}, DefaultBedrockPort, true},
		{"the spec's", &ProxyBedrockSpec{Port: 19200}, 19200, true},
	}
	for _, c := range cases {
		g := &ProxyGroup{Spec: ProxyGroupSpec{Bedrock: c.spec}}
		if port, on := g.BedrockPort(); port != c.port || on != c.on {
			t.Errorf("%s: BedrockPort() = %d, %v; want %d, %v", c.name, port, on, c.port, c.on)
		}
	}
}
