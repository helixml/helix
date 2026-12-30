package hydra

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-units"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

const (
	// SandboxNetworkName is the dedicated dockerd bridge used by untrusted
	// session containers. sandbox/06-setup-network-policy.sh creates the bridge
	// and enforces its egress policy before Hydra starts.
	SandboxNetworkName = "helix-sandboxes"

	// SandboxAPIProxyHostname is pinned to the isolated bridge gateway in each
	// session container. The host-side proxy forwards only to HELIX_API_URL.
	SandboxAPIProxyHostname       = "helix-api.internal"
	SandboxLegacyAPIProxyHostname = "outer-api"
	SandboxNetworkGateway         = "192.0.2.1"
	SandboxAPIProxyPort           = 18080
	SandboxAPIProxyListenAddress  = SandboxNetworkGateway + ":18080"

	// SandboxAPIProxyURL is the canonical, deployment-independent URL every
	// session container uses to reach the Helix API: the Hydra-owned proxy on the
	// isolated bridge (helix-api.internal → gateway, port 18080), which forwards
	// to the real control plane. The API emits this at config-generation time so
	// no component downstream has to rewrite control-plane addresses.
	SandboxAPIProxyURL = "http://" + SandboxAPIProxyHostname + ":18080"
)

// GoldenCopyProgress tracks the progress of a golden cache copy operation.
// Stored in-memory and exposed via the Hydra API so the API server can poll
// during the blocking CreateDevContainer RPC.
type GoldenCopyProgress struct {
	ProjectID   string `json:"project_id"`
	CopiedBytes int64  `json:"copied_bytes"`
	TotalBytes  int64  `json:"total_bytes"`
	Done        bool   `json:"done"`
}

// GoldenBuildResult stores the outcome of a golden build after the container is deleted.
// Results are kept in memory so the API can query them via the Hydra endpoint.
type GoldenBuildResult struct {
	ProjectID      string    `json:"project_id"`
	SessionID      string    `json:"session_id"`
	Success        bool      `json:"success"`
	ExitCode       string    `json:"exit_code"`
	Error          string    `json:"error,omitempty"` // Why a build failed after/despite the script result (promotion, timeout)
	CacheSizeBytes int64     `json:"cache_size_bytes,omitempty"`
	Timestamp      time.Time `json:"timestamp"`
}

// DevContainerManager manages dev container lifecycle (Zed+agent environments)
// This manages container launching functionality
type DevContainerManager struct {
	// botHomeLocks holds one reservation per bot home. CreateDevContainer
	// keeps it from the ownership check until the container is started and
	// its mount verified; destroy and GC take the same reservation, so no
	// second session or erase can act on a home in between.
	// defaultDockerSocket overrides /var/run/docker.sock; tests only.
	defaultDockerSocket string

	botHomeLocksMu sync.Mutex
	botHomeLocks   map[string]*sync.Mutex

	// Docker client for the sandbox's dockerd (sandbox Docker or isolated Hydra dockerd)
	docker *client.Client

	// Parent Hydra manager for network and Docker instance access
	manager *Manager

	// Track active dev containers
	containers map[string]*DevContainer
	mu         sync.RWMutex

	admissionMu        sync.Mutex
	creatingContainers map[string]chan struct{}
	maxSandboxes       int

	// fenceMu guards inflightCreates, activeDestroys, and destroyedSessions, which stop a
	// create that is still running when its session is destroyed from
	// starting a container afterwards (see create_fence.go).
	fenceMu           sync.Mutex
	inflightCreates   map[string]map[*inflightCreate]struct{}
	activeDestroys    map[string]int
	destroyedSessions map[string]time.Time

	// Golden build results, keyed by projectID. Persists after container deletion
	// so the API can query the outcome.
	goldenBuildResults   map[string]*GoldenBuildResult
	goldenBuildResultsMu sync.RWMutex

	// Golden copy progress, keyed by projectID. Updated during SetupGoldenCopy
	// and polled by the API server via the /golden-copy-progress endpoint.
	goldenCopyProgress   map[string]*GoldenCopyProgress
	goldenCopyProgressMu sync.RWMutex

	// Optional ring buffer that receives a copy of every inner-container log
	// line streamed via streamContainerLogs. nil means no buffering.
	logBuffer *LogBuffer
}

// NewDevContainerManager creates a new dev container manager
func NewDevContainerManager(manager *Manager) *DevContainerManager {
	return NewDevContainerManagerWithLogBuffer(manager, nil)
}

// NewDevContainerManagerWithLogBuffer creates a dev container manager that
// also fans inner-container logs into the supplied LogBuffer. Pass nil to
// disable buffering (equivalent to NewDevContainerManager).
func NewDevContainerManagerWithLogBuffer(manager *Manager, logBuffer *LogBuffer) *DevContainerManager {
	maxSandboxes, _ := types.ParseSandboxMaxSandboxes(os.Getenv("MAX_SANDBOXES"))
	dm := &DevContainerManager{
		manager:            manager,
		containers:         make(map[string]*DevContainer),
		creatingContainers: make(map[string]chan struct{}),
		maxSandboxes:       maxSandboxes,
		goldenBuildResults: make(map[string]*GoldenBuildResult),
		goldenCopyProgress: make(map[string]*GoldenCopyProgress),
		logBuffer:          logBuffer,
	}

	// Golden-cache housekeeping on startup and every 10 minutes. Session data
	// is reaped only by ReconcileGC, against the API's database live set.
	go func() {
		maintainGoldenCaches()
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			maintainGoldenCaches()
		}
	}()

	// Disk-pressure emergency-brake monitor: polls the ZFS pool's free percent
	// on a faster interval and gracefully stops (not deletes) all running dev
	// containers if free space drops to or below the stop threshold, protecting
	// the pool from ENOSPC corruption.
	go dm.runDiskPressureMonitor()

	// Return freed XFS blocks to the ZFS pool. The `discard` mount option only
	// trims a freshly-mounted XFS and can't reclaim already-freed blocks, and
	// operators may mount /container-docker without discard at all — so warn if
	// so, and periodically fstrim the parent + mounted zvols as a backstop.
	warnIfContainerDockerLacksDiscard()
	go func() {
		time.Sleep(10 * time.Minute) // don't compete with startup I/O
		TrimContainerDockerStorage()
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			TrimContainerDockerStorage()
		}
	}()

	return dm
}

// getDockerClient returns a Docker client for the specified socket
// If socketPath is empty, uses the default Docker socket
func (dm *DevContainerManager) getDockerClient(socketPath string) (*client.Client, error) {
	if socketPath == "" {
		socketPath = dm.defaultDockerSocket
	}
	if socketPath == "" {
		socketPath = "/var/run/docker.sock"
	}

	return client.NewClientWithOpts(
		client.WithHost("unix://"+socketPath),
		client.WithAPIVersionNegotiation(),
	)
}

// Ready verifies that Hydra can accept a new dev container.
func (dm *DevContainerManager) Ready(ctx context.Context) error {
	dockerClient := dm.docker
	closeClient := false
	if dockerClient == nil {
		var err error
		dockerClient, err = dm.getDockerClient("")
		if err != nil {
			return fmt.Errorf("create Docker client: %w", err)
		}
		closeClient = true
	}
	if closeClient {
		defer dockerClient.Close()
	}
	if _, err := dockerClient.Ping(ctx); err != nil {
		return fmt.Errorf("ping Docker daemon: %w", err)
	}
	return checkDiskPressureForStart()
}

// validateImageVersion validates that the image has a specific version tag, never :latest.
// The API should always resolve versions from sandbox heartbeat before calling Hydra.
// Returns an error if :latest is passed - this indicates a bug in the API.
func validateImageVersion(image string) error {
	if strings.HasSuffix(image, ":latest") {
		return fmt.Errorf("image %q uses :latest tag - API should resolve versions from sandbox heartbeat, not pass :latest to Hydra", image)
	}
	// Also reject images without any tag (implies :latest)
	if strings.HasPrefix(image, "helix-") && !strings.Contains(image, ":") {
		return fmt.Errorf("image %q has no version tag - API should resolve versions from sandbox heartbeat", image)
	}
	return nil
}

// imageTag extracts the tag from a Docker image reference (e.g., "abc123" from "helix-sway:abc123").
// Returns empty string if no tag is present.
func imageTag(image string) string {
	if idx := strings.LastIndex(image, ":"); idx != -1 {
		return image[idx+1:]
	}
	return ""
}

// resolveRegistryImage checks if a registry-based image ref exists for the given image.
// When sandbox pulls images from registry, it writes .runtime-ref files containing
// the full registry path (e.g., "ghcr.io/helixml/helix-sway:v1.2.3").
// This function returns the registry ref if available, otherwise returns the original image.
func resolveRegistryImage(image string) string {
	return resolveRegistryImageWithBase(image, "/opt/images")
}

// resolveRegistryImageWithBase is the testable implementation of resolveRegistryImage.
func resolveRegistryImageWithBase(image string, baseDir string) string {
	requestedTag := imageTag(image)

	// Extract image name without tag
	imageName := image
	if idx := strings.LastIndex(image, ":"); idx != -1 {
		imageName = image[:idx]
	}

	// Only check for helix images
	if !strings.HasPrefix(imageName, "helix-") {
		return image
	}

	// Reject tagless images — caller should always provide a versioned ref
	if requestedTag == "" {
		return image
	}

	// Check for registry ref file (written by sandbox startup when pulling from registry)
	runtimeRefFile := filepath.Join(baseDir, imageName+".runtime-ref")
	runtimeRef, err := os.ReadFile(runtimeRefFile)
	if err != nil {
		return image
	}

	ref := strings.TrimSpace(string(runtimeRef))
	if ref == "" {
		return image
	}

	// Verify the registry ref's tag matches the requested version.
	// A stale runtime-ref (from a previous build) would resolve to an old image.
	refTag := imageTag(ref)
	if refTag == "" || refTag != requestedTag {
		log.Warn().
			Str("original", image).
			Str("registry_ref", ref).
			Str("requested_tag", requestedTag).
			Str("ref_tag", refTag).
			Msg("Stale runtime-ref: version mismatch, using local image instead")
		return image
	}

	log.Info().Str("original", image).Str("resolved", ref).Msg("Resolved image from registry ref")
	return ref
}

// imageRecoveryClient is the minimum Docker client surface tryRecoverImage
// needs. The real *client.Client satisfies it; tests substitute a fake.
type imageRecoveryClient interface {
	ImagePull(ctx context.Context, refStr string, options dockertypes.ImagePullOptions) (io.ReadCloser, error)
	ImageTag(ctx context.Context, source, target string) error
	ImageInspectWithRaw(ctx context.Context, imageID string) (dockertypes.ImageInspect, []byte, error)
}

// pullStatus matches the JSON status messages emitted by Docker's image-pull
// stream. ImagePull only returns a Go error for setup failures (bad ref,
// transport). The interesting failures, "no space left on device",
// "manifest unknown", "denied", 5xx from the registry, are reported as
// JSON messages with a non-empty Error / ErrorDetail.Message. Code that
// drains the stream without decoding it silently treats those as success.
type pullStatus struct {
	Status      string `json:"status"`
	Error       string `json:"error"`
	ErrorDetail struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
}

// drainPullStream decodes the JSON message stream from ImagePull. Returns
// an error if any message reports a pull failure (Error or
// ErrorDetail.Message populated). Returns nil on a clean EOF.
func drainPullStream(r io.Reader) error {
	dec := json.NewDecoder(r)
	for {
		var msg pullStatus
		if err := dec.Decode(&msg); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("decode pull status: %w", err)
		}
		if msg.Error != "" {
			return fmt.Errorf("pull failed: %s", msg.Error)
		}
		if msg.ErrorDetail.Message != "" {
			return fmt.Errorf("pull failed: %s", msg.ErrorDetail.Message)
		}
	}
}

// buildRecoveryPullSources returns the ordered list of registry refs to try
// when recovering a missing image. Priority:
//  1. Production registry ref (<refDir>/<image>.ref, e.g.
//     ghcr.io/helixml/helix-ubuntu:VERSION)
//  2. Local shared registry via host (registryHost)
//  3. Local shared registry via DNS name (registry:5000)
func buildRecoveryPullSources(originalImage, refDir, registryHost string) []string {
	imageName := originalImage
	if idx := strings.LastIndex(originalImage, ":"); idx != -1 {
		imageName = originalImage[:idx]
	}

	var sources []string

	refFile := filepath.Join(refDir, imageName+".ref")
	if refData, err := os.ReadFile(refFile); err == nil {
		ref := strings.TrimSpace(string(refData))
		if ref != "" {
			tag := imageTag(originalImage)
			if baseRef := strings.LastIndex(ref, ":"); baseRef != -1 && tag != "" {
				ref = ref[:baseRef] + ":" + tag
			}
			sources = append(sources, ref)
		}
	}

	if registryHost != "" {
		sources = append(sources, registryHost+"/"+originalImage)
	}
	sources = append(sources, "registry:5000/"+originalImage)

	return sources
}

// tryRecoverImage attempts to pull a missing desktop image from available registries.
// It tries the production registry (.ref file), then the local shared registry.
// Returns true if the image was recovered and is verified present locally under
// the expected name.
func (dm *DevContainerManager) tryRecoverImage(ctx context.Context, dockerClient *client.Client, resolvedImage, originalImage string) bool {
	sources := buildRecoveryPullSources(originalImage, "/opt/images", GetRegistryHost())
	return recoverImageFromSources(ctx, dockerClient, sources, resolvedImage, originalImage)
}

// recoverImageFromSources is the testable core of tryRecoverImage. It walks
// the supplied sources in order, attempting a pull + tag + verify for each.
// The first source that ends with originalImage present locally wins.
//
// This is where the three previously-silent failure modes are surfaced:
//  1. ImagePull JSON stream errors (e.g. "no space left on device") are
//     decoded and returned as errors, not discarded.
//  2. ImageTag errors are captured and logged with source/target refs,
//     and treated as "this source did not work, try the next one".
//  3. ImageInspectWithRaw confirms the image is actually present locally
//     before we report success. Without this, a partially-extracted pull
//     would let the caller log "recovered" then fail again on
//     ContainerCreate with the same "No such image" message.
func recoverImageFromSources(ctx context.Context, dockerClient imageRecoveryClient, sources []string, resolvedImage, originalImage string) bool {
	log.Warn().
		Str("resolved_image", resolvedImage).
		Str("original_image", originalImage).
		Strs("sources", sources).
		Msg("Image missing from Docker, attempting recovery")

	for _, source := range sources {
		log.Info().Str("source", source).Msg("Trying recovery pull")

		pullOut, pullErr := dockerClient.ImagePull(ctx, source, dockertypes.ImagePullOptions{})
		if pullErr != nil {
			log.Warn().Err(pullErr).Str("source", source).Msg("Recovery pull setup failed, trying next source")
			continue
		}
		streamErr := drainPullStream(pullOut)
		pullOut.Close()
		if streamErr != nil {
			log.Error().Err(streamErr).Str("source", source).Msg("Recovery pull reported error in stream, trying next source")
			continue
		}

		// Tag the pulled image under the expected local names so
		// ContainerCreate finds it. Capture errors instead of swallowing
		// them: a failed tag means this source did not actually land
		// the image we need.
		tagFailed := false
		if source != resolvedImage {
			if err := dockerClient.ImageTag(ctx, source, resolvedImage); err != nil {
				log.Warn().Err(err).
					Str("source", source).
					Str("target", resolvedImage).
					Msg("ImageTag failed during recovery, trying next source")
				tagFailed = true
			}
		}
		if !tagFailed && source != originalImage {
			if err := dockerClient.ImageTag(ctx, source, originalImage); err != nil {
				log.Warn().Err(err).
					Str("source", source).
					Str("target", originalImage).
					Msg("ImageTag failed during recovery, trying next source")
				tagFailed = true
			}
		}
		if tagFailed {
			continue
		}

		// Verify the image is actually present under the name
		// ContainerCreate will look up. Without this, a pull that
		// "succeeded" with cached "Already exists" layers but never
		// finished extracting (e.g. disk full) would still report
		// recovery success, and the very next ContainerCreate would
		// fail with the same misleading "No such image".
		inspect, _, inspectErr := dockerClient.ImageInspectWithRaw(ctx, originalImage)
		if inspectErr != nil {
			log.Error().Err(inspectErr).
				Str("source", source).
				Str("image", originalImage).
				Msg("Image not present locally after pull+tag, trying next source")
			continue
		}

		log.Info().
			Str("image", originalImage).
			Str("resolved_image", resolvedImage).
			Str("source", source).
			Strs("local_tags", inspect.RepoTags).
			Msg("Image recovered successfully")
		return true
	}

	log.Error().
		Str("image", resolvedImage).
		Strs("sources_tried", sources).
		Msg("Failed to recover image from any registry source")
	return false
}

