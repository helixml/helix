package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
)

type ApplyProjectSuite struct {
	suite.Suite

	ctrl    *gomock.Controller
	store   *store.MockStore
	authCtx context.Context
	userID  string
	server  *HelixAPIServer
}

type applyProjectGitRepositoryService struct {
	gitRepositoryServicer
	createRepository func(ctx context.Context, request *types.GitRepositoryCreateRequest) (*types.GitRepository, error)
	getRepository    func(ctx context.Context, repoID string) (*types.GitRepository, error)
	updateRepository func(ctx context.Context, repoID string, request *types.GitRepositoryUpdateRequest, koditAPIKey string) (*types.GitRepository, error)
}

func (s *applyProjectGitRepositoryService) CreateRepository(ctx context.Context, request *types.GitRepositoryCreateRequest) (*types.GitRepository, error) {
	return s.createRepository(ctx, request)
}

func (s *applyProjectGitRepositoryService) GetRepository(ctx context.Context, repoID string) (*types.GitRepository, error) {
	return s.getRepository(ctx, repoID)
}

func (s *applyProjectGitRepositoryService) UpdateRepository(ctx context.Context, repoID string, request *types.GitRepositoryUpdateRequest, koditAPIKey string) (*types.GitRepository, error) {
	return s.updateRepository(ctx, repoID, request, koditAPIKey)
}

func (s *applyProjectGitRepositoryService) WithRepoLock(_ string, fn func() error) error {
	return fn()
}

func TestApplyProjectSuite(t *testing.T) {
	suite.Run(t, new(ApplyProjectSuite))
}

func (s *ApplyProjectSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.userID = "user-apply-test"
	s.authCtx = setRequestUser(context.Background(), types.User{
		ID:        s.userID,
		Email:     "apply@example.com",
		TokenType: types.TokenTypeOIDC,
	})
	s.server = &HelixAPIServer{
		Cfg:   &config.ServerConfig{},
		Store: s.store,
	}
	// applyProject auto-resolves the org when none is specified; return empty
	// so the project is treated as user-scoped (matching all test assertions).
	s.store.EXPECT().
		ListOrganizationMemberships(gomock.Any(), &store.ListOrganizationMembershipsQuery{UserID: s.userID}).
		Return([]*types.OrganizationMembership{}, nil).
		AnyTimes()
}

// applyRequest builds a PUT /api/v1/projects/apply request with the given body.
func (s *ApplyProjectSuite) applyRequest(req types.ProjectApplyRequest) *http.Request {
	body, err := json.Marshal(req)
	s.Require().NoError(err)
	r := httptest.NewRequest(http.MethodPut, "/api/v1/projects/apply", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r.WithContext(s.authCtx)
}

// ---------------------------------------------------------------------------
// Create vs update
// ---------------------------------------------------------------------------

// TestApply_CreatesNewProject: no existing project with the same name → CreateProject is called.
func (s *ApplyProjectSuite) TestApply_CreatesNewProject() {
	req := types.ProjectApplyRequest{
		Name: "brand-new-project",
		Spec: types.ProjectSpec{
			Description: "A shiny new project",
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), &store.ListProjectsQuery{UserID: s.userID}).
		Return([]*types.Project{}, nil)

	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) {
			s.Equal("brand-new-project", p.Name)
			s.Equal("A shiny new project", p.Description)
			s.Equal(s.userID, p.UserID)
			return p, nil
		})

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.True(resp.Created)
}

// TestApply_UpdatesExistingProject: project with matching name already exists → UpdateProject,
// same ID returned, Created=false.
func (s *ApplyProjectSuite) TestApply_UpdatesExistingProject() {
	existing := &types.Project{
		ID:     "proj-existing-123",
		Name:   "my-project",
		UserID: s.userID,
	}
	req := types.ProjectApplyRequest{
		Name: "my-project",
		Spec: types.ProjectSpec{
			Description: "Updated description",
			Guidelines:  "Use conventional commits",
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), &store.ListProjectsQuery{UserID: s.userID}).
		Return([]*types.Project{existing}, nil)

	s.store.EXPECT().
		UpdateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) error {
			s.Equal("proj-existing-123", p.ID)
			s.Equal("Updated description", p.Description)
			s.Equal("Use conventional commits", p.Guidelines)
			return nil
		})

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.False(resp.Created)
	s.Equal("proj-existing-123", resp.ProjectID)
}

// ---------------------------------------------------------------------------
// Startup fields
// ---------------------------------------------------------------------------

