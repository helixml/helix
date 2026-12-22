package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newProjectApplyAuthzServer(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	return &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}, mockStore
}

func applyProjectAuthzRequest(user *types.User) *http.Request {
	body := `{"name":"proj","agent_app_id":"app_target","spec":{"agent":{"name":"agent"}}}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/apply", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req.WithContext(setTestRequestUser(req.Context(), user))
}

// A project member who can update the project must still not be able to link
// an app they cannot access. The strict mock has no write expectations, so any
// UpdateProject/UpdateApp call fails the test.
func TestApplyProjectCannotLinkInaccessibleApp(t *testing.T) {
	t.Run("same-org member without app grant", func(t *testing.T) {
		server, mockStore := newProjectApplyAuthzServer(t)
		user := &types.User{ID: "usr_member", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		user.OrganizationID = "org_1"
		existing := &types.Project{ID: "prj_1", Name: "proj", UserID: "usr_member", OrganizationID: "org_1"}
		app := &types.App{ID: "app_target", Owner: "usr_victim", OrganizationID: "org_1"}

		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(
			&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
		mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{existing}, nil).AnyTimes()
		mockStore.EXPECT().GetApp(gomock.Any(), "app_target").Return(app, nil)
		mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
		mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/apply", strings.NewReader(
			`{"organization_id":"org_1","name":"proj","agent_app_id":"app_target","spec":{"agent":{"name":"agent"}}}`))
		req = req.WithContext(setTestRequestUser(req.Context(), user))

		rr := httptest.NewRecorder()
		_, httpErr := server.applyProject(rr, req)
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
	})

	t.Run("cross-org app is rejected with 404 before linking", func(t *testing.T) {
		server, mockStore := newProjectApplyAuthzServer(t)
		user := &types.User{ID: "usr_attacker", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		existing := &types.Project{ID: "prj_attacker", Name: "proj", UserID: user.ID, OrganizationID: "org_attacker"}
		app := &types.App{ID: "app_target", Owner: "usr_victim", OrganizationID: "org_victim"}

		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
			OrganizationID: "org_attacker", UserID: user.ID,
		}).Return(&types.OrganizationMembership{OrganizationID: "org_attacker", UserID: user.ID, Role: types.OrganizationRoleOwner}, nil).AnyTimes()
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
			OrganizationID: "org_victim", UserID: user.ID,
		}).Return(nil, store.ErrNotFound).AnyTimes()
		mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{existing}, nil).AnyTimes()
		mockStore.EXPECT().GetApp(gomock.Any(), "app_target").Return(app, nil)

		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/apply", strings.NewReader(
			`{"organization_id":"org_attacker","name":"proj","agent_app_id":"app_target","spec":{"agent":{"name":"agent"}}}`))
		req = req.WithContext(setTestRequestUser(req.Context(), user))

		rr := httptest.NewRecorder()
		_, httpErr := server.applyProject(rr, req)
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
	})

	t.Run("same-org member with read-only app grant cannot link app", func(t *testing.T) {
		server, mockStore := newProjectApplyAuthzServer(t)
		user := &types.User{ID: "usr_reader", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		existing := &types.Project{ID: "prj_reader", Name: "proj", UserID: user.ID, OrganizationID: "org_1"}
		app := &types.App{ID: "app_target", Owner: "usr_victim", OrganizationID: "org_1"}

		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(
			&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
		mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{existing}, nil).AnyTimes()
		mockStore.EXPECT().GetApp(gomock.Any(), "app_target").Return(app, nil)
		mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
		mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return([]*types.AccessGrant{{
			ResourceID: "app_target", OrganizationID: "org_1", UserID: user.ID,
			Roles: []types.Role{{
				Name: "reader",
				Config: types.Config{Rules: []types.Rule{{
					Effect: types.EffectAllow, Resources: []types.Resource{types.ResourceApplication},
					Actions: []types.Action{types.ActionGet},
				}}},
			}},
		}}, nil).AnyTimes()

		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/apply", strings.NewReader(
			`{"organization_id":"org_1","name":"proj","agent_app_id":"app_target","spec":{"agent":{"name":"agent"}}}`))
		req = req.WithContext(setTestRequestUser(req.Context(), user))

		rr := httptest.NewRecorder()
		_, httpErr := server.applyProject(rr, req)
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
	})

	t.Run("personal project cannot link another users app", func(t *testing.T) {
		server, mockStore := newProjectApplyAuthzServer(t)
		user := &types.User{ID: "usr_attacker", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		existing := &types.Project{ID: "prj_attacker", Name: "proj", UserID: user.ID}
		app := &types.App{ID: "app_target", Owner: "usr_victim"}

		mockStore.EXPECT().ListOrganizationMemberships(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
		mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{existing}, nil).AnyTimes()
		mockStore.EXPECT().GetApp(gomock.Any(), "app_target").Return(app, nil)

		rr := httptest.NewRecorder()
		_, httpErr := server.applyProject(rr, applyProjectAuthzRequest(user))
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
	})
}

// Overwriting an existing linked app must also require update access to that
// app before any project/app write.
func TestApplyProjectCannotOverwriteInaccessibleApp(t *testing.T) {
	server, mockStore := newProjectApplyAuthzServer(t)
	user := &types.User{ID: "usr_attacker", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	existing := &types.Project{
		ID: "prj_attacker", Name: "proj", UserID: user.ID, DefaultHelixAppID: "app_existing",
	}
	app := &types.App{ID: "app_existing", Owner: "usr_victim"}

	mockStore.EXPECT().ListOrganizationMemberships(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{existing}, nil).AnyTimes()
	mockStore.EXPECT().GetApp(gomock.Any(), "app_existing").Return(app, nil)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/apply", strings.NewReader(
		`{"name":"proj","spec":{"agent":{"name":"agent"}}}`))
	req = req.WithContext(setTestRequestUser(req.Context(), user))

	rr := httptest.NewRecorder()
	_, httpErr := server.applyProject(rr, req)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
}
