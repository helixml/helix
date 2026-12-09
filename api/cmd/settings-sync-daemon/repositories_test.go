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
)

func setupRepoHotplugTest(t *testing.T) (opened chan string, d *SettingsDaemon) {
	t.Helper()
	dir := t.TempDir()
	WorkDir = filepath.Join(dir, "work")
	SetupCompletePath = filepath.Join(dir, ".helix-setup-complete")
	HotplugRepoScript = filepath.Join(dir, "hotplug.sh")
	t.Cleanup(func() {
		WorkDir = "/home/retro/work"
		SetupCompletePath = "/home/retro/.helix-setup-complete"
		HotplugRepoScript = "/usr/local/bin/helix-hotplug-repo.sh"
	})
	script := "#!/bin/sh\nmkdir -p \"" + WorkDir + "/$2/.git\"\n"
	if err := os.WriteFile(HotplugRepoScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(WorkDir, "already", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	opened = make(chan string, 8)
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/api/v1/sessions/ses_test/worktrees" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		opened <- body["path"]
	}))
	t.Cleanup(server.Close)
	return opened, &SettingsDaemon{httpClient: server.Client(), apiURL: server.URL, sessionID: "ses_test"}
}

func TestSyncRepositoriesWaitsForWorkspaceSetup(t *testing.T) {
	opened, d := setupRepoHotplugTest(t)
	d.syncRepositories([]helixRepository{{ID: "repo_new", Name: "new"}})
	select {
	case path := <-opened:
		t.Fatalf("hot-plugged %s before workspace setup completed", path)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSyncRepositoriesClonesOnlyMissingRepos(t *testing.T) {
	opened, d := setupRepoHotplugTest(t)
	if err := os.WriteFile(SetupCompletePath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	d.syncRepositories([]helixRepository{
		{ID: "repo_old", Name: "already"},
		{ID: "repo_new", Name: "new"},
		{ID: "repo_bad", Name: "../escape"},
	})
	select {
	case path := <-opened:
		if want := filepath.Join(WorkDir, "new"); path != want {
			t.Fatalf("opened %s, want %s", path, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("new repository was not opened in Zed")
	}
	if _, err := os.Stat(filepath.Join(WorkDir, "new", ".git")); err != nil {
		t.Fatalf("new repository not cloned: %v", err)
	}
	select {
	case path := <-opened:
		t.Fatalf("unexpected second worktree %s", path)
	case <-time.After(200 * time.Millisecond):
	}
}

// A project MCP removed mid-session must leave settings.json, even after the
// user edited settings while it was present (the edit re-extracts overrides).
func TestRemovedProjectMCPDoesNotLingerAsUserOverride(t *testing.T) {
	d := &SettingsDaemon{}
	withMCP := map[string]interface{}{
		"context_servers": map[string]interface{}{
			"drone-ci": map[string]interface{}{"url": "http://api/mcp/external/drone-ci"},
		},
	}
	onDisk := d.mergeSettings(withMCP, map[string]interface{}{})
	onDisk["vim_mode"] = true // the user's own edit
	d.userOverrides = extractUserOverrides(onDisk, withMCP)

	withoutMCP := map[string]interface{}{"context_servers": map[string]interface{}{}}
	merged := d.mergeSettings(withoutMCP, d.userOverrides)
	servers, _ := merged["context_servers"].(map[string]interface{})
	if _, ok := servers["drone-ci"]; ok {
		t.Fatalf("removed project MCP still in merged settings: %v", servers)
	}
	if merged["vim_mode"] != true {
		t.Fatalf("user edit lost: %v", merged)
	}
}
