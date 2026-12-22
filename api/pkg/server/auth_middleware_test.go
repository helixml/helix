package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	authpkg "github.com/helixml/helix/api/pkg/auth"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

func TestExtractMiddlewareEnforcesWaitlistForSessionsAndTokens(t *testing.T) {
	for _, tc := range []struct {
		name       string
		useSession bool
		waitlisted bool
		wantStatus int
	}{
		{name: "waitlisted session", useSession: true, waitlisted: true, wantStatus: http.StatusForbidden},
		{name: "approved session", useSession: true, wantStatus: http.StatusNoContent},
		{name: "waitlisted token", waitlisted: true, wantStatus: http.StatusForbidden},
		{name: "approved token", wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			user := &types.User{ID: "user-123", Waitlisted: tc.waitlisted}
			var authenticator authpkg.Authenticator
			var sessionManager *authpkg.SessionManager

			request := httptest.NewRequest(http.MethodGet, "/api/v1/organizations", nil)
			if tc.useSession {
				mockStore.EXPECT().GetUserSession(gomock.Any(), "session-123").Return(&types.UserSession{
					ID: "session-123", UserID: user.ID, ExpiresAt: time.Now().Add(time.Hour), LastUsedAt: time.Now(),
				}, nil)
				mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil)
				sessionManager = authpkg.NewSessionManager(mockStore, nil, nil)
				request.AddCookie(&http.Cookie{Name: authpkg.SessionCookieName, Value: "session-123"})
			} else {
				mockAuth := authpkg.NewMockAuthenticator(ctrl)
				mockAuth.EXPECT().ValidateUserToken(gomock.Any(), "token-123").Return(user, nil)
				mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: user.ID}).Return(&types.UserMeta{ID: user.ID}, nil)
				authenticator = mockAuth
				request.Header.Set("Authorization", "Bearer token-123")
			}

			auth := newAuthMiddleware(authenticator, nil, mockStore, authMiddlewareConfig{
				adminUserIDs: []string{user.ID},
			}, nil, sessionManager)
			auth.lastSeenCache.Store(user.ID, time.Now())
			handler := auth.extractMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			assert.Equal(t, tc.wantStatus, response.Code)
		})
	}
}

func TestDirectAPIAuthRejectsWaitlistedUser(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	mockAuth := authpkg.NewMockAuthenticator(ctrl)
	user := &types.User{ID: "user-123", Waitlisted: true}
	mockAuth.EXPECT().ValidateUserToken(gomock.Any(), "token-123").Return(user, nil)
	mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: user.ID}).Return(&types.UserMeta{ID: user.ID}, nil)
	auth := newAuthMiddleware(mockAuth, nil, mockStore, authMiddlewareConfig{}, nil, nil)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request.Header.Set("Authorization", "Bearer token-123")
	response := httptest.NewRecorder()

	auth.auth(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code)
}

// The OpenAI/Anthropic-compatible routes are wrapped by auth() alone; a
// request without a credential must not reach them as an empty user.
func TestDirectAPIAuthRejectsAnonymousRequest(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/models", "/v1/responses", "/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			auth := newAuthMiddleware(nil, nil, store.NewMockStore(ctrl), authMiddlewareConfig{}, nil, nil)
			request := httptest.NewRequest(http.MethodPost, path, nil)
			response := httptest.NewRecorder()
			reached := false

			auth.auth(func(w http.ResponseWriter, _ *http.Request) {
				reached = true
				w.WriteHeader(http.StatusNoContent)
			})(response, request)

			assert.Equal(t, http.StatusUnauthorized, response.Code)
			assert.False(t, reached, "handler must not run without a credential")
		})
	}
}

