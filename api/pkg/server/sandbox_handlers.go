package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// registerSandboxRegistryRoutes wires the sandbox host registry. The registry
// holds the host inventory (hostnames, internal addresses, GPUs), so it is not
// open to ordinary users:
//   - register/heartbeat are host-side calls and require the runner token
//   - list/deregister/disk-history require a global admin or the runner token
//   - blkio is also used by project members watching a golden build, so it
//     admits users and the runner token and is authorised per-session inside
//     the handler
//   - desktop-types exposes only the desktop type names any user may pick
func (apiServer *HelixAPIServer) registerSandboxRegistryRoutes(authRouter, runnerRouter, adminOrRunnerRouter, userOrRunnerRouter *mux.Router) {
	runnerRouter.HandleFunc("/sandboxes/register", apiServer.registerSandbox).Methods(http.MethodPost)
	runnerRouter.HandleFunc("/sandboxes/{id}/heartbeat", apiServer.sandboxHeartbeat).Methods(http.MethodPost)
	adminOrRunnerRouter.HandleFunc("/sandboxes/{id}/disk-history", apiServer.getDiskUsageHistory).Methods(http.MethodGet)
	adminOrRunnerRouter.HandleFunc("/sandboxes", apiServer.listSandboxes).Methods(http.MethodGet)
	adminOrRunnerRouter.HandleFunc("/sandboxes/{id}", apiServer.deregisterSandbox).Methods(http.MethodDelete)
	userOrRunnerRouter.HandleFunc("/sandboxes/{id}/containers/{session_id}/blkio", apiServer.getContainerBlkioStats).Methods(http.MethodGet)
	authRouter.HandleFunc("/sandbox-desktop-types", apiServer.listSandboxDesktopTypes).Methods(http.MethodGet)
}

// registerSandbox handles sandbox registration requests
// @Summary Register a sandbox instance
// @Description Register a new sandbox or update an existing one
// @Tags sandbox
// @Accept json
// @Produce json
// @Param sandbox body types.SandboxInstance true "Sandbox instance"
// @Success 200 {object} types.SandboxInstance
// @Router /api/v1/sandboxes/register [post]
func (apiServer *HelixAPIServer) registerSandbox(rw http.ResponseWriter, req *http.Request) {
	var instance types.SandboxInstance
	if err := json.NewDecoder(req.Body).Decode(&instance); err != nil {
		http.Error(rw, "Invalid request body", http.StatusBadRequest)
		return
	}

	if instance.ID == "" {
		http.Error(rw, "Sandbox ID is required", http.StatusBadRequest)
		return
	}
	if err := apiServer.authorizeRunnerIdentity(getRequestUser(req), instance.ID); err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}

	// Set defaults
	if instance.Status == "" {
		instance.Status = "online"
	}
	instance.LastSeen = time.Now()

	if err := apiServer.Store.RegisterSandboxInstance(req.Context(), &instance); err != nil {
		log.Error().Err(err).Str("sandbox_id", instance.ID).Msg("Failed to register sandbox")
		http.Error(rw, "Failed to register sandbox", http.StatusInternalServerError)
		return
	}

	log.Info().
		Str("sandbox_id", instance.ID).
		Str("hostname", instance.Hostname).
		Str("gpu_vendor", instance.GPUVendor).
		Msg("Sandbox registered")

	// Discover running containers from this newly registered sandbox.
	// This reconciles container state when the API restarts but containers
	// are still running on the sandbox.
	if apiServer.externalAgentExecutor != nil {
		go func() {
			// Use background context since the request context will be canceled
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := apiServer.externalAgentExecutor.DiscoverContainersFromSandbox(ctx, instance.ID); err != nil {
				log.Debug().Err(err).Str("sandbox_id", instance.ID).Msg("Container discovery failed on register")
			}
		}()
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(instance)
}

