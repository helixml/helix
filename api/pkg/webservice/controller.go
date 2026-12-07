// Package webservice orchestrates the deploy lifecycle for a project's
// hosted web application.
//
// Deploys are IN-PLACE on a single long-lived, runner-pinned sandbox per
// project — NOT blue/green. A web app that owns a database keeps that DB on
// disk under /data, and two processes must never open the same on-disk
// database concurrently (Postgres refuses; SQLite corrupts). So a deploy
// stops the running app BEFORE starting the new one — at most one instance
// ever touches /data. This costs a brief restart window of downtime, which is
// the correct trade for data safety. Operators who need zero-downtime
// blue/green or horizontal scaling point Helix at an external Kubernetes
// cluster instead (see design doc 002107).
//
// The durable data dir /data is bind-mounted by the sandbox provisioner,
// keyed by project (not sandbox id), so it survives redeploys and reboots.
// The sandbox is Persistent=true, so the scheduler's sticky guard pins it to
// its runner and refuses to relocate it (which would orphan local-disk data).
//
// The Controller wires together pre-existing primitives: sandbox.Controller
// for provisioning, hydra.RevDialClient for in-container exec, and
// store.Store for persistence.
package webservice

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/sandbox"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// recoverGoroutine converts a panic in a detached goroutine into a logged error
// instead of a process-wide crash. A panic in ANY goroutine takes down the
// whole API binary — which would drop EVERY hosted web service and the control
// plane, not just the one project. Every detached deploy/recovery goroutine
// must guard itself with this. The optional onPanic runs cleanup (e.g. mark the
// deploy failed) so state doesn't wedge.
func recoverGoroutine(what string, onPanic func(recovered any)) {
	if r := recover(); r != nil {
		log.Error().
			Interface("panic", r).
			Str("goroutine", what).
			Bytes("stack", debug.Stack()).
			Msg("recovered panic in detached goroutine (would otherwise have crashed the API process)")
		if onPanic != nil {
			onPanic(r)
		}
	}
}

// ProjectSecretsGetter returns prod-scoped project secrets as `KEY=value`
// env-var strings to inject into the web service container.
type ProjectSecretsGetter func(ctx context.Context, projectID string) ([]string, error)

var errDeploySuperseded = errors.New("deploy superseded")

// RecoveryDeferredError means recovery made no destructive change because the
// pinned runner could not safely confirm readiness or teardown.
type RecoveryDeferredError struct {
	Reason string
	Err    error
}

func (e *RecoveryDeferredError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("web service recovery deferred: %s: %v", e.Reason, e.Err)
	}
	return fmt.Sprintf("web service recovery deferred: %s", e.Reason)
}

func (e *RecoveryDeferredError) Unwrap() error { return e.Err }

func IsRecoveryDeferred(err error) bool {
	var deferred *RecoveryDeferredError
	return errors.As(err, &deferred)
}

// Controller orchestrates project web service deploys.
type Controller struct {
	store                    store.Store
	sandboxes                *sandbox.Controller
	provisionWait            time.Duration // upper bound for waiting for sandbox status=running
	provisionPoll            time.Duration // poll interval while waiting
	bootstrapWait            time.Duration // upper bound for the in-place deploy exec (clone/fetch/launch)
	readinessWait            time.Duration // upper bound for waiting for the app to bind to its port
	readinessPoll            time.Duration // poll interval while waiting
	deployRunLocks           sync.Map      // map[project_id]*sync.Mutex
	deployStateLocks         sync.Map      // map[project_id]*sync.Mutex
	hostReadyForReplacement  func(context.Context, *types.Sandbox) (bool, string)
	deleteSandboxForRecovery func(context.Context, string) error
	// Seams for recovery's in-place checks, which otherwise go over RevDial.
	probe                  func(context.Context, *types.ProjectWebServiceState, time.Duration) bool
	startCrashedContainers func(context.Context, *types.Sandbox) (int, error)
	restartWait            time.Duration // how long a restarted app gets to answer

	// getProjectSecrets, when set, supplies prod-scoped project secrets to
	// inject into the web service container env. Optional — nil means no
	// secrets are injected.
	getProjectSecrets ProjectSecretsGetter
}

// New constructs a Controller. The defaults are sized for Docker-capable
// web-service sandboxes that boot docker-compose stacks: a few minutes of
// cold-start plus a generous window for the app to bind its port.
// (Web-service deploys source .helix/startup.sh from the helix-specs branch.)
func New(s store.Store, sc *sandbox.Controller) *Controller {
	c := &Controller{
		store:         s,
		sandboxes:     sc,
		provisionWait: 3 * time.Minute,
		provisionPoll: 2 * time.Second,
		bootstrapWait: 5 * time.Minute,
		// Web services boot whole docker-compose stacks, so a cold first
		// deploy can take several minutes (image builds + pulls + dependency
		// installs + per-service healthcheck start_periods). Give the app
		// plenty of time to bind its port before we call the deploy failed
		// and roll back.
		readinessWait: 10 * time.Minute,
		readinessPoll: 3 * time.Second,
	}
	c.hostReadyForReplacement = sc.HostReadyForReplacement
	c.deleteSandboxForRecovery = sc.DeleteForRecovery
	c.probe = c.Probe
	c.startCrashedContainers = c.startCrashedContainersInSandbox
	c.restartWait = 90 * time.Second
	return c
}

// SetProjectSecretsGetter wires the prod-scoped secret injection callback.
func (c *Controller) SetProjectSecretsGetter(getter ProjectSecretsGetter) {
	c.getProjectSecrets = getter
}

// DeployRequest is the input to Redeploy.
type DeployRequest struct {
	ProjectID string
	Owner     string // user id of the actor — recorded for audit, owner of the new sandbox row
	CommitSHA string // optional; empty means "current HEAD of the primary repo"
}

// Redeploy is the manual / auto-deploy primitive: provision a new
// sandbox, bootstrap the project into it, and cut routing over to the
// new container. Records a WebServiceDeploy row at every state
// transition so the UI shows a coherent history.
//
// Returns the deploy row immediately (status=pending or building);
// the heavy work — provisioning, exec, cutover — runs asynchronously
// in a goroutine. Callers can poll WebServiceDeploy.Status to observe
// progress.
func (c *Controller) Redeploy(ctx context.Context, req DeployRequest) (*types.WebServiceDeploy, error) {
	if req.ProjectID == "" {
		return nil, errors.New("project_id is required")
	}
	if req.Owner == "" {
		return nil, errors.New("owner is required")
	}

	project, err := c.store.GetProject(ctx, req.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}

	state, err := c.store.GetProjectWebServiceState(ctx, req.ProjectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("web service is not enabled for this project — call PUT /web-service first")
		}
		return nil, fmt.Errorf("get web service state: %w", err)
	}
	if !state.Enabled {
		return nil, errors.New("web service is disabled for this project")
	}

	repo, err := c.resolvePrimaryRepo(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("resolve primary repo: %w", err)
	}

	deploy := &types.WebServiceDeploy{
		ProjectID: req.ProjectID,
		CommitSHA: req.CommitSHA,
		Status:    types.WebServiceDeployStatusPending,
	}
	stateLock := c.projectMutex(&c.deployStateLocks, req.ProjectID)
	stateLock.Lock()
	if err := c.store.CreateWebServiceDeploy(ctx, deploy); err != nil {
		stateLock.Unlock()
		return nil, fmt.Errorf("create deploy row: %w", err)
	}
	stateLock.Unlock()

	go c.runDeploy(deploy.ID, req, project, repo, state)

	return deploy, nil
}

