package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// Variable so tests can point it at a temporary directory.
var antigravityHome = "/home/retro"

// antigravity-acp keeps its private config and token under
// ~/.gemini/antigravity-acp (GEMINI_HOME is unset in desktops).
const antigravityACPDir = ".gemini/antigravity-acp"

// The values Helix stores for this token; the daemon refuses anything else so
// a refresh token is only ever sent to Google.
const (
	antigravityOAuthClientID = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	antigravityOAuthTokenURI = "https://oauth2.googleapis.com/token"
)

// antigravitySettings selects the consumer Google sign-in, so the agent uses
// the token file instead of asking how to authenticate, and turns its
// telemetry off.
var antigravitySettings = map[string]interface{}{
	"auth":      map[string]interface{}{"type": "oauth-personal"},
	"telemetry": map[string]interface{}{"enabled": false},
}

// errAntigravityReconnectRequired is the API's answer when Google has revoked
// the stored sign-in.
var errAntigravityReconnectRequired = errors.New("Google no longer accepts this account's Antigravity sign-in; reconnect Google in Account settings")

// antigravityToken mirrors antigravity-acp's acp_token.json.
type antigravityToken struct {
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	RefreshToken string   `json:"refresh_token"`
	TokenURI     string   `json:"token_uri"`
	Scopes       []string `json:"scopes"`
	ProjectID    string   `json:"project_id,omitempty"`
}

type antigravityCredentials struct {
	Token      antigravityToken `json:"token"`
	CapturedAt time.Time        `json:"captured_at"`
}

func antigravityTokenPath() string {
	return filepath.Join(antigravityHome, antigravityACPDir, "acp_token.json")
}

func antigravitySettingsPath() string {
	return filepath.Join(antigravityHome, antigravityACPDir, "settings.json")
}

func validAntigravityToken(token antigravityToken) bool {
	return token.ClientID == antigravityOAuthClientID && token.TokenURI == antigravityOAuthTokenURI && token.RefreshToken != ""
}

// readAntigravityToken returns the token file on disk, or nil when there is
// none or it is not a token Helix would store.
func readAntigravityToken() *antigravityToken {
	data, err := os.ReadFile(antigravityTokenPath())
	if err != nil {
		return nil
	}
	var token antigravityToken
	if err := json.Unmarshal(data, &token); err != nil || !validAntigravityToken(token) {
		return nil
	}
	return &token
}

func writeAntigravityFile(path string, value interface{}) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmpPath := path + ".helix-tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func (d *SettingsDaemon) syncAntigravityCredentials() {
	if !d.antigravitySubscriptionAvailable {
		return
	}
	d.antigravityMu.Lock()
	defer d.antigravityMu.Unlock()
	// antigravity-acp rewrote its token since our last sync or push (it caches
	// the project it resolved): the local copy is newer, so send it up rather
	// than overwrite it. If the user has since signed in again, the API
	// refuses it and the new sign-in is fetched below.
	if d.lastAntigravityToken != nil {
		if local := readAntigravityToken(); local != nil && !reflect.DeepEqual(*local, *d.lastAntigravityToken) {
			if !d.pushAntigravityCredentialsToAPI() {
				return
			}
		}
	}
	d.fetchAndWriteAntigravityCredentials()
}

// fetchAndWriteAntigravityCredentials replaces the local token with the
// API's copy. Callers hold antigravityMu.
func (d *SettingsDaemon) fetchAndWriteAntigravityCredentials() {
	credentials, err := d.fetchAntigravityCredentials()
	if errors.Is(err, errAntigravityReconnectRequired) {
		// The agent cannot start with this account; say so on the session
		// once per revocation rather than leave the turn waiting for an agent
		// that never registers.
		if !d.antigravityReconnectReported {
			if reportErr := d.reportAgentStartupError(err); reportErr != nil {
				log.Printf("Failed to report Antigravity sign-in error: %v", reportErr)
			} else {
				d.antigravityReconnectReported = true
			}
		}
		return
	}
	if err != nil {
		log.Printf("Failed to fetch Antigravity credentials: %v", err)
		return
	}
	if !validAntigravityToken(credentials.Token) {
		log.Printf("Refusing Antigravity token that is not for Google's Antigravity client")
		return
	}
	// The API is serving a usable sign-in again (the user reconnected), so a
	// later revocation is a new one to report.
	d.antigravityReconnectReported = false
	// With no baseline (the daemon restarted in a running desktop), a token
	// on disk for the same sign-in that differs from the API's copy is one
	// antigravity-acp updated and we have not pushed yet: keep it and push
	// it. A different refresh token means the user signed in again, and the
	// API's copy wins.
	if d.lastAntigravityToken == nil {
		if local := readAntigravityToken(); local != nil && local.RefreshToken == credentials.Token.RefreshToken && !reflect.DeepEqual(*local, credentials.Token) {
			d.lastAntigravityToken = &credentials.Token
			if d.pushAntigravityCredentialsToAPI() {
				// The user signed in again since the fetch above.
				d.fetchAndWriteAntigravityCredentials()
			}
			return
		}
	}
	if err := writeAntigravityFile(antigravitySettingsPath(), antigravitySettings); err != nil {
		log.Printf("Failed to write Antigravity settings: %v", err)
		return
	}
	if err := writeAntigravityFile(antigravityTokenPath(), credentials.Token); err != nil {
		log.Printf("Failed to write Antigravity token: %v", err)
		return
	}
	d.lastAntigravityToken = &credentials.Token
	d.lastAntigravityCredWrite = time.Now()
	log.Printf("Synced Antigravity credentials")
}

