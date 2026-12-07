package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	taskExecutionOrg     = "org_task_execution"
	taskExecutionProject = "prj_task_execution"
	taskExecutionTask    = "spt_task_execution"
)

func taskExecutionServer(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	mockStore.EXPECT().GetProject(gomock.Any(), taskExecutionProject).Return(&types.Project{
		ID:             taskExecutionProject,
		OrganizationID: taskExecutionOrg,
		UserID:         "usr_project_owner",
	}, nil).AnyTimes()
	return &HelixAPIServer{Store: mockStore}, mockStore
}

func expectTaskExecutionMembership(mockStore *store.MockStore, userID string) {
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: taskExecutionOrg,
		UserID:         userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: taskExecutionOrg,
		UserID:         userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
}

func expectTaskExecutionGrant(mockStore *store.MockStore, userID string, actions ...types.Action) {
	mockStore.EXPECT().ListTeams(gomock.Any(), &store.ListTeamsQuery{
		OrganizationID: taskExecutionOrg,
		UserID:         userID,
	}).Return(nil, nil)
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), &store.ListAccessGrantsQuery{
		OrganizationID: taskExecutionOrg,
		UserID:         userID,
		ResourceID:     taskExecutionProject,
	}).Return([]*types.AccessGrant{{Roles: []types.Role{{Config: types.Config{Rules: []types.Rule{{
		Resources: []types.Resource{types.ResourceProject},
		Actions:   actions,
		Effect:    types.EffectAllow,
	}}}}}}}, nil)
}

func TestTaskExecutionAuthorization_AdminCanReadButNeedsProjectWrite(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true}
	task := &types.SpecTask{ID: taskExecutionTask, ProjectID: taskExecutionProject}

	require.NoError(t, server.authorizeUserToSpecTask(context.Background(), admin, task, types.ActionGet))
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
	require.Error(t, server.authorizeUserToSpecTask(context.Background(), admin, task, types.ActionUpdate))
}

func TestTaskAuthorization_GlobalAdminCanReadForeignPersonalTaskButCannotMutate(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	project := &types.Project{ID: "prj_personal", UserID: "usr_owner"}
	task := &types.SpecTask{ID: "spt_personal", ProjectID: project.ID}
	admin := &types.User{ID: "usr_admin", Admin: true}
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).Times(2)

	require.NoError(t, server.authorizeUserToSpecTask(context.Background(), admin, task, types.ActionGet))
	require.Error(t, server.authorizeUserToSpecTask(context.Background(), admin, task, types.ActionUpdate))
}

func TestTaskSessionAuthorization_GlobalAdminCanReadForeignPersonalTask(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	task := &types.SpecTask{ID: "spt_personal", ProjectID: "prj_personal"}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	mockStore.EXPECT().GetProject(gomock.Any(), task.ProjectID).Return(&types.Project{ID: task.ProjectID, UserID: "usr_owner"}, nil)

	err := server.authorizeUserToSession(context.Background(), &types.User{ID: "usr_admin", Admin: true}, &types.Session{
		ID: "ses_personal", Owner: "usr_owner", Metadata: types.SessionMetadata{SpecTaskID: task.ID},
	}, types.ActionGet)
	require.NoError(t, err)
}

func TestListTasks_GlobalAdminCanReadForeignPersonalProjectTasks(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	project := &types.Project{ID: "prj_personal", UserID: "usr_owner"}
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error) {
			require.Equal(t, project.ID, filters.ProjectID)
			return []*types.SpecTask{{ID: "spt_personal", ProjectID: project.ID}}, nil
		})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/spec-tasks?project_id="+project.ID, nil)
	req = req.WithContext(setTestRequestUser(req.Context(), &types.User{ID: "usr_admin", Admin: true}))
	rr := httptest.NewRecorder()

	server.listTasks(rr, req)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
}