// runDeploy executes the long-running ensure-sandbox → in-place deploy →
// readiness flow. Detached so the API request returns quickly. Every state
// transition is persisted so the UI can reflect progress.
//
// In-place model: the project has ONE web-service sandbox. A deploy stops the
// running app, fetches/checks out the new code, and restarts the app — so the
// durable /data is only ever opened by one process (single writer). On
// readiness failure we roll back to the previously-live commit so the site
// returns to last-known-good against the same intact /data.
func (c *Controller) runDeploy(
	deployID string,
	req DeployRequest,
	project *types.Project,
	repo *types.GitRepository,
	state *types.ProjectWebServiceState,
) {
	// A panic here must not crash the whole API (and every other hosted
	// service). Recover and mark this deploy failed so it doesn't wedge in
	// "building" — the health monitor will then retry cleanly.
	defer recoverGoroutine("runDeploy project="+req.ProjectID, func(any) {
		c.markFailedIfCurrent(context.Background(), req.ProjectID, deployID, "", "internal error during deploy (panic recovered)")
	})

	// shortcut: the control plane runs one API replica; use a distributed lock
	// before supporting multiple replicas.
	runLock := c.projectMutex(&c.deployRunLocks, req.ProjectID)
	runLock.Lock()
	defer runLock.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), c.provisionWait+c.bootstrapWait+c.readinessWait+2*time.Minute)
	defer cancel()

	current, err := c.isCurrentDeploy(ctx, req.ProjectID, deployID)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, "", fmt.Sprintf("check current deploy: %s", err))
		return
	}
	if !current {
		return
	}

	if err := c.markBuildingIfCurrent(ctx, req.ProjectID, deployID); err != nil {
		if errors.Is(err, errDeploySuperseded) {
			return
		}
		log.Warn().Err(err).Str("deploy_id", deployID).Msg("failed to mark deploy building")
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, "", fmt.Sprintf("mark deploy building: %s", err))
		return
	}

	state, err = c.store.GetProjectWebServiceState(ctx, req.ProjectID)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, "", fmt.Sprintf("refresh web service state: %s", err))
		return
	}

	// Capture the commit that is currently live so we can roll back to it if
	// this deploy fails its readiness check.
	previousSHA := c.lastLiveSHA(ctx, req.ProjectID)

	// Get-or-create the project's single, runner-pinned web-service sandbox.
	sb, err := c.ensureSandbox(ctx, req, project, state)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, "", fmt.Sprintf("ensure sandbox: %s", err))
		return
	}
	current, err = c.isCurrentDeploy(ctx, req.ProjectID, deployID)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, sb.ID, fmt.Sprintf("check current deploy: %s", err))
		return
	}
	if !current {
		return
	}

	// Mint a short-lived API key so the in-container `git clone` can
	// authenticate to Helix's git server (the repo is private; an
	// unauthenticated clone fails with "could not read Username"). Revoked
	// once the deploy finishes.
	gitToken, revokeToken, err := c.mintDeployGitToken(ctx, project, req.Owner)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, sb.ID, fmt.Sprintf("mint git token: %s", err))
		return
	}
	defer revokeToken()
	current, err = c.isCurrentDeploy(ctx, req.ProjectID, deployID)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, sb.ID, fmt.Sprintf("check current deploy: %s", err))
		return
	}
	if !current {
		return
	}

	// Deploy the requested code in place (stops the old app first).
	deployedSHA, err := c.deployInPlace(ctx, sb, repo, req.ProjectID, req.CommitSHA, state.ContainerPort, gitToken)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, sb.ID, fmt.Sprintf("deploy: %s", err))
		return
	}
	// Record what was actually checked out — it is the rollback baseline for
	// the next deploy, and a branch-tip deploy has no SHA until now.
	if deployedSHA != "" {
		if err := c.store.UpdateWebServiceDeploy(ctx, deployID, map[string]interface{}{"commit_sha": deployedSHA}); err != nil {
			log.Warn().Err(err).Str("deploy_id", deployID).Msg("failed to record deployed commit")
		}
	}

	// Poll the container port until the app responds. We treat any HTTP
	// response (even 4xx/5xx) as "the app is bound" — what matters here
	// is that the listener exists, not that the app likes the request.
	if err := c.waitForReady(ctx, req.ProjectID, deployID, sb.ID, state.ContainerPort); err != nil {
		if errors.Is(err, errDeploySuperseded) {
			return
		}
		// Roll back to the last-known-good commit so the site comes back up
		// against the same intact /data. The data is never touched either way.
		current, currentErr := c.isCurrentDeploy(ctx, req.ProjectID, deployID)
		if currentErr == nil && current && !errors.Is(err, hydra.ErrDevContainerNotFound) {
			c.rollback(ctx, sb, repo, req.ProjectID, previousSHA, state.ContainerPort, gitToken)
		}
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, sb.ID, fmt.Sprintf("readiness: %s", err))
		return
	}
	current, err = c.isCurrentDeploy(ctx, req.ProjectID, deployID)
	if err != nil {
		c.markFailedIfCurrent(ctx, req.ProjectID, deployID, sb.ID, fmt.Sprintf("check current deploy: %s", err))
		return
	}
	if !current {
		return
	}

	// Make the hosted containers self-heal on crash. The compose file is
	// user-controlled, so we enforce the restart policy from our side once the
	// app is up. Best-effort — never fails the deploy.
	c.applyRestartPolicy(ctx, sb)

	// Same sandbox across deploys, but keep active_sandbox_id authoritative.
	c.markLiveIfCurrent(ctx, req.ProjectID, deployID, sb.ID)
}

// applyRestartPolicy sets restart=unless-stopped on every container in the
// web-service sandbox so a crashed app container is brought back automatically
// by the inner dockerd. The compose file is user-controlled, so we enforce
// this from our side. Best-effort: logs and swallows errors.
func (c *Controller) applyRestartPolicy(ctx context.Context, sb *types.Sandbox) {
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		log.Warn().Err(err).Str("sandbox_id", sb.ID).Msg("web service: restart-policy: no hydra client")
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err = hydraClient.RunSandboxCommand(cctx, sb.ID, &hydra.ExecRequest{
		SandboxID:      sb.ID,
		Cmd:            "/bin/sh",
		Args:           []string{"-c", `ids=$(docker ps -q); [ -n "$ids" ] && docker update --restart unless-stopped $ids >/dev/null || true`},
		Cwd:            "/",
		TimeoutSeconds: 25,
	})
	if err != nil {
		log.Warn().Err(err).Str("sandbox_id", sb.ID).Msg("web service: failed to apply restart policy")
	}
}