// TestApply_StartsupFieldsMapped: startup block is written to the project.
func (s *ApplyProjectSuite) TestApply_StartupFieldsMapped() {
	req := types.ProjectApplyRequest{
		Name: "startup-project",
		Spec: types.ProjectSpec{
			Startup: &types.ProjectStartup{
				Install: "npm install",
				Start:   "npm start",
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)

	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) {
			s.Equal("npm install", p.StartupInstall)
			s.Equal("npm start", p.StartupStart)
			return p, nil
		})

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// TestApply_UnifiedScriptField: startup.script field is preferred over install/start.
func (s *ApplyProjectSuite) TestApply_UnifiedScriptField() {
	req := types.ProjectApplyRequest{
		Name: "unified-script-project",
		Spec: types.ProjectSpec{
			Startup: &types.ProjectStartup{
				Script: "#!/bin/bash\nnpm install\nnpm start",
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)

	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) {
			// When Script is used, legacy fields should be cleared
			s.Equal("", p.StartupInstall)
			s.Equal("", p.StartupStart)
			s.True(p.StartupScriptFromYAML)
			return p, nil
		})

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// TestApply_AutoStartBacklogTasks: auto_start_backlog_tasks is mapped from spec.
func (s *ApplyProjectSuite) TestApply_AutoStartBacklogTasks() {
	req := types.ProjectApplyRequest{
		Name: "autostart-project",
		Spec: types.ProjectSpec{
			AutoStartBacklogTasks: true,
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)

	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) {
			s.True(p.AutoStartBacklogTasks)
			return p, nil
		})

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// ---------------------------------------------------------------------------
// Kanban WIP limits
// ---------------------------------------------------------------------------

// TestApply_KanbanWIPLimitsMapped: kanban block is translated into project metadata.
func (s *ApplyProjectSuite) TestApply_KanbanWIPLimitsMapped() {
	req := types.ProjectApplyRequest{
		Name: "kanban-project",
		Spec: types.ProjectSpec{
			Kanban: &types.ProjectKanban{
				WIPLimits: &types.ProjectWIPLimits{
					Planning:       5,
					Implementation: 3,
					Review:         2,
				},
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)

	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) {
			s.Require().NotNil(p.Metadata.BoardSettings)
			s.Equal(5, p.Metadata.BoardSettings.WIPLimits.Planning)
			s.Equal(3, p.Metadata.BoardSettings.WIPLimits.Implementation)
			s.Equal(2, p.Metadata.BoardSettings.WIPLimits.Review)
			return p, nil
		})

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// ---------------------------------------------------------------------------
// Task seeding
// ---------------------------------------------------------------------------

// TestApply_SeedsNewTasksOnly: when some tasks already exist, only the missing ones are created.
func (s *ApplyProjectSuite) TestApply_SeedsNewTasksOnly() {
	existing := &types.Project{ID: "proj-tasks-1", Name: "task-project", UserID: s.userID}
	req := types.ProjectApplyRequest{
		Name: "task-project",
		Spec: types.ProjectSpec{
			Tasks: []types.ProjectTaskSpec{
				{Title: "Already exists"},
				{Title: "New task", Description: "brand new"},
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{existing}, nil)
	s.store.EXPECT().GetProject(gomock.Any(), existing.ID).Return(existing, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).Return(nil)
	s.store.EXPECT().
		ListSpecTasks(gomock.Any(), &types.SpecTaskFilters{ProjectID: "proj-tasks-1"}).
		Return([]*types.SpecTask{{Name: "Already exists"}}, nil)

	// Only the new task should be created — exactly once.
	s.store.EXPECT().
		CreateSpecTask(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, t *types.SpecTask) error {
			s.Equal("New task", t.Name)
			s.Equal("brand new", t.Description)
			s.Equal(types.TaskStatusBacklog, t.Status)
			s.Equal("proj-tasks-1", t.ProjectID)
			s.Equal(s.userID, t.UserID)
			return nil
		})

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// TestApply_TaskIdempotency_NoDuplicates: all tasks already exist — CreateSpecTask must not be called.
func (s *ApplyProjectSuite) TestApply_TaskIdempotency_NoDuplicates() {
	existing := &types.Project{ID: "proj-tasks-2", Name: "task-project", UserID: s.userID}
	req := types.ProjectApplyRequest{
		Name: "task-project",
		Spec: types.ProjectSpec{
			Tasks: []types.ProjectTaskSpec{
				{Title: "Task A"},
				{Title: "Task B"},
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{existing}, nil)
	s.store.EXPECT().GetProject(gomock.Any(), existing.ID).Return(existing, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).Return(nil)
	s.store.EXPECT().
		ListSpecTasks(gomock.Any(), gomock.Any()).
		Return([]*types.SpecTask{{Name: "Task A"}, {Name: "Task B"}}, nil)
	// CreateSpecTask must NOT be called — gomock fails the test if it is.

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
	s.NotNil(resp)
}

// ---------------------------------------------------------------------------
// Repository handling
// ---------------------------------------------------------------------------

// TestApply_RepoCreatedWhenNotFound: repository URL is not in the DB → create it, then attach.
func (s *ApplyProjectSuite) TestApply_RepoCreatedWhenNotFound() {
	req := types.ProjectApplyRequest{
		Name: "repo-project",
		Spec: types.ProjectSpec{
			Repository: &types.ProjectRepositorySpec{
				URL:           "https://github.com/org/my-repo",
				DefaultBranch: "main",
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)
	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) { return p, nil })

	s.store.EXPECT().
		GetGitRepositoryByExternalURL(gomock.Any(), "", "https://github.com/org/my-repo").
		Return(nil, store.ErrNotFound)

	s.server.gitRepositoryService = &applyProjectGitRepositoryService{
		createRepository: func(_ context.Context, request *types.GitRepositoryCreateRequest) (*types.GitRepository, error) {
			s.Equal("my-repo", request.Name)
			s.Equal("https://github.com/org/my-repo", request.ExternalURL)
			s.Equal(types.ExternalRepositoryTypeGitHub, request.ExternalType)
			s.Equal("main", request.DefaultBranch)
			s.True(request.IsExternal)
			return &types.GitRepository{
				ID:            "repo-cloned-123",
				Name:          request.Name,
				ExternalURL:   request.ExternalURL,
				ExternalType:  request.ExternalType,
				CloneURL:      "http://helix.test/git/repo-cloned-123",
				LocalPath:     "/tmp/git-repositories/repo-cloned-123",
				DefaultBranch: request.DefaultBranch,
			}, nil
		},
	}

	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), "repo-cloned-123").Return(nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), gomock.Any(), "repo-cloned-123").Return(nil)

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
	s.True(resp.Created)
}

func (s *ApplyProjectSuite) TestExternalRepositoryTypeForURL() {
	tests := []struct {
		url      string
		expected types.ExternalRepositoryType
	}{
		{url: "https://github.com/org/repo", expected: types.ExternalRepositoryTypeGitHub},
		{url: "ssh://git@gitlab.com/org/repo.git", expected: types.ExternalRepositoryTypeGitLab},
		{url: "https://bitbucket.org/org/repo", expected: types.ExternalRepositoryTypeBitbucket},
		{url: "https://dev.azure.com/org/project/_git/repo", expected: types.ExternalRepositoryTypeADO},
		{url: "https://org.visualstudio.com/project/_git/repo", expected: types.ExternalRepositoryTypeADO},
		{url: "https://github.com.example.org/org/repo", expected: ""},
	}

	for _, tt := range tests {
		s.Run(tt.url, func() {
			s.Equal(tt.expected, externalRepositoryTypeForURL(tt.url))
		})
	}
}

func (s *ApplyProjectSuite) TestApply_ExistingIncompleteRepoIsRepaired() {
	existingRepo := &types.GitRepository{
		ID:           "repo-incomplete-123",
		OwnerID:      s.userID,
		ExternalURL:  "https://github.com/org/my-repo",
		CloneURL:     "https://github.com/org/my-repo",
		IsExternal:   true,
		LocalPath:    "",
		ExternalType: "",
	}
	req := types.ProjectApplyRequest{
		Name: "repo-project",
		Spec: types.ProjectSpec{
			Repository: &types.ProjectRepositorySpec{URL: existingRepo.ExternalURL},
		},
	}

	s.store.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{}, nil)
	s.store.EXPECT().CreateProject(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, project *types.Project) (*types.Project, error) { return project, nil },
	)
	s.store.EXPECT().GetGitRepositoryByExternalURL(gomock.Any(), "", existingRepo.ExternalURL).Return(existingRepo, nil)

	repairedRepo := *existingRepo
	repairedRepo.LocalPath = "/tmp/git-repositories/repo-incomplete-123"
	repairedRepo.CloneURL = "http://helix.test/git/repo-incomplete-123"
	s.server.gitRepositoryService = &applyProjectGitRepositoryService{
		getRepository: func(_ context.Context, repoID string) (*types.GitRepository, error) {
			s.Equal(existingRepo.ID, repoID)
			return &repairedRepo, nil
		},
		updateRepository: func(_ context.Context, repoID string, request *types.GitRepositoryUpdateRequest, _ string) (*types.GitRepository, error) {
			s.Equal(existingRepo.ID, repoID)
			s.Equal(types.ExternalRepositoryTypeGitHub, request.ExternalType)
			repairedRepo.ExternalType = request.ExternalType
			return &repairedRepo, nil
		},
	}

	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), existingRepo.ID).Return(nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), gomock.Any(), existingRepo.ID).Return(nil)

	resp, httpErr := s.server.applyProject(httptest.NewRecorder(), s.applyRequest(req))
	s.Nil(httpErr)
	s.True(resp.Created)
}

