package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// hydraProvisionClient is the subset of *hydra.RevDialClient that the
// controller calls during provision()/Delete(). Extracted so tests can swap
// in a fake without standing up a RevDial connection.
type hydraProvisionClient interface {
	Ready(ctx context.Context) error
	CreateDevContainer(ctx context.Context, req *hydra.CreateDevContainerRequest) (*hydra.DevContainerResponse, error)
	ListDevContainers(ctx context.Context) (*hydra.ListDevContainersResponse, error)
	DeleteDevContainer(ctx context.Context, sessionID string) (*hydra.DevContainerResponse, error)
	ForgetSandboxOps(ctx context.Context, sessionID string) error
}

// DefaultDisplayWidth/Height/FPS are applied when the request doesn't override.
const (
	DefaultDisplayWidth  = 1920
	DefaultDisplayHeight = 1080
	DefaultDisplayFPS    = 30
)

type resourcePreset struct {
	VCPUs    int
	MemoryMB int
}

// Kept in step with types.SpecTaskSandboxPresets so a size offered on one
// surface is not refused on the other. The sandboxes API's own default is
// deliberately unchanged (the first rung): size here is an explicit user choice
// at create time, not a default silently applied to work the user did not size.
var allowedResourcePresets = []resourcePreset{
	{VCPUs: 1, MemoryMB: 2048},
	{VCPUs: 4, MemoryMB: 8192},
	{VCPUs: 8, MemoryMB: 16384},
	{VCPUs: 12, MemoryMB: 24576},
	{VCPUs: 16, MemoryMB: 32768},
	{VCPUs: 32, MemoryMB: 65536},
}

func resolveSandboxResources(req *types.CreateSandboxRequest) (int, int, error) {
	vcpus := req.VCPUs
	memoryMB := req.MemoryMB
	if vcpus == 0 && memoryMB == 0 {
		return allowedResourcePresets[0].VCPUs, allowedResourcePresets[0].MemoryMB, nil
	}
	for _, preset := range allowedResourcePresets {
		if vcpus == preset.VCPUs && memoryMB == preset.MemoryMB {
			return vcpus, memoryMB, nil
		}
	}
	choices := make([]string, 0, len(allowedResourcePresets))
	for _, preset := range allowedResourcePresets {
		choices = append(choices, fmt.Sprintf("%d CPU / %dGB RAM", preset.VCPUs, preset.MemoryMB/1024))
	}
	return 0, 0, fmt.Errorf("invalid sandbox resources: choose one of %s", strings.Join(choices, ", "))
}

