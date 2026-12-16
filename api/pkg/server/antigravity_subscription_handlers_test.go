package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"golang.org/x/oauth2"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

func validAntigravityCredentials() types.AntigravityCredentials {
	return types.AntigravityCredentials{
		Token: types.AntigravityToken{
			ClientID:     types.AntigravityOAuthClientID,
			ClientSecret: types.AntigravityOAuthClientSecret,
			RefreshToken: "1//refresh-token",
			TokenURI:     types.AntigravityOAuthTokenURI,
			Scopes:       types.AntigravityOAuthScopes,
		},
		CapturedAt: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
	}
}

func antigravityCredentialsBody(t *testing.T, credentials types.AntigravityCredentials) string {
	t.Helper()
	body, err := json.Marshal(credentials)
	require.NoError(t, err)
	return string(body)
}

func decryptedJSON(t *testing.T, encrypted string) []byte {
	t.Helper()
	key, err := crypto.GetEncryptionKey()
	require.NoError(t, err)
	plaintext, err := crypto.DecryptAES256GCM(encrypted, key)
	require.NoError(t, err)
	return plaintext
}

// fakeGoogle stands in for Google's OAuth API.
type fakeGoogle struct {
	exchange func(ctx context.Context, code, verifier string) (*oauth2.Token, error)
	refresh  func(refreshToken string) error
}

func (f fakeGoogle) Exchange(ctx context.Context, code, verifier string) (*oauth2.Token, error) {
	return f.exchange(ctx, code, verifier)
}

func (f fakeGoogle) Refresh(_ context.Context, refreshToken string) error {
	if f.refresh == nil {
		return nil
	}
	return f.refresh(refreshToken)
}

func antigravityRequest(method, target, body string, user types.User, vars map[string]string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req = req.WithContext(setRequestUser(context.Background(), user))
	return mux.SetURLVars(req, vars)
}

func TestDecodeAntigravityCredentials(t *testing.T) {
	credentials, err := decodeAntigravityCredentials(strings.NewReader(antigravityCredentialsBody(t, validAntigravityCredentials())))
	require.NoError(t, err)
	assert.Equal(t, "1//refresh-token", credentials.Token.RefreshToken)

	redirected := validAntigravityCredentials()
	redirected.Token.TokenURI = "https://attacker.example/token"
	_, err = decodeAntigravityCredentials(strings.NewReader(antigravityCredentialsBody(t, redirected)))
	require.ErrorContains(t, err, "not for Google's Antigravity OAuth client")

	_, err = decodeAntigravityCredentials(strings.NewReader(`{"token":{},"captured_at":"2026-12-09T12:00:00Z","extra":1}`))
	require.ErrorContains(t, err, "unknown field")
}

func TestAntigravityAuthorizationCode(t *testing.T) {
	code, err := antigravityAuthorizationCode("  4/0Abc-def  ", "state-1")
	require.NoError(t, err)
	assert.Equal(t, "4/0Abc-def", code)

	code, err = antigravityAuthorizationCode("https://antigravity.google/oauth-callback?state=state-1&code=4%2F0Abc&scope=x", "state-1")
	require.NoError(t, err)
	assert.Equal(t, "4/0Abc", code)

	for name, pasted := range map[string]string{
		"empty":              "",
		"two words":          "4/abc def",
		"two lines":          "4/abc\nx",
		"too long":           strings.Repeat("a", maxAntigravityLoginCodeLength+1),
		"other sign-in":      "https://antigravity.google/oauth-callback?state=state-2&code=4%2F0Abc",
		"denied":             "https://antigravity.google/oauth-callback?state=state-1&error=access_denied",
		"no code in the URL": "https://antigravity.google/oauth-callback?state=state-1",
	} {
		_, err := antigravityAuthorizationCode(pasted, "state-1")
		require.Error(t, err, name)
	}
}

