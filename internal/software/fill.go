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
	"fmt"
	"net/url"
	"strconv"
)

type fillBuild struct {
	ID        int    `json:"id"`
	Channel   string `json:"channel"`
	Downloads map[string]struct {
		Checksums struct {
			SHA256 string `json:"sha256"`
		} `json:"checksums"`
		URL string `json:"url"`
	} `json:"downloads"`
}

func (b fillBuild) release(r Ref) (Release, error) {
	d, ok := b.Downloads["server:default"]
	if !ok || d.URL == "" || d.Checksums.SHA256 == "" {
		return Release{}, fmt.Errorf("software: %s %s build %d has no server:default download", r.Type, r.Version, b.ID)
	}
	r.Build = strconv.Itoa(b.ID)
	return Release{Ref: r, URL: d.URL, SHA256: d.Checksums.SHA256}, nil
}

func (u *upstream) fill(ctx context.Context, r Ref) (Release, error) {
	base := fmt.Sprintf("%s/projects/%s/versions/%s/builds", u.e.Fill, r.Type, url.PathEscape(r.Version))
	if r.Build != Latest {
		var b fillBuild
		if err := u.getJSON(ctx, base+"/"+r.Build, &b); err != nil {
			return Release{}, err
		}
		return b.release(r)
	}

	var all []fillBuild
	if err := u.getJSON(ctx, base, &all); err != nil {
		return Release{}, err
	}
	// STABLE when there is one; a version PaperMC never promoted has only BETA.
	var stable, beta *fillBuild
	for i := range all {
		b := &all[i]
		switch b.Channel {
		case "STABLE":
			if stable == nil || b.ID > stable.ID {
				stable = b
			}
		case "BETA":
			if beta == nil || b.ID > beta.ID {
				beta = b
			}
		}
	}
	switch {
	case stable != nil:
		return stable.release(r)
	case beta != nil:
		return beta.release(r)
	}
	return Release{}, fmt.Errorf("%w: no STABLE or BETA build of %s %s", ErrBuildNotFound, r.Type, r.Version)
}
