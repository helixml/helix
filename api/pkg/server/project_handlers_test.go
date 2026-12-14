package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/config"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/org/application/configregistry"
	orgmemory "github.com/helixml/helix/api/pkg/org/infrastructure/persistence/memory"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
)

type ProjectRepositoryHandlersSuite struct {
	suite.Suite

	ctrl    *gomock.Controller
	store   *store.MockStore
	authCtx context.Context
	userID  string
	server  *HelixAPIServer
}

func TestProjectRepositoryHandlersSuite(t *testing.T) {
	suite.Run(t, new(ProjectRepositoryHandlersSuite))
}

func (s *ProjectRepositoryHandlersSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.userID = "user-test"
	s.authCtx = setRequestUser(context.Background(), types.User{
		ID:    s.userID,
		Email: "test@example.com",
	})
	s.server = &HelixAPIServer{
		Cfg:   &config.ServerConfig{},
		Store: s.store,
	}
}

func TestProjectNameExists(t *testing.T) {
	projects := []*types.Project{
		{Name: "Existing Project"},
		{Name: "Another Project"},
	}

	if !projectNameExists(projects, " existing project ") {
		t.Fatal("expected case-insensitive trimmed name to conflict")
	}
	if projectNameExists(projects, "New Project") {
		t.Fatal("expected unique project name not to conflict")
	}
}

func TestGetProjectIncludesEffectiveImplementationLimit(t *testing.T) {
	for _, tt := range []struct {
		name    string
		project *types.Project
		setup   func(*store.MockStore)
		want    int
	}{
		{
			name:    "pro default",
			project: &types.Project{ID: "project", UserID: "user"},
			setup: func(projectStore *store.MockStore) {
				projectStore.EXPECT().GetSystemSettings(gomock.Any()).Return(&types.SystemSettings{EnforceQuotas: true}, nil)
				projectStore.EXPECT().GetWalletByUser(gomock.Any(), "user").Return(&types.Wallet{PlanOverride: types.PlanOverridePro}, nil)
			},
			want: types.DefaultProImplementationTasks,
		},
		{
			name: "project override",
			project: &types.Project{ID: "project", UserID: "user", Metadata: types.ProjectMetadata{
				BoardSettings: &types.BoardSettings{WIPLimits: types.WIPLimits{Implementation: 7}},
			}},
			setup: func(*store.MockStore) {},
			want:  7,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			projectStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: projectStore}
			projectStore.EXPECT().GetProject(gomock.Any(), tt.project.ID).Return(tt.project, nil).Times(2)
			tt.setup(projectStore)
			projectStore.EXPECT().ListGoldenBuilds(gomock.Any(), &store.ListGoldenBuildsQuery{ProjectID: tt.project.ID}).Return(nil, nil)
			projectStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: tt.project.UserID}).Return(&types.User{ID: tt.project.UserID}, nil)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+tt.project.ID, http.NoBody)
			req = req.WithContext(setRequestUser(req.Context(), types.User{ID: tt.project.UserID}))
			req = mux.SetURLVars(req, map[string]string{"id": tt.project.ID})
			got, httpErr := server.getProject(nil, req)

			require.Nil(t, httpErr)
			require.Equal(t, tt.want, got.ImplementationLimit)
		})
	}
}

func TestNewProjectCodeAgentConfigInheritsOrganizationDefault(t *testing.T) {
	orgStore := orgmemory.New()
	configs := configregistry.New(orgStore.Configs)
	configs.Register(configregistry.Spec{Key: configregistry.DefaultAgentConfigKey, Type: configregistry.TypeObject})
	require.NoError(t, configs.Set(context.Background(), "org-1", configregistry.DefaultAgentConfigKey,
		`{"code_agent_runtime":"claude_code","code_agent_credential_type":"subscription","model":"claude-fable-5","reasoning_effort":"high"}`))
	server := &HelixAPIServer{helixOrg: &helixOrgHandlers{configs: configs}}

	got, err := server.newProjectCodeAgentConfig(context.Background(), "org-1", nil)
	require.NoError(t, err)
	require.Equal(t, &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeSubscription,
		Model: "claude-fable-5", ReasoningEffort: types.ReasoningEffortHigh,
	}, got)
}