// Tenant B — another user, an org member without the owner role, or a key
// scoped to another org — cannot read or delete tenant A's subscriptions, and
// nothing is deleted when they try.
func TestAntigravitySubscriptionCrossTenantAccess(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}

	personal := &types.AntigravitySubscription{ID: "gsub_a", OwnerID: "usr_a", OwnerType: types.OwnerTypeUser}
	orgOwned := &types.AntigravitySubscription{ID: "gsub_org", OwnerID: "org_a", OwnerType: types.OwnerTypeOrg}
	mockStore.EXPECT().GetAntigravitySubscription(gomock.Any(), "gsub_a").Return(personal, nil).AnyTimes()
	mockStore.EXPECT().GetAntigravitySubscription(gomock.Any(), "gsub_org").Return(orgOwned, nil).AnyTimes()
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, q *store.GetOrganizationMembershipQuery) (*types.OrganizationMembership, error) {
			if q.OrganizationID == "org_a" && q.UserID == "usr_member" {
				return &types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_member", Role: types.OrganizationRoleMember}, nil
			}
			return nil, store.ErrNotFound
		},
	).AnyTimes()
	mockStore.EXPECT().DeleteAntigravitySubscription(gomock.Any(), gomock.Any()).Times(0)

	callers := map[string]types.User{
		"other tenant":              {ID: "usr_b", TokenType: types.TokenTypeSession},
		"org member, not owner":     {ID: "usr_member", TokenType: types.TokenTypeSession},
		"key scoped to another org": {ID: "usr_a", TokenType: types.TokenTypeAPIKey, OrganizationID: "org_b"},
	}
	for name, caller := range callers {
		for _, id := range []string{"gsub_a", "gsub_org"} {
			if name == "key scoped to another org" && id == "gsub_a" {
				// A personal subscription is its owner's, whatever key they use.
				continue
			}
			t.Run(name+"/"+id, func(t *testing.T) {
				vars := map[string]string{"id": id}
				_, httpErr := server.getAntigravitySubscription(nil, antigravityRequest(http.MethodGet, "/", "", caller, vars))
				require.NotNil(t, httpErr)
				assert.Equal(t, http.StatusNotFound, httpErr.StatusCode)

				_, httpErr = server.deleteAntigravitySubscription(nil, antigravityRequest(http.MethodDelete, "/", "", caller, vars))
				require.NotNil(t, httpErr)
				assert.Equal(t, http.StatusNotFound, httpErr.StatusCode)
			})
		}
	}

	sub, httpErr := server.getAntigravitySubscription(nil, antigravityRequest(http.MethodGet, "/", "", types.User{ID: "usr_a", TokenType: types.TokenTypeSession}, map[string]string{"id": "gsub_a"}))
	require.Nil(t, httpErr)
	assert.Equal(t, "gsub_a", sub.ID)
}

// Session credentials only reach the session's own runtime, and another
// tenant can neither read them nor overwrite the stored tokens.
func TestSessionAntigravityCredentialsCrossTenant(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}

	server.antigravityGoogle = fakeGoogle{}
	session := &types.Session{ID: "ses_a", Owner: "usr_a", OrganizationID: "org_a", SandboxID: "host_a"}
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_a").Return(session, nil).AnyTimes()
	mockStore.EXPECT().GetEffectiveAntigravitySubscription(gomock.Any(), "usr_a", "org_a").Return(&types.AntigravitySubscription{
		ID: "gsub_a", OwnerID: "usr_a", OwnerType: types.OwnerTypeUser,
		EncryptedCredentials: encryptedJSON(t, validAntigravityCredentials()),
	}, nil).AnyTimes()
	mockStore.EXPECT().UpdateAntigravitySubscriptionCredentialsIfNewer(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	newer := validAntigravityCredentials()
	newer.CapturedAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	body := antigravityCredentialsBody(t, newer)
	for name, caller := range map[string]types.User{
		"other tenant":                  {ID: "usr_b", TokenType: types.TokenTypeSession},
		"other session's key":           {ID: "usr_b", TokenType: types.TokenTypeAPIKey, SessionID: "ses_b"},
		"runner token for other host":   {TokenType: types.TokenTypeRunner, RunnerID: "host_b"},
		"owner key scoped to other org": {ID: "usr_a", TokenType: types.TokenTypeAPIKey, OrganizationID: "org_b"},
	} {
		t.Run(name, func(t *testing.T) {
			vars := map[string]string{"id": "ses_a"}
			_, httpErr := server.getSessionAntigravityCredentials(nil, antigravityRequest(http.MethodGet, "/", "", caller, vars))
			require.NotNil(t, httpErr)
			assert.Equal(t, http.StatusForbidden, httpErr.StatusCode)

			_, httpErr = server.updateSessionAntigravityCredentials(nil, antigravityRequest(http.MethodPut, "/", body, caller, vars))
			require.NotNil(t, httpErr)
			assert.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}

	credentials, httpErr := server.getSessionAntigravityCredentials(nil, antigravityRequest(http.MethodGet, "/", "",
		types.User{ID: "usr_a", TokenType: types.TokenTypeAPIKey, SessionID: "ses_a"}, map[string]string{"id": "ses_a"}))
	require.Nil(t, httpErr)
	assert.Equal(t, validAntigravityCredentials().Token, credentials.Token)
}

// A token Google has revoked is refused before it reaches the desktop, where
// antigravity-acp would otherwise open a browser sign-in and wait; the
// subscription is marked so preflight blocks the next session. Any other
// failure to reach Google is inconclusive and the token is still served.
func TestSessionAntigravityCredentialsRefusesRevokedToken(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}
	sessionKey := types.User{ID: "usr_a", TokenType: types.TokenTypeAPIKey, SessionID: "ses_a"}
	vars := map[string]string{"id": "ses_a"}

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_a").Return(&types.Session{ID: "ses_a", Owner: "usr_a"}, nil).AnyTimes()
	serve := func(subscriptionID string) {
		mockStore.EXPECT().GetEffectiveAntigravitySubscription(gomock.Any(), "usr_a", "").Return(&types.AntigravitySubscription{
			ID: subscriptionID, OwnerID: "usr_a", OwnerType: types.OwnerTypeUser,
			EncryptedCredentials: encryptedJSON(t, validAntigravityCredentials()),
		}, nil)
	}

	server.antigravityGoogle = fakeGoogle{refresh: func(string) error {
		return fmt.Errorf("dial tcp: i/o timeout")
	}}
	serve("gsub_offline")
	credentials, httpErr := server.getSessionAntigravityCredentials(nil, antigravityRequest(http.MethodGet, "/", "", sessionKey, vars))
	require.Nil(t, httpErr)
	assert.Equal(t, "1//refresh-token", credentials.Token.RefreshToken)

	server.antigravityGoogle = fakeGoogle{refresh: func(refreshToken string) error {
		assert.Equal(t, "1//refresh-token", refreshToken)
		return &oauth2.RetrieveError{ErrorCode: "invalid_grant"}
	}}
	serve("gsub_revoked")
	mockStore.EXPECT().SetAntigravitySubscriptionStatus(gomock.Any(), "gsub_revoked", "error").Return(nil)
	_, httpErr = server.getSessionAntigravityCredentials(nil, antigravityRequest(http.MethodGet, "/", "", sessionKey, vars))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusConflict, httpErr.StatusCode)
	assert.Contains(t, httpErr.Message, "reconnect Google")
}