func (dm *DevContainerManager) reserveContainerSlot(ctx context.Context, sessionID string, maxSandboxes int, running func() (map[string]struct{}, error)) (func(), error) {
	for {
		dm.admissionMu.Lock()
		if dm.creatingContainers == nil {
			dm.creatingContainers = make(map[string]chan struct{})
		}
		if done, creating := dm.creatingContainers[sessionID]; creating {
			dm.admissionMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		runningSessions, err := running()
		if err != nil {
			dm.admissionMu.Unlock()
			return nil, fmt.Errorf("list running dev containers for capacity admission: %w", err)
		}
		for creatingSessionID := range dm.creatingContainers {
			runningSessions[creatingSessionID] = struct{}{}
		}
		_, alreadyRunning := runningSessions[sessionID]
		if !alreadyRunning && len(runningSessions) >= maxSandboxes {
			dm.admissionMu.Unlock()
			return nil, fmt.Errorf("runner is at capacity (%d/%d dev containers); raise MAX_SANDBOXES or add runners", len(runningSessions), maxSandboxes)
		}

		done := make(chan struct{})
		dm.creatingContainers[sessionID] = done
		dm.admissionMu.Unlock()
		return func() {
			dm.admissionMu.Lock()
			delete(dm.creatingContainers, sessionID)
			close(done)
			dm.admissionMu.Unlock()
		}, nil
	}
}

func runningCapacitySessions(ctx context.Context, dockerClient *client.Client) (map[string]struct{}, error) {
	containers, err := dockerClient.ContainerList(ctx, container.ListOptions{All: false})
	if err != nil {
		return nil, err
	}

	sessions := make(map[string]struct{}, len(containers))
	for _, runningContainer := range containers {
		if runningContainer.Labels[containerGoldenBuildLabel] == "true" {
			continue
		}
		sessionID := runningContainer.Labels[containerSessionIDLabel]
		if sessionID == "" {
			for _, name := range runningContainer.Names {
				if parts := strings.Split(strings.TrimPrefix(name, "/"), "-external-"); len(parts) == 2 {
					sessionID = "ses_" + parts[1]
					break
				}
			}
		}
		if sessionID != "" {
			sessions[sessionID] = struct{}{}
		}
	}
	return sessions, nil
}

func trackedExistingContainer(req *CreateDevContainerRequest, existing dockertypes.ContainerJSON, ipAddress string) *DevContainer {
	isGoldenBuild := existing.Config != nil && existing.Config.Labels[containerGoldenBuildLabel] == "true"
	projectID := ""
	if existing.Config != nil {
		projectID = existing.Config.Labels[containerProjectIDLabel]
	}
	return &DevContainer{
		SessionID:       req.SessionID,
		ContainerID:     existing.ID,
		ContainerName:   req.ContainerName,
		IPAddress:       ipAddress,
		IsGoldenBuild:   isGoldenBuild,
		ProjectID:       projectID,
		goldenCacheKind: cacheKindFromContainer(existing),
	}
}

// CreateDevContainer creates and starts a dev container
func (dm *DevContainerManager) CreateDevContainer(ctx context.Context, req *CreateDevContainerRequest) (*DevContainerResponse, error) {
	placementDisabled, _ := types.ParseSandboxPlacementDisabled(os.Getenv("SANDBOX_PLACEMENT_DISABLED"))
	if placementDisabled {
		return nil, errors.New("sandbox placement is disabled on this runner (inference only)")
	}

	// Validate that image has a specific version tag - never accept :latest.
	// SkipImageValidation lets callers (Sandboxes API headless runtime) use
	// plain Docker images like "ubuntu:22.04".
	if !req.SkipImageValidation {
		if err := validateImageVersion(req.Image); err != nil {
			return nil, err
		}
	}

	// Disk-pressure admission control: refuse to start new dev containers when
	// the ZFS pool's free space is critically low (≤ refuse threshold). This
	// protects the pool from hitting 0% free, which would cause ENOSPC → XFS
	// corruption → Postgres/git faults. Fail-open: an unknowable measurement
	// returns nil and allows the start.
	if err := checkDiskPressureForStart(); err != nil {
		return nil, err
	}

	ctx, endCreate, err := dm.beginCreate(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	defer endCreate()

	// Resolve registry-based image ref if available
	// This maps "helix-sway:abc123" to "ghcr.io/helixml/helix-sway:abc123"
	// when the sandbox has pulled images from registry
	resolvedImage := resolveRegistryImage(req.Image)

	// Use local GPU_VENDOR env var as fallback if request doesn't specify GPU vendor.
	// This handles the case where the API server doesn't know the sandbox's GPU
	// (e.g., sandbox not registered in database, or heartbeat not reaching API).
	// The sandbox sets GPU_VENDOR during install.sh based on detected hardware.
	gpuVendor := req.GPUVendor
	if gpuVendor == "" {
		gpuVendor = os.Getenv("GPU_VENDOR")
		if gpuVendor != "" {
			log.Info().Str("gpu_vendor", gpuVendor).Msg("Using local GPU_VENDOR env var (API didn't specify)")
		}
	}
	req.GPUVendor = gpuVendor

	log.Info().
		Str("session_id", req.SessionID).
		Str("image", req.Image).
		Str("resolved_image", resolvedImage).
		Str("container_name", req.ContainerName).
		Str("container_type", string(req.ContainerType)).
		Str("gpu_vendor", gpuVendor).
		Msg("Creating dev container via Hydra")

	// Get Docker client for the specified socket
	dockerClient, err := dm.getDockerClient(req.DockerSocket)
	if err != nil {
		return nil, fmt.Errorf("failed to create Docker client: %w", err)
	}
	defer dockerClient.Close()

	maxSandboxes := req.MaxSandboxes
	if dm.maxSandboxes == -1 || dm.maxSandboxes > 0 {
		maxSandboxes = dm.maxSandboxes
	}
	if !req.GoldenBuild && maxSandboxes > 0 {
		release, err := dm.reserveContainerSlot(ctx, req.SessionID, maxSandboxes, func() (map[string]struct{}, error) {
			return runningCapacitySessions(ctx, dockerClient)
		})
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if req.DiskSizeGB > 0 {
		if _, _, inspectErr := dockerClient.ImageInspectWithRaw(ctx, resolvedImage); inspectErr != nil {
			if !dm.tryRecoverImage(ctx, dockerClient, resolvedImage, req.Image) {
				return nil, fmt.Errorf("image %s is required to initialize instance disk", resolvedImage)
			}
		}
		if err := prepareInstanceDisk(ctx, dockerClient, resolvedImage, req); err != nil {
			return nil, fmt.Errorf("prepare instance disk: %w", err)
		}
	}

	// Build container configuration
	containerConfig := &container.Config{
		Image:    resolvedImage,
		Hostname: req.Hostname,
		Env:      dm.buildEnv(req),
		// Stamp the session id as a label so hydra can re-adopt the container
		// (with the exact session id, no name-prefix guessing) after a hydra
		// restart. Covers both spec-task (ses_*) and sandbox-API (sbx_*)
		// containers — the latter were previously orphaned on restart.
		Labels: map[string]string{
			containerSessionIDLabel: req.SessionID,
			containerCacheKindLabel: string(goldenCacheKindForRequest(req)),
		},
	}
	// The browser egress listener authorizes by this label, which only Hydra
	// can set (a container cannot relabel itself).
	if route := browserEgressMode(req); route != browserEgressDirect {
		containerConfig.Labels[containerBrowserEgressLabel] = route
	}
	// Stamp persistent (web-service) containers so the boot-time stopped-container
	// reaper (sandbox/04-start-dockerd.sh) skips them — otherwise a reboot could
	// delete the container in the window before dockerd's restart policy brings
	// it back, forcing the slow full-redeploy recovery path.
	if req.Persistent {
		containerConfig.Labels[containerPersistentLabel] = "true"
	}
	var goldenDeadline time.Time
	if req.GoldenBuild {
		cacheKind := goldenCacheKindForRequest(req)
		goldenDeadline = time.Now().Add(goldenBuildTimeout(req))
		containerConfig.Labels[containerGoldenBuildLabel] = "true"
		containerConfig.Labels[containerProjectIDLabel] = req.ProjectID
		containerConfig.Labels[containerGoldenCacheKindLabel] = string(cacheKind)
		containerConfig.Labels[containerGoldenDeadlineLabel] = goldenDeadline.UTC().Format(time.RFC3339)
	}
	if len(req.Entrypoint) > 0 {
		containerConfig.Entrypoint = req.Entrypoint
	}
	if len(req.Cmd) > 0 {
		containerConfig.Cmd = req.Cmd
	}

	// Build host configuration (includes ZFS clone/mount for container data)
	hostConfig, err := dm.buildHostConfig(req)
	if err != nil {
		return nil, fmt.Errorf("failed to build host config: %w", err)
	}

	if req.ContainerType != DevContainerTypeHeadless {
		dm.configureGPU(hostConfig, req.GPUVendor, req.GPUIndex)
	}

	var botHome *BotHomeResult
	if req.BotHome != nil {
		// Held until this function returns: the container is then running
		// (so the in-use check sees it) or creation failed.
		release := dm.reserveBotHome(BotHomeKey(req.BotHome.OrganizationID, req.BotHome.BotID))
		defer release()
		// Before prepareMountSources: that creates missing bind sources,
		// which must never stand in for a missing bot home.
		botHome, err = dm.bindBotHome(ctx, dockerClient, req)
		if err != nil {
			return nil, fmt.Errorf("bind bot home: %w", err)
		}
		containerConfig.Labels[containerBotHomeLabel] = BotHomeKey(req.BotHome.OrganizationID, req.BotHome.BotID)
	}
	if err := prepareMountSources(req); err != nil {
		return nil, err
	}
	if err := materializeWorkspaceFiles(req.Mounts, req.WorkspaceFiles); err != nil {
		return nil, fmt.Errorf("materialize workspace files: %w", err)
	}

	// Apply a timeout for the Docker operations that follow. This is separate
	// from the golden cache copy (which can take minutes for 50+ GB) — that
	// copy happens during buildHostConfig/buildMounts above and is allowed to
	// run without a deadline as long as it reports progress. The timeout here
	// only covers Docker API calls (inspect, create, start).
	dockerCtx, dockerCancel := context.WithTimeout(ctx, 120*time.Second)
	defer dockerCancel()

	// Check if container with this name already exists
	// This handles cases where:
	// 1. API restarted but container is still running
	// 2. Previous start request failed after container creation but before DB update
	existingContainer, err := dockerClient.ContainerInspect(dockerCtx, req.ContainerName)
	existingContainerFound := err == nil
	if existingContainerFound && req.DiskSizeGB > 0 && quotaHomeConfigChanged(existingContainer.HostConfig, hostConfig) {
		log.Info().
			Str("container_id", existingContainer.ID).
			Str("container_name", req.ContainerName).
			Msg("Recreating instance container to apply security limits")
		if err := dockerClient.ContainerRemove(dockerCtx, existingContainer.ID, container.RemoveOptions{Force: true}); err != nil {
			return nil, fmt.Errorf("remove container to apply instance security limits: %w", err)
		}
		existingContainerFound = false
	}
	if existingContainerFound && shouldMigrateContainerNetwork(existingContainer.HostConfig.NetworkMode, hostConfig.NetworkMode) && existingContainer.State.Running {
		log.Warn().
			Str("container_id", existingContainer.ID).
			Str("container_name", req.ContainerName).
			Str("old_network", string(existingContainer.HostConfig.NetworkMode)).
			Str("new_network", string(hostConfig.NetworkMode)).
			Msg("Deferring network migration for running container until its next restart")
	}
	if existingContainerFound && shouldRecreateForNetworkMigration(existingContainer.HostConfig.NetworkMode, hostConfig.NetworkMode, existingContainer.State.Running) {
		log.Info().
			Str("container_id", existingContainer.ID).
			Str("container_name", req.ContainerName).
			Str("old_network", string(existingContainer.HostConfig.NetworkMode)).
			Str("new_network", string(hostConfig.NetworkMode)).
			Msg("Recreating container on isolated sandbox network")
		if err := dockerClient.ContainerRemove(dockerCtx, existingContainer.ID, container.RemoveOptions{Force: true}); err != nil {
			return nil, fmt.Errorf("remove container for network migration: %w", err)
		}
		existingContainerFound = false
	}
	if existingContainerFound {
		// Container exists - check its state
		if existingContainer.State.Running {
			// Container is already running - return success
			log.Info().
				Str("session_id", req.SessionID).
				Str("container_id", existingContainer.ID).
				Str("container_name", req.ContainerName).
				Msg("Container already running, returning existing container")

			// Get IP address
			var ipAddress string
			if existingContainer.HostConfig.NetworkMode.IsHost() {
				ipAddress = "host"
			} else {
				for _, network := range existingContainer.NetworkSettings.Networks {
					if network.IPAddress != "" {
						ipAddress = network.IPAddress
						break
					}
				}
				if ipAddress == "" {
					ipAddress = existingContainer.NetworkSettings.IPAddress
				}
			}
			if ipAddress == "" {
				ipAddress = "host"
			}

			// Track container in our map
			dm.mu.Lock()
			dm.containers[req.SessionID] = trackedExistingContainer(req, existingContainer, ipAddress)
			dm.mu.Unlock()

			return &DevContainerResponse{
				ContainerID:   existingContainer.ID,
				ContainerName: req.ContainerName,
				IPAddress:     ipAddress,
				BotHome:       botHome,
			}, nil
		}

		// Container exists but is stopped - start it
		log.Info().
			Str("session_id", req.SessionID).
			Str("container_id", existingContainer.ID).
			Str("container_name", req.ContainerName).
			Str("state", existingContainer.State.Status).
			Msg("Container exists but stopped, starting it")

		if req.RootlessContainerEngine || req.DesktopRootless {
			archivePath, err := archivePersistentRootlessRuntime(existingContainer.Mounts)
			if err != nil {
				return nil, fmt.Errorf("archive stale rootless runtime before restart: %w", err)
			}
			if archivePath != "" {
				log.Info().
					Str("container_id", existingContainer.ID).
					Str("archive", archivePath).
					Msg("Archived stale rootless runtime before container restart")
			}
		}

		if err := dm.abortIfDestroyed(ctx, dockerClient, req.SessionID, ""); err != nil {
			return nil, err
		}
		if err := dockerClient.ContainerStart(dockerCtx, existingContainer.ID, container.StartOptions{}); err != nil {
			// Failed to start - remove and create new
			log.Warn().Err(err).
				Str("container_id", existingContainer.ID).
				Msg("Failed to start existing container, removing and creating new")
			dockerClient.ContainerRemove(dockerCtx, existingContainer.ID, container.RemoveOptions{Force: true})
		} else {
			if err := dm.abortIfDestroyed(ctx, dockerClient, req.SessionID, existingContainer.ID); err != nil {
				return nil, err
			}
			// Started successfully - get updated info and return
			inspect, err := dockerClient.ContainerInspect(dockerCtx, existingContainer.ID)
			if err != nil {
				return nil, fmt.Errorf("failed to inspect started container: %w", err)
			}

			var ipAddress string
			if inspect.HostConfig.NetworkMode.IsHost() {
				ipAddress = "host"
			} else {
				for _, network := range inspect.NetworkSettings.Networks {
					if network.IPAddress != "" {
						ipAddress = network.IPAddress
						break
					}
				}
				if ipAddress == "" {
					ipAddress = inspect.NetworkSettings.IPAddress
				}
			}
			if ipAddress == "" {
				ipAddress = "host"
			}

			// Track container
			dm.mu.Lock()
			dm.containers[req.SessionID] = trackedExistingContainer(req, inspect, ipAddress)
			dm.mu.Unlock()

			log.Info().
				Str("session_id", req.SessionID).
				Str("container_id", existingContainer.ID).
				Str("container_name", req.ContainerName).
				Msg("Existing container started successfully")

			return &DevContainerResponse{
				ContainerID:   existingContainer.ID,
				ContainerName: req.ContainerName,
				IPAddress:     ipAddress,
				BotHome:       botHome,
			}, nil
		}
	}
	// Container doesn't exist (or was removed above) - create new one

	// For Sandboxes-API runtimes (SkipImageValidation==true), the image is
	// usually a public image like ubuntu:22.04 or node:22-bookworm-slim that
	// the sandbox host hasn't seen before. Pull it proactively from Docker
	// Hub so ContainerCreate doesn't fail with "No such image". For desktop
	// runtimes the image is preloaded by the install pipeline so we skip
	// this path.
	if req.SkipImageValidation {
		if _, _, inspectErr := dockerClient.ImageInspectWithRaw(dockerCtx, resolvedImage); inspectErr != nil {
			log.Info().Str("image", resolvedImage).Msg("Pulling sandbox runtime image")
			pullOut, pullErr := dockerClient.ImagePull(dockerCtx, resolvedImage, dockertypes.ImagePullOptions{})
			if pullErr != nil {
				return nil, fmt.Errorf("pull image %s: %w", resolvedImage, pullErr)
			}
			if _, copyErr := io.Copy(io.Discard, pullOut); copyErr != nil {
				pullOut.Close()
				return nil, fmt.Errorf("drain image pull output for %s: %w", resolvedImage, copyErr)
			}
			pullOut.Close()
		}
		// Build (or reuse cached) overlay that adds tmux + ca-certificates so
		// the user-facing terminal can persist sessions without an in-container
		// apt-get install. The overlay runs in the sandbox host's network
		// namespace, which has working outbound connectivity to apt mirrors —
		// this is the key reason it succeeds where the in-container install
		// has been failing for some users. Cached locally per base image so
		// subsequent sandboxes start instantly. containerConfig.Image needs
		// to track resolvedImage since it was built earlier from the original
		// value.
		resolvedImage = EnsureSandboxRuntimeImage(dockerCtx, dockerClient, resolvedImage)
		containerConfig.Image = resolvedImage
	}

	// Create container
	resp, err := dockerClient.ContainerCreate(dockerCtx, containerConfig, hostConfig, nil, nil, req.ContainerName)
	if err != nil && strings.Contains(err.Error(), "No such image") {
		// Image disappeared from Docker (possible containerd GC or Docker daemon issue).
		// Try to recover by pulling from whatever registry source is available.
		recovered := dm.tryRecoverImage(dockerCtx, dockerClient, resolvedImage, req.Image)
		if recovered {
			// Retry container creation with the recovered image
			resp, err = dockerClient.ContainerCreate(dockerCtx, containerConfig, hostConfig, nil, nil, req.ContainerName)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create container: %w", err)
	}

	log.Info().
		Str("session_id", req.SessionID).
		Str("container_id", resp.ID).
		Str("container_name", req.ContainerName).
		Msg("Container created, starting...")

	// A destroy may have run while this create was in flight; never start a
	// container for a destroyed session.
	if err := dm.abortIfDestroyed(ctx, dockerClient, req.SessionID, resp.ID); err != nil {
		return nil, err
	}
	// Start container
	if err := dockerClient.ContainerStart(dockerCtx, resp.ID, container.StartOptions{}); err != nil {
		// Cleanup on failure
		dockerClient.ContainerRemove(dockerCtx, resp.ID, container.RemoveOptions{Force: true})
		return nil, fmt.Errorf("failed to start container: %w", err)
	}
	if err := dm.abortIfDestroyed(ctx, dockerClient, req.SessionID, resp.ID); err != nil {
		return nil, err
	}

	// Get container IP from inspection
	inspect, err := dockerClient.ContainerInspect(dockerCtx, resp.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect container: %w", err)
	}
	if botHome != nil && !containerMountsSource(inspect.Mounts, botHome.Path, "/home/retro/work") {
		if rmErr := dockerClient.ContainerRemove(dockerCtx, resp.ID, container.RemoveOptions{Force: true}); rmErr != nil {
			return nil, fmt.Errorf("container %s did not mount bot home %s at /home/retro/work, and removing it failed (it may still be running): %w", resp.ID, botHome.Path, rmErr)
		}
		return nil, fmt.Errorf("container %s did not mount bot home %s at /home/retro/work; removed it", resp.ID, botHome.Path)
	}

	// Get IP address based on network mode
	var ipAddress string
	if inspect.HostConfig.NetworkMode.IsHost() {
		// Host network mode - container shares host's network namespace
		ipAddress = "host"
	} else {
		// Bridge or other network - get IP from network settings
		for _, network := range inspect.NetworkSettings.Networks {
			if network.IPAddress != "" {
				ipAddress = network.IPAddress
				break
			}
		}
		if ipAddress == "" {
			ipAddress = inspect.NetworkSettings.IPAddress
		}
	}
	if ipAddress == "" {
		ipAddress = "host" // Fallback if no IP found
	}

	// Track container
	dc := &DevContainer{
		SessionID:       req.SessionID,
		ContainerID:     resp.ID,
		ContainerName:   req.ContainerName,
		Status:          DevContainerStatusRunning,
		IPAddress:       ipAddress,
		ContainerType:   req.ContainerType,
		UserID:          req.UserID,
		CreatedAt:       time.Now(),
		DockerSocket:    req.DockerSocket,
		IsGoldenBuild:   req.GoldenBuild,
		ProjectID:       req.ProjectID,
		goldenCacheKind: goldenCacheKindForRequest(req),
	}
	if req.GoldenBuild {
		dc.GoldenBuildDeadline = goldenDeadline
	}
	dm.mu.Lock()
	dm.containers[req.SessionID] = dc
	dm.mu.Unlock()

	log.Info().
		Str("session_id", req.SessionID).
		Str("container_id", resp.ID).
		Str("container_name", req.ContainerName).
		Str("ip_address", ipAddress).
		Bool("golden_build", req.GoldenBuild).
		Msg("Dev container started successfully")

	// Start streaming container logs to sandbox stdout in background.
	// This aggregates inner container logs (GStreamer errors, etc.) to the outer
	// sandbox's stdout, making debugging easier for operators.
	// Uses context.Background() so streaming continues after API request completes.
	go dm.streamContainerLogs(context.Background(), resp.ID, req.ContainerName, req.DockerSocket)

	// For golden builds, monitor the container for completion
	if req.GoldenBuild {
		go dm.monitorGoldenBuild(dc)
	}

	// Get desktop version from version file
	desktopVersion := getDesktopVersion(req.ContainerType)

	// Get render node (first available or SOFTWARE for none)
	renderNode := getRenderNode()

	return &DevContainerResponse{
		SessionID:      req.SessionID,
		ContainerID:    resp.ID,
		ContainerName:  req.ContainerName,
		Status:         DevContainerStatusRunning,
		IPAddress:      ipAddress,
		ContainerType:  req.ContainerType,
		DesktopVersion: desktopVersion,
		GPUVendor:      gpuVendor,
		RenderNode:     renderNode,
		BotHome:        botHome,
	}, nil
}

func prepareMountSources(req *CreateDevContainerRequest) error {
	for _, m := range req.Mounts {
		if m.Type == "volume" {
			continue
		}
		if m.Source == "" ||
			strings.HasPrefix(m.Source, "/run/") ||
			strings.HasPrefix(m.Source, "/var/run/") ||
			strings.HasSuffix(m.Source, ".sock") {
			continue
		}

		rootlessPersistentData := (req.RootlessContainerEngine || req.DesktopRootless) &&
			req.Persistent && !m.ReadOnly && m.Destination == "/data"
		if rootlessPersistentData {
			if err := prepareRootlessPersistentDataMount(m.Source); err != nil {
				return fmt.Errorf("prepare rootless persistent data mount %s: %w", m.Source, err)
			}
			log.Debug().Str("path", m.Source).Msg("Ensured mount source directory exists")
			continue
		}
		if (m.Destination == instanceAgentCacheDir || m.Destination == instanceSharedCacheDir) && !m.ReadOnly {
			if err := prepareAgentCacheMount(m.Source); err != nil {
				return fmt.Errorf("prepare cache mount %s: %w", m.Source, err)
			}
			continue
		}
		if err := os.MkdirAll(m.Source, 0o755); err != nil {
			log.Warn().Err(err).Str("path", m.Source).Msg("Failed to create mount source directory")
			continue
		}
		log.Debug().Str("path", m.Source).Msg("Ensured mount source directory exists")
	}
	return nil
}

// Legacy desktop containers persisted process-bound engine state beside
// PipeWire sockets. Move only that state away before restarting them.
func archivePersistentRootlessRuntime(mounts []dockertypes.MountPoint) (string, error) {
	var runtimeSource string
	for _, mounted := range mounts {
		if mounted.Type == mount.TypeBind && mounted.Destination == "/run/user/1000" {
			runtimeSource = mounted.Source
			break
		}
	}
	if runtimeSource == "" {
		return "", nil
	}
	info, err := os.Stat(runtimeSource)
	if err != nil {
		return "", fmt.Errorf("inspect persistent runtime mount %s: %w", runtimeSource, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("persistent runtime mount %s is not a directory", runtimeSource)
	}

	var archivePath string
	for _, name := range []string{
		"libpod", "containers", "crun", "runc", "netns", "nets",
		"podman", "docker", "dockerd-rootless", "rootlesskit", "buildkit", "buildkit-rootlesskit",
	} {
		source := filepath.Join(runtimeSource, name)
		if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", fmt.Errorf("inspect rootless runtime path %s: %w", source, err)
		}
		if archivePath == "" {
			archivePath = filepath.Join(filepath.Dir(runtimeSource),
				fmt.Sprintf("%s-stale-container-runtime-%d", filepath.Base(runtimeSource), time.Now().UnixNano()))
			if err := os.Mkdir(archivePath, 0o700); err != nil {
				return "", fmt.Errorf("create rootless runtime archive %s: %w", archivePath, err)
			}
		}
		if err := os.Rename(source, filepath.Join(archivePath, name)); err != nil {
			return archivePath, fmt.Errorf("archive rootless runtime path %s: %w", source, err)
		}
	}
	return archivePath, nil
}

func materializeWorkspaceFiles(mounts []MountConfig, files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}
	var workspaceRoot string
	for _, mount := range mounts {
		if mount.Type != "volume" && mount.Destination == "/home/retro/work" {
			workspaceRoot = mount.Source
			break
		}
	}
	if workspaceRoot == "" {
		return errors.New("workspace bind mount not found")
	}
	if err := os.MkdirAll(workspaceRoot, 0o755); err != nil {
		return fmt.Errorf("create workspace root: %w", err)
	}
	for name, content := range files {
		if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
			return fmt.Errorf("invalid workspace filename %q", name)
		}
		tmp, err := os.CreateTemp(workspaceRoot, ".helix-bootstrap-*")
		if err != nil {
			return fmt.Errorf("create temporary file for %s: %w", name, err)
		}
		tmpPath := tmp.Name()
		cleanup := func() {
			tmp.Close()
			_ = os.Remove(tmpPath)
		}
		if err := tmp.Chmod(0o644); err != nil {
			cleanup()
			return fmt.Errorf("chmod temporary file for %s: %w", name, err)
		}
		if _, err := tmp.Write(content); err != nil {
			cleanup()
			return fmt.Errorf("write temporary file for %s: %w", name, err)
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("close temporary file for %s: %w", name, err)
		}
		if err := os.Rename(tmpPath, filepath.Join(workspaceRoot, name)); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("install %s: %w", name, err)
		}
	}
	return nil
}

// buildEnv builds environment variables for the container
func (dm *DevContainerManager) buildEnv(req *CreateDevContainerRequest) []string {
	env := make([]string, len(req.Env))
	copy(env, req.Env)
	// Shared BuildKit and registry are infrastructure services, not tenant APIs.
	// Every supported session network is isolated and builds through its own
	// container engine.
	env = removeEnvVar(env, "BUILDKIT_HOST")
	env = removeEnvVar(env, "HELIX_REGISTRY")
	env = overrideEnvVar(env, "HELIX_DESKTOP_ROOTLESS", "0")
	// Always set, so a project secret cannot choose the browser route. The
	// value is a mode flag only; access is granted by Hydra's listener.
	env = overrideEnvVar(env, "HELIX_BROWSER_EGRESS", browserEgressMode(req))
	if req.RootlessContainerEngine || req.DesktopRootless {
		env = overrideEnvVar(env, "HELIX_ROOTLESS_CONTAINER_ENGINE", "1")
		env = overrideEnvVar(env, "DOCKER_HOST", "unix:///run/user/1000/docker.sock")
		env = removeEnvVar(env, "CONTAINER_HOST")
		env = overrideEnvVar(env, "DOCKER_BUILDKIT", "1")
		env = removeEnvVar(env, "BUILDX_BUILDER")
	}
	if req.DesktopRootless {
		// The desktop entrypoint uses this to keep sudo while running rootless:
		// it must NOT take the headless setpriv --nnp privilege-drop branch.
		env = overrideEnvVar(env, "HELIX_DESKTOP_ROOTLESS", "1")
	}

	// Add display settings if this is not a headless container
	if req.ContainerType != DevContainerTypeHeadless {
		if req.DisplayWidth > 0 {
			env = append(env, fmt.Sprintf("GAMESCOPE_WIDTH=%d", req.DisplayWidth))
		}
		if req.DisplayHeight > 0 {
			env = append(env, fmt.Sprintf("GAMESCOPE_HEIGHT=%d", req.DisplayHeight))
		}
		if req.DisplayFPS > 0 {
			env = append(env, fmt.Sprintf("GAMESCOPE_REFRESH=%d", req.DisplayFPS))
		}
	}

	if req.ContainerType != DevContainerTypeHeadless {
		// Add GPU_VENDOR for detect-render-node.sh inside the container
		// This tells the container which GPU to look for in /sys/class/drm
		if req.GPUVendor != "" {
			env = append(env, fmt.Sprintf("GPU_VENDOR=%s", req.GPUVendor))
		}

		// Enable GStreamer debug logging for vsockenc debugging
		// TODO: Remove this after vsockenc receive thread issue is fixed
		env = append(env, "GST_DEBUG=vsockenc:5")
	}

	// Tell claude-code-acp that we're in a sandbox environment.
	// The ACP checks (!IS_ROOT || IS_SANDBOX) to allow bypassPermissions mode.
	// Our containers run as root, so without this Claude Code prompts for every tool use.
	env = append(env, "IS_SANDBOX=1")

	if req.ContainerType != DevContainerTypeHeadless {
		// Add GPU-specific environment variables
		switch req.GPUVendor {
		case "nvidia":
			// Check if already set
			hasVisibleDevices := false
			hasDriverCaps := false
			for _, e := range env {
				if strings.HasPrefix(e, "NVIDIA_VISIBLE_DEVICES=") {
					hasVisibleDevices = true
				}
				if strings.HasPrefix(e, "NVIDIA_DRIVER_CAPABILITIES=") {
					hasDriverCaps = true
				}
			}
			if !hasVisibleDevices {
				// Decision 15: per-session GPU pinning on multi-GPU hosts.
				// If the request specifies GPUIndex, expose only that GPU.
				// Otherwise default to "all" (legacy behaviour).
				//
				// IMPORTANT: in nested-DinD setups (sandbox -> inner dockerd
				// -> desktop container) the cgroup-level device restriction
				// from NVIDIA_VISIBLE_DEVICES does NOT actually take effect
				// because the outer sandbox container was launched with
				// `--gpus all` so all /dev/nvidia* nodes are inherited.
				// Verified live on a 2x Blackwell box: nvidia-smi inside
				// pin-0 still saw GPU 1. The DRM device pinning (PCI walk)
				// IS effective (Mutter+GStreamer get the right card), but
				// CUDA visibility leaks. We set both NVIDIA_VISIBLE_DEVICES
				// AND CUDA_VISIBLE_DEVICES to the index so CUDA workloads
				// inside the desktop respect the pin even if /dev/nvidia*
				// nodes leak. Real cgroup-level restriction in nested DinD
				// is a separate problem documented in Decision 15 follow-ups.
				if req.GPUIndex != nil {
					env = append(env, fmt.Sprintf("NVIDIA_VISIBLE_DEVICES=%d", *req.GPUIndex))
					env = append(env, fmt.Sprintf("CUDA_VISIBLE_DEVICES=%d", *req.GPUIndex))
				} else {
					env = append(env, "NVIDIA_VISIBLE_DEVICES=all")
				}
			}
			if !hasDriverCaps {
				// Use explicit capabilities instead of "all" for GKE/cloud compatibility
				env = append(env, "NVIDIA_DRIVER_CAPABILITIES=compute,utility,video,graphics,display")
			}
		}

		// Decision 15: tell detect-render-node.sh which GPU to pick. This drives
		// Mutter via udev tags + the GStreamer encoder via HELIX_RENDER_NODE.
		// Set for all vendors so AMD/Intel paths also pin via the script's
		// PCI walk fast-path. Live-tested on 2x Blackwell box: each desktop
		// correctly picked its assigned card via PCI BDF (not by index suffix).
		if req.GPUIndex != nil {
			env = append(env, fmt.Sprintf("HELIX_GPU_INDEX=%d", *req.GPUIndex))
			// AMD equivalent of CUDA_VISIBLE_DEVICES — ROCm honours this for
			// HIP workloads even when /dev/dri leaks (same nested-DinD caveat).
			if req.GPUVendor == "amd" {
				env = append(env, fmt.Sprintf("HIP_VISIBLE_DEVICES=%d", *req.GPUIndex))
				env = append(env, fmt.Sprintf("ROCR_VISIBLE_DEVICES=%d", *req.GPUIndex))
			}
		}

		// For virtio-gpu (macOS ARM): set scanout mode environment variables
		// These tell detect-render-node.sh and desktop-bridge to use the
		// DRM lease → QEMU VideoToolbox H.264 pipeline instead of PipeWire.
		drmSock := "/run/helix-drm/drm.sock"
		if _, err := os.Stat(drmSock); err == nil {
			env = append(env,
				"GPU_VENDOR=virtio",
				"HELIX_SCANOUT_MODE=1",
				"HELIX_VIDEO_MODE=scanout",
				"XDG_RUNTIME_DIR=/run/user/1000",
			)
			log.Debug().Str("socket", drmSock).Msg("DRM manager socket found, setting scanout env vars")
		}
		// Pass QEMU frame export port unconditionally — detect-render-node.sh can
		// independently trigger scanout mode (GPU_VENDOR=virtio) even without the
		// DRM socket, and desktop-bridge needs the correct port either way.
		if fePort := os.Getenv("HELIX_FRAME_EXPORT_PORT"); fePort != "" {
			env = append(env, "HELIX_FRAME_EXPORT_PORT="+fePort)
		}
	}

	// Pass Docker nesting depth for address pool isolation.
	// Each nesting level's dockerd uses a different subnet range (10.(212+depth).0.0/16)
	// to prevent routing conflicts between inner and outer Docker networks.
	currentDepth := 1 // sandbox default
	if depthStr := os.Getenv("HELIX_DOCKER_DEPTH"); depthStr != "" {
		if d, err := strconv.Atoi(depthStr); err == nil {
			currentDepth = d
		}
	}
	env = append(env, fmt.Sprintf("HELIX_DOCKER_DEPTH=%d", currentDepth+1))

	// The control plane emits canonical helix-api.internal:18080 URLs directly
	// (see hydra.SandboxAPIProxyURL and its use in buildEnvVars / zed-config), so
	// hydra no longer rewrites control-plane addresses in the container env. The
	// isolated bridge pins helix-api.internal to the gateway (see ExtraHosts) and
	// the proxy forwards to the real upstream.

	return env
}

// overrideEnvVar removes every caller-supplied value and appends one canonical value.
func overrideEnvVar(env []string, key, value string) []string {
	return append(removeEnvVar(env, key), key+"="+value)
}

func removeEnvVar(env []string, key string) []string {
	prefix := key + "="
	filtered := env[:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

const desktopShmSizeBytes = 1 << 30

// buildHostConfig builds the host configuration for the container
func (dm *DevContainerManager) buildHostConfig(req *CreateDevContainerRequest) (*container.HostConfig, error) {
	if req.DiskSizeGB < 0 {
		return nil, fmt.Errorf("disk size cannot be negative")
	}
	if req.PidsLimit < 0 {
		return nil, fmt.Errorf("pids limit cannot be negative")
	}
	if req.NoNewPrivileges && req.Privileged {
		return nil, fmt.Errorf("no-new-privileges cannot be combined with privileged mode")
	}
	if req.DesktopRootless && req.RootlessContainerEngine {
		return nil, fmt.Errorf("desktop rootless mode already implies the rootless engine; set only one")
	}
	if req.RootlessContainerEngine && req.ContainerType != DevContainerTypeHeadless {
		return nil, fmt.Errorf("rootless container engine requires a headless container")
	}
	if req.RootlessContainerEngine && req.Privileged {
		return nil, fmt.Errorf("rootless container engine cannot run in privileged mode")
	}
	if req.RootlessContainerEngine && req.NoNewPrivileges {
		return nil, fmt.Errorf("rootless container engine cannot be combined with no-new-privileges")
	}
	if req.BrowserSandbox && (req.Privileged || req.RootlessContainerEngine) {
		return nil, fmt.Errorf("browser sandbox is for unprivileged containers without a container engine")
	}
	if req.DesktopRootless && req.Privileged {
		return nil, fmt.Errorf("desktop rootless mode cannot be combined with privileged mode")
	}
	if req.DesktopRootless && req.NoNewPrivileges {
		return nil, fmt.Errorf("desktop rootless mode cannot be combined with no-new-privileges")
	}
	if req.DesktopRootless && req.ContainerType != DevContainerTypeUbuntu {
		return nil, fmt.Errorf("desktop rootless mode only supports ubuntu containers")
	}
	if !usesIsolatedSandboxNetwork(req.Network) {
		return nil, fmt.Errorf("unsupported sandbox network %q", req.Network)
	}

	// A desktop in rootless mode runs the same unprivileged rootless Docker
	// posture as a headless agent (no --privileged), plus the desktop's
	// display/input/GPU device grants and private IPC namespace handled by the
	// ContainerType != Headless branches below. rootlessEngine unifies the two
	// so the capability/seccomp/device logic is written once.
	rootlessEngine := req.RootlessContainerEngine || req.DesktopRootless

	resources := container.Resources{
		Ulimits: []*units.Ulimit{
			{Name: "nofile", Soft: 65536, Hard: 65536},
		},
	}
	if req.ContainerType != DevContainerTypeHeadless {
		resources.DeviceCgroupRules = dm.getDeviceCgroupRules()
	}
	if rootlessEngine {
		resources.Devices = append(resources.Devices,
			container.DeviceMapping{PathOnHost: "/dev/fuse", PathInContainer: "/dev/fuse", CgroupPermissions: "rwm"},
			container.DeviceMapping{PathOnHost: "/dev/net/tun", PathInContainer: "/dev/net/tun", CgroupPermissions: "rwm"},
		)
	}
	// Apply CPU and memory limits when requested. NanoCPUs uses 10^9 units per CPU.
	resources.NanoCPUs, resources.Memory, resources.MemorySwap = sandboxResourceLimits(req.VCPUs, req.MemoryMB)
	if req.PidsLimit > 0 {
		resources.PidsLimit = &req.PidsLimit
	}

	hostConfig := &container.HostConfig{
		NetworkMode: SandboxNetworkName,
		Privileged:  req.Privileged,
		Resources:   resources,
		DNS:         []string{sandboxDNSGateway()},
	}
	if req.NoNewPrivileges {
		hostConfig.SecurityOpt = append(hostConfig.SecurityOpt, "no-new-privileges")
	}
	if req.DiskSizeGB > 0 {
		hostConfig.Tmpfs = quotaHomeTmpfs(req.Mounts)
	}
	if rootlessEngine {
		if hostConfig.Tmpfs == nil {
			hostConfig.Tmpfs = map[string]string{}
		}
		hostConfig.Tmpfs["/run/user/1000"] = "rw,nosuid,nodev,size=64m,uid=1000,gid=1000,mode=0700"
	}
	if req.ContainerType != DevContainerTypeHeadless {
		hostConfig.IpcMode = "private"
		hostConfig.ShmSize = desktopShmSizeBytes
	}
	if req.Privileged {
		hostConfig.SecurityOpt = []string{"seccomp=unconfined", "apparmor=unconfined"}
	} else {
		hostConfig.CapDrop = []string{"SYS_NICE", "SYS_PTRACE", "NET_RAW", "MKNOD", "NET_ADMIN"}
		if rootlessEngine {
			hostConfig.CapDrop = append([]string{"SYS_ADMIN"}, hostConfig.CapDrop...)
			// RootlessKit must change mount propagation inside its user namespace.
			hostConfig.SecurityOpt = append(hostConfig.SecurityOpt, "seccomp=unconfined", "apparmor=helix-rootless-docker")
			// Rootless Docker needs to mount procfs entries that Docker masks or
			// makes read-only by default. Empty, non-nil slices explicitly
			// override those daemon defaults through the Docker API.
			hostConfig.MaskedPaths = []string{}
			hostConfig.ReadonlyPaths = []string{}
		} else {
			hostConfig.CapDrop = append([]string{"SYS_ADMIN"}, hostConfig.CapDrop...)
			if req.BrowserSandbox {
				profile, err := browserSandboxSeccomp()
				if err != nil {
					return nil, err
				}
				hostConfig.SecurityOpt = append(hostConfig.SecurityOpt, "seccomp="+profile)
			}
		}
	}

	// Persistent dev containers (hosted web services) must survive a host
	// reboot or inner-dockerd restart. unless-stopped makes dockerd bring the
	// container back automatically on start — so the common outage (reboot /
	// dockerd bounce) self-heals in seconds with /data and image cache intact,
	// bypassing the slow provision-fresh-sandbox + full-rebuild recovery path.
	if req.Persistent {
		hostConfig.RestartPolicy = container.RestartPolicy{Name: "unless-stopped"}
	}

	hostConfig.ExtraHosts = []string{
		SandboxAPIProxyHostname + ":" + SandboxNetworkGateway,
		SandboxLegacyAPIProxyHostname + ":" + SandboxNetworkGateway,
	}

	// Build mounts
	mounts, err := dm.buildMounts(req)
	if err != nil {
		return nil, err
	}
	hostConfig.Mounts = mounts

	return hostConfig, nil
}

// sandboxResourceLimits converts a preset into Docker's units.
//
// vCPUs are clamped to the host's CPU count because Docker REJECTS a NanoCPUs
// above it outright ("Range of CPUs is from 0.01 to N.00, as there are only N
// CPUs available") — an unclamped default larger than a small host would fail
// container creation rather than degrade. Memory needs no such clamp: Docker
// accepts a limit above host RAM, and an unreachable ceiling is strictly better
// than one that OOM-kills the desktop.
func sandboxResourceLimits(vcpus, memoryMB int) (nanoCPUs, memory, memorySwap int64) {
	if vcpus > 0 {
		if hostCPUs := runtime.NumCPU(); vcpus > hostCPUs {
			log.Warn().
				Int("requested_vcpus", vcpus).
				Int("host_cpus", hostCPUs).
				Msg("Clamping sandbox vCPUs to host CPU count; Docker rejects a larger limit")
			vcpus = hostCPUs
		}
		nanoCPUs = int64(vcpus) * 1_000_000_000
	}
	if memoryMB > 0 {
		memory = int64(memoryMB) * 1024 * 1024
		memorySwap = memory * 2
	}
	return nanoCPUs, memory, memorySwap
}

// resolveDockerDataDir determines the host path for a session's /var/lib/docker mount.
// It tries ZFS zvol clone first (O(1)), then falls back to file-copy golden cache,
// then plain empty directory. Returns ("", nil) if it should remain a named volume.
// Returns ("", error) if ZFS is available but the operation failed — caller should
// fail the container creation rather than silently starting with no cache.
func (dm *DevContainerManager) resolveDockerDataDir(req *CreateDevContainerRequest, volumeName string) (string, error) {
	sessionID := req.SessionID
	useGoldenCache := usesGoldenContainerCache(req)
	kind := goldenCacheKindForRequest(req)
	dataDirName := string(kind)

	// Strategy 1: ZFS zvol clone (instant)
	// When ZFS is available, we ALWAYS use it — never fall back to file-copy.
	// If a ZFS operation fails, return an error so the session creation fails
	// with a clear message instead of silently starting with no cache.
	if ZFSAvailable() {
		if kind == podmanGoldenCache && !req.GoldenBuild &&
			!zfsDatasetExists(sessionZvolNameForKind(sessionID, podmanGoldenCache)) {
			legacyDir, found, err := legacyPodmanSessionDataDir(sessionID)
			if err != nil {
				return "", err
			}
			if found {
				log.Info().Str("session_id", sessionID).Str("mount", legacyDir).
					Msg("Reusing legacy rootless Podman session zvol")
				return legacyDir, nil
			}
		}
		if useGoldenCache && goldenZvolExistsForKind(req.ProjectID, kind) {
			dockerDir, err := setupGoldenCloneForKind(req.ProjectID, sessionID, kind)
			if err != nil {
				return "", fmt.Errorf("ZFS golden clone failed for project %s: %w", req.ProjectID, err)
			}
			log.Info().
				Str("project_id", req.ProjectID).
				Str("session_id", sessionID).
				Str("mount", dockerDir).
				Msg("Using ZFS zvol clone for container engine (instant golden cache)")
			return dockerDir, nil
		} else if useGoldenCache && req.GoldenBuild {
			dockerDir, err := createSessionZvolForKind(sessionID, kind)
			if err != nil {
				return "", fmt.Errorf("failed to create session zvol for golden build: %w", err)
			}
			if goldenExistsForKind(req.ProjectID, kind) {
				log.Info().
					Str("project_id", req.ProjectID).
					Str("session_id", sessionID).
					Msg("Seeding new zvol from existing golden dir (one-time migration)")
				if err := seedZvolFromGoldenDirForKind(req.ProjectID, dockerDir, kind); err != nil {
					log.Warn().Err(err).Msg("Failed to seed zvol from golden dir, golden build starts cold")
				}
			}
			log.Info().
				Str("session_id", sessionID).
				Str("mount", dockerDir).
				Msg("Using ZFS zvol for golden build")
			return dockerDir, nil
		} else if useGoldenCache && goldenExistsForKind(req.ProjectID, kind) {
			if err := migrateGoldenToZvolForKind(req.ProjectID, kind); err != nil {
				return "", fmt.Errorf("failed to migrate golden to zvol for project %s: %w", req.ProjectID, err)
			}
			dockerDir, err := setupGoldenCloneForKind(req.ProjectID, sessionID, kind)
			if err != nil {
				return "", fmt.Errorf("ZFS clone after migration failed for project %s: %w", req.ProjectID, err)
			}
			log.Info().
				Str("project_id", req.ProjectID).
				Str("session_id", sessionID).
				Str("mount", dockerDir).
				Msg("Using ZFS clone after inline golden migration")
			return dockerDir, nil
		} else {
			// No golden anywhere. Before creating a fresh zvol, acquire a read lock
			// to wait for any in-progress golden promotion (issue #7 from ZFS deployment).
			// PromoteSessionToGoldenZvol holds the write lock while renaming/snapshotting,
			// so if we race we block here until promotion finishes, then re-check.
			goldenNowExists := false
			if useGoldenCache {
				lock := getGoldenLockForKind(req.ProjectID, kind)
				lock.RLock()
				goldenNowExists = goldenZvolExistsForKind(req.ProjectID, kind)
				lock.RUnlock()
			}

			if goldenNowExists {
				// Promotion finished while we waited — clone from the new golden instead.
				log.Info().
					Str("project_id", req.ProjectID).
					Str("session_id", sessionID).
					Msg("Golden zvol appeared during lock wait — using clone instead of fresh zvol")
				dockerDir, err := setupGoldenCloneForKind(req.ProjectID, sessionID, kind)
				if err != nil {
					return "", fmt.Errorf("ZFS golden clone (post-promotion) failed for project %s: %w", req.ProjectID, err)
				}
				return dockerDir, nil
			}

			dockerDir, err := createSessionZvolForKind(sessionID, kind)
			if err != nil {
				return "", fmt.Errorf("failed to create session zvol: %w", err)
			}
			log.Info().
				Str("session_id", sessionID).
				Str("mount", dockerDir).
				Msg("Using fresh ZFS zvol for session (no golden cache exists)")
			return dockerDir, nil
		}
	}

	// Strategy 2: File-copy golden cache (reflinks when available)
	sessionDir := filepath.Join(sessionsBaseDir, volumeName, dataDirName)

	if !useGoldenCache {
		if err := os.MkdirAll(sessionDir, 0755); err != nil {
			log.Warn().Err(err).Str("path", sessionDir).
				Msg("Failed to create rootless container data dir, falling back to named volume")
			return "", nil
		}
		return sessionDir, nil
	}

	// Reuse existing session dir on restart (skip re-copy)
	if !req.GoldenBuild {
		if info, err := os.Stat(sessionDir); err == nil && info.IsDir() {
			copyInProgress := false
			inProgressMarker := goldenCopyInProgressMarkerPath(volumeName, kind)
			if _, err := os.Stat(inProgressMarker); err == nil {
				copyInProgress = true
			} else if !os.IsNotExist(err) {
				return "", fmt.Errorf("failed to inspect golden copy state for %s: %w", sessionDir, err)
			}
			copyComplete := isGoldenCopyCompleteForKind(volumeName, kind)
			if copyComplete || (!copyInProgress &&
				(!goldenExistsForKind(req.ProjectID, kind) || kind == podmanGoldenCache)) {
				if copyComplete && copyInProgress {
					if err := os.Remove(inProgressMarker); err != nil && !os.IsNotExist(err) {
						log.Warn().Err(err).Str("path", inProgressMarker).
							Msg("Failed to remove stale golden copy in-progress marker")
					}
				}
				log.Info().
					Str("session_dir", sessionDir).
					Str("volume", volumeName).
					Msg("Reusing existing session container data dir (skipping golden copy)")
				return sessionDir, nil
			}
			log.Warn().
				Str("session_dir", sessionDir).
				Str("volume", volumeName).
				Msg("Found incomplete golden cache copy (missing completion marker), removing partial copy")
			if err := os.RemoveAll(sessionDir); err != nil {
				return "", fmt.Errorf("failed to remove incomplete golden copy dir %s: %w", sessionDir, err)
			}
			if copyInProgress {
				if err := os.Remove(inProgressMarker); err != nil && !os.IsNotExist(err) {
					return "", fmt.Errorf("failed to remove golden copy state %s: %w", inProgressMarker, err)
				}
			}
		}
	}

	if goldenExistsForKind(req.ProjectID, kind) {
		onProgress := func(copied, total int64) {
			dm.setGoldenCopyProgress(req.ProjectID, copied, total, false)
		}
		dockerDir, err := setupGoldenCopyForKind(req.ProjectID, volumeName, kind, onProgress)
		dm.setGoldenCopyProgress(req.ProjectID, 0, 0, true)
		if err != nil {
			log.Warn().Err(err).
				Str("project_id", req.ProjectID).
				Str("volume", volumeName).
				Msg("Failed to copy golden cache, falling back to empty dir")
			if removeErr := os.RemoveAll(sessionDir); removeErr != nil {
				return "", fmt.Errorf("failed to remove partial golden copy dir %s: %w", sessionDir, removeErr)
			}
			inProgressMarker := goldenCopyInProgressMarkerPath(volumeName, kind)
			if removeErr := os.Remove(inProgressMarker); removeErr != nil && !os.IsNotExist(removeErr) {
				return "", fmt.Errorf("failed to remove golden copy state %s: %w", inProgressMarker, removeErr)
			}
			if mkErr := os.MkdirAll(sessionDir, 0755); mkErr != nil {
				return "", fmt.Errorf("failed to create empty container data dir %s: %w", sessionDir, mkErr)
			}
			return sessionDir, nil
		}
		log.Info().
			Str("project_id", req.ProjectID).
			Str("container_data_dir", dockerDir).
			Msg("Using golden cache copy for container engine")
		return dockerDir, nil
	}

	// Strategy 3: Plain bind mount (no golden cache)
	inProgressMarker := goldenCopyInProgressMarkerPath(volumeName, kind)
	if err := os.Remove(inProgressMarker); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("failed to remove stale golden copy state %s: %w", inProgressMarker, err)
	}
	if err := os.MkdirAll(sessionDir, 0755); err != nil {
		log.Warn().Err(err).Str("path", sessionDir).
			Msg("Failed to create container-docker session dir, falling back to named volume")
		return "", nil
	}
	log.Debug().Str("source", sessionDir).Msg("Using ZFS-backed bind mount for container engine")
	return sessionDir, nil
}

var legacyPodmanDataDirExists = func(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func legacyPodmanSessionDataDir(sessionID string) (string, bool, error) {
	legacyZvol := sessionZvolNameForKind(sessionID, dockerGoldenCache)
	if !zfsDatasetExists(legacyZvol) {
		return "", false, nil
	}

	legacyMount := sessionZvolMountPathForKind(sessionID, dockerGoldenCache)
	alreadyMounted := isMounted(legacyMount)
	if !alreadyMounted {
		if err := mountZvolWithOptions(legacyZvol, legacyMount, "nouuid,discard"); err != nil {
			return "", false, fmt.Errorf("failed to inspect legacy rootless session zvol %s: %w", legacyZvol, err)
		}
	}

	legacyDataDir := filepath.Join(legacyMount, string(podmanGoldenCache))
	if legacyPodmanDataDirExists(legacyDataDir) {
		return legacyDataDir, true, nil
	}

	if !alreadyMounted {
		if err := runCmd("umount", legacyMount); err != nil {
			return "", false, fmt.Errorf("failed to unmount non-Podman legacy session zvol %s: %w", legacyZvol, err)
		}
	}
	return "", false, nil
}

func usesGoldenContainerCache(req *CreateDevContainerRequest) bool {
	return !req.RootlessContainerEngine
}

func goldenCacheKindForRequest(req *CreateDevContainerRequest) goldenCacheKind {
	if req.RootlessContainerEngine || req.DesktopRootless {
		return rootlessDockerGoldenCache
	}
	return dockerGoldenCache
}

func validGoldenCacheKind(kind goldenCacheKind) bool {
	return kind == dockerGoldenCache || kind == podmanGoldenCache || kind == rootlessDockerGoldenCache
}

func cacheKindFromLabels(labels map[string]string) goldenCacheKind {
	kind := goldenCacheKind(labels[containerCacheKindLabel])
	if validGoldenCacheKind(kind) {
		return kind
	}
	return dockerGoldenCache
}

func cacheKindFromContainer(inspect dockertypes.ContainerJSON) goldenCacheKind {
	if inspect.Config != nil {
		if kind := goldenCacheKind(inspect.Config.Labels[containerCacheKindLabel]); validGoldenCacheKind(kind) {
			return kind
		}
		for _, entry := range inspect.Config.Env {
			key, value, found := strings.Cut(entry, "=")
			if found && (key == "DOCKER_HOST" || key == "CONTAINER_HOST") && strings.Contains(value, "/podman/podman.sock") {
				return podmanGoldenCache
			}
		}
	}
	return cacheKindFromMounts(inspect.Mounts)
}

func cacheKindFromMounts(mounts []dockertypes.MountPoint) goldenCacheKind {
	for _, mounted := range mounts {
		if mounted.Destination == "/home/retro/.local/share/containers" {
			return podmanGoldenCache
		}
		if mounted.Destination == "/home/retro/.local/share/docker" {
			return rootlessDockerGoldenCache
		}
	}
	return dockerGoldenCache
}

// ContainerDataRootAvailable reports whether desktops' container data can live
// below /container-docker: CONTAINER_DOCKER_PATH is set, or the sandbox mounts
// /container-docker (install.sh and the dev compose file always do). Without
// it, desktops use plain Docker volumes and golden caches are unavailable.
func ContainerDataRootAvailable() bool {
	return os.Getenv("CONTAINER_DOCKER_PATH") != "" || isMounted(containerDockerRoot)
}

// dockerVolumesDir is the sandbox dockerd's named-volume store.
var dockerVolumesDir = "/var/lib/docker/volumes"

// dockerVolumeExists reports whether a session already has its container data
// in a named volume (created before the sandbox had a container data root), so
// a restart keeps that data rather than starting from an empty dir.
func dockerVolumeExists(name string) bool {
	_, err := os.Stat(filepath.Join(dockerVolumesDir, name))
	return err == nil
}

// buildMounts builds the mount configuration
func (dm *DevContainerManager) buildMounts(req *CreateDevContainerRequest) ([]mount.Mount, error) {
	var mounts []mount.Mount

	// When the sandbox has a container data root (/container-docker), per-session
	// inner dockerd data uses bind mounts below it instead of Docker named
	// volumes, which is what lets Hydra build and seed golden caches. This keeps
	// the sandbox's own Docker storage separate (so provisioned desktop images
	// persist) and lets the data root sit on ZFS for dedup and clones.
	containerDataRoot := ContainerDataRootAvailable()

	for _, m := range req.Mounts {
		if (req.RootlessContainerEngine || req.DesktopRootless) && m.Destination == "/run/user/1000" {
			continue
		}
		mountType := mount.TypeBind
		if m.Type == "volume" {
			mountType = mount.TypeVolume
		}

		// Redirect rootful and rootless Docker storage to separate ZFS-backed
		// bind mounts when configured.
		//
		// Rootful and rootless Docker each seed from their own compatible
		// project golden cache.
		if containerDataRoot && m.Type == "volume" &&
			(m.Destination == "/var/lib/docker" ||
				m.Destination == "/home/retro/.local/share/docker") &&
			!dockerVolumeExists(m.Source) {
			volumeName := m.Source

			dockerDir, err := dm.resolveDockerDataDir(req, volumeName)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve container data dir for session %s: %w", req.SessionID, err)
			}
			if dockerDir != "" {
				mountType = mount.TypeBind
				m.Source = dockerDir
			}
		}

		mounts = append(mounts, mount.Mount{
			Type:     mountType,
			Source:   m.Source,
			Target:   m.Destination,
			ReadOnly: m.ReadOnly,
		})
	}

	return mounts, nil
}

func usesIsolatedSandboxNetwork(requested string) bool {
	return requested == "" || requested == "bridge" || requested == SandboxNetworkName
}

func shouldMigrateContainerNetwork(existing, desired container.NetworkMode) bool {
	return desired == SandboxNetworkName && existing != desired
}

func shouldRecreateForNetworkMigration(existing, desired container.NetworkMode, running bool) bool {
	return !running && shouldMigrateContainerNetwork(existing, desired)
}

// migrateContainerToIsolatedNetwork live-migrates a running container onto the
// isolated sandbox network without recreating it (preserving the writable
// layer): connect to the isolated bridge, then disconnect every legacy network
// so the container's egress is subject to the isolated bridge's policy. Used on
// recovery to close the pre-upgrade bypass for persistent web-service containers
// that dockerd restores on the legacy bridge.
func (dm *DevContainerManager) migrateContainerToIsolatedNetwork(ctx context.Context, dockerClient *client.Client, containerID string, legacyNetworks []string) error {
	if err := dockerClient.NetworkConnect(ctx, SandboxNetworkName, containerID, nil); err != nil &&
		!strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("connect %s to %s: %w", containerID, SandboxNetworkName, err)
	}
	for _, netName := range legacyNetworks {
		if netName == SandboxNetworkName {
			continue
		}
		if err := dockerClient.NetworkDisconnect(ctx, netName, containerID, true); err != nil {
			return fmt.Errorf("disconnect %s from %s: %w", containerID, netName, err)
		}
	}
	return nil
}

// sandboxDNSGateway is the default bridge gateway where the existing DNS proxy
// listens. Session containers use it explicitly so DNS_UPSTREAM and enterprise
// resolvers continue to work on the isolated user-defined network.
func sandboxDNSGateway() string {
	depth := 1
	if depthStr := os.Getenv("HELIX_DOCKER_DEPTH"); depthStr != "" {
		if parsed, err := strconv.Atoi(depthStr); err == nil && parsed >= 1 {
			depth = parsed
		}
	}
	octet := 212 + depth
	if octet > 255 {
		octet = 255
	}
	return fmt.Sprintf("10.%d.0.1", octet)
}

// drmDevice describes one GPU's host DRM nodes. Pairing render nodes
// with card devices by PCI BDF (rather than by index suffix) is what
// lets us pin correctly on hosts where the device numbering doesn't
// line up — e.g. Azure spawns instances with virtio-gpu at card0/
// renderD128 and the real NVIDIA at card1/renderD129, but other hosts
// can have card0=NVIDIA + virtio-gpu at card2 with NO render node.
type drmDevice struct {
	renderNode string // e.g. /dev/dri/renderD129
	cardDevice string // e.g. /dev/dri/card1 (may not be index-aligned with renderNode)
	pciAddr    string // e.g. 0000:01:00.0
	driver     string // kernel driver: "nvidia", "amdgpu", "i915", "virtio_gpu", etc.
}

// enumerateDRMDevices returns all GPU DRM devices on the host, sorted
// by PCI BDF for stable ordering across reboots. If targetDriver is
// non-empty, only devices owned by that kernel driver are returned.
//
// Stable PCI-BDF ordering is the contract for `gpu_index` on
// multi-GPU hosts: index 0 is the first matching device by BDF
// (smallest), index 1 the second, etc. — so "the operator's idea of
// GPU 1" stays the same across container restarts and host reboots.
func enumerateDRMDevices(targetDriver string) []drmDevice {
	return enumerateDRMDevicesIn("/dev", "/sys", targetDriver)
}

// enumerateDRMDevicesIn is the test-injectable form of
// enumerateDRMDevices — it parameterises the dev and sysfs roots so
// tests can stand up a synthetic /sys/class/drm tree.
//
// This is the function with the actual PCI walk:
//  1. Glob `<devRoot>/dri/renderD*` to find render nodes (compute path).
//  2. For each render node, look up `<sysfsRoot>/class/drm/<base>/device`
//     to get the PCI BDF and driver name.
//  3. Filter to targetDriver if set.
//  4. For each matching render node, find the sibling card device by
//     walking `<sysfsRoot>/class/drm/card*/device` and matching BDF.
//  5. Sort the resulting list by PCI BDF.
//
// A render node with no sibling card device is still returned (cards
// are display-only nodes; some headless compute GPUs have no card device).
func enumerateDRMDevicesIn(devRoot, sysfsRoot, targetDriver string) []drmDevice {
	var devs []drmDevice

	renderNodes, _ := filepath.Glob(filepath.Join(devRoot, "dri", "renderD*"))
	for _, rn := range renderNodes {
		base := filepath.Base(rn)
		pciAddr, driver, ok := readDRMSysfs(sysfsRoot, base)
		if !ok {
			continue
		}
		if targetDriver != "" && driver != targetDriver {
			continue
		}
		card := findCardForPCI(devRoot, sysfsRoot, pciAddr)
		devs = append(devs, drmDevice{
			renderNode: rn,
			cardDevice: card,
			pciAddr:    pciAddr,
			driver:     driver,
		})
	}

	sort.Slice(devs, func(i, j int) bool {
		return devs[i].pciAddr < devs[j].pciAddr
	})
	return devs
}

// readDRMSysfs reads /sys/class/drm/<name>/device — returns the PCI BDF
// (basename of the resolved device symlink, e.g. "0000:01:00.0") and
// the driver name (basename of the device/driver symlink). ok is false
// if either symlink is missing.
func readDRMSysfs(sysfsRoot, name string) (pciAddr, driver string, ok bool) {
	devLink := filepath.Join(sysfsRoot, "class", "drm", name, "device")
	pciTarget, err := filepath.EvalSymlinks(devLink)
	if err != nil {
		return "", "", false
	}
	pciAddr = filepath.Base(pciTarget)
	drvLink := filepath.Join(devLink, "driver")
	drvTarget, err := filepath.EvalSymlinks(drvLink)
	if err != nil {
		// device with no driver bound — still count it but driver is unknown
		return pciAddr, "", true
	}
	driver = filepath.Base(drvTarget)
	return pciAddr, driver, true
}

// findCardForPCI walks card* devices in sysfs and returns the dev path
// of the one whose PCI BDF matches. Returns "" if no card device for
// that PCI device (e.g. compute-only headless cards with no display).
func findCardForPCI(devRoot, sysfsRoot, targetPCI string) string {
	cards, _ := filepath.Glob(filepath.Join(devRoot, "dri", "card*"))
	for _, c := range cards {
		base := filepath.Base(c)
		pci, _, ok := readDRMSysfs(sysfsRoot, base)
		if ok && pci == targetPCI {
			return c
		}
	}
	return ""
}

// gpuDevicePaths returns the host device paths to expose to a
// container for a given vendor. If gpuIndex is nil, all matching GPUs
// are returned (legacy behaviour). Otherwise only the Nth-by-PCI-BDF
// device's render and card paths are returned.
//
// `vendor` must be one of "amd", "intel", or "" (any). NVIDIA goes
// through the nvidia-container-runtime DeviceRequests path, not raw
// device mounts, so it's not handled here.
func gpuDevicePaths(vendor string, gpuIndex *int) []string {
	var driver string
	switch vendor {
	case "amd":
		driver = "amdgpu"
	case "intel":
		driver = "i915"
	}
	devs := enumerateDRMDevices(driver)
	if gpuIndex != nil {
		idx := *gpuIndex
		if idx < 0 || idx >= len(devs) {
			return nil
		}
		devs = devs[idx : idx+1]
	}
	var out []string
	for _, d := range devs {
		out = append(out, d.renderNode)
		if d.cardDevice != "" {
			out = append(out, d.cardDevice)
		}
	}
	return out
}

// persistencedHostDir is where the sandbox launchers bind the host's
// /run/nvidia-persistenced DIRECTORY (see docker-compose.dev.yaml,
// install.sh, the Helm chart). It is deliberately not the standard path:
// sandbox cont-init 31-nvidia-persistenced.sh leaves the standard path
// empty so the sandbox's own NVIDIA toolkit never finds the socket and
// never file-mounts it into desktops. A file bind mount pins the socket
// inode, so after the host restarts nvidia-persistenced the desktop (and
// anything its own toolkit starts) would hold a deleted socket and runc
// fails with "error mounting /run/nvidia-persistenced/socket". Var for tests.
var persistencedHostDir = "/run/helix-host/nvidia-persistenced"

// addPersistencedDirBind gives an NVIDIA desktop the host's persistenced
// directory (not the socket file), so a socket the daemon recreates is
// visible without recreating the desktop. persistenced is optional for
// CUDA, so a missing directory just means no bind.
//
// The stock nvidia-persistenced unit runs `ExecStopPost=rm -rf
// /var/run/nvidia-persistenced`, so a host restart can leave our bind
// pointing at a deleted directory (nlink 0). runc cannot bind a deleted
// directory and would fail the desktop, so skip it: the desktop starts
// without the socket until the sandbox is restarted.
func addPersistencedDirBind(hostConfig *container.HostConfig) {
	fi, err := os.Stat(persistencedHostDir)
	if err != nil || !fi.IsDir() {
		return
	}
	if dirDeleted(fi) {
		log.Warn().Str("path", persistencedHostDir).
			Msg("host nvidia-persistenced directory was deleted (persistenced restarted without the Helix systemd drop-in); desktop starts without the persistenced socket")
		return
	}
	hostConfig.Binds = append(hostConfig.Binds, persistencedHostDir+":/run/nvidia-persistenced")
}

// configureGPU adds GPU-specific Docker configuration. If gpuIndex is
// non-nil, the dev container is pinned to that specific GPU (Decision 15
// in the sandbox-absorbs-runner design): NVIDIA uses
// `--gpus device=<n>`, AMD/Intel mount only the matching renderD<128+n>
// + cardN. nil means "expose all GPUs" (legacy behaviour).
func (dm *DevContainerManager) configureGPU(hostConfig *container.HostConfig, vendor string, gpuIndex *int) {
	switch vendor {
	case "nvidia":
		// NVIDIA: use nvidia-container-runtime
		hostConfig.Runtime = "nvidia"
		deviceIDs := []string{"all"}
		if gpuIndex != nil {
			deviceIDs = []string{strconv.Itoa(*gpuIndex)}
		}
		hostConfig.DeviceRequests = []container.DeviceRequest{
			{
				DeviceIDs:    deviceIDs,
				Capabilities: [][]string{{"gpu"}},
			},
		}

		// Belt-and-braces against nvidia-container-runtime silently
		// no-op'ing in nested-DinD. Hydra always spawns desktop
		// containers via the sandbox's nested dockerd (outer dockerd →
		// helix-sandbox → nested dockerd → desktop container), so the
		// runtime path is invoked from inside a container that was
		// itself launched with --gpus all. In that topology the runtime
		// can return success without actually injecting /dev/nvidia*
		// into the inner container; render-node detection then falls
		// back to SOFTWARE and nvh264enc fails to enter PLAYING.
		//
		// Mounting the device nodes explicitly via hostConfig.Devices
		// rescues that case. When the runtime DOES inject the same
		// nodes (it varies by host/driver combo), the explicit mounts
		// and the runtime-injected nodes target the same source — Linux
		// tolerates the duplicate identical bind-mount, both writes
		// succeed silently (Docker itself does NOT dedupe
		// HostConfig.Devices against runtime-injected nodes; this works
		// because the kernel does). Driver libraries are inherited via
		// the standard ld.so paths after `ldconfig` runs in
		// sandbox/04-start-dockerd.sh.
		//
		// No depth gate: hydra always spawns into nested-DinD so there
		// is no single-level path to special-case. The cost of always
		// running this is a handful of extra cgroup-device entries —
		// harmless when the runtime would have done the same.
		//
		// Only runs on NVIDIA; AMD / Intel / default paths below are
		// unchanged.
		for _, dev := range []string{
			"/dev/nvidiactl",
			"/dev/nvidia-uvm",
			"/dev/nvidia-uvm-tools",
			"/dev/nvidia-modeset",
		} {
			if _, err := os.Stat(dev); err == nil {
				hostConfig.Devices = append(hostConfig.Devices,
					container.DeviceMapping{
						PathOnHost:        dev,
						PathInContainer:   dev,
						CgroupPermissions: "rwm",
					},
				)
			}
		}
		// Per-GPU device nodes: /dev/nvidia0, /dev/nvidia1, ...
		// Glob then post-filter to digits-only because
		// /dev/nvidia[0-9]* on its own would match e.g.
		// /dev/nvidia0-foo if it existed (devtmpfs is root-only so
		// not exploitable, just defensive). When gpuIndex is set,
		// mount only that one.
		//
		// CAVEAT (Decision-15 follow-up): the per-GPU node name is
		// kernel-enumeration order, while DeviceRequests indexing
		// (`strconv.Itoa(*gpuIndex)`) uses the CUDA-style ordering
		// that can be reordered by NVIDIA_VISIBLE_DEVICES, MIG, or
		// PCI_BUS_ID. On single-GPU instances the two indexes
		// coincide. On multi-GPU instances they may not — verification
		// still TODO before relying on gpuIndex pinning here.
		nvidiaDigitGlob, _ := filepath.Glob("/dev/nvidia[0-9]*")
		perGPURE := regexp.MustCompile(`^/dev/nvidia[0-9]+$`)
		nvidiaGPUNodes := make([]string, 0, len(nvidiaDigitGlob))
		for _, dev := range nvidiaDigitGlob {
			if perGPURE.MatchString(dev) {
				nvidiaGPUNodes = append(nvidiaGPUNodes, dev)
			}
		}
		if len(nvidiaGPUNodes) == 0 {
			log.Warn().Msg("nvidia GPU passthrough: no /dev/nvidia[0-9]+ nodes found in outer container; inner desktop will not have per-GPU access")
		}
		for _, dev := range nvidiaGPUNodes {
			if gpuIndex != nil {
				want := fmt.Sprintf("/dev/nvidia%d", *gpuIndex)
				if dev != want {
					continue
				}
			}
			hostConfig.Devices = append(hostConfig.Devices,
				container.DeviceMapping{
					PathOnHost:        dev,
					PathInContainer:   dev,
					CgroupPermissions: "rwm",
				},
			)
		}
		// DRM render node pass-through. nvidia-container-toolkit normally
		// handles this, but on hosts where /dev/dri/renderD* for the NVIDIA
		// driver was missing at the time nvidia-container-toolkit ran
		// (notably the AWS Deep Learning AMI, which builds the driver with
		// NV_EXCLUDE_BUILD_MODULES='nvidia-drm' so nvidia_drm has to be
		// modprobed at boot via userdata) the toolkit doesn't pass anything
		// and the inner desktop falls back to software rendering.
		// enumerateDRMDevices walks sysfs and only returns devices whose
		// kernel driver is "nvidia", so it's a no-op on hosts without
		// nvidia_drm loaded.
		nvDRM := enumerateDRMDevices("nvidia")
		for _, d := range nvDRM {
			if gpuIndex != nil {
				if *gpuIndex < 0 || *gpuIndex >= len(nvDRM) {
					break
				}
				if d != nvDRM[*gpuIndex] {
					continue
				}
			}
			for _, dev := range []string{d.renderNode, d.cardDevice} {
				if dev == "" {
					continue
				}
				hostConfig.Devices = append(hostConfig.Devices,
					container.DeviceMapping{
						PathOnHost:        dev,
						PathInContainer:   dev,
						CgroupPermissions: "rwm",
					},
				)
			}
		}
		addPersistencedDirBind(hostConfig)
		log.Debug().
			Strs("device_ids", deviceIDs).
			Int("nv_drm_devs", len(nvDRM)).
			Int("explicit_dev_mounts", len(hostConfig.Devices)).
			Msg("Configured NVIDIA GPU passthrough")

	case "neuron":
		// AWS Neuron (Inferentia2 / Trainium): mount the /dev/neuron*
		// device nodes into the nested Docker. All neuronx silicon
		// presents the same device-node family — one node per Neuron core
		// (/dev/neuron0, /dev/neuron1, ...). The count varies by instance
		// type (2 on inf2.xlarge, 16 on inf2.48xlarge, 16 on trn1.32xlarge,
		// ...), so glob rather than hardcode and the same arm covers every
		// inf2 SKU and Trainium. The Neuron driver lives on the host (AWS
		// Neuron DLC AMI); we only pass the device nodes through. No
		// container runtime, no /dev/kfd, no DRM render node — Neuron has
		// no display path.
		//
		// ponytail: glob covers every inf2/trn SKU; per-core pinning
		// (gpuIndex) is not wired — add when multi-tenant Neuron packing
		// on one host is needed (one model per pool in v1, so unused).
		neuronDevs, _ := filepath.Glob("/dev/neuron*")
		if len(neuronDevs) == 0 {
			log.Warn().Msg("neuron passthrough: no /dev/neuron* nodes found in outer container; inner serving stack will not see the accelerator")
		}
		for _, dev := range neuronDevs {
			hostConfig.Devices = append(hostConfig.Devices,
				container.DeviceMapping{
					PathOnHost:        dev,
					PathInContainer:   dev,
					CgroupPermissions: "rwm",
				},
			)
		}
		log.Debug().Strs("neuron_devs", neuronDevs).Msg("Configured Neuron device passthrough")

	case "amd":
		// AMD: mount /dev/kfd (shared across all AMD GPUs — always
		// mounted regardless of pinning) plus the matching render+card
		// pair for the requested GPU. gpuDevicePaths walks PCI sysfs to
		// find the right render+card pair: critical on hosts where
		// device numbering doesn't line up (Azure spawns instances with
		// virtio-gpu at card0/renderD128 and the real GPU at card1/
		// renderD129; a naive cardN-by-index would pin to virtio).
		hostConfig.Devices = append(hostConfig.Devices,
			container.DeviceMapping{
				PathOnHost:        "/dev/kfd",
				PathInContainer:   "/dev/kfd",
				CgroupPermissions: "rwm",
			},
		)
		paths := gpuDevicePaths("amd", gpuIndex)
		for _, dev := range paths {
			hostConfig.Devices = append(hostConfig.Devices,
				container.DeviceMapping{
					PathOnHost:        dev,
					PathInContainer:   dev,
					CgroupPermissions: "rwm",
				},
			)
		}
		log.Debug().Strs("paths", paths).Interface("gpu_index", gpuIndex).Msg("Configured AMD GPU passthrough")

	case "intel":
		// Intel: same approach as AMD (PCI walk picks the right card),
		// minus /dev/kfd which is AMD-specific.
		paths := gpuDevicePaths("intel", gpuIndex)
		for _, dev := range paths {
			hostConfig.Devices = append(hostConfig.Devices,
				container.DeviceMapping{
					PathOnHost:        dev,
					PathInContainer:   dev,
					CgroupPermissions: "rwm",
				},
			)
		}
		log.Debug().Strs("paths", paths).Interface("gpu_index", gpuIndex).Msg("Configured Intel GPU passthrough")

	default:
		// Unknown/virtio GPU: mount /dev/dri/* if available (e.g., virtio-gpu on macOS/UTM)
		driDevices, _ := filepath.Glob("/dev/dri/renderD*")
		for _, dev := range driDevices {
			hostConfig.Devices = append(hostConfig.Devices,
				container.DeviceMapping{
					PathOnHost:        dev,
					PathInContainer:   dev,
					CgroupPermissions: "rwm",
				},
			)
		}
		cardDevices, _ := filepath.Glob("/dev/dri/card*")
		for _, dev := range cardDevices {
			hostConfig.Devices = append(hostConfig.Devices,
				container.DeviceMapping{
					PathOnHost:        dev,
					PathInContainer:   dev,
					CgroupPermissions: "rwm",
				},
			)
		}
		// For virtio-gpu (macOS ARM): bind-mount helix-drm-manager socket directory.
		// Must be a directory mount (not file mount) so the socket survives DRM
		// manager restarts — directory inode stays valid even when the socket
		// inside is deleted and recreated.
		drmDir := "/run/helix-drm"
		if _, err := os.Stat(drmDir + "/drm.sock"); err == nil {
			hostConfig.Binds = append(hostConfig.Binds,
				drmDir+":"+drmDir)
			log.Debug().Str("dir", drmDir).Msg("Mounted helix-drm-manager socket dir for scanout mode")
		}
		if len(driDevices) > 0 || len(cardDevices) > 0 {
			log.Debug().Int("render_devices", len(driDevices)).Int("card_devices", len(cardDevices)).Str("vendor", vendor).Msg("Configured GPU passthrough (unknown/virtio vendor)")
		} else {
			log.Debug().Str("vendor", vendor).Msg("No GPU devices found (software rendering)")
		}
	}
}

// getDeviceCgroupRules returns cgroup rules for hidraw and input devices
func (dm *DevContainerManager) getDeviceCgroupRules() []string {
	// Read major numbers from /proc/devices
	hidrawMajor := dm.getDeviceMajor("hidraw")
	inputMajor := dm.getDeviceMajor("input")

	var rules []string
	if hidrawMajor != "" {
		rules = append(rules, fmt.Sprintf("c %s:* rwm", hidrawMajor))
	}
	if inputMajor != "" {
		rules = append(rules, fmt.Sprintf("c %s:* rwm", inputMajor))
	}

	// Add default rules if we couldn't read from /proc/devices
	if len(rules) == 0 {
		// Default major numbers for hidraw (244) and input (13)
		rules = []string{"c 13:* rmw", "c 244:* rmw"}
	}

	return rules
}

// getDeviceMajor returns the major number for a device type from /proc/devices
func (dm *DevContainerManager) getDeviceMajor(deviceType string) string {
	file, err := os.Open("/proc/devices")
	if err != nil {
		return ""
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, deviceType) {
			// Example line: "244 hidraw" or " 13 input"
			line = strings.TrimLeft(line, " ")
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				return parts[0]
			}
		}
	}

	return ""
}