// sandboxHeartbeat handles sandbox heartbeat requests
// @Summary Update sandbox heartbeat
// @Description Update sandbox status and metrics
// @Tags sandbox
// @Accept json
// @Produce json
// @Param id path string true "Sandbox ID"
// @Param heartbeat body types.SandboxHeartbeatRequest true "Heartbeat data"
// @Success 200 {object} map[string]string
// @Router /api/v1/sandboxes/{id}/heartbeat [post]
func (apiServer *HelixAPIServer) sandboxHeartbeat(rw http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	sandboxID := vars["id"]
	if err := apiServer.authorizeRunnerIdentity(getRequestUser(req), sandboxID); err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}

	var heartbeat types.SandboxHeartbeatRequest
	if err := json.NewDecoder(req.Body).Decode(&heartbeat); err != nil {
		http.Error(rw, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Update heartbeat
	if err := apiServer.Store.UpdateSandboxHeartbeat(req.Context(), sandboxID, &heartbeat, apiServer.Cfg.SandboxMaxDevContainers); err != nil {
		log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to update sandbox heartbeat")
		http.Error(rw, "Failed to update heartbeat", http.StatusInternalServerError)
		return
	}
	apiServer.updateSandboxOOMMetrics(req.Context(), sandboxID, heartbeat.ContainerOOMKills, time.Now())
	apiServer.recordSessionResources(req.Context(), sandboxID, heartbeat.SessionResources, time.Now())

	// Sandbox-absorbs-runner pivot: if the heartbeat carries inference
	// fields (GPUs, ProfileStatus, etc.), push the latest state into the
	// in-memory inference router so /v1/chat/completions can find it.
	apiServer.refreshInferenceRouterFromHeartbeat(req.Context(), sandboxID, &heartbeat)

	// Store disk usage history for alerting and trends
	for _, diskMetric := range heartbeat.DiskUsage {
		history := &types.DiskUsageHistory{
			ID:         uuid.New().String(),
			SandboxID:  sandboxID,
			MountPoint: diskMetric.MountPoint,
			TotalBytes: diskMetric.TotalBytes,
			UsedBytes:  diskMetric.UsedBytes,
			AvailBytes: diskMetric.AvailBytes,
			AlertLevel: diskMetric.AlertLevel,
		}
		if err := apiServer.Store.CreateDiskUsageHistory(req.Context(), history); err != nil {
			log.Warn().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to store disk usage history")
		}
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]string{"status": "ok"})
}

// listSandboxes returns all registered sandbox instances
// @Summary List sandbox instances
// @Description Get all registered sandboxes
// @Tags sandbox
// @Produce json
// @Success 200 {array} types.SandboxInstance
// @Router /api/v1/sandboxes [get]
func (apiServer *HelixAPIServer) listSandboxes(rw http.ResponseWriter, req *http.Request) {
	instances, err := apiServer.Store.ListSandboxInstances(req.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to list sandboxes")
		http.Error(rw, "Failed to list sandboxes", http.StatusInternalServerError)
		return
	}
	// A per-runner token sees only its own host's row, not the fleet's
	// addresses and hardware. Admins and the shared token see every host.
	if user := getRequestUser(req); isRunner(user) && user.RunnerID != "" {
		own := []*types.SandboxInstance{}
		for _, instance := range instances {
			if types.RunnerIDsMatch(user.RunnerID, instance.ID) {
				own = append(own, instance)
			}
		}
		instances = own
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(instances)
}

// deregisterSandbox removes a sandbox instance
// @Summary Deregister a sandbox instance
// @Description Remove a sandbox from the registry
// @Tags sandbox
// @Param id path string true "Sandbox ID"
// @Success 200 {object} map[string]string
// @Router /api/v1/sandboxes/{id} [delete]
func (apiServer *HelixAPIServer) deregisterSandbox(rw http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	sandboxID := vars["id"]
	// Admins deregister any host; a runner only itself.
	if err := apiServer.authorizeRunnerIdentity(getRequestUser(req), sandboxID); err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}

	if err := apiServer.Store.DeregisterSandboxInstance(req.Context(), sandboxID); err != nil {
		log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to deregister sandbox")
		http.Error(rw, "Failed to deregister sandbox", http.StatusInternalServerError)
		return
	}

	log.Info().Str("sandbox_id", sandboxID).Msg("Sandbox deregistered")

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]string{"status": "deleted"})
}

// SandboxPlacementRequest sets the admin "inference only" flag on a runner.
type SandboxPlacementRequest struct {
	// Disabled stops new sandboxes being placed on the runner. Existing
	// sandboxes keep running. Required.
	Disabled *bool `json:"disabled"`
}

// setSandboxPlacement godoc
// @Summary Enable or disable sandbox placement on a runner
// @Description Marks a runner inference only (disabled=true) or restores normal
// @Description sandbox placement (disabled=false). The runner stays online and
// @Description keeps serving inference; existing sandboxes are not stopped.
// @Description Independent of MAX_SANDBOXES and of the runner's
// @Description SANDBOX_PLACEMENT_DISABLED env var (either one disables placement).
// @Tags sandbox
// @Accept json
// @Produce json
// @Param id path string true "Runner (sandbox instance) ID"
// @Param body body SandboxPlacementRequest true "Placement setting"
// @Success 200 {object} types.SandboxInstance
// @Failure 400 {string} string "disabled is required"
// @Failure 404 {string} string "runner not found"
// @Router /api/v1/sandboxes/{id}/placement [put]
// @Security BearerAuth
func (apiServer *HelixAPIServer) setSandboxPlacement(rw http.ResponseWriter, req *http.Request) {
	sandboxID := mux.Vars(req)["id"]
	var body SandboxPlacementRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(rw, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}
	if body.Disabled == nil {
		http.Error(rw, "disabled is required", http.StatusBadRequest)
		return
	}

	if err := apiServer.Store.SetSandboxPlacementDisabled(req.Context(), sandboxID, *body.Disabled); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(rw, "runner not found", http.StatusNotFound)
			return
		}
		log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to set sandbox placement")
		http.Error(rw, "Failed to set sandbox placement", http.StatusInternalServerError)
		return
	}
	instance, err := apiServer.Store.GetSandboxInstance(req.Context(), sandboxID)
	if err != nil {
		log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to reload sandbox after placement change")
		http.Error(rw, "Failed to load runner", http.StatusInternalServerError)
		return
	}

	log.Info().
		Str("sandbox_id", sandboxID).
		Bool("sandbox_placement_disabled", *body.Disabled).
		Bool("sandbox_placement_disabled_by_runner", instance.SandboxPlacementDisabledByRunner).
		Str("changed_by", getRequestUserID(req)).
		Msg("Runner sandbox placement changed by admin")
	writeResponse(rw, instance, http.StatusOK)
}