// provision picks a hydra host and asks it to launch the container.
func (c *Controller) provision(ctx context.Context, sandboxID string) {
	provisionCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	sandbox, err := c.store.GetSandbox(provisionCtx, sandboxID)
	if err != nil {
		log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("provision: failed to load sandbox row")
		return
	}

	// Resolve the runtime spec for the row. For rows created with a custom
	// image override the spec is reconstructed from the persisted Image field
	// so re-provisions / restarts still work.
	spec, err := c.specForSandbox(sandbox)
	if err != nil {
		_ = c.store.SetSandboxStatus(provisionCtx, sandboxID, types.SandboxStatusFailed, err.Error())
		return
	}
	spec = c.runtimes.forProject(spec, sandbox.ProjectID)

	// Pick a hydra host. Three rules apply, in order:
	//
	//  1. If the sandbox already has a HostDeviceID stamped from a previous
	//     provision, prefer that host. The persistent volume (and even
	//     ephemeral docker-data for desktop runtimes) lives on its local
	//     disk; scheduling onto a different host would silently lose all
	//     of it. We do this for non-persistent sandboxes too — sticky
	//     placement is cheap and reduces user surprise on restart.
	//
	//  2. If the previously-bound host is offline AND the sandbox is
	//     persistent, fail loudly rather than silently moving — the user's
	//     data is on that other machine. They'll need the host back, or
	//     to delete-and-recreate accepting data loss.
	//
	//  3. Only when no prior host is set do we pick a fresh one
	//     (heartbeat-matched for desktop, any-online for headless).
	host, hostErr := c.pickHostForSandbox(provisionCtx, sandbox, spec)
	if hostErr != nil {
		_ = c.store.SetSandboxStatus(provisionCtx, sandboxID, types.SandboxStatusFailed, hostErr.Error())
		return
	}

	// Final image: heartbeat-versioned for desktop, fixed for headless/custom.
	skipValidation := spec.VersionKey == ""
	image := spec.Image
	entrypoint := spec.Entrypoint
	cmd := spec.Cmd
	if spec.VersionKey != "" {
		imageName := "helix-" + spec.VersionKey
		image, err = resolveImage(host, imageName, spec.VersionKey)
		if err != nil {
			_ = c.store.SetSandboxStatus(provisionCtx, sandboxID, types.SandboxStatusFailed, err.Error())
			return
		}
	}

	envMap := creatorEnv(sandbox.Env)
	envMap["HELIX_DISABLE_AGENT"] = "1"
	// Web-service sandboxes host a docker-compose app, not a GUI — skip booting
	// GNOME + the video-streaming stack (desktop-bridge, settings-sync). Only
	// dockerd (via cont-init) and the app run. Other sandbox-API runtimes still
	// get the desktop if they use a desktop runtime.
	if sandbox.Purpose == types.SandboxPurposeWebService {
		envMap["HELIX_DISABLE_DESKTOP"] = "1"
	}
	envMap["HELIX_SANDBOX_ID"] = sandbox.ID
	envMap["HELIX_SESSION_ID"] = sandbox.ID
	envMap["HELIX_USER_ID"] = sandbox.Owner
	envMap["HELIX_ORGANIZATION_ID"] = sandbox.OrganizationID

	// Desktop runtimes need the same suite of env vars that spec-task
	// desktops use so the GNOME/Sway boot sequence can find its inputs and
	// reach the API for the desktop-bridge / RevDial registration. Without
	// these the gnome-shell startup falls over and the container exits.
	containerType := spec.ContainerType
	if containerType == hydra.DevContainerTypeUbuntu || containerType == hydra.DevContainerTypeSway {
		envMap["HELIX_DESKTOP_TYPE"] = string(containerType)
		envMap["GAMESCOPE_WIDTH"] = fmt.Sprintf("%d", sandbox.DisplayWidth)
		envMap["GAMESCOPE_HEIGHT"] = fmt.Sprintf("%d", sandbox.DisplayHeight)
		envMap["GAMESCOPE_REFRESH"] = fmt.Sprintf("%d", sandbox.DisplayFPS)
		envMap["GOW_REQUIRED_DEVICES"] = "/dev/dri/card*:/dev/dri/renderD*:/dev/uinput:/dev/input/event*:/dev/input/js*:/dev/input/mice"
		envMap["XDG_RUNTIME_DIR"] = "/run/user/1000"
		envMap["UMASK"] = "022"
		envMap["HELIX_API_URL"] = c.helixAPIURL
		envMap["HELIX_API_BASE_URL"] = c.helixAPIURL
		envMap["SWAY_STOP_ON_APP_EXIT"] = "no"
		// startup-app.sh hard-requires WORKSPACE_DIR to exist as a directory
		// inside the container. We point it at /home/retro/work, which is
		// where buildMounts() bind-mounts the per-sandbox workspace.
		envMap["WORKSPACE_DIR"] = "/home/retro/work"
		// NVIDIA passthrough — matches spec-task hydra executor so the GPU
		// is actually visible to the inner compositor.
		envMap["NVIDIA_VISIBLE_DEVICES"] = "all"
		envMap["NVIDIA_DRIVER_CAPABILITIES"] = "compute,utility,video,graphics,display"

		// Mint a sandbox-scoped ephemeral API key. The desktop-bridge needs
		// it (as USER_API_TOKEN) to register a RevDial connection back to
		// the API, which is how screenshots and the streaming pipeline reach
		// the in-container HTTP server. Revoked on Delete.
		token, tokenErr := c.ensureSandboxAPIToken(provisionCtx, sandbox)
		if tokenErr != nil {
			_ = c.store.SetSandboxStatus(provisionCtx, sandboxID, types.SandboxStatusFailed, fmt.Sprintf("mint sandbox api token: %s", tokenErr))
			return
		}
		for _, kv := range types.DesktopAgentAPIEnvVars(token) {
			if eq := strings.Index(kv, "="); eq > 0 {
				envMap[kv[:eq]] = kv[eq+1:]
			}
		}
	}

	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, fmt.Sprintf("%s=%s", k, v))
	}

	containerName := fmt.Sprintf("sbx-%s", strings.TrimPrefix(sandbox.ID, "sbx_"))

	mounts := c.buildMounts(sandbox, spec)

	createReq := &hydra.CreateDevContainerRequest{
		SessionID:           sandbox.ID,
		MaxSandboxes:        host.MaxSandboxes,
		Image:               image,
		ContainerName:       containerName,
		Hostname:            containerName,
		Env:                 envSlice,
		Mounts:              mounts,
		ContainerType:       spec.ContainerType,
		DisplayWidth:        sandbox.DisplayWidth,
		DisplayHeight:       sandbox.DisplayHeight,
		DisplayFPS:          sandbox.DisplayFPS,
		Network:             "bridge",
		Privileged:          spec.Privileged,
		DesktopRootless:     spec.DesktopRootless,
		UserID:              sandbox.Owner,
		VCPUs:               sandbox.VCPUs,
		MemoryMB:            sandbox.MemoryMB,
		Entrypoint:          entrypoint,
		Cmd:                 cmd,
		SkipImageValidation: skipValidation,
		// Persistent sandboxes (hosted web services) must survive reboots and
		// dockerd restarts: give the dev container a restart policy and exempt
		// it from stopped-container reaping so it self-heals in seconds.
		Persistent: sandbox.Persistent,
	}

	hydraClient := c.newHydraClient(host.ID)
	resp, err := hydraClient.CreateDevContainer(provisionCtx, createReq)
	if err != nil {
		_ = c.store.SetSandboxStatus(provisionCtx, sandboxID, types.SandboxStatusFailed, fmt.Sprintf("hydra create: %s", err))
		return
	}

	// Increment active_sandboxes on the Runner row so the autoscaler
	// sees this user-facing sandbox as load (mirrors what HydraExecutor
	// does for spec-task / agent dev containers). The matching decrement
	// fires in Controller.Delete. If a downstream persist step below
	// fails and we tear down the container, we also decrement there to
	// keep the count balanced.
	devContainerIncremented := false
	if incErr := c.store.IncrementSandboxContainerCount(provisionCtx, host.ID); incErr != nil {
		log.Warn().Err(incErr).Str("sandbox_id", sandboxID).Str("host_device_id", host.ID).
			Msg("Failed to increment active_sandboxes on Runner; autoscaler may underestimate load")
	} else {
		devContainerIncremented = true
	}

	// rollbackOnFailure tears down the container we just provisioned
	// and rolls back the counter increment, used by the two failure
	// branches below (persist host/container ids, persist status).
	rollbackOnFailure := func(stage string) {
		if _, deleteErr := hydraClient.DeleteDevContainer(context.Background(), sandbox.ID); deleteErr != nil {
			log.Warn().Err(deleteErr).Str("sandbox_id", sandboxID).Str("container_id", resp.ContainerID).
				Msgf("failed to clean up provisioned container after %s failure", stage)
			// Don't decrement on a failed cleanup: container may still be running.
			return
		}
		if devContainerIncremented {
			if decErr := c.store.DecrementSandboxContainerCount(context.Background(), host.ID); decErr != nil {
				log.Warn().Err(decErr).Str("sandbox_id", sandboxID).Str("host_device_id", host.ID).
					Msgf("Failed to decrement active_sandboxes after %s rollback", stage)
			}
		}
	}

	if err := c.store.SetSandboxContainer(provisionCtx, sandboxID, host.ID, resp.ContainerID); err != nil {
		log.Warn().Err(err).Str("sandbox_id", sandboxID).Str("container_id", resp.ContainerID).Msg("failed to persist host/container ids; deleting provisioned container")
		rollbackOnFailure("persist")
		return
	}

	status := types.SandboxStatusRunning
	if resp.Status != hydra.DevContainerStatusRunning {
		status = types.SandboxStatusPending
	}
	if err := c.store.SetSandboxStatus(provisionCtx, sandboxID, status, ""); err != nil {
		log.Warn().Err(err).Str("sandbox_id", sandboxID).Str("container_id", resp.ContainerID).Msg("failed to persist sandbox status; deleting provisioned container")
		rollbackOnFailure("status")
	}
}

