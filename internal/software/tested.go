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
	_ "embed"
	"encoding/json"
	"strings"
)

type Pin struct {
	Type    Type   `json:"type"`
	Version string `json:"version"`
	Build   string `json:"build"`
	SHA256  string `json:"sha256"`
}

//go:embed tested.json
var testedJSON []byte

var pins = func() []Pin {
	var p []Pin
	if err := json.Unmarshal(testedJSON, &p); err != nil {
		panic("software: tested.json: " + err.Error())
	}
	return p
}()

func Pins() []Pin { return append([]Pin(nil), pins...) }

func Tested(t Type, version string) bool {
	for _, p := range pins {
		if p.Type == t && p.Version == version {
			return true
		}
	}
	return false
}

func TestedSummary(t Type) string {
	var vs []string
	for _, p := range pins {
		if p.Type == t {
			vs = append(vs, p.Version)
		}
	}
	return strings.Join(vs, ", ")
}
