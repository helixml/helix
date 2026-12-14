package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	projectExecutionOrg     = "org_project_execution"
	projectExecutionProject = "prj_project_execution"
)

func projectExecutionRequest(t *testing.T, user *types.User, method, target string, body any) *http.Request {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(method, target, bytes.NewReader(payload))
	return req.WithContext(setTestRequestUser(req.Context(), user))
}

func expectProjectExecutionMember(mockStore *store.MockStore, userID string) {
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: projectExecutionOrg,
		UserID:         userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: projectExecutionOrg,
		UserID:         userID,
		Role:           types.OrganizationRoleMember,
	}, nil).AnyTimes()
}

func expectProjectExecutionGrant(mockStore *store.MockStore, userID string, actions ...types.Action) {
	mockStore.EXPECT().ListTeams(gomock.Any(), &store.ListTeamsQuery{
		OrganizationID: projectExecutionOrg,
		UserID:         userID,
	}).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), &store.ListAccessGrantsQuery{
		OrganizationID: projectExecutionOrg,
		UserID:         userID,
		ResourceID:     projectExecutionProject,
	}).Return([]*types.AccessGrant{{Roles: []types.Role{{Config: types.Config{Rules: []types.Rule{{
		Resources: []types.Resource{types.ResourceProject},
		Actions:   actions,
		Effect:    types.EffectAllow,
	}}}}}}}, nil).AnyTimes()
}

func TestApplyProject_GlobalAdminNeedsOrdinaryProjectAccessToSeedTasks(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	admin := &types.User{ID: "usr_admin", Admin: true, TokenType: types.TokenTypeOIDC}
	project := &types.Project{
		ID: projectExecutionProject, Name: "existing", UserID: "usr_owner", OrganizationID: projectExecutionOrg,
	}
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: projectExecutionOrg}).
		Return([]*types.Project{project}, nil)
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)

	resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, admin,
		http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
			Name: project.Name, OrganizationID: projectExecutionOrg,
			Spec: types.ProjectSpec{Tasks: []types.ProjectTaskSpec{{Title: "must not be created"}}},
		}))

	require.Nil(t, resp)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}

func TestApplyProject_GlobalAdminNeedsOrdinaryOrgMembershipToCreateProjectWithTasks(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	admin := &types.User{ID: "usr_admin", Admin: true, TokenType: types.TokenTypeOIDC}
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: projectExecutionOrg}).
		Return(nil, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)

	resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, admin,
		http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
			Name: "new-project", OrganizationID: projectExecutionOrg,
			Spec: types.ProjectSpec{Tasks: []types.ProjectTaskSpec{{Title: "must not be created"}}},
		}))

	require.Nil(t, resp)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}

func TestApplyProject_GlobalAdminCanCreateConfigurationOnlyProjectWithoutOrgMembership(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	admin := &types.User{ID: "usr_admin", Admin: true, TokenType: types.TokenTypeOIDC}
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: projectExecutionOrg}).
		Return(nil, nil)
	mockStore.EXPECT().CreateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, project *types.Project) (*types.Project, error) {
			require.Equal(t, admin.ID, project.UserID)
			require.Equal(t, projectExecutionOrg, project.OrganizationID)
			return project, nil
		})

	resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, admin,
		http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
			Name: "configuration-only", OrganizationID: projectExecutionOrg,
			Spec: types.ProjectSpec{Description: "no execution trigger"},
		}))

	require.Nil(t, httpErr)
	require.NotNil(t, resp)
	require.True(t, resp.Created)
}

func TestApplyProject_OrgMemberCanCreateOwnProjectWithTasks(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_member", TokenType: types.TokenTypeOIDC}
	expectProjectExecutionMember(mockStore, user.ID)
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: projectExecutionOrg}).
		Return(nil, nil)
	mockStore.EXPECT().CreateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, project *types.Project) (*types.Project, error) {
			require.Equal(t, user.ID, project.UserID)
			return project, nil
		})
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).Return(nil, nil)
	mockStore.EXPECT().CreateSpecTask(gomock.Any(), gomock.Any()).Return(nil)

	resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, user,
		http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
			Name: "member-project", OrganizationID: projectExecutionOrg,
			Spec: types.ProjectSpec{Tasks: []types.ProjectTaskSpec{{Title: "allowed"}}},
		}))

	require.Nil(t, httpErr)
	require.NotNil(t, resp)
	require.True(t, resp.Created)
}