func TestNewProjectCodeAgentConfigPreservesExplicitConfig(t *testing.T) {
	explicit := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeCodexCLI, CredentialType: types.CodeAgentCredentialTypeSubscription,
		Model: "gpt-5.6-terra",
	}
	server := &HelixAPIServer{}

	got, err := server.newProjectCodeAgentConfig(context.Background(), "org-1", explicit)
	require.NoError(t, err)
	require.Same(t, explicit, got)
}

// makeProject returns a personal project owned by the test user.
func (s *ProjectRepositoryHandlersSuite) makeProject(id, defaultRepoID string) *types.Project {
	return &types.Project{
		ID:             id,
		UserID:         s.userID,
		OrganizationID: "",
		DefaultRepoID:  defaultRepoID,
	}
}

// makeRepo returns a repo owned by the test user.
func (s *ProjectRepositoryHandlersSuite) makeRepo(id string) *types.GitRepository {
	return &types.GitRepository{
		ID:             id,
		OwnerID:        s.userID,
		OrganizationID: "",
	}
}

func (s *ProjectRepositoryHandlersSuite) attachRequest(projectID, repoID string) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+projectID+"/repositories/"+repoID+"/attach", http.NoBody)
	req = req.WithContext(s.authCtx)
	return mux.SetURLVars(req, map[string]string{"id": projectID, "repo_id": repoID})
}

func (s *ProjectRepositoryHandlersSuite) detachRequest(projectID, repoID string) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+projectID+"/repositories/"+repoID+"/detach", http.NoBody)
	req = req.WithContext(s.authCtx)
	return mux.SetURLVars(req, map[string]string{"id": projectID, "repo_id": repoID})
}

func (s *ProjectRepositoryHandlersSuite) updateRequest(projectID, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+projectID, strings.NewReader(body))
	req = req.WithContext(s.authCtx)
	return mux.SetURLVars(req, map[string]string{"id": projectID})
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectSetsDefaultSandboxRuntime() {
	project := s.makeProject("proj-runtime", "repo-1")
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.Project) error {
			s.Equal(types.SandboxRuntimeHeadlessUbuntu, updated.DefaultSandboxRuntime)
			return nil
		},
	)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"default_sandbox_runtime":"headless-ubuntu"}`),
	)
	s.Nil(httpErr)
	s.Equal(types.SandboxRuntimeHeadlessUbuntu, resp.DefaultSandboxRuntime)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectRejectsInvalidDefaultSandboxRuntime() {
	project := s.makeProject("proj-runtime-invalid", "repo-1")
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"default_sandbox_runtime":"windows"}`),
	)
	s.Nil(resp)
	s.NotNil(httpErr)
	s.Equal(http.StatusBadRequest, httpErr.StatusCode)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectSetsDefaultSandboxResources() {
	project := s.makeProject("proj-resources", "repo-1")
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.Project) error {
			s.Require().NotNil(updated.DefaultSandboxResourceOverrides)
			s.Equal(8, updated.DefaultSandboxResourceOverrides.VCPUs)
			s.Equal(16384, updated.DefaultSandboxResourceOverrides.MemoryMB)
			return nil
		},
	)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"default_sandbox_resource_overrides":{"vcpus":8,"memory_mb":16384}}`),
	)
	s.Nil(httpErr)
	s.Require().NotNil(resp.DefaultSandboxResourceOverrides)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectRejectsInvalidDefaultSandboxResources() {
	project := s.makeProject("proj-resources-invalid", "repo-1")
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"default_sandbox_resource_overrides":{"vcpus":3,"memory_mb":4096}}`),
	)
	s.Nil(resp)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusBadRequest, httpErr.StatusCode)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectRejectsCodingAppID() {
	project := s.makeProject("proj-agent", "repo-1")
	appID := "app-coding"
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().GetApp(gomock.Any(), appID).Return(&types.App{
		ID: appID, Owner: s.userID, AgentKind: types.AgentKindCoding,
	}, nil)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"default_helix_app_id":"app-coding"}`),
	)
	s.Nil(resp)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusBadRequest, httpErr.StatusCode)
	s.Contains(httpErr.Message, "code_agent_config")
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectAcceptsCodeAgentConfig() {
	project := s.makeProject("proj-agent-config", "repo-1")
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.Project) error {
			s.Require().NotNil(updated.CodeAgentConfig)
			s.Equal(types.CodeAgentRuntimeClaudeCode, updated.CodeAgentConfig.Runtime)
			s.Equal("claude-opus-5", updated.CodeAgentConfig.Model)
			return nil
		},
	)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"code_agent_config":{"runtime":"claude_code","credential_type":"subscription","model":"claude-opus-5"}}`),
	)
	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.Require().NotNil(resp.CodeAgentConfig)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectAcceptsPlanningCodeAgentConfig() {
	project := s.makeProject("proj-planning-agent-config", "repo-1")
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.Project) error {
			s.Require().NotNil(updated.PlanningCodeAgentConfig)
			s.Equal(types.CodeAgentRuntimeClaudeCode, updated.PlanningCodeAgentConfig.Runtime)
			s.Equal("claude-opus-5", updated.PlanningCodeAgentConfig.Model)
			return nil
		},
	)

	resp, httpErr := s.server.updateProject(
		httptest.NewRecorder(),
		s.updateRequest(project.ID, `{"planning_code_agent_config":{"runtime":"claude_code","credential_type":"subscription","model":"claude-opus-5"}}`),
	)
	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.Require().NotNil(resp.PlanningCodeAgentConfig)
}

