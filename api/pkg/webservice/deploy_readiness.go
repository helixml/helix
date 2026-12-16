package webservice

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

var errPreviousGenerationActive = errors.New("previous service generation is still listening")

type serviceGeneration struct {
	dockerIDs      map[string]struct{}
	listenerInodes map[string]struct{}
}

func (g serviceGeneration) empty() bool {
	return len(g.dockerIDs) == 0 && len(g.listenerInodes) == 0
}

func (g serviceGeneration) replacedBy(next serviceGeneration) bool {
	if len(g.dockerIDs) > 0 {
		for id := range g.dockerIDs {
			if _, found := next.dockerIDs[id]; found {
				return false
			}
		}
		if len(next.dockerIDs) > 0 {
			return true
		}
	}
	for inode := range g.listenerInodes {
		if _, found := next.listenerInodes[inode]; found {
			return false
		}
	}
	return len(next.listenerInodes) > 0 || len(next.dockerIDs) > 0
}

func (g serviceGeneration) sameAs(other serviceGeneration) bool {
	if len(g.dockerIDs) > 0 || len(other.dockerIDs) > 0 {
		return sameIDs(g.dockerIDs, other.dockerIDs)
	}
	return sameIDs(g.listenerInodes, other.listenerInodes)
}

func sameIDs(a, b map[string]struct{}) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for id := range a {
		if _, found := b[id]; !found {
			return false
		}
	}
	return true
}