// The browser model picker reads /v1/models with only the BFF session
// cookie. The cookie authenticates safe methods; a cookie-only POST (no CSRF
// check on these routes) does not.
func TestDirectAPIAuthAcceptsSessionCookieForSafeMethods(t *testing.T) {
	for _, tc := range []struct {
		method     string
		wantStatus int
	}{
		{http.MethodGet, http.StatusNoContent},
		{http.MethodPost, http.StatusUnauthorized},
	} {
		t.Run(tc.method, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			user := &types.User{ID: "user-123"}
			if tc.method == http.MethodGet {
				mockStore.EXPECT().GetUserSession(gomock.Any(), "session-123").Return(&types.UserSession{
					ID: "session-123", UserID: user.ID, ExpiresAt: time.Now().Add(time.Hour), LastUsedAt: time.Now(),
				}, nil)
				mockStore.EXPECT().GetUser(gomock.Any(), gomock.Any()).Return(user, nil).AnyTimes()
			}
			auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{adminUserIDs: []string{"nobody"}}, nil,
				authpkg.NewSessionManager(mockStore, nil, nil))
			auth.lastSeenCache.Store(user.ID, time.Now())
			request := httptest.NewRequest(tc.method, "/v1/models", nil)
			request.AddCookie(&http.Cookie{Name: authpkg.SessionCookieName, Value: "session-123"})
			response := httptest.NewRecorder()

			auth.auth(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})(response, request)

			assert.Equal(t, tc.wantStatus, response.Code)
		})
	}
}

// A CORS preflight carries no credential; the handler answers it.
func TestDirectAPIAuthPassesPreflightToHandler(t *testing.T) {
	ctrl := gomock.NewController(t)
	auth := newAuthMiddleware(nil, nil, store.NewMockStore(ctrl), authMiddlewareConfig{}, nil, nil)
	request := httptest.NewRequest(http.MethodOptions, "/v1/chat/completions", nil)
	response := httptest.NewRecorder()

	auth.auth(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})(response, request)

	assert.Equal(t, http.StatusNoContent, response.Code)
}

func TestExtractMiddlewareRejectsWaitlistedPersonalAPIKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := &types.User{ID: "user-123", Waitlisted: true}
	mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-waitlisted"}).Return(&types.ApiKey{
		Key: "hl-waitlisted", Owner: user.ID, OwnerType: types.OwnerTypeUser, Type: types.APIkeytypeAPI,
	}, nil)
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil)
	mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: user.ID}).Return(&types.UserMeta{ID: user.ID}, nil)
	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: []string{user.ID},
	}, nil, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/organizations", nil)
	request.Header.Set("Authorization", "Bearer hl-waitlisted")
	response := httptest.NewRecorder()

	auth.extractMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code)
}

func TestUserWebSocketRejectsWaitlistedUser(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	mockAuth := authpkg.NewMockAuthenticator(ctrl)
	user := &types.User{ID: "user-123", Waitlisted: true}
	mockAuth.EXPECT().ValidateUserToken(gomock.Any(), "token-123").Return(user, nil)
	mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: user.ID}).Return(&types.UserMeta{ID: user.ID}, nil)
	auth := newAuthMiddleware(mockAuth, nil, mockStore, authMiddlewareConfig{}, nil, nil)
	server := &HelixAPIServer{Store: mockStore, authMiddleware: auth}
	router := mux.NewRouter()
	server.startUserWebSocketServer(context.Background(), router, "/api/v1/ws/user")
	request := httptest.NewRequest(http.MethodGet, "/api/v1/ws/user?session_id=session-123", nil)
	request.Header.Set("Authorization", "Bearer token-123")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	assert.Equal(t, http.StatusForbidden, response.Code)
}

func TestIsAdminWithContext_EmptyUserID(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: nil,
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), "")
	assert.False(t, result, "empty userID should return false")
}

func TestIsAdminWithContext_DevMode_EveryoneIsAdmin(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	// No database calls expected when AdminUserIDs contains "all"

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: []string{config.AdminAllUsers},
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), "any-user-id")
	assert.True(t, result, "with ADMIN_USER_IDS=all, any user should be admin")
}

func TestIsAdminWithContext_SpecificUserInList(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	userID := "user-123"
	// No database calls expected when user is in the admin list

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: []string{"user-123", "user-456"},
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), userID)
	assert.True(t, result, "user in ADMIN_USER_IDS list should be admin")
}

func TestIsAdminWithContext_UserNotInList_ChecksDatabase(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	userID := "user-789"

	// User is not in the admin list, so database should be checked
	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: userID}).
		Return(&types.User{
			ID:    userID,
			Admin: true,
		}, nil)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: []string{"user-123", "user-456"}, // user-789 not in list
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), userID)
	assert.True(t, result, "user not in list but Admin=true in database should be admin")
}