// TestApply_RepoAttachedWhenAlreadyExists: repository URL already registered → attach without creating.
func (s *ApplyProjectSuite) TestApply_RepoAttachedWhenAlreadyExists() {
	existingRepo := &types.GitRepository{
		ID:          "repo-already-123",
		OwnerID:     s.userID,
		ExternalURL: "https://github.com/org/my-repo",
		CloneURL:    "http://helix.test/git/repo-already-123",
		LocalPath:   "/tmp/git-repositories/repo-already-123",
	}
	req := types.ProjectApplyRequest{
		Name: "repo-project",
		Spec: types.ProjectSpec{
			Repository: &types.ProjectRepositorySpec{URL: "https://github.com/org/my-repo"},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)
	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) { return p, nil })

	// Repo found — CreateGitRepository must NOT be called.
	s.store.EXPECT().
		GetGitRepositoryByExternalURL(gomock.Any(), "", "https://github.com/org/my-repo").
		Return(existingRepo, nil)

	s.store.EXPECT().
		AttachRepositoryToProject(gomock.Any(), gomock.Any(), "repo-already-123").
		Return(nil)
	s.store.EXPECT().
		SetProjectPrimaryRepository(gomock.Any(), gomock.Any(), "repo-already-123").
		Return(nil)

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// TestApply_MultiRepo_PrimarySetCorrectly: in a multi-repo spec only the primary repo triggers
// SetProjectPrimaryRepository.
func (s *ApplyProjectSuite) TestApply_MultiRepo_PrimarySetCorrectly() {
	req := types.ProjectApplyRequest{
		Name: "multi-repo-project",
		Spec: types.ProjectSpec{
			Repositories: []types.ProjectRepositorySpec{
				{URL: "https://github.com/org/frontend", Primary: true},
				{URL: "https://github.com/org/backend"},
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), gomock.Any()).
		Return([]*types.Project{}, nil)
	s.store.EXPECT().
		CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) { return p, nil })

	frontendRepo := &types.GitRepository{
		ID:          "repo-frontend",
		OwnerID:     s.userID,
		ExternalURL: "https://github.com/org/frontend",
		CloneURL:    "http://helix.test/git/repo-frontend",
		LocalPath:   "/tmp/git-repositories/repo-frontend",
	}
	backendRepo := &types.GitRepository{
		ID:          "repo-backend",
		OwnerID:     s.userID,
		ExternalURL: "https://github.com/org/backend",
		CloneURL:    "http://helix.test/git/repo-backend",
		LocalPath:   "/tmp/git-repositories/repo-backend",
	}

	s.store.EXPECT().
		GetGitRepositoryByExternalURL(gomock.Any(), "", "https://github.com/org/frontend").
		Return(frontendRepo, nil)
	s.store.EXPECT().
		AttachRepositoryToProject(gomock.Any(), gomock.Any(), "repo-frontend").Return(nil)
	// Frontend is primary → SetProjectPrimaryRepository called with its ID.
	s.store.EXPECT().
		SetProjectPrimaryRepository(gomock.Any(), gomock.Any(), "repo-frontend").Return(nil)

	s.store.EXPECT().
		GetGitRepositoryByExternalURL(gomock.Any(), "", "https://github.com/org/backend").
		Return(backendRepo, nil)
	s.store.EXPECT().
		AttachRepositoryToProject(gomock.Any(), gomock.Any(), "repo-backend").Return(nil)
	// Backend is NOT primary → SetProjectPrimaryRepository must NOT be called for it.

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// TestApply_NewAgentAppIsCodingAgent: the agent app apply provisions must be
// classified as a coding agent. Stamping org_agent here made every project
// created through the public apply endpoint (the CLI) unable to run a spec
// task: createTaskFromPrompt, listProjectSpecTaskAgents and updateProject all
// reject anything that isn't coding_agent, so the project was a dead end.
func (s *ApplyProjectSuite) TestApply_NewAgentAppIsCodingAgent() {
	existingProject := &types.Project{
		ID:     "proj-new-agent",
		Name:   "cli-project",
		UserID: s.userID,
	}
	req := types.ProjectApplyRequest{
		Name: existingProject.Name,
		Spec: types.ProjectSpec{
			Agent: &types.ProjectAgentSpec{
				Name:    "cli-agent",
				Runtime: "claude_code",
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), &store.ListProjectsQuery{UserID: s.userID}).
		Return([]*types.Project{existingProject}, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).Return(nil).Times(3)

	var created *types.App
	s.store.EXPECT().
		CreateApp(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, app *types.App) (*types.App, error) {
			created = app
			return app, nil
		})

	resp, httpErr := s.server.applyProject(httptest.NewRecorder(), s.applyRequest(req))
	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.Require().NotNil(created)
	// Empty means "let the store classify it" — DefaultAgentType is
	// zed_external here, so setAgentKindDefault lands on coding_agent.
	s.NotEqual(types.AgentKindOrg, created.AgentKind)
	s.Equal(types.AgentTypeZedExternal, created.Config.Helix.DefaultAgentType)
}