func probeServiceReplacement(
	ctx context.Context,
	previous serviceGeneration,
	inspect func() (serviceGeneration, error),
	probeHTTP func() error,
) error {
	inspectGeneration := func(stage string) (serviceGeneration, error) {
		generation, err := inspect()
		if err == nil {
			return generation, nil
		}
		if probeErr := probeHTTP(); errors.Is(probeErr, hydra.ErrDevContainerNotFound) {
			return serviceGeneration{}, probeErr
		}
		return serviceGeneration{}, fmt.Errorf("%s service generation: %w", stage, err)
	}

	generation, err := inspectGeneration("inspect")
	if err != nil {
		return err
	}
	if !previous.replacedBy(generation) {
		return errPreviousGenerationActive
	}
	if err := probeHTTP(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	confirmed, err := inspectGeneration("reinspect")
	if err != nil {
		return err
	}
	if !previous.replacedBy(confirmed) {
		return fmt.Errorf("%w: answered during replacement readiness", errPreviousGenerationActive)
	}
	if !generation.sameAs(confirmed) {
		return errors.New("replacement service generation changed during readiness")
	}
	return nil
}

func probeExpectedGeneration(
	ctx context.Context,
	expected serviceGeneration,
	inspect func() (serviceGeneration, error),
	probeHTTP func() error,
) error {
	generation, err := inspect()
	if err != nil || !expected.sameAs(generation) {
		return errors.New("expected service generation is not listening")
	}
	if err := probeHTTP(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	generation, err = inspect()
	if err != nil || !expected.sameAs(generation) {
		return errors.New("expected service generation changed during readiness")
	}
	return nil
}

func (c *Controller) generationHealthy(ctx context.Context, sb *types.Sandbox, port int, expected serviceGeneration) bool {
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return probeExpectedGeneration(
		probeCtx,
		expected,
		func() (serviceGeneration, error) { return c.serviceGeneration(probeCtx, sb, port) },
		func() error { return hydraClient.ProbeDevContainerPort(probeCtx, sb.ID, port) },
	) == nil
}

func (c *Controller) captureServiceGeneration(ctx context.Context, sb *types.Sandbox, port int) (serviceGeneration, error) {
	generation, err := c.serviceGeneration(ctx, sb, port)
	if err != nil || !generation.empty() {
		return generation, err
	}
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return serviceGeneration{}, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := hydraClient.ProbeDevContainerPort(probeCtx, sb.ID, port); err == nil {
		return serviceGeneration{}, errors.New("the current listener answered HTTP but its generation could not be identified")
	}
	return generation, nil
}

func (c *Controller) serviceGeneration(ctx context.Context, sb *types.Sandbox, port int) (serviceGeneration, error) {
	hydraClient, err := c.sandboxes.HydraClient(sb)
	if err != nil {
		return serviceGeneration{}, err
	}
	commandCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := hydraClient.RunSandboxCommand(commandCtx, sb.ID, &hydra.ExecRequest{
		SandboxID:      sb.ID,
		Cmd:            "/bin/bash",
		Args:           []string{"-c", serviceGenerationScript, "generation", strconv.Itoa(port)},
		Cwd:            "/",
		TimeoutSeconds: 4,
	})
	if err != nil {
		return serviceGeneration{}, err
	}
	if resp == nil {
		return serviceGeneration{}, errors.New("no response from sandbox")
	}
	if resp.ExitCode != nil && *resp.ExitCode != 0 {
		return serviceGeneration{}, fmt.Errorf("generation inspection exited %d: %s", *resp.ExitCode, strings.TrimSpace(resp.Stderr))
	}

	generation := serviceGeneration{
		dockerIDs:      map[string]struct{}{},
		listenerInodes: map[string]struct{}{},
	}
	for _, line := range strings.Split(resp.Stdout, "\n") {
		kind, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found || value == "" {
			continue
		}
		switch kind {
		case "docker_id":
			generation.dockerIDs[value] = struct{}{}
		case "listener_inode":
			generation.listenerInodes[value] = struct{}{}
		}
	}
	return generation, nil
}

const serviceGenerationScript = `set -e
PORT="$1"
PORT_HEX=$(printf '%04X' "$PORT")
if [ "${HELIX_ROOTLESS_CONTAINER_ENGINE:-}" = 1 ]; then
  docker_mode=retro
  docker_ids=$(gosu retro env HOME=/home/retro USER=retro LOGNAME=retro XDG_RUNTIME_DIR=/run/user/1000 docker ps -q --no-trunc)
else
  docker_mode=root
  docker_ids=$(docker ps -q --no-trunc)
fi
run_docker() {
  if [ "$docker_mode" = retro ]; then
    gosu retro env HOME=/home/retro USER=retro LOGNAME=retro XDG_RUNTIME_DIR=/run/user/1000 docker "$@"
  else
    docker "$@"
  fi
}
if [ -n "$docker_ids" ]; then
  docker_ports=$(run_docker inspect --format '{{.Id}}{{range $container_port, $bindings := .NetworkSettings.Ports}}{{range $bindings}} {{.HostPort}}/{{$container_port}}{{end}}{{end}}' $docker_ids)
  while read -r id ports; do
    for binding in $ports; do
      case "$binding" in
      "$PORT/"*"/tcp")
        echo "docker_id=$id"
        break
        ;;
      esac
    done
  done <<EOF
$docker_ports
EOF
fi
for table in /proc/net/tcp /proc/net/tcp6; do
  [ -r "$table" ] || continue
  awk -v port="$PORT_HEX" 'NR > 1 { split($2, addr, ":"); if (toupper(addr[2]) == port && $4 == "0A" && $10 != "0") print "listener_inode=" $10 }' "$table"
done`

func (c *Controller) waitForReady(ctx context.Context, projectID, deployID, sandboxID string, port int, previousGeneration serviceGeneration) error {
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
		return probeServiceReplacement(
			probeCtx,
			previousGeneration,
			func() (serviceGeneration, error) { return c.serviceGeneration(probeCtx, sb, port) },
			func() error { return hydraClient.ProbeDevContainerPort(probeCtx, sandboxID, port) },
		)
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

		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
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
	if lastErr != nil {
		log.Warn().Err(lastErr).Str("sandbox_id", sandboxID).Int("port", port).
			Msg("web service replacement did not become ready within the readiness window")
	}
	err := fmt.Errorf("the replacement app did not take over port %d within %s. "+
		"This usually means the stack failed to build or crashed on startup, kept serving the previous app, or binds a "+
		"different port. Check the deploy logs in the Web Service tab for the cause", port, c.readinessWait)
	if errors.Is(lastErr, errPreviousGenerationActive) {
		return fmt.Errorf("%w: %v", errPreviousGenerationActive, err)
	}
	return err
}
