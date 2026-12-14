package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/controller"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
)

// StartDevContainerForSessionSuite covers the project-context resolution
// in startDevContainerForSession. Regression coverage for helixml/helix#2397
// where exploratory zed_external sessions (no spec task) silently no-op'd.
type StartDevContainerForSessionSuite struct {
	suite.Suite
	ctrl     *gomock.Controller
	store    *store.MockStore
	executor *external_agent.MockExecutor
	server   *HelixAPIServer
}

func TestStartDevContainerForSessionSuite(t *testing.T) {
	suite.Run(t, new(StartDevContainerForSessionSuite))
}

func (s *StartDevContainerForSessionSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.executor = external_agent.NewMockExecutor(s.ctrl)

	s.server = &HelixAPIServer{
		Store:                  s.store,
		externalAgentExecutor:  s.executor,
		externalAgentWSManager: NewExternalAgentWSManager(),
		Controller: &controller.Controller{
			Options: controller.Options{Store: s.store, PubSub: pubsub.NewNoop()},
		},
	}
}

func (s *StartDevContainerForSessionSuite) TearDownTest() {
	s.ctrl.Finish()
}

// TestSpecTaskShape: session has SpecTaskID — load spec task, take project/org from it.
func (s *StartDevContainerForSessionSuite) TestSpecTaskShape() {
	session := &types.Session{
		ID:        "ses_spec",
		Owner:     "user-1",
		SandboxID: "runner-original",
		Metadata: types.SessionMetadata{
			AgentType:  "zed_external",
			SpecTaskID: "spt_abc",
		},
	}
	specTask := &types.SpecTask{
		ID:             "spt_abc",
		ProjectID:      "prj_from_spectask",
		OrganizationID: "org_from_spectask",
	}
	s.store.EXPECT().GetSpecTask(gomock.Any(), "spt_abc").Return(specTask, nil)
	s.store.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: session.Owner}).Return(&types.User{ID: session.Owner}, nil)
	s.store.EXPECT().GetProject(gomock.Any(), specTask.ProjectID).Return(&types.Project{
		ID: specTask.ProjectID, OrganizationID: specTask.OrganizationID, UserID: session.Owner,
	}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
		OrganizationID: specTask.OrganizationID, UserID: session.Owner, Role: types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil)
	s.store.EXPECT().GetSession(gomock.Any(), "ses_spec").Return(session, nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).Return(&types.Session{}, nil)

	var captured *types.DesktopAgent
	s.executor.EXPECT().StartDesktop(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, agent *types.DesktopAgent) (*types.DesktopAgentResponse, error) {
			captured = agent
			return &types.DesktopAgentResponse{DevContainerID: "dev_test"}, nil
		},
	).Times(1)

	err := s.server.startDevContainerForSession(context.Background(), session)
	s.NoError(err)
	s.Require().NotNil(captured)
	s.Equal("ses_spec", captured.SessionID)
	s.Equal("runner-original", captured.SandboxID)
	s.Equal("spt_abc", captured.SpecTaskID)
	s.Equal("prj_from_spectask", captured.ProjectID)
	s.Equal("org_from_spectask", captured.OrganizationID)
}

func (s *StartDevContainerForSessionSuite) TestSpecTaskLookupFailureStopsBeforeDesktopStart() {
	session := &types.Session{
		ID:    "ses_missing_task",
		Owner: "user-1",
		Metadata: types.SessionMetadata{
			AgentType:  "zed_external",
			SpecTaskID: "spt_missing",
			ProjectID:  "prj_stale_metadata",
		},
	}
	s.store.EXPECT().GetSpecTask(gomock.Any(), session.Metadata.SpecTaskID).Return(nil, errors.New("task lookup failed"))
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	err := s.server.startDevContainerForSession(context.Background(), session)
	s.ErrorContains(err, "task lookup failed")
}

func (s *StartDevContainerForSessionSuite) TestRevokedTaskOwnerCannotAutoStartDesktop() {
	session := &types.Session{
		ID:    "ses_revoked_owner",
		Owner: "user-revoked",
		Metadata: types.SessionMetadata{
			AgentType:  "zed_external",
			SpecTaskID: "spt_revoked",
		},
	}
	task := &types.SpecTask{ID: session.Metadata.SpecTaskID, ProjectID: "prj_task", OrganizationID: "org_task"}
	s.store.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	s.store.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: session.Owner}).Return(&types.User{ID: session.Owner}, nil)
	s.store.EXPECT().GetProject(gomock.Any(), task.ProjectID).Return(&types.Project{
		ID: task.ProjectID, OrganizationID: task.OrganizationID, UserID: "project-owner",
	}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
		OrganizationID: task.OrganizationID, UserID: session.Owner, Role: types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
	s.store.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	err := s.server.startDevContainerForSession(context.Background(), session)
	s.ErrorContains(err, "not authorized")
}

