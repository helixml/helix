package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useTempAntigravityHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	previous := antigravityHome
	antigravityHome = home
	t.Cleanup(func() { antigravityHome = previous })
	return home
}

func testAntigravityToken(refresh string) antigravityToken {
	return antigravityToken{
		ClientID:     antigravityOAuthClientID,
		ClientSecret: "secret",
		RefreshToken: refresh,
		TokenURI:     antigravityOAuthTokenURI,
		Scopes:       []string{"https://www.googleapis.com/auth/cloud-platform"},
	}
}

type fakeAntigravityAPI struct {
	mu     sync.Mutex
	stored antigravityCredentials
}

func (f *fakeAntigravityAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/sessions/ses_1/antigravity-credentials", r.URL.Path)
		assert.Equal(t, http.MethodGet, r.Method)
		f.mu.Lock()
		defer f.mu.Unlock()
		require.NoError(t, json.NewEncoder(w).Encode(f.stored))
	}
}

func newAntigravityDaemon(t *testing.T, api *fakeAntigravityAPI) *SettingsDaemon {
	server := httptest.NewServer(api.handler(t))
	t.Cleanup(server.Close)
	return &SettingsDaemon{
		httpClient:                       server.Client(),
		apiURL:                           server.URL,
		sessionID:                        "ses_1",
		antigravitySubscriptionAvailable: true,
		codeAgentConfig:                  &CodeAgentConfig{Runtime: "antigravity_cli"},
	}
}

func readJSONFile(t *testing.T, path string, v interface{}) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, v))
}

func TestAntigravityAgentServerWaitsForCredentials(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//v1"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	daemon := newAntigravityDaemon(t, api)

	assert.Nil(t, daemon.generateAgentServerConfig(), "antigravity-acp must not be registered before its token is on disk")

	daemon.syncAntigravityCredentials()

	tokenPath := filepath.Join(home, ".gemini/antigravity-cli/antigravity-oauth-token")
	var tokenFile antigravityCLITokenFile
	readJSONFile(t, tokenPath, &tokenFile)
	assert.Equal(t, "consumer", tokenFile.AuthMethod)
	assert.Equal(t, "Bearer", tokenFile.Token.TokenType)
	assert.Equal(t, "1//v1", tokenFile.Token.RefreshToken)
	info, err := os.Stat(tokenPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())

	var settings map[string]map[string]interface{}
	readJSONFile(t, filepath.Join(home, ".gemini/antigravity-cli/settings.json"), &settings)
	assert.Equal(t, "oauth-personal", settings["auth"]["type"])
	assert.Equal(t, false, settings["telemetry"]["enabled"])

	servers := daemon.generateAgentServerConfig()
	agent, ok := servers["antigravity-acp"].(map[string]interface{})
	require.True(t, ok, "agent_servers must contain the antigravity-acp registry entry")
	assert.Equal(t, "registry", agent["type"])
	assert.NotContains(t, agent, "command", "Zed installs the agent from the registry")
	env, ok := agent["env"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "1", env["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"])
	assert.Equal(t, "true", env["AGY_CLI_DISABLE_AUTO_UPDATE"])
	assert.NotContains(t, agent, "default_config_options")
	assert.NotContains(t, agent, "default_model")

	daemon.codeAgentConfig.Model = "gemini-4-neon"
	daemon.codeAgentConfig.ReasoningEffort = "xhigh"
	serversWithModel := daemon.generateAgentServerConfig()
	agentWithModel := serversWithModel["antigravity-acp"].(map[string]interface{})
	assert.Equal(t, map[string]string{
		"model":         "gemini-4-neon",
		"thought_level": "xhigh",
	}, agentWithModel["default_config_options"])

	// Claude and Carbon cap thought_level at "high".
	daemon.codeAgentConfig.Model = "claude-opus-5-5"
	daemon.codeAgentConfig.ReasoningEffort = "xhigh"
	agentClaude := daemon.generateAgentServerConfig()["antigravity-acp"].(map[string]interface{})
	assert.Equal(t, map[string]string{
		"model":         "claude-opus-5-5",
		"thought_level": "high",
	}, agentClaude["default_config_options"])

	// Orchestrator models omit thought_level.
	daemon.codeAgentConfig.Model = "gemini-pro-orchestrator-neon"
	daemon.codeAgentConfig.ReasoningEffort = "high"
	agentOrch := daemon.generateAgentServerConfig()["antigravity-acp"].(map[string]interface{})
	assert.Equal(t, map[string]string{
		"model": "gemini-pro-orchestrator-neon",
	}, agentOrch["default_config_options"])
}