// creatorEnv returns the environment the sandbox's creator supplied, minus
// every HELIX_* variable: those carry the platform's identity and wiring for
// the container (HELIX_SESSION_ID, HELIX_API_URL, ...), and only the
// provisioner may set them.
func creatorEnv(raw []byte) map[string]string {
	env := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &env)
	}
	if env == nil {
		// JSON `null` unmarshals into a nil map; re-init so writes succeed.
		env = map[string]string{}
	}
	for key := range env {
		if strings.HasPrefix(strings.ToUpper(key), "HELIX_") {
			delete(env, key)
		}
	}
	return env
}

// buildMounts assembles the host-side bind/volume mounts for a sandbox.
//
// All sandboxes get a sandbox-host workspace dir bind-mounted at
// `/home/retro/work` so user-installed binaries / scratch data have a single,
// predictable home. When the sandbox row sets Persistent=true the workspace
// dir lives under `<workspaceDir>/persist/<sandboxID>` and survives across
// restarts and helix-side reaping (we don't rm it on container delete);
// non-persistent sandboxes use `<workspaceDir>/ephem/<sandboxID>` which can
// be cleaned up by GC.
//
// Desktop runtimes additionally get the named volume + per-session helper
// dirs that the spec-task path uses, otherwise the GNOME shell init can't
// find PipeWire/dbus/dockerd state and exits before the desktop comes up.
// Headless runtimes don't need those — `tail -f /dev/null` is enough.
func (c *Controller) buildMounts(sandbox *types.Sandbox, spec *RuntimeSpec) []hydra.MountConfig {
	var mounts []hydra.MountConfig

	// Workspace mount — see func comment. We mount at /home/retro/work
	// (matches spec-task convention) so any tool that already knows that path
	// "just works".
	subdir := "ephem"
	if sandbox.Persistent {
		subdir = "persist"
	}
	workspaceHostDir := filepath.Join(c.workspaceDir, subdir, sandbox.ID)
	mounts = append(mounts, hydra.MountConfig{
		Source:      workspaceHostDir,
		Destination: "/home/retro/work",
		ReadOnly:    false,
	})

	// Web-service durable data mount. Keyed by project (NOT sandbox ID) so the
	// data survives across redeploys and even a rebuild of the single
	// web-service sandbox. The web app writes its database / uploads here via
	// HELIX_WEB_SERVICE_DATA_DIR=/data. This dir is never removed on sandbox
	// delete (see webServiceDataDir / Delete).
	if sandbox.Purpose == types.SandboxPurposeWebService && sandbox.ProjectID != "" {
		mounts = append(mounts, hydra.MountConfig{
			Source:      c.webServiceDataDir(sandbox.ProjectID),
			Destination: "/data",
			ReadOnly:    false,
		})
	}

	// Desktop-only mounts — same as the spec-task hydra executor, minus the
	// Zed-specific paths since HELIX_DISABLE_AGENT=1 keeps the agent stack
	// off. Without the container-engine storage volume the desktop init
	// script errors out and the container exits. Rootless Docker storage lives
	// under the user's home, not /var/lib/docker.
	if spec.ContainerType == hydra.DevContainerTypeUbuntu || spec.ContainerType == hydra.DevContainerTypeSway {
		containerDataDestination := "/var/lib/docker"
		containerDataSource := fmt.Sprintf("docker-data-%s", sandbox.ID)
		if spec.DesktopRootless {
			containerDataDestination = "/home/retro/.local/share/docker"
			containerDataSource = fmt.Sprintf("rootless-docker-data-%s", sandbox.ID)
		}
		mounts = append(mounts,
			hydra.MountConfig{
				Source:      containerDataSource,
				Destination: containerDataDestination,
				Type:        "volume",
			},
			hydra.MountConfig{
				Source:      filepath.Join(c.workspaceDir, "runtime", sandbox.ID, "pipewire"),
				Destination: "/run/user/1000",
				ReadOnly:    false,
			},
			hydra.MountConfig{
				Source:      filepath.Join(c.workspaceDir, "runtime", sandbox.ID, "crash-dumps"),
				Destination: "/tmp/cores",
				ReadOnly:    false,
			},
		)
	}

	return mounts
}