func TestTaskAuthorization_ScopedAdminKeyCannotReadOutsideOrganization(t *testing.T) {
	for _, project := range []*types.Project{
		{ID: "prj_personal", UserID: "usr_owner"},
		{ID: "prj_foreign", UserID: "usr_owner", OrganizationID: "org_foreign"},
	} {
		t.Run(project.ID, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: mockStore}
			mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
			user := &types.User{ID: project.UserID, Admin: true, OrganizationID: "org_key"}

			err := server.authorizeUserToSpecTask(context.Background(), user, &types.SpecTask{
				ID: "spt_scoped", ProjectID: project.ID,
			}, types.ActionGet)
			require.ErrorIs(t, err, orgstore.ErrKeyOrgScope)
		})
	}
}

func TestTaskExecutionAuthorization_AdminWithWriteGrantCanLaunch(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true}
	expectTaskExecutionMembership(mockStore, admin.ID)
	expectTaskExecutionGrant(mockStore, admin.ID, types.ActionCreate, types.ActionUpdate)

	require.NoError(t, server.authorizeUserToSpecTask(context.Background(), admin, &types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject,
	}, types.ActionUpdate))
}

func TestStartPlanning_GlobalAdminWithoutProjectWriteCannotQueueTask(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true, Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(&types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject, Status: types.TaskStatusBacklog,
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/"+taskExecutionTask+"/start-planning", nil)
	req = mux.SetURLVars(req, map[string]string{"taskId": taskExecutionTask})
	req = req.WithContext(setTestRequestUser(req.Context(), admin))
	rr := httptest.NewRecorder()

	server.startPlanning(rr, req)

	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestStopAgent_GlobalAdminWithoutProjectWriteCannotMutateTask(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true, Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(&types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject, PlanningSessionID: "ses_running",
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/"+taskExecutionTask+"/stop-agent", nil)
	req = mux.SetURLVars(req, map[string]string{"spec_task_id": taskExecutionTask})
	req = req.WithContext(setTestRequestUser(req.Context(), admin))
	rr := httptest.NewRecorder()

	server.stopAgentSession(rr, req)

	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestUpdateTask_GlobalAdminWithoutProjectWriteCannotQueueImplementation(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true, Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
	task := &types.SpecTask{ID: taskExecutionTask, ProjectID: taskExecutionProject, Status: types.TaskStatusBacklog}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(task, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/spec-tasks/"+taskExecutionTask,
		strings.NewReader(`{"status":"queued_implementation"}`))
	req = mux.SetURLVars(req, map[string]string{"taskId": taskExecutionTask})
	req = req.WithContext(setTestRequestUser(req.Context(), admin))
	rr := httptest.NewRecorder()

	server.updateSpecTask(rr, req)

	require.Equal(t, http.StatusNotFound, rr.Code)
	require.Equal(t, types.TaskStatusBacklog, task.Status)
}

func TestTaskDecisions_GlobalAdminWithoutProjectWriteDenied(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true, Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(&types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject,
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/"+taskExecutionTask+"/completion/decide", nil)
	req = mux.SetURLVars(req, map[string]string{"spec_task_id": taskExecutionTask})
	req = req.WithContext(setTestRequestUser(req.Context(), admin))
	rr := httptest.NewRecorder()

	_, ok := server.authorizedSpecTaskForProposals(rr, req, types.ActionUpdate)

	require.False(t, ok)
	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestTaskPromptQueue_GlobalAdminWithoutProjectWriteCannotEnqueue(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(&types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject, PlanningSessionID: "ses_task_execution",
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)

	_, httpErr := server.authorizeUserToPromptQueue(context.Background(), admin, taskExecutionTask, "", types.ActionUpdate)

	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
}

func TestTaskExecutionAuthorization_ForeignOrgOwnerDenied(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	foreignOwner := &types.User{ID: "usr_foreign_owner"}
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: taskExecutionOrg,
		UserID:         foreignOwner.ID,
	}).Return(nil, store.ErrNotFound)

	require.Error(t, server.authorizeUserToProjectForTaskExecution(context.Background(), foreignOwner, taskExecutionProject, types.ActionUpdate))
}

func TestTaskExecutionAuthorization_ScopedKeysCannotCrossScope(t *testing.T) {
	for _, user := range []*types.User{
		{ID: "usr_admin", Admin: true, OrganizationID: "org_other"},
		{ID: "usr_admin", Admin: true, ProjectID: "prj_other"},
	} {
		server, _ := taskExecutionServer(t)
		err := server.authorizeUserToProjectForTaskExecution(context.Background(), user, taskExecutionProject, types.ActionUpdate)
		require.Error(t, err)
	}
}

func TestTaskSessionMutation_RevokedOwnerCannotUseOwnerShortcut(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	owner := &types.User{ID: "usr_session_owner"}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(&types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject,
	}, nil)
	expectTaskExecutionMembership(mockStore, owner.ID)
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)

	err := server.authorizeUserToSession(context.Background(), owner, &types.Session{
		ID:             "ses_task_execution",
		Owner:          owner.ID,
		OrganizationID: taskExecutionOrg,
		ProjectID:      taskExecutionProject,
		Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}, types.ActionUpdate)
	require.Error(t, err)
}

func TestTaskSessionMutation_DeletedTaskUsesPersistedProjectAccess(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	owner := &types.User{ID: "usr_session_owner"}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(nil, store.ErrNotFound)
	expectTaskExecutionMembership(mockStore, owner.ID)
	expectTaskExecutionGrant(mockStore, owner.ID, types.ActionUpdate)

	err := server.authorizeUserToSession(context.Background(), owner, &types.Session{
		ID:             "ses_deleted_task",
		Owner:          owner.ID,
		OrganizationID: taskExecutionOrg,
		ProjectID:      taskExecutionProject,
		Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}, types.ActionUpdate)
	require.NoError(t, err)
}

func TestTaskSessionMutation_DeletedTaskDoesNotRestoreAdminOrOwnerShortcut(t *testing.T) {
	for _, user := range []*types.User{
		{ID: "usr_admin", Admin: true},
		{ID: "usr_session_owner"},
	} {
		t.Run(user.ID, func(t *testing.T) {
			server, mockStore := taskExecutionServer(t)
			mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(nil, store.ErrNotFound)
			mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)

			err := server.authorizeUserToSession(context.Background(), user, &types.Session{
				ID:             "ses_deleted_task",
				Owner:          "usr_session_owner",
				OrganizationID: taskExecutionOrg,
				ProjectID:      taskExecutionProject,
				Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
			}, types.ActionUpdate)
			require.Error(t, err)
		})
	}
}

func TestTaskSessionMutation_DeletedTaskRetainsTaskKeyConfinement(t *testing.T) {
	server, _ := taskExecutionServer(t)
	key := &types.User{
		ID:           "usr_session_owner",
		ProjectID:    taskExecutionProject,
		SessionID:    "ses_deleted_task",
		SpecTaskID:   "spt_other",
		TaskConfined: true,
	}

	err := server.authorizeUserToSession(context.Background(), key, &types.Session{
		ID:        key.SessionID,
		ProjectID: taskExecutionProject,
		Metadata:  types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}, types.ActionUpdate)
	require.ErrorIs(t, err, errTaskConfinedKey)
}

func TestTaskSessionMutation_DeletedTaskRetainsCredentialScopes(t *testing.T) {
	for _, test := range []struct {
		name string
		user *types.User
		err  error
	}{
		{
			name: "organization",
			user: &types.User{ID: "usr_admin", Admin: true, OrganizationID: "org_other"},
			err:  orgstore.ErrKeyOrgScope,
		},
		{
			name: "project",
			user: &types.User{ID: "usr_admin", Admin: true, ProjectID: "prj_other", SessionID: "ses_deleted_task"},
			err:  errProjectScopedKey,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, mockStore := taskExecutionServer(t)
			mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(nil, store.ErrNotFound)

			err := server.authorizeUserToSession(context.Background(), test.user, &types.Session{
				ID:             "ses_deleted_task",
				OrganizationID: taskExecutionOrg,
				ProjectID:      taskExecutionProject,
				Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
			}, types.ActionUpdate)
			require.ErrorIs(t, err, test.err)
		})
	}
}