// DeleteDevContainer stops and removes a dev container
func (dm *DevContainerManager) DeleteDevContainer(ctx context.Context, sessionID string) (*DevContainerResponse, error) {
	dm.mu.RLock()
	dc, exists := dm.containers[sessionID]
	dm.mu.RUnlock()

	if !exists {
		// Hydra may have restarted before it recovered a still-running container.
		// Confirm absence in Docker before reporting a successful stop.
		dockerClient, err := dm.getDockerClient("")
		if err != nil {
			return nil, fmt.Errorf("failed to create Docker client: %w", err)
		}
		defer dockerClient.Close()
		if err := removeSessionContainers(ctx, dockerClient, sessionID); err != nil {
			return nil, err
		}
		if isResourceID(sessionID, "ses_") {
			if err := unmountInstanceDisk(ctx, sessionID); err != nil {
				log.Warn().Err(err).Str("session_id", sessionID).Msg("Failed to unmount instance disk")
			}
		}
		log.Info().Str("session_id", sessionID).Msg("Dev container removed or confirmed absent in Docker")
		return &DevContainerResponse{
			SessionID: sessionID,
			Status:    DevContainerStatusStopped,
		}, nil
	}

	log.Info().
		Str("session_id", sessionID).
		Str("container_id", dc.ContainerID).
		Msg("Stopping dev container")

	// Get Docker client
	dockerClient, err := dm.getDockerClient(dc.DockerSocket)
	if err != nil {
		return nil, fmt.Errorf("failed to create Docker client: %w", err)
	}
	defer dockerClient.Close()

	// Auto-commit helix-specs changes before destroying the container
	dm.autoCommitHelixSpecs(ctx, dockerClient, dc)

	// Stop container with short timeout - these are disposable dev containers
	// that can be killed immediately; no need to wait for graceful shutdown
	timeout := 2
	if err := dockerClient.ContainerStop(ctx, dc.ContainerID, container.StopOptions{Timeout: &timeout}); err != nil {
		log.Warn().Err(err).Str("container_id", dc.ContainerID).Msg("Failed to stop container gracefully")
	}

	// Remove container
	if err := dockerClient.ContainerRemove(ctx, dc.ContainerID, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
		return nil, fmt.Errorf("remove container %s: %w", dc.ContainerID, err)
	}
	if isResourceID(sessionID, "ses_") {
		// A stopped instance must not pin a loop device; the next start
		// remounts its disk.
		if err := unmountInstanceDisk(ctx, sessionID); err != nil {
			log.Warn().Err(err).Str("session_id", sessionID).Msg("Failed to unmount instance disk")
		}
	}

	// Remove the per-session docker-data volume that was mounted at /var/lib/docker.
	// This volume is created by hydra_executor.go when the container starts and
	// accumulates docker images/layers from in-desktop Docker usage. Without cleanup
	// these orphaned volumes leak tens of GB each and fill the disk over time.
	dockerDataVolume := containerDataVolumeName(sessionID, dc.goldenCacheKind)
	if err := dockerClient.VolumeRemove(ctx, dockerDataVolume, true); err != nil {
		log.Warn().Err(err).Str("volume", dockerDataVolume).Msg("Failed to remove session docker-data volume")
	} else {
		log.Info().Str("volume", dockerDataVolume).Str("session_id", sessionID).Msg("Removed session docker-data volume")
	}

	// CONTAINER_DOCKER_PATH session directory cleanup.
	// For golden builds, monitorGoldenBuild handles promotion and cleanup —
	// we must NOT delete the Docker data here or it'll be gone before promotion.
	// For normal sessions, we intentionally do NOT clean up the session Docker
	// data directory here. This allows session restarts to reuse the existing
	// Docker data instead of re-copying 30+ GB of golden cache (~28s).
	// ReconcileGC reaps it once the session is gone from the database and
	// past the grace period.
	if ContainerDataRootAvailable() {
		if dc.IsGoldenBuild && dc.ProjectID != "" {
			log.Info().
				Str("project_id", dc.ProjectID).
				Str("session_id", sessionID).
				Msg("Golden build session stopped (monitorGoldenBuild handles cleanup)")
		} else {
			// Write a timestamp so GC knows when this session was last active.
			// Directory mtime doesn't update when files deep inside are modified,
			// so we use an explicit marker file.
			// Write to both possible locations (zvol mount and file-copy dir).
			if ZFSAvailable() {
				zvolMount := sessionZvolMountPathForKind(sessionID, dc.goldenCacheKind)
				if isMounted(zvolMount) {
					TouchSessionLastActive(zvolMount)
				}
			}
			sessionDir := filepath.Join("/container-docker/sessions", dockerDataVolume)
			_ = os.MkdirAll(sessionDir, 0755)
			TouchSessionLastActive(sessionDir)
			log.Info().
				Str("session_id", sessionID).
				Str("volume", dockerDataVolume).
				Msg("Session Docker data dir preserved for potential restart (GC will clean orphans)")
		}
	}

	// Update status
	dm.mu.Lock()
	dc.Status = DevContainerStatusStopped
	delete(dm.containers, sessionID)
	dm.mu.Unlock()

	log.Info().
		Str("session_id", sessionID).
		Str("container_id", dc.ContainerID).
		Msg("Dev container stopped and removed")

	return &DevContainerResponse{
		SessionID:     sessionID,
		ContainerID:   dc.ContainerID,
		ContainerName: dc.ContainerName,
		Status:        DevContainerStatusStopped,
		ContainerType: dc.ContainerType,
	}, nil
}