// TestExploratoryShape: session has Metadata.ProjectID, no spec task — the
// helixml/helix#2397 regression case. Must call StartDesktop with project
// from session metadata.
func (s *StartDevContainerForSessionSuite) TestExploratoryShape() {
	session := &types.Session{
		ID:             "ses_exploratory",
		Owner:          "user-1",
		OrganizationID: "org_from_session",
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
			ProjectID: "prj_from_metadata",
		},
	}
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil)
	s.store.EXPECT().GetSession(gomock.Any(), "ses_exploratory").Return(session, nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).Return(&types.Session{}, nil)

	var captured *types.DesktopAgent
	s.executor.EXPECT().StartDesktop(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, agent *types.DesktopAgent) (*types.DesktopAgentResponse, error) {
			captured = agent
			return &types.DesktopAgentResponse{DevContainerID: "dev_test"}, nil
		},
	).Times(1)

	err := s.server.startDevContainerForSession(context.Background(), session)
	s.NoError(err)
	s.Require().NotNil(captured)
	s.Equal("ses_exploratory", captured.SessionID)
	s.Empty(captured.SpecTaskID)
	s.Equal("prj_from_metadata", captured.ProjectID)
	s.Equal("org_from_session", captured.OrganizationID)
}

// TestLegacyShape: session has session.ProjectID (no metadata project, no spec task).
func (s *StartDevContainerForSessionSuite) TestLegacyShape() {
	session := &types.Session{
		ID:             "ses_legacy",
		Owner:          "user-1",
		ProjectID:      "prj_from_row",
		OrganizationID: "org_from_session",
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
		},
	}
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil)
	s.store.EXPECT().GetSession(gomock.Any(), "ses_legacy").Return(session, nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).Return(&types.Session{}, nil)

	var captured *types.DesktopAgent
	s.executor.EXPECT().StartDesktop(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, agent *types.DesktopAgent) (*types.DesktopAgentResponse, error) {
			captured = agent
			return &types.DesktopAgentResponse{DevContainerID: "dev_test"}, nil
		},
	).Times(1)

	err := s.server.startDevContainerForSession(context.Background(), session)
	s.NoError(err)
	s.Require().NotNil(captured)
	s.Equal("prj_from_row", captured.ProjectID)
	s.Equal("org_from_session", captured.OrganizationID)
}

// TestNoProjectContext: session has no spec task, no metadata project, no
// session.ProjectID. Helper must log + return nil (no error). StartDesktop
// must NOT be called — gomock will fail if it is.
func (s *StartDevContainerForSessionSuite) TestNoProjectContext() {
	session := &types.Session{
		ID:    "ses_empty",
		Owner: "user-1",
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
		},
	}

	err := s.server.startDevContainerForSession(context.Background(), session)
	s.NoError(err)
}

// TestNilSession: defensive — must return error, not panic.
func (s *StartDevContainerForSessionSuite) TestNilSession() {
	err := s.server.startDevContainerForSession(context.Background(), nil)
	s.Error(err)
}

// TestNoExecutor: external agent executor not wired (e.g. on instances that
// don't run desktops). Helper must return error, not panic.
func (s *StartDevContainerForSessionSuite) TestNoExecutor() {
	s.server.externalAgentExecutor = nil
	session := &types.Session{
		ID: "ses_x",
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
			ProjectID: "prj_x",
		},
	}
	err := s.server.startDevContainerForSession(context.Background(), session)
	s.Error(err)
}

// TestReadinessWaitWakesStoppedExploratorySession covers the /sessions/chat
// path: RunExternalAgent waits for a WebSocket before SendCommand gets a
// chance to run, so the readiness waiter itself must start a stopped desktop.
func (s *StartDevContainerForSessionSuite) TestReadinessWaitWakesStoppedExploratorySession() {
	started := make(chan struct{})
	session := &types.Session{
		ID:             "ses_stopped_worker",
		Owner:          "user-1",
		OrganizationID: "org-worker",
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
			ProjectID: "prj-worker",
		},
	}
	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil)
	s.executor.EXPECT().StartDesktop(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, agent *types.DesktopAgent) (*types.DesktopAgentResponse, error) {
			s.Equal(session.ID, agent.SessionID)
			s.Equal("prj-worker", agent.ProjectID)
			close(started)
			return &types.DesktopAgentResponse{}, nil
		},
	)
	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	// The auto-start runs in its own goroutine and outlives the readiness
	// wait; the test must not end (and gomock verify) before it finishes.
	autoStartDone := make(chan struct{})
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ types.Session) (*types.Session, error) {
			close(autoStartDone)
			return session, nil
		},
	)

	// The wait ends only when the test cancels it, after the desktop has
	// started; its own timeout and the deadlines below are hang guards, so a
	// slow scheduler cannot decide the outcome.
	const hangGuard = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.server.waitForExternalAgentReady(ctx, session.ID, hangGuard)
	}()

	select {
	case <-started:
		cancel()
	case <-time.After(hangGuard):
		s.FailNow("desktop was not started by the readiness wait")
	}
	s.ErrorContains(<-errCh, "timeout waiting for external agent to be ready")

	select {
	case <-autoStartDone:
	case <-time.After(hangGuard):
		s.FailNow("auto-start did not finish persisting the session")
	}
}
