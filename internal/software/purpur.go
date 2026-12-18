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
)

func (u *upstream) purpur(ctx context.Context, r Ref) (Release, error) {
	base := fmt.Sprintf("%s/purpur/%s", u.e.Purpur, url.PathEscape(r.Version))
	build := r.Build
	if build == Latest {
		var v struct {
			Builds struct {
				Latest string `json:"latest"`
			} `json:"builds"`
		}
		if err := u.getJSON(ctx, base, &v); err != nil {
			return Release{}, err
		}
		if build = v.Builds.Latest; build == "" {
			return Release{}, fmt.Errorf("%w: no builds listed for purpur %s", ErrBuildNotFound, r.Version)
		}
		r.Build = build
		if !r.Resolved() {
			return Release{}, fmt.Errorf("software: purpur %s lists latest build %q", r.Version, build)
		}
	}

	var b struct {
		Result string `json:"result"`
		MD5    string `json:"md5"`
	}
	if err := u.getJSON(ctx, base+"/"+build, &b); err != nil {
		return Release{}, err
	}
	if b.Result != "SUCCESS" {
		return Release{}, fmt.Errorf("%w: purpur %s build %s is %s, not SUCCESS", ErrBuildNotFound, r.Version, build, b.Result)
	}
	if b.MD5 == "" {
		return Release{}, fmt.Errorf("software: purpur %s build %s states no md5", r.Version, build)
	}
	return Release{Ref: r, URL: base + "/" + build + "/download", MD5: b.MD5}, nil
}
