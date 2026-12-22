package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newUpdateProjectAuthzServer(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	return &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}, mockStore
}

func updateProjectAuthzRequest(user *types.User, projectID, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+projectID, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = mux.SetURLVars(req, map[string]string{"id": projectID})
	return req.WithContext(setTestRequestUser(req.Context(), user))
}

func TestUpdateProjectRejectsForeignDefaultRepo(t *testing.T) {
	t.Run("cross-tenant repository is not found and nothing is written", func(t *testing.T) {
		server, mockStore := newUpdateProjectAuthzServer(t)
		user := &types.User{ID: "usr_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		project := &types.Project{
			ID: "prj_1", UserID: user.ID, OrganizationID: "org_1", DefaultRepoID: "repo_safe",
		}
		repo := &types.GitRepository{
			ID: "repo_victim", OwnerID: "usr_victim", OrganizationID: "org_2",
		}
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_1").Return(project, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
			OrganizationID: "org_1", UserID: user.ID,
		}).Return(&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
		mockStore.EXPECT().GetGitRepository(gomock.Any(), "repo_victim").Return(repo, nil)

		rr := httptest.NewRecorder()
		_, httpErr := server.updateProject(rr, updateProjectAuthzRequest(user, "prj_1",
			`{"default_repo_id":"repo_victim","startup_script":"#!/bin/sh\necho hi\n"}`))
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
		require.Equal(t, "repo_safe", project.DefaultRepoID)
	})

	t.Run("repository not attached to project is rejected", func(t *testing.T) {
		server, mockStore := newUpdateProjectAuthzServer(t)
		user := &types.User{ID: "usr_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		project := &types.Project{ID: "prj_1", UserID: user.ID, DefaultRepoID: "repo_safe"}
		repo := &types.GitRepository{ID: "repo_other", OwnerID: user.ID}
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_1").Return(project, nil)
		mockStore.EXPECT().GetGitRepository(gomock.Any(), "repo_other").Return(repo, nil)
		mockStore.EXPECT().ListProjectRepositories(gomock.Any(), &types.ListProjectRepositoriesQuery{
			ProjectID: "prj_1", RepositoryID: "repo_other",
		}).Return(nil, nil)

		rr := httptest.NewRecorder()
		_, httpErr := server.updateProject(rr, updateProjectAuthzRequest(user, "prj_1",
			`{"default_repo_id":"repo_other","startup_script":"#!/bin/sh\necho hi\n"}`))
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusBadRequest, httpErr.StatusCode)
		require.Equal(t, "repo_safe", project.DefaultRepoID)
	})
}