// ---------------------------------------------------------------------------
// Validation errors
// ---------------------------------------------------------------------------

// TestApply_PreservesExistingAgentSkills: re-applying an agent spec must not
// wipe MCPs / APIs / Zapier / system prompt that operators configured via the
// Skills UI. Org-bot activation calls ApplyProject on every restart — without
// this preserve, user-added MCPs (e.g. macroplane) vanish after restart.
func (s *ApplyProjectSuite) TestApply_PreservesExistingAgentSkills() {
	const appID = "app-with-skills"
	existingProject := &types.Project{
		ID:                "proj-skills-1",
		Name:              "Macroplane Engineer @ unmanned-org",
		UserID:            s.userID,
		DefaultHelixAppID: appID,
	}
	existingApp := &types.App{
		ID:    appID,
		Owner: s.userID,
		Config: types.AppConfig{
			Helix: types.AppHelixConfig{
				Name: "b-mason",
				Assistants: []types.AssistantConfig{{
					Name:         "b-mason",
					SystemPrompt: "you are the macroplane eng",
					MCPs: []types.AssistantMCP{
						{
							Name: "helix",
							URL:  "http://localhost:8080/api/v1/mcp/helix-org/org/workers/b-mason/mcp",
							Headers: map[string]string{
								"Authorization": "Bearer old-helix",
							},
						},
						{
							Name: "macroplane",
							URL:  "https://macroplane.com/mcp",
							Headers: map[string]string{
								"Authorization": "Bearer ark_test",
							},
						},
					},
					APIs: []types.AssistantAPI{{
						Name: "custom-api",
						URL:  "https://example.com/api",
					}},
					Browser:   types.AssistantBrowser{Enabled: true},
					WebSearch: types.AssistantWebSearch{Enabled: true, MaxResults: 5},
				}},
				ExternalAgentEnabled: true,
				ExternalAgentConfig: &types.ExternalAgentConfig{
					Resolution:  "1920x1080",
					DesktopType: "gnome",
				},
			},
		},
	}

	req := types.ProjectApplyRequest{
		Name: existingProject.Name,
		Spec: types.ProjectSpec{
			Description: "role content",
			Agent: &types.ProjectAgentSpec{
				Name:        "b-mason",
				Runtime:     "codex_cli",
				Model:       "gpt-5.6-sol",
				Credentials: "subscription",
				// Tools intentionally nil — org Ensure path does not set them.
			},
		},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), &store.ListProjectsQuery{UserID: s.userID}).
		Return([]*types.Project{existingProject}, nil)
	s.store.EXPECT().
		UpdateProject(gomock.Any(), gomock.Any()).
		Return(nil).
		Times(2)
	s.store.EXPECT().
		GetApp(gomock.Any(), appID).
		Return(existingApp, nil)

	var updated *types.App
	s.store.EXPECT().
		UpdateApp(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, app *types.App) (*types.App, error) {
			updated = app
			return app, nil
		})

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.Equal(appID, resp.AgentAppID)
	s.Require().NotNil(updated)
	s.Require().Len(updated.Config.Helix.Assistants, 1)

	asst := updated.Config.Helix.Assistants[0]
	s.Equal("gpt-5.6-sol", asst.Model)
	s.Equal(types.CodeAgentRuntimeCodexCLI, asst.CodeAgentRuntime)
	s.Equal(types.CodeAgentCredentialTypeSubscription, asst.CodeAgentCredentialType)
	s.Equal("you are the macroplane eng", asst.SystemPrompt)
	s.Require().Len(asst.MCPs, 2)
	s.Equal("helix", asst.MCPs[0].Name)
	s.Equal("macroplane", asst.MCPs[1].Name)
	s.Equal("https://macroplane.com/mcp", asst.MCPs[1].URL)
	s.Equal("Bearer ark_test", asst.MCPs[1].Headers["Authorization"])
	s.Require().Len(asst.APIs, 1)
	s.Equal("custom-api", asst.APIs[0].Name)
	s.True(asst.Browser.Enabled)
	s.True(asst.WebSearch.Enabled)
	s.Equal(5, asst.WebSearch.MaxResults)
	// Display settings preserved when apply did not specify Display.
	s.Require().NotNil(updated.Config.Helix.ExternalAgentConfig)
	s.Equal("1920x1080", updated.Config.Helix.ExternalAgentConfig.Resolution)
}

