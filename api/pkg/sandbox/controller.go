// Package sandbox implements the lifecycle controller behind the Sandboxes API.
//
// A Sandbox is an ephemeral container the user creates via REST. We pick a
// hydra host with the right desktop image, ask it to launch a dev container
// in "no-agent" mode (HELIX_DISABLE_AGENT=1 skips the Zed/Qwen autoboot), and
// remember which host owns the container so subsequent commands can route
// through revdial.
//
// On delete we tear the container down and forget every cached command/log
// record on the hydra side. Nothing about the sandbox survives deletion.
//
// Code is split across files by concern: this file holds the lifecycle
// CRUD (Create/Get/List/Update/Delete + reaper). The provisioning pipeline
// lives in controller_provision.go, billing in controller_billing.go, and
// stopped-sandbox cleanup in controller_cleanup.go.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/helixml/helix/api/pkg/connman"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// ErrNoDisplayCapableHost is returned when a runtime that streams a desktop
// is requested but no online sandbox host has a render node. Only the desktop
// runtime hits this: headless containers run no compositor and no encoder, so
// they place on CPU-only hosts happily. Callers should surface it as a 4xx —
// it is a property of the deployment's hardware, not a transient failure.
var ErrNoDisplayCapableHost = errors.New(
	"this deployment has no sandbox host with a display/render node accepting new sandboxes, so desktop runtimes are unavailable; " +
		"use a headless runtime, add a sandbox host with a GPU, or re-enable placement on a runner marked inference only")

// RecoveryTeardownUnconfirmedError means automatic recovery could not confirm
// that Hydra removed the old container, so the sandbox row remains authoritative.
type RecoveryTeardownUnconfirmedError struct {
	SandboxID string
	Err       error
}

func (e *RecoveryTeardownUnconfirmedError) Error() string {
	return fmt.Sprintf("recovery teardown for sandbox %s was not confirmed: %v", e.SandboxID, e.Err)
}

func (e *RecoveryTeardownUnconfirmedError) Unwrap() error { return e.Err }

// recoverGoroutine turns a panic in a detached goroutine into a logged error
// instead of a process-wide crash (a panic in ANY goroutine kills the whole
// API binary — every sandbox and web service with it). Guard every fire-and-
// forget goroutine with this.
func recoverGoroutine(what string) {
	if r := recover(); r != nil {
		log.Error().
			Interface("panic", r).
			Str("goroutine", what).
			Bytes("stack", debug.Stack()).
			Msg("recovered panic in detached goroutine (would otherwise have crashed the API process)")
	}
}

// Controller orchestrates user-facing sandbox lifecycle on top of hydra.
type Controller struct {
	store        store.Store
	connman      *connman.ConnectionManager
	runtimes     *RuntimeRegistry
	helixAPIURL  string // base URL desktop-bridge / RevDial-from-container should dial back to
	workspaceDir string // sandbox-host path under which per-sandbox dirs live (mounts, persistence)

	// newHydraClient is the factory used by provision()/Delete() to talk to a
	// host's hydra. Defaults to hydra.NewRevDialClient(...); tests inject a
	// fake to capture CreateDevContainer requests.
	newHydraClient func(hostID string) hydraProvisionClient

	// stopDesktop tears down session-backed containers (spec-task desktops and
	// friends), which the external-agent executor owns. Injected via
	// SetDesktopStopper — see controller_session.go.
	stopDesktop DesktopStopper

	// provisionWG tracks in-flight provision goroutines launched by Create().
	// Tests use waitProvisions() to wait for them to settle.
	provisionWG sync.WaitGroup
}

// New builds a new controller. The runtime registry is required — callers
// build it from the server config via NewRuntimeRegistry. helixAPIURL is the
// base URL the in-container desktop-bridge will dial back to (used for the
// `desktop-{sandboxID}` RevDial registration that powers screenshots/streams);
// workspaceDir is the sandbox-host directory under which per-sandbox dirs are
// created (typically `/data/sandboxes`).
func New(s store.Store, cm *connman.ConnectionManager, runtimes *RuntimeRegistry, helixAPIURL, workspaceDir string) *Controller {
	if workspaceDir == "" {
		workspaceDir = "/data/sandboxes"
	}
	c := &Controller{
		store:        s,
		connman:      cm,
		runtimes:     runtimes,
		helixAPIURL:  helixAPIURL,
		workspaceDir: workspaceDir,
	}
	c.newHydraClient = func(hostID string) hydraProvisionClient {
		return hydra.NewRevDialClient(c.connman, fmt.Sprintf("hydra-%s", hostID))
	}
	return c
}