// webServiceDataDir returns the host path of a project's durable web-service
// data dir. Keyed by project ID (not sandbox ID) so it outlives any single
// deploy/sandbox. Deliberately never deleted by sandbox teardown.
func (c *Controller) webServiceDataDir(projectID string) string {
	return filepath.Join(c.workspaceDir, "webservice", projectID, "data")
}

// specForSandbox returns the RuntimeSpec for an existing row. For runtimes
// registered in the registry it returns the registered spec verbatim. For
// rows that were created via a custom-image override (Runtime=="custom") it
// reconstructs an ad-hoc spec from the persisted Image, since the request
// itself is no longer available.
func (c *Controller) specForSandbox(sandbox *types.Sandbox) (*RuntimeSpec, error) {
	name := string(sandbox.Runtime)
	if name == "custom" {
		if sandbox.Image == "" {
			return nil, errors.New("custom runtime row has no image recorded")
		}
		return &RuntimeSpec{
			Name:          "custom",
			Image:         sandbox.Image,
			Entrypoint:    []string{"/bin/sh", "-c"},
			Cmd:           []string{"tail -f /dev/null"},
			ContainerType: hydra.DevContainerTypeHeadless,
		}, nil
	}
	spec, err := c.runtimes.Resolve(&types.CreateSandboxRequest{Runtime: types.SandboxRuntime(name)})
	if err != nil {
		return nil, err
	}
	return spec, nil
}