func TestApplyProject_ProjectWriteGrantCanSeedTasks(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_writer", TokenType: types.TokenTypeOIDC}
	project := &types.Project{
		ID: projectExecutionProject, Name: "existing", UserID: "usr_owner", OrganizationID: projectExecutionOrg,
	}
	expectProjectExecutionMember(mockStore, user.ID)
	expectProjectExecutionGrant(mockStore, user.ID, types.ActionCreate, types.ActionUpdate)
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: projectExecutionOrg}).
		Return([]*types.Project{project}, nil)
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	mockStore.EXPECT().UpdateProject(gomock.Any(), project).Return(nil)
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), &types.SpecTaskFilters{ProjectID: project.ID}).Return(nil, nil)
	mockStore.EXPECT().CreateSpecTask(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, task *types.SpecTask) error {
			require.Equal(t, project.ID, task.ProjectID)
			require.Equal(t, user.ID, task.CreatedBy)
			return nil
		})

	resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, user,
		http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
			Name: project.Name, OrganizationID: projectExecutionOrg,
			Spec: types.ProjectSpec{Tasks: []types.ProjectTaskSpec{{Title: "allowed"}}},
		}))

	require.Nil(t, httpErr)
	require.NotNil(t, resp)
}

func TestApplyProject_CrossTenantAndScopedCallersCannotSeedTasks(t *testing.T) {
	for _, tc := range []struct {
		name string
		user *types.User
	}{
		{name: "foreign organization owner", user: &types.User{ID: "usr_foreign_owner", TokenType: types.TokenTypeOIDC}},
		{name: "foreign organization key", user: &types.User{ID: "usr_admin", Admin: true, OrganizationID: "org_foreign", TokenType: types.TokenTypeAPIKey}},
		{name: "other project key", user: &types.User{ID: "usr_admin", Admin: true, OrganizationID: projectExecutionOrg, ProjectID: "prj_other", TokenType: types.TokenTypeAPIKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: mockStore}
			if tc.user.OrganizationID == "" {
				mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
			}
			resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, tc.user,
				http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
					Name: "existing", OrganizationID: projectExecutionOrg,
					Spec: types.ProjectSpec{Tasks: []types.ProjectTaskSpec{{Title: "must not be created"}}},
				}))

			require.Nil(t, resp)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}
}

func TestApplyProject_GlobalAdminNeedsOrdinaryProjectAccessToEnableAutoStart(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	admin := &types.User{ID: "usr_admin", Admin: true, TokenType: types.TokenTypeOIDC}
	project := &types.Project{
		ID: projectExecutionProject, Name: "existing", UserID: "usr_owner", OrganizationID: projectExecutionOrg,
	}
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: projectExecutionOrg}).
		Return([]*types.Project{project}, nil)
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)

	resp, httpErr := server.applyProject(httptest.NewRecorder(), projectExecutionRequest(t, admin,
		http.MethodPut, "/api/v1/projects/apply", types.ProjectApplyRequest{
			Name: project.Name, OrganizationID: projectExecutionOrg,
			Spec: types.ProjectSpec{AutoStartBacklogTasks: true},
		}))

	require.Nil(t, resp)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
	require.False(t, project.AutoStartBacklogTasks)
}

func TestUpdateProject_GlobalAdminNeedsOrdinaryProjectAccessToChangeAutoStart(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	admin := &types.User{ID: "usr_admin", Admin: true, TokenType: types.TokenTypeOIDC}
	project := &types.Project{
		ID: projectExecutionProject, UserID: "usr_owner", OrganizationID: projectExecutionOrg,
	}
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).Times(2)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
	req := projectExecutionRequest(t, admin, http.MethodPut, "/api/v1/projects/"+project.ID,
		types.ProjectUpdateRequest{AutoStartBacklogTasks: boolPtr(true)})
	req = mux.SetURLVars(req, map[string]string{"id": project.ID})

	resp, httpErr := server.updateProject(httptest.NewRecorder(), req)

	require.Nil(t, resp)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
	require.False(t, project.AutoStartBacklogTasks)
}

func TestUpdateProject_ProjectWriteGrantCanChangeAutoStart(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_writer", TokenType: types.TokenTypeOIDC}
	project := &types.Project{
		ID: projectExecutionProject, UserID: "usr_owner", OrganizationID: projectExecutionOrg,
	}
	expectProjectExecutionMember(mockStore, user.ID)
	expectProjectExecutionGrant(mockStore, user.ID, types.ActionUpdate)
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).Times(2)
	mockStore.EXPECT().UpdateProject(gomock.Any(), project).Return(nil)
	req := projectExecutionRequest(t, user, http.MethodPut, "/api/v1/projects/"+project.ID,
		types.ProjectUpdateRequest{AutoStartBacklogTasks: boolPtr(true)})
	req = mux.SetURLVars(req, map[string]string{"id": project.ID})

	resp, httpErr := server.updateProject(httptest.NewRecorder(), req)

	require.Nil(t, httpErr)
	require.NotNil(t, resp)
	require.True(t, resp.AutoStartBacklogTasks)
}
