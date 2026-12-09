package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Vars so tests can point them at a tempdir.
var (
	WorkDir           = "/home/retro/work"
	SetupCompletePath = "/home/retro/.helix-setup-complete"
	HotplugRepoScript = "/usr/local/bin/helix-hotplug-repo.sh"
)

// helixRepository is a repo attached to the session's project.
type helixRepository struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// missingRepositories returns the attached repos not yet cloned under WorkDir.
func missingRepositories(repos []helixRepository) []helixRepository {
	var missing []helixRepository
	for _, repo := range repos {
		if repo.ID == "" || !validRepoDirName(repo.Name) {
			log.Printf("hot-plug: skipping repository with invalid id/name %q/%q", repo.ID, repo.Name)
			continue
		}
		if _, err := os.Stat(filepath.Join(WorkDir, repo.Name, ".git")); err == nil {
			continue
		}
		missing = append(missing, repo)
	}
	return missing
}

func validRepoDirName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "/\\") && !strings.HasPrefix(name, ".")
}

// syncRepositories clones repos attached to the project after this desktop
// booted and opens them in the running Zed. Detached repos are left on disk:
// they may hold uncommitted work. Runs in the background so a slow clone never
// stalls config sync; a sync already in flight makes this a no-op, and the
// next config_changed or poll picks up anything it missed.
func (d *SettingsDaemon) syncRepositories(repos []helixRepository) {
	// Before workspace setup finishes, boot is still cloning HELIX_REPOSITORIES
	// and will write the Zed folders file itself.
	if _, err := os.Stat(SetupCompletePath); err != nil {
		return
	}
	missing := missingRepositories(repos)
	if len(missing) == 0 || !d.repoSyncMu.TryLock() {
		return
	}
	go func() {
		defer d.repoSyncMu.Unlock()
		for _, repo := range missing {
			if err := d.hotplugRepository(repo); err != nil {
				log.Printf("hot-plug: repository %s (%s): %v", repo.Name, repo.ID, err)
			}
		}
	}()
}

func (d *SettingsDaemon) hotplugRepository(repo helixRepository) error {
	log.Printf("hot-plug: cloning repository %s (%s)", repo.Name, repo.ID)
	var stderr bytes.Buffer
	cmd := exec.Command(HotplugRepoScript, repo.ID, repo.Name)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w: %s", HotplugRepoScript, err, strings.TrimSpace(stderr.String()))
	}
	// Send the unresolved path: the API only accepts directories directly
	// under the desktop work dir, which a symlinked ~/work would escape.
	path := filepath.Join(WorkDir, repo.Name)
	if err := d.openWorktree(path); err != nil {
		// The folders file still opens it on Zed's next start.
		return fmt.Errorf("cloned to %s but could not open it in Zed: %w", path, err)
	}
	log.Printf("hot-plug: opened %s in Zed", path)
	return nil
}

func (d *SettingsDaemon) openWorktree(path string) error {
	body, err := json.Marshal(map[string]string{"path": path})
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/api/v1/sessions/%s/worktrees", d.apiURL, d.sessionID)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if d.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiToken)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("POST %s: status %d: %s", url, resp.StatusCode, strings.TrimSpace(string(message)))
	}
	return nil
}