// autoCommitHelixSpecs execs into the container and commits+pushes any changes
// in the helix-specs worktree. This preserves job state files between runs.
// Best-effort — failures are logged but don't prevent container shutdown.
func (dm *DevContainerManager) autoCommitHelixSpecs(ctx context.Context, dockerClient *client.Client, dc *DevContainer) {
	commitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	script := `cd ~/work/helix-specs 2>/dev/null && git add -A && git diff --cached --quiet || (git commit -m "Auto-commit job state" && git push origin helix-specs)`

	execConfig := dockertypes.ExecConfig{
		Cmd:          []string{"bash", "-c", script},
		AttachStdout: true,
		AttachStderr: true,
		User:         "user",
	}

	execID, err := dockerClient.ContainerExecCreate(commitCtx, dc.ContainerID, execConfig)
	if err != nil {
		log.Debug().Err(err).Str("session_id", dc.SessionID).Msg("Failed to create exec for helix-specs auto-commit")
		return
	}

	resp, err := dockerClient.ContainerExecAttach(commitCtx, execID.ID, dockertypes.ExecStartCheck{})
	if err != nil {
		log.Debug().Err(err).Str("session_id", dc.SessionID).Msg("Failed to attach exec for helix-specs auto-commit")
		return
	}
	defer resp.Close()

	// Read output to completion
	output, _ := io.ReadAll(resp.Reader)

	// Check exec exit code
	inspect, err := dockerClient.ContainerExecInspect(commitCtx, execID.ID)
	if err != nil {
		log.Debug().Err(err).Str("session_id", dc.SessionID).Msg("Failed to inspect exec for helix-specs auto-commit")
		return
	}

	if inspect.ExitCode == 0 {
		log.Info().Str("session_id", dc.SessionID).Msg("Auto-committed helix-specs changes")
	} else {
		log.Debug().
			Str("session_id", dc.SessionID).
			Int("exit_code", inspect.ExitCode).
			Str("output", string(output)).
			Msg("helix-specs auto-commit returned non-zero (may have no changes)")
	}
}

