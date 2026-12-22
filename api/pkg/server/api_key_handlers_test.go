package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestGetAPIKeysReturnsStableLatestPersonalKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	user := &types.User{ID: "user_1", Type: types.OwnerTypeUser}
	older := &types.ApiKey{
		Created:   time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
		Owner:     user.ID,
		OwnerType: user.Type,
		Key:       "hl-older",
		Name:      "API Key",
		Type:      types.APIkeytypeAPI,
	}
	newer := &types.ApiKey{
		Created:   time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC),
		Owner:     user.ID,
		OwnerType: user.Type,
		Key:       "hl-newer",
		Name:      "API Key",
		Type:      types.APIkeytypeAPI,
	}
	organizationKey := &types.ApiKey{
		Created:        time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC),
		Owner:          user.ID,
		OwnerType:      user.Type,
		Key:            "hl-organization",
		Name:           "Organization Key",
		Type:           types.APIkeytypeAPI,
		OrganizationID: "org_1",
	}
	allKeys := []*types.ApiKey{older, organizationKey, newer}

	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{
		Owner: user.ID, OwnerType: user.Type, Type: types.APIkeytypeAPI,
	}).Return(allKeys, nil).Times(2)
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{
		Owner: user.ID, OwnerType: user.Type,
	}).Return(allKeys, nil).Times(2)

	server := &HelixAPIServer{
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}

	for range 2 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/api_keys", nil)
		req = req.WithContext(setRequestUser(context.Background(), *user))
		keys, err := server.getAPIKeys(nil, req)
		require.NoError(t, err)
		require.Len(t, keys, 1)
		require.Equal(t, newer.Key, keys[0].Key)
	}
}

func TestPersonalAPIKeyRejectsScopedKeys(t *testing.T) {
	base := types.ApiKey{Type: types.APIkeytypeAPI}
	require.True(t, isPersonalAPIKey(&base))

	for name, mutate := range map[string]func(*types.ApiKey){
		"organization": func(key *types.ApiKey) { key.OrganizationID = "org_1" },
		"project":      func(key *types.ApiKey) { key.ProjectID = "prj_1" },
		"spec task":    func(key *types.ApiKey) { key.SpecTaskID = "spt_1" },
		"session":      func(key *types.ApiKey) { key.SessionID = "ses_1" },
	} {
		t.Run(name, func(t *testing.T) {
			key := base
			mutate(&key)
			require.False(t, isPersonalAPIKey(&key))
		})
	}
}

// fakeAPIKey builds a key-shaped test fixture at runtime, so no
// secret-looking literal is committed for the secret scanner to flag.
func fakeAPIKey(fill string) string {
	return types.APIKeyPrefix + strings.Repeat(fill, 44)
}

func orgScopedKeyUser() types.User {
	return types.User{
		ID:             "user_1",
		Type:           types.OwnerTypeUser,
		Token:          fakeAPIKey("g"),
		TokenType:      types.TokenTypeAPIKey,
		APIKeyType:     types.APIkeytypeAPI,
		OrganizationID: "org_1",
	}
}

// A scoped key must not be able to read its owner's unscoped personal key.
func TestGetAPIKeys_ScopedKeyCannotReadPersonalKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}

	for name, user := range map[string]types.User{
		"organization": orgScopedKeyUser(),
		"session": {
			ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("s"),
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, SessionID: "ses_1",
		},
		"project": {
			ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("j"),
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, ProjectID: "prj_1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/api_keys", nil)
			req = req.WithContext(setRequestUser(context.Background(), user))
			keys, err := server.getAPIKeys(nil, req)
			require.Nil(t, keys)
			var httpErr *system.HTTPError
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}
}

