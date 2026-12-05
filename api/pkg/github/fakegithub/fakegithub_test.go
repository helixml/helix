package fakegithub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func startFake(t *testing.T) (*Server, string) {
	t.Helper()
	srv, err := New(t.TempDir(), "secret")
	require.NoError(t, err)
	url := srv.Start()
	t.Cleanup(srv.Close)
	return srv, url
}

func createRepo(t *testing.T, url, org, name string) Repo {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/api/v3/orgs/"+org+"/repos", bytes.NewBufferString(`{"name":"`+name+`"}`))
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	var repo Repo
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&repo))
	return repo
}

// The behaviour the fake exists for: the first branch pushed to an empty
// repository becomes its default, whatever it is called.
func TestFirstBranchPushedBecomesDefault(t *testing.T) {
	srv, url := startFake(t)
	repo := createRepo(t, url, "acme", "widgets")
	require.Equal(t, "main", repo.DefaultBranch, "an empty repository reports the configured default name")
	def, err := srv.DefaultBranch("acme", "widgets")
	require.NoError(t, err)
	require.Empty(t, def)

	work := t.TempDir()
	gitRun(t, work, "init", "-q", "-b", "helix-specs")
	gitRun(t, work, "commit", "-q", "--allow-empty", "-m", "specs")
	gitRun(t, work, "branch", "main")
	remote := "http://x:secret@" + url[len("http://"):] + "/acme/widgets.git"
	gitRun(t, work, "push", "-q", remote, "helix-specs")
	gitRun(t, work, "push", "-q", remote, "main")

	def, err = srv.DefaultBranch("acme", "widgets")
	require.NoError(t, err)
	require.Equal(t, "helix-specs", def)
	refs, err := srv.ReceivedRefs("acme", "widgets")
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/helix-specs", "refs/heads/main"}, refs)

	// A clone checks out the default branch.
	clone := filepath.Join(t.TempDir(), "clone")
	gitRun(t, work, "clone", "-q", remote, clone)
	out, err := exec.Command("git", "-C", clone, "branch", "--show-current").Output()
	require.NoError(t, err)
	require.Equal(t, "helix-specs\n", string(out))
}

func TestRejectsWrongToken(t *testing.T) {
	_, url := startFake(t)
	createRepo(t, url, "acme", "widgets")
	resp, err := http.Get(url + "/acme/widgets.git/info/refs?service=git-upload-pack")
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	cmd := exec.Command("git", "ls-remote", "http://x:wrong@"+url[len("http://"):]+"/acme/widgets.git")
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	require.Error(t, cmd.Run())
}
