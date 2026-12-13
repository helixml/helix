package hydra

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
)

const (
	// DefaultSocketPath is the default Unix socket path for Hydra API
	DefaultSocketPath = "/var/run/hydra/hydra.sock"

	// Version is the Hydra version
	Version = "1.0.0"
)

// Server is the Hydra HTTP server
type Server struct {
	manager             *Manager
	devContainerManager *DevContainerManager // Dev container management (desktop container lifecycle)
	sandboxOps          *SandboxOps          // Sandboxes API: exec/files/terminal helpers
	logBuffer           *LogBuffer           // In-memory ring of recent log lines for /logs ws endpoint
	socketPath          string
	listener            net.Listener
	server              *http.Server
	router              *mux.Router
	apiProxyServer      *http.Server
	apiProxyListener    net.Listener
	apiProxyRetryCancel context.CancelFunc
	apiProxyRetryDone   sync.WaitGroup
	sshProxyListener    net.Listener
	sshProxyRetryCancel context.CancelFunc
	sshProxyRetryDone   sync.WaitGroup
}

// StartSandboxAPIProxy exposes the fixed Helix API upstream on the isolated
// session bridge. It deliberately uses its own HTTP server and handler rather
// than Hydra's control router, which must remain reachable only over its Unix
// socket and RevDial transport.
func (s *Server) StartSandboxAPIProxy(listenAddr, rawUpstream string) error {
	if listenAddr == "" {
		listenAddr = SandboxAPIProxyListenAddress
	}
	if s.apiProxyServer != nil {
		return fmt.Errorf("sandbox API proxy already started")
	}

	handler, err := newSandboxAPIProxyHandler(rawUpstream)
	if err != nil {
		return err
	}
	return s.startSandboxAPIProxy(listenAddr, rawUpstream, handler)
}

func (s *Server) startSandboxAPIProxy(listenAddr, rawUpstream string, handler http.Handler) error {
	if s.apiProxyServer != nil {
		return fmt.Errorf("sandbox API proxy already started")
	}
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen for sandbox API proxy on %s: %w", listenAddr, err)
	}

	s.apiProxyListener = listener
	proxyServer := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	s.apiProxyServer = proxyServer
	go func() {
		if err := proxyServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Error().Err(err).Msg("Sandbox API proxy server error")
		}
	}()

	log.Info().Str("listen", listener.Addr().String()).Str("upstream", rawUpstream).
		Msg("Sandbox API proxy started")
	return nil
}

