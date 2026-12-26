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

package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agentpb"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/instance"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
)

const (
	maxJSONBodyBytes        = 64 << 10
	issuerMaxRunes          = 64
	defaultScaleDuration    = time.Hour
	maxScaleDurationSeconds = 7 * 24 * 3600
	sseKeepaliveInterval    = 20 * time.Second
)

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/me", s.handleMe)
	mux.HandleFunc("GET /api/v1/networks/{namespace}/snapshot", s.handleSnapshot)
	mux.HandleFunc("GET /api/v1/networks/{namespace}/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/networks/{namespace}/history", s.handleHistory)
	mux.HandleFunc("GET /api/v1/networks/{namespace}/instances/{name}/history", s.handleInstanceHistory)

	mux.HandleFunc("POST /api/v1/networks/{namespace}/instances/{name}/retire", s.handleRetire)
	mux.HandleFunc("POST /api/v1/networks/{namespace}/servers/{name}/unretire", s.handleUnretire)
	mux.HandleFunc("POST /api/v1/networks/{namespace}/servers/{name}/stop", s.handleStopServer)
	mux.HandleFunc("POST /api/v1/networks/{namespace}/instances/{name}/forcestop", s.handleForceStop)

	mux.HandleFunc("POST /api/v1/networks/{namespace}/groups/{group}/scale", s.handleScalePin)
	mux.HandleFunc("DELETE /api/v1/networks/{namespace}/groups/{group}/scale", s.handleScaleReset)

	mux.HandleFunc("POST /api/v1/networks/{namespace}/groups/{group}/members", s.handleStartMember)
	mux.HandleFunc("DELETE /api/v1/networks/{namespace}/groups/{group}/members/{key}", s.handleDeleteMember)

	mux.HandleFunc("POST /api/v1/networks/{namespace}/matches", s.handleStartMatch)
	mux.HandleFunc("DELETE /api/v1/networks/{namespace}/matches/{id}", s.handleEndMatch)

	mux.HandleFunc("GET /api/v1/networks/{namespace}/instances/{name}/logs", s.handleLogs)
	mux.HandleFunc("POST /api/v1/networks/{namespace}/instances/{name}/console", s.handleConsole)

	mux.HandleFunc("GET /api/v1/networks/{namespace}/servers/{name}/world", s.handleWorld)
	mux.HandleFunc("POST /api/v1/networks/{namespace}/servers/{name}/world/view", s.handleWorldView)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})

	if s.opts.StaticFS != nil {
		mux.Handle("/", http.FileServerFS(s.opts.StaticFS))
	} else {
		mux.HandleFunc("/", http.NotFound)
	}

	return mux
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	networks, err := s.opts.Snapshots.AccessibleNetworks(r.Context(), p, s.opts.Auth)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "could not list networks")
		return
	}
	groups := p.Groups
	if groups == nil {
		groups = []string{}
	}
	if networks == nil {
		networks = []NetworkAccess{}
	}
	writeJSON(w, http.StatusOK, struct {
		User     string          `json:"user"`
		Groups   []string        `json:"groups"`
		Networks []NetworkAccess `json:"networks"`
	}{
		User:     p.User,
		Groups:   groups,
		Networks: networks,
	})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	if _, ok := s.requireRole(w, r, ns, RoleView); !ok {
		return
	}
	snap, err := s.opts.Snapshots.Snapshot(r.Context(), ns)
	if err != nil {
		if errors.Is(err, ErrNoNetwork) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "could not read network state")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	if _, ok := s.requireRole(w, r, ns, RoleView); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.opts.History.Groups(ns))
}

