package services

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

func TestCreateRepository_DoesNotDeriveOrgFromUnverifiedProject(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)

	// No GetProject expectation: CreateRepository must not resolve or copy
	// OrganizationID from an unverified request.ProjectID.
	mockStore.EXPECT().
		ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OwnerID: "usr_alice"}).
		Return(nil, nil)

	var created *types.GitRepository
	mockStore.EXPECT().
		CreateGitRepository(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r *types.GitRepository) error {
			cp := *r
			created = &cp
			return nil
		})
	mockStore.EXPECT().
		AttachRepositoryToProject(gomock.Any(), "prj_personal", gomock.Any()).
		Return(nil)

	svc := NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com")
	repo, err := svc.CreateRepository(context.Background(), &types.GitRepositoryCreateRequest{
		Name:         "my-repo",
		OwnerID:      "usr_alice",
		ProjectID:    "prj_personal",
		RepoType:     types.GitRepositoryTypeCode,
		CreatorName:  "Alice",
		CreatorEmail: "alice@example.com",
	})
	require.NoError(t, err)
	require.NotNil(t, created)
	require.Empty(t, repo.OrganizationID)
	require.Empty(t, created.OrganizationID)
}

func TestCreateRepository_FailsClosedWhenAttachRepositoryToProjectFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)

	mockStore.EXPECT().
		ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OrganizationID: "org_a"}).
		Return(nil, nil)

	var createdRepoID, createdPath string
	mockStore.EXPECT().
		CreateGitRepository(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r *types.GitRepository) error {
			createdRepoID = r.ID
			createdPath = r.LocalPath
			return nil
		})

	attachErr := errors.New("foreign key violation")
	mockStore.EXPECT().
		AttachRepositoryToProject(gomock.Any(), "prj_a", gomock.Any()).
		Return(attachErr)
	mockStore.EXPECT().
		DeleteGitRepository(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, id string) error {
			require.Equal(t, createdRepoID, id)
			return nil
		})

	svc := NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com")
	repo, err := svc.CreateRepository(context.Background(), &types.GitRepositoryCreateRequest{
		Name:           "my-repo",
		OwnerID:        "usr_alice",
		OrganizationID: "org_a",
		ProjectID:      "prj_a",
		RepoType:       types.GitRepositoryTypeCode,
		CreatorName:    "Alice",
		CreatorEmail:   "alice@example.com",
	})
	require.ErrorIs(t, err, attachErr)
	require.Nil(t, repo)
	require.NotEmpty(t, createdPath)
	_, statErr := os.Stat(createdPath)
	require.True(t, os.IsNotExist(statErr), "local repository directory must be removed when attach fails")
}