func (d *SettingsDaemon) fetchAntigravityCredentials() (*antigravityCredentials, error) {
	apiURL := fmt.Sprintf("%s/api/v1/sessions/%s/antigravity-credentials", d.apiURL, d.sessionID)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	if d.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiToken)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return nil, errAntigravityReconnectRequired
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var credentials antigravityCredentials
	if err := json.NewDecoder(resp.Body).Decode(&credentials); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	return &credentials, nil
}

// pushAntigravityCredentialsToAPI saves a token file antigravity-acp
// rewrote, so the next desktop starts from it. It reports whether the API
// refused the token because the user has since signed in again; the caller
// then takes the API's copy. Callers hold antigravityMu.
func (d *SettingsDaemon) pushAntigravityCredentialsToAPI() (replaced bool) {
	token := readAntigravityToken()
	if token == nil || (d.lastAntigravityToken != nil && reflect.DeepEqual(*token, *d.lastAntigravityToken)) {
		return false
	}
	payload, err := json.Marshal(antigravityCredentials{Token: *token, CapturedAt: time.Now().UTC()})
	if err != nil {
		return false
	}
	apiURL := fmt.Sprintf("%s/api/v1/sessions/%s/antigravity-credentials", d.apiURL, d.sessionID)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, apiURL, bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if d.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiToken)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		log.Printf("Failed to push Antigravity credentials: %v", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		log.Printf("Antigravity token belongs to a replaced Google sign-in; taking the API's copy")
		d.lastAntigravityToken = nil
		return true
	}
	if resp.StatusCode != http.StatusOK {
		log.Printf("Failed to push Antigravity credentials: status %d", resp.StatusCode)
		return false
	}
	d.lastAntigravityToken = token
	log.Printf("Pushed updated Antigravity credentials to API")
	return false
}

func (d *SettingsDaemon) onAntigravityCredentialsChanged() {
	d.antigravityMu.Lock()
	defer d.antigravityMu.Unlock()
	if time.Since(d.lastAntigravityCredWrite) < 2*time.Second {
		return
	}
	if d.pushAntigravityCredentialsToAPI() {
		d.fetchAndWriteAntigravityCredentials()
	}
}

func isAntigravityCredentialDir(dir string) bool {
	return dir == filepath.Join(antigravityHome, antigravityACPDir)
}

func (d *SettingsDaemon) watchAntigravityCredentials(add func(string) error) {
	dir := filepath.Join(antigravityHome, antigravityACPDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		log.Printf("Warning: failed to create Antigravity credentials directory %s: %v", dir, err)
		return
	}
	if err := add(dir); err != nil {
		log.Printf("Warning: failed to watch Antigravity credentials directory %s: %v", dir, err)
	}
}

// antigravityAgentServer registers Google's antigravity-acp once its token is
// on disk. Zed installs the agent on demand from the ACP registry, as it does
// Claude Code and Codex; without the token every thread would stop at
// "Authentication required".
func (d *SettingsDaemon) antigravityAgentServer() map[string]interface{} {
	if readAntigravityToken() == nil {
		if !d.antigravitySubscriptionAvailable {
			log.Printf("ERROR: antigravity agent server cannot be registered: no active Google subscription is available to this session; the agent will not be able to start a thread")
			return nil
		}
		log.Printf("Antigravity credentials not yet available, deferring antigravity agent server")
		return nil
	}
	return map[string]interface{}{
		"antigravity-acp": map[string]interface{}{
			"type": "registry",
			"env": map[string]interface{}{
				// Helix desktops are disposable sandboxes on a cloned repo, and
				// nobody is there to answer a workspace-trust prompt.
				"AGY_ACP_DISABLE_WORKSPACE_TRUST": "1",
				"AGY_ACP_FORCE_FILE_STORAGE":      "1",
			},
		},
	}
}