func (s *Server) handleInstanceHistory(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	if _, ok := s.requireRole(w, r, ns, RoleView); !ok {
		return
	}
	history, ok := s.opts.History.Instance(ns, r.PathValue("name"))
	if !ok {
		writeJSONError(w, http.StatusNotFound, "nothing recorded for this instance")
		return
	}
	writeJSON(w, http.StatusOK, history)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	if _, ok := s.requireRole(w, r, ns, RoleView); !ok {
		return
	}
	snap, err := s.opts.Snapshots.Snapshot(r.Context(), ns)
	if err != nil {
		if errors.Is(err, ErrNoNetwork) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "could not read network state")
		return
	}
	initial, err := json.Marshal(snap)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not encode snapshot")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	ch, unsub, err := s.opts.Hub.Subscribe(ns)
	if err != nil {
		if errors.Is(err, ErrTooManyClients) {
			writeJSONError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "could not subscribe to events")
		return
	}
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeSSEFrame(w, flusher, "snapshot", initial); err != nil {
		return
	}

	ticker := time.NewTicker(sseKeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.streamCtx.Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if err := writeSSEFrame(w, flusher, ev.Type, ev.Data); err != nil {
				return
			}
		case <-ticker.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleRetire(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	name := r.PathValue("name")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	issuer := clipRunes(p.User, issuerMaxRunes)
	applied, err := s.opts.Writer.Retire(r.Context(), ns, name)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchServer):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not retire instance")
		return
	case !applied:
		writeJSONError(w, http.StatusConflict, "already retiring")
		return
	}

	log.FromContext(r.Context()).WithName("webserver").Info(
		"retiring an instance from the web interface",
		"namespace", ns, "instance", name, "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Name     string `json:"name"`
		Retiring bool   `json:"retiring"`
	}{Name: name, Retiring: true})
}

func (s *Server) handleUnretire(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	name := r.PathValue("name")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	issuer := clipRunes(p.User, issuerMaxRunes)
	err := s.opts.Writer.Unretire(r.Context(), ns, name)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchServer):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotRetiring), errors.Is(err, agentserver.ErrServerStopping):
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not unretire server")
		return
	}

	log.FromContext(r.Context()).WithName("webserver").Info(
		"unretiring a server from the web interface",
		"namespace", ns, "server", name, "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Name     string `json:"name"`
		Retiring bool   `json:"retiring"`
	}{Name: name, Retiring: false})
}

func (s *Server) handleStopServer(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	name := r.PathValue("name")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	issuer := clipRunes(p.User, issuerMaxRunes)
	err := s.opts.Writer.StopServer(r.Context(), ns, name)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchServer):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotAnInstance):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not stop server")
		return
	}

	log.FromContext(r.Context()).WithName("webserver").Info(
		"stopping an on-demand server from the web interface",
		"namespace", ns, "server", name, "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Name     string `json:"name"`
		Stopping bool   `json:"stopping"`
	}{Name: name, Stopping: true})
}

func (s *Server) handleForceStop(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	name := r.PathValue("name")
	p, ok := s.requireRole(w, r, ns, RoleConsole)
	if !ok || !s.confirmLease(r.Context(), w) {
		return
	}
	issuer := clipRunes(p.User, issuerMaxRunes)
	logger := log.FromContext(r.Context()).WithName("webserver")

	err := s.opts.Writer.ForceStop(r.Context(), ns, name)
	if err == nil {
		logger.Info("force-stopping a server from the web console",
			"namespace", ns, "server", name, "issuer", issuer)
		s.recordOnServer(r.Context(), ns, name, corev1.EventTypeWarning, phase.ReasonForceStopped, "ForceStop",
			fmt.Sprintf("force-stopped by %s from the web console", issuer))
		s.afterMutation(ns)
		writeJSON(w, http.StatusOK, struct {
			Name string `json:"name"`
			Role string `json:"role"`
		}{Name: name, Role: podspec.RoleServer})
		return
	}

	if errors.Is(err, agentserver.ErrNotAServer) || errors.Is(err, agentserver.ErrNoSuchServer) {
		var proxyPod corev1.Pod
		haveProxyPod := s.reader.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: name}, &proxyPod) == nil

		proxyErr := s.opts.Writer.ForceStopProxy(r.Context(), ns, name)
		switch {
		case proxyErr == nil:
			logger.Info("force-stopping a proxy from the web console",
				"namespace", ns, "proxy", name, "issuer", issuer)
			if s.opts.Recorder != nil && haveProxyPod {
				s.opts.Recorder.Eventf(&proxyPod, nil, corev1.EventTypeWarning, phase.ReasonForceStopped, "ForceStop",
					"%s", fmt.Sprintf("force-stopped by %s from the web console", issuer))
			}
			s.afterMutation(ns)
			writeJSON(w, http.StatusOK, struct {
				Name string `json:"name"`
				Role string `json:"role"`
			}{Name: name, Role: podspec.RoleProxy})
			return
		case errors.Is(proxyErr, agentserver.ErrNoSuchProxy):
			writeJSONError(w, http.StatusNotFound, "no server or proxy by that name")
			return
		case errors.Is(proxyErr, agentserver.ErrNotLeader), errors.Is(proxyErr, agentserver.ErrLeaseUnconfirmed):
			writeJSONError(w, http.StatusServiceUnavailable, proxyErr.Error())
			return
		default:
			writeJSONError(w, http.StatusServiceUnavailable, "could not force-stop proxy")
			return
		}
	}

	if errors.Is(err, agentserver.ErrNotLeader) || errors.Is(err, agentserver.ErrLeaseUnconfirmed) {
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSONError(w, http.StatusServiceUnavailable, "could not force-stop server")
}

