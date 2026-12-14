package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func sidebarSummaryRequest(user types.User, query string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/sidebar-summary?"+query, http.NoBody)
	return req.WithContext(setRequestUser(context.Background(), user))
}

func expectSidebarOrgOwner(mockStore *store.MockStore, orgID, userID string) {
	mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: orgID}).Return(&types.Organization{ID: orgID}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: orgID, UserID: userID,
	}).Return(&types.OrganizationMembership{OrganizationID: orgID, UserID: userID, Role: types.OrganizationRoleOwner}, nil)
}

func TestListProjectSidebarSummaries_UsesCompactAuthorizedQuery(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_owner"}
	expectSidebarOrgOwner(mockStore, "org_test", user.ID)
	matches := true
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{
		OrganizationID: "org_test", SidebarSummary: true, FilterSidebarWork: true, SidebarOwnerID: user.ID,
	}).Return([]*types.Project{{ID: "project_visible", Name: "Visible", HasMatchingSidebarWork: &matches}}, nil)

	result, httpErr := (&HelixAPIServer{Store: mockStore}).listProjectSidebarSummaries(
		httptest.NewRecorder(), sidebarSummaryRequest(user, "organization_id=org_test&filter_work=true&owner_id="+user.ID),
	)
	require.Nil(t, httpErr)
	require.Len(t, result, 1)
	require.Equal(t, "project_visible", result[0].ID)
}

func TestListProjectSidebarSummaries_ProjectScopedKeySeesOnlyItsProject(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{
		ID:             "user_owner",
		TokenType:      types.TokenTypeAPIKey,
		APIKeyType:     types.APIkeytypeAPI,
		OrganizationID: "org_test",
		ProjectID:      "project_allowed",
	}
	expectSidebarOrgOwner(mockStore, "org_test", user.ID)
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{
		OrganizationID: "org_test", SidebarSummary: true,
	}).Return([]*types.Project{{ID: "project_other"}, {ID: "project_allowed"}}, nil)

	result, httpErr := (&HelixAPIServer{Store: mockStore}).listProjectSidebarSummaries(
		httptest.NewRecorder(), sidebarSummaryRequest(user, "organization_id=org_test"),
	)
	require.Nil(t, httpErr)
	require.Len(t, result, 1)
	require.Equal(t, "project_allowed", result[0].ID)
}

func TestListProjectSidebarSummaries_RejectsCrossOrganizationCallerBeforeListing(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_tenant_b"}
	mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_tenant_a"}).
		Return(&types.Organization{ID: "org_tenant_a"}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: "org_tenant_a", UserID: user.ID,
	}).Return(nil, store.ErrNotFound)
	mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Times(0)

	result, httpErr := (&HelixAPIServer{Store: mockStore}).listProjectSidebarSummaries(
		httptest.NewRecorder(), sidebarSummaryRequest(user, "organization_id=org_tenant_a"),
	)
	require.Nil(t, result)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}

func TestListProjectSidebarSummaries_OrgMemberWithoutProjectAccessSeesNone(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_member"}
	project := &types.Project{ID: "project_private", UserID: "user_owner", OrganizationID: "org_test"}
	mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_test"}).
		Return(&types.Organization{ID: "org_test"}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: "org_test", UserID: user.ID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: "org_test", UserID: user.ID, Role: types.OrganizationRoleMember,
	}, nil).Times(2)
	mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{
		OrganizationID: "org_test", SidebarSummary: true,
	}).Return([]*types.Project{project}, nil)
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)

	result, httpErr := (&HelixAPIServer{Store: mockStore}).listProjectSidebarSummaries(
		httptest.NewRecorder(), sidebarSummaryRequest(user, "organization_id=org_test"),
	)
	require.Nil(t, httpErr)
	require.Empty(t, result)
}

func TestListProjectSidebarSummaries_RejectsKeyScopedToAnotherOrganization(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{
		ID:             "user_owner",
		TokenType:      types.TokenTypeAPIKey,
		APIKeyType:     types.APIkeytypeAPI,
		OrganizationID: "org_tenant_b",
	}
	mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_tenant_a"}).
		Return(&types.Organization{ID: "org_tenant_a"}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Times(0)
	mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Times(0)

	result, httpErr := (&HelixAPIServer{Store: mockStore}).listProjectSidebarSummaries(
		httptest.NewRecorder(), sidebarSummaryRequest(user, "organization_id=org_tenant_a"),
	)
	require.Nil(t, result)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}

func TestListProjectSidebarSummaries_RejectsOwnerOutsideOrganization(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_owner"}
	expectSidebarOrgOwner(mockStore, "org_test", user.ID)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: "org_test", UserID: "user_stranger",
	}).Return(nil, store.ErrNotFound)

	result, httpErr := (&HelixAPIServer{Store: mockStore}).listProjectSidebarSummaries(
		httptest.NewRecorder(), sidebarSummaryRequest(user, "organization_id=org_test&filter_work=true&owner_id=user_stranger"),
	)
	require.Nil(t, result)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
}

func TestProjectSidebarSummaryRouteRejectsInactiveAccounts(t *testing.T) {
	for state, setState := range accountStates {
		t.Run(state, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			user := &types.User{ID: "user_inactive"}
			setState(user)
			key := "hl-sidebar-summary-" + state
			mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: key}).Return(&types.ApiKey{
				Key: key, Owner: user.ID, OwnerType: types.OwnerTypeUser, Type: types.APIkeytypeAPI,
			}, nil)
			mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil).AnyTimes()
			mockStore.EXPECT().EnsureUserMeta(gomock.Any(), gomock.Any()).Return(&types.UserMeta{ID: user.ID}, nil).AnyTimes()
			mockStore.EXPECT().GetOrganization(gomock.Any(), gomock.Any()).Times(0)
			mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Times(0)
			server := newRouteTestServer(t, mockStore)
			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/projects/sidebar-summary?organization_id=org_test",
				http.NoBody,
			)
			request.Header.Set("Authorization", "Bearer "+key)
			response := httptest.NewRecorder()

			server.router.ServeHTTP(response, request)

			require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), user.AccountAccessError().Error())
		})
	}
}
