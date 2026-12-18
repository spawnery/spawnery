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

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/grpcauth"
)

type deps struct {
	getenv    func(string) string
	reviews   grpcauth.TokenReviewer
	pods      depot.PodGetter
	listening func(net.Addr)
}

type podClient struct{ kubernetes.Interface }

func (c podClient) Pod(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return c.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

func main() {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "spawnery-depot: %v\n", err)
		os.Exit(1)
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "spawnery-depot: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], deps{
		getenv:  os.Getenv,
		reviews: clientset.AuthenticationV1().TokenReviews(),
		pods:    podClient{clientset},
	}, os.Stderr))
}

func run(ctx context.Context, args []string, d deps, stderr io.Writer) int {
	fs := flag.NewFlagSet("spawnery-depot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "/var/lib/spawnery-depot", "the directory holding the builds")
	listen := fs.String("listen", ":8080", "address to serve on")
	namespace := fs.String("namespace", d.getenv("POD_NAMESPACE"), "the namespace of the depot and the preparation pods")
	gcInterval := fs.Duration("gc-interval", time.Hour, "how often to remove builds nothing retains")
	gcGrace := fs.Duration("gc-grace", 168*time.Hour, "how long an unretained build is kept")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	switch {
	case *namespace == "":
		_, _ = fmt.Fprintln(stderr, "spawnery-depot: --namespace is empty and POD_NAMESPACE is unset")
		return 2
	case *gcInterval <= 0 || *gcGrace <= 0:
		_, _ = fmt.Fprintln(stderr, "spawnery-depot: --gc-interval and --gc-grace must be positive")
		return 2
	}

	store := &depot.Store{Root: *root}
	if err := store.Init(); err != nil {
		_, _ = fmt.Fprintf(stderr, "spawnery-depot: %v\n", err)
		return 1
	}
	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "spawnery-depot: %v\n", err)
		return 1
	}
	if d.listening != nil {
		d.listening(lis.Addr())
	}
	srv := &http.Server{
		Handler: (&depot.Server{
			Store: store, Reviews: d.reviews, Pods: d.pods,
			Namespace: *namespace, Audience: depot.TokenAudience,
		}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go collectEvery(ctx, store, *gcInterval, *gcGrace, stderr)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()
	select {
	case err := <-served:
		_, _ = fmt.Fprintf(stderr, "spawnery-depot: serve: %v\n", err)
		return 1
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		_, _ = fmt.Fprintf(stderr, "spawnery-depot: shutdown: %v\n", err)
		return 1
	}
	return 0
}

func collectEvery(ctx context.Context, store *depot.Store, interval, grace time.Duration, stderr io.Writer) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			removed, err := store.CollectGarbage(grace)
			for _, key := range removed {
				_, _ = fmt.Fprintf(stderr, "spawnery-depot: removed %s\n", key)
			}
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "spawnery-depot: collect: %v\n", err)
			}
		}
	}
}
