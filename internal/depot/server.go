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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	authnv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/spawnery/spawnery/internal/grpcauth"
)

const (
	claimPodName = "authentication.kubernetes.io/pod-name"
	claimPodUID  = "authentication.kubernetes.io/pod-uid"

	treeName = "tree.tar"

	maxRetainBody = 1 << 20

	DefaultMaxUploadBytes = 2 << 30

	ComponentLabel        = "app.kubernetes.io/component"
	PrepareComponent      = "prepare"
	SoftwareKeyAnnotation = "spawnery.cloud/software-key"
)

// PodGetter reports a missing pod as a NotFound error.
type PodGetter interface {
	Pod(ctx context.Context, namespace, name string) (*corev1.Pod, error)
}

type Server struct {
	Store     *Store
	Reviews   grpcauth.TokenReviewer
	Pods      PodGetter
	Namespace string
	Audience  string
	// MaxUploadBytes caps a PUT body; 0 means DefaultMaxUploadBytes.
	MaxUploadBytes int64
}

type caller struct{ podName, podUID string }

type retainRequest struct {
	Keys []string `json:"keys"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/builds/", s.builds)
	mux.HandleFunc("/v1/retain", s.retain)
	return mux
}

func (s *Server) builds(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/builds/")
	switch r.Method {
	case http.MethodGet:
		if key, ok := strings.CutSuffix(rest, "/"+ManifestName); ok {
			s.getManifest(w, key)
			return
		}
		if key, ok := strings.CutSuffix(rest, "/"+treeName); ok {
			s.getTree(w, key)
			return
		}
		http.NotFound(w, r)
	case http.MethodPut:
		s.put(w, r, rest)
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) getManifest(w http.ResponseWriter, key string) {
	m, ok, err := s.Store.Manifest(key)
	if !s.found(w, ok, err) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(m)
}

func (s *Server) getTree(w http.ResponseWriter, key string) {
	_, ok, err := s.Store.Manifest(key)
	if !s.found(w, ok, err) {
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	if err := s.Store.WriteTree(key, w); err != nil {
		// The status is sent; aborting is the only way left to tell the reader.
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) found(w http.ResponseWriter, ok bool, err error) bool {
	switch {
	case errors.Is(err, ErrInvalidKey):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	case !ok:
		http.Error(w, "no such build", http.StatusNotFound)
	default:
		return true
	}
	return false
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, key string) {
	c, ok := s.authorize(w, r, PrepareServiceAccount)
	if !ok {
		return
	}
	if _, err := parseKey(key); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if code, err := s.checkWriter(r.Context(), c, key); err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	limit := s.MaxUploadBytes
	if limit <= 0 {
		limit = DefaultMaxUploadBytes
	}
	m, err := s.Store.Put(key, http.MaxBytesReader(w, r.Body, limit))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	case errors.Is(err, ErrInvalidKey), errors.Is(err, ErrInvalidTree):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, ErrExists):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(m)
}

func (s *Server) retain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.authorize(w, r, OperatorServiceAccount); !ok {
		return
	}
	var req retainRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRetainBody)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := s.Store.Retain(req.Keys)
	switch {
	case errors.Is(err, ErrInvalidKey):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request, account string) (caller, bool) {
	c, code, err := s.review(r, account)
	if err == nil {
		return c, true
	}
	if code == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	http.Error(w, err.Error(), code)
	return caller{}, false
}

// checkWriter binds a write to the one build the operator made the writer's pod for.
func (s *Server) checkWriter(ctx context.Context, c caller, key string) (int, error) {
	if s.Pods == nil {
		return http.StatusInternalServerError, errors.New("depot has no pod lookup")
	}
	pod, err := s.Pods.Pod(ctx, s.Namespace, c.podName)
	if apierrors.IsNotFound(err) || (err == nil && pod == nil) {
		return http.StatusForbidden, fmt.Errorf("pod %s/%s does not exist", s.Namespace, c.podName)
	}
	if err != nil {
		return http.StatusServiceUnavailable, fmt.Errorf("look up pod %s/%s: %w", s.Namespace, c.podName, err)
	}
	if string(pod.UID) != c.podUID {
		return http.StatusForbidden, fmt.Errorf("pod %s/%s is not the pod the token was issued to", s.Namespace, c.podName)
	}
	if pod.Labels[ComponentLabel] != PrepareComponent {
		return http.StatusForbidden, fmt.Errorf("pod %s/%s is not a preparation pod", s.Namespace, c.podName)
	}
	if got := pod.Annotations[SoftwareKeyAnnotation]; got != key {
		return http.StatusForbidden, fmt.Errorf("pod %s/%s prepares %q, not %q", s.Namespace, c.podName, got, key)
	}
	return 0, nil
}

// review follows grpcauth.Authenticator.reviewToken, then insists on one
// ServiceAccount in the depot's own namespace.
func (s *Server) review(r *http.Request, account string) (caller, int, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return caller{}, http.StatusUnauthorized, errors.New("no bearer token")
	}
	review, err := s.Reviews.Create(r.Context(), &authnv1.TokenReview{
		Spec: authnv1.TokenReviewSpec{Token: token, Audiences: []string{s.Audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return caller{}, http.StatusServiceUnavailable, fmt.Errorf("token review unavailable: %w", err)
	}
	if !review.Status.Authenticated {
		return caller{}, http.StatusUnauthorized, errors.New("token not authenticated")
	}
	if !slices.Contains(review.Status.Audiences, s.Audience) {
		return caller{}, http.StatusUnauthorized, fmt.Errorf("token not authenticated for audience %q", s.Audience)
	}
	user := review.Status.User
	if want := "system:serviceaccount:" + s.Namespace + ":" + account; user.Username != want {
		return caller{}, http.StatusForbidden, fmt.Errorf("%q may not do this, %q may", user.Username, want)
	}
	c := caller{podName: firstExtra(user.Extra, claimPodName), podUID: firstExtra(user.Extra, claimPodUID)}
	if c.podName == "" || c.podUID == "" {
		return caller{}, http.StatusForbidden, errors.New("token is not bound to a pod")
	}
	return c, 0, nil
}

func firstExtra(extra map[string]authnv1.ExtraValue, key string) string {
	if values := extra[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}