type scaleRequest struct {
	Replicas        *int32 `json:"replicas"`
	DurationSeconds int64  `json:"durationSeconds"`
}

func (s *Server) handleScalePin(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	group := r.PathValue("group")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	var req scaleRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Replicas == nil || *req.Replicas < 0 {
		writeJSONError(w, http.StatusBadRequest, "replicas must be a non-negative integer")
		return
	}
	if req.DurationSeconds < 0 || req.DurationSeconds > maxScaleDurationSeconds {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("durationSeconds must be between 0 and %d", maxScaleDurationSeconds))
		return
	}
	duration := defaultScaleDuration
	if req.DurationSeconds > 0 {
		duration = time.Duration(req.DurationSeconds) * time.Second
	}

	headroom, err := s.opts.Writer.Headroom(r.Context(), ns, group)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchGroup):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrGroupNotScalable):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not read group headroom")
		return
	}
	if *req.Replicas > headroom.MaxReplicas {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("replicas %d exceeds maxReplicas %d", *req.Replicas, headroom.MaxReplicas))
		return
	}

	expiresAt := s.now().Add(duration)
	err = s.opts.Writer.Pin(r.Context(), ns, group, *req.Replicas, expiresAt)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchGroup):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrGroupNotScalable):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not pin group")
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	log.FromContext(r.Context()).WithName("webserver").Info(
		"pinning a group from the web interface",
		"namespace", ns, "group", group, "replicas", *req.Replicas, "expiresAt", expiresAt.UTC(), "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Group     string    `json:"group"`
		Replicas  int32     `json:"replicas"`
		ExpiresAt time.Time `json:"expiresAt"`
	}{Group: group, Replicas: *req.Replicas, ExpiresAt: expiresAt.UTC()})
}

func (s *Server) handleScaleReset(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	group := r.PathValue("group")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	removed, err := s.opts.Writer.StopBoosts(r.Context(), ns, group)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchGroup):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not reset group scale")
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	log.FromContext(r.Context()).WithName("webserver").Info(
		"resetting group scale boosts from the web interface",
		"namespace", ns, "group", group, "removed", removed, "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Group   string `json:"group"`
		Removed int    `json:"removed"`
	}{Group: group, Removed: removed})
}

type memberResourcesRequest struct {
	MemoryRequest string `json:"memoryRequest"`
	MemoryLimit   string `json:"memoryLimit"`
	CPURequest    string `json:"cpuRequest"`
	CPULimit      string `json:"cpuLimit"`
	Heap          string `json:"heap"`
}

type startMemberRequest struct {
	Key       string                  `json:"key"`
	Resources *memberResourcesRequest `json:"resources"`
}

func (s *Server) handleStartMember(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	group := r.PathValue("group")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	var req startMemberRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "key is required")
		return
	}
	var startRes *agentpb.StartResources
	if req.Resources != nil {
		startRes = &agentpb.StartResources{
			MemoryRequest: req.Resources.MemoryRequest,
			MemoryLimit:   req.Resources.MemoryLimit,
			CpuRequest:    req.Resources.CPURequest,
			CpuLimit:      req.Resources.CPULimit,
			Heap:          req.Resources.Heap,
		}
	}

	started, err := s.opts.Writer.StartServer(r.Context(), ns, group, key, startRes)
	if err != nil {
		writeStartMemberError(w, err)
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	log.FromContext(r.Context()).WithName("webserver").Info(
		"starting an on-demand member from the web interface",
		"namespace", ns, "group", group, "key", key, "server", started.Name, "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Name           string `json:"name"`
		AlreadyRunning bool   `json:"alreadyRunning"`
	}{Name: started.Name, AlreadyRunning: started.AlreadyRunning})
}

