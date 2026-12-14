package services

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/helixml/helix/api/pkg/github/fakegithub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// fakeGitHubService returns a git repository service backed by a mock store
// that remembers the repository it creates, and a fake GitHub holding an empty
// repository acme/<name>.
func fakeGitHubService(t *testing.T, name string) (*GitRepositoryService, *fakegithub.Server, string) {
	t.Helper()
	gh, err := fakegithub.New(t.TempDir(), "secret")
	require.NoError(t, err)
	url := gh.Start()
	t.Cleanup(gh.Close)
	require.NoError(t, gh.CreateRepo("acme", name))

	mockStore := store.NewMockStore(gomock.NewController(t))
	var stored *types.GitRepository
	mockStore.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, r *types.GitRepository) error {
		stored = r
		return nil
	})
	mockStore.EXPECT().GetGitRepository(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, string) (*types.GitRepository, error) {
		return stored, nil
	}).AnyTimes()
	mockStore.EXPECT().MarkGitRepositorySyncStarted(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	mockStore.EXPECT().MarkGitRepositorySyncFinished(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	mockStore.EXPECT().UpdateGitRepository(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	return NewGitRepositoryService(mockStore, t.TempDir(), "http://localhost:8080", "test", "test@example.com"), gh, url
}

func linkFakeRepo(url, name string) *types.GitRepositoryCreateRequest {
	return &types.GitRepositoryCreateRequest{
		Name: name, OwnerID: "usr_1", DefaultBranch: "main",
		IsExternal: true, ExternalURL: url + "/acme/" + name, ExternalType: types.ExternalRepositoryTypeGitHub,
		Username: "x-access-token", Password: "secret",
		CreatorName: "Ada Lovelace", CreatorEmail: "ada@example.com",
	}
}

func saveStartupScript(t *testing.T, service *GitRepositoryService, repo *types.GitRepository) {
	t.Helper()
	scripts := NewProjectInternalRepoService(t.TempDir())
	err := service.WithExternalRepoWrite(context.Background(), repo, ExternalRepoWriteOptions{Branch: SpecsBranchName, FailOnSyncError: true, FailOnPushError: true}, func() error {
		_, err := scripts.SaveStartupScriptToHelixSpecs(repo.LocalPath, "#!/bin/bash\n./dev\n", "Ada Lovelace", "ada@example.com")
		return err
	})
	require.NoError(t, err)
}

// cloneFake clones acme/<name> from the fake and returns the working copy.
func cloneFake(t *testing.T, url, name string) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	out, err := exec.Command("git", "clone", "-q", "http://x:secret@"+strings.TrimPrefix(url, "http://")+"/acme/"+name+".git", clone).CombinedOutput()
	require.NoError(t, err, string(out))
	return clone
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// Links an empty repository on a fake GitHub and saves a project startup
// script, the sequence HelixOS module creation runs. GitHub makes the first
// branch it receives the default, so main must arrive before helix-specs.
func TestLinkEmptyGitHubRepoThenSaveStartupScriptLeavesMainDefault(t *testing.T) {
	service, gh, url := fakeGitHubService(t, "module-example")
	repo, err := service.CreateRepository(context.Background(), linkFakeRepo(url, "module-example"))
	require.NoError(t, err)

	saveStartupScript(t, service, repo)

	def, err := gh.DefaultBranch("acme", "module-example")
	require.NoError(t, err)
	require.Equal(t, "main", def)
	refs, err := gh.ReceivedRefs("acme", "module-example")
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/main", "refs/heads/helix-specs"}, refs)
	require.Equal(t, "main", gitOutput(t, cloneFake(t, url, "module-example"), "branch", "--show-current"))
}

// Initial files sent with an empty external repository become the first
// commit of its default branch, so a module linked to an empty repository
// starts from the template and its first deploy has something to run.
func TestLinkEmptyGitHubRepoWithInitialFilesSeedsThem(t *testing.T) {
	service, gh, url := fakeGitHubService(t, "module-example")
	req := linkFakeRepo(url, "module-example")
	req.InitialFiles = map[string]string{"README.md": "# Module\n", "dev": "#!/bin/sh\necho dev\n"}
	req.InitialExecutableFiles = []string{"dev"}

	repo, err := service.CreateRepository(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "main", repo.DefaultBranch)
	require.Equal(t, []string{"main"}, repo.Branches)
	refs, err := gh.ReceivedRefs("acme", "module-example")
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/main"}, refs, "the template is pushed during creation")

	saveStartupScript(t, service, repo)
	refs, err = gh.ReceivedRefs("acme", "module-example")
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/main", "refs/heads/helix-specs"}, refs)

	clone := cloneFake(t, url, "module-example")
	require.Equal(t, "main", gitOutput(t, clone, "branch", "--show-current"))
	require.Equal(t, "100644 README.md\n100755 dev", gitOutput(t, clone, "ls-tree", "--format=%(objectmode) %(path)", "HEAD"))
	require.Equal(t, "Ada Lovelace <ada@example.com> Initial commit", gitOutput(t, clone, "log", "-1", "--format=%an <%ae> %s"))
}

// A repository that already has branches is never written to, whatever
// initial files the caller sends.
func TestLinkNonEmptyGitHubRepoIgnoresInitialFiles(t *testing.T) {
	service, gh, url := fakeGitHubService(t, "existing")
	work := t.TempDir()
	gitRun := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=o", "GIT_AUTHOR_EMAIL=o@example.com", "GIT_COMMITTER_NAME=o", "GIT_COMMITTER_EMAIL=o@example.com")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	gitRun("init", "-q", "-b", "main")
	gitRun("commit", "-q", "--allow-empty", "-m", "existing work")
	gitRun("push", "-q", "http://x:secret@"+strings.TrimPrefix(url, "http://")+"/acme/existing.git", "main")

	req := linkFakeRepo(url, "existing")
	req.InitialFiles = map[string]string{"README.md": "# Template\n"}
	repo, err := service.CreateRepository(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, []string{"main"}, repo.Branches)

	refs, err := gh.ReceivedRefs("acme", "existing")
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/main"}, refs, "only the owner's own push")
	require.Equal(t, "existing work", gitOutput(t, cloneFake(t, url, "existing"), "log", "-1", "--format=%s"))
}