// maintainGoldenCaches finishes interrupted golden promotions and removes
// golden-cache state nothing uses any more. It never touches session data.
func maintainGoldenCaches() {
	if !ContainerDataRootAvailable() {
		return
	}

	// .old directories from failed promotions, stale .building locks from
	// crashed golden builds, and golden caches not accessed in 30 days.
	goldenCleaned, goldenFreed, err := GCStaleGoldenDirs(30 * 24 * time.Hour)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to GC stale golden dirs")
	}
	if goldenCleaned > 0 {
		log.Info().Int("removed", goldenCleaned).Int64("freed_bytes", goldenFreed).Msg("Golden GC completed")
	}

	if !ZFSAvailable() {
		return
	}
	if n := ReconcilePendingGoldenPromotions(); n > 0 {
		log.Info().Int("completed", n).Msg("Completed pending golden promotions")
	}
	GCMigratedGoldenDirs()
	if snapsCleaned := GCStaleSnapshots(); snapsCleaned > 0 {
		log.Info().Int("removed", snapsCleaned).Msg("Stale snapshot GC completed")
	}
}

// ReconcileGC reconciles on-disk ephemeral resources (session zvols and
// per-task/session workspace dirs) against the DB-derived live-set supplied by
// the API, reaping anything orphaned and past the grace period.
//
// The DB live-set is the durable source of truth (it survives reboots). As
// extra protection we UNION in the session IDs of currently-running containers
// from hydra's in-memory map, so an in-flight session whose row hasn't been
// observed by the API yet is never reaped.
func (dm *DevContainerManager) ReconcileGC(ctx context.Context, req GCReconcileRequest) GCReconcileResponse {
	liveSessions := make(map[string]bool, len(req.LiveSessionIDs))
	for _, id := range req.LiveSessionIDs {
		liveSessions[id] = true
	}
	liveSpecTasks := make(map[string]bool, len(req.LiveSpecTaskIDs))
	for _, id := range req.LiveSpecTaskIDs {
		liveSpecTasks[id] = true
	}

	dbLiveSessions := make(map[string]bool, len(liveSessions))
	for id := range liveSessions {
		dbLiveSessions[id] = true
	}

	// Union in sessions whose tracked container is still running
	// (belt-and-braces against a stale database live-set).
	running, gone := dm.runningTrackedSessions(ctx)
	for _, sessionID := range running {
		liveSessions[sessionID] = true
	}
	if !req.DryRun {
		dm.forgetContainers(gone)
	}

	grace := time.Duration(req.GracePeriodSeconds) * time.Second

	var resp GCReconcileResponse

	// Measure reclaimed space cheaply as the pool-free delta around the reaping
	// calls (captures both zvol + workspace reclamation in O(1)) — never a
	// per-directory `du` sweep, which serialises into a 10+ minute backlog that
	// blocks the reaper ticker. Dry-run frees nothing, so skip the measurement
	// entirely and keep it fast.
	var before int64
	if !req.DryRun {
		before, _ = poolFreeBytes()
	}

	// Heal the legacy inverted topology where a golden zvol is itself a clone of
	// an ended session's zvol (making that session zvol an unreapable
	// clone-origin that leaks old snapshots forever). Promote such goldens to
	// true roots FIRST, so the now-detached session roots fall to the orphan
	// reaper below in the same pass. Metadata-only; in dry-run we only report.
	resp.GoldensFlattened = FlattenInvertedGoldens(req.DryRun)

	zReaped, zSkipped := ReconcileOrphanZvols(liveSessions, grace, req.DryRun)
	resp.ZvolsReaped = zReaped
	resp.ZvolsSkipped = zSkipped

	wReaped, wSkipped := ReconcileOrphanWorkspaces(liveSessions, liveSpecTasks, grace, req.DryRun)
	resp.WorkspacesReaped = wReaped
	resp.WorkspacesSkipped = wSkipped

	// Reap file-copy per-session docker-data dirs for dead sessions. The zvol
	// reaper above only covers ZFS hosts; on file-copy hosts (ZFS unavailable)
	// the inner docker storage lives in these dirs, and nothing durable reaped
	// them before — they leaked indefinitely.
	fReaped, fSkipped := ReconcileOrphanFileCopyDirs(liveSessions, grace, req.DryRun)
	resp.FileCopyDirsReaped = fReaped
	resp.FileCopyDirsSkipped = fSkipped

	// Stopped containers and their docker-data volumes of dead sessions.
	resp.ContainersReaped, resp.VolumesReaped = dm.reconcileOrphanDockerResources(ctx, liveSessions, dbLiveSessions, grace, req.DryRun)

	// Instance disks of dead sessions, after their containers are gone.
	resp.InstanceDisksReaped, resp.InstanceDisksSkipped = ReconcileOrphanInstanceDisks(ctx, liveSessions, grace, req.DryRun)

	if req.BotHomesAuthoritative {
		liveHomes := make(map[string]bool, len(req.LiveBotHomes))
		for _, key := range req.LiveBotHomes {
			liveHomes[key] = true
		}
		retention := DefaultBotHomeRetention
		if req.BotHomeRetentionSeconds > 0 {
			retention = time.Duration(req.BotHomeRetentionSeconds) * time.Second
		}
		resp.BotHomesReaped, resp.BotHomesSkipped = ReconcileOrphanBotHomes(liveHomes, dm.botHomeInUseChecker(ctx), dm.reserveBotHome, grace, retention, req.DryRun, time.Now())
	}

	if !req.DryRun {
		// Prune golden snapshots the flatten just absorbed plus any other stale
		// no-clone snapshots (>7d). Frees the old generations the dead session
		// roots used to pin. Safe: never touches snapshots with live clones.
		GCStaleSnapshots()

		// Ignore measurement errors → 0. Pool free can also move for unrelated
		// reasons; clamp to a non-negative delta.
		if after, err := poolFreeBytes(); err == nil {
			if delta := after - before; delta > 0 {
				resp.BytesFreed = delta
			}
		}
	}

	log.Info().
		Bool("dry_run", req.DryRun).
		Dur("grace", grace).
		Int("live_sessions", len(liveSessions)).
		Int("live_spec_tasks", len(liveSpecTasks)).
		Int("zvols_reaped", len(resp.ZvolsReaped)).
		Int("zvols_skipped", len(resp.ZvolsSkipped)).
		Int("workspaces_reaped", len(resp.WorkspacesReaped)).
		Int("workspaces_skipped", len(resp.WorkspacesSkipped)).
		Int("filecopy_dirs_reaped", len(resp.FileCopyDirsReaped)).
		Int("filecopy_dirs_skipped", len(resp.FileCopyDirsSkipped)).
		Int("instance_disks_reaped", len(resp.InstanceDisksReaped)).
		Int("instance_disks_skipped", len(resp.InstanceDisksSkipped)).
		Int("goldens_flattened", len(resp.GoldensFlattened)).
		Int64("bytes_freed", resp.BytesFreed).
		Msg("GC_RECONCILE completed")

	return resp
}