func TestIsAdminWithContext_DatabaseAdmin_True(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	userID := "user-123"

	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: userID}).
		Return(&types.User{
			ID:    userID,
			Admin: true,
		}, nil)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: nil, // Empty list - use database
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), userID)
	assert.True(t, result, "user with Admin=true in database should be admin")
}

func TestIsAdminWithContext_DatabaseAdmin_False(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	userID := "user-456"

	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: userID}).
		Return(&types.User{
			ID:    userID,
			Admin: false,
		}, nil)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: nil, // Empty list - use database
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), userID)
	assert.False(t, result, "user with Admin=false in database should not be admin")
}

func TestIsAdminWithContext_UserNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	userID := "nonexistent-user"

	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: userID}).
		Return(nil, nil)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: nil, // Empty list - use database
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), userID)
	assert.False(t, result, "user not found should return false")
}

func TestIsAdminWithContext_DatabaseError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	userID := "user-789"

	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: userID}).
		Return(nil, errors.New("database connection error"))

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: nil, // Empty list - use database
	}, nil, nil)

	result := auth.isAdminWithContext(context.Background(), userID)
	assert.False(t, result, "database error should return false")
}

func TestGetUserFromToken_OrgAPIKeyDoesNotInheritAdmin(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)

	// The key owner is a global admin (dev mode: everyone is admin), but the
	// key is labelled with an organization — it must not wield that admin.
	mockStore.EXPECT().
		GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-orgkey"}).
		Return(&types.ApiKey{
			Key:            "hl-orgkey",
			Name:           "org key",
			Type:           types.APIkeytypeAPI,
			Owner:          "user-123",
			OwnerType:      types.OwnerTypeUser,
			OrganizationID: "org-1",
		}, nil)
	// Exactly one user load (the key owner): the admin lookup must be skipped.
	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-123"}).
		Times(1).
		Return(&types.User{ID: "user-123", Admin: true}, nil)
	mockStore.EXPECT().
		EnsureUserMeta(gomock.Any(), types.UserMeta{ID: "user-123"}).
		Return(&types.UserMeta{ID: "user-123"}, nil)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: []string{config.AdminAllUsers},
	}, nil, nil)

	user, err := auth.getUserFromToken(context.Background(), "hl-orgkey")
	assert.NoError(t, err)
	assert.False(t, user.Admin, "org-scoped key must not inherit the creator's global admin")
	assert.Equal(t, "org-1", user.OrganizationID)
}

func TestGetUserFromToken_PersonalAPIKeyInheritsAdmin(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)

	mockStore.EXPECT().
		GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-personal"}).
		Return(&types.ApiKey{
			Key:       "hl-personal",
			Name:      "personal key",
			Type:      types.APIkeytypeAPI,
			Owner:     "user-123",
			OwnerType: types.OwnerTypeUser,
		}, nil)
	mockStore.EXPECT().
		GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-123"}).
		Return(&types.User{ID: "user-123"}, nil)
	mockStore.EXPECT().
		EnsureUserMeta(gomock.Any(), types.UserMeta{ID: "user-123"}).
		Return(&types.UserMeta{ID: "user-123"}, nil)

	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
		adminUserIDs: []string{"user-123"},
	}, nil, nil)

	user, err := auth.getUserFromToken(context.Background(), "hl-personal")
	assert.NoError(t, err)
	assert.True(t, user.Admin, "personal key keeps the owner's admin status")
	assert.Empty(t, user.OrganizationID)
}

