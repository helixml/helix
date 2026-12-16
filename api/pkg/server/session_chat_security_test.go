package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	chatSecuritySessionID = "ses_tenant_a"
	chatSecurityOrgA      = "org_tenant_a"
	chatSecurityOrgB      = "org_tenant_b"
	chatSecurityProjectA  = "project_tenant_a"
	chatSecurityProjectB  = "project_tenant_b"
)

func sessionChatSecurityBody(t *testing.T, organizationID, projectID string) []byte {
	t.Helper()
	body, err := json.Marshal(&types.SessionChatRequest{
		SessionID:      chatSecuritySessionID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
		Type:           types.SessionTypeText,
		SystemPrompt:   "security test",
		Provider:       types.Provider("test"),
		Model:          "model",
		Messages: []*types.Message{{
			Role: "user",
			Content: types.MessageContent{
				ContentType: types.MessageContentTypeText,
				Parts:       []any{"hello"},
			},
		}},
	})
	require.NoError(t, err)
	return body
}

func serveSessionChatSecurityRequest(t *testing.T, server *HelixAPIServer, user types.User, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/chat", bytes.NewReader(body))
	request = request.WithContext(setRequestUser(context.Background(), user))
	response := httptest.NewRecorder()
	server.startChatSessionHandler(response, request)
	return response
}

func chatSecuritySession() *types.Session {
	return &types.Session{
		ID:             chatSecuritySessionID,
		Owner:          "user_tenant_a",
		OrganizationID: chatSecurityOrgA,
		ProjectID:      chatSecurityProjectA,
	}
}

func chatSecurityServer(mockStore *store.MockStore) *HelixAPIServer {
	return &HelixAPIServer{Store: mockStore, Cfg: &config.ServerConfig{}}
}

func TestSessionChatRejectsCrossTenantCallerBeforeWrites(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_tenant_b", TokenType: types.TokenTypeSession}
	mockStore.EXPECT().GetSession(gomock.Any(), chatSecuritySessionID).Return(chatSecuritySession(), nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: chatSecurityOrgA,
		UserID:         user.ID,
	}).Return(nil, store.ErrNotFound)

	response := serveSessionChatSecurityRequest(t, chatSecurityServer(mockStore), user, sessionChatSecurityBody(t, "", ""))

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

func TestSessionChatRejectsReadOnlyOrgMemberBeforeWrites(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_read_only", TokenType: types.TokenTypeSession}
	project := &types.Project{ID: chatSecurityProjectA, UserID: "user_tenant_a", OrganizationID: chatSecurityOrgA}
	mockStore.EXPECT().GetSession(gomock.Any(), chatSecuritySessionID).Return(chatSecuritySession(), nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: chatSecurityOrgA,
		UserID:         user.ID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: chatSecurityOrgA,
		UserID:         user.ID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	expectReadOnlyOrgMember(mockStore, project, user.ID)

	response := serveSessionChatSecurityRequest(t, chatSecurityServer(mockStore), user, sessionChatSecurityBody(t, "", ""))

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

func TestSessionChatRejectsAPIKeyScopedToAnotherOrganizationBeforeWrites(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := &types.User{ID: "user_tenant_a"}
	key := "hl-org-b"
	mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: key}).Return(&types.ApiKey{
		Key:            key,
		Owner:          user.ID,
		OwnerType:      types.OwnerTypeUser,
		Type:           types.APIkeytypeAPI,
		OrganizationID: chatSecurityOrgB,
	}, nil)
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil).AnyTimes()
	mockStore.EXPECT().EnsureUserMeta(gomock.Any(), gomock.Any()).Return(&types.UserMeta{ID: user.ID}, nil).AnyTimes()
	mockStore.EXPECT().GetSession(gomock.Any(), chatSecuritySessionID).Return(chatSecuritySession(), nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Times(0)
	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{}, nil, nil)
	auth.lastSeenCache.Store(user.ID, time.Now())
	request := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/chat", bytes.NewReader(sessionChatSecurityBody(t, "", "")))
	request.Header.Set("Authorization", "Bearer "+key)
	response := httptest.NewRecorder()

	auth.extractMiddleware(http.HandlerFunc(chatSecurityServer(mockStore).startChatSessionHandler)).ServeHTTP(response, request)

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

func TestSessionChatRejectsBodyReparentBeforeWrites(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := types.User{ID: "user_tenant_b", TokenType: types.TokenTypeSession}
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: chatSecurityOrgB,
		UserID:         user.ID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: chatSecurityOrgB,
		UserID:         user.ID,
		Role:           types.OrganizationRoleOwner,
	}, nil)
	mockStore.EXPECT().GetSession(gomock.Any(), chatSecuritySessionID).Return(chatSecuritySession(), nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: chatSecurityOrgA,
		UserID:         user.ID,
	}).Return(nil, store.ErrNotFound)

	response := serveSessionChatSecurityRequest(t, chatSecurityServer(mockStore), user, sessionChatSecurityBody(t, chatSecurityOrgB, chatSecurityProjectB))

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

func TestSessionChatRouteRejectsInactiveAccountsBeforeWrites(t *testing.T) {
	for state, setState := range accountStates {
		t.Run(state, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			user := &types.User{ID: "user_inactive"}
			setState(user)
			auth, request := credentialCases[0].setup(t, ctrl, mockStore, user)
			auth.lastSeenCache.Store(user.ID, time.Now())
			request.Method = http.MethodPost
			request.URL.Path = "/api/v1/sessions/chat"
			request.Body = io.NopCloser(bytes.NewReader(sessionChatSecurityBody(t, "", "")))
			server := chatSecurityServer(mockStore)
			response := httptest.NewRecorder()

			auth.extractMiddleware(http.HandlerFunc(server.startChatSessionHandler)).ServeHTTP(response, request)

			require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), user.AccountAccessError().Error())
		})
	}
}
