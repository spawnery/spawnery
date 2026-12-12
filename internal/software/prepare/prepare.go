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
// Package prepare turns an upstream release into a tree the depot stores:
// download, patch, launch files, manifest.
package prepare

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/software"
)

var allowPlainHTTP bool

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// maxRedirects is net/http's own limit, which a CheckRedirect replaces.
const maxRedirects = 10

func Download(ctx context.Context, rel software.Release, pinnedSHA256 string, dest string) (string, error) {
	u, err := url.Parse(rel.URL)
	if err != nil {
		return "", fmt.Errorf("upstream URL: %w", err)
	}
	if err := checkScheme(u); err != nil {
		return "", err
	}
	for name, d := range map[string]string{"upstream": rel.SHA256, "pinned": pinnedSHA256} {
		if d != "" && !hexSHA256.MatchString(d) {
			return "", fmt.Errorf("%s SHA-256 %q is not 64 lowercase hex characters", name, d)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.URL, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 30 * time.Second},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("download %s: stopped after %d redirects", rel.URL, maxRedirects)
			}
			return checkScheme(r.URL)
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", rel.URL, resp.Status)
	}

	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	md := md5.New()
	_, err = io.Copy(io.MultiWriter(f, sum, md), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = verify(rel, pinnedSHA256, hex.EncodeToString(sum.Sum(nil)), hex.EncodeToString(md.Sum(nil)))
	}
	if err != nil {
		_ = os.Remove(dest)
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func checkScheme(u *url.URL) error {
	if u.Scheme == "https" || (allowPlainHTTP && u.Scheme == "http") {
		return nil
	}
	return fmt.Errorf("refusing %s: upstream downloads must use https", u.Redacted())
}

func verify(rel software.Release, pinned, gotSHA, gotMD5 string) error {
	if rel.SHA256 != "" && rel.SHA256 != gotSHA {
		return fmt.Errorf("download %s has SHA-256 %s, upstream says %s", rel.URL, gotSHA, rel.SHA256)
	}
	if rel.MD5 != "" && !strings.EqualFold(rel.MD5, gotMD5) {
		return fmt.Errorf("download %s has MD5 %s, upstream says %s", rel.URL, gotMD5, rel.MD5)
	}
	if pinned != "" && pinned != gotSHA {
		return fmt.Errorf("download %s has SHA-256 %s, the pinned digest is %s", rel.URL, gotSHA, pinned)
	}
	return nil
}

// Patch lets paperclip fetch and verify Mojang's jar itself, against its own
// download-context; nothing else is run from the jar.
func Patch(ctx context.Context, java, jar, workDir string) error {
	abs, err := filepath.Abs(jar)
	if err != nil {
		return err
	}
	args := append(javaProxyFlags(os.Getenv), "-Dpaperclip.patchonly=true", "-DbundlerRepoDir=.", "-jar", abs)
	cmd := exec.CommandContext(ctx, java, args...)
	cmd.Dir = workDir
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("patch %s: %w", filepath.Base(jar), err)
	}
	return nil
}

// javaProxyFlags carries the proxy variables Go honours into the system
// properties the JDK reads; java ignores the environment.
func javaProxyFlags(getenv func(string) string) []string {
	env := func(name string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return getenv(strings.ToLower(name))
	}
	var flags []string
	for _, p := range []struct{ variable, prefix string }{
		{"HTTPS_PROXY", "https"},
		{"HTTP_PROXY", "http"},
	} {
		if host, port, ok := proxyHostPort(env(p.variable)); ok {
			flags = append(flags, "-D"+p.prefix+".proxyHost="+host, "-D"+p.prefix+".proxyPort="+port)
		}
	}
	var hosts []string
	for _, h := range strings.Split(env("NO_PROXY"), ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if strings.HasPrefix(h, ".") {
			h = "*" + h
		}
		hosts = append(hosts, h)
	}
	if len(flags) > 0 && len(hosts) > 0 {
		flags = append(flags, "-Dhttp.nonProxyHosts="+strings.Join(hosts, "|"))
	}
	return flags
}

func proxyHostPort(raw string) (string, string, bool) {
	if raw == "" {
		return "", "", false
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Hostname(), port, true
}

var servedTree = []string{"versions", "libraries", "cache", "launch.classpath", "launch.main", depot.ManifestName}

func Assemble(rel software.Release, jarSHA256, workDir string) (depot.Manifest, error) {
	if !rel.Ref.Resolved() {
		return depot.Manifest{}, fmt.Errorf("cannot assemble %s/%s without a build number", rel.Ref.Type, rel.Ref.Version)
	}
	if !rel.Ref.Type.Proxy() {
		if err := keepOnly(workDir, servedTree); err != nil {
			return depot.Manifest{}, err
		}
	}

	m := depot.Manifest{
		Type:           string(rel.Ref.Type),
		Version:        rel.Ref.Version,
		Build:          rel.Ref.Build,
		UpstreamSHA256: jarSHA256,
		Files:          []depot.File{},
	}
	err := filepath.WalkDir(workDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		r, err := filepath.Rel(workDir, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(r)
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", name)
		}
		if name == depot.ManifestName {
			return nil
		}
		sum, size, err := hashFile(p)
		if err != nil {
			return err
		}
		m.Files = append(m.Files, depot.File{Path: name, SHA256: sum, Size: size})
		return nil
	})
	if err != nil {
		return depot.Manifest{}, err
	}
	slices.SortFunc(m.Files, func(a, b depot.File) int { return strings.Compare(a.Path, b.Path) })

	raw, err := json.Marshal(m)
	if err != nil {
		return depot.Manifest{}, err
	}
	if err := os.WriteFile(filepath.Join(workDir, depot.ManifestName), raw, 0o644); err != nil {
		return depot.Manifest{}, err
	}
	return m, nil
}

func keepOnly(dir string, keep []string) error {
	des, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, de := range des {
		if !slices.Contains(keep, de.Name()) {
			if err := os.RemoveAll(filepath.Join(dir, de.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
