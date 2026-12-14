package hydra

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/docker/docker/client"
	"github.com/stretchr/testify/require"
)

// isolateDestroy points every on-host path DestroyDevContainer touches at a
// temp dir, on a host without ZFS.
func isolateDestroy(t *testing.T) {
	t.Helper()
	resetZFSState()
	zfsAvailableOnce.Do(func() {})
	t.Cleanup(resetZFSState)
	root := t.TempDir()
	oldSessions, oldDisks := sessionsBaseDir, instanceDisksBaseDir
	sessionsBaseDir = filepath.Join(root, "container-docker-sessions")
	instanceDisksBaseDir = filepath.Join(root, "instance-disks")
	t.Cleanup(func() { sessionsBaseDir, instanceDisksBaseDir = oldSessions, oldDisks })
}

func (f *fakeDocker) running(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	return c != nil && c.running
}

// The 2026-12-08 incident: a create for the old session was in flight when the
// session was destroyed. It finished afterwards and started a container that
// held the bot home, so every start of the bot's new session failed with
// "bot home is in use". The destroy must stop that create, and the new
// session must then be able to bind the home.
func TestDestroyDuringCreateLeavesNoContainerHoldingBotHome(t *testing.T) {
	useTempWorkspaces(t)
	isolateDestroy(t)
	fd, socket := newFakeDocker(t)
	dm := newReservationManager(t, socket)
	_, err := prepareBotHome(spec(BotHomeExpectNew), "ses_seed")
	require.NoError(t, err)

	oldReq := botHomeRequest(t, "ses_old", socket, BotHomeExpectExisting)
	release := make(chan struct{})
	fd.blockCreate[oldReq.ContainerName] = release
	createErr := make(chan error, 1)
	go func() { _, err := dm.CreateDevContainer(context.Background(), oldReq); createErr <- err }()
	require.Equal(t, oldReq.ContainerName, <-fd.createdCh)

	_, err = dm.DestroyDevContainer(context.Background(), "ses_old", "")
	require.NoError(t, err)
	select {
	case err := <-createErr:
		require.Error(t, err, "the in-flight create must fail once its session is destroyed")
	case <-time.After(5 * time.Second):
		t.Fatal("destroy returned while the in-flight create was still running")
	}
	close(release) // Docker finishes the create the client gave up on.

	require.Eventually(t, func() bool { return !fd.running(oldReq.ContainerName) }, time.Second, 10*time.Millisecond)
	_, err = dm.CreateDevContainer(context.Background(), botHomeRequest(t, "ses_new", socket, BotHomeExpectExisting))
	require.NoError(t, err, "the bot's new session must be able to bind its home")
}

// Docker calls do not always honour cancellation. If a create gets past the
// Docker call after its session was destroyed, it must remove its own
// container instead of starting it.
func TestCreateFinishingAfterDestroyRemovesItsContainer(t *testing.T) {
	useTempWorkspaces(t)
	fd, socket := newFakeDocker(t)
	dm := newReservationManager(t, socket)
	_, err := prepareBotHome(spec(BotHomeExpectNew), "ses_seed")
	require.NoError(t, err)

	req := botHomeRequest(t, "ses_old", socket, BotHomeExpectExisting)
	release := make(chan struct{})
	fd.blockCreate[req.ContainerName] = release
	createErr := make(chan error, 1)
	go func() { _, err := dm.CreateDevContainer(context.Background(), req); createErr <- err }()
	<-fd.createdCh

	// Tombstone only, no cancel: as if the destroy's cancel did not reach
	// the Docker call in time.
	dm.fenceMu.Lock()
	dm.destroyedSessions = map[string]time.Time{"ses_old": time.Now()}
	dm.fenceMu.Unlock()
	close(release)

	require.ErrorIs(t, <-createErr, ErrSessionDestroyed)
	fd.mu.Lock()
	_, exists := fd.containers[req.ContainerName]
	fd.mu.Unlock()
	require.False(t, exists, "the container of a destroyed session must be removed")
}

