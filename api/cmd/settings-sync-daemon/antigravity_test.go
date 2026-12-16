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

// fakeAntigravityAPI serves stored credentials and, like the real API, keeps
// the newest pushed capture and refuses one from a replaced sign-in. The
// daemon stamps pushes with the real clock, so fixtures store captures
// relative to now.
type fakeAntigravityAPI struct {
	mu     sync.Mutex
	stored antigravityCredentials
	pushes []antigravityCredentials
}

func (f *fakeAntigravityAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/sessions/ses_1/antigravity-credentials", r.URL.Path)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			require.NoError(t, json.NewEncoder(w).Encode(f.stored))
		case http.MethodPut:
			var pushed antigravityCredentials
			require.NoError(t, json.NewDecoder(r.Body).Decode(&pushed))
			f.pushes = append(f.pushes, pushed)
			if pushed.Token.RefreshToken != f.stored.Token.RefreshToken {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if pushed.CapturedAt.After(f.stored.CapturedAt) {
				f.stored = pushed
			}
			w.WriteHeader(http.StatusOK)
		}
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

	tokenPath := filepath.Join(home, ".gemini/antigravity-acp/acp_token.json")
	var token antigravityToken
	readJSONFile(t, tokenPath, &token)
	assert.Equal(t, "1//v1", token.RefreshToken)
	info, err := os.Stat(tokenPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())

	var settings map[string]map[string]interface{}
	readJSONFile(t, filepath.Join(home, ".gemini/antigravity-acp/settings.json"), &settings)
	assert.Equal(t, "oauth-personal", settings["auth"]["type"])
	assert.Equal(t, false, settings["telemetry"]["enabled"])

	servers := daemon.generateAgentServerConfig()
	agent, ok := servers["antigravity-acp"].(map[string]interface{})
	require.True(t, ok, "agent_servers must contain the antigravity-acp registry entry")
	assert.Equal(t, "registry", agent["type"])
	assert.NotContains(t, agent, "command", "Zed installs the agent from the registry")
	assert.Empty(t, api.pushes, "writing the API's own token must not echo it back")
}