// StartSandboxAPIProxyWithRetry validates the upstream synchronously, then
// retries transient listener failures without taking Hydra's lifecycle API
// down. This handles hot deployments where dockerd has not recreated the
// sandbox bridge address yet.
func (s *Server) StartSandboxAPIProxyWithRetry(ctx context.Context, listenAddr, rawUpstream string, retryInterval time.Duration) error {
	if listenAddr == "" {
		listenAddr = SandboxAPIProxyListenAddress
	}
	if retryInterval <= 0 {
		retryInterval = 2 * time.Second
	}
	if s.apiProxyServer != nil || s.apiProxyRetryCancel != nil {
		return fmt.Errorf("sandbox API proxy already started")
	}
	handler, err := newSandboxAPIProxyHandler(rawUpstream)
	if err != nil {
		return err
	}
	retryCtx, cancel := context.WithCancel(ctx)
	s.apiProxyRetryCancel = cancel
	s.apiProxyRetryDone.Add(1)
	go func() {
		defer s.apiProxyRetryDone.Done()
		for {
			if err := s.startSandboxAPIProxy(listenAddr, rawUpstream, handler); err == nil {
				return
			} else {
				log.Warn().Err(err).Dur("retry_in", retryInterval).Msg("Sandbox API proxy listener unavailable")
			}
			timer := time.NewTimer(retryInterval)
			select {
			case <-retryCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return nil
}

func newSandboxAPIProxyHandler(rawUpstream string) (http.Handler, error) {
	if rawUpstream == "" {
		return nil, fmt.Errorf("sandbox API proxy upstream URL is required")
	}
	// Tolerate a scheme-less HELIX_API_URL (e.g. "api:8080"): coerce to http
	// rather than rejecting, which previously log.Fatal'd hydra into a boot
	// crash-loop and took the whole sandbox host offline.
	if !strings.Contains(rawUpstream, "://") {
		rawUpstream = "http://" + rawUpstream
	}
	target, err := url.Parse(rawUpstream)
	if err != nil {
		return nil, fmt.Errorf("parse sandbox API proxy upstream URL: %w", err)
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, fmt.Errorf("sandbox API proxy upstream scheme must be http or https")
	}
	if target.Host == "" {
		return nil, fmt.Errorf("sandbox API proxy upstream host is required")
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	// Match every sibling sandbox→API client (RevDial, heartbeat, settings
	// daemon), which skip verification so private-CA enterprise installs work.
	// Without this the proxy 502s all in-session traffic against a private CA
	// while the sandbox still registers healthy over RevDial.
	proxy.Transport = &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // TODO: trust the deployment CA instead
	}
	director := proxy.Director
	proxy.Director = func(req *http.Request) {
		director(req)
		req.Host = target.Host
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, proxyErr error) {
		log.Warn().Err(proxyErr).Str("method", r.Method).Str("path", r.URL.Path).
			Msg("Sandbox API proxy request failed")
		http.Error(w, "Helix API unavailable", http.StatusBadGateway)
	}

	// Defense in depth: the session bridge must not reach diagnostic surfaces
	// even though the API happens to serve them. /debug/pprof through the
	// isolated route re-exposed goroutine/heap dumps unauth (infra#70 N2).
	// Sandboxes only ever need /api/v1/* and /v1/*.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/debug" || strings.HasPrefix(r.URL.Path, "/debug/") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}

// NewServer creates a new Hydra server with an internally-allocated log
// buffer. Use NewServerWithLogBuffer when the caller wants to tee zerolog
// output (or other line streams) into the same buffer the /logs WS endpoint
// serves.
func NewServer(manager *Manager, socketPath string) *Server {
	return NewServerWithLogBuffer(manager, socketPath, NewLogBuffer(0))
}

// NewServerWithLogBuffer creates a Hydra server backed by the supplied log
// buffer. Used by cmd/hydra so the logger can tee into the same buffer the
// admin /logs WS endpoint exposes. logBuffer must not be nil.
func NewServerWithLogBuffer(manager *Manager, socketPath string, logBuffer *LogBuffer) *Server {
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	if logBuffer == nil {
		logBuffer = NewLogBuffer(0)
	}

	// Shared log buffer captures hydra-aggregated runner output: inner
	// container streams from DevContainerManager.streamContainerLogs plus
	// (when teed via LogBufferWriter at construction time) hydra's own
	// zerolog output. Exposed via /logs WS for admin live-tail through
	// RevDial.
	devContainerManager := NewDevContainerManagerWithLogBuffer(manager, logBuffer)

	return &Server{
		manager:             manager,
		devContainerManager: devContainerManager,
		sandboxOps:          NewSandboxOps(devContainerManager),
		logBuffer:           logBuffer,
		socketPath:          socketPath,
	}
}

// Start starts the HTTP server on Unix socket
func (s *Server) Start(ctx context.Context) error {
	// Remove stale socket
	os.Remove(s.socketPath)

	// Create socket directory
	socketDir := strings.TrimSuffix(s.socketPath, "/hydra.sock")
	if err := os.MkdirAll(socketDir, 0755); err != nil {
		return fmt.Errorf("failed to create socket directory: %w", err)
	}

	// Create Unix socket listener
	listener, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("failed to create Unix socket: %w", err)
	}
	s.listener = listener

	// Set socket permissions
	if err := os.Chmod(s.socketPath, 0660); err != nil {
		log.Warn().Err(err).Msg("Failed to set socket permissions")
	}

	// Create router
	router := mux.NewRouter()
	s.router = router
	s.registerRoutes(router)

	// Create HTTP server
	s.server = &http.Server{
		Handler: router,
	}

	// Start manager
	if err := s.manager.Start(ctx); err != nil {
		return fmt.Errorf("failed to start manager: %w", err)
	}

	// Recover any dev containers that are still running from before Hydra restarted
	// This MUST complete before we start accepting requests to avoid state corruption
	var dockerErr error
	for i := 0; i < 30; i++ {
		dockerErr = s.devContainerManager.RecoverDevContainersFromDocker(ctx, "")
		if dockerErr == nil {
			break
		}
		log.Info().Err(dockerErr).Int("attempt", i+1).Int("max_attempts", 30).Msg("Waiting for Docker to be ready...")
		time.Sleep(2 * time.Second)
	}
	if dockerErr != nil {
		return fmt.Errorf("Docker not available after 60s, Hydra cannot function without Docker: %w", dockerErr)
	}

	log.Info().
		Str("socket", s.socketPath).
		Msg("Hydra server started (docker-in-desktop mode)")

	// Start serving (blocks)
	go func() {
		if err := s.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			log.Error().Err(err).Msg("Hydra server error")
		}
	}()

	return nil
}

// Stop gracefully stops the server
func (s *Server) Stop(ctx context.Context) error {
	log.Info().Msg("Stopping Hydra server...")
	if s.apiProxyRetryCancel != nil {
		s.apiProxyRetryCancel()
		s.apiProxyRetryDone.Wait()
	}

	if s.apiProxyServer != nil {
		if err := s.apiProxyServer.Shutdown(ctx); err != nil {
			log.Error().Err(err).Msg("Error shutting down sandbox API proxy")
		}
	}
	if s.apiProxyListener != nil {
		s.apiProxyListener.Close()
	}
	s.stopSandboxSSHProxy()

	// Stop manager
	if err := s.manager.Stop(ctx); err != nil {
		log.Error().Err(err).Msg("Error stopping manager")
	}

	// Shutdown HTTP server
	if s.server != nil {
		if err := s.server.Shutdown(ctx); err != nil {
			log.Error().Err(err).Msg("Error shutting down HTTP server")
		}
	}

	// Close listener
	if s.listener != nil {
		s.listener.Close()
	}

	// Remove socket file
	os.Remove(s.socketPath)

	log.Info().Msg("Hydra server stopped")
	return nil
}

// registerRoutes registers all HTTP routes
func (s *Server) registerRoutes(router *mux.Router) {
	// Health check
	router.HandleFunc("/health", s.handleHealth).Methods("GET")
	router.HandleFunc("/ready", s.handleReady).Methods("GET")

	api := router.PathPrefix("/api/v1").Subrouter()

	// Dev container management (desktop container lifecycle)
	api.HandleFunc("/dev-containers", s.handleCreateDevContainer).Methods("POST")
	api.HandleFunc("/dev-containers", s.handleListDevContainers).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}", s.handleGetDevContainer).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/resources", s.handleUpdateDevContainerResources).Methods("PATCH")
	api.HandleFunc("/dev-containers/{session_id}", s.handleDeleteDevContainer).Methods("DELETE")
	api.HandleFunc("/dev-containers/{session_id}/destroy", s.handleDestroyDevContainer).Methods("POST")
	api.HandleFunc("/bot-homes/destroy", s.handleDestroyBotHome).Methods("POST")
	api.HandleFunc("/dev-containers/{session_id}/clients", s.handleGetDevContainerClients).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/video/stats", s.handleGetDevContainerVideoStats).Methods("GET")

	// Port proxy - forward HTTP requests to a port on the desktop container's network
	api.PathPrefix("/dev-containers/{session_id}/proxy/{port}").HandlerFunc(s.handleDevContainerProxy)

	// Inference proxy - forward OpenAI requests (chat/embeddings) to the local
	// inference-proxy, which routes to the active profile's model containers.
	// The API reaches this over the sandbox's outbound RevDial tunnel, so the
	// sandbox needs no inbound network reachability.
	api.PathPrefix("/inference/").HandlerFunc(s.handleInferenceProxy)

	// Golden cache management
	api.HandleFunc("/dev-containers/{session_id}/blkio", s.handleGetDevContainerBlkio).Methods("GET")

	api.HandleFunc("/golden-cache/{project_id}", s.handleDeleteGoldenCache).Methods("DELETE")
	api.HandleFunc("/golden-cache/{project_id}/build-result", s.handleGetGoldenBuildResult).Methods("GET")
	api.HandleFunc("/golden-cache/{project_id}/copy-progress", s.handleGetGoldenCopyProgress).Methods("GET")
	api.HandleFunc("/golden-cache/{project_id}/zfs-tree", s.handleGetZFSTree).Methods("GET")

	// Sandboxes API operations (exec, files, terminal) — keyed by session_id
	// (which doubles as the sandbox container key inside hydra).
	api.HandleFunc("/dev-containers/{session_id}/exec", s.handleSandboxExec).Methods("POST")
	api.HandleFunc("/dev-containers/{session_id}/exec/{cmd_id}", s.handleSandboxExecGet).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/exec/{cmd_id}/logs", s.handleSandboxExecLogs).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/exec/{cmd_id}/kill", s.handleSandboxExecKill).Methods("POST")
	api.HandleFunc("/dev-containers/{session_id}/exec", s.handleSandboxExecList).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/files", s.handleSandboxFile).Methods("GET", "PUT", "DELETE")
	api.HandleFunc("/dev-containers/{session_id}/files/list", s.handleSandboxFileList).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/terminal", s.handleSandboxTerminal).Methods("GET")
	api.HandleFunc("/dev-containers/{session_id}/forget", s.handleSandboxForget).Methods("POST")

	// Durable DB-driven garbage collection: the API computes the live-set from
	// Postgres and posts it here; hydra reconciles on-disk zvols + workspace dirs.
	api.HandleFunc("/gc/reconcile", s.handleGCReconcile).Methods("POST")

	// System stats (GPU info, active sessions)
	api.HandleFunc("/system/stats", s.handleSystemStats).Methods("GET")

	// Aggregated runner logs (admin live-tail). WebSocket upgrade; clients
	// receive a snapshot of recent lines then live-tail.
	api.HandleFunc("/logs", s.handleLogs).Methods("GET")

	// Version and route listing (for diagnosing version mismatches)
	api.HandleFunc("/version", s.handleVersion).Methods("GET")
}