// Once antigravity acp refreshes an access_token into antigravity-oauth-token,
// subsequent 30s syncs for the same refresh_token keep the live file intact.
func TestAntigravitySyncPreservesRefreshedAccessToken(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//v1"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	daemon := newAntigravityDaemon(t, api)
	daemon.syncAntigravityCredentials()

	tokenPath := filepath.Join(home, ".gemini/antigravity-cli/antigravity-oauth-token")
	refreshed := antigravityCLITokenFile{
		AuthMethod:   "consumer",
		IDTokenEmail: "user@example.com",
		Token: antigravityCLIOAuthToken{
			AccessToken:  "ya29.live-access-token",
			TokenType:    "Bearer",
			RefreshToken: "1//v1",
			Expiry:       time.Now().Add(time.Hour).UTC().Truncate(time.Second),
		},
	}
	require.NoError(t, writeAntigravityFile(tokenPath, refreshed))

	daemon.syncAntigravityCredentials()

	var after antigravityCLITokenFile
	readJSONFile(t, tokenPath, &after)
	assert.Equal(t, "ya29.live-access-token", after.Token.AccessToken)
	assert.Equal(t, "user@example.com", after.IDTokenEmail)
}

// A token whose token_uri points anywhere but Google would hand the refresh
// token to that host, so the daemon never writes one.
func TestAntigravitySyncRefusesForeignToken(t *testing.T) {
	home := useTempAntigravityHome(t)
	foreign := testAntigravityToken("1//v1")
	foreign.TokenURI = "https://attacker.example/token"
	api := &fakeAntigravityAPI{stored: antigravityCredentials{Token: foreign, CapturedAt: time.Now()}}
	daemon := newAntigravityDaemon(t, api)

	daemon.syncAntigravityCredentials()

	_, err := os.Stat(filepath.Join(home, ".gemini/antigravity-cli/antigravity-oauth-token"))
	assert.True(t, os.IsNotExist(err))
	assert.Nil(t, daemon.generateAgentServerConfig())
}

// When Google has revoked the sign-in, the session gets one clear startup
// error and the agent is never registered.
func TestAntigravityRevokedSignInIsReportedOnce(t *testing.T) {
	useTempAntigravityHome(t)
	var reports []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sessions/ses_1/antigravity-credentials":
			http.Error(w, "reconnect", http.StatusConflict)
		case "/api/v1/sessions/ses_1/agent-startup-error":
			var body struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			reports = append(reports, body.Error)
		}
	}))
	t.Cleanup(server.Close)
	daemon := &SettingsDaemon{
		httpClient:                       server.Client(),
		apiURL:                           server.URL,
		sessionID:                        "ses_1",
		antigravitySubscriptionAvailable: true,
		codeAgentConfig:                  &CodeAgentConfig{Runtime: "antigravity_cli"},
	}

	daemon.syncAntigravityCredentials()
	daemon.syncAntigravityCredentials()

	require.Len(t, reports, 1)
	assert.Contains(t, reports[0], "reconnect Google")
	assert.Nil(t, daemon.generateAgentServerConfig())
}

// Revoked, reconnected, then revoked again: the second revocation is a new
// problem for the user and must be reported too.
func TestAntigravityRevocationAfterReconnectIsReportedAgain(t *testing.T) {
	useTempAntigravityHome(t)
	var mu sync.Mutex
	revoked := true
	var reports []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/sessions/ses_1/antigravity-credentials":
			if revoked {
				http.Error(w, "reconnect", http.StatusConflict)
				return
			}
			require.NoError(t, json.NewEncoder(w).Encode(antigravityCredentials{
				Token:      testAntigravityToken("1//reconnected"),
				CapturedAt: time.Now().Add(-time.Hour),
			}))
		case "/api/v1/sessions/ses_1/agent-startup-error":
			reports = append(reports, "reported")
		}
	}))
	t.Cleanup(server.Close)
	daemon := &SettingsDaemon{
		httpClient:                       server.Client(),
		apiURL:                           server.URL,
		sessionID:                        "ses_1",
		antigravitySubscriptionAvailable: true,
		codeAgentConfig:                  &CodeAgentConfig{Runtime: "antigravity_cli"},
	}
	setRevoked := func(v bool) {
		mu.Lock()
		revoked = v
		mu.Unlock()
	}

	daemon.syncAntigravityCredentials()
	setRevoked(false)
	daemon.syncAntigravityCredentials()
	setRevoked(true)
	daemon.syncAntigravityCredentials()
	daemon.syncAntigravityCredentials()

	assert.Len(t, reports, 2, "one report per revocation")
}

// After the user signs in again the API holds a different refresh token,
// which replaces the old one on disk.
func TestAntigravityReconnectReplacesOldTokenOnDisk(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//new"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	old := antigravityCLITokenFile{
		AuthMethod: "consumer",
		Token: antigravityCLIOAuthToken{
			AccessToken:  "ya29.old",
			TokenType:    "Bearer",
			RefreshToken: "1//old",
		},
	}
	tokenPath := filepath.Join(home, ".gemini/antigravity-cli/antigravity-oauth-token")
	require.NoError(t, writeAntigravityFile(tokenPath, old))
	daemon := newAntigravityDaemon(t, api)

	daemon.syncAntigravityCredentials()

	var after antigravityCLITokenFile
	readJSONFile(t, tokenPath, &after)
	assert.Equal(t, "1//new", after.Token.RefreshToken)
	assert.Empty(t, after.Token.AccessToken)
}

// Concurrent syncs do not race; run with -race.
func TestAntigravitySyncDoesNotRace(t *testing.T) {
	useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//v1"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	daemon := newAntigravityDaemon(t, api)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); daemon.syncAntigravityCredentials() }()
	}
	wg.Wait()
}
