package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/openai/manager"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestCreateTaskFromPromptRejectsLegacyAgentFields(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
	project := &types.Project{ID: "project1", UserID: user.ID}
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)

	body := `{"project_id":"project1","prompt":"do work","app_id":"app-legacy"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/from-prompt", bytes.NewBufferString(body))
	req = req.WithContext(setRequestUser(req.Context(), user))
	response := httptest.NewRecorder()

	server.createTaskFromPrompt(response, req)

	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Contains(t, response.Body.String(), "code_agent_config")
}

// TST-01-193: traversal- and option-shaped branch refs must be rejected before
// the task is persisted. The mock store has no CreateSpecTask expectation, so
// any attempt to store the task fails the test.
func TestCreateTaskFromPromptRejectsInvalidBranchRefs(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		field string
	}{
		{
			name:  "pentest PoC",
			body:  `{"project_id":"project1","name":"t","prompt":"x","base_branch":"../../main","branch_prefix":"../../../evil","branch_mode":"new","auto_start":false}`,
			field: "base_branch",
		},
		{
			name:  "traversal branch prefix",
			body:  `{"project_id":"project1","prompt":"x","branch_prefix":"../../../evil","branch_mode":"new"}`,
			field: "branch_prefix",
		},
		{
			name:  "option-shaped base branch",
			body:  `{"project_id":"project1","prompt":"x","base_branch":"--orphan"}`,
			field: "base_branch",
		},
		{
			name:  "option-shaped working branch",
			body:  `{"project_id":"project1","prompt":"x","branch_mode":"existing","working_branch":"-D"}`,
			field: "working_branch",
		},
		{
			name:  "absolute path base branch",
			body:  `{"project_id":"project1","prompt":"x","base_branch":"/etc/passwd"}`,
			field: "base_branch",
		},
		{
			name:  "whitespace in base branch",
			body:  `{"project_id":"project1","prompt":"x","base_branch":"main --force"}`,
			field: "base_branch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: mockStore}
			user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
			project := &types.Project{ID: "project1", UserID: user.ID}
			mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/from-prompt", bytes.NewBufferString(tt.body))
			req = req.WithContext(setRequestUser(req.Context(), user))
			response := httptest.NewRecorder()

			server.createTaskFromPrompt(response, req)

			require.Equal(t, http.StatusBadRequest, response.Code)
			require.Contains(t, response.Body.String(), "invalid "+tt.field)
		})
	}
}

func TestSpecTaskProviderPreflightHandlers(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		body    string
		handler func(*HelixAPIServer, http.ResponseWriter, *http.Request)
	}{
		{
			name:    "start planning",
			path:    "/api/v1/spec-tasks/task1/start-planning",
			handler: (*HelixAPIServer).startPlanning,
		},
		{
			name:    "approve specs",
			path:    "/api/v1/spec-tasks/task1/approve-specs",
			body:    `{"approved":true}`,
			handler: (*HelixAPIServer).approveSpecs,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			mockProviderManager := manager.NewMockProviderManager(ctrl)
			server := &HelixAPIServer{
				Store:           mockStore,
				providerManager: mockProviderManager,
			}
			user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
			task := &types.SpecTask{
				ID:         "task1",
				ProjectID:  "project1",
				HelixAppID: "app1",
				Status:     types.TaskStatusBacklog,
			}
			project := &types.Project{ID: "project1", UserID: user.ID}
			app := &types.App{
				ID:             "app1",
				OrganizationID: "org1",
				Config: types.AppConfig{Helix: types.AppHelixConfig{Assistants: []types.AssistantConfig{{
					AgentType:               types.AgentTypeZedExternal,
					CodeAgentRuntime:        types.CodeAgentRuntimeClaudeCode,
					CodeAgentCredentialType: types.CodeAgentCredentialTypeAPIKey,
					Provider:                "anthropic",
					Model:                   "claude-opus-4-8",
					GenerationModelProvider: "pe_personal",
					GenerationModel:         "scope-e2e-model",
				}}}},
			}

			mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
			mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).Times(2)
			mockStore.EXPECT().GetApp(gomock.Any(), app.ID).Return(app, nil)
			mockStore.EXPECT().GetOrgCodeAgentHarness(
				gomock.Any(), app.OrganizationID, types.CodeAgentRuntimeClaudeCode,
			).Return(&types.OrgCodeAgentHarness{Enabled: true}, nil)
			mockProviderManager.EXPECT().ListProviderEndpointsForOwner(gomock.Any(), app.OrganizationID, types.OwnerTypeOrg).Return([]*types.ProviderEndpoint{{Name: "anthropic"}}, nil)

			req := httptest.NewRequest(http.MethodPost, tt.path, bytes.NewBufferString(tt.body))
			req = mux.SetURLVars(req, map[string]string{"taskId": task.ID})
			req = req.WithContext(setRequestUser(req.Context(), user))
			response := httptest.NewRecorder()

			tt.handler(server, response, req)

			require.Equal(t, http.StatusUnprocessableEntity, response.Code)
			var payload struct {
				Error   string `json:"error"`
				Message string `json:"message"`
			}
			require.NoError(t, json.NewDecoder(response.Body).Decode(&payload))
			require.Equal(t, "agent_misconfigured", payload.Error)
			require.Equal(t, types.OrganizationProviderUnavailableMessage, payload.Message)
		})
	}
}

func TestApproveSpecsReturnsAfterDurableApproval(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
	task := &types.SpecTask{ID: "task1", ProjectID: "project1", Status: types.TaskStatusSpecReview, CreatedBy: user.ID}
	project := &types.Project{ID: task.ProjectID, UserID: user.ID}
	review := types.SpecTaskDesignReview{ID: "review1", SpecTaskID: task.ID, Status: types.SpecTaskDesignReviewStatusPending}
	approved := *task
	approved.Status = types.TaskStatusSpecApproved

	mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).Times(3)
	mockStore.EXPECT().ListSpecTaskDesignReviews(gomock.Any(), task.ID).Return([]types.SpecTaskDesignReview{review}, nil)
	mockStore.EXPECT().ApproveSpecTask(gomock.Any(), gomock.Any()).Return(&approved, true, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/task1/approve-specs", bytes.NewBufferString(`{"approved":true}`))
	req = mux.SetURLVars(req, map[string]string{"taskId": task.ID})
	req = req.WithContext(setRequestUser(req.Context(), user))
	response := httptest.NewRecorder()

	server.approveSpecs(response, req)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
}

func TestApproveSpecsRefusesAnotherTasksConfinedKeyWithoutWrite(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	task := &types.SpecTask{ID: "task-b", ProjectID: "project1", Status: types.TaskStatusSpecReview, CreatedBy: "owner"}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{
		ID: "owner", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
		ProjectID: task.ProjectID, SpecTaskID: "task-a", TaskConfined: true,
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/task-b/approve-specs", bytes.NewBufferString(`{"approved":true}`))
	req = mux.SetURLVars(req, map[string]string{"taskId": task.ID})
	req = req.WithContext(setRequestUser(req.Context(), user))
	response := httptest.NewRecorder()

	server.approveSpecs(response, req)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
}

func TestDeriveAgentWorkState(t *testing.T) {
	cases := []struct {
		name   string
		task   *types.SpecTask
		latest *types.Interaction
		want   types.AgentWorkState
	}{
		{
			name:   "sandbox absent → empty (UI shows sandbox hint)",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "absent"},
			latest: &types.Interaction{State: types.InteractionStateWaiting},
			want:   "",
		},
		{
			name:   "sandbox starting → empty",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "starting"},
			latest: nil,
			want:   "",
		},
		{
			name:   "running + waiting interaction → working",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "running"},
			latest: &types.Interaction{State: types.InteractionStateWaiting},
			want:   types.AgentWorkStateWorking,
		},
		{
			name:   "running + complete interaction → idle",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "running"},
			latest: &types.Interaction{State: types.InteractionStateComplete},
			want:   types.AgentWorkStateIdle,
		},
		{
			name:   "running + error interaction → idle (agent isn't actively working)",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "running"},
			latest: &types.Interaction{State: types.InteractionStateError},
			want:   types.AgentWorkStateIdle,
		},
		{
			name:   "running + no interaction at all → idle",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "running"},
			latest: nil,
			want:   types.AgentWorkStateIdle,
		},
		{
			name:   "running + editing interaction → idle (only Waiting counts as working)",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "running"},
			latest: &types.Interaction{State: types.InteractionStateEditing},
			want:   types.AgentWorkStateIdle,
		},
		{
			name:   "running + none-state interaction → idle (transient pre-Waiting state)",
			task:   &types.SpecTask{Status: types.TaskStatusImplementation, SandboxState: "running"},
			latest: &types.Interaction{State: types.InteractionStateNone},
			want:   types.AgentWorkStateIdle,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveAgentWorkState(tc.task, tc.latest)
			if got != tc.want {
				t.Errorf("deriveAgentWorkState(%+v, %+v) = %q; want %q", tc.task, tc.latest, got, tc.want)
			}
		})
	}
}

// An org-wide listing (organization_id instead of project_id) is bounded to
// the projects the caller can read, so a member never sees tasks from a
// colleague's private project.
func TestListTasks_OrganizationWideIsBoundedToVisibleProjects(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	orgID := "org_tasks"
	user := types.User{ID: "user_member", TokenType: types.TokenTypeOIDC}

	expectResolveOrganizationByID(mockStore, orgID)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: orgID,
		UserID:         user.ID,
	}).Return(&types.OrganizationMembership{OrganizationID: orgID, UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: orgID}).Return([]*types.Project{
		{ID: "prj_mine", OrganizationID: orgID, UserID: user.ID},
		{ID: "prj_shared", OrganizationID: orgID, UserID: "user_other", Metadata: types.ProjectMetadata{OrgMembersAccess: true}},
		{ID: "prj_private", OrganizationID: orgID, UserID: "user_other"},
	}, nil)
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return([]*types.Team{}, nil)
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return([]*types.AccessGrant{}, nil)

	var captured *types.SpecTaskFilters
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error) {
			captured = filters
			return []*types.SpecTask{{ID: "task_1", ProjectID: "prj_shared", AssigneeID: "user_other"}}, nil
		})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/spec-tasks?organization_id="+orgID+"&participant_ids=user_other", nil)
	req = req.WithContext(setRequestUser(req.Context(), user))
	response := httptest.NewRecorder()

	server.listTasks(response, req)

	require.Equal(t, http.StatusOK, response.Code)
	require.NotNil(t, captured)
	require.True(t, captured.FilterProjectIDs)
	require.Equal(t, []string{"prj_mine", "prj_shared"}, captured.ProjectIDs)
	require.Equal(t, []string{"user_other"}, captured.ParticipantIDs)
	require.Empty(t, captured.ProjectID)

	var tasks []*types.SpecTask
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &tasks))
	require.Len(t, tasks, 1)
	require.Equal(t, "task_1", tasks[0].ID)
}

func TestListTasks_RequiresProjectOrOrganization(t *testing.T) {
	ctrl := gomock.NewController(t)
	server := &HelixAPIServer{Store: store.NewMockStore(ctrl)}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/spec-tasks", nil)
	req = req.WithContext(setRequestUser(req.Context(), types.User{ID: "user1", TokenType: types.TokenTypeOIDC}))
	response := httptest.NewRecorder()

	server.listTasks(response, req)

	require.Equal(t, http.StatusBadRequest, response.Code)
}

// A helix-org agent creates tasks with a session-scoped key; the session it
// names carries the agent's handle, which the task records as its creator
// agent. Humans and plain keys have no session and record nothing.
func TestOrgBotForRequestUser(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}

	bot, err := server.orgBotForRequestUser(context.Background(), &types.User{ID: "user1", TokenType: types.TokenTypeOIDC})
	require.NoError(t, err)
	require.Empty(t, bot)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_bot").Return(&types.Session{
		ID:       "ses_bot",
		Metadata: types.SessionMetadata{OrgWorkerID: "chief-of-staff"},
	}, nil)
	bot, err = server.orgBotForRequestUser(context.Background(), &types.User{ID: "user1", SessionID: "ses_bot", TokenType: types.TokenTypeOIDC})
	require.NoError(t, err)
	require.Equal(t, "chief-of-staff", bot)

	// A key bound to a session that cannot be loaded is an inconsistency,
	// not a human to attribute the task to.
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_gone").Return(nil, store.ErrNotFound)
	_, err = server.orgBotForRequestUser(context.Background(), &types.User{ID: "user1", SessionID: "ses_gone", TokenType: types.TokenTypeOIDC})
	require.Error(t, err)
}

func TestListTasks_FiltersByCreatorOrgBot(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
	mockStore.EXPECT().GetProject(gomock.Any(), "project1").Return(&types.Project{ID: "project1", UserID: user.ID}, nil)

	var captured *types.SpecTaskFilters
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error) {
			captured = filters
			return []*types.SpecTask{}, nil
		})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/spec-tasks?project_id=project1&created_by_org_bot=chief-of-staff", nil)
	req = req.WithContext(setRequestUser(req.Context(), user))
	response := httptest.NewRecorder()

	server.listTasks(response, req)

	require.Equal(t, http.StatusOK, response.Code)
	require.NotNil(t, captured)
	require.Equal(t, "chief-of-staff", captured.CreatedByOrgBot)
	require.Equal(t, []types.SpecTaskStatus{types.TaskStatusPreparing}, captured.ExcludeStatuses)
}

func TestBatchTaskProgressExcludesPreparingTasks(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
	mockStore.EXPECT().GetProject(gomock.Any(), "project1").Return(&types.Project{ID: "project1", UserID: user.ID}, nil)
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error) {
			require.Equal(t, []types.SpecTaskStatus{types.TaskStatusPreparing}, filters.ExcludeStatuses)
			return nil, nil
		},
	)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/project1/tasks-progress", nil)
	req = req.WithContext(setRequestUser(req.Context(), user))
	req = mux.SetURLVars(req, map[string]string{"id": "project1"})
	response := httptest.NewRecorder()

	server.getBatchTaskProgress(response, req)

	require.Equal(t, http.StatusOK, response.Code)
}

func TestPopulateQueueReasonsUsesProImplementationLimit(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	ctx := context.Background()
	project := &types.Project{ID: "project", OrganizationID: "org"}
	queued := &types.SpecTask{ID: "queued", ProjectID: project.ID, Status: types.TaskStatusQueuedImplementation}
	projectTasks := make([]*types.SpecTask, 30, 31)
	for i := range projectTasks {
		projectTasks[i] = &types.SpecTask{Status: types.TaskStatusImplementation}
	}
	projectTasks = append(projectTasks, queued)

	mockStore.EXPECT().GetProject(ctx, project.ID).Return(project, nil)
	mockStore.EXPECT().ListSpecTasks(ctx, gomock.Any()).Return(projectTasks, nil)
	mockStore.EXPECT().GetSystemSettings(ctx).Return(&types.SystemSettings{EnforceQuotas: true}, nil)
	mockStore.EXPECT().GetWalletByOrg(ctx, "org").Return(&types.Wallet{PlanOverride: types.PlanOverridePro}, nil)

	server.populateQueueReasons(ctx, project.ID, []*types.SpecTask{queued})
	require.Contains(t, queued.QueueReason, "limit 30")
}

func TestSpecTaskTitlesAreLengthCapped(t *testing.T) {
	long := strings.Repeat("x", types.SpecTaskNameMaxRunes+1)

	t.Run("create", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		server := &HelixAPIServer{Store: mockStore}
		user := types.User{ID: "user1", TokenType: types.TokenTypeOIDC}
		mockStore.EXPECT().GetProject(gomock.Any(), "project1").Return(&types.Project{ID: "project1", UserID: user.ID}, nil)

		body, err := json.Marshal(map[string]any{"project_id": "project1", "prompt": "x", "name": long})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/from-prompt", bytes.NewReader(body))
		req = req.WithContext(setRequestUser(req.Context(), user))
		rec := httptest.NewRecorder()

		server.createTaskFromPrompt(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "at most 255 characters")
	})

	for _, field := range []string{"name", "user_short_title"} {
		t.Run("update "+field, func(t *testing.T) {
			// No store expectations: the request is refused before the task
			// is loaded.
			server := &HelixAPIServer{Store: store.NewMockStore(gomock.NewController(t))}
			body, err := json.Marshal(map[string]any{field: long})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/spec-tasks/task1", bytes.NewReader(body))
			req = mux.SetURLVars(req, map[string]string{"taskId": "task1"})
			req = req.WithContext(setRequestUser(req.Context(), types.User{ID: "user1", TokenType: types.TokenTypeOIDC}))
			rec := httptest.NewRecorder()

			server.updateSpecTask(rec, req)

			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "at most 255 characters")
		})
	}
}