// HasDisplayCapableHost reports whether any online sandbox host can run a
// streamed desktop. Used to reject desktop runtimes at create time and to
// advertise per-runtime availability, so a CPU-only deployment tells callers
// what it can do instead of failing at placement.
func (c *Controller) HasDisplayCapableHost(ctx context.Context) (bool, error) {
	hosts, err := c.store.ListSandboxInstances(ctx)
	if err != nil {
		return false, fmt.Errorf("list hosts: %w", err)
	}
	for _, h := range hosts {
		if h.Status == "online" && h.CanHostDesktop() && h.AcceptsNewSandboxes() {
			return true, nil
		}
	}
	return false, nil
}

// HostReadyForReplacement reports whether a replacement container for this
// sandbox could actually be placed right now: its pinned host is online, still
// heartbeating, and still advertising the image the sandbox's runtime needs.
// The reason string explains the refusal and is empty when ready.
//
// Callers use this to avoid destroying a container they would then be unable
// to rebuild. A persistent sandbox NEVER relocates — pickHostForSandbox
// refuses, because the data lives on the original host's local disk — so when
// the pinned host cannot take a replacement, deleting the existing container
// strands the data and leaves nothing serving. It fails CLOSED: any error
// looking the host up means "not ready", because "I don't know" must never
// authorise a destructive recreate.
//
// The staleness bound is the same one dispatch uses
// (DefaultSandboxDispatchStaleThreshold, 90s = 3 missed 30s heartbeats), so
// this agrees with FindAvailableSandboxInstance about when a host stops being
// a valid placement target. Note that is tighter than the reaper's 5m
// mark-offline threshold on purpose: between 90s and 5m the row still says
// "online" while the host is already undispatchable, and that gap is exactly
// where a stressed runner gets its healthy containers destroyed.
func (c *Controller) HostReadyForReplacement(ctx context.Context, sandbox *types.Sandbox) (bool, string) {
	if sandbox == nil {
		return false, "no sandbox row"
	}
	if sandbox.HostDeviceID == "" {
		// Never placed, so there is nothing to strand — a fresh placement
		// picks a host through the normal scheduler path.
		return true, ""
	}
	host, err := c.store.GetSandboxInstance(ctx, sandbox.HostDeviceID)
	if err != nil || host == nil {
		return false, fmt.Sprintf("pinned host %s could not be looked up: %v", sandbox.HostDeviceID, err)
	}
	if host.Status != "online" {
		return false, fmt.Sprintf("pinned host %s is %s", host.ID, host.Status)
	}
	if !host.AcceptsNewSandboxes() {
		return false, fmt.Sprintf("pinned host %s has sandbox placement disabled (inference only)", host.ID)
	}
	if age := time.Since(host.LastSeen); age > config.DefaultSandboxDispatchStaleThreshold {
		return false, fmt.Sprintf("pinned host %s last heartbeat %s ago", host.ID, age.Truncate(time.Second))
	}
	spec, err := c.specForSandbox(sandbox)
	if err != nil {
		return false, fmt.Sprintf("runtime %q for %s could not be resolved: %v", sandbox.Runtime, sandbox.ID, err)
	}
	if spec.RequiresDisplay && !host.CanHostDesktop() {
		return false, fmt.Sprintf("pinned host %s cannot host runtime %s (gpu_vendor=%q render_node=%q)",
			host.ID, spec.Name, host.GPUVendor, host.RenderNode)
	}
	if spec.VersionKey != "" && !instanceAdvertisesVersion(host, spec.VersionKey) {
		return false, fmt.Sprintf("pinned host %s no longer advertises the %q image for runtime %s",
			host.ID, spec.VersionKey, spec.Name)
	}
	readyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.newHydraClient(host.ID).Ready(readyCtx); err != nil {
		return false, fmt.Sprintf("pinned host %s Hydra is not ready: %v", host.ID, err)
	}
	return true, ""
}