// Create persists a sandbox row and asynchronously schedules the container.
// The returned Sandbox is in status=pending; callers can poll Get() until
// status=running or status=failed.
func (c *Controller) Create(ctx context.Context, orgID, owner string, req *types.CreateSandboxRequest) (*types.Sandbox, error) {
	if orgID == "" {
		return nil, errors.New("organization_id is required")
	}
	if owner == "" {
		return nil, errors.New("owner is required")
	}
	if req == nil {
		req = &types.CreateSandboxRequest{}
	}

	// Resolve the runtime up front so we can reject bad requests synchronously
	// with a 400 instead of failing later in provision().
	spec, err := c.runtimes.Resolve(req)
	if err != nil {
		return nil, err
	}
	vcpus, memoryMB, err := resolveSandboxResources(req)
	if err != nil {
		return nil, err
	}
	settings, err := c.store.GetSystemSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("get system settings: %w", err)
	}
	if err := c.ensureSandboxLimits(ctx, orgID, spec, settings); err != nil {
		return nil, err
	}
	if err := c.ensureSandboxCredits(ctx, orgID, spec, settings, vcpus); err != nil {
		return nil, err
	}
	// Reject desktop runtimes when the fleet has no render-capable host,
	// rather than letting placement fail later with a generic "no available
	// host". Deliberately after the quota and credit checks so those keep
	// precedence — this only adds a rejection, it never masks one.
	if spec.RequiresDisplay {
		hasDisplay, err := c.HasDisplayCapableHost(ctx)
		if err != nil {
			return nil, err
		}
		if !hasDisplay {
			return nil, ErrNoDisplayCapableHost
		}
	}
	// Stamp the row with the resolved runtime name and image so the UI/CLI
	// can show what's actually running, even when the caller used a custom
	// image override.
	resolvedRuntime := types.SandboxRuntime(spec.Name)
	resolvedImage := spec.Image

	envBytes, err := json.Marshal(req.Env)
	if err != nil {
		return nil, fmt.Errorf("marshal env: %w", err)
	}
	tagBytes, err := json.Marshal(req.Tags)
	if err != nil {
		return nil, fmt.Errorf("marshal tags: %w", err)
	}

	// timeout < 0 means "never expire". timeout == 0 falls back to the 1h default.
	timeout := req.TimeoutSeconds
	if timeout == 0 {
		timeout = 3600
	}
	width, height, fps := DefaultDisplayWidth, DefaultDisplayHeight, DefaultDisplayFPS
	if req.DisplayWidth > 0 {
		width = req.DisplayWidth
	}
	if req.DisplayHeight > 0 {
		height = req.DisplayHeight
	}
	if req.DisplayFPS > 0 {
		fps = req.DisplayFPS
	}

	sandbox := &types.Sandbox{
		Name:           types.TruncateRunes(req.Name, types.SandboxNameMaxLen, true),
		OrganizationID: orgID,
		ProjectID:      req.ProjectID,
		Owner:          owner,
		HostDeviceID:   req.HostDeviceID,
		Runtime:        resolvedRuntime,
		Image:          resolvedImage,
		Status:         types.SandboxStatusPending,
		VCPUs:          vcpus,
		MemoryMB:       memoryMB,
		Persistent:     req.Persistent,
		Purpose:        req.Purpose,
		TimeoutSeconds: timeout,
		DisplayWidth:   width,
		DisplayHeight:  height,
		DisplayFPS:     fps,
		Env:            envBytes,
		Tags:           tagBytes,
	}

	created, err := c.store.CreateSandbox(ctx, sandbox)
	if err != nil {
		return nil, fmt.Errorf("create sandbox row: %w", err)
	}

	// Provision asynchronously — don't block API caller while the desktop
	// container starts up. The WaitGroup lets tests wait for the goroutine
	// to settle without sleep-polling.
	c.provisionWG.Add(1)
	go func() {
		defer c.provisionWG.Done()
		defer recoverGoroutine("sandbox.provision id=" + created.ID)
		c.provision(context.Background(), created.ID)
	}()

	return created, nil
}

// waitProvisions blocks until every in-flight provision goroutine has
// returned. Test-only helper. Production callers should not rely on this —
// provision() is intentionally fire-and-forget so the API stays responsive.
func (c *Controller) waitProvisions() {
	c.provisionWG.Wait()
}

// Runtimes returns the registered runtime registry. Used by the API layer to
// expose a discovery endpoint and validate requests synchronously.
func (c *Controller) Runtimes() *RuntimeRegistry { return c.runtimes }

// RuntimeNames and DefaultRuntimeName expose the discovery slice needed by
// non-HTTP adapters without leaking RuntimeRegistry through their interfaces.
func (c *Controller) RuntimeNames() []string { return c.runtimes.Names() }

func (c *Controller) DefaultRuntimeName() string { return c.runtimes.DefaultRuntimeName() }