func TestTaskSessionRead_DeletedTaskRetainsGlobalAdminVisibility(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(nil, store.ErrNotFound)

	err := server.authorizeUserToSession(context.Background(), &types.User{ID: "usr_admin", Admin: true}, &types.Session{
		ID:             "ses_deleted_task",
		OrganizationID: taskExecutionOrg,
		ProjectID:      taskExecutionProject,
		Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}, types.ActionGet)
	require.NoError(t, err)
}

func TestTaskSessionMutation_DeletedTaskLookupFailureFailsClosed(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	lookupErr := errors.New("database unavailable")
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(nil, lookupErr)

	err := server.authorizeUserToSession(context.Background(), &types.User{ID: "usr_session_owner"}, &types.Session{
		ID:        "ses_task_execution",
		Owner:     "usr_session_owner",
		ProjectID: taskExecutionProject,
		Metadata:  types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}, types.ActionUpdate)
	require.ErrorIs(t, err, lookupErr)
}

func TestTaskSessionMutation_DeletedTaskWithoutProjectFailsClosed(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(nil, store.ErrNotFound)

	err := server.authorizeUserToSession(context.Background(), &types.User{ID: "usr_session_owner"}, &types.Session{
		ID:       "ses_task_execution",
		Owner:    "usr_session_owner",
		Metadata: types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}, types.ActionUpdate)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestResumeTaskSession_RechecksSessionOwnerAccessBeforeProvisioning(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	owner := &types.User{ID: "usr_session_owner"}
	task := &types.SpecTask{ID: taskExecutionTask, ProjectID: taskExecutionProject}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), taskExecutionTask).Return(task, nil)
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: owner.ID}).Return(owner, nil)
	expectTaskExecutionMembership(mockStore, owner.ID)
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)

	_, err := server.resumeSessionInternal(context.Background(), &types.User{ID: "usr_admin", Admin: true}, &types.Session{
		ID:             "ses_task_execution",
		Owner:          owner.ID,
		OrganizationID: taskExecutionOrg,
		ProjectID:      taskExecutionProject,
		Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
	})
	require.ErrorContains(t, err, "task resume authorization failed")
}