// restartCrashedApp starts the sandbox's crashed compose containers and
// reports whether the web service then answers within restartWait.
func (c *Controller) restartCrashedApp(ctx context.Context, projectID string, sb *types.Sandbox, state *types.ProjectWebServiceState) bool {
	started, err := c.startCrashedContainers(ctx, sb)
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("health-monitor: could not start crashed containers")
		return false
	}
	if started == 0 {
		return false
	}
	log.Info().Str("project_id", projectID).Int("containers", started).
		Msg("health-monitor: started crashed containers, waiting for the web service to answer")
	deadline := time.Now().Add(c.restartWait)
	for {
		if c.probe(ctx, state, 8*time.Second) {
			log.Info().Str("project_id", projectID).
				Msg("health-monitor: web service recovered by restarting its containers")
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(c.readinessPoll):
		}
	}
}

// startCrashedContainersInSandbox starts the compose containers in the
// sandbox that exited with a non-zero code (a dockerd restart leaves 255),
// sets restart=unless-stopped on them so it doesn't happen again, and returns
// how many it started. Containers that exited 0 are left alone: they are
// one-shot jobs such as migrations.
func (c *Controller) startCrashedContainersInSandbox(ctx context.Context, sb *types.Sandbox) (int, error) {
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return 0, err
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := hydraClient.RunSandboxCommand(cctx, sb.ID, &hydra.ExecRequest{
		SandboxID:      sb.ID,
		Cmd:            "/bin/sh",
		Args:           []string{"-c", startCrashedContainersScript},
		Cwd:            "/",
		TimeoutSeconds: 55,
	})
	if err != nil {
		return 0, err
	}
	if resp == nil {
		return 0, errors.New("no response from sandbox")
	}
	if resp.ExitCode != nil && *resp.ExitCode != 0 {
		return 0, fmt.Errorf("exited %d: %s", *resp.ExitCode, strings.TrimSpace(resp.Stderr))
	}
	n, err := strconv.Atoi(strings.TrimSpace(resp.Stdout))
	if err != nil {
		return 0, fmt.Errorf("unexpected output %q", resp.Stdout)
	}
	return n, nil
}

const startCrashedContainersScript = `set -e
ids=""
for id in $(docker ps -aq --filter status=exited --filter label=com.docker.compose.project); do
  if [ "$(docker inspect -f '{{.State.ExitCode}}' "$id")" != 0 ]; then ids="$ids $id"; fi
done
if [ -n "$ids" ]; then
  docker update --restart unless-stopped $ids >/dev/null
  docker start $ids >/dev/null
fi
echo $ids | wc -w`

// sandboxDockerAlive returns true if the sandbox's inner dockerd answers a
// quick `docker info`. Used by recovery to decide restart-in-place vs recreate.
func (c *Controller) sandboxDockerAlive(ctx context.Context, sb *types.Sandbox) bool {
	// Retry before declaring the inner dockerd dead. A single failed check can
	// just be a transient RevDial reconnect (e.g. right after a control-plane
	// restart), and escalating that to a recreate needlessly destroys a healthy
	// container. Only a persistent failure should trigger the recreate path.
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(2 * time.Second):
			}
		}
		hydraClient, err := c.sandboxes.HydraClient(sb)
		if err != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		resp, err := hydraClient.RunSandboxCommand(cctx, sb.ID, &hydra.ExecRequest{
			SandboxID:      sb.ID,
			Cmd:            "/bin/sh",
			Args:           []string{"-c", "docker info >/dev/null 2>&1"},
			Cwd:            "/",
			TimeoutSeconds: 15,
		})
		cancel()
		if err != nil {
			continue
		}
		if resp != nil && resp.ExitCode != nil && *resp.ExitCode != 0 {
			continue
		}
		return true
	}
	return false
}

// DeployBuildTimeout bounds how long a web-service deploy may sit
// pending/building before it is treated as an interrupted (orphaned) build.
// Shared by the health monitor (recovery) and the API (health reporting) so
// they agree on what "still deploying" means.
const DeployBuildTimeout = 15 * time.Minute

// Probe reports whether the project's web service answers on its container port
// through the hydra proxy right now. It is the single source of truth for "is
// this web service actually live", used by both the health monitor and the API
// so the UI reflects real health rather than the last deploy row.
func (c *Controller) Probe(ctx context.Context, st *types.ProjectWebServiceState, timeout time.Duration) bool {
	if st == nil || !st.Enabled || st.ActiveSandboxID == "" {
		return false
	}
	sb, err := c.sandboxes.Get(ctx, st.ActiveSandboxID)
	if err != nil || sb == nil || sb.Status != types.SandboxStatusRunning {
		return false
	}
	hc, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return hc.ProbeDevContainerPort(pctx, sb.ID, st.ContainerPort) == nil
}

// Health returns the real, probe-based status of a project's web service:
// "disabled", "deploying", "live" or "unhealthy". The API surfaces this so the
// UI reflects actual health instead of trusting the last deploy row (a deploy
// stays "live" long after its container dies).
func (c *Controller) Health(ctx context.Context, projectID string) string {
	st, err := c.store.GetProjectWebServiceState(ctx, projectID)
	if err != nil || st == nil || !st.Enabled || st.ActiveSandboxID == "" {
		return "disabled"
	}
	if deploys, _ := c.store.ListWebServiceDeploys(ctx, projectID, 1); len(deploys) > 0 {
		d := deploys[0]
		inflight := d.Status == types.WebServiceDeployStatusPending || d.Status == types.WebServiceDeployStatusBuilding
		if inflight && time.Since(d.StartedAt) < DeployBuildTimeout {
			return "deploying"
		}
	}
	if c.Probe(ctx, st, 5*time.Second) {
		return "live"
	}
	return "unhealthy"
}

// DeployLog returns the tail of the web-service startup/deploy log
// (/data/.helix-webservice.log) from the project's active sandbox. That file is
// the combined stdout/stderr of .helix/startup.sh — build output, app logs, and
// the reason a stack failed to come up. The startup mechanism is intentionally
// generic (it is NOT assumed to be docker-compose), so this just returns whatever
// the project's startup script logged. Authorized callers only (project access is
// enforced by the handler). Returns "" (no error) when the service isn't deployed.
func (c *Controller) DeployLog(ctx context.Context, projectID string) (string, error) {
	st, err := c.store.GetProjectWebServiceState(ctx, projectID)
	if err != nil {
		return "", err
	}
	if st == nil || st.ActiveSandboxID == "" {
		return "", nil
	}
	sb, err := c.sandboxes.Get(ctx, st.ActiveSandboxID)
	if err != nil {
		return "", fmt.Errorf("get sandbox: %w", err)
	}
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return "", err
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Cap the tail (256 KiB) so a runaway log can't blow up the response.
	resp, err := hydraClient.RunSandboxCommand(cctx, sb.ID, &hydra.ExecRequest{
		SandboxID:      sb.ID,
		Cmd:            "/bin/sh",
		Args:           []string{"-c", "tail -c 262144 /data/.helix-webservice.log 2>/dev/null || true"},
		Cwd:            "/",
		TimeoutSeconds: 15,
	})
	if err != nil {
		return "", fmt.Errorf("read deploy log: %w", err)
	}
	if resp == nil {
		return "", nil
	}
	return resp.Stdout, nil
}

