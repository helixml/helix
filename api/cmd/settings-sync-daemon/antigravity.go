package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Variable so tests can point it at a temporary directory.
var antigravityHome = "/home/retro"

// antigravityCredentialDirs are where agy keeps its file token store
// ("<prefix>-oauth-token") inside a container, relative to the home directory.
var antigravityCredentialDirs = []string{".gemini", ".gemini/antigravity-cli", ".config/antigravity"}

// Mirrors types.IsAntigravityCredentialPath, which the API enforces; the
// daemon re-checks before writing anything the API sends into the home dir.
var antigravityCredentialPathPattern = regexp.MustCompile(
	`^(\.gemini/|\.gemini/antigravity-cli/|\.config/antigravity/)[A-Za-z0-9._-]*oauth-token[A-Za-z0-9._-]*$`,
)

type antigravityCredentials struct {
	Files      map[string]string `json:"files"`
	CapturedAt time.Time         `json:"captured_at"`
}

func isAntigravityTokenFile(name string) bool {
	return strings.Contains(filepath.Base(name), "oauth-token")
}

func isAntigravityCredentialDir(dir string) bool {
	for _, relative := range antigravityCredentialDirs {
		if dir == filepath.Join(antigravityHome, relative) {
			return true
		}
	}
	return false
}

// readAntigravityCredentialFiles returns agy's token files as the API stores
// them: home-relative path → base64 content.
func readAntigravityCredentialFiles() (map[string]string, error) {
	files := map[string]string{}
	for _, relativeDir := range antigravityCredentialDirs {
		matches, err := filepath.Glob(filepath.Join(antigravityHome, relativeDir, "*oauth-token*"))
		if err != nil {
			return nil, err
		}
		for _, match := range matches {
			info, err := os.Stat(match)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			data, err := os.ReadFile(match)
			if err != nil {
				return nil, err
			}
			relative, err := filepath.Rel(antigravityHome, match)
			if err != nil || !antigravityCredentialPathPattern.MatchString(relative) {
				continue
			}
			files[relative] = base64.StdEncoding.EncodeToString(data)
		}
	}
	return files, nil
}

func (d *SettingsDaemon) syncAntigravityCredentials() {
	if !d.antigravitySubscriptionAvailable {
		return
	}
	// agy refreshed its token since our last sync or push: the local copy is
	// the newer one, so send it up rather than overwrite it.
	if d.lastAntigravityFiles != nil {
		if local, err := readAntigravityCredentialFiles(); err == nil && len(local) > 0 && !maps.Equal(local, d.lastAntigravityFiles) {
			d.pushAntigravityCredentialsToAPI()
			return
		}
	}
	credentials, err := d.fetchAntigravityCredentials()
	if err != nil {
		log.Printf("Failed to fetch Antigravity credentials: %v", err)
		return
	}
	for relative, encoded := range credentials.Files {
		if !antigravityCredentialPathPattern.MatchString(relative) {
			log.Printf("Refusing Antigravity credential path %q", relative)
			return
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			log.Printf("Failed to decode Antigravity credential %q: %v", relative, err)
			return
		}
		target := filepath.Join(antigravityHome, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			log.Printf("Failed to create Antigravity credential directory: %v", err)
			return
		}
		tmpPath := target + ".helix-tmp"
		if err := os.WriteFile(tmpPath, data, 0600); err != nil {
			log.Printf("Failed to write Antigravity credential %q: %v", relative, err)
			return
		}
		if err := os.Rename(tmpPath, target); err != nil {
			log.Printf("Failed to install Antigravity credential %q: %v", relative, err)
			return
		}
	}
	d.lastAntigravityFiles = credentials.Files
	d.lastAntigravityCredWrite = time.Now()
	log.Printf("Synced %d Antigravity credential file(s)", len(credentials.Files))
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
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var credentials antigravityCredentials
	if err := json.NewDecoder(resp.Body).Decode(&credentials); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	return &credentials, nil
}

// pushAntigravityCredentialsToAPI saves token files agy rewrote after a
// refresh, so the next desktop starts from a token that still works.
func (d *SettingsDaemon) pushAntigravityCredentialsToAPI() {
	files, err := readAntigravityCredentialFiles()
	if err != nil {
		log.Printf("Failed to read Antigravity credentials: %v", err)
		return
	}
	if len(files) == 0 || maps.Equal(files, d.lastAntigravityFiles) {
		return
	}
	payload, err := json.Marshal(antigravityCredentials{Files: files, CapturedAt: time.Now().UTC()})
	if err != nil {
		return
	}
	apiURL := fmt.Sprintf("%s/api/v1/sessions/%s/antigravity-credentials", d.apiURL, d.sessionID)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, apiURL, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if d.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiToken)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		log.Printf("Failed to push Antigravity credentials: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("Failed to push Antigravity credentials: status %d", resp.StatusCode)
		return
	}
	d.lastAntigravityFiles = files
	log.Printf("Pushed refreshed Antigravity credentials to API")
}

func (d *SettingsDaemon) onAntigravityCredentialsChanged() {
	if time.Since(d.lastAntigravityCredWrite) < 2*time.Second {
		return
	}
	d.pushAntigravityCredentialsToAPI()
}

func (d *SettingsDaemon) watchAntigravityCredentials(add func(string) error) {
	for _, relative := range antigravityCredentialDirs {
		dir := filepath.Join(antigravityHome, relative)
		if err := os.MkdirAll(dir, 0700); err != nil {
			log.Printf("Warning: failed to create Antigravity credentials directory %s: %v", dir, err)
			continue
		}
		if err := add(dir); err != nil {
			log.Printf("Warning: failed to watch Antigravity credentials directory %s: %v", dir, err)
		}
	}
}

// antigravityAgentServer registers `agy acp` with Zed once its token files
// are on disk; without them every thread would fail "Authentication required".
func (d *SettingsDaemon) antigravityAgentServer() map[string]interface{} {
	files, err := readAntigravityCredentialFiles()
	if err != nil || len(files) == 0 {
		if !d.antigravitySubscriptionAvailable {
			log.Printf("ERROR: antigravity agent server cannot be registered: no active Google subscription is available to this session; the agent will not be able to start a thread")
			return nil
		}
		log.Printf("Antigravity credentials not yet available, deferring antigravity agent server")
		return nil
	}
	return map[string]interface{}{
		"antigravity": map[string]interface{}{
			"type":    "custom",
			"command": "agy",
			// Helix desktops are disposable sandboxes, and nobody answers a
			// permission prompt there.
			"args": []string{"acp", "--dangerously-skip-permissions", "--disable-telemetry"},
			"env": map[string]interface{}{
				"AGY_CLI_DISABLE_AUTO_UPDATE": "1",
			},
		},
	}
}
