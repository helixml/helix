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

// Links an empty repository on a fake GitHub and saves a project startup
// script, the sequence HelixOS module creation runs. GitHub makes the first
// branch it receives the default, so main must arrive before helix-specs.
func TestLinkEmptyGitHubRepoThenSaveStartupScriptLeavesMainDefault(t *testing.T) {
	ctx := context.Background()
	gh, err := fakegithub.New(t.TempDir(), "secret")
	require.NoError(t, err)
	url := gh.Start()
	t.Cleanup(gh.Close)
	require.NoError(t, gh.CreateRepo("acme", "module-example"))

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

	service := NewGitRepositoryService(mockStore, t.TempDir(), "http://localhost:8080", "test", "test@example.com")
	repo, err := service.CreateRepository(ctx, &types.GitRepositoryCreateRequest{
		Name: "module-example", OwnerID: "usr_1", DefaultBranch: "main",
		IsExternal: true, ExternalURL: url + "/acme/module-example", ExternalType: types.ExternalRepositoryTypeGitHub,
		Username: "x-access-token", Password: "secret",
	})
	require.NoError(t, err)

	scripts := NewProjectInternalRepoService(t.TempDir())
	err = service.WithExternalRepoWrite(ctx, repo, ExternalRepoWriteOptions{Branch: SpecsBranchName, FailOnSyncError: true, FailOnPushError: true}, func() error {
		_, err := scripts.SaveStartupScriptToHelixSpecs(repo.LocalPath, "#!/bin/bash\n./dev\n", "Ada Lovelace", "ada@example.com")
		return err
	})
	require.NoError(t, err)

	def, err := gh.DefaultBranch("acme", "module-example")
	require.NoError(t, err)
	require.Equal(t, "main", def)
	refs, err := gh.ReceivedRefs("acme", "module-example")
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/main", "refs/heads/helix-specs"}, refs)

	// A fresh clone, as a person or a deploy would make, checks out main.
	clone := filepath.Join(t.TempDir(), "clone")
	out, err := exec.Command("git", "clone", "-q", "http://x:secret@"+strings.TrimPrefix(url, "http://")+"/acme/module-example.git", clone).CombinedOutput()
	require.NoError(t, err, string(out))
	branch, err := exec.Command("git", "-C", clone, "branch", "--show-current").Output()
	require.NoError(t, err)
	require.Equal(t, "main\n", string(branch))
}