func writeStartMemberError(w http.ResponseWriter, err error) {
	var refusal *agentserver.ResourceRefusal
	switch {
	case errors.Is(err, agentserver.ErrNoSuchGroup), errors.Is(err, agentserver.ErrNetworkMissing):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, agentserver.ErrGroupNotOnDemand),
		errors.Is(err, instance.ErrBadKey),
		errors.Is(err, agentserver.ErrNoMemberResources),
		errors.As(err, &refusal):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, agentserver.ErrTooManyInstances),
		errors.Is(err, agentserver.ErrNoCeiling),
		errors.Is(err, agentserver.ErrInstanceStopping),
		errors.Is(err, agentserver.ErrWorldDeleting),
		errors.Is(err, agentserver.ErrWorldAttached),
		errors.Is(err, agentserver.ErrInstancesDraining),
		errors.Is(err, agentserver.ErrNameTaken):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeJSONError(w, http.StatusServiceUnavailable, "could not start member")
	}
}

func (s *Server) handleDeleteMember(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	group := r.PathValue("group")
	key := r.PathValue("key")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	deleted, err := s.opts.Writer.DeleteServer(r.Context(), ns, group, key)
	switch {
	case errors.Is(err, agentserver.ErrNoSuchGroup), errors.Is(err, agentserver.ErrNoSuchServer):
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, agentserver.ErrGroupNotOnDemand),
		errors.Is(err, instance.ErrBadKey),
		errors.Is(err, agentserver.ErrWorldSyncOff):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, agentserver.ErrForeignClaim),
		errors.Is(err, agentserver.ErrUnkeyedWorld),
		errors.Is(err, agentserver.ErrWorldDeleting):
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, agentserver.ErrNotLeader), errors.Is(err, agentserver.ErrLeaseUnconfirmed):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "could not delete member")
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	log.FromContext(r.Context()).WithName("webserver").Info(
		"deleting an on-demand member from the web interface",
		"namespace", ns, "group", group, "key", key, "server", deleted.Name, "worldDeleted", deleted.World, "issuer", issuer,
	)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		Name         string `json:"name"`
		WorldDeleted bool   `json:"worldDeleted"`
	}{Name: deleted.Name, WorldDeleted: deleted.World})
}

type startMatchRequest struct {
	Game       string            `json:"game"`
	Attributes map[string]string `json:"attributes"`
}

func (s *Server) handleStartMatch(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	if s.opts.Matches == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "matches are not enabled on this operator")
		return
	}
	var req startMatchRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	game := strings.TrimSpace(req.Game)
	if game == "" {
		writeJSONError(w, http.StatusBadRequest, "game is required")
		return
	}
	logger := log.FromContext(r.Context()).WithName("webserver")
	m, err := s.opts.Matches.StartMatch(r.Context(), logger, ns, game, req.Attributes)
	if err != nil {
		writeMatchError(w, err)
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	logger.Info("starting a match from the web interface",
		"namespace", ns, "game", game, "match", m.GetId(), "server", m.GetServer(), "issuer", issuer)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		ID         string            `json:"id"`
		Game       string            `json:"game"`
		Number     int32             `json:"number"`
		Server     string            `json:"server"`
		State      string            `json:"state"`
		Attributes map[string]string `json:"attributes,omitempty"`
		MaxPlayers int32             `json:"maxPlayers"`
	}{
		ID:         m.GetId(),
		Game:       m.GetGame(),
		Number:     m.GetNumber(),
		Server:     m.GetServer(),
		State:      m.GetState().String(),
		Attributes: m.GetAttributes(),
		MaxPlayers: m.GetMaxPlayers(),
	})
}