func (s *ApplyProjectSuite) TestApply_LinkedAgentPreservesCanonicalConfig() {
	const appID = "app-linked"
	existingProject := &types.Project{
		ID:     "proj-linked",
		Name:   "linked-project",
		UserID: s.userID,
	}
	existingApp := &types.App{
		ID:        appID,
		Owner:     s.userID,
		AgentKind: types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Name:                 "Canonical",
			DefaultAgentType:     types.AgentTypeZedExternal,
			ExternalAgentEnabled: true,
			ExternalAgentConfig: &types.ExternalAgentConfig{
				Resolution:  "2560x1440",
				DesktopType: "sway",
			},
			Assistants: []types.AssistantConfig{{
				Name:                    "Canonical",
				SystemPrompt:            "canonical instructions",
				CodeAgentRuntime:        types.CodeAgentRuntimeCodexCLI,
				CodeAgentCredentialType: types.CodeAgentCredentialTypeSubscription,
				GenerationModelProvider: "openai",
				GenerationModel:         "gpt-5.6-sol",
				MCPs:                    []types.AssistantMCP{{Name: "custom", URL: "https://example.com/mcp"}},
			}},
		}},
	}
	before, err := json.Marshal(existingApp.Config)
	s.Require().NoError(err)

	req := types.ProjectApplyRequest{
		Name:       existingProject.Name,
		AgentAppID: appID,
		Spec: types.ProjectSpec{Agent: &types.ProjectAgentSpec{
			Name:        "ignored",
			Runtime:     "zed_agent",
			Provider:    "anthropic",
			Model:       "claude-sonnet-4",
			Credentials: "api_key",
		}},
	}

	s.store.EXPECT().
		ListProjects(gomock.Any(), &store.ListProjectsQuery{UserID: s.userID}).
		Return([]*types.Project{existingProject}, nil)
	s.store.EXPECT().
		UpdateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, project *types.Project) error {
			if project.DefaultHelixAppID != "" {
				s.Equal(appID, project.DefaultHelixAppID)
			}
			return nil
		}).Times(3)
	s.store.EXPECT().GetApp(gomock.Any(), appID).Return(existingApp, nil)
	// No UpdateApp: linking an app to a project must not rewrite the app —
	// neither its config nor its kind. Reclassifying a caller's coding agent to
	// org_agent here would silently drop it out of every coding-agent surface
	// with no way back. gomock fails the test if UpdateApp is called.

	resp, httpErr := s.server.applyProject(httptest.NewRecorder(), s.applyRequest(req))

	s.Nil(httpErr)
	s.Require().NotNil(resp)
	s.Equal(appID, resp.AgentAppID)
	s.Equal(types.AgentKindCoding, existingApp.AgentKind)
	after, err := json.Marshal(existingApp.Config)
	s.Require().NoError(err)
	s.Equal(string(before), string(after))
}