// instanceAdvertisesVersion mirrors the version-matching logic in
// store.FindAvailableSandboxInstance — it returns true iff the host's
// heartbeat blob lists a non-empty image tag for desktopType. Used when
// re-binding a sandbox to its previously chosen host.
func instanceAdvertisesVersion(instance *types.SandboxInstance, desktopType string) bool {
	if len(instance.DesktopVersions) == 0 {
		return false
	}
	var versions map[string]string
	if err := json.Unmarshal(instance.DesktopVersions, &versions); err != nil {
		return false
	}
	v, ok := versions[desktopType]
	return ok && v != ""
}

// pickHostForSandbox is the host scheduler. See the call site in provision()
// for the placement rules. Returns a non-nil host on success, or a typed
// error describing why no host could be assigned.
//
// The single most important guarantee: when a sandbox already has a
// HostDeviceID and is persistent, this function will NEVER return a different
// host. Doing so would orphan the user's persisted workspace on the original
// host's local disk.
func (c *Controller) pickHostForSandbox(ctx context.Context, sandbox *types.Sandbox, spec *RuntimeSpec) (*types.SandboxInstance, error) {
	// Re-bind to the previously chosen host when one is recorded.
	if sandbox.HostDeviceID != "" {
		prev, err := c.store.GetSandboxInstance(ctx, sandbox.HostDeviceID)
		prevOnline := err == nil && prev != nil && prev.Status == "online"
		if prevOnline && prev.AcceptsNewSandboxes() {
			// Desktop runtimes also need the heartbeat-versioned image;
			// confirm the host still advertises the right version key.
			if spec.VersionKey != "" {
				if !instanceAdvertisesVersion(prev, spec.VersionKey) {
					return nil, fmt.Errorf("sticky host %s no longer advertises image %q for runtime %s; cannot safely re-bind",
						prev.ID, spec.VersionKey, spec.Name)
				}
			}
			return prev, nil
		}
		reason := "is offline"
		if prevOnline {
			// Inference-only host: starting a container there is new
			// placement, so it is refused like an offline host.
			reason = "has sandbox placement disabled (inference only)"
		}
		// For persistent sandboxes the data is on that host's disk, so
		// silently moving would mean data loss. Refuse and tell the user.
		if sandbox.Persistent {
			return nil, fmt.Errorf("sandbox is bound to host %s which %s; refusing to move a persistent sandbox to a different host (data is on the original host)", sandbox.HostDeviceID, reason)
		}
		// Non-persistent: fall through and pick a fresh host. We log it
		// because the user might still notice their /home/retro/work
		// scratch is empty.
		log.Warn().
			Str("sandbox_id", sandbox.ID).
			Str("previous_host", sandbox.HostDeviceID).
			Str("reason", reason).
			Msg("previously bound host is unavailable; rescheduling non-persistent sandbox to a new host")
	}

	// First-time placement (or non-persistent reschedule).
	if spec.VersionKey != "" {
		host, err := c.store.FindAvailableSandboxInstance(ctx, spec.VersionKey, spec.RequiresDisplay)
		if err != nil {
			return nil, fmt.Errorf("find available host: %w", err)
		}
		if host == nil {
			if spec.RequiresDisplay {
				return nil, ErrNoDisplayCapableHost
			}
			return nil, fmt.Errorf("no online sandbox host accepting new sandboxes advertises image for runtime %s (runners marked inference only are excluded)", spec.Name)
		}
		return host, nil
	}
	hosts, err := c.store.ListSandboxInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("list hosts: %w", err)
	}
	sawFull := false
	staleThreshold := time.Now().Add(-config.DefaultSandboxDispatchStaleThreshold)
	for _, h := range hosts {
		// Headless containers run no compositor and no encoder, so any
		// online host will do - including CPU-only and inference
		// accelerator hosts that cannot stream a desktop. It must still
		// heartbeat recently (same bound as FindAvailableSandboxInstance;
		// a just-registered row has not yet reported
		// SANDBOX_PLACEMENT_DISABLED) and accept new sandboxes.
		if h.Status != "online" || !h.LastSeen.After(staleThreshold) || !h.AcceptsNewSandboxes() {
			continue
		}
		if h.AtCapacity() {
			sawFull = true
			continue
		}
		return h, nil
	}
	if sawFull {
		return nil, store.ErrAllSandboxHostsFull
	}
	return nil, errors.New("no available sandbox host with the requested runtime (runners marked inference only are excluded)")
}