// ---------------------------------------------------------------------------
// Attach tests
// ---------------------------------------------------------------------------

// TestAttachRepo_SetsDefaultWhenEmpty: project has no default repo → attaching should set it.
func (s *ProjectRepositoryHandlersSuite) TestAttachRepo_SetsDefaultWhenEmpty() {
	project := s.makeProject("proj-1", "") // DefaultRepoID is empty
	repo := s.makeRepo("repo-1")

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().GetGitRepository(gomock.Any(), repo.ID).Return(repo, nil)
	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), project.ID, repo.ID).Return(nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{repo}, nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), project.ID, repo.ID).Return(nil)

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.attachRepositoryToProject(rec, s.attachRequest(project.ID, repo.ID))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// TestAttachRepo_SetsDefaultWhenStale: project default_repo_id points to a repo not in the
// attached set → attaching the new repo should update the default.
func (s *ProjectRepositoryHandlersSuite) TestAttachRepo_SetsDefaultWhenStale() {
	project := s.makeProject("proj-2", "old-repo-no-longer-attached")
	repo := s.makeRepo("repo-2")

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().GetGitRepository(gomock.Any(), repo.ID).Return(repo, nil)
	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), project.ID, repo.ID).Return(nil)
	// After attach, only repo-2 is in the project — old repo is gone.
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{repo}, nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), project.ID, repo.ID).Return(nil)

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.attachRepositoryToProject(rec, s.attachRequest(project.ID, repo.ID))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// TestAttachRepo_KeepsDefaultWhenValid: project already has a valid default repo and it is still
// attached → attaching a second repo must NOT call SetProjectPrimaryRepository.
func (s *ProjectRepositoryHandlersSuite) TestAttachRepo_KeepsDefaultWhenValid() {
	existingRepo := s.makeRepo("repo-existing")
	project := s.makeProject("proj-3", existingRepo.ID) // valid existing default
	newRepo := s.makeRepo("repo-new")

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().GetGitRepository(gomock.Any(), newRepo.ID).Return(newRepo, nil)
	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), project.ID, newRepo.ID).Return(nil)
	// Both repos present after attach — existing default is still valid.
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{existingRepo, newRepo}, nil)
	// SetProjectPrimaryRepository must NOT be called.

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.attachRepositoryToProject(rec, s.attachRequest(project.ID, newRepo.ID))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// ---------------------------------------------------------------------------
// Detach tests
// ---------------------------------------------------------------------------

