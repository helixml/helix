package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Variable so tests can point it at a temporary directory.
var antigravityHome = "/home/retro"

// antigravity acp (installed from the ACP registry as "antigravity-acp")
// defaults to ~/.gemini/antigravity-cli when --app-data-dir is not passed, and
// reads antigravity-oauth-token there when AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1.
const (
	antigravityCLIDir        = ".gemini/antigravity-cli"
	antigravityTokenFilename = "antigravity-oauth-token"
)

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

// antigravityToken is the credential payload returned by the Helix API.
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

// antigravityCLITokenFile mirrors ~/.gemini/antigravity-cli/antigravity-oauth-token
// read by Google's antigravity CLI (`antigravity acp`) under
// AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1.
type antigravityCLITokenFile struct {
	Token        antigravityCLIOAuthToken `json:"token"`
	AuthMethod   string                   `json:"auth_method"`
	IDTokenEmail string                   `json:"id_token_email,omitempty"`
}

type antigravityCLIOAuthToken struct {
	AccessToken  string    `json:"access_token,omitempty"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry,omitempty"`
	ExpiresIn    int64     `json:"expires_in,omitempty"`
}

func antigravityTokenPath() string {
	return filepath.Join(antigravityHome, antigravityCLIDir, antigravityTokenFilename)
}

func antigravitySettingsPath() string {
	return filepath.Join(antigravityHome, antigravityCLIDir, "settings.json")
}

func validAntigravityToken(token antigravityToken) bool {
	return token.ClientID == antigravityOAuthClientID && token.TokenURI == antigravityOAuthTokenURI && token.RefreshToken != ""
}

// readAntigravityCLIToken returns the CLI token file on disk, or nil when
// there is none or it has no consumer refresh token.
func readAntigravityCLIToken() *antigravityCLITokenFile {
	data, err := os.ReadFile(antigravityTokenPath())
	if err != nil {
		return nil
	}
	var file antigravityCLITokenFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil
	}
	if file.AuthMethod != "consumer" || file.Token.RefreshToken == "" {
		return nil
	}
	return &file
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
	d.fetchAndWriteAntigravityCredentials()
}

// fetchAndWriteAntigravityCredentials syncs the API's Google refresh token to
// ~/.gemini/antigravity-cli/antigravity-oauth-token. When the file on disk
// already carries the same refresh token, it is left untouched so a live
// access_token refreshed by antigravity acp is not clobbered on every poll.
// Callers hold antigravityMu.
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

	if err := writeAntigravityFile(antigravitySettingsPath(), antigravitySettings); err != nil {
		log.Printf("Failed to write Antigravity settings: %v", err)
		return
	}
	if local := readAntigravityCLIToken(); local != nil && local.Token.RefreshToken == credentials.Token.RefreshToken {
		return
	}
	tokenFile := antigravityCLITokenFile{
		AuthMethod: "consumer",
		Token: antigravityCLIOAuthToken{
			TokenType:    "Bearer",
			RefreshToken: credentials.Token.RefreshToken,
		},
	}
	if err := writeAntigravityFile(antigravityTokenPath(), tokenFile); err != nil {
		log.Printf("Failed to write Antigravity token: %v", err)
		return
	}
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

// antigravityThoughtLevel maps a Helix reasoning_effort string to the
// thought_level config option accepted by antigravity-acp for the given model.
// Returns "" when the effort is unset/"none" or when the model has no
// thought_level option (e.g. orchestrator models).
func antigravityThoughtLevel(model, effort string) string {
	switch effort {
	case "", "none", "default":
		return ""
	}
	// Orchestrator models in antigravity-acp do not expose thought_level.
	switch model {
	case "gemini-pro-orchestrator-neon", "gemini-pro-orchestrator":
		return ""
	}
	// Claude and Gemini Carbon cap thought_level at "high"; Gemini Neon,
	// Helium, and Hydrogen support up to "xhigh".
	supportsXHigh := model == "" || model == "antigravity-default" ||
		model == "gemini-4-neon" || model == "gemini-helium" || model == "gemini-4-hydrogen"
	switch effort {
	case "low", "medium", "high":
		return effort
	case "xhigh", "max", "ultra":
		if supportsXHigh {
			return "xhigh"
		}
		return "high"
	default:
		return ""
	}
}

// antigravityAgentServer registers Google's antigravity-acp once its token is
// on disk. Zed installs the agent on demand from the ACP registry, as it does
// Claude Code and Codex; without the token every thread would stop at
// "Authentication required".
//
// Zed's CustomAgentServerSettings::Registry ignores default_model and applies
// default_config_options via ACP session/set_config_option instead ("model"
// and "thought_level" for antigravity-acp).
func (d *SettingsDaemon) antigravityAgentServer() map[string]interface{} {
	if readAntigravityCLIToken() == nil {
		if !d.antigravitySubscriptionAvailable {
			log.Printf("ERROR: antigravity agent server cannot be registered: no active Google subscription is available to this session; the agent will not be able to start a thread")
			return nil
		}
		log.Printf("Antigravity credentials not yet available, deferring antigravity agent server")
		return nil
	}
	config := map[string]interface{}{
		"type": "registry",
		"env": map[string]interface{}{
			"AGY_CLI_FORCE_FILE_TOKEN_STORAGE": "1",
			"AGY_CLI_DISABLE_AUTO_UPDATE":      "true",
		},
	}
	if d.codeAgentConfig != nil {
		defaultConfigOptions := map[string]string{}
		if d.codeAgentConfig.Model != "" && d.codeAgentConfig.Model != "antigravity-default" {
			defaultConfigOptions["model"] = d.codeAgentConfig.Model
		}
		if level := antigravityThoughtLevel(d.codeAgentConfig.Model, d.codeAgentConfig.ReasoningEffort); level != "" {
			defaultConfigOptions["thought_level"] = level
		}
		if len(defaultConfigOptions) > 0 {
			config["default_config_options"] = defaultConfigOptions
		}
	}
	return map[string]interface{}{
		"antigravity-acp": config,
	}
}