func TestUpdateSessionAntigravityCredentialsKeepsNewestCapture(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}

	stored, err := encryptAntigravityCredentials(validAntigravityCredentials())
	require.NoError(t, err)
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_a").Return(&types.Session{ID: "ses_a", Owner: "usr_a"}, nil).Times(2)
	mockStore.EXPECT().GetEffectiveAntigravitySubscription(gomock.Any(), "usr_a", "").Return(
		&types.AntigravitySubscription{ID: "gsub_a", OwnerID: "usr_a", OwnerType: types.OwnerTypeUser, EncryptedCredentials: stored}, nil).Times(2)
	capturedAt := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	gomock.InOrder(
		mockStore.EXPECT().UpdateAntigravitySubscriptionCredentialsIfNewer(gomock.Any(), "gsub_a", gomock.Any(), capturedAt).Return(true, nil),
		mockStore.EXPECT().UpdateAntigravitySubscriptionCredentialsIfNewer(gomock.Any(), "gsub_a", gomock.Any(), capturedAt).Return(false, nil),
	)

	sessionKey := types.User{ID: "usr_a", TokenType: types.TokenTypeAPIKey, SessionID: "ses_a"}
	newer := validAntigravityCredentials()
	newer.Token.ProjectID = "resolved-project"
	newer.CapturedAt = capturedAt
	body := antigravityCredentialsBody(t, newer)
	for _, want := range []string{"ok", "stale"} {
		status, httpErr := server.updateSessionAntigravityCredentials(nil, antigravityRequest(http.MethodPut, "/", body, sessionKey, map[string]string{"id": "ses_a"}))
		require.Nil(t, httpErr)
		assert.Equal(t, want, status["status"])
	}
}

// A desktop still running on a sign-in the user has since replaced pushes
// its old token with a fresh capture time. It must not overwrite the new
// sign-in.
func TestUpdateSessionAntigravityCredentialsRefusesReplacedSignIn(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}

	reconnected := validAntigravityCredentials()
	reconnected.Token.RefreshToken = "1//after-reconnect"
	stored, err := encryptAntigravityCredentials(reconnected)
	require.NoError(t, err)
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_a").Return(&types.Session{ID: "ses_a", Owner: "usr_a"}, nil)
	mockStore.EXPECT().GetEffectiveAntigravitySubscription(gomock.Any(), "usr_a", "").Return(
		&types.AntigravitySubscription{ID: "gsub_new", OwnerID: "usr_a", OwnerType: types.OwnerTypeUser, EncryptedCredentials: stored}, nil)
	mockStore.EXPECT().UpdateAntigravitySubscriptionCredentialsIfNewer(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	old := validAntigravityCredentials()
	old.Token.ProjectID = "resolved-project"
	old.CapturedAt = time.Now().Add(time.Hour)
	sessionKey := types.User{ID: "usr_a", TokenType: types.TokenTypeAPIKey, SessionID: "ses_a"}
	_, httpErr := server.updateSessionAntigravityCredentials(nil, antigravityRequest(http.MethodPut, "/",
		antigravityCredentialsBody(t, old), sessionKey, map[string]string{"id": "ses_a"}))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusConflict, httpErr.StatusCode)
}

