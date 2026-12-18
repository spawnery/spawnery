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
	"strconv"
)

type canvasBuild struct {
	Result         string `json:"result"`
	BuildNumber    int    `json:"buildNumber"`
	DownloadURL    string `json:"downloadUrl"`
	ChannelVersion string `json:"channelVersion"`
	IsExperimental bool   `json:"isExperimental"`
	ChannelName    string `json:"channelName"`
}

func (u *upstream) canvas(ctx context.Context, r Ref) (Release, error) {
	var listing struct {
		Builds []canvasBuild `json:"builds"`
	}
	if err := u.getJSON(ctx, u.e.Canvas+"/builds?project=canvas", &listing); err != nil {
		return Release{}, err
	}

	// The API ignores a minecraft_version filter, so builds are filtered here.
	var pick *canvasBuild
	for i := range listing.Builds {
		b := &listing.Builds[i]
		if b.ChannelVersion != r.Version || b.Result != "SUCCESS" || b.IsExperimental || b.ChannelName != "stable" {
			continue
		}
		if r.Build == Latest {
			if pick == nil || b.BuildNumber > pick.BuildNumber {
				pick = b
			}
		} else if strconv.Itoa(b.BuildNumber) == r.Build {
			pick = b
			break
		}
	}
	if pick == nil {
		return Release{}, fmt.Errorf("%w: no successful stable build of canvas %s matching %q", ErrBuildNotFound, r.Version, r.Build)
	}
	if pick.DownloadURL == "" {
		return Release{}, fmt.Errorf("software: canvas %s build %d has no download URL", r.Version, pick.BuildNumber)
	}
	r.Build = strconv.Itoa(pick.BuildNumber)
	return Release{Ref: r, URL: pick.DownloadURL}, nil
}