func (s *Server) handleEndMatch(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	id := r.PathValue("id")
	p, ok := s.requireRole(w, r, ns, RoleOperate)
	if !ok || !s.checkLeaseFresh(w) {
		return
	}
	if s.opts.Matches == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "matches are not enabled on this operator")
		return
	}
	logger := log.FromContext(r.Context()).WithName("webserver")
	if err := s.opts.Matches.EndMatch(r.Context(), logger, ns, id); err != nil {
		writeMatchError(w, err)
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	logger.Info("ending a match from the web interface",
		"namespace", ns, "match", id, "issuer", issuer)
	s.afterMutation(ns)
	writeJSON(w, http.StatusOK, struct {
		ID    string `json:"id"`
		Ended bool   `json:"ended"`
	}{ID: id, Ended: true})
}

func writeMatchError(w http.ResponseWriter, err error) {
	var merr *agentserver.MatchError
	if errors.As(err, &merr) {
		switch merr.Kind {
		case agentpb.RequestError_NOT_FOUND:
			writeJSONError(w, http.StatusNotFound, merr.Message)
		case agentpb.RequestError_REFUSED:
			writeJSONError(w, http.StatusBadRequest, merr.Message)
		default:
			writeJSONError(w, http.StatusServiceUnavailable, merr.Message)
		}
		return
	}
	writeJSONError(w, http.StatusServiceUnavailable, "could not process match request")
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	name := r.PathValue("name")
	if _, ok := s.requireRole(w, r, ns, RoleLogs); !ok {
		return
	}
	if s.logStreamer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "log streaming is not configured")
		return
	}

	tail := int64(DefaultLogTail)
	if rawTail := r.URL.Query().Get("tail"); rawTail != "" {
		parsed, err := strconv.ParseInt(rawTail, 10, 64)
		if err != nil || parsed < 1 || parsed > MaxLogTail {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("tail must be between 1 and %d", MaxLogTail))
			return
		}
		tail = parsed
	}
	previous := false
	if rawPrev := r.URL.Query().Get("previous"); rawPrev != "" {
		parsed, err := strconv.ParseBool(rawPrev)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "previous must be true or false")
			return
		}
		previous = parsed
	}

	pod, err := ResolveManagedPod(r.Context(), s.reader, ns, name)
	if err != nil {
		if errors.Is(err, ErrNoNetwork) || errors.Is(err, ErrPodNotFound) || errors.Is(err, ErrPodNotManaged) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "could not resolve instance")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopCancel := context.AfterFunc(s.streamCtx, cancel)
	defer stopCancel()

	var writeMu sync.Mutex
	var stopKeepalive func()
	opened := false
	err = s.logStreamer.stream(ctx, pod, tail, previous, func() {
		opened = true
		writeMu.Lock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		writeMu.Unlock()

		kaDone := make(chan struct{})
		var kaWG sync.WaitGroup
		kaWG.Add(1)
		go func() {
			defer kaWG.Done()
			ticker := time.NewTicker(sseKeepaliveInterval)
			defer ticker.Stop()
			for {
				select {
				case <-kaDone:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					writeMu.Lock()
					_, writeErr := io.WriteString(w, ": keepalive\n\n")
					if writeErr == nil {
						flusher.Flush()
					}
					writeMu.Unlock()
					if writeErr != nil {
						cancel()
						return
					}
				}
			}
		}()
		stopKeepalive = func() {
			close(kaDone)
			kaWG.Wait()
		}
	}, func(line string) error {
		payload, err := json.Marshal(struct {
			Text string `json:"text"`
		}{Text: line})
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeSSEFrame(w, flusher, "line", payload)
	})
	if stopKeepalive != nil {
		stopKeepalive()
	}

	if !opened {
		switch {
		case errors.Is(err, ErrTooManyLogStreams):
			writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		case apierrors.IsNotFound(err):
			writeJSONError(w, http.StatusNotFound, "logs not found")
		case apierrors.IsBadRequest(err):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case ctx.Err() != nil:
			return
		default:
			writeJSONError(w, http.StatusServiceUnavailable, "could not open log stream")
		}
		return
	}

	if err == nil {
		_ = writeSSEFrame(w, flusher, "end", []byte("{}"))
		return
	}
	if ctx.Err() != nil {
		return
	}
	payload, _ := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: err.Error()})
	_ = writeSSEFrame(w, flusher, "error", payload)
}