func startAntigravityLoginForTest(t *testing.T, server *HelixAPIServer, user types.User, body string) (*types.StartAntigravityLoginResponse, url.Values) {
	t.Helper()
	started, httpErr := server.startAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/", body, user, nil))
	require.Nil(t, httpErr)
	signIn, err := url.Parse(started.URL)
	require.NoError(t, err)
	return started, signIn.Query()
}

func completeAntigravityLoginBody(t *testing.T, loginID, code string) string {
	t.Helper()
	body, err := json.Marshal(types.CompleteAntigravityLoginRequest{LoginID: loginID, Code: code})
	require.NoError(t, err)
	return string(body)
}

// The full sign-in: Google gets a PKCE challenge, the pasted callback URL is
// exchanged with the matching verifier, and the refresh token is stored for
// the user who started the sign-in, replacing their previous one.
func TestAntigravityLoginExchangesCodeWithPKCE(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}
	owner := types.User{ID: "usr_a", TokenType: types.TokenTypeSession}

	started, query := startAntigravityLoginForTest(t, server, owner, "")
	assert.Equal(t, types.AntigravityOAuthClientID, query.Get("client_id"))
	assert.Equal(t, types.AntigravityOAuthRedirectURI, query.Get("redirect_uri"))
	assert.Equal(t, "S256", query.Get("code_challenge_method"))
	assert.Equal(t, "offline", query.Get("access_type"))
	assert.NotContains(t, started.LoginID, query.Get("state"), "the login_id is sealed, not readable")

	server.antigravityGoogle = fakeGoogle{exchange: func(_ context.Context, code, verifier string) (*oauth2.Token, error) {
		assert.Equal(t, "4/0Abc", code)
		assert.Equal(t, query.Get("code_challenge"), oauth2.S256ChallengeFromVerifier(verifier))
		return &oauth2.Token{AccessToken: "ya29.access", RefreshToken: "1//new-refresh"}, nil
	}}
	mockStore.EXPECT().ReplaceAntigravitySubscription(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, subscription *types.AntigravitySubscription) (*types.AntigravitySubscription, error) {
			assert.Equal(t, "usr_a", subscription.OwnerID)
			assert.NotContains(t, subscription.EncryptedCredentials, "1//new-refresh")
			var stored types.AntigravityCredentials
			require.NoError(t, json.Unmarshal(decryptedJSON(t, subscription.EncryptedCredentials), &stored))
			assert.Equal(t, "1//new-refresh", stored.Token.RefreshToken)
			require.NoError(t, stored.Validate())
			subscription.ID = "gsub_new"
			return subscription, nil
		})
	mockStore.EXPECT().UpsertOrgCodeAgentHarnesses(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	callback := "https://antigravity.google/oauth-callback?state=" + url.QueryEscape(query.Get("state")) + "&code=4%2F0Abc"
	subscription, httpErr := server.completeAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/",
		completeAntigravityLoginBody(t, started.LoginID, callback), owner, nil))
	require.Nil(t, httpErr)
	assert.Equal(t, "gsub_new", subscription.ID)
}