// RecoverWebService brings a project's web service back to a serving state
// after the health-monitor detects it down. It escalates:
//  1. active sandbox row gone → Redeploy (provisions a fresh sandbox).
//  2. sandbox not running, or its inner dockerd is unresponsive (the hung-
//     dockerd failure that caused our outage) → delete the sandbox, then
//     Redeploy. The broken container is removed via the OUTER docker, so a hung
//     inner dockerd doesn't block it; the project-keyed /data (incl. Postgres)
//     reattaches to the fresh sandbox.
//  3. sandbox running + dockerd alive → Redeploy in place (re-runs
//     .helix/startup.sh → docker compose up against the same sandbox).
//
// Case 2 is destructive and is gated on the pinned runner being able to take a
// replacement — see the comment on that branch below. Redeploy is async, so the
// returned deploy is the one to watch for the real outcome; a nil deploy with a
// nil error means no recovery was needed.
func (c *Controller) RecoverWebService(ctx context.Context, projectID string) (*types.WebServiceDeploy, error) {
	state, err := c.store.GetProjectWebServiceState(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("get web service state: %w", err)
	}
	if !state.Enabled || state.ActiveSandboxID == "" {
		return nil, nil // nothing to recover
	}
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}

	sb, sbErr := c.sandboxes.Get(ctx, state.ActiveSandboxID)
	if sbErr != nil && !errors.Is(sbErr, store.ErrNotFound) {
		return nil, fmt.Errorf("get active sandbox %s: %w", state.ActiveSandboxID, sbErr)
	}

	// In-place-first: don't overreact to a transient blip. The monitor fires
	// recovery after 3 failed probes, but a control-plane restart (e.g. a CD
	// upgrade) briefly drops the RevDial control connection to the runner —
	// probes fail during that window even though the container is perfectly
	// healthy. Re-probe now that recovery is actually running (the connection
	// has usually re-established); if the service answers, do nothing rather
	// than needlessly recreating a working sandbox — which knocked a hosted
	// service offline for ~2min on every deploy.
	if sbErr == nil && sb != nil && sb.Status == types.SandboxStatusRunning {
		if c.probe(ctx, state, 8*time.Second) {
			log.Info().Str("project_id", projectID).
				Msg("health-monitor: web service healthy on re-probe — skipping recovery (transient blip, e.g. RevDial reconnect)")
			return nil, nil
		}
		// A runner upgrade restarts the sandbox's dockerd. Containers with a
		// restart policy come back; any without one (e.g. rebuilt by hand
		// outside a deploy) stay exited. Starting them is enough — a full
		// redeploy re-fetches and rebuilds, and can fail for unrelated reasons
		// (we-find.ai stayed down for an hour on 2026-12-03 that way).
		if c.restartCrashedApp(ctx, projectID, sb, state) {
			return nil, nil
		}
	}

	replacementTarget := sb
	if replacementTarget == nil {
		replacementTarget = &types.Sandbox{
			ID:           state.ActiveSandboxID,
			Runtime:      types.SandboxRuntimeUbuntuDesktop,
			Persistent:   true,
			HostDeviceID: state.HostDeviceID,
		}
	}
	if replacementTarget.HostDeviceID == "" && state.HostDeviceID != "" {
		copy := *replacementTarget
		copy.HostDeviceID = state.HostDeviceID
		replacementTarget = &copy
	}
	if replacementTarget.HostDeviceID == "" {
		return nil, &RecoveryDeferredError{Reason: "active sandbox pinned runner is unknown"}
	}
	if state.HostDeviceID != "" && state.HostDeviceID != replacementTarget.HostDeviceID {
		return nil, &RecoveryDeferredError{Reason: fmt.Sprintf("active sandbox runner %q does not match persistent data runner %q", replacementTarget.HostDeviceID, state.HostDeviceID)}
	}
	if ready, why := c.hostReadyForReplacement(ctx, replacementTarget); !ready {
		return nil, &RecoveryDeferredError{Reason: why}
	}
	if state.HostDeviceID != replacementTarget.HostDeviceID {
		if err := c.store.SetWebServiceHostDeviceID(ctx, projectID, replacementTarget.HostDeviceID); err != nil {
			return nil, fmt.Errorf("record web service runner pin: %w", err)
		}
		state.HostDeviceID = replacementTarget.HostDeviceID
	}

	recreate := false
	reason := "restart in place"
	switch {
	case sbErr != nil || sb == nil:
		reason = "active sandbox row is gone"
		// Redeploy provisions a fresh sandbox; /data reattaches by project id.
	case sb.Status != types.SandboxStatusRunning:
		recreate, reason = true, fmt.Sprintf("sandbox status=%s", sb.Status)
	case !c.sandboxDockerAlive(ctx, sb):
		recreate, reason = true, "sandbox dockerd unresponsive"
	}

	if recreate {
		// DESTRUCTIVE PATH — every signal that got us here (the failed probe
		// and the `docker info` check) travels the same RevDial path to the
		// runner. An overloaded or unreachable runner is therefore
		// indistinguishable from a broken container, and deleting the
		// container on that evidence is how a host memory hiccup became a
		// ~28h customer outage on 2026-09-27: the runner was marked offline,
		// so the replacement could not be placed (a persistent sandbox never
		// relocates — its data is on that host's disk), and we had already
		// destroyed a container that was in fact serving fine. Its containers
		// carry restart=unless-stopped, so leaving them alone means the
		// service comes back on its own the moment the runner recovers, with
		// no deploy at all.
		log.Warn().Str("project_id", projectID).Str("sandbox_id", state.ActiveSandboxID).
			Str("reason", reason).Msg("health-monitor: recreating web-service sandbox")
		if delErr := c.deleteSandboxForRecovery(ctx, state.ActiveSandboxID); delErr != nil {
			var unconfirmed *sandbox.RecoveryTeardownUnconfirmedError
			if errors.As(delErr, &unconfirmed) {
				return nil, &RecoveryDeferredError{Reason: "old sandbox teardown was not confirmed", Err: delErr}
			}
			return nil, fmt.Errorf("delete broken sandbox: %w", delErr)
		}
	} else {
		log.Info().Str("project_id", projectID).Str("reason", reason).
			Msg("health-monitor: recovering web service")
	}

	deploy, err := c.Redeploy(ctx, DeployRequest{ProjectID: projectID, Owner: project.UserID})
	if err != nil {
		return nil, fmt.Errorf("redeploy: %w", err)
	}
	return deploy, nil
}

