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

package depot

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type Client struct {
	Base  string
	HTTP  *http.Client
	Token func() (string, error)
}

func (c *Client) client() *http.Client {
	if c.HTTP == nil {
		return http.DefaultClient
	}
	return c.HTTP
}

func (c *Client) url(path string) string {
	return strings.TrimSuffix(c.Base, "/") + path
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, auth bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url(path), body)
	if err != nil {
		return nil, err
	}
	if auth {
		if c.Token == nil {
			return nil, fmt.Errorf("depot %s %s: no token source", method, path)
		}
		token, err := c.Token()
		if err != nil {
			return nil, fmt.Errorf("depot token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.client().Do(req)
}

func statusError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("depot %s %s: %s: %s",
		resp.Request.Method, resp.Request.URL.Path, resp.Status, strings.TrimSpace(string(b)))
}

func (c *Client) Manifest(ctx context.Context, key string) (Manifest, bool, error) {
	raw, ok, err := c.manifestBytes(ctx, key)
	if err != nil || !ok {
		return Manifest{}, ok, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, false, fmt.Errorf("decode manifest of %s: %w", key, err)
	}
	return m, true, nil
}

func (c *Client) manifestBytes(ctx context.Context, key string) ([]byte, bool, error) {
	if _, err := parseKey(key); err != nil {
		return nil, false, err
	}
	resp, err := c.do(ctx, http.MethodGet, "/v1/builds/"+key+"/"+ManifestName, nil, false)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, statusError(resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestSize+1))
	if err != nil {
		return nil, false, err
	}
	if len(raw) > maxManifestSize {
		return nil, false, fmt.Errorf("manifest of %s is larger than %d bytes", key, maxManifestSize)
	}
	return raw, true, nil
}

func (c *Client) Upload(ctx context.Context, key, dir string) error {
	if _, err := parseKey(key); err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(dir, ManifestName))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s in %s is not a regular file", ManifestName, dir)
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(tarDir(dir, pw)) }()
	defer func() { _ = pr.Close() }()
	resp, err := c.do(ctx, http.MethodPut, "/v1/builds/"+key, pr, true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusCreated:
		return nil
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrExists, key)
	default:
		return statusError(resp)
	}
}

func tarDir(dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyInto(tw, p, File{Path: filepath.ToSlash(rel), Size: info.Size()})
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

func (c *Client) Retain(ctx context.Context, keys []string) error {
	body, err := json.Marshal(retainRequest{Keys: keys})
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPost, "/v1/retain", bytes.NewReader(body), true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return statusError(resp)
	}
	return nil
}

// Fetch empties dest once the manifest checks out. It then leaves dest
// holding exactly the manifest's files, or, after any failure, nothing.
func (c *Client) Fetch(ctx context.Context, key, treeDigest, dest string) error {
	raw, ok, err := c.manifestBytes(ctx, key)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s is not in the depot", key)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%w: decode manifest of %s: %w", ErrVerification, key, err)
	}
	digest, err := m.Digest()
	if err != nil {
		return err
	}
	if digest != treeDigest {
		return fmt.Errorf("%w: manifest of %s has digest %s, want %s", ErrVerification, key, digest, treeDigest)
	}
	if m.Key() != key {
		return fmt.Errorf("%w: manifest of %s names %s", ErrVerification, key, m.Key())
	}
	if err := m.validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrVerification, err)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if err := c.install(ctx, key, m, dest); err != nil {
		if isInvalidTree(err) {
			err = fmt.Errorf("%w: %w", ErrVerification, err)
		}
		return errors.Join(err, emptyDir(dest))
	}
	return nil
}

// A body cut short reaches the tar reader as a malformed archive, but it is
// the connection that failed, not the tree.
func isInvalidTree(err error) bool {
	var ne net.Error
	return errors.Is(err, ErrInvalidTree) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.As(err, &ne)
}

func (c *Client) install(ctx context.Context, key string, m Manifest, dest string) error {
	// dest may be a mount point, so the tree is staged inside it rather than renamed onto it.
	if err := emptyDir(dest); err != nil {
		return err
	}
	work, err := os.MkdirTemp(dest, ".fetch-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := c.receiveTree(ctx, key, m, work); err != nil {
		return err
	}
	des, err := os.ReadDir(work)
	if err != nil {
		return err
	}
	for _, de := range des {
		if err := os.Rename(filepath.Join(work, de.Name()), filepath.Join(dest, de.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) receiveTree(ctx context.Context, key string, m Manifest, dir string) error {
	resp, err := c.do(ctx, http.MethodGet, "/v1/builds/"+key+"/"+treeName, nil, false)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}
	want := m.index()
	done := make(map[string]bool, len(want))
	tr := tar.NewReader(resp.Body)
	for {
		h, name, err := nextEntry(tr)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		f, listed := want[name]
		if !listed || done[name] {
			return fmt.Errorf("%w: %s is not in the manifest or comes twice", ErrInvalidTree, name)
		}
		if h.Size != f.Size {
			return fmt.Errorf("%w: %s is %d bytes, the manifest says %d", ErrInvalidTree, name, h.Size, f.Size)
		}
		sum, _, err := writeFile(filepath.Join(dir, filepath.FromSlash(name)), tr)
		if err != nil {
			return err
		}
		if sum != f.SHA256 {
			return fmt.Errorf("%w: %s has SHA-256 %s, the manifest says %s", ErrInvalidTree, name, sum, f.SHA256)
		}
		done[name] = true
	}
	if len(done) != len(want) {
		return fmt.Errorf("%w: tree.tar holds %d of the manifest's %d files", ErrInvalidTree, len(done), len(want))
	}
	return nil
}

func emptyDir(dir string) error {
	des, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, de := range des {
		if err := os.RemoveAll(filepath.Join(dir, de.Name())); err != nil {
			return err
		}
	}
	return nil
}