// TestDetachRepo_UpdatesDefaultToRemainingRepo: detach the default repo when another repo is
// still attached → default should update to the remaining repo.
func (s *ProjectRepositoryHandlersSuite) TestDetachRepo_UpdatesDefaultToRemainingRepo() {
	remainingRepo := s.makeRepo("repo-remaining")
	defaultRepo := s.makeRepo("repo-default")
	project := s.makeProject("proj-4", defaultRepo.ID)

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	// First ListGitRepositories call: verify that defaultRepo is attached.
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{defaultRepo, remainingRepo}, nil)
	s.store.EXPECT().DetachRepositoryFromProject(gomock.Any(), project.ID, defaultRepo.ID).Return(nil)
	// Second ListGitRepositories call: get remaining repos after detach.
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{remainingRepo}, nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), project.ID, remainingRepo.ID).Return(nil)

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.detachRepositoryFromProject(rec, s.detachRequest(project.ID, defaultRepo.ID))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// TestDetachRepo_ClearsDefaultWhenLastRepo: detach the default repo when it is the only one →
// default_repo_id should be cleared to "".
func (s *ProjectRepositoryHandlersSuite) TestDetachRepo_ClearsDefaultWhenLastRepo() {
	defaultRepo := s.makeRepo("repo-only")
	project := s.makeProject("proj-5", defaultRepo.ID)

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{defaultRepo}, nil)
	s.store.EXPECT().DetachRepositoryFromProject(gomock.Any(), project.ID, defaultRepo.ID).Return(nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{}, nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), project.ID, "").Return(nil)

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.detachRepositoryFromProject(rec, s.detachRequest(project.ID, defaultRepo.ID))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// TestDetachRepo_KeepsDefaultWhenNotDefault: detach a repo that is NOT the default →
// SetProjectPrimaryRepository must NOT be called.
func (s *ProjectRepositoryHandlersSuite) TestDetachRepo_KeepsDefaultWhenNotDefault() {
	defaultRepo := s.makeRepo("repo-default")
	otherRepo := s.makeRepo("repo-other")
	project := s.makeProject("proj-6", defaultRepo.ID)

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{defaultRepo, otherRepo}, nil)
	s.store.EXPECT().DetachRepositoryFromProject(gomock.Any(), project.ID, otherRepo.ID).Return(nil)
	// SetProjectPrimaryRepository must NOT be called.

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.detachRepositoryFromProject(rec, s.detachRequest(project.ID, otherRepo.ID))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// updateProjectMetadata runs PUT /projects/{id} with body against a project
// whose stored metadata is stored, and returns the metadata that was saved.
func (s *ProjectRepositoryHandlersSuite) updateProjectMetadata(stored types.ProjectMetadata, body string) types.ProjectMetadata {
	project := s.makeProject("proj-metadata", "repo-1")
	project.Metadata = stored
	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	var saved types.ProjectMetadata
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.Project) error {
			saved = updated.Metadata
			return nil
		},
	)

	_, httpErr := s.server.updateProject(httptest.NewRecorder(), s.updateRequest(project.ID, body))
	s.Require().Nil(httpErr)
	return saved
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectBoardSettingsOnlyPreservesMetadataBools() {
	cacheStatus := &types.DockerCacheState{Sandboxes: map[string]*types.SandboxCacheState{"sb-1": {Status: "ready"}}}
	saved := s.updateProjectMetadata(
		types.ProjectMetadata{AutoWarmDockerCache: true, OrgMembersAccess: true, DockerCacheStatus: cacheStatus},
		`{"metadata":{"board_settings":{"wip_limits":{"planning":3,"review":2,"implementation":5}}}}`,
	)

	s.True(saved.AutoWarmDockerCache)
	s.True(saved.OrgMembersAccess)
	s.Same(cacheStatus, saved.DockerCacheStatus)
	s.Require().NotNil(saved.BoardSettings)
	s.Equal(types.WIPLimits{Planning: 3, Review: 2, Implementation: 5}, saved.BoardSettings.WIPLimits)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectAutoWarmDockerCacheExplicitFalseTurnsOff() {
	saved := s.updateProjectMetadata(
		types.ProjectMetadata{AutoWarmDockerCache: true, OrgMembersAccess: true},
		`{"metadata":{"auto_warm_docker_cache":false}}`,
	)
	s.False(saved.AutoWarmDockerCache)
	s.True(saved.OrgMembersAccess)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectAutoWarmDockerCacheExplicitTrueTurnsOn() {
	saved := s.updateProjectMetadata(
		types.ProjectMetadata{},
		`{"metadata":{"auto_warm_docker_cache":true}}`,
	)
	s.True(saved.AutoWarmDockerCache)
	s.False(saved.OrgMembersAccess)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectOrgMembersAccessExplicitFalseTurnsOff() {
	saved := s.updateProjectMetadata(
		types.ProjectMetadata{AutoWarmDockerCache: true, OrgMembersAccess: true},
		`{"metadata":{"org_members_access":false}}`,
	)
	s.False(saved.OrgMembersAccess)
	s.True(saved.AutoWarmDockerCache)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectOrgMembersAccessExplicitTrueTurnsOn() {
	saved := s.updateProjectMetadata(
		types.ProjectMetadata{},
		`{"metadata":{"org_members_access":true}}`,
	)
	s.True(saved.OrgMembersAccess)
	s.False(saved.AutoWarmDockerCache)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectWithoutMetadataLeavesMetadataUntouched() {
	saved := s.updateProjectMetadata(
		types.ProjectMetadata{AutoWarmDockerCache: true, OrgMembersAccess: true},
		`{"name":"renamed"}`,
	)
	s.True(saved.AutoWarmDockerCache)
	s.True(saved.OrgMembersAccess)
}

// ---------------------------------------------------------------------------
// Hot-plug: project changes reach running desktops
// ---------------------------------------------------------------------------

// expectConfigChanged gives the server one live session of projectID and
// returns a channel receiving the config_changed field published to it.
func (s *ProjectRepositoryHandlersSuite) expectConfigChanged(projectID string) chan string {
	executor := external_agent.NewMockExecutor(s.ctrl)
	executor.EXPECT().ListSessions().Return([]*external_agent.ZedSession{{SessionID: "ses_live", ProjectID: projectID}}).AnyTimes()
	s.store.EXPECT().GetSession(gomock.Any(), "ses_live").Return(&types.Session{ID: "ses_live", Owner: s.userID}, nil).AnyTimes()
	ps, err := pubsub.NewInMemoryNats()
	s.Require().NoError(err)
	s.server.externalAgentExecutor = executor
	s.server.pubsub = ps

	fields := make(chan string, 4)
	sub, err := ps.Subscribe(context.Background(), pubsub.GetSessionQueue(s.userID, "ses_live"), func(payload []byte) error {
		var evt map[string]string
		if err := json.Unmarshal(payload, &evt); err == nil && evt["type"] == "config_changed" {
			fields <- evt["field"]
		}
		return nil
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = sub.Unsubscribe() })
	return fields
}

func (s *ProjectRepositoryHandlersSuite) requireConfigChanged(fields chan string, want string) {
	select {
	case got := <-fields:
		s.Equal(want, got)
	case <-time.After(2 * time.Second):
		s.Failf("no config_changed", "live session did not receive config_changed %q", want)
	}
}

func (s *ProjectRepositoryHandlersSuite) TestAttachRepo_NotifiesLiveSessions() {
	existing := s.makeRepo("repo-existing")
	project := s.makeProject("proj-hotplug", existing.ID)
	repo := s.makeRepo("repo-new")
	fields := s.expectConfigChanged(project.ID)

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().GetGitRepository(gomock.Any(), repo.ID).Return(repo, nil)
	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), project.ID, repo.ID).Return(nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{existing, repo}, nil)

	_, httpErr := s.server.attachRepositoryToProject(httptest.NewRecorder(), s.attachRequest(project.ID, repo.ID))
	s.Require().Nil(httpErr)
	s.requireConfigChanged(fields, configChangedFieldRepositories)
}

func (s *ProjectRepositoryHandlersSuite) TestDetachRepo_NotifiesLiveSessions() {
	defaultRepo := s.makeRepo("repo-default")
	other := s.makeRepo("repo-other")
	project := s.makeProject("proj-hotplug", defaultRepo.ID)
	fields := s.expectConfigChanged(project.ID)

	s.store.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: project.ID}).
		Return([]*types.GitRepository{defaultRepo, other}, nil)
	s.store.EXPECT().DetachRepositoryFromProject(gomock.Any(), project.ID, other.ID).Return(nil)

	_, httpErr := s.server.detachRepositoryFromProject(httptest.NewRecorder(), s.detachRequest(project.ID, other.ID))
	s.Require().Nil(httpErr)
	s.requireConfigChanged(fields, configChangedFieldRepositories)
}

func (s *ProjectRepositoryHandlersSuite) TestUpdateProjectSkills_NotifiesLiveSessions() {
	fields := s.expectConfigChanged("proj-metadata")
	s.updateProjectMetadata(types.ProjectMetadata{}, `{"skills":{}}`)
	s.requireConfigChanged(fields, configChangedFieldMCP)
}
