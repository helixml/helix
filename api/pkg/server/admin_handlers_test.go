package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/auth"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/filestore"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestAdminResetPassword(t *testing.T) {
	tests := []struct {
		name           string
		adminUser      *types.User
		targetUserID   string
		requestBody    map[string]string
		setupMocks     func(*store.MockStore, *auth.MockAuthenticator)
		expectedStatus int
		expectedError  string
	}{
		{
			name: "successful password reset",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "user-456",
			requestBody: map[string]string{
				"new_password": "newSecurePassword123",
			},
			setupMocks: func(mockStore *store.MockStore, mockAuth *auth.MockAuthenticator) {
				targetUser := &types.User{
					ID:    "user-456",
					Email: "user@example.com",
				}
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
					Return(targetUser, nil).Times(2)
				mockAuth.EXPECT().
					UpdatePassword(gomock.Any(), "user-456", "newSecurePassword123").
					Return(nil)
			},
			expectedStatus: http.StatusOK,
		},
		{
			name: "non-admin cannot reset password",
			adminUser: &types.User{
				ID:    "user-123",
				Email: "user@example.com",
				Admin: false,
			},
			targetUserID: "user-456",
			requestBody: map[string]string{
				"new_password": "newSecurePassword123",
			},
			setupMocks:     func(mockStore *store.MockStore, mockAuth *auth.MockAuthenticator) {},
			expectedStatus: http.StatusForbidden,
			expectedError:  "only admins can reset user passwords",
		},
		{
			name: "missing user ID",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "",
			requestBody: map[string]string{
				"new_password": "newSecurePassword123",
			},
			setupMocks:     func(mockStore *store.MockStore, mockAuth *auth.MockAuthenticator) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "user ID is required",
		},
		{
			name: "empty password",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "user-456",
			requestBody: map[string]string{
				"new_password": "",
			},
			setupMocks:     func(mockStore *store.MockStore, mockAuth *auth.MockAuthenticator) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "new password is required",
		},
		{
			name: "user not found",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "nonexistent-user",
			requestBody: map[string]string{
				"new_password": "newSecurePassword123",
			},
			setupMocks: func(mockStore *store.MockStore, mockAuth *auth.MockAuthenticator) {
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "nonexistent-user"}).
					Return(nil, store.ErrNotFound)
			},
			expectedStatus: http.StatusNotFound,
			expectedError:  "user not found",
		},
		{
			name: "password too short",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "user-456",
			requestBody: map[string]string{
				"new_password": "short",
			},
			setupMocks: func(mockStore *store.MockStore, mockAuth *auth.MockAuthenticator) {
				targetUser := &types.User{
					ID:    "user-456",
					Email: "user@example.com",
				}
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
					Return(targetUser, nil)
				mockAuth.EXPECT().
					UpdatePassword(gomock.Any(), "user-456", "short").
					Return(assert.AnError)
			},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "failed to update password",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockStore := store.NewMockStore(ctrl)
			mockAuth := auth.NewMockAuthenticator(ctrl)

			tt.setupMocks(mockStore, mockAuth)

			server := &HelixAPIServer{
				Cfg:           authModeConfig(types.AuthProviderRegular),
				Store:         mockStore,
				authenticator: mockAuth,
			}

			body, err := json.Marshal(tt.requestBody)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/users/"+tt.targetUserID+"/password", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")

			// Set up mux vars
			req = mux.SetURLVars(req, map[string]string{"id": tt.targetUserID})

			// Set user in context
			ctx := setTestRequestUser(req.Context(), tt.adminUser)
			req = req.WithContext(ctx)

			rr := httptest.NewRecorder()

			result, httpErr := server.adminResetPassword(rr, req)

			if tt.expectedError != "" {
				require.NotNil(t, httpErr)
				assert.Contains(t, httpErr.Error(), tt.expectedError)
				httpError, ok := httpErr.(*system.HTTPError)
				require.True(t, ok, "expected *system.HTTPError")
				assert.Equal(t, tt.expectedStatus, httpError.StatusCode)
			} else {
				require.Nil(t, httpErr)
				require.NotNil(t, result)
				assert.Equal(t, tt.targetUserID, result.ID)
			}
		})
	}
}

func TestAdminResetPassword_InvalidJSON(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockStore := store.NewMockStore(ctrl)
	mockAuth := auth.NewMockAuthenticator(ctrl)

	server := &HelixAPIServer{
		Cfg:           authModeConfig(types.AuthProviderRegular),
		Store:         mockStore,
		authenticator: mockAuth,
	}

	adminUser := &types.User{
		ID:    "admin-123",
		Email: "admin@example.com",
		Admin: true,
	}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/users/user-456/password", bytes.NewReader([]byte("invalid json")))
	req.Header.Set("Content-Type", "application/json")
	req = mux.SetURLVars(req, map[string]string{"id": "user-456"})
	ctx := setTestRequestUser(req.Context(), adminUser)
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()

	_, httpErr := server.adminResetPassword(rr, req)

	require.NotNil(t, httpErr)
	assert.Equal(t, "Invalid request body", httpErr.Error())
	httpError, ok := httpErr.(*system.HTTPError)
	require.True(t, ok, "expected *system.HTTPError")
	assert.Equal(t, http.StatusBadRequest, httpError.StatusCode)
}

