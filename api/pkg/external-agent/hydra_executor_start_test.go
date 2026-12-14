package external_agent

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/gorm"
)

func TestStartDesktopRejectsMissingEligibleSandboxRunner(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	session := &types.Session{ID: "ses_1"}

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(session, nil).Times(2)
	mockStore.EXPECT().FindAvailableSandboxInstance(gomock.Any(), "ubuntu", false).Return(nil, nil)

	_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
		SessionID:   "ses_1",
		DesktopType: "headless",
	})
	require.EqualError(t, err, `no eligible sandbox runner available for container type "headless" (required image "ubuntu"); check runner status, heartbeat, advertised desktop image versions, and whether runners are marked inference only`)
}

func TestStartDesktopMissingPinnedRunnerFallsBackToPlacement(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	session := &types.Session{ID: "ses_1"}

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(session, nil).Times(2)
	mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "runner-gone").Return(nil, fmt.Errorf("error getting sandbox: %w", gorm.ErrRecordNotFound))
	mockStore.EXPECT().FindAvailableSandboxInstance(gomock.Any(), "ubuntu", false).Return(nil, nil)

	_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
		SessionID:   "ses_1",
		SandboxID:   "runner-gone",
		DesktopType: "headless",
	})
	require.EqualError(t, err, `no eligible sandbox runner available for container type "headless" (required image "ubuntu"); check runner status, heartbeat, advertised desktop image versions, and whether runners are marked inference only`)
}

func TestStartDesktopMissingPersistedRunnerRefusesToMove(t *testing.T) {
	for _, tc := range []struct {
		name      string
		session   *types.Session
		sandboxID string
	}{
		{name: "remote", session: &types.Session{ID: "ses_1", SandboxID: "runner-gone"}, sandboxID: "runner-gone"},
		{name: "local", session: &types.Session{ID: "ses_1", SandboxID: "local"}, sandboxID: "local"},
		{name: "legacy local", session: &types.Session{ID: "ses_1", Metadata: types.SessionMetadata{ZedThreadID: "thread_1"}}, sandboxID: "local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			executor := newTestExecutor(mockStore)

			mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(tc.session, nil).Times(2)
			mockStore.EXPECT().GetSandboxInstance(gomock.Any(), tc.sandboxID).Return(nil, fmt.Errorf("error getting sandbox: %w", gorm.ErrRecordNotFound))

			_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
				SessionID:   "ses_1",
				SandboxID:   tc.session.SandboxID,
				DesktopType: "headless",
			})
			require.EqualError(t, err, fmt.Sprintf("session ses_1 is bound to runner %s, which is no longer registered; refusing to move it because its workspace and agent state are on that runner", tc.sandboxID))
		})
	}
}

func TestStartDesktopNewSessionPlacementDisabledRunnerFallsBackToPlacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		runner *types.SandboxInstance
	}{
		{name: "remote admin", runner: &types.SandboxInstance{ID: "gpu-runner", Status: "online", SandboxPlacementDisabled: true}},
		{name: "remote runner config", runner: &types.SandboxInstance{ID: "gpu-runner", Status: "online", SandboxPlacementDisabledByRunner: true}},
		{name: "local admin", runner: &types.SandboxInstance{ID: "local", Status: "online", SandboxPlacementDisabled: true}},
		{name: "local runner config", runner: &types.SandboxInstance{ID: "local", Status: "online", SandboxPlacementDisabledByRunner: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			executor := newTestExecutor(mockStore)
			session := &types.Session{ID: "ses_1"}

			mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(session, nil).Times(2)
			mockStore.EXPECT().GetSandboxInstance(gomock.Any(), tc.runner.ID).Return(tc.runner, nil)
			mockStore.EXPECT().FindAvailableSandboxInstance(gomock.Any(), "ubuntu", false).Return(nil, nil)

			_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
				SessionID:   "ses_1",
				SandboxID:   tc.runner.ID,
				DesktopType: "headless",
			})
			require.ErrorContains(t, err, "no eligible sandbox runner available")
		})
	}
}

func TestStartDesktopPersistedSessionPlacementDisabledRunnerRefusesToMove(t *testing.T) {
	for _, runner := range []*types.SandboxInstance{
		{ID: "gpu-runner", Status: "online", SandboxPlacementDisabled: true},
		{ID: "gpu-runner", Status: "online", SandboxPlacementDisabledByRunner: true},
		{ID: "local", Status: "online", SandboxPlacementDisabled: true},
		{ID: "local", Status: "online", SandboxPlacementDisabledByRunner: true},
	} {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		executor := newTestExecutor(mockStore)
		session := &types.Session{ID: "ses_1", SandboxID: runner.ID}

		mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(session, nil).Times(2)
		mockStore.EXPECT().GetSandboxInstance(gomock.Any(), runner.ID).Return(runner, nil)

		_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
			SessionID:   "ses_1",
			SandboxID:   runner.ID,
			DesktopType: "headless",
		})
		require.EqualError(t, err, fmt.Sprintf("session ses_1 is bound to runner %s, which has sandbox placement disabled (inference only); re-enable placement on that runner to resume this session", runner.ID))
		ctrl.Finish()
	}
}