func TestTaskExecutionAuthorization_OrgScopedAdminKeyIsNotGlobal(t *testing.T) {
	server, _ := taskExecutionServer(t)
	err := server.authorizeUserToProjectForTaskExecution(context.Background(), &types.User{
		ID:             "usr_admin",
		Admin:          true,
		OrganizationID: "org_other",
	}, taskExecutionProject, types.ActionUpdate)
	require.ErrorIs(t, err, orgstore.ErrKeyOrgScope)
}

func TestTaskExecutionAuthorization_InactiveOwnerCannotLaunchInBackground(t *testing.T) {
	for _, user := range []*types.User{
		{ID: "usr_waitlisted", Waitlisted: true},
		{ID: "usr_deactivated", Deactivated: true},
	} {
		t.Run(user.ID, func(t *testing.T) {
			server, mockStore := taskExecutionServer(t)
			mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil)
			err := server.authorizeSpecTaskExecutionAs(context.Background(), &types.SpecTask{
				ID: taskExecutionTask, ProjectID: taskExecutionProject,
			}, user.ID)
			require.ErrorIs(t, err, services.ErrApprovalExecutionUnauthorized)
		})
	}
}

func TestTaskExecutionAuthorization_ProjectDenialIsPermanent(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	user := &types.User{ID: "usr_revoked"}
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil)
	expectTaskExecutionMembership(mockStore, user.ID)
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)

	err := server.authorizeSpecTaskExecutionAs(context.Background(), &types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject,
	}, user.ID)

	require.ErrorIs(t, err, services.ErrApprovalExecutionUnauthorized)
}

func TestTaskExecutionAuthorization_StoreFailureRemainsTransient(t *testing.T) {
	server, mockStore := taskExecutionServer(t)
	user := &types.User{ID: "usr_writer"}
	storeFailure := errors.New("database unavailable")
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil)
	expectTaskExecutionMembership(mockStore, user.ID)
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, storeFailure)

	err := server.authorizeSpecTaskExecutionAs(context.Background(), &types.SpecTask{
		ID: taskExecutionTask, ProjectID: taskExecutionProject,
	}, user.ID)

	require.ErrorIs(t, err, storeFailure)
	require.NotErrorIs(t, err, services.ErrApprovalExecutionUnauthorized)
}