// Get returns a sandbox by id. Soft-deleted rows are not returned.
func (c *Controller) Get(ctx context.Context, id string) (*types.Sandbox, error) {
	return c.store.GetSandbox(ctx, id)
}

// List returns the sandboxes for an organization, optionally narrowed to a
// single project. Empty projectID matches all sandboxes (project-scoped or
// not).
func (c *Controller) List(ctx context.Context, orgID, projectID string) ([]*types.Sandbox, error) {
	return c.ListVisible(ctx, orgID, projectID, nil)
}

// ListVisible is List narrowed to the rows visibility admits (nil admits
// all).
func (c *Controller) ListVisible(ctx context.Context, orgID, projectID string, visibility *store.SandboxVisibility) ([]*types.Sandbox, error) {
	return c.store.ListSandboxes(ctx, &store.ListSandboxesQuery{
		OrganizationID: orgID,
		ProjectID:      projectID,
		Visibility:     visibility,
	})
}

// Delete tears down the underlying container (best-effort) and soft-deletes
// the row. After this call the sandbox is unreachable.
func (c *Controller) Delete(ctx context.Context, id string) error {
	sandbox, err := c.store.GetSandbox(ctx, id)
	if err != nil {
		return err
	}
	// Once teardown starts it must reach the soft-delete even if the caller
	// goes away: a hydra teardown can outlast an HTTP client's timeout, and a
	// cancelled ctx would then leave the row stuck in "stopping" with its
	// container already gone.
	ctx = context.WithoutCancel(ctx)

	if err := c.billSandboxFinal(ctx, sandbox, time.Now()); err != nil {
		// Same policy as closeSession: a failed final charge must not block
		// teardown, or the TTL reaper could never remove the container and
		// its disk would leak until the host fills.
		log.Warn().Err(err).Str("sandbox_id", id).Str("org_id", sandbox.OrganizationID).
			Msg("final charge for sandbox failed; deleting anyway")
	}

	_ = c.store.SetSandboxStatus(ctx, id, types.SandboxStatusStopping, "")

	// Revoke the sandbox's key before any teardown that can fail, so a
	// container whose stop fails (or whose host is gone) can no longer act
	// as its owner.
	c.revokeSandboxAPIToken(ctx, sandbox)

	// Session-backed rows meter a container the external-agent executor
	// provisioned and registered under the SESSION id. Tearing it down here
	// with the row id would silently miss, so hand teardown back to the
	// executor. This is also the path credit exhaustion takes to actually stop
	// a spec-task desktop.
	if sandbox.SessionBacked() {
		if err := c.stopSessionDesktop(ctx, sandbox); err != nil {
			return err
		}
		return c.store.DeleteSandbox(ctx, id)
	}

	if sandbox.HostDeviceID != "" {
		hydraClient := c.newHydraClient(sandbox.HostDeviceID)
		// Detach from the caller's ctx for the hydra teardown. If the
		// HTTP caller goes away (LB closed connection, user navigated
		// off, ctx cancelled), the container may still be in mid-tear
		// on the Runner; we want the delete to finish AND the matching
		// decrement to fire. Mirrors HydraExecutor.StopDesktop's
		// context-detachment pattern.
		teardownCtx, teardownCancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer teardownCancel()
		// Delete container — best effort, log but don't block the row deletion.
		deleteSucceeded := true
		if _, err := hydraClient.DeleteDevContainer(teardownCtx, sandbox.ID); err != nil {
			log.Warn().Err(err).Str("sandbox_id", id).Msg("hydra DeleteDevContainer failed; continuing with row deletion")
			deleteSucceeded = false
		}
		// Decrement active_sandboxes on the Runner row to match the
		// increment that fired in Provision. Mirrors HydraExecutor.StopDesktop:
		// only decrement when the upstream delete actually succeeded, so a
		// failed delete leaves the counter high (operator visibility +
		// avoids creating a phantom free-slot the dispatcher would re-fill).
		// DiscoverContainersFromSandbox is the recovery path for any drift.
		if deleteSucceeded {
			if decErr := c.store.DecrementSandboxContainerCount(teardownCtx, sandbox.HostDeviceID); decErr != nil {
				log.Warn().Err(decErr).Str("sandbox_id", id).Str("host_device_id", sandbox.HostDeviceID).
					Msg("Failed to decrement active_sandboxes on Runner after sandbox delete")
			}
		}
		// Forget cached command records on hydra.
		if err := hydraClient.ForgetSandboxOps(teardownCtx, sandbox.ID); err != nil {
			log.Debug().Err(err).Str("sandbox_id", id).Msg("hydra ForgetSandboxOps failed")
		}
	}

	return c.store.DeleteSandbox(ctx, id)
}