// An org-scoped key listing with a filter sees only keys in its organization
// and in full only itself; every other key is reduced to its prefix whatever
// its type. Other organizations' keys and the owner's personal key are hidden.
func TestGetAPIKeys_ScopedKeyListIsRedacted(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}
	user := orgScopedKeyUser()
	personal := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("p"), Type: types.APIkeytypeAPI}
	self := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: user.Token, Type: types.APIkeytypeAPI, OrganizationID: "org_1"}
	app := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("a"), Type: types.APIkeytypeApp,
		AppID: &sql.NullString{String: "app_1", Valid: true}}
	otherOrg := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("o"), Type: types.APIkeytypeAPI, OrganizationID: "org_2"}
	otherOrgApp := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("b"), Type: types.APIkeytypeApp,
		AppID: &sql.NullString{String: "app_2", Valid: true}, OrganizationID: "org_2"}
	all := []*types.ApiKey{personal, self, app, otherOrg, otherOrgApp}
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), gomock.Any()).Return(all, nil).Times(2)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").Return(&types.App{ID: "app_1", Owner: user.ID, OrganizationID: "org_1"}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_2").Return(&types.App{ID: "app_2", Owner: user.ID, OrganizationID: "org_2"}, nil).AnyTimes()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/api_keys?types=all", nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	keys, err := server.getAPIKeys(nil, req)
	require.NoError(t, err)
	require.Len(t, keys, 2)
	require.Equal(t, user.Token, keys[0].Key)
	require.Equal(t, "hl-aaaa", keys[1].Key)
	require.Equal(t, "hl-aaaa", keys[1].KeyPrefix)
	require.Equal(t, types.APIKeyID(app.Key), keys[1].ID)
	// The store's copy must not be mutated.
	require.Equal(t, fakeAPIKey("a"), app.Key)
}