// ensureSandbox returns the project's single web-service sandbox, creating it
// on the first deploy. The sandbox is Persistent=true (so the scheduler pins
// it to its runner and refuses to relocate it) and never auto-expires. On
// first creation we record the bound runner onto the project state for
// visibility. If an existing sandbox is not running, we fail loudly rather
// than silently moving the service off its data — the pinned runner is likely
// offline.
func (c *Controller) ensureSandbox(ctx context.Context, req DeployRequest, project *types.Project, state *types.ProjectWebServiceState) (*types.Sandbox, error) {
	if state.ActiveSandboxID != "" {
		sb, err := c.sandboxes.Get(ctx, state.ActiveSandboxID)
		if err == nil && sb != nil {
			if sb.HostDeviceID == "" {
				return nil, fmt.Errorf("web service sandbox %s has no pinned runner; refusing to deploy against persistent data", sb.ID)
			}
			if state.HostDeviceID != "" && state.HostDeviceID != sb.HostDeviceID {
				return nil, fmt.Errorf("web service sandbox %s is on runner %q but persistent data is pinned to runner %q", sb.ID, sb.HostDeviceID, state.HostDeviceID)
			}
			if state.HostDeviceID == "" {
				if err := c.store.SetWebServiceHostDeviceID(ctx, project.ID, sb.HostDeviceID); err != nil {
					return nil, fmt.Errorf("record web service runner pin: %w", err)
				}
				state.HostDeviceID = sb.HostDeviceID
			}
			if sb.Status != types.SandboxStatusRunning {
				return nil, fmt.Errorf("web service sandbox %s is not running (status=%s); its pinned runner may be offline — refusing to relocate (data is on the original runner)", sb.ID, sb.Status)
			}
			return sb, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("get web service sandbox %s: %w", state.ActiveSandboxID, err)
		}
		if state.HostDeviceID == "" {
			return nil, fmt.Errorf("web service sandbox %s is gone and its pinned runner is unknown; refusing to relocate persistent data", state.ActiveSandboxID)
		}
		// Row gone (deleted): fall through and provision a fresh one. The
		// durable /data dir is keyed by project on the pinned runner, so it is
		// reattached there.
		log.Warn().Err(err).Str("project_id", project.ID).Str("sandbox_id", state.ActiveSandboxID).
			Msg("recorded web-service sandbox is gone; provisioning a fresh one (durable /data is project-keyed and reattaches)")
	}

	createReq := &types.CreateSandboxRequest{
		Name:         fmt.Sprintf("web-service-%s", project.ID),
		HostDeviceID: state.HostDeviceID,
		// The web service hosts whole docker-compose stacks, so it needs a
		// Docker daemon. The desktop runtime is the Docker-capable image
		// (privileged, ships dockerd + docker compose, gets the
		// /var/lib/docker volume); the agent/GUI stack is disabled for
		// sandbox-API containers so it runs effectively headless.
		Runtime:        types.SandboxRuntimeUbuntuDesktop,
		ProjectID:      project.ID,
		Purpose:        types.SandboxPurposeWebService,
		Persistent:     true,
		TimeoutSeconds: -1, // never auto-expire — web services are long-lived
	}
	sb, err := c.sandboxes.Create(ctx, project.OrganizationID, req.Owner, createReq)
	if err != nil {
		return nil, err
	}

	// Poll until running or fail.
	deadline := time.Now().Add(c.provisionWait)
	for time.Now().Before(deadline) {
		latest, err := c.sandboxes.Get(ctx, sb.ID)
		if err != nil {
			return nil, fmt.Errorf("poll sandbox: %w", err)
		}
		switch latest.Status {
		case types.SandboxStatusRunning:
			// Record this sandbox as active and pin the project to its runner.
			if latest.HostDeviceID == "" {
				return nil, fmt.Errorf("web service sandbox %s reached running state without a pinned runner", latest.ID)
			}
			if state.HostDeviceID != "" && state.HostDeviceID != latest.HostDeviceID {
				return nil, fmt.Errorf("web service sandbox %s was placed on runner %q but persistent data is pinned to runner %q", latest.ID, latest.HostDeviceID, state.HostDeviceID)
			}
			if state.HostDeviceID == "" {
				if err := c.store.SetWebServiceHostDeviceID(ctx, project.ID, latest.HostDeviceID); err != nil {
					return nil, fmt.Errorf("record web service runner pin: %w", err)
				}
			}
			if err := c.store.SetActiveWebServiceSandbox(ctx, project.ID, latest.ID); err != nil {
				return nil, fmt.Errorf("record active web service sandbox: %w", err)
			}
			return latest, nil
		case types.SandboxStatusFailed, types.SandboxStatusStopped:
			return nil, fmt.Errorf("sandbox %s reached terminal status %s before running", latest.ID, latest.Status)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.provisionPoll):
		}
	}
	return nil, fmt.Errorf("sandbox %s did not reach running state within %s", sb.ID, c.provisionWait)
}

// deployInPlace execs a shell inside the existing web-service sandbox that:
//  1. stops the previously-launched app (so /data has a single writer),
//  2. clones the repo on first run / fetches + checks out the requested SHA,
//  3. launches `.helix/startup.sh` in its own session, recording its PID.
//
// The exec runs to completion once the app is LAUNCHED (not necessarily
// ready) — the app is backgrounded via setsid. Readiness is polled separately.
//
// Prod-scoped project secrets are injected via the exec environment (see
// projectSecretEnv) so they reach startup.sh without being written into the
// command line or logs.
func (c *Controller) deployInPlace(ctx context.Context, sb *types.Sandbox, repo *types.GitRepository, projectID, sha string, containerPort int, gitToken string) (string, error) {
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return "", err
	}

	script := deployScript(deployCloneURL(repo), sha, repo.DefaultBranch, repoDirName(repo), containerPort)

	// Inject prod-scoped project secrets via the exec environment (NOT inlined
	// into the shell script) so the values don't leak into command logs. The
	// `setsid env HELIX_WEB_SERVICE_PORT=... bash .helix/startup.sh` in the
	// deploy script inherits this exec process environment, so secrets propagate
	// through to startup.sh.
	env := c.projectSecretEnv(ctx, projectID, sb.ID)
	// The clone token also rides in via the env (not the script string) so it
	// stays out of command logs; deployScript reads it to authenticate clone/fetch.
	if gitToken != "" {
		env = append(env, "HELIX_GIT_TOKEN="+gitToken)
	}

	resp, execErr := hydraClient.RunSandboxCommand(ctx, sb.ID, &hydra.ExecRequest{
		SandboxID:      sb.ID,
		Cmd:            "/bin/bash",
		Args:           []string{"-c", script},
		Cwd:            "/",
		Env:            env,
		TimeoutSeconds: int(c.bootstrapWait.Seconds()),
	})
	if execErr != nil {
		return "", execErr
	}
	// The bootstrap backgrounds the app and exits 0 on success. A non-zero exit
	// means clone/fetch/launch failed — fail the deploy now rather than waiting
	// out the full readiness window against an app that will never bind.
	if resp != nil && resp.ExitCode != nil && *resp.ExitCode != 0 {
		return "", fmt.Errorf("bootstrap exited %d: %s", *resp.ExitCode, strings.TrimSpace(resp.Stderr+resp.Stdout))
	}
	if resp == nil {
		return "", nil
	}
	return deployedSHAFromOutput(resp.Stdout), nil
}