// A login_id is bound to the user who started it: another tenant cannot
// complete it, a forged or expired one is refused, and an org the caller no
// longer owns is refused. Google is never called and nothing is stored.
func TestAntigravityLoginCrossTenant(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Cfg: &config.ServerConfig{}, Store: mockStore}
	server.antigravityGoogle = fakeGoogle{exchange: func(context.Context, string, string) (*oauth2.Token, error) {
		t.Fatal("Google must not be called")
		return nil, nil
	}}
	mockStore.EXPECT().ReplaceAntigravitySubscription(gomock.Any(), gomock.Any()).Times(0)
	mockStore.EXPECT().DeleteAntigravitySubscription(gomock.Any(), gomock.Any()).Times(0)

	owner := types.User{ID: "usr_a", TokenType: types.TokenTypeSession}
	started, _ := startAntigravityLoginForTest(t, server, owner, "")

	other := types.User{ID: "usr_b", TokenType: types.TokenTypeSession}
	_, httpErr := server.completeAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/",
		completeAntigravityLoginBody(t, started.LoginID, "4/0Abc"), other, nil))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusBadRequest, httpErr.StatusCode)

	forged, err := sealAntigravityLoginState(antigravityLoginState{UserID: "usr_a", Verifier: "v", State: "s", Expires: time.Now().Add(time.Minute)})
	require.NoError(t, err)
	tampered := forged[:len(forged)-4] + "AAAA"
	_, httpErr = server.completeAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/",
		completeAntigravityLoginBody(t, tampered, "4/0Abc"), owner, nil))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusBadRequest, httpErr.StatusCode)

	expired, err := sealAntigravityLoginState(antigravityLoginState{UserID: "usr_a", Verifier: "v", State: "s", Expires: time.Now().Add(-time.Minute)})
	require.NoError(t, err)
	_, httpErr = server.completeAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/",
		completeAntigravityLoginBody(t, expired, "4/0Abc"), owner, nil))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusBadRequest, httpErr.StatusCode)

	// Started for org_a while an owner; demoted before completing.
	mockStore.EXPECT().GetOrganization(gomock.Any(), gomock.Any()).Return(&types.Organization{ID: "org_a", Name: "org-a"}, nil).AnyTimes()
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(
		&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_a", Role: types.OrganizationRoleMember}, nil).AnyTimes()
	demoted, err := sealAntigravityLoginState(antigravityLoginState{UserID: "usr_a", OrganizationID: "org_a", Verifier: "v", State: "s", Expires: time.Now().Add(time.Minute)})
	require.NoError(t, err)
	_, httpErr = server.completeAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/",
		completeAntigravityLoginBody(t, demoted, "4/0Abc"), owner, nil))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusForbidden, httpErr.StatusCode)

	// And a non-owner cannot start a sign-in that enables org_a's runtime.
	_, httpErr = server.startAntigravityLogin(nil, antigravityRequest(http.MethodPost, "/", `{"organization_id":"org_a"}`, owner, nil))
	require.NotNil(t, httpErr)
	assert.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}

func TestCreateAntigravitySubscriptionFromCredentialsEnablesOrgHarness(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}

	mockStore.EXPECT().ReplaceAntigravitySubscription(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, subscription *types.AntigravitySubscription) (*types.AntigravitySubscription, error) {
			assert.Equal(t, types.OwnerTypeUser, subscription.OwnerType)
			assert.Equal(t, "user_1", subscription.OwnerID)
			assert.NotEmpty(t, subscription.EncryptedCredentials)
			assert.NotContains(t, subscription.EncryptedCredentials, "1//refresh-token")
			subscription.ID = "gsub_1"
			return subscription, nil
		},
	)
	mockStore.EXPECT().UpsertOrgCodeAgentHarnesses(gomock.Any(), "org_1", "user_1", gomock.Any()).DoAndReturn(
		func(_ context.Context, _, _ string, updates []types.OrgCodeAgentHarnessUpdate) ([]*types.OrgCodeAgentHarness, error) {
			require.Len(t, updates, 1)
			assert.Equal(t, types.CodeAgentRuntimeAntigravityCLI, updates[0].Runtime)
			require.NotNil(t, updates[0].SubscriptionEnabled)
			assert.True(t, *updates[0].SubscriptionEnabled)
			return nil, nil
		},
	)

	subscription, err := server.createAntigravitySubscriptionFromCredentials(context.Background(), "user_1", "org_1", validAntigravityCredentials())
	require.NoError(t, err)
	assert.Equal(t, "gsub_1", subscription.ID)
}

// A harness failure must leave the user's previous sign-in in place.
func TestCreateAntigravitySubscriptionFromCredentialsKeepsPreviousOnHarnessFailure(t *testing.T) {
	t.Setenv("HELIX_ENCRYPTION_KEY", "test-key")
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}

	mockStore.EXPECT().UpsertOrgCodeAgentHarnesses(gomock.Any(), "org_1", "user_1", gomock.Any()).Return(nil, errors.New("database unavailable"))
	mockStore.EXPECT().ReplaceAntigravitySubscription(gomock.Any(), gomock.Any()).Times(0)
	mockStore.EXPECT().DeleteAntigravitySubscription(gomock.Any(), gomock.Any()).Times(0)

	_, err := server.createAntigravitySubscriptionFromCredentials(context.Background(), "user_1", "org_1", validAntigravityCredentials())
	require.ErrorContains(t, err, "enable subscription runtime")
}
