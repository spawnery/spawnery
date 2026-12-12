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
// Command software-latest resolves the newest build of one type and version
// the way the operator does, for the weekly check (.github/workflows/software-check.yml).
// It prints a one-entry list in the shape of internal/software/tested.json,
// plus the download URL and the digests the upstream publishes, which is what
// hack/software-tree.sh reads through SOFTWARE_LIST.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spawnery/spawnery/internal/software"
)

type entry struct {
	Type    software.Type `json:"type"`
	Version string        `json:"version"`
	Build   string        `json:"build"`
	URL     string        `json:"url"`
	SHA256  string        `json:"sha256,omitempty"`
	MD5     string        `json:"md5,omitempty"`
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: software-latest <type> <version>")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	ref := software.Ref{Type: software.Type(os.Args[1]), Version: os.Args[2], Build: software.Latest}
	rel, err := software.NewUpstream(software.DefaultEndpoints()).Lookup(ctx, ref)
	if err != nil {
		fmt.Fprintln(os.Stderr, "software-latest:", err)
		os.Exit(1)
	}
	out := []entry{{rel.Ref.Type, rel.Ref.Version, rel.Ref.Build, rel.URL, rel.SHA256, rel.MD5}}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, "software-latest:", err)
		os.Exit(1)
	}
}