func TestStartDesktopLegacyLocalSessionPlacementDisabledRunnerRefusesToMove(t *testing.T) {
	for _, runner := range []*types.SandboxInstance{
		{ID: "local", Status: "online", SandboxPlacementDisabled: true},
		{ID: "local", Status: "online", SandboxPlacementDisabledByRunner: true},
	} {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		executor := newTestExecutor(mockStore)
		session := &types.Session{ID: "ses_1", Metadata: types.SessionMetadata{ZedThreadID: "thread_1"}}

		mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(session, nil).Times(2)
		mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "local").Return(runner, nil)

		_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
			SessionID:   "ses_1",
			DesktopType: "headless",
		})
		require.EqualError(t, err, "session ses_1 is bound to runner local, which has sandbox placement disabled (inference only); re-enable placement on that runner to resume this session")
		ctrl.Finish()
	}
}

func TestStartDesktopEstablishedBotHomePlacementDisabledRunnerRefusesToMove(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	session := &types.Session{
		ID:             "ses_bot",
		OrganizationID: "org_a",
		Metadata: types.SessionMetadata{
			OrgWorkerID:         "b-bird",
			RuntimeInstructions: "do work",
			SessionRole:         types.SessionRoleExploratory,
		},
	}
	mockStore.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).AnyTimes()
	mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "runner-1").Return(&types.SandboxInstance{
		ID:                       "runner-1",
		Status:                   "online",
		SandboxPlacementDisabled: true,
	}, nil)
	executor.SetBotHomeRegistry(&fakeBotHomes{records: map[string]BotHomeRecord{
		"org_a/b-bird": {State: BotHomeEstablished, Generation: "bh_1", SandboxID: "runner-1", SessionID: session.ID},
	}})

	_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
		SessionID:   session.ID,
		DesktopType: "headless",
	})
	require.EqualError(t, err, "bot b-bird home is on runner runner-1, which has sandbox placement disabled (inference only); re-enable placement on that runner to start this bot")
}

func TestStartDesktopNewBotHomePlacementDisabledPreferenceFallsBack(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	session := &types.Session{
		ID:             "ses_bot",
		OrganizationID: "org_a",
		Metadata: types.SessionMetadata{
			OrgWorkerID:         "b-bird",
			RuntimeInstructions: "do work",
			SessionRole:         types.SessionRoleExploratory,
		},
	}
	mockStore.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).AnyTimes()
	mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "runner-1").Return(&types.SandboxInstance{
		ID:                       "runner-1",
		Status:                   "online",
		SandboxPlacementDisabled: true,
	}, nil)
	mockStore.EXPECT().FindAvailableSandboxInstance(gomock.Any(), "ubuntu", false).Return(nil, nil)
	executor.SetBotHomeRegistry(&fakeBotHomes{records: map[string]BotHomeRecord{}})

	_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
		SessionID:   session.ID,
		SandboxID:   "runner-1",
		DesktopType: "headless",
	})
	require.ErrorContains(t, err, "no eligible sandbox runner available")
}

func TestStartDesktopPinnedRunnerLookupFailureDoesNotReselect(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	session := &types.Session{ID: "ses_1"}

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").Return(session, nil).Times(2)
	mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "runner-1").Return(nil, errors.New("database unavailable"))

	_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
		SessionID:   "ses_1",
		SandboxID:   "runner-1",
		DesktopType: "headless",
	})
	require.EqualError(t, err, "failed to load sandbox runner runner-1: database unavailable")
}

// A start that fails after the boot was marked (here: Hydra unreachable over
// RevDial, as when a deploy recreates the sandbox) must leave the session
// "stopped" with the reason — the state the UI renders as a stopped desktop
// with a Start button. It used to write "", which the spec-task page read as
// "never launched" and showed a boot spinner forever.
func TestStartDesktopFailureLeavesSessionStoppedWithReason(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	executor.connman = failingConnman{err: errors.New("no connection")}
	executor.workspaceBasePathForCloning = t.TempDir()

	stored := types.Session{ID: "ses_1", Metadata: types.SessionMetadata{
		DevContainerID:      "old-container",
		ExternalAgentStatus: "stopped",
		StatusMessage:       "Desktop failed to start: earlier failure",
	}}
	var statuses []string
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_1").DoAndReturn(
		func(context.Context, string) (*types.Session, error) {
			copy := stored
			return &copy, nil
		}).AnyTimes()
	mockStore.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, s types.Session) (*types.Session, error) {
			stored = s
			statuses = append(statuses, s.Metadata.ExternalAgentStatus+"|"+s.Metadata.StatusMessage)
			return &s, nil
		}).AnyTimes()

	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "usr_1"}).
		Return(&types.User{ID: "usr_1", Email: "dev@example.com", FullName: "Dev"}, nil).AnyTimes()
	mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "sbx_1").
		Return(&types.SandboxInstance{ID: "sbx_1", Status: "offline", MaxSandboxes: 1}, nil)

	_, err := executor.StartDesktop(context.Background(), &types.DesktopAgent{
		SessionID:   "ses_1",
		UserID:      "usr_1",
		SandboxID:   "sbx_1",
		DesktopType: "headless",
		CustomImage: "registry.example/desktop:1",
	})

	require.ErrorContains(t, err, "no connection")
	require.NotEmpty(t, statuses)
	require.Equal(t, "starting|", statuses[0], "a new attempt must clear the previous failure reason")
	require.Equal(t, "stopped", stored.Metadata.ExternalAgentStatus)
	require.Equal(t, "Desktop failed to start: failed to create dev container via Hydra: failed to dial Hydra via RevDial: no connection", stored.Metadata.StatusMessage)
}