// Helper function to set request user in context (mirrors the actual implementation)
func setTestRequestUser(ctx context.Context, user *types.User) context.Context {
	return context.WithValue(ctx, userKey, *user)
}

func TestAdminDeleteUser(t *testing.T) {
	tests := []struct {
		name           string
		adminUser      *types.User
		targetUserID   string
		setupMocks     func(*store.MockStore)
		expectedStatus int
		expectedError  string
	}{
		{
			name: "successful user deletion",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "user-456",
			setupMocks: func(mockStore *store.MockStore) {
				targetUser := &types.User{
					ID:    "user-456",
					Email: "user@example.com",
				}
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
					Return(targetUser, nil)
				expectEmptyUserPurge(mockStore, "user-456")
				mockStore.EXPECT().
					DeleteUser(gomock.Any(), "user-456").
					Return(nil)
			},
			expectedStatus: http.StatusOK,
		},
		{
			name: "non-admin cannot delete user",
			adminUser: &types.User{
				ID:    "user-123",
				Email: "user@example.com",
				Admin: false,
			},
			targetUserID:   "user-456",
			setupMocks:     func(mockStore *store.MockStore) {},
			expectedStatus: http.StatusForbidden,
			expectedError:  "only admins can delete users",
		},
		{
			name: "cannot delete own account",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID:   "admin-123",
			setupMocks:     func(mockStore *store.MockStore) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "cannot delete your own account",
		},
		{
			name: "missing user ID",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID:   "",
			setupMocks:     func(mockStore *store.MockStore) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "user ID is required",
		},
		{
			name: "user not found",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "nonexistent-user",
			setupMocks: func(mockStore *store.MockStore) {
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "nonexistent-user"}).
					Return(nil, store.ErrNotFound)
			},
			expectedStatus: http.StatusNotFound,
			expectedError:  "user not found",
		},
		{
			name: "delete fails",
			adminUser: &types.User{
				ID:    "admin-123",
				Email: "admin@example.com",
				Admin: true,
			},
			targetUserID: "user-456",
			setupMocks: func(mockStore *store.MockStore) {
				targetUser := &types.User{
					ID:    "user-456",
					Email: "user@example.com",
				}
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
					Return(targetUser, nil)
				expectEmptyUserPurge(mockStore, "user-456")
				mockStore.EXPECT().
					DeleteUser(gomock.Any(), "user-456").
					Return(assert.AnError)
			},
			expectedStatus: http.StatusInternalServerError,
			expectedError:  "failed to delete user",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockStore := store.NewMockStore(ctrl)
			tt.setupMocks(mockStore)
			fs := filestore.NewMockFileStore(ctrl)
			fs.EXPECT().Delete(gomock.Any(), "users/user-456/").Return(nil).AnyTimes()

			server := &HelixAPIServer{
				Store: mockStore,
				Controller: &controller.Controller{Options: controller.Options{
					Config:    &config.ServerConfig{},
					Filestore: fs,
				}},
			}

			req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/users/"+tt.targetUserID, nil)

			// Set up mux vars
			req = mux.SetURLVars(req, map[string]string{"id": tt.targetUserID})

			// Set user in context
			ctx := setTestRequestUser(req.Context(), tt.adminUser)
			req = req.WithContext(ctx)

			rr := httptest.NewRecorder()

			result, httpErr := server.adminDeleteUser(rr, req)

			if tt.expectedError != "" {
				require.NotNil(t, httpErr)
				assert.Contains(t, httpErr.Error(), tt.expectedError)
				httpError, ok := httpErr.(*system.HTTPError)
				require.True(t, ok, "expected *system.HTTPError")
				assert.Equal(t, tt.expectedStatus, httpError.StatusCode)
			} else {
				require.Nil(t, httpErr)
				require.NotNil(t, result)
				assert.Equal(t, "user deleted successfully", result["message"])
				assert.Equal(t, tt.targetUserID, result["user_id"])
			}
		})
	}
}

// expectEmptyUserPurge expects the teardown reads for a user who owns no
// organizations, sessions, projects, repositories or agents, plus the API key
// revocation that precedes them.
func expectEmptyUserPurge(mockStore *store.MockStore, userID string) {
	gomock.InOrder(
		mockStore.EXPECT().ListOrganizationMemberships(gomock.Any(), &store.ListOrganizationMembershipsQuery{UserID: userID}).
			Return(nil, nil),
		mockStore.EXPECT().GetWalletByUser(gomock.Any(), userID).Return(nil, store.ErrNotFound),
		mockStore.EXPECT().RevokeUserAPIKeys(gomock.Any(), userID).Return(nil),
		mockStore.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
			Owner: userID, OwnerType: types.OwnerTypeUser, IncludeExternalAgents: true,
		}).Return(nil, int64(0), nil),
		mockStore.EXPECT().ListSandboxes(gomock.Any(), &store.ListSandboxesQuery{Owner: userID}).Return(nil, nil),
		mockStore.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{UserID: userID}).Return(nil, nil),
		mockStore.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OwnerID: userID}).Return(nil, nil),
		mockStore.EXPECT().ListApps(gomock.Any(), &store.ListAppsQuery{Owner: userID, OwnerType: types.OwnerTypeUser}).Return(nil, nil),
	)
}