// handleVersion returns version info and registered routes for diagnosing mismatches
func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	var routes []string
	s.router.Walk(func(route *mux.Route, router *mux.Router, ancestors []*mux.Route) error {
		path, err := route.GetPathTemplate()
		if err == nil {
			methods, _ := route.GetMethods()
			for _, m := range methods {
				routes = append(routes, m+" "+path)
			}
		}
		return nil
	})

	resp := &VersionResponse{
		Version: Version,
		Routes:  routes,
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleHealth returns server health status
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	resp := &HealthResponse{
		Status:          "healthy",
		ActiveInstances: 0,
		Version:         Version,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleReady reports whether Hydra can currently accept a new dev container.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.devContainerManager.Ready(ctx); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handleCreateDevContainer creates a new dev container (desktop container lifecycle)
func (s *Server) handleCreateDevContainer(w http.ResponseWriter, r *http.Request) {
	var req CreateDevContainerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid request: %s", err), http.StatusBadRequest)
		return
	}

	// Validate request
	if req.SessionID == "" {
		http.Error(w, "session_id is required", http.StatusBadRequest)
		return
	}
	if req.Image == "" {
		http.Error(w, "image is required", http.StatusBadRequest)
		return
	}
	if req.ContainerName == "" {
		http.Error(w, "container_name is required", http.StatusBadRequest)
		return
	}

	// Use the request context without a blanket timeout. CreateDevContainer
	// may copy a large golden cache (50+ GB) before touching Docker, and that
	// copy reports progress independently. Docker operation timeouts are
	// applied internally by CreateDevContainer once the copy is done.
	resp, err := s.devContainerManager.CreateDevContainer(r.Context(), &req)
	if err != nil {
		log.Error().Err(err).
			Str("session_id", req.SessionID).
			Str("container_name", req.ContainerName).
			Msg("Failed to create dev container")
		var inUse *BotHomeInUseError
		if errors.As(err, &inUse) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(CreateDevContainerConflict{
				Error:                  fmt.Sprintf("failed to create dev container: %s", err),
				BotHomeKey:             inUse.Key,
				BotHomeHolderSessionID: inUse.HolderSessionID,
			})
			return
		}
		status := http.StatusInternalServerError
		var capacityErr *DiskCapacityError
		if errors.As(err, &capacityErr) {
			status = http.StatusInsufficientStorage
		}
		http.Error(w, fmt.Sprintf("failed to create dev container: %s", err), status)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(resp)
}

// handleListDevContainers lists all active dev containers
func (s *Server) handleListDevContainers(w http.ResponseWriter, r *http.Request) {
	resp := s.devContainerManager.ListDevContainers(r.Context())

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleGetDevContainer returns status of a specific dev container
func (s *Server) handleGetDevContainer(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	sessionID := vars["session_id"]

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	resp, err := s.devContainerManager.GetDevContainer(ctx, sessionID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleUpdateDevContainerResources(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["session_id"]
	var req UpdateDevContainerResourcesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid request: %s", err), http.StatusBadRequest)
		return
	}
	if req.VCPUs < 0 || req.MemoryMB < 0 || (req.VCPUs == 0) != (req.MemoryMB == 0) {
		http.Error(w, "vcpus and memory_mb must both be positive or both be zero", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	resp, err := s.devContainerManager.UpdateDevContainerResources(ctx, sessionID, &req)
	if err != nil {
		log.Warn().Err(err).Str("session_id", sessionID).Msg("Failed to update dev container resources")
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleDeleteDevContainer stops and removes a dev container
func (s *Server) handleDeleteDevContainer(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	sessionID := vars["session_id"]

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	resp, err := s.devContainerManager.DeleteDevContainer(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).
			Str("session_id", sessionID).
			Msg("Failed to delete dev container")
		http.Error(w, fmt.Sprintf("failed to delete dev container: %s", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleDestroyDevContainer removes a dev container and every on-host resource
// its session owns. A separate route, not a DELETE flag, so an older hydra
// answers 404 instead of silently doing a plain stop.
func (s *Server) handleDestroyDevContainer(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["session_id"]

	// Destroy deletes workspaces and inner Docker data, which can be tens of GB.
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	resp, err := s.devContainerManager.DestroyDevContainer(ctx, sessionID, r.URL.Query().Get("spec_task_id"))
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to destroy dev container")
		http.Error(w, fmt.Sprintf("failed to destroy dev container: %s", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleDestroyBotHome retires or purges one Org Bot's durable home. It
// refuses while a running container mounts the home. Errors name where the
// data may still be, so the caller can persist that.
func (s *Server) handleDestroyBotHome(w http.ResponseWriter, r *http.Request) {
	var req DestroyBotHomeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid request: %s", err), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	resp, err := s.devContainerManager.DestroyBotHome(ctx, &req)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrBotHomeInUse) {
			status = http.StatusConflict
		}
		log.Error().Err(err).Str("bot_home", BotHomeKey(req.OrganizationID, req.BotID)).Msg("Failed to destroy bot home")
		http.Error(w, fmt.Sprintf("failed to destroy bot home: %s", err), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleGetDevContainerClients proxies a request to the desktop container's /clients endpoint
func (s *Server) handleGetDevContainerClients(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	sessionID := vars["session_id"]

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	container, err := s.devContainerManager.GetDevContainer(ctx, sessionID)
	if err != nil {
		http.Error(w, fmt.Sprintf("dev container not found: %s", err), http.StatusNotFound)
		return
	}

	if container.IPAddress == "" {
		http.Error(w, "dev container has no IP address", http.StatusServiceUnavailable)
		return
	}

	if container.Status != DevContainerStatusRunning {
		http.Error(w, fmt.Sprintf("dev container not running (status: %s)", container.Status), http.StatusServiceUnavailable)
		return
	}

	desktopURL := fmt.Sprintf("http://%s:9876/clients", container.IPAddress)

	req, err := http.NewRequestWithContext(ctx, "GET", desktopURL, nil)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to create request: %s", err), http.StatusInternalServerError)
		return
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Warn().Err(err).
			Str("session_id", sessionID).
			Str("desktop_url", desktopURL).
			Msg("Failed to query desktop /clients endpoint")
		emptyResp := struct {
			SessionID string        `json:"session_id"`
			Clients   []interface{} `json:"clients"`
		}{
			SessionID: sessionID,
			Clients:   []interface{}{},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(emptyResp)
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			w.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}
}

// handleGetDevContainerVideoStats proxies a request to the desktop container's /video/stats endpoint
func (s *Server) handleGetDevContainerVideoStats(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	sessionID := vars["session_id"]

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	container, err := s.devContainerManager.GetDevContainer(ctx, sessionID)
	if err != nil {
		http.Error(w, fmt.Sprintf("dev container not found: %s", err), http.StatusNotFound)
		return
	}

	if container.IPAddress == "" {
		http.Error(w, "dev container has no IP address", http.StatusServiceUnavailable)
		return
	}

	if container.Status != DevContainerStatusRunning {
		http.Error(w, fmt.Sprintf("dev container not running (status: %s)", container.Status), http.StatusServiceUnavailable)
		return
	}

	desktopURL := fmt.Sprintf("http://%s:9876/video/stats", container.IPAddress)

	req, err := http.NewRequestWithContext(ctx, "GET", desktopURL, nil)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to create request: %s", err), http.StatusInternalServerError)
		return
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Warn().Err(err).
			Str("session_id", sessionID).
			Str("desktop_url", desktopURL).
			Msg("Failed to query desktop /video/stats endpoint")
		emptyResp := struct {
			SessionID string        `json:"session_id"`
			Sources   []interface{} `json:"sources"`
		}{
			SessionID: sessionID,
			Sources:   []interface{}{},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(emptyResp)
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			w.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}
}

// handleDevContainerProxy forwards HTTP requests to a port on the desktop container's network.
func (s *Server) handleDevContainerProxy(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	sessionID := vars["session_id"]
	portStr := vars["port"]

	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil || port < 1 || port > 65535 {
		http.Error(w, fmt.Sprintf("invalid port: %s", portStr), http.StatusBadRequest)
		return
	}

	// The 30s bound is for the LOOKUP only. It used to bound the whole proxied
	// request too, which put a 30-second ceiling on every request to every
	// Helix-hosted web service — a slow API call, a long upload, an SSE stream.
	lookupCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	container, err := s.devContainerManager.GetDevContainer(lookupCtx, sessionID)
	if err != nil {
		http.Error(w, fmt.Sprintf("dev container not found: %s", err), http.StatusNotFound)
		return
	}

	if container.IPAddress == "" {
		http.Error(w, "dev container has no IP address", http.StatusServiceUnavailable)
		return
	}

	if container.Status != DevContainerStatusRunning {
		http.Error(w, fmt.Sprintf("dev container not running (status: %s)", container.Status), http.StatusServiceUnavailable)
		return
	}

	proxyPrefix := fmt.Sprintf("/api/v1/dev-containers/%s/proxy/%s", sessionID, portStr)
	targetPath := strings.TrimPrefix(r.URL.Path, proxyPrefix)
	if targetPath == "" {
		targetPath = "/"
	}

	targetHost := container.IPAddress
	if targetHost == "host" {
		targetHost = "localhost"
	}

	targetURL := fmt.Sprintf("http://%s:%d%s", targetHost, port, targetPath)
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}

	log.Debug().
		Str("session_id", sessionID).
		Int("port", port).
		Str("target_url", targetURL).
		Str("method", r.Method).
		Msg("Proxying request to dev container")

	if strings.ToLower(r.Header.Get("Upgrade")) == "websocket" {
		s.handleDevContainerWebSocketProxy(w, r, targetHost, port, targetPath)
		return
	}

	forwardToDevContainer(w, r, targetURL, sessionID, port)
}

// forwardToDevContainer proxies one plain HTTP request to a hosted web
// service and streams the answer back. Split out of handleDevContainerProxy so
// the timing behaviour can be tested without a dev container behind it.
func forwardToDevContainer(w http.ResponseWriter, r *http.Request, targetURL, sessionID string, port int) {
	// Bounded by the CLIENT: if the browser goes away, r.Context() is
	// cancelled and so is this. What the upstream may take is bounded by the
	// transport's header timeout, not by a flat wall-clock cap.
	proxyReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, r.Body)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to create proxy request: %s", err), http.StatusInternalServerError)
		return
	}

	for key, values := range r.Header {
		switch strings.ToLower(key) {
		case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
			"te", "trailers", "transfer-encoding", "upgrade":
			continue
		}
		for _, value := range values {
			proxyReq.Header.Add(key, value)
		}
	}

	proxyReq.Header.Set("X-Forwarded-For", r.RemoteAddr)
	proxyReq.Header.Set("X-Forwarded-Host", r.Host)
	proxyReq.Header.Set("X-Forwarded-Proto", "http")
	if r.TLS != nil {
		proxyReq.Header.Set("X-Forwarded-Proto", "https")
	}

	resp, err := devContainerProxyClient.Do(proxyReq)
	if err != nil {
		log.Warn().Err(err).
			Str("session_id", sessionID).
			Int("port", port).
			Str("target_url", targetURL).
			Msg("Failed to proxy request to dev container")
		// Signal upstream-unavailable to the API proxy (which serves a branded
		// page on the public host) and NEVER echo the raw dial error — it carries
		// the internal container IP. Detail stays in the log above.
		w.Header().Set("X-Helix-Upstream-Unavailable", "1")
		http.Error(w, "web service temporarily unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for key, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.Header().Set(devContainerUpstreamReachedHeader, "1")

	w.WriteHeader(resp.StatusCode)

	// Flush as we go, so a streamed response (SSE, chunked progress) reaches
	// the client as it is produced rather than when it finishes.
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			break
		}
	}
}

// devContainerProxyResponseHeaderTimeout bounds how long a hosted web service
// may take to START answering. Generous, because an API route can legitimately
// wait on a model for a minute or two before writing a byte; bounded, so a
// wedged upstream cannot hold a proxy connection forever. Once headers arrive
// the body streams for as long as the client stays connected.
const devContainerProxyResponseHeaderTimeout = 10 * time.Minute

// devContainerProxyTransport is shared so connections to a container are
// reused across requests.
var devContainerProxyTransport = &http.Transport{
	Proxy:                 nil,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ResponseHeaderTimeout: devContainerProxyResponseHeaderTimeout,
	IdleConnTimeout:       90 * time.Second,
	MaxIdleConnsPerHost:   16,
}

// devContainerProxyClient has NO overall Timeout. It covered reading the body
// as well, so it capped every response at 30s end to end. Found on we-find.ai,
// a Helix-hosted site, 30 Sept 2026: a CV parse or advert generation taking 32s
// came back as this proxy's 502 → the branded "Starting up" page at exactly
// 30.3s, while the same call made directly to its backend returned 200. That is
// the "Match service unavailable" from the Find AI demo.
var devContainerProxyClient = &http.Client{
	Transport: devContainerProxyTransport,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// inferenceProxyAddr is the host:port of the local inference-proxy process
// (same sandbox container). inference-proxy listens on 0.0.0.0:8090 by default;
// hydra reaches it over loopback. Overridable for non-default deployments.
func inferenceProxyAddr() string {
	if v := strings.TrimSpace(os.Getenv("HELIX_INFERENCE_PROXY_ADDR")); v != "" {
		return v
	}
	return "127.0.0.1:8090"
}

// handleInferenceProxy forwards an OpenAI request (arriving over the RevDial
// tunnel under /api/v1/inference/*) to the local inference-proxy. The API server
// reaches this endpoint via the sandbox's outbound tunnel, so the sandbox needs
// no inbound reachability.
//
// FlushInterval -1 streams each write immediately, so SSE chat completions
// arrive chunk-by-chunk rather than being buffered — important in this
// double-proxy path (API -> hydra -> inference-proxy), matching how
// anthropic.Proxy streams. Cancellation is bounded by r.Context(): when the API
// side closes the tunnel conn (e.g. its dispatch deadline fires), this request's
// context is cancelled and ReverseProxy aborts the upstream call.
func (s *Server) handleInferenceProxy(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/v1/inference"
	r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
	if r.URL.Path == "" {
		r.URL.Path = "/"
	}

	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: inferenceProxyAddr()})
	proxy.FlushInterval = -1
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		log.Warn().Err(err).Str("path", req.URL.Path).Msg("Failed to proxy inference request")
		http.Error(w, fmt.Sprintf("failed to connect to inference-proxy: %s", err), http.StatusBadGateway)
	}
	proxy.ServeHTTP(w, r)
}

// handleDevContainerWebSocketProxy handles WebSocket upgrade requests to dev container ports
func (s *Server) handleDevContainerWebSocketProxy(w http.ResponseWriter, r *http.Request, targetHost string, port int, targetPath string) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "WebSocket not supported", http.StatusInternalServerError)
		return
	}

	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to hijack connection: %s", err), http.StatusInternalServerError)
		return
	}
	defer clientConn.Close()

	targetAddr := fmt.Sprintf("%s:%d", targetHost, port)
	targetConn, err := net.Dial("tcp", targetAddr)
	if err != nil {
		clientConn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
		log.Warn().Err(err).Str("target", targetAddr).Msg("Failed to connect to target for WebSocket proxy")
		return
	}
	defer targetConn.Close()

	targetURL := fmt.Sprintf("http://%s%s", targetAddr, targetPath)
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}

	proxyReq, err := http.NewRequest(r.Method, targetURL, nil)
	if err != nil {
		clientConn.Write([]byte("HTTP/1.1 500 Internal Server Error\r\n\r\n"))
		return
	}

	for key, values := range r.Header {
		for _, value := range values {
			proxyReq.Header.Add(key, value)
		}
	}

	if err := proxyReq.Write(targetConn); err != nil {
		clientConn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
		return
	}

	targetReader := bufio.NewReader(targetConn)
	resp, err := http.ReadResponse(targetReader, proxyReq)
	if err != nil {
		clientConn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
		return
	}

	resp.Write(clientConn)

	if resp.StatusCode != http.StatusSwitchingProtocols {
		return
	}

	log.Debug().
		Str("target", targetAddr).
		Str("path", targetPath).
		Msg("WebSocket upgrade successful in dev container proxy")

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		io.Copy(targetConn, clientBuf)
	}()

	go func() {
		defer wg.Done()
		io.Copy(clientConn, targetReader)
	}()

	wg.Wait()
}

// handleGCReconcile reconciles on-disk ephemeral resources against the
// DB-derived live-set supplied by the API and reports what was (or would be)
// reaped.
func (s *Server) handleGCReconcile(w http.ResponseWriter, r *http.Request) {
	var req GCReconcileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid request: %s", err), http.StatusBadRequest)
		return
	}

	resp := s.devContainerManager.ReconcileGC(r.Context(), req)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleSystemStats returns GPU stats and session counts
func (s *Server) handleSystemStats(w http.ResponseWriter, r *http.Request) {
	gpus := getGPUInfo()
	containers := s.devContainerManager.ListDevContainers(r.Context())

	resp := &SystemStatsResponse{
		GPUs:             gpus,
		ActiveContainers: len(containers.Containers),
		ActiveSessions:   len(containers.Containers),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// getGPUInfo detects and queries GPU information
func getGPUInfo() []GPUInfo {
	var gpus []GPUInfo

	gpus = append(gpus, getNvidiaGPUs()...)

	if len(gpus) == 0 {
		gpus = append(gpus, getAMDGPUs()...)
	}

	return gpus
}

// getNvidiaGPUs queries NVIDIA GPUs using nvidia-smi
func getNvidiaGPUs() []GPUInfo {
	var gpus []GPUInfo

	if _, err := os.Stat("/usr/bin/nvidia-smi"); err != nil {
		return gpus
	}

	cmd := fmt.Sprintf("nvidia-smi --query-gpu=index,name,memory.total,memory.used,memory.free,utilization.gpu,temperature.gpu --format=csv,noheader,nounits 2>/dev/null")

	out, err := execCommand("sh", "-c", cmd)
	if err != nil {
		log.Debug().Err(err).Msg("Failed to query NVIDIA GPUs")
		return gpus
	}

	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		fields := strings.Split(line, ", ")
		if len(fields) < 7 {
			continue
		}

		var index, memTotal, memUsed, memFree, util, temp int64
		fmt.Sscanf(strings.TrimSpace(fields[0]), "%d", &index)
		fmt.Sscanf(strings.TrimSpace(fields[2]), "%d", &memTotal)
		fmt.Sscanf(strings.TrimSpace(fields[3]), "%d", &memUsed)
		fmt.Sscanf(strings.TrimSpace(fields[4]), "%d", &memFree)
		fmt.Sscanf(strings.TrimSpace(fields[5]), "%d", &util)
		fmt.Sscanf(strings.TrimSpace(fields[6]), "%d", &temp)

		gpus = append(gpus, GPUInfo{
			Index:       int(index),
			Name:        strings.TrimSpace(fields[1]),
			Vendor:      "nvidia",
			MemoryTotal: memTotal * 1024 * 1024,
			MemoryUsed:  memUsed * 1024 * 1024,
			MemoryFree:  memFree * 1024 * 1024,
			Utilization: int(util),
			Temperature: int(temp),
		})
	}

	return gpus
}

// getAMDGPUs queries AMD GPUs using rocm-smi or fallback detection
func getAMDGPUs() []GPUInfo {
	var gpus []GPUInfo

	hasRocmSmi := false
	if _, err := os.Stat("/usr/local/bin/rocm-smi"); err == nil {
		hasRocmSmi = true
	} else if _, err := os.Stat("/opt/rocm/bin/rocm-smi"); err == nil {
		hasRocmSmi = true
	}

	if hasRocmSmi {
		cmd := "rocm-smi --showid --showtemp --showuse --showmeminfo vram --csv 2>/dev/null"
		out, err := execCommand("sh", "-c", cmd)
		if err != nil {
			log.Debug().Err(err).Msg("Failed to query AMD GPUs via rocm-smi")
		} else {
			lines := strings.Split(strings.TrimSpace(out), "\n")
			for i, line := range lines {
				if i == 0 || line == "" {
					continue
				}
				fields := strings.Split(line, ",")
				if len(fields) < 4 {
					continue
				}

				var index int
				fmt.Sscanf(strings.TrimSpace(fields[0]), "%d", &index)

				gpus = append(gpus, GPUInfo{
					Index:  index,
					Name:   "AMD GPU",
					Vendor: "amd",
				})
			}
			if len(gpus) > 0 {
				return gpus
			}
		}
	}

	if _, err := os.Stat("/dev/kfd"); err == nil {
		matches, _ := filepath.Glob("/dev/dri/renderD*")
		gpuCount := len(matches)
		if gpuCount == 0 {
			gpuCount = 1
		}

		for i := 0; i < gpuCount; i++ {
			gpus = append(gpus, GPUInfo{
				Index:  i,
				Name:   "AMD GPU (detected via /dev/kfd)",
				Vendor: "amd",
			})
		}
		log.Info().Int("count", gpuCount).Msg("Detected AMD GPU(s) via /dev/kfd fallback")
	}

	return gpus
}

// execCommand runs a command and returns its output
func execCommand(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := &exec.Cmd{
		Path: name,
		Args: append([]string{name}, args...),
	}
	if filepath.Base(name) == name {
		if lp, err := exec.LookPath(name); err == nil {
			cmd.Path = lp
		}
	}

	out, err := cmd.Output()
	_ = ctx
	return string(out), err
}

// handleGetDevContainerBlkio returns cumulative blkio write/read bytes for a container.
func (s *Server) handleGetDevContainerBlkio(w http.ResponseWriter, r *http.Request) {
	sessionID := mux.Vars(r)["session_id"]
	if sessionID == "" {
		http.Error(w, "session_id required", http.StatusBadRequest)
		return
	}

	stats, err := s.devContainerManager.GetContainerBlkioStats(r.Context(), sessionID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
}

// handleDeleteGoldenCache removes the golden Docker cache for a project.
func (s *Server) handleGetGoldenBuildResult(w http.ResponseWriter, r *http.Request) {
	projectID := mux.Vars(r)["project_id"]
	if projectID == "" {
		http.Error(w, "project_id required", http.StatusBadRequest)
		return
	}

	result := s.devContainerManager.GetGoldenBuildResult(projectID)
	if result == nil {
		http.Error(w, "no build result available", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (s *Server) handleDeleteGoldenCache(w http.ResponseWriter, r *http.Request) {
	projectID := mux.Vars(r)["project_id"]
	if projectID == "" {
		http.Error(w, "project_id required", http.StatusBadRequest)
		return
	}

	if err := DeleteGolden(projectID); err != nil {
		log.Error().Err(err).Str("project_id", projectID).Msg("Failed to delete golden cache")
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

// handleGetZFSTree returns the ZFS snapshot and clone tree for a project's golden cache.
func (s *Server) handleGetZFSTree(w http.ResponseWriter, r *http.Request) {
	projectID := mux.Vars(r)["project_id"]
	if projectID == "" {
		http.Error(w, "project_id required", http.StatusBadRequest)
		return
	}

	tree, err := GetZFSTree(projectID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tree)
}

// handleGetGoldenCopyProgress returns the current golden cache copy progress.
func (s *Server) handleGetGoldenCopyProgress(w http.ResponseWriter, r *http.Request) {
	projectID := mux.Vars(r)["project_id"]
	if projectID == "" {
		http.Error(w, "project_id required", http.StatusBadRequest)
		return
	}

	progress := s.devContainerManager.GetGoldenCopyProgress(projectID)
	if progress == nil {
		http.Error(w, "no copy in progress", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(progress)
}