// TestApply_ToolsFromSpecOverrideSkills: when the apply YAML sets tools.*,
// those values win over previously-stored Browser/WebSearch/Calculator.
func (s *ApplyProjectSuite) TestApply_ToolsFromSpecOverrideSkills() {
	const appID = "app-tools-override"
	existingProject := &types.Project{
		ID:                "proj-tools-1",
		Name:              "tools-project",
		UserID:            s.userID,
		DefaultHelixAppID: appID,
	}
	existingApp := &types.App{
		ID:    appID,
		Owner: s.userID,
		Config: types.AppConfig{
			Helix: types.AppHelixConfig{
				Assistants: []types.AssistantConfig{{
					Name:      "agent",
					Browser:   types.AssistantBrowser{Enabled: true},
					WebSearch: types.AssistantWebSearch{Enabled: true, MaxResults: 9},
					MCPs:      []types.AssistantMCP{{Name: "keep-me", URL: "https://keep.example/mcp"}},
				}},
			},
		},
	}

	req := types.ProjectApplyRequest{
		Name: existingProject.Name,
		Spec: types.ProjectSpec{
			Agent: &types.ProjectAgentSpec{
				Name: "agent",
				Tools: &types.ProjectAgentTools{
					WebSearch:  false,
					Browser:    false,
					Calculator: true,
				},
			},
		},
	}

	s.store.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{existingProject}, nil)
	s.store.EXPECT().UpdateProject(gomock.Any(), gomock.Any()).Return(nil).Times(2)
	s.store.EXPECT().GetApp(gomock.Any(), appID).Return(existingApp, nil)

	var updated *types.App
	s.store.EXPECT().UpdateApp(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, app *types.App) (*types.App, error) {
			updated = app
			return app, nil
		})

	_, httpErr := s.server.applyProject(httptest.NewRecorder(), s.applyRequest(req))
	s.Nil(httpErr)
	s.Require().NotNil(updated)
	asst := updated.Config.Helix.Assistants[0]
	s.False(asst.Browser.Enabled)
	s.False(asst.WebSearch.Enabled)
	s.True(asst.Calculator.Enabled)
	// MCPs still preserved.
	s.Require().Len(asst.MCPs, 1)
	s.Equal("keep-me", asst.MCPs[0].Name)
}