// A Helix API key in the Authorization header wins over the browser's own
// Helix session cookie. An embed key in an iframe on another product's page
// (Helix Recruiter) is sent by a browser that may also hold the viewer's
// session; a waitlisted viewer's cookie must not turn the embed's request
// into "waiting for approval", nor any other viewer's into theirs.
func TestExtractMiddlewareExplicitAPIKeyBeatsSessionCookie(t *testing.T) {
	for name, withKey := range map[string]func(*http.Request){
		"authorization header": func(r *http.Request) { r.Header.Set("Authorization", "Bearer hl-embed") },
		// WebSockets and EventSource cannot set headers, so the embed puts its
		// key in the query string: this is how the desktop stream connects.
		"query parameter": func(r *http.Request) { r.URL.RawQuery = "access_token=hl-embed" },
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			service := &types.User{ID: "usr-service"}
			// No GetUserSession expectation: the viewer's session must not be read.
			mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-embed"}).Return(&types.ApiKey{
				Key: "hl-embed", Owner: service.ID, OwnerType: types.OwnerTypeUser, Type: types.APIkeytypeAPI,
			}, nil)
			mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: service.ID}).Return(service, nil).AnyTimes()
			mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: service.ID}).Return(&types.UserMeta{ID: service.ID}, nil).AnyTimes()
			auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{}, nil, authpkg.NewSessionManager(mockStore, nil, nil))
			auth.lastSeenCache.Store(service.ID, time.Now())
			request := httptest.NewRequest(http.MethodGet, "/api/v1/external-agents/ses_A/ws/stream", nil)
			request.AddCookie(&http.Cookie{Name: authpkg.SessionCookieName, Value: "viewer-session"})
			withKey(request)
			response := httptest.NewRecorder()

			var seen string
			auth.extractMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = getRequestUser(r).ID
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(response, request)

			assert.Equal(t, http.StatusNoContent, response.Code)
			assert.Equal(t, service.ID, seen, "the request must be authorised as the key's owner, not the cookie's")
		})
	}
}

// App keys and non-personal keys never carry their owner's global admin.
func TestGetUserFromToken_NonPersonalKeysDoNotInheritAdmin(t *testing.T) {
	cases := map[string]struct {
		key     *types.ApiKey
		wantApp string
	}{
		"app key with app id": {
			key: &types.ApiKey{Key: "hl-app", Name: "app key", Owner: "user-123", OwnerType: types.OwnerTypeUser,
				Type: types.APIkeytypeApp, AppID: &sql.NullString{String: "app_1", Valid: true}},
			wantApp: "app_1",
		},
		"app key without app id": {
			key: &types.ApiKey{Key: "hl-app", Name: "app key", Owner: "user-123", OwnerType: types.OwnerTypeUser,
				Type: types.APIkeytypeApp},
		},
		"task-only embed key": {
			key: &types.ApiKey{Key: "hl-app", Name: "embed key", Owner: "user-123", OwnerType: types.OwnerTypeUser,
				Type: types.APIkeytypeEmbed, SpecTaskID: "spt_1"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-app"}).Return(tc.key, nil)
			mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-123"}).
				Return(&types.User{ID: "user-123", Admin: true}, nil)
			mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: "user-123"}).
				Return(&types.UserMeta{ID: "user-123"}, nil)
			auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{
				adminUserIDs: []string{config.AdminAllUsers},
			}, nil, nil)

			user, err := auth.getUserFromToken(context.Background(), "hl-app")
			assert.NoError(t, err)
			assert.False(t, user.Admin, "non-personal key must not inherit the owner's global admin")
			assert.Equal(t, tc.key.Type, user.APIKeyType)
			assert.Equal(t, tc.wantApp, user.AppID)
		})
	}
}

// An app-typed key without an app id is still confined to the app chat
// paths; it must not fall through as an ordinary key.
func TestAppKeyWithoutAppIDRejectedOffAppPaths(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	key := &types.ApiKey{Key: "hl-app", Name: "app key", Owner: "user-123", OwnerType: types.OwnerTypeUser,
		Type: types.APIkeytypeApp}
	mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-app"}).Return(key, nil).AnyTimes()
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-123"}).
		Return(&types.User{ID: "user-123"}, nil).AnyTimes()
	mockStore.EXPECT().EnsureUserMeta(gomock.Any(), types.UserMeta{ID: "user-123"}).
		Return(&types.UserMeta{ID: "user-123"}, nil).AnyTimes()
	auth := newAuthMiddleware(nil, nil, mockStore, authMiddlewareConfig{}, nil, nil)

	for name, serve := range map[string]func(http.Handler) http.Handler{
		"extract": auth.extractMiddleware,
		"auth": func(next http.Handler) http.Handler {
			return auth.auth(next.ServeHTTP)
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{"/api/v1/status", "/v1/models", "/api/v1/api_keys"} {
				request := httptest.NewRequest(http.MethodGet, path, nil)
				request.Header.Set("Authorization", "Bearer hl-app")
				response := httptest.NewRecorder()
				reached := false
				serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reached = true
					w.WriteHeader(http.StatusNoContent)
				})).ServeHTTP(response, request)
				assert.Equal(t, http.StatusForbidden, response.Code, path)
				assert.False(t, reached, path)
			}
		})
	}
}
