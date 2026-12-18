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

// Command spawnery-software prepares a server build for the in-cluster depot
// (prepare, run by the preparation Job) and copies a verified build out of it
// into a pod (fetch, run by the init container of every game and proxy pod).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/software"
	"github.com/spawnery/spawnery/internal/software/prepare"
)

// serverHome is where the tree lives in the pods; launch.classpath names it.
const serverHome = "/opt/server"

var (
	tokenPath  = "/var/run/spawnery/depot/token"
	retryStart = time.Second
)

const retryCap = 30 * time.Second

type usageError struct{ error }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(code)
}

// run returns the exit code: 0 on success, 2 for a request that cannot be
// served (bad flags, an unsupported version, a jar that is no bundler), 1 for
// every other failure.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	var err error
	switch {
	case len(args) > 0 && args[0] == "prepare":
		err = prepareCmd(ctx, args[1:], stderr)
	case len(args) > 0 && args[0] == "fetch":
		err = fetchCmd(ctx, args[1:], stderr)
	default:
		err = usageError{errors.New("usage: spawnery-software prepare|fetch [flags]")}
	}
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "spawnery-software: %s\n", oneLine(err))
	var usage usageError
	if errors.As(err, &usage) || errors.Is(err, software.ErrUnsupported) || errors.Is(err, prepare.ErrNotBundler) {
		return 2
	}
	return 1
}

func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func prepareCmd(ctx context.Context, args []string, stderr io.Writer) error {
	fs := newFlags("prepare")
	typ := fs.String("type", "", "server software: paper, purpur, folia, canvas or velocity")
	version := fs.String("version", "", "Minecraft or proxy version")
	build := fs.String("build", "", "upstream build number")
	url := fs.String("url", "", "https URL of the upstream jar")
	sha := fs.String("sha256", "", "SHA-256 the upstream publishes")
	md := fs.String("md5", "", "MD5 the upstream publishes")
	pin := fs.String("pin", "", "SHA-256 the jar must have")
	out := fs.String("out", "", "directory to leave the tree in")
	upload := fs.String("upload", "", "base URL of the depot to upload the tree to")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() != 0 {
		return usageError{fmt.Errorf("unexpected argument %q", fs.Arg(0))}
	}
	for name, v := range map[string]string{"--type": *typ, "--version": *version, "--build": *build, "--url": *url} {
		if v == "" {
			return usageError{fmt.Errorf("%s is required", name)}
		}
	}
	if (*out == "") == (*upload == "") {
		return usageError{errors.New("exactly one of --out and --upload is required")}
	}
	ref := software.Ref{Type: software.Type(*typ), Version: *version, Build: *build}
	if !ref.Resolved() {
		return usageError{fmt.Errorf("--build %q is not a build number", *build)}
	}
	if err := software.CheckSupported(ref); err != nil {
		return err
	}
	rel := software.Release{Ref: ref, URL: *url, SHA256: *sha, MD5: *md}

	work, cleanup, err := workDir(*out)
	if err != nil {
		return err
	}
	defer cleanup()

	jar := filepath.Join(work, "upstream.jar")
	if ref.Type.Proxy() {
		jar = filepath.Join(work, "velocity.jar")
	}
	logf(stderr, "downloading %s", rel.URL)
	jarSHA, err := prepare.Download(ctx, rel, *pin, jar)
	if err != nil {
		return err
	}
	if !ref.Type.Proxy() {
		java, err := exec.LookPath("java")
		if err != nil {
			return err
		}
		logf(stderr, "patching %s", ref.Key())
		if err := prepare.Patch(ctx, java, jar, work); err != nil {
			return err
		}
		if err := prepare.WriteLaunch(jar, work, serverHome); err != nil {
			return err
		}
	}
	m, err := prepare.Assemble(rel, jarSHA, work)
	if err != nil {
		return err
	}
	logf(stderr, "prepared %s: %d files", m.Key(), len(m.Files))
	if *upload == "" {
		return nil
	}

	c := &depot.Client{Base: *upload, HTTP: &http.Client{Transport: &http.Transport{}}, Token: readToken}
	err = c.Upload(ctx, m.Key(), work)
	if errors.Is(err, depot.ErrExists) {
		logf(stderr, "%s is already in the depot", m.Key())
		return nil
	}
	if err == nil {
		logf(stderr, "uploaded %s", m.Key())
	}
	return err
}

// workDir returns the directory the tree is built in. Only an empty --out is
// accepted: Assemble deletes whatever the tree does not serve.
func workDir(out string) (string, func(), error) {
	if out == "" {
		dir, err := os.MkdirTemp("", "spawnery-software-")
		if err != nil {
			return "", nil, err
		}
		return dir, func() { _ = os.RemoveAll(dir) }, nil
	}
	des, err := os.ReadDir(out)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", nil, err
	}
	if len(des) > 0 {
		return "", nil, fmt.Errorf("--out %s is not empty", out)
	}
	return out, func() {}, os.MkdirAll(out, 0o755)
}

func readToken() (string, error) {
	b, err := os.ReadFile(tokenPath)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func fetchCmd(ctx context.Context, args []string, stderr io.Writer) error {
	fs := newFlags("fetch")
	key := fs.String("key", "", "build key, <type>/<version>/<build>")
	digest := fs.String("tree-digest", "", "digest of the build's manifest")
	dest := fs.String("dest", "", "directory to leave the tree in")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() != 0 {
		return usageError{fmt.Errorf("unexpected argument %q", fs.Arg(0))}
	}
	for name, v := range map[string]string{"--key": *key, "--tree-digest": *digest, "--dest": *dest} {
		if v == "" {
			return usageError{fmt.Errorf("%s is required", name)}
		}
	}
	base := os.Getenv("SPAWNERY_DEPOT")
	if base == "" {
		return usageError{errors.New("SPAWNERY_DEPOT is not set")}
	}

	c := &depot.Client{Base: base, HTTP: &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 30 * time.Second}}}
	delay := retryStart
	for attempt := 1; ; attempt++ {
		err := c.Fetch(ctx, *key, *digest, *dest)
		if err == nil {
			logf(stderr, "fetched %s", *key)
			return nil
		}
		if errors.Is(err, depot.ErrVerification) || errors.Is(err, depot.ErrInvalidKey) || ctx.Err() != nil {
			return err
		}
		logf(stderr, "attempt %d failed: %s; retrying in %s", attempt, oneLine(err), delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = nextDelay(delay)
	}
}

func nextDelay(d time.Duration) time.Duration {
	return min(2*d, retryCap)
}

func logf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, "%s spawnery-software: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}
