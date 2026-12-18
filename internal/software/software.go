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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type Type string

const (
	Paper    Type = "paper"
	Purpur   Type = "purpur"
	Folia    Type = "folia"
	Canvas   Type = "canvas"
	Velocity Type = "velocity"
)

const Latest = "latest"

var ErrUnsupported = errors.New("unsupported software version")

var minServerVersion = []int{1, 21}

type Ref struct {
	Type    Type
	Version string
	Build   string
}

func (t Type) Proxy() bool { return t == Velocity }

func (r Ref) Resolved() bool {
	if r.Build == "" {
		return false
	}
	for _, c := range r.Build {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (r Ref) Key() string {
	if !r.Resolved() {
		panic(fmt.Sprintf("software: Key of unresolved ref %s/%s/%s", r.Type, r.Version, r.Build))
	}
	return string(r.Type) + "/" + r.Version + "/" + r.Build
}

func (r Ref) JobName() string {
	sum := sha256.Sum256([]byte(r.Key()))
	suffix := hex.EncodeToString(sum[:4])
	body := label(string(r.Type) + "-" + r.Version + "-" + r.Build)
	// 63 = DNS label limit; "prepare-" and "-<8 hex>" take 17 of them.
	if len(body) > 46 {
		body = strings.TrimRight(body[:46], "-")
	}
	return "prepare-" + body + "-" + suffix
}

func label(s string) string {
	var b strings.Builder
	dash := true
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func CheckSupported(r Ref) error {
	if r.Version == Latest {
		return fmt.Errorf("%w: the version names a Minecraft or Velocity version; latest belongs in build", ErrUnsupported)
	}
	switch r.Type {
	case Velocity:
		return nil
	case Paper, Purpur, Folia, Canvas:
	default:
		return fmt.Errorf("%w: unknown software type %q", ErrUnsupported, r.Type)
	}
	v, ok := parseVersion(r.Version)
	if !ok {
		return fmt.Errorf("%w: %q is not a version number", ErrUnsupported, r.Version)
	}
	if compare(v, minServerVersion) < 0 {
		return fmt.Errorf("%w: %s %s is older than the oldest supported version, 1.21", ErrUnsupported, r.Type, r.Version)
	}
	return nil
}

func parseVersion(s string) ([]int, bool) {
	var out []int
	for _, part := range strings.Split(s, ".") {
		end := 0
		for end < len(part) && part[end] >= '0' && part[end] <= '9' {
			end++
		}
		if end == 0 {
			break
		}
		n, err := strconv.Atoi(part[:end])
		if err != nil {
			return nil, false
		}
		out = append(out, n)
		if end < len(part) {
			break
		}
	}
	return out, len(out) > 0
}

func compare(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