func TestCreateOfDestroyedSessionIsRefused(t *testing.T) {
	useTempWorkspaces(t)
	isolateDestroy(t)
	fd, socket := newFakeDocker(t)
	dm := newReservationManager(t, socket)

	_, err := dm.DestroyDevContainer(context.Background(), "ses_old", "")
	require.NoError(t, err)
	_, err = dm.CreateDevContainer(context.Background(), botHomeRequest(t, "ses_old", socket, BotHomeExpectNew))
	require.ErrorIs(t, err, ErrSessionDestroyed)
	require.Zero(t, fd.createCount())

	// A plain stop is not a destroy: the session can start again.
	_, err = dm.DeleteDevContainer(context.Background(), "ses_other")
	require.NoError(t, err)
	_, err = dm.CreateDevContainer(context.Background(), botHomeRequest(t, "ses_other", socket, BotHomeExpectNew))
	require.NoError(t, err)
}

func TestFailedDestroyAllowsCreateRetry(t *testing.T) {
	useTempWorkspaces(t)
	isolateDestroy(t)
	fd, socket := newFakeDocker(t)
	dm := newReservationManager(t, socket)

	req := botHomeRequest(t, "ses_retry", socket, BotHomeExpectNew)
	_, err := dm.CreateDevContainer(context.Background(), req)
	require.NoError(t, err)

	fd.failRemove = true
	_, err = dm.DestroyDevContainer(context.Background(), req.SessionID, "")
	require.ErrorContains(t, err, "device or resource busy")

	fd.failRemove = false
	_, err = dm.CreateDevContainer(context.Background(), req)
	require.NoError(t, err, "a failed destroy must not block the session's next create")
}

func TestOverlappingDestroyKeepsFenceUntilAllAttemptsFinish(t *testing.T) {
	dm := &DevContainerManager{}

	failed := dm.fenceCreates(context.Background(), "ses_overlap")
	succeeded := dm.fenceCreates(context.Background(), "ses_overlap")
	failed(false)

	_, _, err := dm.beginCreate(context.Background(), "ses_overlap")
	require.ErrorIs(t, err, ErrSessionDestroyed, "the other active destroy must keep the provisional fence")

	succeeded(true)
	_, _, err = dm.beginCreate(context.Background(), "ses_overlap")
	require.ErrorIs(t, err, ErrSessionDestroyed, "a successful overlapping destroy must commit the fence")

	succeededFirst := dm.fenceCreates(context.Background(), "ses_success_first")
	failedSecond := dm.fenceCreates(context.Background(), "ses_success_first")
	succeededFirst(true)
	failedSecond(false)
	_, _, err = dm.beginCreate(context.Background(), "ses_success_first")
	require.ErrorIs(t, err, ErrSessionDestroyed, "a later failure must not clear an earlier successful destroy's fence")
}

func TestFailedDestroyDoesNotReviveCanceledCreate(t *testing.T) {
	fd, socket := newFakeDocker(t)
	dm := newReservationManager(t, socket)
	createCtx, endCreate, err := dm.beginCreate(context.Background(), "ses_stale")
	require.NoError(t, err)

	finishCh := make(chan func(bool), 1)
	go func() {
		finishCh <- dm.fenceCreates(context.Background(), "ses_stale")
	}()
	require.Eventually(t, func() bool { return createCtx.Err() != nil }, time.Second, 10*time.Millisecond)
	endCreate()
	finish := <-finishCh
	finish(false)

	fd.containers["stale"] = &fakeContainer{name: "stale", running: true}
	dockerClient, err := client.NewClientWithOpts(client.WithHost("unix://"+socket), client.WithAPIVersionNegotiation())
	require.NoError(t, err)
	defer dockerClient.Close()

	err = dm.abortIfDestroyed(createCtx, dockerClient, "ses_stale", "stale")
	require.ErrorIs(t, err, context.Canceled)
	fd.mu.Lock()
	_, exists := fd.containers["stale"]
	fd.mu.Unlock()
	require.False(t, exists, "a fenced create must remove its container after a failed destroy rolls back the session fence")
}