// TestApply_MissingName: name is required.
func (s *ApplyProjectSuite) TestApply_MissingName() {
	req := types.ProjectApplyRequest{
		Name: "",
		Spec: types.ProjectSpec{Description: "nameless"},
	}

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(resp)
	s.NotNil(httpErr)
	// No store calls expected — gomock will fail if any are made.
}

// TestApply_ValidationError_BothRepositoryFields: cannot set both singular and plural forms.
func (s *ApplyProjectSuite) TestApply_ValidationError_BothRepositoryFields() {
	req := types.ProjectApplyRequest{
		Name: "bad-spec",
		Spec: types.ProjectSpec{
			Repository:   &types.ProjectRepositorySpec{URL: "https://github.com/org/a"},
			Repositories: []types.ProjectRepositorySpec{{URL: "https://github.com/org/b"}},
		},
	}

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(resp)
	s.NotNil(httpErr)
}

// TestApply_ValidationError_NoPrimaryInMultiRepo: multi-repo without a primary designator.
func (s *ApplyProjectSuite) TestApply_ValidationError_NoPrimaryInMultiRepo() {
	req := types.ProjectApplyRequest{
		Name: "bad-repos",
		Spec: types.ProjectSpec{
			Repositories: []types.ProjectRepositorySpec{
				{URL: "https://github.com/org/a"},
				{URL: "https://github.com/org/b"},
			},
		},
	}

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(resp)
	s.NotNil(httpErr)
}

// TestApply_RejectsUpdateOfOrgProjectWithoutAccess: a same-org project matched
// by name is only updated when the caller may update that project.
func (s *ApplyProjectSuite) TestApply_RejectsUpdateOfOrgProjectWithoutAccess() {
	existing := &types.Project{
		ID:             "proj-other",
		Name:           "shared-name",
		UserID:         "someone-else",
		OrganizationID: "org-1",
	}
	req := types.ProjectApplyRequest{
		Name:           "shared-name",
		OrganizationID: "org-1",
		Spec:           types.ProjectSpec{Description: "overwritten"},
	}

	s.store.EXPECT().
		GetOrganizationMembership(gomock.Any(), gomock.Any()).
		Return(&types.OrganizationMembership{
			OrganizationID: "org-1",
			UserID:         s.userID,
			Role:           types.OrganizationRoleMember,
		}, nil).
		AnyTimes()
	s.store.EXPECT().GetOrganization(gomock.Any(), gomock.Any()).
		Return(&types.Organization{ID: "org-1", Name: "org-1"}, nil).AnyTimes()
	s.store.EXPECT().
		ListProjects(gomock.Any(), &store.ListProjectsQuery{OrganizationID: "org-1"}).
		Return([]*types.Project{existing}, nil)
	s.store.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	s.store.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	// UpdateProject must NOT be called.

	rec := httptest.NewRecorder()
	resp, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(resp)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusForbidden, httpErr.StatusCode)
}

