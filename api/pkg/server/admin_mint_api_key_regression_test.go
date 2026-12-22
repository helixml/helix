package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newAdminMintServer(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	return &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}, mockStore
}

func adminMintRequest(targetUserID, query string, admin *types.User) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+targetUserID+"/api-keys?"+query, nil)
	req = mux.SetURLVars(req, map[string]string{"id": targetUserID})
	return req.WithContext(setTestRequestUser(req.Context(), admin))
}

// Repeat mints of an embed key must return the existing unhashed key rather
// than creating a duplicate or returning a digest of a hashed key.
func TestAdminMintUserAPIKey_EmbedIdempotency(t *testing.T) {
	server, mockStore := newAdminMintServer(t)
	admin := &types.User{ID: "admin-1", Admin: true}
	secret := types.APIKeyPrefix + strings.Repeat("e", 44)
	existing := &types.ApiKey{
		Key: secret, Name: "embed-session", Owner: "user-456", OwnerType: types.OwnerTypeUser,
		Type: types.APIkeytypeEmbed, SessionID: "ses_1", EmbedInteractive: true,
	}
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
		Return(&types.User{ID: "user-456"}, nil)
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{
		Owner: "user-456", OwnerType: types.OwnerTypeUser,
	}).Return([]*types.ApiKey{existing}, nil)

	result, httpErr := server.adminMintUserAPIKey(nil,
		adminMintRequest("user-456", "name=embed-session&type=embed&session_id=ses_1&interactive=true", admin))

	require.Nil(t, httpErr)
	require.NotNil(t, result)
	require.Equal(t, secret, result.Key)
	require.Equal(t, types.APIKeyID(secret), result.ID)
}

// A hashed key with the same name is not usable and must not be returned as
// if it were the requested credential.
func TestAdminMintUserAPIKey_NeverReturnsHashedKeyOfSameName(t *testing.T) {
	server, mockStore := newAdminMintServer(t)
	admin := &types.User{ID: "admin-1", Admin: true}
	oldSecret := types.APIKeyPrefix + strings.Repeat("h", 44)
	hashed := types.HashAPIKeySecret(oldSecret)
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
		Return(&types.User{ID: "user-456"}, nil)
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{
		Owner: "user-456", OwnerType: types.OwnerTypeUser,
	}).Return([]*types.ApiKey{{
		Key: hashed, Name: "helixos", Owner: "user-456", OwnerType: types.OwnerTypeUser,
		Type: types.APIkeytypeAPI, OrganizationID: "org_1",
	}}, nil)
	var createdKey string
	mockStore.EXPECT().CreateAPIKey(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, key *types.ApiKey) (*types.ApiKey, error) {
			require.NotEqual(t, hashed, key.Key)
			require.False(t, types.IsHashedAPIKey(key.Key))
			require.Equal(t, "user-456", key.Owner)
			require.Equal(t, "helixos", key.Name)
			createdKey = key.Key
			return key, nil
		})

	result, httpErr := server.adminMintUserAPIKey(nil, adminMintRequest("user-456", "name=helixos", admin))

	require.Nil(t, httpErr)
	require.NotNil(t, result)
	require.NotEmpty(t, createdKey)
	require.Equal(t, createdKey, result.Key)
	require.NotEqual(t, hashed, result.Key)
	require.False(t, types.IsHashedAPIKey(result.Key))
}

func TestAdminMintUserAPIKey_EmbedRequiresBinding(t *testing.T) {
	server, mockStore := newAdminMintServer(t)
	admin := &types.User{ID: "admin-1", Admin: true}
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-456"}).
		Return(&types.User{ID: "user-456"}, nil)
	_, httpErr := server.adminMintUserAPIKey(nil, adminMintRequest("user-456", "name=embed&type=embed", admin))
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.StatusCode)
}