// GetDevContainer returns the status of a dev container
func (dm *DevContainerManager) GetDevContainer(ctx context.Context, sessionID string) (*DevContainerResponse, error) {
	dm.mu.RLock()
	dc, exists := dm.containers[sessionID]
	dm.mu.RUnlock()

	if !exists {
		return nil, fmt.Errorf("dev container not found for session: %s", sessionID)
	}

	// Since the proxy calls GetDevContainer on every request, refreshing the
	// status and IP here keeps routing correct without any retry logic.
	status, ipAddress, vcpus, memoryMB := dm.inspectContainerState(ctx, dc)

	return &DevContainerResponse{
		SessionID:     dc.SessionID,
		ContainerID:   dc.ContainerID,
		ContainerName: dc.ContainerName,
		Status:        status,
		IPAddress:     ipAddress,
		ContainerType: dc.ContainerType,
		VCPUs:         vcpus,
		MemoryMB:      memoryMB,
	}, nil
}

// UpdateDevContainerResources changes cgroup CPU and memory limits without
// recreating the container. Memory reductions are refused while current usage
// is above 90% of the requested limit to avoid an immediate OOM kill.
func (dm *DevContainerManager) UpdateDevContainerResources(ctx context.Context, sessionID string, req *UpdateDevContainerResourcesRequest) (*DevContainerResourcesResponse, error) {
	dm.mu.RLock()
	dc, exists := dm.containers[sessionID]
	dm.mu.RUnlock()
	if !exists {
		return nil, fmt.Errorf("dev container not found for session: %s", sessionID)
	}

	dockerClient, err := dm.getDockerClient(dc.DockerSocket)
	if err != nil {
		return nil, fmt.Errorf("failed to create Docker client: %w", err)
	}
	defer dockerClient.Close()

	inspect, err := dockerClient.ContainerInspect(ctx, dc.ContainerID)
	if err != nil {
		return nil, fmt.Errorf("failed to inspect container: %w", err)
	}
	requestedNanoCPUs, requestedMemory, requestedMemorySwap := sandboxResourceLimits(req.VCPUs, req.MemoryMB)
	if requestedMemory == 0 {
		requestedMemorySwap = -1
	}
	if requestedMemory > 0 && inspect.HostConfig != nil && (inspect.HostConfig.Memory == 0 || requestedMemory < inspect.HostConfig.Memory) {
		statsResp, statsErr := dockerClient.ContainerStatsOneShot(ctx, dc.ContainerID)
		if statsErr != nil {
			return nil, fmt.Errorf("failed to read memory usage before resize: %w", statsErr)
		}
		defer statsResp.Body.Close()
		var stats dockertypes.Stats
		if err := json.NewDecoder(statsResp.Body).Decode(&stats); err != nil {
			return nil, fmt.Errorf("failed to decode memory usage before resize: %w", err)
		}
		if stats.MemoryStats.Usage > uint64(requestedMemory*9/10) {
			return nil, fmt.Errorf("cannot reduce memory to %d MB while the container is using %d MB", req.MemoryMB, stats.MemoryStats.Usage/(1024*1024))
		}
	}

	_, err = dockerClient.ContainerUpdate(ctx, dc.ContainerID, container.UpdateConfig{
		Resources: container.Resources{
			NanoCPUs:   requestedNanoCPUs,
			Memory:     requestedMemory,
			MemorySwap: requestedMemorySwap,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to update container resources: %w", err)
	}

	updated, err := dockerClient.ContainerInspect(ctx, dc.ContainerID)
	if err != nil {
		return nil, fmt.Errorf("resources updated but verification failed: %w", err)
	}
	return &DevContainerResourcesResponse{
		SessionID: sessionID,
		VCPUs:     int(updated.HostConfig.NanoCPUs / 1_000_000_000),
		MemoryMB:  int(updated.HostConfig.Memory / (1024 * 1024)),
	}, nil
}

// ListDevContainers returns all tracked dev containers with a status refreshed
// from Docker.
//
// The cached `dc.Status` is only written when hydra itself stops a container
// (StopDevContainer) or lazily by GetDevContainer. A container whose entrypoint
// exits on its own — a workspace-setup FATAL, an OOM kill, a crashed compositor —
// leaves the cached value at "running" indefinitely. The control plane treats
// this list as its live-set when reconciling session status, so a stale
// "running" here resurrects dead sessions and the UI shows a green "Sandbox
// running" dot for a container that exited hours ago.
//
// One ContainerInspect per tracked container is local to the sandbox host and
// cheap relative to the RevDial round-trip that carries the response.
func (dm *DevContainerManager) ListDevContainers(ctx context.Context) *ListDevContainersResponse {
	dm.mu.RLock()
	tracked := make([]*DevContainer, 0, len(dm.containers))
	for _, dc := range dm.containers {
		tracked = append(tracked, dc)
	}
	dm.mu.RUnlock()

	containers := make([]DevContainerResponse, 0, len(tracked))
	for _, dc := range tracked {
		status, ip, _, _ := dm.inspectContainerState(ctx, dc)
		containers = append(containers, DevContainerResponse{
			SessionID:     dc.SessionID,
			ContainerID:   dc.ContainerID,
			ContainerName: dc.ContainerName,
			Status:        status,
			IPAddress:     ip,
			ContainerType: dc.ContainerType,
			IsGoldenBuild: dc.IsGoldenBuild,
		})
	}

	return &ListDevContainersResponse{
		Containers: containers,
	}
}

// inspectContainerState refreshes a tracked container's status and IP from
// Docker and writes them back to the cached entry, also returning its current
// cgroup limits. If Docker can't be reached or the container has been removed
// the container is reported stopped — a container we cannot confirm is running
// must never be advertised as running, because the control plane uses this to
// decide whether a session is alive.
//
// The IP is refreshed because it can change across a container restart, and a
// stale cached IP causes "no route to host" 502s on the proxy path.
func (dm *DevContainerManager) inspectContainerState(ctx context.Context, dc *DevContainer) (status DevContainerStatus, ipAddress string, vcpus int, memoryMB int) {
	// Default to stopped and only upgrade on a successful inspect that reports
	// the container running. The write-back below therefore also clears a stale
	// cached "running" when Docker is unreachable, so a caller reading dc.Status
	// directly can't be handed a status we failed to confirm.
	status = DevContainerStatusStopped
	ip := ""

	if dockerClient, err := dm.getDockerClient(dc.DockerSocket); err == nil {
		defer dockerClient.Close()

		if inspect, err := dockerClient.ContainerInspect(ctx, dc.ContainerID); err == nil {
			if inspect.State.Running {
				status = DevContainerStatusRunning
			}
			for _, network := range inspect.NetworkSettings.Networks {
				if network.IPAddress != "" {
					ip = network.IPAddress
					break
				}
			}
			if ip == "" {
				ip = inspect.NetworkSettings.IPAddress
			}
			if inspect.HostConfig != nil {
				vcpus = int(inspect.HostConfig.NanoCPUs / 1_000_000_000)
				memoryMB = int(inspect.HostConfig.Memory / (1024 * 1024))
			}
		}
	}

	dm.mu.Lock()
	dc.Status = status
	if ip != "" {
		dc.IPAddress = ip
	}
	ipAddress = dc.IPAddress
	dm.mu.Unlock()

	return status, ipAddress, vcpus, memoryMB
}

// FindDevContainerBySessionID finds a dev container by session ID
// Returns nil if not found (does not return error for not found)
func (dm *DevContainerManager) FindDevContainerBySessionID(sessionID string) *DevContainer {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	return dm.containers[sessionID]
}

// RecoverDevContainersFromDocker recovers dev container state from running Docker containers
// This is called on Hydra startup to recover state after restarts
func (dm *DevContainerManager) RecoverDevContainersFromDocker(ctx context.Context, dockerSocket string) error {
	dockerClient, err := dm.getDockerClient(dockerSocket)
	if err != nil {
		return fmt.Errorf("failed to create Docker client: %w", err)
	}
	defer dockerClient.Close()

	// List all running containers
	containers, err := dockerClient.ContainerList(ctx, container.ListOptions{All: false})
	if err != nil {
		return fmt.Errorf("failed to list containers: %w", err)
	}

	recoveredCount := 0
	for _, c := range containers {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}

		// Prefer the helix.session_id label — it carries the exact session id
		// and covers BOTH spec-task (ses_*) and sandbox-API (sbx_*) containers.
		// The latter (web-service hosting) were previously orphaned on restart
		// because the name-based fallback below only matches "*-external-*".
		sessionID := c.Labels[containerSessionIDLabel]
		if sessionID == "" {
			// Legacy fallback for containers created before the label existed:
			// names like "ubuntu-external-<suffix>" → "ses_<suffix>".
			for _, n := range c.Names {
				n = strings.TrimPrefix(n, "/")
				if parts := strings.Split(n, "-external-"); len(parts) == 2 {
					sessionID = "ses_" + parts[1]
					name = n
					break
				}
			}
		}
		if sessionID == "" {
			continue // not a Helix dev container
		}

		// Close the pre-upgrade egress bypass. Persistent web-service containers
		// carry RestartPolicy=unless-stopped, so dockerd restores them RUNNING on
		// the legacy bridge after any restart — a lifecycle event that never
		// calls CreateDevContainer, so the network migration there never fires and
		// they keep unrestricted egress to Postgres/control-plane forever. Migrate
		// them here, live and non-destructively (connect+disconnect preserves the
		// writable layer, unlike force-recreate). Only persistent containers are
		// auto-restored like this; transient desktop sessions are left untouched
		// to avoid disrupting a live stream. Failures are non-fatal.
		migrated := false
		if _, onIsolated := c.NetworkSettings.Networks[SandboxNetworkName]; !onIsolated && c.Labels[containerPersistentLabel] == "true" {
			var legacyNets []string
			for netName := range c.NetworkSettings.Networks {
				legacyNets = append(legacyNets, netName)
			}
			if err := dm.migrateContainerToIsolatedNetwork(ctx, dockerClient, c.ID, legacyNets); err != nil {
				log.Warn().Err(err).
					Str("session_id", sessionID).
					Str("container_id", shortID(c.ID)).
					Msg("Failed to migrate legacy persistent container onto isolated network; left on legacy bridge")
			} else {
				migrated = true
				log.Info().
					Str("session_id", sessionID).
					Str("container_id", c.ID[:12]).
					Msg("Migrated legacy persistent container onto isolated sandbox network")
			}
		}

		// Get container IP (fresh from this list — survives container restarts).
		// After a migration the summary's networks are stale, so re-inspect.
		ipAddress := ""
		networks := c.NetworkSettings.Networks
		if migrated {
			if inspected, ierr := dockerClient.ContainerInspect(ctx, c.ID); ierr == nil {
				networks = inspected.NetworkSettings.Networks
			}
		}
		for _, net := range networks {
			ipAddress = net.IPAddress
			break
		}

		cacheKind := cacheKindFromMounts(c.Mounts)
		if labeledKind := goldenCacheKind(c.Labels[containerCacheKindLabel]); validGoldenCacheKind(labeledKind) {
			cacheKind = labeledKind
		} else if cacheKind == dockerGoldenCache {
			if inspected, ierr := dockerClient.ContainerInspect(ctx, c.ID); ierr == nil {
				cacheKind = cacheKindFromContainer(inspected)
			} else {
				log.Warn().Err(ierr).
					Str("session_id", sessionID).
					Str("container_id", c.ID[:12]).
					Msg("Could not inspect unlabeled container engine; using legacy Docker storage identity")
			}
		}

		dm.adoptRecoveredContainer(&DevContainer{
			SessionID:       sessionID,
			ContainerID:     c.ID,
			ContainerName:   name,
			Status:          DevContainerStatusRunning,
			IPAddress:       ipAddress,
			ContainerType:   containerTypeForName(name),
			CreatedAt:       time.Unix(c.Created, 0),
			DockerSocket:    dockerSocket,
			goldenCacheKind: cacheKind,
		}, c.Labels)

		recoveredCount++
	}

	if recoveredCount > 0 {
		log.Info().Int("count", recoveredCount).Msg("Recovered dev containers from Docker")
	}

	return nil
}

// adoptRecoveredContainer tracks a dev container found running in Docker after
// a Hydra restart. A golden build gets its result monitor back, so a build
// that survived the restart is still detected, promoted and reported.
func (dm *DevContainerManager) adoptRecoveredContainer(dc *DevContainer, labels map[string]string) {
	// Containers created before cache-kind labels used docker-data-* for both
	// rootful Docker and rootless Podman, so the legacy default is Docker.
	if !validGoldenCacheKind(dc.goldenCacheKind) {
		dc.goldenCacheKind = cacheKindFromLabels(labels)
	}
	if labels[containerGoldenBuildLabel] == "true" {
		dc.IsGoldenBuild = true
		dc.ProjectID = labels[containerProjectIDLabel]
		dc.goldenCacheKind = goldenCacheKind(labels[containerGoldenCacheKindLabel])
		if !validGoldenCacheKind(dc.goldenCacheKind) {
			dc.goldenCacheKind = dockerGoldenCache
		}
		deadline, err := time.Parse(time.RFC3339, labels[containerGoldenDeadlineLabel])
		if err != nil {
			log.Warn().Err(err).Str("session_id", dc.SessionID).
				Msg("Recovered golden build has no valid deadline label, using the default timeout from its creation")
			deadline = dc.CreatedAt.Add(types.GoldenBuildTimeout)
		}
		dc.GoldenBuildDeadline = deadline
	}

	dm.mu.Lock()
	dm.containers[dc.SessionID] = dc
	dm.mu.Unlock()

	// Start streaming logs for recovered container
	go dm.streamContainerLogs(context.Background(), dc.ContainerID, dc.ContainerName, dc.DockerSocket)

	log.Info().
		Str("session_id", dc.SessionID).
		Str("container_id", shortID(dc.ContainerID)).
		Str("container_name", dc.ContainerName).
		Bool("golden_build", dc.IsGoldenBuild).
		Msg("Recovered dev container from Docker")

	if dc.IsGoldenBuild {
		log.Info().
			Str("session_id", dc.SessionID).
			Str("project_id", dc.ProjectID).
			Time("deadline", dc.GoldenBuildDeadline).
			Msg("Resuming golden build monitor for recovered container")
		go dm.monitorGoldenBuild(dc)
	}
}

// shortID returns the 12-character prefix Docker uses for container IDs.
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// containerTypeForName infers a DevContainerType from a container name for
// recovery. Sandbox-API containers (sbx-*) are treated as headless; only the
// container id/IP matter for proxy/exec, so this is best-effort.
func containerTypeForName(name string) DevContainerType {
	switch {
	case strings.HasPrefix(name, "ubuntu"):
		return DevContainerTypeUbuntu
	case strings.HasPrefix(name, "sway"):
		return DevContainerTypeSway
	default:
		return DevContainerTypeHeadless
	}
}

// getDesktopVersion reads the version file for the given container type.
// Version files are mounted at /opt/images/ (e.g., helix-sway.version, helix-ubuntu.version).
func getDesktopVersion(containerType DevContainerType) string {
	var versionFile string
	switch containerType {
	case DevContainerTypeSway:
		versionFile = "/opt/images/helix-sway.version"
	case DevContainerTypeUbuntu:
		versionFile = "/opt/images/helix-ubuntu.version"
	default:
		return ""
	}

	version, err := os.ReadFile(versionFile)
	if err != nil {
		log.Debug().Err(err).Str("file", versionFile).Msg("Could not read desktop version file")
		return ""
	}

	return strings.TrimSpace(string(version))
}

// getRenderNode returns the first available render node or "SOFTWARE" if none.
func getRenderNode() string {
	// Check for DRI render nodes
	matches, err := filepath.Glob("/dev/dri/renderD*")
	if err == nil && len(matches) > 0 {
		return matches[0]
	}
	return "SOFTWARE"
}

// streamContainerLogs tails a container's logs and writes them to stdout with a prefix.
// This aggregates inner desktop container logs to the outer sandbox's stdout,
// allowing administrators to see all logs (including GStreamer errors) with:
//
//	docker compose logs sandbox
//
// The goroutine runs until the container stops or the context is cancelled.
func (dm *DevContainerManager) streamContainerLogs(ctx context.Context, containerID, containerName, dockerSocket string) {
	// Create a new Docker client for log streaming (long-lived connection)
	dockerClient, err := dm.getDockerClient(dockerSocket)
	if err != nil {
		log.Error().Err(err).Str("container", containerName).Msg("Failed to create Docker client for log streaming")
		return
	}
	defer dockerClient.Close()

	// Create a prefix for log lines, e.g., "[DESKTOP ubuntu-external-ses_01abc]"
	// Truncate container name if too long to keep logs readable
	shortName := containerName
	if len(shortName) > 40 {
		shortName = shortName[:40]
	}
	prefix := fmt.Sprintf("[DESKTOP %s] ", shortName)

	// Follow logs from the beginning (to catch startup errors) with follow=true
	options := container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     true,
		Timestamps: false, // Container logs already have timestamps
		Since:      "",    // From the beginning
	}

	logReader, err := dockerClient.ContainerLogs(ctx, containerID, options)
	if err != nil {
		log.Error().Err(err).Str("container", containerName).Msg("Failed to start container log streaming")
		return
	}
	defer logReader.Close()

	log.Info().Str("container", containerName).Msg("Started streaming container logs to sandbox stdout")

	// Docker multiplexes stdout/stderr in its log stream with an 8-byte header per frame.
	// Use stdcopy.StdCopy to demultiplex into a pipe, then read lines with bufio.Scanner.
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		// Demultiplex both stdout and stderr into the same pipe (we prefix all lines the same)
		stdcopy.StdCopy(pw, pw, logReader)
	}()

	// Read lines and print with prefix. Also feed the in-memory ring buffer
	// (if configured) so the admin /logs WS endpoint can replay history and
	// live-tail.
	scanner := bufio.NewScanner(pr)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		formatted := fmt.Sprintf("%s%s", prefix, line)
		fmt.Println(formatted)
		if dm.logBuffer != nil {
			dm.logBuffer.Write(formatted)
		}
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		log.Debug().Err(err).Str("container", containerName).Msg("Container log streaming ended")
	}

	log.Debug().Str("container", containerName).Msg("Stopped streaming container logs")
}