// The point of this endpoint is that an orchestrator stops putting a whole fleet
// of people's agents on one shared account. These pin the three properties that
// makes safe: only an admin may call it, the key really is owned by the target
// user (not the caller), and it will not conjure an identity for someone who is
// not already a Helix user — the boundary that still holds once the orchestrator
// calling it is web-facing and anyone can sign up there.
func TestAdminMintUserAPIKey(t *testing.T) {
	admin := &types.User{ID: "admin-123", Email: "admin@example.com", Admin: true}

	tests := []struct {
		name           string
		caller         *types.User
		targetUserID   string
		keyName        string
		setupMocks     func(*store.MockStore)
		expectedStatus int
		expectedError  string
		expectedKey    string
	}{
		{
			name:         "mints a key owned by the target user",
			caller:       admin,
			targetUserID: "user-456",
			keyName:      "helixos",
			setupMocks: func(mockStore *store.MockStore) {
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
					Return(&types.User{ID: "user-456", Email: "chris@helix.ml"}, nil)
				mockStore.EXPECT().
					ListAPIKeys(gomock.Any(), gomock.Any()).
					Return([]*types.ApiKey{}, nil)
				mockStore.EXPECT().
					CreateAPIKey(gomock.Any(), gomock.Any()).
					DoAndReturn(func(_ context.Context, key *types.ApiKey) (*types.ApiKey, error) {
						// The whole point: owned by them, not by the admin who asked.
						assert.Equal(t, "user-456", key.Owner)
						assert.Equal(t, "helixos", key.Name)
						// Real key material, generated for us rather than left empty
						// (the store rejects an unset Key).
						assert.NotEmpty(t, key.Key)
						key.Key = "hl-minted"
						return key, nil
					})
			},
			expectedStatus: http.StatusOK,
			expectedKey:    "hl-minted",
		},
		{
			name:         "re-minting the same name returns the existing key",
			caller:       admin,
			targetUserID: "user-456",
			keyName:      "helixos",
			setupMocks: func(mockStore *store.MockStore) {
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
					Return(&types.User{ID: "user-456"}, nil)
				mockStore.EXPECT().
					ListAPIKeys(gomock.Any(), gomock.Any()).
					Return([]*types.ApiKey{
						{Key: "hl-existing", Name: "helixos", Owner: "user-456", Type: types.APIkeytypeAPI},
						{Key: "hl-other", Name: "cli", Owner: "user-456", Type: types.APIkeytypeAPI},
					}, nil)
				// No CreateAPIKey: minting on every login must not pile up live
				// credentials.
			},
			expectedStatus: http.StatusOK,
			expectedKey:    "hl-existing",
		},
		{
			name:           "non-admin is refused",
			caller:         &types.User{ID: "user-789", Admin: false},
			targetUserID:   "user-456",
			keyName:        "helixos",
			setupMocks:     func(_ *store.MockStore) {},
			expectedStatus: http.StatusForbidden,
			expectedError:  "only admins can mint API keys for other users",
		},
		{
			name:         "will not mint for someone who is not a Helix user",
			caller:       admin,
			targetUserID: "signed-up-elsewhere",
			keyName:      "helixos",
			setupMocks: func(mockStore *store.MockStore) {
				mockStore.EXPECT().
					GetUser(gomock.Any(), &store.GetUserQuery{ID: "signed-up-elsewhere"}).
					Return(nil, store.ErrNotFound)
			},
			expectedStatus: http.StatusNotFound,
			expectedError:  "user not found",
		},
		{
			name:           "name is required",
			caller:         admin,
			targetUserID:   "user-456",
			keyName:        "",
			setupMocks:     func(_ *store.MockStore) {},
			expectedStatus: http.StatusBadRequest,
			expectedError:  "name is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockStore := store.NewMockStore(ctrl)
			tt.setupMocks(mockStore)
			server := &HelixAPIServer{
				Store:      mockStore,
				Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
			}

			req := httptest.NewRequest(http.MethodPost,
				"/api/v1/admin/users/"+tt.targetUserID+"/api-keys?name="+tt.keyName, nil)
			req = mux.SetURLVars(req, map[string]string{"id": tt.targetUserID})
			req = req.WithContext(setTestRequestUser(req.Context(), tt.caller))

			result, httpErr := server.adminMintUserAPIKey(httptest.NewRecorder(), req)

			if tt.expectedError != "" {
				require.NotNil(t, httpErr)
				assert.Contains(t, httpErr.Error(), tt.expectedError)
				assert.Equal(t, tt.expectedStatus, httpErr.StatusCode)
			} else {
				require.Nil(t, httpErr)
				require.NotNil(t, result)
				assert.Equal(t, tt.expectedKey, result.Key)
				assert.Equal(t, tt.targetUserID, result.Owner)
			}
		})
	}
}