// deployedSHAFromOutput reads the commit the deploy script reported checking out.
func deployedSHAFromOutput(stdout string) string {
	for _, line := range strings.Split(stdout, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), deployedSHAMarker); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func deployCloneURL(repo *types.GitRepository) string {
	return fmt.Sprintf("%s/git/%s", hydra.SandboxAPIProxyURL, repo.ID)
}

// mintDeployGitToken creates a short-lived API key owned by the deploying user
// so the in-container git clone can authenticate to Helix's private git server.
// The returned revoke func deletes the key; call it once the deploy finishes.
func (c *Controller) mintDeployGitToken(ctx context.Context, project *types.Project, owner string) (string, func(), error) {
	key, err := system.GenerateAPIKey()
	if err != nil {
		return "", func() {}, err
	}
	if _, err := c.store.CreateAPIKey(ctx, &types.ApiKey{
		Owner:          owner,
		OwnerType:      types.OwnerTypeUser,
		Key:            key,
		Name:           "web-service-deploy",
		Type:           types.APIKeyType("api"),
		OrganizationID: project.OrganizationID,
		ProjectID:      project.ID,
	}); err != nil {
		return "", func() {}, err
	}
	revoke := func() {
		if err := c.store.DeleteAPIKey(context.Background(), key); err != nil {
			log.Warn().Err(err).Str("project_id", project.ID).Msg("failed to revoke web-service deploy git token")
		}
	}
	return key, revoke, nil
}

// projectSecretEnv returns the prod-scoped project secrets as `KEY=value`
// env-var strings to inject into the web service container. Returns an empty
// slice (never nil-panics) when no getter is wired, no project is set, or the
// getter fails — a secret-load failure must not block a deploy.
func (c *Controller) projectSecretEnv(ctx context.Context, projectID, sandboxID string) []string {
	env := []string{}
	if c.getProjectSecrets == nil || projectID == "" {
		return env
	}
	secretEnv, err := c.getProjectSecrets(ctx, projectID)
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Str("sandbox_id", sandboxID).Msg("failed to load prod project secrets, continuing without them")
		return env
	}
	if len(secretEnv) > 0 {
		env = append(env, secretEnv...)
		log.Info().Int("secret_count", len(secretEnv)).Str("project_id", projectID).Str("sandbox_id", sandboxID).Msg("injected prod project secrets into web service env")
	}
	return env
}

// rollback re-deploys a previously-live commit in place after a failed
// deploy, so the site returns to last-known-good. Best-effort: failures are
// logged, not surfaced (the deploy is already being marked failed). When there
// is no previous commit (first-ever deploy), there is nothing to roll back to;
// the broken app is left stopped.
func (c *Controller) rollback(ctx context.Context, sb *types.Sandbox, repo *types.GitRepository, projectID, previousSHA string, containerPort int, gitToken string) {
	if previousSHA == "" {
		log.Warn().Str("sandbox_id", sb.ID).Msg("deploy failed and no previous commit to roll back to; app left stopped")
		return
	}
	if _, err := c.deployInPlace(ctx, sb, repo, projectID, previousSHA, containerPort, gitToken); err != nil {
		log.Error().Err(err).Str("sandbox_id", sb.ID).Str("rollback_sha", previousSHA).Msg("rollback to previous commit failed")
		return
	}
	log.Info().Str("sandbox_id", sb.ID).Str("rollback_sha", previousSHA).Msg("rolled back web service to previous commit after failed deploy")
}

// lastLiveSHA returns the commit SHA of the project's most recent live (or
// superseded) deploy, or "" if there is none. Used to roll back on failure.
func (c *Controller) lastLiveSHA(ctx context.Context, projectID string) string {
	deploys, err := c.store.ListWebServiceDeploys(ctx, projectID, 50)
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("failed to list deploys for rollback baseline")
		return ""
	}
	for _, d := range deploys {
		if (d.Status == types.WebServiceDeployStatusLive || d.Status == types.WebServiceDeployStatusSuperseded) && d.CommitSHA != "" {
			return d.CommitSHA
		}
	}
	return ""
}

// repoDirName returns a filesystem-safe single path component for the app
// code checkout, mirroring the spec-task convention of cloning the primary
// repo into a dir named after it (helix-run-startup-script.sh uses
// $HOME/work/$HELIX_PRIMARY_REPO_NAME). Falls back to "app" when the name is
// empty or unusable.
func repoDirName(repo *types.GitRepository) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(repo.Name))
	safe = strings.Trim(safe, "-.")
	if safe == "" {
		return "app"
	}
	return safe
}

// deployScript builds the in-place deploy shell script. It reproduces the
// spec-task agent workspace layout EXACTLY so a project's .helix/startup.sh
// behaves identically in both contexts — no script can work in one and fail in
// the other:
//   - the app code is cloned into its own dir ($CODE = /workspace/<repo>),
//   - the helix-specs branch is checked out as a SIBLING git worktree
//     ($SPECS = /workspace/helix-specs) — never a subdir of the code, so
//     `dirname "$0"/..` is the helix-specs worktree in both contexts (matching
//     helix-run-startup-script.sh), not the code dir,
//   - startup.sh is invoked with CWD = the code dir and
//     $0 = $SPECS/.helix/startup.sh.
//
// It prepares the new checkout before stopping any previously-launched app
// (tracked via a pidfile under /data), then starts the replacement. This keeps
// the old app serving when repository preparation fails while guaranteeing a
// single writer of the durable /data dir during startup. The app is launched
// in its own session (setsid) so we can stop its whole process group on the
// next deploy. It receives HELIX_WEB_SERVICE_PORT and
// HELIX_WEB_SERVICE_DATA_DIR=/data — apps put their database/uploads under the
// latter so state survives redeploys and reboots.
// deployedSHAMarker prefixes the line on which the deploy script reports the
// commit it checked out.
const deployedSHAMarker = "HELIX_DEPLOYED_SHA="