func TestFenceCancelsAllCreatesWhenDestroyContextIsDone(t *testing.T) {
	dm := &DevContainerManager{}
	firstCtx, endFirst, err := dm.beginCreate(context.Background(), "ses_cancel_all")
	require.NoError(t, err)
	defer endFirst()
	secondCtx, endSecond, err := dm.beginCreate(context.Background(), "ses_cancel_all")
	require.NoError(t, err)
	defer endSecond()

	destroyCtx, cancelDestroy := context.WithCancel(context.Background())
	cancelDestroy()
	finish := dm.fenceCreates(destroyCtx, "ses_cancel_all")
	finish(false)

	require.ErrorIs(t, firstCtx.Err(), context.Canceled)
	require.ErrorIs(t, secondCtx.Err(), context.Canceled)
}

// Hydra answers a bot home conflict with 409 and the holding session, and the
// client turns that back into a *BotHomeInUseError.
func TestCreateBotHomeConflictRoundTrip(t *testing.T) {
	useTempWorkspaces(t)
	fd, socket := newFakeDocker(t)
	dm := newReservationManager(t, socket)
	_, err := prepareBotHome(spec(BotHomeExpectNew), "ses_seed")
	require.NoError(t, err)
	_, err = dm.CreateDevContainer(context.Background(), botHomeRequest(t, "ses_holder", socket, BotHomeExpectExisting))
	require.NoError(t, err)
	require.True(t, fd.running("headless-external-holder"))

	body, err := json.Marshal(botHomeRequest(t, "ses_new", socket, BotHomeExpectExisting))
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	(&Server{devContainerManager: dm}).handleCreateDevContainer(rec, httptest.NewRequest(http.MethodPost, "/api/v1/dev-containers", bytes.NewReader(body)))
	require.Equal(t, http.StatusConflict, rec.Code)

	err = createDevContainerError(&APIError{StatusCode: rec.Code, Body: rec.Body.Bytes()})
	var inUse *BotHomeInUseError
	require.ErrorAs(t, err, &inUse)
	require.ErrorIs(t, err, ErrBotHomeInUse)
	require.Equal(t, "ses_holder", inUse.HolderSessionID)
	require.Equal(t, BotHomeKey(testOrg, testBot), inUse.Key)

	// Any other failure keeps its original error.
	other := &APIError{StatusCode: http.StatusInternalServerError, Body: []byte("boom")}
	require.Same(t, error(other), createDevContainerError(other))
}

// GC backstop: a running container that holds a bot home for a session the
// database no longer lists is removed, even though hydra may still track it.
// Live sessions' containers and containers without a bot home are kept.
func TestReapOrphanBotHomeContainers(t *testing.T) {
	fd, socket := newFakeDocker(t)
	home := BotHomeKey(testOrg, testBot)
	fd.containers["headless-external-dead"] = &fakeContainer{name: "headless-external-dead", running: true,
		labels: map[string]string{containerSessionIDLabel: "ses_dead", containerBotHomeLabel: home}}
	fd.containers["headless-external-live"] = &fakeContainer{name: "headless-external-live", running: true,
		labels: map[string]string{containerSessionIDLabel: "ses_live", containerBotHomeLabel: home}}
	fd.containers["ubuntu-external-plain"] = &fakeContainer{name: "ubuntu-external-plain", running: true,
		labels: map[string]string{containerSessionIDLabel: "ses_plain"}}
	dockerClient, err := client.NewClientWithOpts(client.WithHost("unix://"+socket), client.WithAPIVersionNegotiation())
	require.NoError(t, err)
	defer dockerClient.Close()

	live := map[string]bool{"ses_live": true}
	require.Equal(t, []string{"headless-external-dead"}, reapOrphanBotHomeContainers(context.Background(), dockerClient, live, time.Now(), true))
	require.True(t, fd.running("headless-external-dead"), "dry run removes nothing")

	// Younger than the grace period: kept.
	require.Empty(t, reapOrphanBotHomeContainers(context.Background(), dockerClient, live, time.Unix(0, 0).Add(-time.Hour), false))

	require.Equal(t, []string{"headless-external-dead"}, reapOrphanBotHomeContainers(context.Background(), dockerClient, live, time.Now(), false))
	require.False(t, fd.running("headless-external-dead"))
	require.True(t, fd.running("headless-external-live"))
	require.True(t, fd.running("ubuntu-external-plain"))
}