// TestApply_CreatesOwnRepoWhenURLBelongsToAnotherUser: a repository row for the
// URL owned by someone else is never attached; the caller gets their own row.
func (s *ApplyProjectSuite) TestApply_CreatesOwnRepoWhenURLBelongsToAnotherUser() {
	otherRepo := &types.GitRepository{
		ID:          "repo-other",
		OwnerID:     "someone-else",
		IsExternal:  true,
		ExternalURL: "https://github.com/org/shared",
	}
	req := types.ProjectApplyRequest{
		Name: "repo-project",
		Spec: types.ProjectSpec{
			Repository: &types.ProjectRepositorySpec{URL: "https://github.com/org/shared"},
		},
	}

	s.store.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{}, nil)
	s.store.EXPECT().
		GetGitRepositoryByExternalURL(gomock.Any(), "", "https://github.com/org/shared").
		Return(otherRepo, nil)
	s.store.EXPECT().
		ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OwnerID: s.userID}).
		Return([]*types.GitRepository{otherRepo}, nil)
	s.store.EXPECT().CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) { return p, nil })
	s.server.gitRepositoryService = &applyProjectGitRepositoryService{
		createRepository: func(_ context.Context, request *types.GitRepositoryCreateRequest) (*types.GitRepository, error) {
			s.Equal(s.userID, request.OwnerID)
			return &types.GitRepository{
				ID:          "repo-mine",
				OwnerID:     s.userID,
				ExternalURL: request.ExternalURL,
				CloneURL:    "http://helix.test/git/repo-mine",
				LocalPath:   "/tmp/git-repositories/repo-mine",
			}, nil
		},
	}
	// The other user's repo-other must NOT be attached.
	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), "repo-mine").Return(nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), gomock.Any(), "repo-mine").Return(nil)

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// TestApply_ReusesOwnRepoWhenFirstURLMatchBelongsToAnotherUser: once the caller
// has their own row for the URL, later applies reuse it instead of creating
// another.
func (s *ApplyProjectSuite) TestApply_ReusesOwnRepoWhenFirstURLMatchBelongsToAnotherUser() {
	otherRepo := &types.GitRepository{ID: "repo-other", OwnerID: "someone-else", IsExternal: true, ExternalURL: "https://github.com/org/shared"}
	mine := &types.GitRepository{
		ID: "repo-mine", OwnerID: s.userID, IsExternal: true, ExternalURL: "https://github.com/org/shared",
		CloneURL: "http://helix.test/git/repo-mine", LocalPath: "/tmp/git-repositories/repo-mine",
	}
	req := types.ProjectApplyRequest{
		Name: "repo-project",
		Spec: types.ProjectSpec{Repository: &types.ProjectRepositorySpec{URL: "https://github.com/org/shared"}},
	}

	s.store.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{}, nil)
	s.store.EXPECT().GetGitRepositoryByExternalURL(gomock.Any(), "", "https://github.com/org/shared").Return(otherRepo, nil)
	s.store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return([]*types.GitRepository{mine}, nil)
	s.store.EXPECT().CreateProject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *types.Project) (*types.Project, error) { return p, nil })
	s.store.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), "repo-mine").Return(nil)
	s.store.EXPECT().SetProjectPrimaryRepository(gomock.Any(), gomock.Any(), "repo-mine").Return(nil)

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Nil(httpErr)
}

// TestApply_RejectedRepoLeavesNoProject: a repository rejected during
// resolution fails the request before any project is created.
func (s *ApplyProjectSuite) TestApply_RejectedRepoLeavesNoProject() {
	req := types.ProjectApplyRequest{
		Name: "repo-project",
		Spec: types.ProjectSpec{Repository: &types.ProjectRepositorySpec{URL: "http://127.0.0.1/org/repo"}},
	}
	s.store.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return([]*types.Project{}, nil)
	s.store.EXPECT().GetGitRepositoryByExternalURL(gomock.Any(), "", "http://127.0.0.1/org/repo").Return(nil, store.ErrNotFound)
	s.server.gitRepositoryService = &applyProjectGitRepositoryService{}
	// CreateProject / UpdateProject must NOT be called.

	rec := httptest.NewRecorder()
	_, httpErr := s.server.applyProject(rec, s.applyRequest(req))
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusBadRequest, httpErr.StatusCode)
}