// antigravity-acp caches the project it resolves into its token file. That
// update is pushed up, and a later sync keeps it rather than restoring the
// API's older copy.
func TestAntigravityTokenUpdateIsPushedAndNotOverwritten(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//v1"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	daemon := newAntigravityDaemon(t, api)
	daemon.syncAntigravityCredentials()

	updated := testAntigravityToken("1//v1")
	updated.ProjectID = "resolved-project"
	data, err := json.Marshal(updated)
	require.NoError(t, err)
	tokenPath := filepath.Join(home, ".gemini/antigravity-acp/acp_token.json")
	require.NoError(t, os.WriteFile(tokenPath, data, 0600))
	daemon.lastAntigravityCredWrite = time.Time{}
	daemon.onAntigravityCredentialsChanged()

	require.Len(t, api.pushes, 1)
	assert.Equal(t, "resolved-project", api.pushes[0].Token.ProjectID)
	api.mu.Lock()
	assert.Equal(t, "resolved-project", api.stored.Token.ProjectID, "the API keeps the newer capture")
	api.mu.Unlock()

	daemon.syncAntigravityCredentials()
	var token antigravityToken
	readJSONFile(t, tokenPath, &token)
	assert.Equal(t, "resolved-project", token.ProjectID)
	assert.Len(t, api.pushes, 1, "an unchanged token is not pushed twice")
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

	_, err := os.Stat(filepath.Join(home, ".gemini/antigravity-acp/acp_token.json"))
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

// A daemon restarted inside a running desktop has no baseline. A token on
// disk for the same sign-in that antigravity-acp updated is kept and pushed,
// not reverted to the API's older copy.
func TestAntigravityRestartKeepsUnpushedLocalUpdate(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//v1"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	local := testAntigravityToken("1//v1")
	local.ProjectID = "resolved-project"
	require.NoError(t, writeAntigravityFile(filepath.Join(home, ".gemini/antigravity-acp/acp_token.json"), local))
	daemon := newAntigravityDaemon(t, api)

	daemon.syncAntigravityCredentials()

	var token antigravityToken
	readJSONFile(t, filepath.Join(home, ".gemini/antigravity-acp/acp_token.json"), &token)
	assert.Equal(t, "resolved-project", token.ProjectID)
	require.Len(t, api.pushes, 1)
	assert.Equal(t, "resolved-project", api.pushes[0].Token.ProjectID)
	api.mu.Lock()
	assert.Equal(t, "resolved-project", api.stored.Token.ProjectID, "the API keeps the newer capture")
	api.mu.Unlock()
}

// After the user signs in again the API holds a different refresh token,
// which replaces the old one on disk.
func TestAntigravityRestartTakesNewSignIn(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//new"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	old := testAntigravityToken("1//old")
	old.ProjectID = "resolved-project"
	require.NoError(t, writeAntigravityFile(filepath.Join(home, ".gemini/antigravity-acp/acp_token.json"), old))
	daemon := newAntigravityDaemon(t, api)

	daemon.syncAntigravityCredentials()

	var token antigravityToken
	readJSONFile(t, filepath.Join(home, ".gemini/antigravity-acp/acp_token.json"), &token)
	assert.Equal(t, "1//new", token.RefreshToken)
	assert.Empty(t, api.pushes)
}

// Syncs and watcher pushes run on different goroutines; run with -race.
func TestAntigravitySyncAndPushDoNotRace(t *testing.T) {
	home := useTempAntigravityHome(t)
	api := &fakeAntigravityAPI{stored: antigravityCredentials{
		Token:      testAntigravityToken("1//v1"),
		CapturedAt: time.Now().Add(-time.Hour),
	}}
	daemon := newAntigravityDaemon(t, api)
	daemon.syncAntigravityCredentials()
	updated := testAntigravityToken("1//v1")
	updated.ProjectID = "resolved-project"
	require.NoError(t, writeAntigravityFile(filepath.Join(home, ".gemini/antigravity-acp/acp_token.json"), updated))

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); daemon.syncAntigravityCredentials() }()
		go func() { defer wg.Done(); daemon.onAntigravityCredentialsChanged() }()
	}
	wg.Wait()
}

// The user reconnected Google while a desktop on the old sign-in kept
// running, and its agent then rewrote the old token. Whether the sync loop or
// the file watcher notices first, the old token must not replace the new
// sign-in, and the desktop must switch to the new one.
func TestAntigravityReconnectIsNotClobberedByOldDesktop(t *testing.T) {
	for _, notice := range []string{"sync", "watcher"} {
		t.Run(notice, func(t *testing.T) {
			home := useTempAntigravityHome(t)
			api := &fakeAntigravityAPI{stored: antigravityCredentials{
				Token:      testAntigravityToken("1//old"),
				CapturedAt: time.Now().Add(-time.Hour),
			}}
			daemon := newAntigravityDaemon(t, api)
			daemon.syncAntigravityCredentials()

			reconnect := antigravityCredentials{
				Token:      testAntigravityToken("1//new"),
				CapturedAt: time.Now().Add(-time.Minute),
			}
			api.mu.Lock()
			api.stored = reconnect
			api.mu.Unlock()

			stale := testAntigravityToken("1//old")
			stale.ProjectID = "resolved-project"
			data, err := json.Marshal(stale)
			require.NoError(t, err)
			tokenPath := filepath.Join(home, ".gemini/antigravity-acp/acp_token.json")
			require.NoError(t, os.WriteFile(tokenPath, data, 0600))
			daemon.lastAntigravityCredWrite = time.Time{}

			if notice == "sync" {
				daemon.syncAntigravityCredentials()
			} else {
				daemon.onAntigravityCredentialsChanged()
			}

			api.mu.Lock()
			assert.Equal(t, reconnect, api.stored, "the new sign-in must survive")
			api.mu.Unlock()
			var token antigravityToken
			readJSONFile(t, tokenPath, &token)
			assert.Equal(t, "1//new", token.RefreshToken, "the desktop must switch to the new sign-in")
		})
	}
}