// A scoped key must not be able to mint an unscoped personal key.
func TestCreateAPIKey_ScopedKeyCannotMintPersonalKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	// No store expectations: any write fails the test.
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}

	for name, body := range map[string]string{
		"query": "",
		"body":  `{"name":"x","type":"api","app_id":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			target := "/api/v1/api_keys"
			if body == "" {
				target += "?name=x"
			}
			req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
			req = req.WithContext(setRequestUser(context.Background(), orgScopedKeyUser()))
			key, err := server.createAPIKey(nil, req)
			require.Empty(t, key)
			var httpErr *system.HTTPError
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}
}

// A scoped key may still mint an app key (the CLI does this for bots), and a
// personal key or browser session may mint a personal key.
func TestCreateAPIKey_AllowedCallers(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}
	// The app key's agent belongs to the caller, in the scoped key's org.
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").Return(&types.App{ID: "app_1", Owner: "user_1", OrganizationID: "org_1"}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{OrganizationID: "org_1", UserID: "user_1", Role: types.OrganizationRoleMember}, nil)
	mockStore.EXPECT().CreateAPIKey(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, key *types.ApiKey) (*types.ApiKey, error) { return key, nil },
	).Times(3)

	scoped := orgScopedKeyUser()
	personal := types.User{ID: "user_1", Type: types.OwnerTypeUser, Token: "hl-personal", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI}
	session := types.User{ID: "user_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}

	cases := []struct {
		user   types.User
		target string
		body   string
	}{
		{scoped, "/api/v1/api_keys", `{"name":"bot","type":"app","app_id":"app_1"}`},
		{personal, "/api/v1/api_keys?name=x", ""},
		{session, "/api/v1/api_keys?name=x", ""},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, c.target, strings.NewReader(c.body))
		req = req.WithContext(setRequestUser(context.Background(), c.user))
		key, err := server.createAPIKey(nil, req)
		require.NoError(t, err)
		require.NotEmpty(t, key)
	}
}

// The account page regenerates the personal key with app_id "". api_keys.app_id
// references apps(id), so it must be stored as NULL, not as an empty string.
func TestCreateAPIKey_EmptyAppIDStoredAsNull(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}
	mockStore.EXPECT().CreateAPIKey(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, key *types.ApiKey) (*types.ApiKey, error) {
			require.Nil(t, key.AppID)
			require.Equal(t, types.APIkeytypeAPI, key.Type)
			return key, nil
		},
	)

	session := types.User{ID: "user_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/api_keys", strings.NewReader(`{"name":"API Key","type":"api","app_id":""}`))
	req = req.WithContext(setRequestUser(context.Background(), session))
	key, err := server.createAPIKey(nil, req)
	require.NoError(t, err)
	require.NotEmpty(t, key)
}

// Agent-scoped keys (project, session, spec task and confined task keys)
// cannot list, mint or delete any API key.
func TestAgentScopedKeysCannotManageAPIKeys(t *testing.T) {
	users := map[string]types.User{
		"project":   {ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("j"), TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, ProjectID: "prj_1"},
		"session":   {ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("s"), TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, SessionID: "ses_1"},
		"spec task": {ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("t"), TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, SpecTaskID: "spt_1"},
		"confined":  {ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("f"), TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, SessionID: "ses_1", SpecTaskID: "spt_1", TaskConfined: true},
	}
	for name, user := range users {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{
				Store:      mockStore,
				Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
			}
			var httpErr *system.HTTPError

			getReq := httptest.NewRequest(http.MethodGet, "/api/v1/api_keys?types=all", nil)
			getReq = getReq.WithContext(setRequestUser(context.Background(), user))
			_, err := server.getAPIKeys(nil, getReq)
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)

			postReq := httptest.NewRequest(http.MethodPost, "/api/v1/api_keys", strings.NewReader(`{"name":"x","type":"api","app_id":""}`))
			postReq = postReq.WithContext(setRequestUser(context.Background(), user))
			_, err = server.createAPIKey(nil, postReq)
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)

			delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/api_keys?key=hl-somekey", nil)
			delReq = delReq.WithContext(setRequestUser(context.Background(), user))
			_, err = server.deleteAPIKey(nil, delReq)
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}
}

// An org key may delete its own org's keys by derived ID, but never the
// owner's personal key, an org key from another org, or another user's key.
func TestDeleteAPIKey_OrgScopedScopeAndID(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := orgScopedKeyUser()
	ownPersonal := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("p"), Type: types.APIkeytypeAPI}
	ownOrg := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("o"), Type: types.APIkeytypeAPI, OrganizationID: "org_1"}
	otherOrg := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: fakeAPIKey("x"), Type: types.APIkeytypeAPI, OrganizationID: "org_2"}
	otherOwner := &types.ApiKey{Owner: "user_2", OwnerType: types.OwnerTypeUser, Key: fakeAPIKey("y"), Type: types.APIkeytypeAPI, OrganizationID: "org_1"}
	all := []*types.ApiKey{ownPersonal, ownOrg, otherOrg, otherOwner}
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{Owner: user.ID, OwnerType: user.Type}).Return(all, nil).AnyTimes()

	var httpErr *system.HTTPError
	for name, c := range map[string]struct {
		key  *types.ApiKey
		want int
	}{
		"personal key":    {ownPersonal, http.StatusForbidden},
		"other org key":   {otherOrg, http.StatusForbidden},
		"other owner key": {otherOwner, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/api_keys?key="+types.APIKeyID(c.key.Key), nil)
			req = req.WithContext(setRequestUser(context.Background(), user))
			_, err := server.deleteAPIKey(nil, req)
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, c.want, httpErr.StatusCode)
		})
	}

	mockStore.EXPECT().DeleteAPIKey(gomock.Any(), ownOrg.Key).Return(nil)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/api_keys?key="+types.APIKeyID(ownOrg.Key), nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	deleted, err := server.deleteAPIKey(nil, req)
	require.NoError(t, err)
	require.Equal(t, types.APIKeyID(ownOrg.Key), deleted)
}

// Personal callers can delete by derived key ID; the store receives the
// stored value behind that ID.
func TestDeleteAPIKey_PersonalByID(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("p"), TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI}
	secret := fakeAPIKey("q")
	hashed := types.HashAPIKeySecret(secret)
	stored := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: hashed, KeyPrefix: "hl-qqqq", Type: types.APIkeytypeApp,
		AppID: &sql.NullString{String: "app_1", Valid: true}}
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{Owner: user.ID, OwnerType: user.Type}).Return([]*types.ApiKey{stored}, nil)
	mockStore.EXPECT().DeleteAPIKey(gomock.Any(), hashed).Return(nil)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/api_keys?key="+types.APIKeyID(secret), nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	deleted, err := server.deleteAPIKey(nil, req)
	require.NoError(t, err)
	require.Equal(t, types.APIKeyID(secret), deleted)
}

// Scoped callers never see plaintext secrets of app, embed or bot-instance
// keys they did not present, and hashes are never returned as key secrets.
func TestGetAPIKeys_ScopedCallerNeverGetsHashesOrOtherSecrets(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}
	user := orgScopedKeyUser()
	appSecret := fakeAPIKey("a")
	appHashed := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: types.HashAPIKeySecret(appSecret), KeyPrefix: "hl-aaaa",
		Type: types.APIkeytypeApp, AppID: &sql.NullString{String: "app_1", Valid: true}, OrganizationID: "org_1"}
	embedSecret := fakeAPIKey("e")
	embed := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: embedSecret, Type: types.APIkeytypeEmbed, OrganizationID: "org_1"}
	botSecret := fakeAPIKey("b")
	bot := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: botSecret, Type: types.APIkeytypeBotInstance, OrganizationID: "org_1"}
	all := []*types.ApiKey{appHashed, embed, bot}
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), gomock.Any()).Return(all, nil).Times(2)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/api_keys?types=all", nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	keys, err := server.getAPIKeys(nil, req)
	require.NoError(t, err)
	require.Len(t, keys, 3)
	for _, key := range keys {
		require.Equal(t, "hl-", key.Key[:3])
		require.NotContains(t, key.Key, "sha256:")
		require.NotEqual(t, appSecret, key.Key)
		require.NotEqual(t, embedSecret, key.Key)
		require.NotEqual(t, botSecret, key.Key)
		require.Equal(t, "hl-"+key.Key[3:7]+"", key.KeyPrefix)
	}
}

func TestCheckAPIKey_ScopedCallerCannotProbeOtherKeys(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}
	user := orgScopedKeyUser()
	ownSecret := user.Token
	otherOrgSecret := fakeAPIKey("x")
	otherKey := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: otherOrgSecret, Type: types.APIkeytypeAPI, OrganizationID: "org_2"}
	mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: otherOrgSecret}).Return(otherKey, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/api_keys/check?key="+otherOrgSecret, nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	_, err := server.checkAPIKey(nil, req)
	var httpErr *system.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.StatusCode)

	// Its own key is reported without its secret, even when stored hashed.
	ownHashed := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: types.HashAPIKeySecret(ownSecret), KeyPrefix: "hl-gggg",
		Type: types.APIkeytypeAPI, OrganizationID: "org_1"}
	mockStore.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: ownSecret}).Return(ownHashed, nil)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/api_keys/check?key="+ownSecret, nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	key, err := server.checkAPIKey(nil, req)
	require.NoError(t, err)
	require.Equal(t, "hl-gggg", key.Key)
	require.NotContains(t, key.Key, "sha256:")
}

// Deleting by the raw secret resolves to the same ID as deleting by key ID,
// even when the stored row holds only the hash.
func TestDeleteAPIKey_PersonalByRawSecret(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := types.User{ID: "user_1", Type: types.OwnerTypeUser, Token: fakeAPIKey("p"), TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI}
	secret := fakeAPIKey("r")
	hashed := types.HashAPIKeySecret(secret)
	stored := &types.ApiKey{Owner: user.ID, OwnerType: user.Type, Key: hashed, KeyPrefix: "hl-rrrr", Type: types.APIkeytypeApp,
		AppID: &sql.NullString{String: "app_1", Valid: true}}
	mockStore.EXPECT().ListAPIKeys(gomock.Any(), &store.ListAPIKeysQuery{Owner: user.ID, OwnerType: user.Type}).Return([]*types.ApiKey{stored}, nil)
	mockStore.EXPECT().DeleteAPIKey(gomock.Any(), hashed).Return(nil)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/api_keys?key="+secret, nil)
	req = req.WithContext(setRequestUser(context.Background(), user))
	deleted, err := server.deleteAPIKey(nil, req)
	require.NoError(t, err)
	require.Equal(t, secret, deleted)
}

func TestCreateAPIKey_RejectsInvalidTypeAndNonAppAppID(t *testing.T) {
	session := types.User{ID: "user_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
	for name, body := range map[string]string{
		"embed type":         `{"name":"x","type":"embed","app_id":""}`,
		"bot_instance type":  `{"name":"x","type":"bot_instance","app_id":""}`,
		"unknown type":       `{"name":"x","type":"admin","app_id":""}`,
		"api key with appid": `{"name":"x","type":"api","app_id":"app_victim"}`,
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl) // no DB calls allowed
			server := &HelixAPIServer{
				Store:      mockStore,
				Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/api_keys", strings.NewReader(body))
			req = req.WithContext(setRequestUser(context.Background(), session))
			key, err := server.createAPIKey(nil, req)
			require.Empty(t, key)
			var httpErr *system.HTTPError
			require.ErrorAs(t, err, &httpErr)
			require.Equal(t, http.StatusBadRequest, httpErr.StatusCode)
		})
	}
}