// DeleteForRecovery tears down a web-service sandbox only after Hydra confirms
// the container was removed or already absent. Unlike Delete, a transport or
// Docker failure preserves the row, token, and capacity count for a later retry.
func (c *Controller) DeleteForRecovery(ctx context.Context, id string) error {
	sandbox, err := c.store.GetSandbox(ctx, id)
	if err != nil {
		return err
	}
	if sandbox.SessionBacked() {
		return fmt.Errorf("sandbox %s is session-backed", id)
	}
	if sandbox.HostDeviceID == "" {
		return &RecoveryTeardownUnconfirmedError{SandboxID: id, Err: errors.New("sandbox has no pinned host")}
	}

	hydraClient := c.newHydraClient(sandbox.HostDeviceID)
	teardownCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err := hydraClient.DeleteDevContainer(teardownCtx, sandbox.ID); err != nil {
		return &RecoveryTeardownUnconfirmedError{SandboxID: id, Err: err}
	}

	if err := c.billSandboxFinal(ctx, sandbox, time.Now()); err != nil {
		return err
	}
	if err := c.store.DecrementSandboxContainerCount(ctx, sandbox.HostDeviceID); err != nil {
		log.Warn().Err(err).Str("sandbox_id", id).Str("host_device_id", sandbox.HostDeviceID).
			Msg("Failed to decrement active_sandboxes on Runner after recovery teardown")
	}
	if err := hydraClient.ForgetSandboxOps(ctx, sandbox.ID); err != nil {
		log.Debug().Err(err).Str("sandbox_id", id).Msg("hydra ForgetSandboxOps failed")
	}
	c.revokeSandboxAPIToken(ctx, sandbox)
	return c.store.DeleteSandbox(ctx, id)
}

// Update applies user-supplied changes (name, tags, ttl extension).
func (c *Controller) Update(ctx context.Context, id string, req *types.UpdateSandboxRequest) (*types.Sandbox, error) {
	sandbox, err := c.store.GetSandbox(ctx, id)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return sandbox, nil
	}
	if req.Name != nil {
		sandbox.Name = types.TruncateRunes(*req.Name, types.SandboxNameMaxLen, true)
	}
	if req.TimeoutSeconds != nil && *req.TimeoutSeconds > 0 {
		sandbox.TimeoutSeconds = *req.TimeoutSeconds
		newExp := sandbox.CreatedAt.Add(time.Duration(*req.TimeoutSeconds) * time.Second)
		sandbox.ExpiresAt = &newExp
	}
	if req.Tags != nil {
		b, err := json.Marshal(*req.Tags)
		if err != nil {
			return nil, fmt.Errorf("marshal tags: %w", err)
		}
		sandbox.Tags = b
	}
	return c.store.UpdateSandboxDetails(ctx, sandbox)
}

// HydraClient returns a RevDial client targeting the host that owns the given
// sandbox. Used by the REST handlers to forward exec/files/terminal calls.
func (c *Controller) HydraClient(sandbox *types.Sandbox) (*hydra.RevDialClient, error) {
	if sandbox.HostDeviceID == "" {
		return nil, fmt.Errorf("sandbox %s has no host assigned yet (status=%s)", sandbox.ID, sandbox.Status)
	}
	return hydra.NewRevDialClient(c.connman, fmt.Sprintf("hydra-%s", sandbox.HostDeviceID)), nil
}

// ReapExpired stops sandboxes whose TTL has elapsed. Designed to be called by
// a periodic worker.
func (c *Controller) ReapExpired(ctx context.Context) error {
	expired, err := c.store.ListExpiredSandboxes(ctx, time.Now())
	if err != nil {
		return err
	}
	for _, sb := range expired {
		log.Info().Str("sandbox_id", sb.ID).Msg("reaping expired sandbox")
		if err := c.Delete(ctx, sb.ID); err != nil {
			log.Warn().Err(err).Str("sandbox_id", sb.ID).Msg("failed to reap sandbox")
		}
	}
	return nil
}

// StartReaper runs ReapExpired on a ticker until ctx is canceled.
func (c *Controller) StartReaper(ctx context.Context, interval time.Duration) {
	if interval == 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := c.ReconcileWebServiceContainers(ctx); err != nil {
				log.Warn().Err(err).Msg("web service container reconciliation failed")
			}
			if err := c.ReapExpired(ctx); err != nil {
				log.Warn().Err(err).Msg("sandbox reaper iteration failed")
			}
			if err := c.ReapBilling(ctx); err != nil {
				log.Warn().Err(err).Msg("sandbox billing iteration failed")
			}
			if err := c.CleanupStoppedNonPersistent(ctx); err != nil {
				log.Warn().Err(err).Msg("sandbox stopped cleanup iteration failed")
			}
		}
	}
}