// resolveImage looks up the image tag from the host's desktop_versions blob.
func resolveImage(host *types.SandboxInstance, imageName, versionKey string) (string, error) {
	versions := map[string]string{}
	if len(host.DesktopVersions) > 0 {
		if err := json.Unmarshal(host.DesktopVersions, &versions); err != nil {
			return "", fmt.Errorf("parse desktop_versions: %w", err)
		}
	}
	v, ok := versions[versionKey]
	if !ok || v == "" {
		return "", fmt.Errorf("host %q does not advertise %q image version", host.ID, versionKey)
	}
	return imageName + ":" + v, nil
}

// ensureSandboxAPIToken returns an ephemeral API key scoped to the sandbox.
// We re-use the api_keys table's SessionID column as the sandbox handle so the
// existing GORM filters Just Work — sandbox IDs are globally unique and don't
// collide with real session IDs. The token grants the desktop-bridge enough
// auth to register a RevDial connection back to the API; it's revoked when
// the sandbox is deleted. The key never carries the owner's full authority:
// in a project it is confined to the project, and outside one the API auth
// middleware confines it by route to the sandbox's own needs
// (server.desktopKeyRefusal) and git refuses it.
func (c *Controller) ensureSandboxAPIToken(ctx context.Context, sandbox *types.Sandbox) (string, error) {
	existing, err := c.store.GetAPIKey(ctx, &types.ApiKey{
		OrganizationID: sandbox.OrganizationID,
		Owner:          sandbox.Owner,
		OwnerType:      types.OwnerTypeUser,
		SessionID:      sandbox.ID,
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if existing != nil {
		if existing.ProjectID == sandbox.ProjectID {
			return existing.Key, nil
		}
		// Minted with a different project scope (e.g. before keys carried
		// the sandbox's project): replace it rather than hand it out.
		if err := c.store.DeleteAPIKey(ctx, existing.Key); err != nil {
			return "", fmt.Errorf("replace sandbox api key with mismatched project scope: %w", err)
		}
	}

	newKey, err := system.GenerateAPIKey()
	if err != nil {
		return "", err
	}
	created, err := c.store.CreateAPIKey(ctx, &types.ApiKey{
		OrganizationID: sandbox.OrganizationID,
		Owner:          sandbox.Owner,
		OwnerType:      types.OwnerTypeUser,
		Key:            newKey,
		Name:           fmt.Sprintf("Sandbox key - %s", sandbox.ID),
		Type:           types.APIkeytypeAPI,
		SessionID:      sandbox.ID,
		// A sandbox created in a project gets a key confined to that
		// project (enforceKeyProjectScope), so code in the container cannot
		// reach the owner's other projects.
		ProjectID: sandbox.ProjectID,
	})
	if err != nil {
		return "", err
	}
	return created.Key, nil
}

// revokeSandboxAPIToken deletes the ephemeral key minted in
// ensureSandboxAPIToken. Best effort — a leaked key is bounded by the sandbox
// row being gone, but we still try to remove it for hygiene.
func (c *Controller) revokeSandboxAPIToken(ctx context.Context, sandbox *types.Sandbox) {
	existing, err := c.store.GetAPIKey(ctx, &types.ApiKey{
		OrganizationID: sandbox.OrganizationID,
		Owner:          sandbox.Owner,
		OwnerType:      types.OwnerTypeUser,
		SessionID:      sandbox.ID,
	})
	if err != nil || existing == nil {
		return
	}
	if err := c.store.DeleteAPIKey(ctx, existing.Key); err != nil {
		log.Warn().Err(err).Str("sandbox_id", sandbox.ID).Msg("failed to revoke sandbox api token")
	}
}