// GetRegistryHost returns the shared registry address used by Hydra itself to
// recover a missing desktop image. The address is deliberately not exposed to
// session containers.
func GetRegistryHost() string {
	cmd := exec.Command("docker", "-H", "unix:///var/run/docker.sock",
		"inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}",
		SharedRegistryContainerName)
	output, err := cmd.Output()
	if err != nil {
		log.Debug().Err(err).Msg("Registry container not found or not running")
		return ""
	}

	ip := strings.TrimSpace(string(output))
	if ip == "" {
		log.Debug().Msg("Registry container has no IP address")
		return ""
	}

	return fmt.Sprintf("%s:%s", ip, SharedRegistryPort)
}

// goldenBuildPollInterval is how often monitorGoldenBuild checks for the result file.
var goldenBuildPollInterval = 5 * time.Second

// goldenBuildTimeout returns how long Hydra waits for a golden build's result.
// The API sends its own deadline so Hydra never kills a build the API is still
// waiting on; older APIs that don't send one get the shared default.
func goldenBuildTimeout(req *CreateDevContainerRequest) time.Duration {
	if req.GoldenBuildTimeoutSeconds > 0 {
		return time.Duration(req.GoldenBuildTimeoutSeconds) * time.Second
	}
	return types.GoldenBuildTimeout
}