func deployScript(cloneURL, sha, defaultBranch, codeDir string, containerPort int) string {
	code := "/workspace/" + codeDir
	// No SHA means the tip of the default branch. The fetch alone only moves
	// origin/*, so it must be checked out explicitly or a redeploy rebuilds
	// whatever the first clone left in the worktree.
	ref := "origin/HEAD"
	if defaultBranch != "" {
		ref = "origin/" + defaultBranch
	}
	if sha != "" {
		ref = sha
	}
	checkout := "git -c safe.directory=" + shellEscape(code) + " -C " + shellEscape(code) + " checkout --force --detach " + shellEscape(ref)
	return strings.Join([]string{
		"set -e",
		"mkdir -p /data /workspace",
		"PIDFILE=/data/.helix-webservice.pid",
		"LOGFILE=/data/.helix-webservice.log",
		"CODE=" + shellEscape(code),
		"SPECS=/workspace/helix-specs",
		// Embed the deploy token (passed via env, not the script string) into
		// the clone URL so git can authenticate to Helix's private git server.
		"CLONE_URL=" + shellEscape(cloneURL),
		`if [ -n "${HELIX_GIT_TOKEN:-}" ]; then CLONE_URL=$(printf '%s' "$CLONE_URL" | sed -E "s#^(https?://)#\1api:${HELIX_GIT_TOKEN}@#"); fi`,
		// Clone the app code into its own dir on first run; refresh origin (the
		// previous deploy's token was revoked) otherwise.
		`if [ ! -d "$CODE/.git" ]; then`,
		`  git clone --depth 50 "$CLONE_URL" "$CODE"`,
		`else`,
		`  git -c safe.directory="$CODE" -C "$CODE" remote set-url origin "$CLONE_URL"`,
		`fi`,
		`git -c safe.directory="$CODE" -C "$CODE" fetch --all`,
		// The deploy owns this checkout, but someone may have hand-edited it
		// (e.g. a hotfix rebuilt in place). A plain checkout then refuses to
		// switch, and every deploy and recovery fails until someone notices —
		// we-find.ai was down for an hour on 2026-12-03 that way. Keep the
		// edits as a patch under /data and log them, then force the checkout.
		`if ! git -c safe.directory="$CODE" -C "$CODE" diff --quiet HEAD 2>/dev/null; then`,
		`  PATCH="/data/.helix-webservice-discarded-$(date -u +%Y%m%dT%H%M%SZ).patch"`,
		`  git -c safe.directory="$CODE" -C "$CODE" diff HEAD >"$PATCH" || true`,
		`  echo "WARNING: discarding local changes to the deployed checkout (saved to $PATCH):" >&2`,
		`  git -c safe.directory="$CODE" -C "$CODE" diff --stat HEAD >&2 || true`,
		`fi`,
		checkout,
		`echo "` + deployedSHAMarker + `$(git -c safe.directory="$CODE" -C "$CODE" rev-parse HEAD)"`,
		// The startup script is sourced exclusively from the project's
		// helix-specs branch (its canonical Helix-metadata branch) — never from
		// the deployed app branch — so there is a single definition of how the
		// project boots. Check it out as a SIBLING worktree of the code,
		// detached at the fetched tip so redeploys never hit a branch-checkout
		// conflict; remove any stale worktree first. Shallow clone implies
		// --single-branch, so helix-specs must be fetched explicitly.
		`git -c safe.directory="$CODE" -C "$CODE" worktree remove --force "$SPECS" 2>/dev/null || true`,
		`rm -rf "$SPECS"`,
		`git -c safe.directory="$CODE" -C "$CODE" fetch --depth 1 origin helix-specs`,
		`git -c safe.directory="$CODE" -C "$CODE" worktree add --force --detach "$SPECS" FETCH_HEAD`,
		`if [ ! -f "$SPECS/.helix/startup.sh" ]; then`,
		`  echo 'No .helix/startup.sh found on the helix-specs branch' >&2; exit 2`,
		`fi`,
		`chmod +x "$SPECS/.helix/startup.sh" 2>/dev/null || true`,
		`STARTUP_USER=()`,
		`if [ "${HELIX_ROOTLESS_CONTAINER_ENGINE:-}" = "1" ]; then`,
		`  chown -hR retro:retro "$CODE" "$SPECS"`,
		// A build run by hand as root leaves root-owned files in retro's
		// buildx state, and every later `docker compose build` as retro then
		// fails with "permission denied" (we-find.ai, 2026-11-27 onwards).
		`  if [ -d /home/retro/.docker ]; then chown -hR retro:retro /home/retro/.docker; fi`,
		`  STARTUP_USER=(gosu retro env HOME=/home/retro USER=retro LOGNAME=retro XDG_RUNTIME_DIR=/run/user/1000)`,
		`fi`,
		// Stop the previous app only after the replacement checkout is ready.
		// setsid made it a group leader, so PID == PGID and `kill -- -PID`
		// stops the group.
		`if [ -f "$PIDFILE" ]; then`,
		`  OLDPID=$(cat "$PIDFILE" 2>/dev/null || true)`,
		`  if [ -n "$OLDPID" ]; then`,
		`    kill -TERM -"$OLDPID" 2>/dev/null || kill -TERM "$OLDPID" 2>/dev/null || true`,
		`    for _ in $(seq 1 30); do kill -0 "$OLDPID" 2>/dev/null || break; sleep 1; done`,
		`    kill -KILL -"$OLDPID" 2>/dev/null || true`,
		`  fi`,
		`  rm -f "$PIDFILE"`,
		"fi",
		// Invoke exactly like the spec-task runner (helix-run-startup-script.sh):
		// CWD = code root, $0 = the sibling helix-specs worktree. setsid → own
		// process group for a clean stop on the next deploy.
		`cd "$CODE"`,
		fmt.Sprintf(`setsid "${STARTUP_USER[@]}" env HELIX_WEB_SERVICE_PORT=%d HELIX_WEB_SERVICE_DATA_DIR=/data bash "$SPECS/.helix/startup.sh" >"$LOGFILE" 2>&1 &`, containerPort),
		`echo $! > "$PIDFILE"`,
	}, "\n")
}

// waitForReady polls the container's configured port via the existing
// hydra proxy path until any HTTP response comes back, or until the
// deadline. "Listener present" is the readiness contract — we don't
// care whether the app returns 200 or 503, only that something is
// bound to the port and able to answer.
func (c *Controller) waitForReady(ctx context.Context, projectID, deployID, sandboxID string, port int) error {
	sb, err := c.sandboxes.Get(ctx, sandboxID)
	if err != nil {
		return fmt.Errorf("get sandbox: %w", err)
	}
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return err
	}

	return c.waitForReadyProbe(ctx, sandboxID, port, func(probeCtx context.Context, sandboxID string, port int) error {
		current, err := c.isCurrentDeploy(probeCtx, projectID, deployID)
		if err != nil {
			return fmt.Errorf("check current deploy: %w", err)
		}
		if !current {
			return errDeploySuperseded
		}
		return hydraClient.ProbeDevContainerPort(probeCtx, sandboxID, port)
	})
}

