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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type Release struct {
	Ref    Ref
	URL    string
	SHA256 string
	MD5    string
}

type Upstream interface {
	Lookup(ctx context.Context, r Ref) (Release, error)
}

var ErrBuildNotFound = errors.New("no such build upstream")

type Endpoints struct {
	Fill, Purpur, Canvas string
	HTTP                 *http.Client
}

func DefaultEndpoints() Endpoints {
	return Endpoints{
		Fill:   "https://fill.papermc.io/v3",
		Purpur: "https://api.purpurmc.org/v2",
		Canvas: "https://canvasmc.io/api/v2",
		HTTP:   &http.Client{Timeout: 30 * time.Second},
	}
}

func NewUpstream(e Endpoints) Upstream {
	if e.HTTP == nil {
		e.HTTP = DefaultEndpoints().HTTP
	}
	e.Fill = strings.TrimSuffix(e.Fill, "/")
	e.Purpur = strings.TrimSuffix(e.Purpur, "/")
	e.Canvas = strings.TrimSuffix(e.Canvas, "/")
	return &upstream{e}
}

type upstream struct{ e Endpoints }

// Version and build end up in URL paths, so nothing else gets through.
var versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]*$`)

func (u *upstream) Lookup(ctx context.Context, r Ref) (Release, error) {
	if !versionRe.MatchString(r.Version) || r.Version == Latest {
		return Release{}, fmt.Errorf("software: lookup needs a concrete version, got %q", r.Version)
	}
	if r.Build != Latest && !r.Resolved() {
		return Release{}, fmt.Errorf("software: build must be a number or %q, got %q", Latest, r.Build)
	}
	switch r.Type {
	case Paper, Folia, Velocity:
		return u.fill(ctx, r)
	case Purpur:
		return u.purpur(ctx, r)
	case Canvas:
		return u.canvas(ctx, r)
	}
	return Release{}, fmt.Errorf("software: no upstream for type %q", r.Type)
}

func (u *upstream) getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "spawnery-operator")
	req.Header.Set("Accept", "application/json")
	resp, err := u.e.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrBuildNotFound, url)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	return nil
}