// errGoldenBuildTimeout is returned by waitForGoldenBuildResult when the
// deadline passes with no result.
var errGoldenBuildTimeout = errors.New("golden build timed out")

// waitForGoldenBuildResult polls paths (in order) every interval until one is
// readable and non-blank, and returns its contents. It gives up with an error
// once timeout elapses, or as soon as exited reports the build container has
// stopped without writing a result - a dead build must not hold its data until
// the (hours-long) deadline.
func waitForGoldenBuildResult(timeout, interval time.Duration, exited func() (bool, string), paths ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	readResult := func() ([]byte, bool) {
		for _, p := range paths {
			if data, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(data)) != "" {
				return data, true
			}
		}
		return nil, false
	}

	// Poll for the result file. The workspace-setup script writes this after
	// the startup script completes and dockerd is stopped.
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: no result after %s", errGoldenBuildTimeout, timeout)
		case <-ticker.C:
			if data, ok := readResult(); ok {
				return data, nil
			}
			if gone, reason := exited(); gone {
				// It may have written the result just before exiting.
				if data, ok := readResult(); ok {
					return data, nil
				}
				return nil, fmt.Errorf("%s without writing a golden build result", reason)
			}
		}
	}
}

// goldenBuildContainerExited reports whether a golden build's container has
// stopped, and why. Inspect failures other than not-found are treated as
// still running.
func (dm *DevContainerManager) goldenBuildContainerExited(dc *DevContainer) (bool, string) {
	dockerClient, err := dm.getDockerClient(dc.DockerSocket)
	if err != nil {
		return false, ""
	}
	defer dockerClient.Close()
	inspect, err := dockerClient.ContainerInspect(context.Background(), dc.ContainerID)
	if err != nil {
		if client.IsErrNotFound(err) {
			return true, "build container was removed"
		}
		return false, ""
	}
	if inspect.State != nil && !inspect.State.Running && !inspect.State.Restarting {
		return true, fmt.Sprintf("build container exited with code %d", inspect.State.ExitCode)
	}
	return false, ""
}

// monitorGoldenBuild watches a golden build container for the result signal file.
// When helix-workspace-setup.sh (golden build mode) finishes the startup script,
// it writes .golden-build-result and stops the container engine. Hydra detects
// the file, promotes the container cache if successful, and stops the container
// via DeleteDevContainer.
func (dm *DevContainerManager) monitorGoldenBuild(dc *DevContainer) {
	buildStart := dc.CreatedAt
	timeout := time.Until(dc.GoldenBuildDeadline)
	log.Info().
		Str("session_id", dc.SessionID).
		Str("project_id", dc.ProjectID).
		Str("container_id", dc.ContainerID).
		Dur("timeout", timeout).
		Msg("Monitoring golden build container")

	cacheKind := dc.goldenCacheKind
	if !validGoldenCacheKind(cacheKind) {
		cacheKind = dockerGoldenCache
	}
	dockerDataVolume := containerDataVolumeName(dc.SessionID, cacheKind)

	// Check the ZFS and file-copy locations for the selected cache kind.
	zvolResultFile := filepath.Join(sessionZvolMountPathForKind(dc.SessionID, cacheKind), ".golden-build-result")
	fileCopyResultFile := filepath.Join(sessionsBaseDir, dockerDataVolume, string(cacheKind), ".golden-build-result")

	exited := func() (bool, string) { return dm.goldenBuildContainerExited(dc) }
	resultData, err := waitForGoldenBuildResult(timeout, goldenBuildPollInterval, exited, zvolResultFile, fileCopyResultFile)
	if err != nil {
		log.Error().Err(err).
			Str("session_id", dc.SessionID).
			Str("project_id", dc.ProjectID).
			Dur("build_duration", time.Since(buildStart)).
			Time("deadline", dc.GoldenBuildDeadline).
			Msg("Golden build: no result file")
		// Stop the container via the clean API, then drop its half-built data
		dm.DeleteDevContainer(context.Background(), dc.SessionID)
		discardGoldenBuildData(dc.SessionID, cacheKind)
		exitCode := "exited"
		if errors.Is(err, errGoldenBuildTimeout) {
			exitCode = "timeout"
		}
		// Store the result so the API can query it
		dm.storeGoldenBuildResult(dc.ProjectID, dc.SessionID, false, exitCode, err.Error(), 0)
		return
	}

	buildDuration := time.Since(buildStart)
	// Read before promotion: the zvol is renamed and unmounted by it.
	var buildKitStats *GoldenBuildKitStats
	if cacheKind == dockerGoldenCache {
		buildKitStats = readGoldenBuildKitStats(filepath.Dir(zvolResultFile), filepath.Dir(fileCopyResultFile))
	}
	res := dm.completeGoldenBuild(dc, strings.TrimSpace(string(resultData)), buildDuration)

	// Stop and clean up the container via the standard API.
	// DeleteDevContainer handles: ContainerStop, ContainerRemove, VolumeRemove,
	// and skips session Docker dir cleanup for golden builds.
	dm.DeleteDevContainer(context.Background(), dc.SessionID)

	// Structured summary log for golden build history tracking
	addGoldenBuildKitStats(log.Info(), buildKitStats).
		Str("session_id", dc.SessionID).
		Str("project_id", dc.ProjectID).
		Bool("succeeded", res.Success).
		Str("exit_code", res.ExitCode).
		Str("error", res.Error).
		Dur("build_duration", buildDuration).
		Int64("cache_size_bytes", res.CacheSizeBytes).
		Msg("GOLDEN_BUILD_SUMMARY")
}

// completeGoldenBuild promotes (or discards) a finished golden build's Docker
// data and stores the outcome for the API. result is the script's exit code
// from the result file. A build whose script succeeded but whose promotion
// failed is recorded as failed: the cache was not refreshed.
func (dm *DevContainerManager) completeGoldenBuild(dc *DevContainer, result string, buildDuration time.Duration) *GoldenBuildResult {
	cacheKind := dc.goldenCacheKind
	if !validGoldenCacheKind(cacheKind) {
		cacheKind = dockerGoldenCache
	}
	dockerDataVolume := containerDataVolumeName(dc.SessionID, cacheKind)
	buildSucceeded := result == "0"
	var cacheSizeBytes int64
	var buildErr string
	log.Info().
		Str("session_id", dc.SessionID).
		Str("project_id", dc.ProjectID).
		Str("result", result).
		Dur("build_duration", buildDuration).
		Msg("Golden build result file detected")

	if buildSucceeded {
		log.Info().
			Str("session_id", dc.SessionID).
			Str("project_id", dc.ProjectID).
			Msg("Golden build completed successfully, promoting container cache")

		var promoteErr error
		if ZFSAvailable() && zfsDatasetExists(sessionZvolNameForKind(dc.SessionID, cacheKind)) {
			// Session was on a ZFS zvol — promote via ZFS rename+snapshot (instant)
			promoteErr = promoteSessionToGoldenZvolForKind(dc.ProjectID, dc.SessionID, cacheKind)
		} else if ZFSAvailable() {
			// Session was on file-copy path but ZFS is available.
			// Promote to file-based golden first, then migrate to zvol
			// so subsequent sessions get instant clones.
			promoteErr = promoteSessionToGoldenForKind(dc.ProjectID, dockerDataVolume, dc.SessionID, cacheKind)
			if promoteErr == nil {
				if err := migrateGoldenToZvolForKind(dc.ProjectID, cacheKind); err != nil {
					log.Warn().Err(err).
						Str("project_id", dc.ProjectID).
						Msg("Golden promoted to file dir but failed to migrate to zvol (will retry on next session)")
				}
			}
		} else {
			// No ZFS — file-copy promotion only
			promoteErr = promoteSessionToGoldenForKind(dc.ProjectID, dockerDataVolume, dc.SessionID, cacheKind)
		}
		if promoteErr != nil {
			log.Error().Err(promoteErr).
				Str("project_id", dc.ProjectID).
				Msg("Golden build: failed to promote session data")
			// The script succeeded but the cache wasn't refreshed — that's a failed build.
			buildSucceeded = false
			buildErr = fmt.Sprintf("Golden cache promotion failed: %v", promoteErr)
		} else {
			// Purge container metadata from the golden cache to prevent
			// workspace corruption on new sessions (containers have bind mounts
			// to workspace paths that don't exist in new sessions).
			// (ZFS path handles purge internally in PromoteSessionToGoldenZvol)
			if !ZFSAvailable() || !zfsDatasetExists(goldenZvolNameForKind(dc.ProjectID, cacheKind)) {
				if err := purgeContainersFromGoldenForKind(dc.ProjectID, cacheKind); err != nil {
					log.Warn().Err(err).
						Str("project_id", dc.ProjectID).
						Msg("Golden build: failed to purge containers from golden")
				}
			}
			cacheSizeBytes = getGoldenSizeForKind(dc.ProjectID, cacheKind)
			log.Info().
				Str("project_id", dc.ProjectID).
				Int64("size_bytes", cacheSizeBytes).
				Msg("Golden cache promoted successfully")
		}
	} else {
		log.Warn().
			Str("session_id", dc.SessionID).
			Str("project_id", dc.ProjectID).
			Dur("build_duration", buildDuration).
			Msg("Golden build failed, not promoting")
		discardGoldenBuildData(dc.SessionID, cacheKind)
	}

	// Store the result so the API can query it after the container is gone.
	return dm.storeGoldenBuildResult(dc.ProjectID, dc.SessionID, buildSucceeded, result, buildErr, cacheSizeBytes)
}

// discardGoldenBuildData removes a failed golden build session's container data.
func discardGoldenBuildData(sessionID string, kind goldenCacheKind) {
	if ZFSAvailable() && zfsDatasetExists(sessionZvolNameForKind(sessionID, kind)) {
		_ = cleanupSessionZvolForKind(sessionID, kind)
	} else {
		base := sessionOverlayDir(containerDataVolumeName(sessionID, kind))
		_ = os.RemoveAll(filepath.Join(base, string(kind)))
		_ = os.Remove(base)
	}
}

// storeGoldenBuildResult stores a golden build result for later querying by the API.
func (dm *DevContainerManager) storeGoldenBuildResult(projectID, sessionID string, success bool, exitCode, errMsg string, cacheSizeBytes int64) *GoldenBuildResult {
	res := &GoldenBuildResult{
		ProjectID:      projectID,
		SessionID:      sessionID,
		Success:        success,
		ExitCode:       exitCode,
		Error:          errMsg,
		CacheSizeBytes: cacheSizeBytes,
		Timestamp:      time.Now(),
	}
	dm.goldenBuildResultsMu.Lock()
	defer dm.goldenBuildResultsMu.Unlock()
	dm.goldenBuildResults[projectID] = res
	return res
}

// ContainerBlkioStats contains cumulative blkio write/read bytes for a container.
// Used by the frontend to compute per-container disk write rate during golden builds.
type ContainerBlkioStats struct {
	SessionID  string `json:"session_id"`
	WriteBytes uint64 `json:"write_bytes"`
	ReadBytes  uint64 `json:"read_bytes"`
}

// GetContainerBlkioStats returns cumulative blkio write/read bytes for a container.
// Uses the Docker stats API (cgroup counters), so stats are per-container and
// isolated — concurrent builds don't appear in each other's stats.
func (dm *DevContainerManager) GetContainerBlkioStats(ctx context.Context, sessionID string) (*ContainerBlkioStats, error) {
	dm.mu.RLock()
	dc, exists := dm.containers[sessionID]
	dm.mu.RUnlock()
	if !exists {
		return nil, fmt.Errorf("container not found for session: %s", sessionID)
	}

	dockerClient, err := dm.getDockerClient(dc.DockerSocket)
	if err != nil {
		return nil, fmt.Errorf("failed to create Docker client: %w", err)
	}
	defer dockerClient.Close()

	// One-shot stats (no streaming)
	statsResp, err := dockerClient.ContainerStatsOneShot(ctx, dc.ContainerID)
	if err != nil {
		return nil, fmt.Errorf("failed to get container stats: %w", err)
	}
	defer statsResp.Body.Close()

	var stats dockertypes.Stats
	if err := json.NewDecoder(statsResp.Body).Decode(&stats); err != nil {
		return nil, fmt.Errorf("failed to decode container stats: %w", err)
	}

	// Sum write and read bytes across all block devices.
	// Op is titlecase ("Write"/"Read") on cgroup v1, lowercase ("write"/"read") on cgroup v2.
	var writeBytes, readBytes uint64
	for _, entry := range stats.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(entry.Op) {
		case "write":
			writeBytes += entry.Value
		case "read":
			readBytes += entry.Value
		}
	}

	return &ContainerBlkioStats{
		SessionID:  sessionID,
		WriteBytes: writeBytes,
		ReadBytes:  readBytes,
	}, nil
}

// GetGoldenCopyProgress returns the current golden cache copy progress for a project.
// Returns nil if no copy is in progress.
func (dm *DevContainerManager) GetGoldenCopyProgress(projectID string) *GoldenCopyProgress {
	dm.goldenCopyProgressMu.RLock()
	defer dm.goldenCopyProgressMu.RUnlock()
	return dm.goldenCopyProgress[projectID]
}

// setGoldenCopyProgress updates the golden cache copy progress for a project.
func (dm *DevContainerManager) setGoldenCopyProgress(projectID string, copied, total int64, done bool) {
	dm.goldenCopyProgressMu.Lock()
	defer dm.goldenCopyProgressMu.Unlock()
	if done {
		delete(dm.goldenCopyProgress, projectID)
	} else {
		dm.goldenCopyProgress[projectID] = &GoldenCopyProgress{
			ProjectID:   projectID,
			CopiedBytes: copied,
			TotalBytes:  total,
		}
	}
}

// GetGoldenBuildResult returns the latest golden build result for a project.
// Returns nil if no result is available.
func (dm *DevContainerManager) GetGoldenBuildResult(projectID string) *GoldenBuildResult {
	dm.goldenBuildResultsMu.RLock()
	defer dm.goldenBuildResultsMu.RUnlock()
	return dm.goldenBuildResults[projectID]
}
