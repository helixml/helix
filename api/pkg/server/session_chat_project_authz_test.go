package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newSessionChatHandler(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	return &HelixAPIServer{
		Cfg:        &config.ServerConfig{},
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}, mockStore
}

func sessionChatRequest(user *types.User, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req.WithContext(setTestRequestUser(req.Context(), user))
}

func TestStartChatSessionRejectsForeignProject(t *testing.T) {
	body := `{"messages":[{"role":"user","content":{"content_type":"text","parts":["hi"]}}],"system":"test","project_id":"prj_victim","model":"gpt-4o"}`

	t.Run("cross-tenant project is not found", func(t *testing.T) {
		server, mockStore := newSessionChatHandler(t)
		user := &types.User{ID: "usr_attacker", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_victim").Return(&types.Project{
			ID: "prj_victim", UserID: "usr_victim", OrganizationID: "org_victim",
		}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
			OrganizationID: "org_victim", UserID: "usr_attacker",
		}).Return(nil, store.ErrNotFound)

		rr := httptest.NewRecorder()
		server.startChatSessionHandler(rr, sessionChatRequest(user, body))
		require.Equal(t, http.StatusNotFound, rr.Code, "body: %s", rr.Body.String())
	})

	t.Run("same-org member without project grant is forbidden", func(t *testing.T) {
		server, mockStore := newSessionChatHandler(t)
		user := &types.User{ID: "usr_member", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_victim").Return(&types.Project{
			ID: "prj_victim", UserID: "usr_victim", OrganizationID: "org_1",
		}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
			OrganizationID: "org_1", UserID: "usr_member",
		}).Return(&types.OrganizationMembership{OrganizationID: "org_1", UserID: "usr_member", Role: types.OrganizationRoleMember}, nil)
		mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
		mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)

		rr := httptest.NewRecorder()
		server.startChatSessionHandler(rr, sessionChatRequest(user, body))
		require.Equal(t, http.StatusForbidden, rr.Code, "body: %s", rr.Body.String())
	})

	t.Run("app key cannot start a session in a project", func(t *testing.T) {
		server, mockStore := newSessionChatHandler(t)
		user := &types.User{
			ID: "usr_owner", Type: types.OwnerTypeUser, TokenType: types.TokenTypeAPIKey,
			Token: types.APIKeyPrefix + strings.Repeat("a", 44), APIKeyType: types.APIkeytypeApp, AppID: "app_1",
		}
		mockStore.EXPECT().GetAppWithTools(gomock.Any(), "app_1").Return(&types.App{
			ID: "app_1", Owner: user.ID,
			Config: types.AppConfig{Helix: types.AppHelixConfig{Assistants: []types.AssistantConfig{{Name: "a"}}}},
		}, nil)

		rr := httptest.NewRecorder()
		server.startChatSessionHandler(rr, sessionChatRequest(user, body))
		require.Equal(t, http.StatusForbidden, rr.Code, "body: %s", rr.Body.String())
	})
}