func (c *Controller) waitForReadyProbe(ctx context.Context, sandboxID string, port int, probe func(context.Context, string, int) error) error {
	deadline := time.Now().Add(c.readinessWait)
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := probe(probeCtx, sandboxID, port)
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, errDeploySuperseded) {
			return err
		}
		if errors.Is(err, hydra.ErrDevContainerNotFound) {
			return fmt.Errorf("sandbox disappeared during readiness: %w", err)
		}
		lastErr = err

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.readinessPoll):
		}
	}
	// User-facing message: don't leak the raw hydra/proxy error (it carries
	// internal container IPs). Log the detail; tell the user what happened and
	// where to look. The deploy log is surfaced in the Web Service tab.
	if lastErr != nil {
		log.Warn().Err(lastErr).Str("sandbox_id", sandboxID).Int("port", port).
			Msg("web service: app never bound to its port within the readiness window")
	}
	return fmt.Errorf("the app never started listening on port %d (waited %s). "+
		"This usually means the stack failed to build or crashed on startup, or it binds a "+
		"different port. Check the deploy logs in the Web Service tab for the cause", port, c.readinessWait)
}

// resolvePrimaryRepo finds the project's primary git repository.
func (c *Controller) resolvePrimaryRepo(ctx context.Context, project *types.Project) (*types.GitRepository, error) {
	if project.DefaultRepoID == "" {
		return nil, errors.New("project has no primary repository configured")
	}
	return c.store.GetGitRepository(ctx, project.DefaultRepoID)
}

func (c *Controller) markBuilding(ctx context.Context, deployID string) error {
	return c.store.UpdateWebServiceDeploy(ctx, deployID, map[string]interface{}{
		"status": types.WebServiceDeployStatusBuilding,
	})
}

func (c *Controller) projectMutex(locks *sync.Map, projectID string) *sync.Mutex {
	lock, _ := locks.LoadOrStore(projectID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (c *Controller) isCurrentDeploy(ctx context.Context, projectID, deployID string) (bool, error) {
	deploys, err := c.store.ListWebServiceDeploys(ctx, projectID, 1)
	if err != nil {
		return false, err
	}
	return len(deploys) > 0 && deploys[0].ID == deployID, nil
}

func (c *Controller) markBuildingIfCurrent(ctx context.Context, projectID, deployID string) error {
	stateLock := c.projectMutex(&c.deployStateLocks, projectID)
	stateLock.Lock()
	defer stateLock.Unlock()
	current, err := c.isCurrentDeploy(ctx, projectID, deployID)
	if err != nil {
		return err
	}
	if !current {
		return errDeploySuperseded
	}
	return c.markBuilding(ctx, deployID)
}

func (c *Controller) markFailedIfCurrent(ctx context.Context, projectID, deployID, sandboxID, errMsg string) {
	stateLock := c.projectMutex(&c.deployStateLocks, projectID)
	stateLock.Lock()
	defer stateLock.Unlock()
	current, err := c.isCurrentDeploy(ctx, projectID, deployID)
	if err != nil {
		log.Warn().Err(err).Str("deploy_id", deployID).Msg("failed to check current deploy before marking failed")
		return
	}
	if current {
		c.markFailed(ctx, deployID, sandboxID, errMsg)
	}
}

func (c *Controller) markLiveIfCurrent(ctx context.Context, projectID, deployID, sandboxID string) {
	stateLock := c.projectMutex(&c.deployStateLocks, projectID)
	stateLock.Lock()
	defer stateLock.Unlock()
	current, err := c.isCurrentDeploy(ctx, projectID, deployID)
	if err != nil {
		log.Warn().Err(err).Str("deploy_id", deployID).Msg("failed to check current deploy before marking live")
		return
	}
	if !current {
		return
	}
	if err := c.store.SetActiveWebServiceSandbox(ctx, projectID, sandboxID); err != nil {
		c.markFailed(ctx, deployID, sandboxID, fmt.Sprintf("set active sandbox: %s", err))
		return
	}
	c.markLive(ctx, deployID, sandboxID)
	c.markSupersededPrevious(ctx, deployID, projectID)
}

func (c *Controller) markFailed(ctx context.Context, deployID, sandboxID, errMsg string) {
	now := time.Now()
	updates := map[string]interface{}{
		"status":      types.WebServiceDeployStatusFailed,
		"error":       errMsg,
		"finished_at": &now,
	}
	if sandboxID != "" {
		updates["sandbox_id"] = sandboxID
	}
	if err := c.store.UpdateWebServiceDeploy(ctx, deployID, updates); err != nil {
		log.Warn().Err(err).Str("deploy_id", deployID).Msg("failed to mark deploy failed")
	}
	log.Warn().Str("deploy_id", deployID).Str("error", errMsg).Msg("web service deploy failed")
}

func (c *Controller) markLive(ctx context.Context, deployID, sandboxID string) {
	now := time.Now()
	if err := c.store.UpdateWebServiceDeploy(ctx, deployID, map[string]interface{}{
		"status":      types.WebServiceDeployStatusLive,
		"sandbox_id":  sandboxID,
		"finished_at": &now,
	}); err != nil {
		log.Warn().Err(err).Str("deploy_id", deployID).Msg("failed to mark deploy live")
	}
}

// markSupersededPrevious flips any prior live deploys for this project
// to status=superseded so the deploys list shows exactly one live row.
func (c *Controller) markSupersededPrevious(ctx context.Context, currentDeployID, projectID string) {
	deploys, err := c.store.ListWebServiceDeploys(ctx, projectID, 50)
	if err != nil {
		log.Warn().Err(err).Msg("failed to list deploys for supersede pass")
		return
	}
	for _, d := range deploys {
		if d.ID == currentDeployID || d.Status != types.WebServiceDeployStatusLive {
			continue
		}
		if err := c.store.UpdateWebServiceDeploy(ctx, d.ID, map[string]interface{}{
			"status": types.WebServiceDeployStatusSuperseded,
		}); err != nil {
			log.Warn().Err(err).Str("deploy_id", d.ID).Msg("failed to mark prior deploy superseded")
		}
	}
}

// shellEscape returns a single-quoted string safe for /bin/sh.
func shellEscape(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Teardown removes a project's web service for good: its public routes, its
// sandbox (container and row), and its enabled state, so the health monitor
// stops watching it. Deleting a project calls it; without it the container
// and its public hostname outlived the project.
func (c *Controller) Teardown(ctx context.Context, projectID string) error {
	state, err := c.store.GetProjectWebServiceState(ctx, projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("get web service state: %w", err)
	}
	if err := c.store.DeleteVHostRoutesByTarget(ctx, types.VHostTargetProjectWebService, projectID); err != nil {
		return fmt.Errorf("delete web service routes: %w", err)
	}
	if state.ActiveSandboxID != "" {
		if err := c.sandboxes.Delete(ctx, state.ActiveSandboxID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("delete web service sandbox %s: %w", state.ActiveSandboxID, err)
		}
	}
	state.Enabled = false
	state.ActiveSandboxID = ""
	if err := c.store.UpsertProjectWebServiceState(ctx, state); err != nil {
		return fmt.Errorf("disable web service state: %w", err)
	}
	return nil
}