// getDiskUsageHistory returns disk usage history for a sandbox
// @Summary Get disk usage history
// @Description Get disk usage history for trending and alerts
// @Tags sandbox
// @Produce json
// @Param id path string true "Sandbox ID"
// @Param since query string false "Since timestamp (RFC3339)"
// @Success 200 {array} types.DiskUsageHistory
// @Router /api/v1/sandboxes/{id}/disk-history [get]
func (apiServer *HelixAPIServer) getDiskUsageHistory(rw http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	sandboxID := vars["id"]
	if err := apiServer.authorizeRunnerIdentity(getRequestUser(req), sandboxID); err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}

	// Default to last 24 hours
	since := time.Now().Add(-24 * time.Hour)
	if sinceStr := req.URL.Query().Get("since"); sinceStr != "" {
		if t, err := time.Parse(time.RFC3339, sinceStr); err == nil {
			since = t
		}
	}

	history, err := apiServer.Store.GetDiskUsageHistory(req.Context(), sandboxID, since)
	if err != nil {
		log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to get disk usage history")
		http.Error(rw, "Failed to get disk usage history", http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(history)
}

// getContainerBlkioStats returns per-container blkio write/read bytes via Hydra
// @Summary Get container blkio stats
// @Description Get per-container disk I/O stats (write_bytes, read_bytes) from cgroup blkio counters
// @Tags sandbox
// @Produce json
// @Param id path string true "Sandbox ID"
// @Param session_id path string true "Session ID"
// @Success 200 {object} hydra.ContainerBlkioStats
// @Router /api/v1/sandboxes/{id}/containers/{session_id}/blkio [get]
func (apiServer *HelixAPIServer) getContainerBlkioStats(rw http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	sandboxID := vars["id"]
	sessionID := vars["session_id"]

	// Admins may read any container; a runner credential is authorized against
	// sandboxID (per-runner tokens only for their own host; the shared token is
	// refused by default under RUNNER_REQUIRE_PER_HOST_TOKENS). Anyone else must
	// be authorised on the session, and only for the sandbox it is running on.
	user := getRequestUser(req)
	if err := apiServer.authorizeRunnerIdentity(user, sandboxID); err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}
	if !isAdmin(user) && !isRunner(user) {
		session, err := apiServer.Store.GetSession(req.Context(), sessionID)
		if err != nil || session.SandboxID != sandboxID ||
			apiServer.authorizeUserToSession(req.Context(), user, session, types.ActionGet) != nil {
			http.Error(rw, "Forbidden", http.StatusForbidden)
			return
		}
	}

	hydraClient := hydra.NewRevDialClient(apiServer.connman, fmt.Sprintf("hydra-%s", sandboxID))
	ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
	defer cancel()

	stats, err := hydraClient.GetContainerBlkioStats(ctx, sessionID)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(stats)
}

// listSandboxDesktopTypes returns the desktop types reported by any registered
// sandbox, without exposing the host inventory itself.
// @Summary List available sandbox desktop types
// @Description Desktop types (e.g. ubuntu, sway) offered by registered sandboxes
// @Tags sandbox
// @Produce json
// @Success 200 {array} string
// @Router /api/v1/sandbox-desktop-types [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) listSandboxDesktopTypes(rw http.ResponseWriter, req *http.Request) {
	instances, err := apiServer.Store.ListSandboxInstances(req.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to list sandboxes for desktop types")
		http.Error(rw, "Failed to list desktop types", http.StatusInternalServerError)
		return
	}

	seen := map[string]bool{}
	desktopTypes := []string{}
	for _, instance := range instances {
		var versions map[string]string
		if len(instance.DesktopVersions) == 0 || json.Unmarshal(instance.DesktopVersions, &versions) != nil {
			continue
		}
		for desktopType := range versions {
			if !seen[desktopType] {
				seen[desktopType] = true
				desktopTypes = append(desktopTypes, desktopType)
			}
		}
	}
	sort.Strings(desktopTypes)

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(desktopTypes)
}