type consoleRequest struct {
	Command string `json:"command"`
}

func (s *Server) handleConsole(w http.ResponseWriter, r *http.Request) {
	ns := r.PathValue("namespace")
	name := r.PathValue("name")
	p, ok := s.requireRole(w, r, ns, RoleConsole)
	if !ok || !s.confirmLease(r.Context(), w) {
		return
	}

	var req consoleRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var networks spawneryv1alpha1.NetworkList
	if err := s.reader.List(r.Context(), &networks, client.InNamespace(ns)); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "could not read network")
		return
	}
	if len(networks.Items) == 0 {
		writeJSONError(w, http.StatusNotFound, ErrNoNetwork.Error())
		return
	}
	netObj := &networks.Items[0]
	if !netObj.ExecuteEnabled() {
		writeJSONError(w, http.StatusForbidden, "execute is not enabled on this network")
		return
	}

	cmd, err := SanitizeCommand(req.Command)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	pod, err := ResolveManagedPod(r.Context(), s.reader, ns, name)
	if err != nil {
		if errors.Is(err, ErrNoNetwork) || errors.Is(err, ErrPodNotFound) || errors.Is(err, ErrPodNotManaged) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "could not resolve instance")
		return
	}
	if pod.Pod.Status.Phase != corev1.PodRunning || !pod.Pod.DeletionTimestamp.IsZero() {
		writeJSONError(w, http.StatusConflict, "instance is not running")
		return
	}
	if s.opts.Stdin == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "console input is not configured")
		return
	}

	if err := s.opts.Stdin.Send(r.Context(), pod, cmd); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "could not deliver command")
		return
	}

	issuer := clipRunes(p.User, issuerMaxRunes)
	log.FromContext(r.Context()).WithName("webserver").Info(
		"running a web console command",
		"network", netObj.Name, "namespace", ns, "target", name, "role", pod.Role, "issuer", issuer, "command", cmd,
	)

	note := fmt.Sprintf("%s ran %s from the web console", issuer, cmd)
	switch pod.Role {
	case podspec.RoleServer:
		s.recordOnServer(r.Context(), ns, name, corev1.EventTypeNormal, "CommandExecuted", "Execute", note)
	case podspec.RoleProxy:
		if s.opts.Recorder != nil {
			s.opts.Recorder.Eventf(pod.Pod, nil, corev1.EventTypeNormal, "CommandExecuted", "Execute", "%s", note)
		}
	}

	writeJSON(w, http.StatusOK, struct {
		Target  string `json:"target"`
		Command string `json:"command"`
	}{Target: name, Command: cmd})
}

func (s *Server) requireRole(w http.ResponseWriter, r *http.Request, namespace string, role Role) (Principal, bool) {
	p, ok := PrincipalFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return Principal{}, false
	}
	if !p.Capabilities(namespace, s.opts.Auth).Has(role) {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return Principal{}, false
	}
	return p, true
}

func (s *Server) checkLeaseFresh(w http.ResponseWriter) bool {
	if s.opts.Lease != nil && !s.opts.Lease.Fresh() {
		writeJSONError(w, http.StatusServiceUnavailable, "operator is not the active leader")
		return false
	}
	return true
}

func (s *Server) confirmLease(ctx context.Context, w http.ResponseWriter) bool {
	if !s.checkLeaseFresh(w) {
		return false
	}
	if s.opts.Lease != nil {
		if err := s.opts.Lease.Confirm(ctx); err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "operator could not confirm leadership")
			return false
		}
	}
	return true
}

func (s *Server) afterMutation(namespace string) {
	s.opts.Snapshots.Invalidate(namespace)
	go s.opts.Hub.SendState(s.streamCtx, namespace)
}

func (s *Server) recordOnServer(ctx context.Context, namespace, name, eventType, reason, action, note string) {
	if s.opts.Recorder == nil {
		return
	}
	var srv spawneryv1alpha1.Server
	if err := s.reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &srv); err != nil {
		return
	}
	s.opts.Recorder.Eventf(&srv, nil, eventType, reason, action, "%s", note)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	body := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(body)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: msg})
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, event string, data []byte) error {
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}
