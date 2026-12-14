package hydra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/rs/zerolog/log"
)

// ErrSessionDestroyed is returned by CreateDevContainer for a session that
// DestroyDevContainer has torn down. Session ids are never reused, so a create
// that arrives (or finishes) after the destroy is always stale.
var ErrSessionDestroyed = errors.New("session was destroyed")

const (
	destroyedSessionTTL = time.Hour
	// destroyCreateWait bounds how long a destroy waits for an in-flight
	// create of the same session to return after cancelling it. Docker calls
	// do not always honour ctx, so the create checks both its cancelled context
	// and the session fence around ContainerStart.
	destroyCreateWait = 60 * time.Second
)

type inflightCreate struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// beginCreate registers a create for sessionID and returns the context it must
// run under. Destroying the session cancels that context. end must be called
// when the create returns.
func (dm *DevContainerManager) beginCreate(ctx context.Context, sessionID string) (context.Context, func(), error) {
	dm.fenceMu.Lock()
	defer dm.fenceMu.Unlock()
	if dm.destroyedLocked(sessionID) {
		return nil, nil, fmt.Errorf("%w: %s", ErrSessionDestroyed, sessionID)
	}
	if dm.inflightCreates == nil {
		dm.inflightCreates = make(map[string]map[*inflightCreate]struct{})
	}
	createCtx, cancel := context.WithCancel(ctx)
	c := &inflightCreate{cancel: cancel, done: make(chan struct{})}
	if dm.inflightCreates[sessionID] == nil {
		dm.inflightCreates[sessionID] = make(map[*inflightCreate]struct{})
	}
	dm.inflightCreates[sessionID][c] = struct{}{}
	return createCtx, func() {
		dm.fenceMu.Lock()
		delete(dm.inflightCreates[sessionID], c)
		if len(dm.inflightCreates[sessionID]) == 0 {
			delete(dm.inflightCreates, sessionID)
		}
		dm.fenceMu.Unlock()
		cancel()
		close(c.done)
	}, nil
}

// fenceCreates blocks new creates, cancels in-flight creates, and waits
// (bounded) for them to return. The returned function commits the tombstone
// when deletion succeeds or releases this destroy attempt when it fails.
func (dm *DevContainerManager) fenceCreates(ctx context.Context, sessionID string) func(bool) {
	dm.fenceMu.Lock()
	if dm.destroyedSessions == nil {
		dm.destroyedSessions = make(map[string]time.Time)
	}
	if dm.activeDestroys == nil {
		dm.activeDestroys = make(map[string]int)
	}
	now := time.Now()
	for id, at := range dm.destroyedSessions {
		if now.Sub(at) > destroyedSessionTTL {
			delete(dm.destroyedSessions, id)
		}
	}
	dm.activeDestroys[sessionID]++
	var pending []*inflightCreate
	for c := range dm.inflightCreates[sessionID] {
		pending = append(pending, c)
	}
	dm.fenceMu.Unlock()

	if len(pending) > 0 {
		log.Info().Str("session_id", sessionID).Int("creates", len(pending)).Msg("Destroy is cancelling in-flight creates of the session")
		timeout := time.NewTimer(destroyCreateWait)
		defer timeout.Stop()
		for _, c := range pending {
			c.cancel()
		}
	waitForCreates:
		for _, c := range pending {
			select {
			case <-c.done:
			case <-timeout.C:
				log.Warn().Str("session_id", sessionID).Msg("In-flight create did not return in time; it will remove its own container")
				break waitForCreates
			case <-ctx.Done():
				break waitForCreates
			}
		}
	}

	return func(committed bool) {
		dm.fenceMu.Lock()
		defer dm.fenceMu.Unlock()
		if committed {
			dm.destroyedSessions[sessionID] = time.Now()
		}
		dm.activeDestroys[sessionID]--
		if dm.activeDestroys[sessionID] == 0 {
			delete(dm.activeDestroys, sessionID)
		}
	}
}

func (dm *DevContainerManager) sessionDestroyed(sessionID string) bool {
	dm.fenceMu.Lock()
	defer dm.fenceMu.Unlock()
	return dm.destroyedLocked(sessionID)
}

func (dm *DevContainerManager) destroyedLocked(sessionID string) bool {
	if dm.activeDestroys[sessionID] > 0 {
		return true
	}
	at, ok := dm.destroyedSessions[sessionID]
	return ok && time.Since(at) <= destroyedSessionTTL
}

// abortIfDestroyed is called around ContainerStart. If the session was
// destroyed or the create was cancelled meanwhile, it force-removes
// containerID (when set) and fails the create, so a stale create never leaves
// a container behind.
func (dm *DevContainerManager) abortIfDestroyed(ctx context.Context, dockerClient *client.Client, sessionID, containerID string) error {
	destroyed := dm.sessionDestroyed(sessionID)
	if !destroyed && ctx.Err() == nil {
		return nil
	}
	if containerID != "" {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := dockerClient.ContainerRemove(cleanupCtx, containerID, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
			if destroyed {
				return fmt.Errorf("%w: %s, and removing its container %s failed: %v", ErrSessionDestroyed, sessionID, containerID, err)
			}
			return fmt.Errorf("%w, and removing container %s failed: %v", ctx.Err(), containerID, err)
		}
		log.Warn().Str("session_id", sessionID).Str("container_id", containerID).Msg("Removed container after its create was cancelled or session was destroyed")
	}
	if destroyed {
		return fmt.Errorf("%w: %s", ErrSessionDestroyed, sessionID)
	}
	return ctx.Err()
}
