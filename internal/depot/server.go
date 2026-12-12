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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/spawnery/spawnery/internal/grpcauth"
)

const (
	claimPodName = "authentication.kubernetes.io/pod-name"
	claimPodUID  = "authentication.kubernetes.io/pod-uid"

	treeName = "tree.tar"

	maxRetainBody = 1 << 20
)

type Server struct {
	Store     *Store
	Reviews   grpcauth.TokenReviewer
	Namespace string
	Audience  string
}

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
	if !s.authorize(w, r, PrepareServiceAccount) {
		return
	}
	m, err := s.Store.Put(key, r.Body)
	switch {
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
	if !s.authorize(w, r, OperatorServiceAccount) {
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

func (s *Server) authorize(w http.ResponseWriter, r *http.Request, account string) bool {
	code, err := s.review(r, account)
	if err == nil {
		return true
	}
	if code == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	http.Error(w, err.Error(), code)
	return false
}

// review follows grpcauth.Authenticator.reviewToken, then insists on one
// ServiceAccount in the depot's own namespace.
func (s *Server) review(r *http.Request, account string) (int, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return http.StatusUnauthorized, errors.New("no bearer token")
	}
	review, err := s.Reviews.Create(r.Context(), &authnv1.TokenReview{
		Spec: authnv1.TokenReviewSpec{Token: token, Audiences: []string{s.Audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return http.StatusServiceUnavailable, fmt.Errorf("token review unavailable: %w", err)
	}
	if !review.Status.Authenticated {
		return http.StatusUnauthorized, errors.New("token not authenticated")
	}
	if !slices.Contains(review.Status.Audiences, s.Audience) {
		return http.StatusUnauthorized, fmt.Errorf("token not authenticated for audience %q", s.Audience)
	}
	user := review.Status.User
	if want := "system:serviceaccount:" + s.Namespace + ":" + account; user.Username != want {
		return http.StatusForbidden, fmt.Errorf("%q may not do this, %q may", user.Username, want)
	}
	if firstExtra(user.Extra, claimPodName) == "" || firstExtra(user.Extra, claimPodUID) == "" {
		return http.StatusForbidden, errors.New("token is not bound to a pod")
	}
	return 0, nil
}

func firstExtra(extra map[string]authnv1.ExtraValue, key string) string {
	if values := extra[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}
