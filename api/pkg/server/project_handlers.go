package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/agent/optimus"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// exploratorySessionStartTimeout bounds the detached context used to launch an
// exploratory ("Project Desktop") session's desktop container off the request
// path. Container provisioning is normally a few seconds but can be slower on a
// cold sandbox; the timeout is generous so a legitimately slow boot is not cut
// short, while still guaranteeing the goroutine's context is eventually freed.
const exploratorySessionStartTimeout = 10 * time.Minute

// listProjects godoc
// @Summary List projects
// @Description Get all projects for the current user
// @Tags Projects
// @Accept json
// @Produce json
// @Param organization_id query string false "Organization ID"
// @Success 200 {array} types.Project
// @Failure 401 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects [get]
func (s *HelixAPIServer) listProjects(_ http.ResponseWriter, r *http.Request) ([]*types.Project, *system.HTTPError) {
	user := getRequestUser(r)

	orgID := r.URL.Query().Get("organization_id")
	if orgID == "" && user.TokenType == types.TokenTypeAPIKey {
		orgID = user.OrganizationID
	}

	if orgID != "" {
		return s.listOrganizationProjects(r.Context(), user, orgID)
	}

	projects, err := s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{
		UserID:       user.ID,
		IncludeStats: true,
	})
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Msg("failed to list projects")
		return nil, system.NewHTTPError500(err.Error())
	}

	if user.ProjectID != "" {
		scoped := projects[:0]
		for _, project := range projects {
			if project.ID == user.ProjectID {
				scoped = append(scoped, project)
			}
		}
		projects = scoped
	}

	s.populateActiveAgentSessions(projects)
	s.populateProjectOwners(r.Context(), projects)

	return projects, nil
}

func projectSidebarSummaries(projects []*types.Project) []*types.ProjectSidebarSummary {
	summaries := make([]*types.ProjectSidebarSummary, 0, len(projects))
	for _, project := range projects {
		summaries = append(summaries, &types.ProjectSidebarSummary{
			ID:                     project.ID,
			Name:                   project.Name,
			Description:            project.Description,
			GitHubRepoURL:          project.GitHubRepoURL,
			DefaultBranch:          project.DefaultBranch,
			DefaultRepoID:          project.DefaultRepoID,
			DefaultHelixAppID:      project.DefaultHelixAppID,
			CreatedAt:              project.CreatedAt,
			UpdatedAt:              project.UpdatedAt,
			LastActivityAt:         project.LastActivityAt,
			HasMatchingSidebarWork: project.HasMatchingSidebarWork,
		})
	}
	return summaries
}

// populateActiveAgentSessions gets active agent sessions from memory for each project and adds it to the project stats
func (s *HelixAPIServer) populateActiveAgentSessions(projects []*types.Project) {
	desktopSessions := s.externalAgentExecutor.ListSessions()
	for _, project := range projects {
		for _, session := range desktopSessions {
			if session.ProjectID == project.ID {
				project.Stats.ActiveAgentSessions++
			}
		}
	}
}

func (s *HelixAPIServer) listOrganizationProjects(ctx context.Context, user *types.User, orgRef string) ([]*types.Project, *system.HTTPError) {
	org, err := s.lookupOrg(ctx, orgRef)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404(err.Error())
		}
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to lookup org: %s", err))
	}

	orgMembership, err := s.authorizeOrgMember(ctx, user, org.ID)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	projects, err := s.visibleOrganizationProjects(ctx, user, org.ID, orgMembership, types.ActionGet, true)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	s.populateProjectOwners(ctx, projects)
	return projects, nil
}

// listProjectSidebarSummaries godoc
// @Summary List compact project summaries for the chat sidebar
// @Description Returns every project visible to the caller with optional active or archived work matching for one organization member
// @Tags Projects
// @Accept json
// @Produce json
// @Param organization_id query string true "Organization ID"
// @Param filter_work query bool false "Populate whether each project has work matching the filters"
// @Param owner_id query string false "Match work assigned to or owned by this organization member"
// @Param archived query bool false "Match archived work instead of active work"
// @Success 200 {array} types.ProjectSidebarSummary
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/sidebar-summary [get]
func (s *HelixAPIServer) listProjectSidebarSummaries(_ http.ResponseWriter, r *http.Request) ([]*types.ProjectSidebarSummary, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	orgRef := r.URL.Query().Get("organization_id")
	if orgRef == "" && user.TokenType == types.TokenTypeAPIKey {
		orgRef = user.OrganizationID
	}
	if orgRef == "" {
		return nil, system.NewHTTPError400("organization_id is required")
	}

	org, err := s.lookupOrg(ctx, orgRef)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("organization not found")
		}
		return nil, system.NewHTTPError500("failed to look up organization")
	}
	membership, err := s.authorizeOrgMember(ctx, user, org.ID)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	ownerID := r.URL.Query().Get("owner_id")
	if ownerID != "" && ownerID != user.ID {
		if _, err := s.Store.GetOrganizationMembership(ctx, &store.GetOrganizationMembershipQuery{
			OrganizationID: org.ID,
			UserID:         ownerID,
		}); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, system.NewHTTPError404("owner is not a member of this organization")
			}
			return nil, system.NewHTTPError500(err.Error())
		}
	}
	specTaskID := ""
	if user.TaskConfined {
		specTaskID = user.SpecTaskID
	}

	projects, err := s.visibleOrganizationProjectsWithQuery(ctx, user, membership, types.ActionGet, &store.ListProjectsQuery{
		OrganizationID:    org.ID,
		SidebarSummary:    true,
		FilterSidebarWork: r.URL.Query().Get("filter_work") == "true",
		SidebarOwnerID:    ownerID,
		SidebarSpecTaskID: specTaskID,
		SidebarArchived:   r.URL.Query().Get("archived") == "true",
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	return projectSidebarSummaries(projects), nil
}

// visibleOrganizationProjects returns the org's projects the user may act on:
// all of them for an org owner, otherwise only those authorizeUserToProject
// allows for the action. A project-scoped credential (a sandbox's session key)
// is confined to its own project on both branches, as authorizeUserToProject
// would confine it. The same set bounds what the user may see of other
// members' work (sessions, spec tasks), so every cross-member listing goes
// through here.
func (s *HelixAPIServer) visibleOrganizationProjects(
	ctx context.Context,
	user *types.User,
	orgID string,
	orgMembership *types.OrganizationMembership,
	action types.Action,
	includeStats bool,
) ([]*types.Project, error) {
	return s.visibleOrganizationProjectsWithQuery(ctx, user, orgMembership, action, &store.ListProjectsQuery{
		OrganizationID: orgID,
		IncludeStats:   includeStats,
	})
}

func (s *HelixAPIServer) visibleOrganizationProjectsWithQuery(
	ctx context.Context,
	user *types.User,
	orgMembership *types.OrganizationMembership,
	action types.Action,
	query *store.ListProjectsQuery,
) ([]*types.Project, error) {
	projects, err := s.Store.ListProjects(ctx, query)
	if err != nil {
		return nil, err
	}

	var authorizedProjects []*types.Project
	for _, project := range projects {
		if orgMembership.Role == types.OrganizationRoleOwner {
			if err := enforceKeyProjectScope(user, project.ID); err != nil {
				continue
			}
		} else if err := s.authorizeUserToProject(ctx, user, project, action); err != nil {
			continue
		}
		authorizedProjects = append(authorizedProjects, project)
	}
	return authorizedProjects, nil
}

func (s *HelixAPIServer) populateProjectOwners(ctx context.Context, projects []*types.Project) {
	ownersByID := make(map[string]*types.User)
	for _, project := range projects {
		if project == nil || project.UserID == "" {
			continue
		}
		owner, ok := ownersByID[project.UserID]
		if !ok {
			var err error
			owner, err = s.Store.GetUser(ctx, &store.GetUserQuery{ID: project.UserID})
			if err != nil {
				log.Warn().Err(err).Str("user_id", project.UserID).Str("project_id", project.ID).Msg("failed to populate project owner")
				continue
			}
			ownersByID[project.UserID] = owner
		}
		if owner != nil {
			project.User = *owner
		}
	}
}

// dockerCacheStatus builds the API view of a project's golden cache from the
// golden_builds table, omitting sandboxes that no longer exist.
func (s *HelixAPIServer) dockerCacheStatus(ctx context.Context, projectID string) (*types.DockerCacheState, error) {
	builds, err := s.Store.ListGoldenBuilds(ctx, &store.ListGoldenBuildsQuery{ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("failed to list golden builds: %w", err)
	}
	if len(builds) == 0 {
		return nil, nil
	}
	sandboxes, err := s.Store.ListSandboxInstances(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list sandboxes: %w", err)
	}
	known := make(map[string]bool, len(sandboxes))
	for _, sb := range sandboxes {
		known[sb.ID] = true
	}
	state := &types.DockerCacheState{Sandboxes: make(map[string]*types.SandboxCacheState)}
	for _, b := range builds {
		if !known[b.SandboxID] {
			continue
		}
		b.MaxAttempts = types.GoldenBuildMaxAttempts
		state.Sandboxes[b.SandboxID] = b
	}
	return state, nil
}

// getProject godoc
// @Summary Get project
// @Description Get a project by ID
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} types.Project
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id} [get]
func (s *HelixAPIServer) getProject(_ http.ResponseWriter, r *http.Request) (*types.Project, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	canLaunchTasks := s.authorizeUserToProjectForTaskExecution(r.Context(), user, project.ID, types.ActionUpdate) == nil
	project.CanLaunchTasks = &canLaunchTasks
	project.ImplementationLimit, err = services.ProjectImplementationWIPLimit(r.Context(), s.Store, project)
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("resolve implementation WIP limit: %s", err))
	}

	cacheStatus, err := s.dockerCacheStatus(r.Context(), project.ID)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	project.Metadata.DockerCacheStatus = cacheStatus

	// helix-specs is local-authoritative. Read the startup script from Helix's
	// bare repository without consulting the external VCS.
	if project.DefaultRepoID != "" {
		primaryRepo, err := s.Store.GetGitRepository(r.Context(), project.DefaultRepoID)
		if err == nil && primaryRepo != nil {
			if primaryRepo.OrganizationID != project.OrganizationID {
				return nil, system.NewHTTPError404("repository not found")
			}
			if authErr := s.authorizeUserToRepository(r.Context(), user, primaryRepo, types.ActionGet); authErr != nil {
				if isOutsideTenant(authErr) {
					return nil, system.NewHTTPError404("repository not found")
				}
				return nil, system.NewHTTPError403("not authorized to access this repository")
			}
			if primaryRepo.LocalPath != "" {
				loadErr := s.gitRepositoryService.WithRepoLock(primaryRepo.ID, func() error {
					startupScript, loadErr := s.projectInternalRepoService.LoadStartupScriptFromHelixSpecs(primaryRepo.LocalPath)
					if loadErr != nil {
						return loadErr
					}
					project.StartupScript = startupScript
					return nil
				})
				if loadErr != nil {
					log.Warn().
						Err(loadErr).
						Str("project_id", projectID).
						Str("primary_repo_id", project.DefaultRepoID).
						Msg("failed to load startup script from helix-specs branch")
				}
			}
		}
	}

	// If no startup script was found in the git repo, use the database fallbacks.
	// Priority: 1) helix-specs/.helix/startup.sh (already loaded above)
	//           2) StartupScriptYAML (from YAML apply)
	//           3) Synthesize from StartupInstall/StartupStart (legacy)
	if project.StartupScript == "" {
		if project.StartupScriptYAML != "" {
			project.StartupScript = project.StartupScriptYAML
			project.StartupScriptFromYAML = true
		} else if project.StartupInstall != "" || project.StartupStart != "" {
			project.StartupScript = synthesizeStartupScript(project.StartupInstall, project.StartupStart)
			project.StartupScriptFromYAML = true
		}
	}

	s.populateProjectOwners(r.Context(), []*types.Project{project})

	return project, nil
}

// listProjectSpecTaskAgents godoc
// @Summary List external agents available for project spec tasks
// @Description Returns minimal agent options for starting a project spec task. Helix org-chart agents are excluded.
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {array} types.ProjectSpecTaskAgent
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/spec-task-agents [get]
func (s *HelixAPIServer) listProjectSpecTaskAgents(_ http.ResponseWriter, r *http.Request) ([]types.ProjectSpecTaskAgent, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	projectID := getID(r)

	project, err := s.Store.GetProject(ctx, projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}
	if err := s.authorizeUserToProject(ctx, user, project, types.ActionGet); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Reuse listOrganizationApps so this endpoint inherits the same access-grant
	// filtering the agent list elsewhere applies: non-owners only see apps they
	// are actually granted. Listing the org's apps directly would let any project
	// member enumerate — and then start a task on — agents they cannot access,
	// because createTaskFromPrompt authorizes the project but not the app id.
	apps, httpErr := s.listOrganizationApps(ctx, user, project.OrganizationID)
	if httpErr != nil {
		return nil, httpErr
	}

	agents := make([]types.ProjectSpecTaskAgent, 0, len(apps))
	for _, app := range apps {
		if !isSpecTaskSelectableAgent(app) {
			continue
		}
		name := app.Config.Helix.Name
		if name == "" && len(app.Config.Helix.Assistants) > 0 {
			name = app.Config.Helix.Assistants[0].Name
		}
		runtime := types.CodeAgentRuntimeZedAgent
		if len(app.Config.Helix.Assistants) > 0 && app.Config.Helix.Assistants[0].CodeAgentRuntime != "" {
			runtime = app.Config.Helix.Assistants[0].CodeAgentRuntime
		}
		agents = append(agents, types.ProjectSpecTaskAgent{
			ID:               app.ID,
			Name:             name,
			CodeAgentRuntime: runtime,
		})
	}
	sort.Slice(agents, func(i, j int) bool {
		return strings.ToLower(agents[i].Name) < strings.ToLower(agents[j].Name)
	})
	return agents, nil
}

// createProject godoc
// @Summary Create project
// @Description Create a new project
// @Tags Projects
// @Accept json
// @Produce json
// @Param request body types.ProjectCreateRequest true "Project creation request"
// @Success 200 {object} types.Project
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 409 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects [post]
func (s *HelixAPIServer) createProject(_ http.ResponseWriter, r *http.Request) (*types.Project, *system.HTTPError) {
	user := getRequestUser(r)
	if err := denyProjectMutationToConfinedKey(user); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	var req types.ProjectCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Error().
			Err(err).
			Msg("failed to decode project create request")
		return nil, system.NewHTTPError400("invalid request body")
	}

	// Validate required fields
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		return nil, system.NewHTTPError400("project name is required")
	}

	// Primary repository is REQUIRED - startup script lives in the code repo
	if req.DefaultRepoID == "" {
		return nil, system.NewHTTPError400("primary repository (default_repo_id) is required")
	}

	if !types.ValidSpecTaskSandboxRuntime(req.DefaultSandboxRuntime) {
		return nil, system.NewHTTPError400(fmt.Sprintf("invalid default sandbox runtime %q", req.DefaultSandboxRuntime))
	}
	if req.DefaultSandboxResourceOverrides != nil && !req.DefaultSandboxResourceOverrides.ValidPreset() {
		return nil, system.NewHTTPError400("invalid default sandbox resource preset")
	}

	if req.OrganizationID != "" {
		org, err := s.lookupOrg(r.Context(), req.OrganizationID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, system.NewHTTPError404(err.Error())
			}
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to lookup org: %s", err))
		}
		req.OrganizationID = org.ID

		_, err = s.authorizeOrgMember(r.Context(), user, req.OrganizationID)
		if err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
		if req.DefaultHelixAppID == "" {
			req.CodeAgentConfig, err = s.newProjectCodeAgentConfig(r.Context(), req.OrganizationID, req.CodeAgentConfig)
			if err != nil {
				return nil, system.NewHTTPError500(err.Error())
			}
		}
	}

	if req.CodeAgentConfig == nil && req.DefaultHelixAppID == "" {
		return nil, system.NewHTTPError400("code_agent_config is required; configure the organization Default Runtime")
	}

	var defaultApp *types.App
	var err error
	if req.DefaultHelixAppID != "" {
		defaultApp, err = s.Store.GetApp(r.Context(), req.DefaultHelixAppID)
		if err != nil {
			return nil, system.NewHTTPError500(err.Error())
		}
		if req.OrganizationID != "" && defaultApp.OrganizationID != "" && defaultApp.OrganizationID != req.OrganizationID {
			return nil, system.NewHTTPError400("default app must be in the same organization as the project")
		}
		if err := s.authorizeUserToApp(r.Context(), user, defaultApp, types.ActionGet); err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
		if defaultApp.AgentKind != types.AgentKindOrg {
			return nil, system.NewHTTPError400("default_helix_app_id is reserved for org-agent projects; provide code_agent_config for spec tasks")
		}
	}
	if req.CodeAgentConfig != nil {
		if err := s.validateProjectCodeAgentConfig(r.Context(), req.CodeAgentConfig, user.ID, user.ID, req.OrganizationID); err != nil {
			return nil, system.NewHTTPError400(s.explainOrgDefaultRuntimeError(r.Context(), req.OrganizationID, req.CodeAgentConfig, err))
		}
		defaultApp = external_agent.AppFromCodeAgentConfig(req.CodeAgentConfig, user.ID, req.OrganizationID)
	}
	if req.PlanningCodeAgentConfig == nil {
		if req.CodeAgentConfig != nil {
			planningConfig := *req.CodeAgentConfig
			planningConfig.GooseRecipes = append([]types.AssistantGooseRecipe(nil), req.CodeAgentConfig.GooseRecipes...)
			req.PlanningCodeAgentConfig = &planningConfig
		}
	}
	if req.PlanningCodeAgentConfig != nil {
		if err := s.validateProjectCodeAgentConfig(r.Context(), req.PlanningCodeAgentConfig, user.ID, user.ID, req.OrganizationID); err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("invalid planning code-agent config: %v", err))
		}
	}

	primaryRepo, err := s.Store.GetGitRepository(r.Context(), req.DefaultRepoID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("primary repository not found")
		}
		return nil, system.NewHTTPError500(err.Error())
	}
	if primaryRepo.OrganizationID != req.OrganizationID {
		return nil, system.NewHTTPError400("primary repository must be in the same organization as the project")
	}
	if err := s.authorizeUserToRepository(r.Context(), user, primaryRepo, types.ActionGet); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Project names must be unique within the workspace. Return a conflict instead
	// of silently renaming the project so callers can show a useful inline error.
	var existingProjects []*types.Project
	var listErr error
	if req.OrganizationID != "" {
		existingProjects, listErr = s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{
			OrganizationID: req.OrganizationID,
		})
	} else {
		existingProjects, listErr = s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{
			UserID: user.ID,
		})
	}
	if listErr != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to check project name: %s", listErr))
	}

	if projectNameExists(existingProjects, req.Name) {
		return nil, system.NewHTTPError409(fmt.Sprintf("a project named %q already exists", req.Name))
	}

	project := &types.Project{
		OrganizationID:                  req.OrganizationID,
		ID:                              system.GenerateProjectID(),
		Name:                            req.Name,
		Description:                     req.Description,
		UserID:                          user.ID,
		GitHubRepoURL:                   req.GitHubRepoURL,
		DefaultBranch:                   req.DefaultBranch,
		Technologies:                    req.Technologies,
		Status:                          "active",
		DefaultRepoID:                   req.DefaultRepoID,
		StartupScript:                   req.StartupScript,
		DefaultHelixAppID:               req.DefaultHelixAppID,
		CodeAgentConfig:                 req.CodeAgentConfig,
		PlanningCodeAgentConfig:         req.PlanningCodeAgentConfig,
		DefaultSandboxRuntime:           types.EffectiveSpecTaskSandboxRuntime(req.DefaultSandboxRuntime),
		DefaultSandboxResourceOverrides: req.DefaultSandboxResourceOverrides,
		Guidelines:                      req.Guidelines,
	}

	created, err := s.Store.CreateProject(r.Context(), project)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_name", req.Name).
			Msg("failed to create project")
		return nil, system.NewHTTPError500(err.Error())
	}

	// Attach the primary repository to the project
	if err := s.Store.AttachRepositoryToProject(r.Context(), created.ID, req.DefaultRepoID); err != nil {
		log.Warn().
			Err(err).
			Str("project_id", created.ID).
			Str("repo_id", req.DefaultRepoID).
			Msg("failed to attach primary repository to project (continuing)")
	}

	// Initialize startup script in the primary code repo
	// Startup script lives at .helix/startup.sh in the primary repository
	if primaryRepo.LocalPath != "" {
		// Keep the startup script locally even when best-effort upstream publication fails.
		writeErr := s.gitRepositoryService.WithExternalRepoWrite(
			r.Context(),
			primaryRepo,
			services.ExternalRepoWriteOptions{
				Branch:          "helix-specs",
				FailOnSyncError: false,
				FailOnPushError: false,
			},
			func() error {
				return s.projectInternalRepoService.InitializeStartupScriptInCodeRepo(
					primaryRepo.LocalPath,
					created.Name,
					req.StartupScript,
					user.FullName,
					user.Email,
				)
			},
		)
		if writeErr != nil {
			log.Warn().
				Err(writeErr).
				Str("project_id", created.ID).
				Str("primary_repo_id", req.DefaultRepoID).
				Msg("failed to initialize startup script in primary code repo (continuing)")
		} else {
			log.Info().
				Str("project_id", created.ID).
				Str("primary_repo_id", req.DefaultRepoID).
				Msg("Startup script initialized in primary code repo")
		}
	}

	systemSettings, err := s.Store.GetSystemSettings(r.Context())
	if err != nil {
		log.Warn().
			Err(err).
			Msg("failed to get system settings (continuing)")
		return nil, system.NewHTTPError500(err.Error())
	}

	// Create project manager agent (Optimus)
	optimusApp := optimus.NewOptimusAgentApp(optimus.OptimusConfig{
		ProjectID:      created.ID,
		ProjectName:    created.Name,
		OrganizationID: req.OrganizationID,
		OwnerID:        user.ID,
		OwnerType:      user.Type,
		DefaultApp:     defaultApp,
		SystemSettings: systemSettings,
	})

	createdOptimus, optimusErr := s.Store.CreateApp(r.Context(), optimusApp)
	if optimusErr != nil {
		log.Warn().
			Err(optimusErr).
			Str("project_id", created.ID).
			Msg("failed to create optimus agent app (continuing)")
	} else {
		created.ProjectManagerHelixAppID = createdOptimus.ID
		if updateErr := s.Store.UpdateProject(r.Context(), created); updateErr != nil {
			log.Warn().
				Err(updateErr).
				Str("project_id", created.ID).
				Str("optimus_app_id", createdOptimus.ID).
				Msg("failed to update project with optimus agent app ID (continuing)")
		} else {
			log.Info().
				Str("project_id", created.ID).
				Str("optimus_app_id", createdOptimus.ID).
				Msg("optimus agent app created and linked to project")
		}
	}

	log.Info().
		Str("user_id", user.ID).
		Str("project_id", created.ID).
		Str("project_name", created.Name).
		Msg("project created successfully")

	// Log audit event for project creation
	if s.auditLogService != nil {
		s.auditLogService.LogProjectCreated(r.Context(), created, user.ID, user.Email)
	}

	return created, nil
}

func projectNameExists(projects []*types.Project, name string) bool {
	normalizedName := strings.TrimSpace(name)
	for _, project := range projects {
		if strings.EqualFold(strings.TrimSpace(project.Name), normalizedName) {
			return true
		}
	}
	return false
}

// updateProject godoc
// @Summary Update project
// @Description Update an existing project
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param request body types.ProjectUpdateRequest true "Project update request"
// @Success 200 {object} types.Project
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id} [put]
func (s *HelixAPIServer) updateProject(_ http.ResponseWriter, r *http.Request) (*types.Project, *system.HTTPError) {
	user := getRequestUser(r)
	if err := denyProjectMutationToConfinedKey(user); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	projectID := getID(r)

	var req types.ProjectUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Error().
			Err(err).
			Msg("failed to decode project update request")
		return nil, system.NewHTTPError400("invalid request body")
	}

	// Get existing project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for update")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	if req.AutoStartBacklogTasks != nil && *req.AutoStartBacklogTasks != project.AutoStartBacklogTasks {
		if err := s.authorizeUserToProjectForTaskExecution(r.Context(), user, project.ID, types.ActionUpdate); err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
	}
	for _, selection := range []struct {
		field string
		appID *string
	}{
		{field: "default_helix_app_id", appID: req.DefaultHelixAppID},
		{field: "project_manager_helix_app_id", appID: req.ProjectManagerHelixAppID},
		{field: "pull_request_reviewer_helix_app_id", appID: req.PullRequestReviewerHelixAppID},
	} {
		if selection.appID == nil || *selection.appID == "" {
			continue
		}
		app, appErr := s.Store.GetApp(r.Context(), *selection.appID)
		if appErr != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("invalid %s: agent not found", selection.field))
		}
		if app.OrganizationID != "" && app.OrganizationID != project.OrganizationID {
			return nil, system.NewHTTPError400(fmt.Sprintf("%s must be in the same organization as the project", selection.field))
		}
		if appErr := s.authorizeUserToApp(r.Context(), user, app, types.ActionGet); appErr != nil {
			return nil, system.NewHTTPError403(appErr.Error())
		}
		if selection.field == "default_helix_app_id" {
			if app.AgentKind != types.AgentKindOrg {
				return nil, system.NewHTTPError400("default_helix_app_id is reserved for org-agent projects; provide code_agent_config for spec tasks")
			}
			continue
		}
		// Both remaining fields name a *Helix* agent, as their column names say.
		// They are driven by RunBlockingSession (see HelixCodeReviewTrigger), a
		// plain inference session — a coding/org agent needs a sandbox and a Zed
		// to run at all, so it cannot serve either role. Requiring AgentKindCoding
		// here contradicted project creation, which assigns the helix-agent
		// Optimus as project manager.
		if appErr := requireAgentKind(app, types.AgentKindHelix, "project agent configuration"); appErr != nil {
			return nil, system.NewHTTPError400(appErr.Error())
		}
	}
	// A primary repository must belong to the project's tenant and be attached
	// to this project. Authorize both reading its startup script and, when the
	// request writes one, updating the repository.
	var validatedDefaultRepo *types.GitRepository
	if req.DefaultRepoID != nil && *req.DefaultRepoID != "" {
		repo, repoErr := s.Store.GetGitRepository(r.Context(), *req.DefaultRepoID)
		if repoErr != nil {
			if errors.Is(repoErr, store.ErrNotFound) {
				return nil, system.NewHTTPError404("repository not found")
			}
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to load repository: %v", repoErr))
		}
		if repo.OrganizationID != project.OrganizationID {
			return nil, system.NewHTTPError404("repository not found")
		}
		if authErr := s.authorizeUserToRepository(r.Context(), user, repo, types.ActionGet); authErr != nil {
			if isOutsideTenant(authErr) {
				return nil, system.NewHTTPError404("repository not found")
			}
			return nil, system.NewHTTPError403("not authorized to access this repository")
		}
		links, linkErr := s.Store.ListProjectRepositories(r.Context(), &types.ListProjectRepositoriesQuery{
			ProjectID:    project.ID,
			RepositoryID: repo.ID,
		})
		if linkErr != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to verify repository attachment: %v", linkErr))
		}
		attached := false
		for _, link := range links {
			if link != nil && link.ProjectID == project.ID && link.RepositoryID == repo.ID {
				attached = true
				break
			}
		}
		if !attached {
			return nil, system.NewHTTPError400("repository not attached to this project")
		}
		validatedDefaultRepo = repo
	}

	effectiveDefaultRepoID := project.DefaultRepoID
	if req.DefaultRepoID != nil {
		effectiveDefaultRepoID = *req.DefaultRepoID
	}
	var startupRepo *types.GitRepository
	if req.StartupScript != nil && effectiveDefaultRepoID != "" {
		if validatedDefaultRepo != nil && validatedDefaultRepo.ID == effectiveDefaultRepoID {
			startupRepo = validatedDefaultRepo
		} else {
			repo, repoErr := s.Store.GetGitRepository(r.Context(), effectiveDefaultRepoID)
			if repoErr != nil && !errors.Is(repoErr, store.ErrNotFound) {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to load repository: %v", repoErr))
			}
			startupRepo = repo
		}
		if startupRepo != nil {
			if startupRepo.OrganizationID != project.OrganizationID {
				return nil, system.NewHTTPError404("repository not found")
			}
			if authErr := s.authorizeUserToRepository(r.Context(), user, startupRepo, types.ActionUpdate); authErr != nil {
				if isOutsideTenant(authErr) {
					return nil, system.NewHTTPError404("repository not found")
				}
				return nil, system.NewHTTPError403("not authorized to update this repository")
			}
		}
	}

	if req.CodeAgentConfig != nil {
		if err := s.validateProjectCodeAgentConfig(r.Context(), req.CodeAgentConfig, user.ID, project.UserID, project.OrganizationID); err != nil {
			return nil, system.NewHTTPError400(err.Error())
		}
	}
	if req.PlanningCodeAgentConfig != nil {
		if err := s.validateProjectCodeAgentConfig(r.Context(), req.PlanningCodeAgentConfig, user.ID, project.UserID, project.OrganizationID); err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("invalid planning code-agent config: %v", err))
		}
	}

	// Apply updates
	if req.Name != nil {
		project.Name = *req.Name
	}
	if req.Description != nil {
		project.Description = *req.Description
	}
	if req.GitHubRepoURL != nil {
		project.GitHubRepoURL = *req.GitHubRepoURL
	}
	if req.DefaultBranch != nil {
		project.DefaultBranch = *req.DefaultBranch
	}
	if req.Technologies != nil {
		project.Technologies = req.Technologies
	}
	if req.Status != nil {
		project.Status = *req.Status
	}
	if req.DefaultRepoID != nil {
		project.DefaultRepoID = *req.DefaultRepoID
	}
	if req.AutoStartBacklogTasks != nil {
		project.AutoStartBacklogTasks = *req.AutoStartBacklogTasks
	}
	if req.AutoApprovePullRequests != nil {
		if isAgentScopedKey(user) {
			return nil, system.NewHTTPError403(errAgentKeyDecision.Error())
		}
		project.AutoApprovePullRequests = *req.AutoApprovePullRequests
	}
	if req.HelixRepoPullRequests != nil {
		project.HelixRepoPullRequests = *req.HelixRepoPullRequests
	}
	if req.AutoArchiveCompletedTasks != nil {
		project.AutoArchiveCompletedTasks = *req.AutoArchiveCompletedTasks
	}
	if req.ArchiveStaleTasksEnabled != nil {
		project.ArchiveStaleTasksEnabled = *req.ArchiveStaleTasksEnabled
	}
	if req.ArchiveStaleTasksDays != nil {
		if *req.ArchiveStaleTasksDays < 1 || *req.ArchiveStaleTasksDays > 365 {
			return nil, system.NewHTTPError400("archive_stale_tasks_days must be between 1 and 365")
		}
		project.ArchiveStaleTasksDays = *req.ArchiveStaleTasksDays
	}
	if req.AgentTools != nil {
		project.AgentTools = sanitizeAgentTools(*req.AgentTools)
	}
	if req.DefaultHelixAppID != nil {
		project.DefaultHelixAppID = *req.DefaultHelixAppID
	}
	if req.CodeAgentConfig != nil {
		project.CodeAgentConfig = req.CodeAgentConfig
	}
	if req.PlanningCodeAgentConfig != nil {
		project.PlanningCodeAgentConfig = req.PlanningCodeAgentConfig
	}
	if req.DefaultSandboxRuntime != nil {
		if !types.ValidSpecTaskSandboxRuntime(*req.DefaultSandboxRuntime) {
			return nil, system.NewHTTPError400(fmt.Sprintf("invalid default sandbox runtime %q", *req.DefaultSandboxRuntime))
		}
		project.DefaultSandboxRuntime = types.EffectiveSpecTaskSandboxRuntime(*req.DefaultSandboxRuntime)
	}
	if req.DefaultSandboxResourceOverrides != nil {
		if !req.DefaultSandboxResourceOverrides.ValidPreset() {
			return nil, system.NewHTTPError400("invalid default sandbox resource preset")
		}
		project.DefaultSandboxResourceOverrides = req.DefaultSandboxResourceOverrides
	}
	if req.ProjectManagerHelixAppID != nil {
		project.ProjectManagerHelixAppID = *req.ProjectManagerHelixAppID
	}
	if req.PullRequestReviewerHelixAppID != nil {
		project.PullRequestReviewerHelixAppID = *req.PullRequestReviewerHelixAppID
	}
	if req.PullRequestReviewsEnabled != nil {
		project.PullRequestReviewsEnabled = *req.PullRequestReviewsEnabled
	}
	if req.KoditEnabled != nil {
		project.KoditEnabled = *req.KoditEnabled
	}
	// Track guidelines changes with versioning
	if req.Guidelines != nil && *req.Guidelines != project.Guidelines {
		// Save current version to history before updating
		if project.Guidelines != "" {
			history := &types.GuidelinesHistory{
				ID:         system.GenerateUUID(),
				ProjectID:  projectID,
				Version:    project.GuidelinesVersion,
				Guidelines: project.Guidelines,
				UpdatedBy:  project.GuidelinesUpdatedBy,
				UpdatedAt:  project.GuidelinesUpdatedAt,
			}
			if err := s.Store.CreateGuidelinesHistory(r.Context(), history); err != nil {
				log.Warn().Err(err).Str("project_id", projectID).Msg("failed to save guidelines history")
			}
		}

		// Update guidelines with new version
		project.Guidelines = *req.Guidelines
		project.GuidelinesVersion++
		project.GuidelinesUpdatedAt = time.Now()
		project.GuidelinesUpdatedBy = user.ID
	}
	// Merge metadata selectively: omitted fields keep their stored value.
	req.Metadata.ApplyTo(&project.Metadata)
	// Skills can be set directly (nil means "don't update")
	if req.Skills != nil {
		project.Skills = req.Skills
	}

	// DON'T update StartupScript in database - Git repo is source of truth
	// It will be saved to git repo below and loaded from there on next fetch

	// If user is editing the startup script via UI, clear the YAML-controlled flag
	// since they're now manually managing the script
	if req.StartupScript != nil {
		project.StartupScriptFromYAML = false
	}

	err = s.Store.UpdateProject(r.Context(), project)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to update project")
		return nil, system.NewHTTPError500(err.Error())
	}

	// Save startup script to helix-specs branch in the primary repo
	// Note: We save to helix-specs (not main) to avoid conflicts with protected branches on external repos
	if req.StartupScript != nil && project.DefaultRepoID != "" && startupRepo != nil && startupRepo.LocalPath != "" {
		primaryRepo := startupRepo
		var changed bool
		writeErr := s.gitRepositoryService.WithExternalRepoWrite(
			r.Context(),
			primaryRepo,
			services.ExternalRepoWriteOptions{
				Branch:          "helix-specs",
				FailOnSyncError: true,
				FailOnPushError: true,
			},
			func() error {
				var saveErr error
				changed, saveErr = s.projectInternalRepoService.SaveStartupScriptToHelixSpecs(
					primaryRepo.LocalPath,
					*req.StartupScript,
					user.FullName,
					user.Email,
				)
				if saveErr != nil {
					return saveErr
				}
				if !changed {
					log.Debug().
						Str("project_id", projectID).
						Str("primary_repo_id", project.DefaultRepoID).
						Msg("Startup script unchanged")
				}
				return nil
			},
		)
		if writeErr != nil {
			log.Error().
				Err(writeErr).
				Str("project_id", projectID).
				Str("primary_repo_id", project.DefaultRepoID).
				Msg("Failed to save startup script")
			return nil, system.NewHTTPError500(fmt.Sprintf("Failed to save startup script: %s", writeErr.Error()))
		}
		if changed {
			log.Info().
				Str("project_id", projectID).
				Str("primary_repo_id", project.DefaultRepoID).
				Msg("Startup script saved and pushed to upstream")
		}
	}

	log.Info().
		Str("user_id", user.ID).
		Str("project_id", projectID).
		Msg("project updated successfully")

	// Log audit events for project updates
	if s.auditLogService != nil {
		// Track which fields were changed for audit log
		var changedFields []string
		if req.Name != nil {
			changedFields = append(changedFields, "name")
		}
		if req.Description != nil {
			changedFields = append(changedFields, "description")
		}
		if req.GitHubRepoURL != nil {
			changedFields = append(changedFields, "github_repo_url")
		}
		if req.DefaultBranch != nil {
			changedFields = append(changedFields, "default_branch")
		}
		if req.Technologies != nil {
			changedFields = append(changedFields, "technologies")
		}
		if req.Status != nil {
			changedFields = append(changedFields, "status")
		}
		if req.DefaultRepoID != nil {
			changedFields = append(changedFields, "default_repo_id")
		}
		if req.AutoStartBacklogTasks != nil {
			changedFields = append(changedFields, "auto_start_backlog_tasks")
		}
		if req.AutoApprovePullRequests != nil {
			changedFields = append(changedFields, "auto_approve_pull_requests")
		}
		if req.HelixRepoPullRequests != nil {
			changedFields = append(changedFields, "helix_repo_pull_requests")
		}
		if req.AutoArchiveCompletedTasks != nil {
			changedFields = append(changedFields, "auto_archive_completed_tasks")
		}
		if req.ArchiveStaleTasksEnabled != nil {
			changedFields = append(changedFields, "archive_stale_tasks_enabled")
		}
		if req.ArchiveStaleTasksDays != nil {
			changedFields = append(changedFields, "archive_stale_tasks_days")
		}
		if req.DefaultHelixAppID != nil {
			changedFields = append(changedFields, "default_helix_app_id")
		}
		if req.DefaultSandboxRuntime != nil {
			changedFields = append(changedFields, "default_sandbox_runtime")
		}
		if req.DefaultSandboxResourceOverrides != nil {
			changedFields = append(changedFields, "default_sandbox_resource_overrides")
		}
		if req.ProjectManagerHelixAppID != nil {
			changedFields = append(changedFields, "project_manager_helix_app_id")
		}
		if req.PullRequestReviewerHelixAppID != nil {
			changedFields = append(changedFields, "pull_request_reviewer_helix_app_id")
		}
		if req.Metadata != nil {
			changedFields = append(changedFields, "metadata")
		}

		// Log guidelines update separately (it's versioned and more significant)
		if req.Guidelines != nil {
			s.auditLogService.LogProjectGuidelinesUpdated(r.Context(), project, user.ID, user.Email)
		}

		// Log general settings update if any non-guidelines fields changed
		if len(changedFields) > 0 {
			s.auditLogService.LogProjectSettingsUpdated(r.Context(), project, changedFields, user.ID, user.Email)
		}
	}

	if req.Skills != nil {
		s.publishProjectConfigChanged(r.Context(), projectID, configChangedFieldMCP)
	}

	return project, nil
}

// deleteProject godoc
// @Summary Delete project
// @Description Delete a project by ID
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id} [delete]
func (s *HelixAPIServer) deleteProject(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	if err := denyProjectMutationToConfinedKey(user); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	projectID := getID(r)

	// Get existing project to check authorization
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for deletion")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionDelete)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if httpErr := s.purgeProject(r.Context(), projectID); httpErr != nil {
		log.Error().
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("error", httpErr.Message).
			Msg("failed to delete project")
		return nil, httpErr
	}

	log.Info().
		Str("user_id", user.ID).
		Str("project_id", projectID).
		Msg("project archived successfully with all sessions stopped")

	// Log audit event for project deletion
	if s.auditLogService != nil {
		s.auditLogService.LogProjectDeleted(r.Context(), project, user.ID, user.Email)
	}

	// Release what the project owned only once it is deleted, so a failure
	// here can never leave a live project whose repositories are gone. Each
	// step runs even if an earlier one failed; what could not be released is
	// logged with its id.
	if err := s.releaseProjectOwnedResources(r.Context(), project); err != nil {
		log.Error().Err(err).Str("project_id", projectID).Msg("project deleted, but some project-owned resources were not released")
		return nil, system.NewHTTPError500("project deleted, but some of its resources could not be released")
	}

	return map[string]string{"message": "project deleted successfully"}, nil
}

// purgeProject stops a project's desktops, deletes its spec tasks, artifacts
// and web service, then soft-deletes the project. Callers authorize first.
func (s *HelixAPIServer) purgeProject(ctx context.Context, projectID string) *system.HTTPError {
	// CRITICAL: Stop all active sessions BEFORE deleting the project
	// Otherwise sessions become orphaned and can't be stopped via UI

	// 1. Stop exploratory session if exists
	exploratorySession, err := s.Store.GetProjectExploratorySession(ctx, projectID)
	if err == nil && exploratorySession != nil {
		log.Info().
			Str("project_id", projectID).
			Str("session_id", exploratorySession.ID).
			Msg("Stopping exploratory session before project deletion")

		stopErr := s.externalAgentExecutor.StopDesktop(ctx, exploratorySession.ID)
		if stopErr != nil && !sandboxHostGone(stopErr, exploratorySession.ID) {
			return system.NewHTTPError500(fmt.Sprintf("stop exploratory session before project deletion: %s", stopErr))
		}
	}

	// 2. Stop all SpecTask planning sessions for this project, then delete the
	// tasks themselves — including archived ones. Tasks that outlive their
	// project stay in whatever status they had forever: the orchestrator
	// re-drives the active ones every tick and nothing else reconciles them
	// (102 such orphans had accumulated in prod by 2026-10). A failure to list
	// or delete a task aborts the project deletion so no orphan can be created;
	// the caller can simply retry.
	tasks, err := s.Store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:       projectID,
		IncludeArchived: true,
	})
	if err != nil {
		return system.NewHTTPError500(fmt.Sprintf("list project tasks before deletion: %s", err))
	}
	for _, task := range tasks {
		if task.PlanningSessionID != "" {
			log.Info().
				Str("project_id", projectID).
				Str("task_id", task.ID).
				Str("session_id", task.PlanningSessionID).
				Msg("Stopping SpecTask session before project deletion")

			stopErr := s.externalAgentExecutor.StopDesktop(ctx, task.PlanningSessionID)
			if stopErr != nil && !sandboxHostGone(stopErr, task.PlanningSessionID) {
				return system.NewHTTPError500(fmt.Sprintf("stop session %s before project deletion: %s", task.PlanningSessionID, stopErr))
			}
			if _, delErr := s.Store.DeleteSession(ctx, task.PlanningSessionID); delErr != nil && !errors.Is(delErr, store.ErrNotFound) {
				return system.NewHTTPError500(fmt.Sprintf("delete session %s before project deletion: %s", task.PlanningSessionID, delErr))
			}
		}

		if delErr := s.deleteSpecTaskCascade(ctx, task); delErr != nil {
			return system.NewHTTPError500(fmt.Sprintf("delete task %s before project deletion: %s", task.ID, delErr))
		}
		log.Info().
			Str("project_id", projectID).
			Str("task_id", task.ID).
			Msg("Deleted SpecTask before project deletion")
	}

	// Static artifacts inherit project ownership, so project deletion must
	// remove their routes, blobs, and metadata before archiving the project.
	artifacts, err := s.Store.ListArtifacts(ctx, &store.ListArtifactsQuery{ProjectID: projectID})
	if err != nil {
		return system.NewHTTPError500(fmt.Sprintf("list project artifacts: %s", err))
	}
	for _, artifact := range artifacts {
		if err := s.deleteArtifactResources(ctx, artifact); err != nil {
			return system.NewHTTPError500(err.Error())
		}
	}

	// The web service runs in its own sandbox with a public hostname; it must
	// not outlive the project.
	if err := s.webServiceController.Teardown(ctx, projectID); err != nil {
		return system.NewHTTPError500(fmt.Sprintf("tear down project web service: %s", err))
	}

	// Sessions of the project itself (exploratory session, project chats)
	// leave sandbox resource history too; the tasks' went with the tasks.
	projectSessions, _, err := s.Store.ListSessions(ctx, store.ListSessionsQuery{
		ProjectID: projectID, AnyOwner: true, IncludeExternalAgents: true,
	})
	if err != nil {
		return system.NewHTTPError500(fmt.Sprintf("list project sessions: %s", err))
	}
	sessionIDs := make([]string, 0, len(projectSessions))
	for _, session := range projectSessions {
		sessionIDs = append(sessionIDs, session.ID)
	}
	if err := s.deleteSessionResources(sessionIDs); err != nil {
		return system.NewHTTPError500(fmt.Sprintf("delete project resource history: %s", err))
	}

	// Now soft delete the project
	if err := s.Store.DeleteProject(ctx, projectID); err != nil {
		return system.NewHTTPError500(err.Error())
	}
	return nil
}

// getProjectRepositories godoc
// @Summary Get project repositories
// @Description Get all repositories attached to a project
// @Tags Projects
// @ID getProjectRepositories
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {array} types.GitRepository
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/repositories [get]
func (s *HelixAPIServer) getProjectRepositories(_ http.ResponseWriter, r *http.Request) (interface{}, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for repositories list")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	repos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		ProjectID: projectID,
	})
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project repositories")
		return nil, system.NewHTTPError500(err.Error())
	}

	return redactGitRepositories(repos), nil
}

// setProjectPrimaryRepository godoc
// @Summary Set project primary repository
// @Description Set the primary repository for a project
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param repo_id path string true "Repository ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/repositories/{repo_id}/primary [put]
func (s *HelixAPIServer) setProjectPrimaryRepository(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	vars := mux.Vars(r)
	projectID := vars["id"]
	repoID := vars["repo_id"]

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for setting primary repository")
		return nil, system.NewHTTPError404("project not found")
	}

	// Choosing the primary repository changes the project: a read grant is
	// not enough.
	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Verify the repository exists and belongs to this project
	projectRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		ProjectID: projectID,
	})
	if err != nil {
		log.Error().
			Err(err).
			Str("project_id", projectID).
			Msg("failed to get project repositories")
		return nil, system.NewHTTPError500("failed to verify repository")
	}

	// Check if the repository is in the project's repository list
	repoFound := false
	for _, repo := range projectRepos {
		if repo.ID == repoID {
			repoFound = true
			break
		}
	}

	if !repoFound {
		log.Warn().
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("repo_id", repoID).
			Msg("repository not found in project")
		return nil, system.NewHTTPError400("repository not attached to this project")
	}

	err = s.Store.SetProjectPrimaryRepository(r.Context(), projectID, repoID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("repo_id", repoID).
			Msg("failed to set project primary repository")
		return nil, system.NewHTTPError500(err.Error())
	}

	log.Info().
		Str("user_id", user.ID).
		Str("project_id", projectID).
		Str("repo_id", repoID).
		Msg("project primary repository set successfully")

	return map[string]string{"message": "primary repository set successfully"}, nil
}

// attachRepositoryToProject godoc
// @Summary Attach repository to project
// @Description Attach an existing repository to a project
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param repo_id path string true "Repository ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/repositories/{repo_id}/attach [put]
func (s *HelixAPIServer) attachRepositoryToProject(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	vars := mux.Vars(r)
	projectID := vars["id"]
	repoID := vars["repo_id"]

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for attaching repository")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Verify the repository exists and user has access to it
	repo, err := s.Store.GetGitRepository(r.Context(), repoID)
	if err != nil {
		log.Error().
			Err(err).
			Str("repo_id", repoID).
			Msg("failed to get repository for attachment")
		return nil, system.NewHTTPError404("repository not found")
	}

	// Check if user has access to the repository
	if err := s.authorizeUserToRepository(r.Context(), user, repo, types.ActionGet); err != nil {
		log.Warn().
			Err(err).
			Str("user_id", user.ID).
			Str("repo_id", repoID).
			Str("repo_owner_id", repo.OwnerID).
			Msg("user not authorized to attach this repository")
		return nil, system.NewHTTPError404("repository not found")
	}

	// Validate org scoping: project and repo must be in the same org scope
	if project.OrganizationID != repo.OrganizationID {
		log.Warn().
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("project_org", project.OrganizationID).
			Str("repo_id", repoID).
			Str("repo_org", repo.OrganizationID).
			Msg("cannot attach repository from different org scope")
		return nil, system.NewHTTPError400("repository must be in the same organization as the project")
	}

	err = s.Store.AttachRepositoryToProject(r.Context(), projectID, repoID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("repo_id", repoID).
			Msg("failed to attach repository to project")
		return nil, system.NewHTTPError500(err.Error())
	}

	// Update default_repo_id if it is empty or stale (points to a repo no longer attached).
	attachedRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{ProjectID: projectID})
	if err != nil {
		log.Error().Err(err).Str("project_id", projectID).Msg("failed to list repositories after attach")
		return nil, system.NewHTTPError500(err.Error())
	}
	defaultIsValid := false
	for _, ar := range attachedRepos {
		if ar.ID == project.DefaultRepoID {
			defaultIsValid = true
			break
		}
	}
	if !defaultIsValid {
		if err := s.Store.SetProjectPrimaryRepository(r.Context(), projectID, repoID); err != nil {
			log.Error().Err(err).Str("project_id", projectID).Str("repo_id", repoID).Msg("failed to set default repo after attach")
			return nil, system.NewHTTPError500(err.Error())
		}
	}

	log.Info().
		Str("user_id", user.ID).
		Str("project_id", projectID).
		Str("repo_id", repoID).
		Msg("repository attached to project successfully")

	s.publishProjectConfigChanged(r.Context(), projectID, configChangedFieldRepositories)

	return map[string]string{"message": "repository attached successfully"}, nil
}

// detachRepositoryFromProject godoc
// @Summary Detach repository from project
// @Description Detach a repository from its project
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param repo_id path string true "Repository ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/repositories/{repo_id}/detach [put]
func (s *HelixAPIServer) detachRepositoryFromProject(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	vars := mux.Vars(r)
	projectID := vars["id"]
	repoID := vars["repo_id"]

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for detaching repository")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Verify the repository is attached to this project
	projectRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		ProjectID: projectID,
	})
	if err != nil {
		log.Error().
			Err(err).
			Str("project_id", projectID).
			Msg("failed to get project repositories")
		return nil, system.NewHTTPError500("failed to verify repository")
	}

	repoFound := false
	for _, repo := range projectRepos {
		if repo.ID == repoID {
			repoFound = true
			break
		}
	}

	if !repoFound {
		log.Warn().
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("repo_id", repoID).
			Msg("repository not attached to this project")
		return nil, system.NewHTTPError400("repository not attached to this project")
	}

	err = s.Store.DetachRepositoryFromProject(r.Context(), projectID, repoID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Str("repo_id", repoID).
			Msg("failed to detach repository from project")
		return nil, system.NewHTTPError500(err.Error())
	}

	// If the detached repo was the default, update default_repo_id to another attached repo or clear it.
	if project.DefaultRepoID == repoID {
		remainingRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{ProjectID: projectID})
		if err != nil {
			log.Error().Err(err).Str("project_id", projectID).Msg("failed to list repositories after detach")
			return nil, system.NewHTTPError500(err.Error())
		}
		newDefault := ""
		if len(remainingRepos) > 0 {
			newDefault = remainingRepos[0].ID
		}
		if err := s.Store.SetProjectPrimaryRepository(r.Context(), projectID, newDefault); err != nil {
			log.Error().Err(err).Str("project_id", projectID).Msg("failed to update default repo after detach")
			return nil, system.NewHTTPError500(err.Error())
		}
	}

	log.Info().
		Str("user_id", user.ID).
		Str("project_id", projectID).
		Str("repo_id", repoID).
		Msg("repository detached from project successfully")

	s.publishProjectConfigChanged(r.Context(), projectID, configChangedFieldRepositories)

	return map[string]string{"message": "repository detached successfully"}, nil
}

// checkSandboxContainerExists checks if a sandbox container exists
func (s *HelixAPIServer) checkSandboxContainerExists(ctx context.Context, sessionID string, sandboxID string) (bool, error) {
	// Check if the container exists via the executor
	if s.externalAgentExecutor == nil {
		return false, nil
	}

	// Use HasRunningContainer to check if the sandbox is running
	return s.externalAgentExecutor.HasRunningContainer(ctx, sessionID), nil
}

// getProjectExploratorySession godoc
// @Summary Get project exploratory session
// @Description Get the active exploratory session for a project (returns null if none exists)
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} types.Session
// @Success 204 "No exploratory session exists"
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/exploratory-session [get]
func (s *HelixAPIServer) getProjectExploratorySession(_ http.ResponseWriter, r *http.Request) (*types.Session, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for exploratory session check")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Get exploratory session
	session, err := s.Store.GetProjectExploratorySession(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("project_id", projectID).
			Msg("failed to get exploratory session")
		return nil, system.NewHTTPError500("failed to get exploratory session")
	}

	// If no session found in database, return nil
	if session == nil {
		return nil, nil
	}
	// The exploratory session belongs to no task: a task-confined key does
	// not see it.
	if err := enforceKeySessionScope(user, session); err != nil {
		return nil, nil
	}

	// Check if the external agent (sandbox container) is actually running
	// If not running, update status to "stopped"
	if s.externalAgentExecutor != nil {
		_, err := s.externalAgentExecutor.GetSession(session.ID)
		if err != nil {
			// External agent not running - mark as stopped
			session.Metadata.ExternalAgentStatus = "stopped"
			log.Trace().
				Str("session_id", session.ID).
				Str("project_id", projectID).
				Msg("Exploratory session exists in database but sandbox container is stopped")
		} else {
			// External agent is running
			session.Metadata.ExternalAgentStatus = "running"
			log.Trace().
				Str("session_id", session.ID).
				Str("project_id", projectID).
				Msg("Exploratory session is running")
		}
	} else {
		// No external agent executor available - assume stopped
		session.Metadata.ExternalAgentStatus = "stopped"
	}

	return session, nil
}

// startExploratorySession godoc
// @Summary Start project exploratory session
// @Description Start or return existing exploratory session for a project
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} types.Session
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/exploratory-session [post]
func (s *HelixAPIServer) startExploratorySession(_ http.ResponseWriter, r *http.Request) (*types.Session, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for exploratory session")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Check if an active exploratory session already exists for this project
	existingSession, err := s.Store.GetProjectExploratorySession(r.Context(), projectID)
	if err == nil && existingSession != nil {
		// Session exists - check if sandbox container is still running
		// If container stopped or never started, restart it with fresh startup script
		containerID := existingSession.Metadata.DevContainerID
		sandboxID := existingSession.SandboxID

		// Determine if container needs restart:
		// - No container ID means container was never started or was cleared
		// - If we have container ID, check if it still exists
		needsRestart := containerID == ""
		if containerID != "" && sandboxID != "" {
			containerExists, checkErr := s.checkSandboxContainerExists(r.Context(), existingSession.ID, sandboxID)
			if checkErr != nil {
				log.Warn().Err(checkErr).Str("container_id", containerID).Msg("Failed to check container status, assuming restart needed")
				needsRestart = true
			} else if !containerExists {
				needsRestart = true
			}
		} else if containerID == "" && sandboxID != "" {
			// Container ID is empty but sandbox exists - need restart
			needsRestart = true
		}

		if needsRestart {
			// Container stopped or never started - restart it
			log.Info().
				Str("session_id", existingSession.ID).
				Str("project_id", projectID).
				Str("container_id", containerID).
				Msg("Exploratory session exists but container stopped - restarting with fresh startup script")

			// Get project repositories for restarting
			projectRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
				ProjectID: projectID,
			})
			if err != nil {
				log.Warn().Err(err).Str("project_id", projectID).Msg("Failed to get project repositories for restart")
				projectRepos = nil
			}

			// Build repository IDs
			repositoryIDs := []string{}
			for _, repo := range projectRepos {
				if repo.ID != "" {
					repositoryIDs = append(repositoryIDs, repo.ID)
				}
			}

			// Determine primary repository
			primaryRepoID := project.DefaultRepoID
			if primaryRepoID == "" && len(projectRepos) > 0 {
				primaryRepoID = projectRepos[0].ID
			}

			// Get display settings from project's default agent app
			displayWidth := 1920
			displayHeight := 1080
			displayRefreshRate := 60
			resolution := "1080p"
			zoomLevel := 200
			desktopType := ""
			if project.DefaultHelixAppID != "" {
				app, appErr := s.Store.GetApp(r.Context(), project.DefaultHelixAppID)
				if appErr == nil && app != nil && app.Config.Helix.ExternalAgentConfig != nil {
					w, h := app.Config.Helix.ExternalAgentConfig.GetEffectiveResolution()
					displayWidth = w
					displayHeight = h
					if app.Config.Helix.ExternalAgentConfig.DisplayRefreshRate > 0 {
						displayRefreshRate = app.Config.Helix.ExternalAgentConfig.DisplayRefreshRate
					}
					// CRITICAL: Also get resolution preset, zoom level, and desktop type for proper HiDPI scaling
					resolution = app.Config.Helix.ExternalAgentConfig.Resolution
					zoomLevel = app.Config.Helix.ExternalAgentConfig.GetEffectiveZoomLevel()
					desktopType = app.Config.Helix.ExternalAgentConfig.GetEffectiveDesktopType()
					log.Debug().
						Str("project_id", projectID).
						Str("app_id", project.DefaultHelixAppID).
						Int("display_width", displayWidth).
						Int("display_height", displayHeight).
						Int("display_refresh_rate", displayRefreshRate).
						Str("resolution", resolution).
						Int("zoom_level", zoomLevel).
						Str("desktop_type", desktopType).
						Msg("Using display settings from project's default agent for exploratory restart")
				}
			}

			// Ensure desktopType has a sensible default (ubuntu) when not set by app config
			// This is critical for video_source_mode: ubuntu uses "pipewire", sway uses "wayland"
			if desktopType == "" {
				desktopType = "ubuntu"
			}

			// Restart Zed agent with existing session
			// (project secrets injected by HydraExecutor.StartDesktop)
			zedAgent := &types.DesktopAgent{
				OrganizationID:      project.OrganizationID,
				SessionID:           existingSession.ID,
				SandboxID:           existingSession.SandboxID,
				UserID:              user.ID,
				Input:               fmt.Sprintf("Explore the %s project", project.Name),
				ProjectPath:         "workspace",
				SpecTaskID:          "",
				ProjectID:           projectID,
				PrimaryRepositoryID: primaryRepoID,
				RepositoryIDs:       repositoryIDs,
				DisplayWidth:        displayWidth,
				DisplayHeight:       displayHeight,
				DisplayRefreshRate:  displayRefreshRate,
				Resolution:          resolution,
				ZoomLevel:           zoomLevel,
				DesktopType:         desktopType,
			}

			// Add user's API token inside session lock via OnBeforeCreate hook
			userID := user.ID
			zedAgent.OnBeforeCreate = func(hookCtx context.Context, a *types.DesktopAgent) error {
				return s.addUserAPITokenToAgent(hookCtx, a, userID)
			}

			// Launch the desktop asynchronously and return immediately so the
			// client can jump straight to the Project Desktop page, which shows
			// its own connecting state while the container boots. Container
			// launch can take several seconds; blocking the response here is the
			// reason the button used to give no feedback "until it actually
			// starts". Mirrors the spec-task provisioning pattern (StartDesktop
			// runs in a goroutine off the request path). The frontend polls the
			// exploratory-session endpoint, so it picks up the refreshed
			// lobby ID/PIN once StartDesktop completes.
			bgCtx, cancel := detachContext(r.Context(), exploratorySessionStartTimeout)
			go func() {
				defer cancel()
				if _, err := s.externalAgentExecutor.StartDesktop(bgCtx, zedAgent); err != nil {
					log.Error().
						Err(err).
						Str("session_id", existingSession.ID).
						Msg("Failed to restart exploratory session (async)")
					return
				}
				log.Info().
					Str("session_id", existingSession.ID).
					Msg("Exploratory session lobby restarted successfully (async)")
			}()

			return existingSession, nil
		}

		// Session exists and lobby is running - return as-is
		log.Info().
			Str("session_id", existingSession.ID).
			Str("project_id", projectID).
			Msg("returning existing exploratory session for project")
		return existingSession, nil
	}

	// Create a new session for the exploratory agent
	sessionMetadata := types.SessionMetadata{
		Stream:      true,
		AgentType:   "zed_external",
		ProjectID:   projectID,
		SessionRole: "exploratory",
	}

	session := &types.Session{
		ID:             system.GenerateSessionID(),
		Name:           fmt.Sprintf("Explore: %s", project.Name),
		Created:        time.Now(),
		Updated:        time.Now(),
		ParentSession:  "",
		Mode:           types.SessionModeInference,
		Type:           types.SessionTypeText,
		Provider:       "anthropic",
		ModelName:      "external_agent",
		LoraDir:        "",
		Owner:          user.ID,
		OrganizationID: project.OrganizationID, // Inherit org from project
		ProjectID:      projectID,              // Required for RBAC authorization on shared projects
		OwnerType:      types.OwnerTypeUser,
		Metadata:       sessionMetadata,
	}

	createdSession, err := s.Store.CreateSession(r.Context(), *session)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to create exploratory session")
		return nil, system.NewHTTPError500("failed to create session")
	}

	// Get all project repositories
	projectRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		ProjectID: projectID,
	})
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("Failed to get project repositories for exploratory session")
		projectRepos = nil
	}

	// Build list of repository IDs
	repositoryIDs := []string{}
	for _, repo := range projectRepos {
		if repo.ID != "" {
			repositoryIDs = append(repositoryIDs, repo.ID)
		}
	}

	// Determine primary repository
	primaryRepoID := project.DefaultRepoID
	if primaryRepoID == "" && len(projectRepos) > 0 {
		primaryRepoID = projectRepos[0].ID
	}

	// Get display settings from project's default agent app
	displayWidth := 1920
	displayHeight := 1080
	displayRefreshRate := 60
	resolution := ""
	zoomLevel := 0
	desktopType := ""
	if project.DefaultHelixAppID != "" {
		app, appErr := s.Store.GetApp(r.Context(), project.DefaultHelixAppID)
		if appErr == nil && app != nil && app.Config.Helix.ExternalAgentConfig != nil {
			w, h := app.Config.Helix.ExternalAgentConfig.GetEffectiveResolution()
			displayWidth = w
			displayHeight = h
			if app.Config.Helix.ExternalAgentConfig.DisplayRefreshRate > 0 {
				displayRefreshRate = app.Config.Helix.ExternalAgentConfig.DisplayRefreshRate
			}
			// CRITICAL: Also get resolution preset, zoom level, and desktop type for proper HiDPI scaling
			resolution = app.Config.Helix.ExternalAgentConfig.Resolution
			zoomLevel = app.Config.Helix.ExternalAgentConfig.GetEffectiveZoomLevel()
			desktopType = app.Config.Helix.ExternalAgentConfig.GetEffectiveDesktopType()
			log.Debug().
				Str("project_id", projectID).
				Str("app_id", project.DefaultHelixAppID).
				Int("display_width", displayWidth).
				Int("display_height", displayHeight).
				Int("display_refresh_rate", displayRefreshRate).
				Str("resolution", resolution).
				Int("zoom_level", zoomLevel).
				Str("desktop_type", desktopType).
				Msg("Using display settings from project's default agent for new exploratory session")
		}
	}

	// Ensure desktopType has a sensible default (ubuntu) when not set by app config
	// This is critical for video_source_mode: ubuntu uses "pipewire", sway uses "wayland"
	if desktopType == "" {
		desktopType = "ubuntu"
	}

	// Create ZedAgent for team desktop
	// (project secrets injected by HydraExecutor.StartDesktop)
	zedAgent := &types.DesktopAgent{
		OrganizationID:      project.OrganizationID,
		SessionID:           createdSession.ID,
		UserID:              user.ID,
		Input:               fmt.Sprintf("Explore the %s project", project.Name),
		ProjectPath:         "workspace",
		SpecTaskID:          "",        // No task - exploratory mode
		ProjectID:           projectID, // For loading project repos and startup script
		PrimaryRepositoryID: primaryRepoID,
		RepositoryIDs:       repositoryIDs,
		DisplayWidth:        displayWidth,
		DisplayHeight:       displayHeight,
		DisplayRefreshRate:  displayRefreshRate,
		Resolution:          resolution,
		ZoomLevel:           zoomLevel,
		DesktopType:         desktopType,
	}

	// Add user's API token inside session lock via OnBeforeCreate hook
	exploratoryUserID := user.ID
	zedAgent.OnBeforeCreate = func(hookCtx context.Context, a *types.DesktopAgent) error {
		return s.addUserAPITokenToAgent(hookCtx, a, exploratoryUserID)
	}

	// Launch the desktop agent asynchronously and return the freshly created
	// session immediately. Container launch can take several seconds, and
	// blocking the HTTP response on it is what left the "Open Project Desktop"
	// button with no feedback until the desktop was fully up. By returning now,
	// the client can navigate straight to the Project Desktop page, which shows
	// its own connecting state while the container boots. Mirrors the spec-task
	// provisioning pattern (StartDesktop runs in a goroutine off the request
	// path). Activity tracking happens inside StartDesktop.
	bgCtx, cancel := detachContext(r.Context(), exploratorySessionStartTimeout)
	go func() {
		defer cancel()
		if _, err := s.externalAgentExecutor.StartDesktop(bgCtx, zedAgent); err != nil {
			log.Error().
				Err(err).
				Str("session_id", createdSession.ID).
				Str("project_id", projectID).
				Msg("Failed to launch exploratory agent (async)")
			return
		}
		log.Info().
			Str("session_id", createdSession.ID).
			Str("project_id", projectID).
			Msg("Exploratory session desktop launched (async)")
	}()

	log.Info().
		Str("session_id", createdSession.ID).
		Str("project_id", projectID).
		Msg("Exploratory session created successfully (desktop launching asynchronously)")

	return createdSession, nil
}

// stopExploratorySession godoc
// @Summary Stop project exploratory session
// @Description Stop the running exploratory session for a project (stops sandbox container, keeps session record)
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/exploratory-session [delete]
func (s *HelixAPIServer) stopExploratorySession(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	// Check if user has access to the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("user_id", user.ID).
			Str("project_id", projectID).
			Msg("failed to get project for stopping exploratory session")
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Get the active exploratory session
	session, err := s.Store.GetProjectExploratorySession(r.Context(), projectID)
	if err != nil {
		log.Error().
			Err(err).
			Str("project_id", projectID).
			Msg("failed to get exploratory session to stop")
		return nil, system.NewHTTPError500("failed to get exploratory session")
	}

	if session == nil {
		return nil, system.NewHTTPError404("no exploratory session found")
	}

	// Stop the desktop agent container
	err = s.externalAgentExecutor.StopDesktop(r.Context(), session.ID)
	if err != nil {
		log.Error().
			Err(err).
			Str("session_id", session.ID).
			Str("project_id", projectID).
			Msg("Failed to stop exploratory session")
		return nil, system.NewHTTPError500("failed to stop exploratory session")
	}

	log.Info().
		Str("session_id", session.ID).
		Str("project_id", projectID).
		Msg("Exploratory session stopped successfully")

	return map[string]string{
		"message":    "exploratory session stopped",
		"session_id": session.ID,
	}, nil
}

// getProjectStartupScriptHistory godoc
// @Summary Get startup script version history
// @Description Get git commit history for project startup script
// @Tags Projects
// @Success 200 {array} services.StartupScriptVersion
// @Param id path string true "Project ID"
// @Router /api/v1/projects/{id}/startup-script/history [get]
// @Security BearerAuth
func (s *HelixAPIServer) getProjectStartupScriptHistory(_ http.ResponseWriter, r *http.Request) ([]services.StartupScriptVersion, *system.HTTPError) {
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("unauthorized")
	}

	// Get project ID from URL
	vars := mux.Vars(r)
	projectID := vars["id"]
	if projectID == "" {
		return nil, system.NewHTTPError400("missing project ID")
	}

	// Get project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Get startup script history from primary code repo
	if project.DefaultRepoID == "" {
		return nil, system.NewHTTPError404("project has no primary repository")
	}

	primaryRepo, err := s.Store.GetGitRepository(r.Context(), project.DefaultRepoID)
	if err != nil {
		return nil, system.NewHTTPError404("primary repository not found")
	}
	if primaryRepo.OrganizationID != project.OrganizationID {
		return nil, system.NewHTTPError404("primary repository not found")
	}
	if authErr := s.authorizeUserToRepository(r.Context(), user, primaryRepo, types.ActionGet); authErr != nil {
		if isOutsideTenant(authErr) {
			return nil, system.NewHTTPError404("primary repository not found")
		}
		return nil, system.NewHTTPError403("not authorized to access this repository")
	}

	if primaryRepo.LocalPath == "" {
		return nil, system.NewHTTPError400("primary repository is external - history not available")
	}

	// helix-specs history is served from Helix's local bare repository.
	var versions []services.StartupScriptVersion
	loadErr := s.gitRepositoryService.WithRepoLock(primaryRepo.ID, func() error {
		var err error
		versions, err = s.projectInternalRepoService.GetStartupScriptHistoryFromHelixSpecs(primaryRepo.LocalPath)
		return err
	})
	if loadErr != nil {
		log.Error().
			Err(loadErr).
			Str("project_id", projectID).
			Str("primary_repo_id", project.DefaultRepoID).
			Msg("failed to get startup script history from helix-specs branch")
		return nil, system.NewHTTPError500("failed to get startup script history")
	}

	return versions, nil
}

// getProjectGuidelinesHistory returns the history of guidelines changes for a project
// @Summary Get project guidelines history
// @Description Get the version history of guidelines for a project
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {array} types.GuidelinesHistory
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Router /api/v1/projects/{id}/guidelines-history [get]
// @Security BearerAuth
func (s *HelixAPIServer) getProjectGuidelinesHistory(_ http.ResponseWriter, r *http.Request) ([]*types.GuidelinesHistory, *system.HTTPError) {
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("unauthorized")
	}

	vars := mux.Vars(r)
	projectID := vars["id"]
	if projectID == "" {
		return nil, system.NewHTTPError400("missing project ID")
	}

	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	history, err := s.Store.ListGuidelinesHistory(r.Context(), "", projectID, "")
	if err != nil {
		log.Error().
			Err(err).
			Str("project_id", projectID).
			Msg("failed to get project guidelines history")
		return nil, system.NewHTTPError500("failed to get guidelines history")
	}

	// Populate user display names and emails
	for _, entry := range history {
		if entry.UpdatedBy != "" {
			if u, err := s.Store.GetUser(r.Context(), &store.GetUserQuery{ID: entry.UpdatedBy}); err == nil && u != nil {
				entry.UpdatedByName = u.FullName
				entry.UpdatedByEmail = u.Email
			}
		}
	}

	return history, nil
}

// canMoveProject: only a personal project's owner may move it into an
// organization, and only with a credential whose scope reaches it (a key
// scoped to another project or to an organization does not).
func canMoveProject(user *types.User, project *types.Project) bool {
	return callerOwns(user, project.UserID, project.OrganizationID) && enforceKeyProjectScope(user, project.ID) == nil
}

// moveProjectPreview godoc
// @Summary Preview moving a project to an organization
// @Description Check for naming conflicts before moving a project to an organization
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param request body types.MoveProjectRequest true "Move project request"
// @Success 200 {object} types.MoveProjectPreviewResponse
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/move/preview [post]
func (s *HelixAPIServer) moveProjectPreview(_ http.ResponseWriter, r *http.Request) (*types.MoveProjectPreviewResponse, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	var req types.MoveProjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}

	if req.OrganizationID == "" {
		return nil, system.NewHTTPError400("organization_id is required")
	}

	// Get the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	// Check user owns the project
	if !user.Admin && !canMoveProject(user, project) {
		return nil, system.NewHTTPError403("you must be the project owner to move it")
	}

	// Check project is not already in an organization
	if project.OrganizationID != "" {
		return nil, system.NewHTTPError400("project is already in an organization")
	}

	// Check user is a member of the target organization
	_, err = s.authorizeOrgMember(r.Context(), user, req.OrganizationID)
	if err != nil {
		return nil, system.NewHTTPError403("you must be a member of the target organization")
	}

	// Check for project name conflicts in target org
	existingProjects, err := s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{
		OrganizationID: req.OrganizationID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list org projects: %v", err))
	}

	existingProjectNames := make(map[string]bool)
	for _, p := range existingProjects {
		existingProjectNames[p.Name] = true
	}

	projectPreview := types.MoveProjectPreviewItem{
		CurrentName: project.Name,
		HasConflict: existingProjectNames[project.Name],
	}
	if projectPreview.HasConflict {
		newName := getUniqueProjectName(project.Name, existingProjectNames)
		projectPreview.NewName = &newName
	}

	// Get project repositories
	repoIDs, err := s.Store.GetRepositoriesForProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to get project repositories: %v", err))
	}

	// Get existing repo names in target org
	existingRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		OrganizationID: req.OrganizationID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list org repositories: %v", err))
	}

	existingRepoNames := make(map[string]bool)
	for _, repo := range existingRepos {
		existingRepoNames[repo.Name] = true
	}

	// Check each repository for conflicts and shared usage
	var repoPreview []types.MoveRepositoryPreviewItem
	for _, repoID := range repoIDs {
		repo, err := s.Store.GetGitRepository(r.Context(), repoID)
		if err != nil {
			continue // Skip repos that can't be found
		}

		item := types.MoveRepositoryPreviewItem{
			ID:          repo.ID,
			CurrentName: repo.Name,
			HasConflict: existingRepoNames[repo.Name],
		}
		if item.HasConflict {
			newName := services.GetUniqueRepoName(repo.Name, existingRepoNames)
			item.NewName = &newName
		}

		// Check if this repo is shared with other personal workspace projects that will lose access
		// Only personal workspace projects (no org) can share repos with this project
		allProjectIDs, err := s.Store.GetProjectsForRepository(r.Context(), repoID)
		if err == nil && len(allProjectIDs) > 1 {
			for _, otherProjectID := range allProjectIDs {
				if otherProjectID == projectID {
					continue // Skip the project being moved
				}
				otherProject, err := s.Store.GetProject(r.Context(), otherProjectID)
				if err == nil {
					// Only include personal workspace projects (no org set)
					if otherProject.OrganizationID != "" {
						continue
					}
					item.AffectedProjects = append(item.AffectedProjects, types.AffectedProjectInfo{
						ID:   otherProject.ID,
						Name: otherProject.Name,
					})
				}
			}
		}

		repoPreview = append(repoPreview, item)
	}

	// Add warning about agents not being moved
	warnings := []string{
		"Agents configured on this project will not be moved. You'll need to create new agents in the target organization and update the project settings.",
	}

	return &types.MoveProjectPreviewResponse{
		Project:      projectPreview,
		Repositories: repoPreview,
		Warnings:     warnings,
	}, nil
}

// getUniqueProjectName returns a unique project name by appending (1), (2), etc. if needed.
func getUniqueProjectName(baseName string, existingNames map[string]bool) string {
	name := baseName
	suffix := 1
	for existingNames[name] {
		name = fmt.Sprintf("%s (%d)", baseName, suffix)
		suffix++
	}
	return name
}

// moveProject godoc
// @Summary Move a project to an organization
// @Description Move a project from personal workspace to an organization
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param request body types.MoveProjectRequest true "Move project request"
// @Success 200 {object} types.Project
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/move [post]
func (s *HelixAPIServer) moveProject(_ http.ResponseWriter, r *http.Request) (*types.Project, *system.HTTPError) {
	user := getRequestUser(r)
	if err := denyProjectMutationToConfinedKey(user); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	projectID := getID(r)

	var req types.MoveProjectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}

	if req.OrganizationID == "" {
		return nil, system.NewHTTPError400("organization_id is required")
	}

	// Get the project
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	// Check user owns the project
	if !user.Admin && !canMoveProject(user, project) {
		return nil, system.NewHTTPError403("you must be the project owner to move it")
	}

	// Check project is not already in an organization
	if project.OrganizationID != "" {
		return nil, system.NewHTTPError400("project is already in an organization")
	}

	// Check user is a member of the target organization
	_, err = s.authorizeOrgMember(r.Context(), user, req.OrganizationID)
	if err != nil {
		return nil, system.NewHTTPError403("you must be a member of the target organization")
	}

	// Check for project name conflicts in target org
	existingProjects, err := s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{
		OrganizationID: req.OrganizationID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list org projects: %v", err))
	}

	existingProjectNames := make(map[string]bool)
	for _, p := range existingProjects {
		existingProjectNames[p.Name] = true
	}

	// Rename project if there's a conflict
	if existingProjectNames[project.Name] {
		project.Name = getUniqueProjectName(project.Name, existingProjectNames)
	}

	// Get project repositories
	repoIDs, err := s.Store.GetRepositoriesForProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to get project repositories: %v", err))
	}

	if httpErr := s.authorizeProjectMoveRepositories(r.Context(), user, repoIDs); httpErr != nil {
		return nil, httpErr
	}

	// Get existing repo names in target org
	existingRepos, err := s.Store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{
		OrganizationID: req.OrganizationID,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list org repositories: %v", err))
	}

	existingRepoNames := make(map[string]bool)
	for _, repo := range existingRepos {
		existingRepoNames[repo.Name] = true
	}

	// Update project organization ID
	project.OrganizationID = req.OrganizationID
	project.UpdatedAt = time.Now()

	if err := s.Store.UpdateProject(r.Context(), project); err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to update project: %v", err))
	}

	// Update each repository's organization ID
	for _, repoID := range repoIDs {
		repo, err := s.Store.GetGitRepository(r.Context(), repoID)
		if err != nil {
			log.Warn().Err(err).Str("repo_id", repoID).Msg("failed to get repository for move")
			continue
		}

		// Rename repo if there's a conflict
		if existingRepoNames[repo.Name] {
			repo.Name = services.GetUniqueRepoName(repo.Name, existingRepoNames)
		}

		repo.OrganizationID = req.OrganizationID
		repo.UpdatedAt = time.Now()

		if err := s.Store.UpdateGitRepository(r.Context(), repo); err != nil {
			log.Warn().Err(err).Str("repo_id", repoID).Msg("failed to update repository organization")
		}
	}

	// Update project_repositories junction table
	projectRepos, err := s.Store.ListProjectRepositories(r.Context(), &types.ListProjectRepositoriesQuery{
		ProjectID: projectID,
	})
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("failed to list project repositories for move")
	} else {
		for _, pr := range projectRepos {
			pr.OrganizationID = req.OrganizationID
			pr.UpdatedAt = time.Now()
			if err := s.Store.UpdateProjectRepository(r.Context(), pr); err != nil {
				log.Warn().Err(err).
					Str("project_id", pr.ProjectID).
					Str("repo_id", pr.RepositoryID).
					Msg("failed to update project repository organization")
			}
		}
	}

	// Update sessions to belong to the new organization
	sessions, _, err := s.Store.ListSessions(r.Context(), store.ListSessionsQuery{
		ProjectID: projectID,
	})
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("failed to list sessions for move")
	} else {
		for _, session := range sessions {
			session.OrganizationID = req.OrganizationID
			session.Updated = time.Now()
			if _, err := s.Store.UpdateSession(r.Context(), *session); err != nil {
				log.Warn().Err(err).
					Str("session_id", session.ID).
					Str("project_id", projectID).
					Msg("failed to update session organization")
			}
		}
		log.Info().
			Int("session_count", len(sessions)).
			Str("project_id", projectID).
			Msg("updated sessions for project move")
	}

	// Log audit event
	log.Info().
		Str("user_id", user.ID).
		Str("project_id", projectID).
		Str("organization_id", req.OrganizationID).
		Str("project_name", project.Name).
		Msg("project moved to organization")

	return project, nil
}

// findApplyRepositoryByURL returns an existing external repository for url
// that the user may attach, or nil when apply should create one. The first
// row for a URL can belong to someone else (another user attaching the same
// public repository); then the caller's own row for that URL is used, so
// each caller converges on one row instead of being refused or duplicating.
func (s *HelixAPIServer) findApplyRepositoryByURL(ctx context.Context, user *types.User, orgID, url string) (*types.GitRepository, error) {
	repo, err := s.Store.GetGitRepositoryByExternalURL(ctx, orgID, url)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if s.authorizeUserToRepository(ctx, user, repo, types.ActionGet) == nil {
		return repo, nil
	}
	owned, err := s.Store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{OwnerID: user.ID, OrganizationID: orgID})
	if err != nil {
		return nil, err
	}
	for _, candidate := range owned {
		if candidate.OwnerID == user.ID && candidate.IsExternal && candidate.ExternalURL == url && candidate.OrganizationID == orgID {
			return candidate, nil
		}
	}
	return nil, nil
}

// authorizeProjectMoveRepositories checks that the user may change every
// repository attached to a project being moved. A move re-homes the attached
// repositories into the target org, so project ownership alone is not enough:
// a repository attached from someone else's account would change hands too.
func (s *HelixAPIServer) authorizeProjectMoveRepositories(ctx context.Context, user *types.User, repoIDs []string) *system.HTTPError {
	if user.Admin {
		return nil
	}
	for _, repoID := range repoIDs {
		repo, err := s.Store.GetGitRepository(ctx, repoID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return system.NewHTTPError500(fmt.Sprintf("failed to get repository %s: %v", repoID, err))
		}
		if err := s.authorizeUserToRepository(ctx, user, repo, types.ActionUpdate); err != nil {
			return system.NewHTTPError403(fmt.Sprintf("you must have access to repository %s to move it", repo.Name))
		}
	}
	return nil
}

// getProjectUsage godoc
// @Summary Get project token usage
// @Description Get token usage metrics for a project (combined across all tasks)
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param aggregation_level query string false "Aggregation level (5min, hourly, daily)" default(hourly)
// @Param from query string false "Start time (RFC3339 format)"
// @Param to query string false "End time (RFC3339 format)"
// @Success 200 {array} types.AggregatedUsageMetric
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/usage [get]
func (s *HelixAPIServer) getProjectUsage(_ http.ResponseWriter, r *http.Request) ([]*types.AggregatedUsageMetric, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	// Get the project and check authorization
	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Parse aggregation level
	aggregationLevel := store.AggregationLevelHourly
	switch r.URL.Query().Get("aggregation_level") {
	case "daily":
		aggregationLevel = store.AggregationLevelDaily
	case "5min":
		aggregationLevel = store.AggregationLevel5Min
	}

	// Parse time range
	var from time.Time
	var to time.Time

	if r.URL.Query().Get("from") != "" {
		from, err = time.Parse(time.RFC3339, r.URL.Query().Get("from"))
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to parse from date: %s", err))
		}
	} else {
		// Default to last 7 days for project-level usage
		from = time.Now().Add(-7 * 24 * time.Hour)
	}

	if r.URL.Query().Get("to") != "" {
		to, err = time.Parse(time.RFC3339, r.URL.Query().Get("to"))
		if err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("failed to parse to date: %s", err))
		}
	} else {
		to = time.Now()
	}

	// Get aggregated usage metrics for the project (combined across all tasks)
	metrics, err := s.Store.GetAggregatedUsageMetrics(r.Context(), &store.GetAggregatedUsageMetricsQuery{
		AggregationLevel: aggregationLevel,
		UserID:           user.ID,
		ProjectID:        projectID,
		// No SpecTaskID - get combined usage for the whole project
		From: from,
		To:   to,
	})
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return metrics, nil
}

// triggerGoldenBuild godoc
// @Summary Trigger golden Docker cache build
// @Description Manually trigger a golden Docker cache build for a project
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 409 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/docker-cache/build [post]
func (s *HelixAPIServer) triggerGoldenBuild(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if s.goldenBuildService == nil {
		return nil, system.NewHTTPError500("golden build service not available")
	}

	err = s.goldenBuildService.TriggerManualGoldenBuild(r.Context(), project)
	if err != nil {
		return nil, &system.HTTPError{StatusCode: 409, Message: err.Error()}
	}

	return map[string]string{"message": "golden build triggered"}, nil
}

// cancelGoldenBuild godoc
// @Summary Cancel running golden Docker cache builds
// @Description Stop all running golden builds for a project
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 409 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/docker-cache/cancel [post]
func (s *HelixAPIServer) cancelGoldenBuild(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if s.goldenBuildService == nil {
		return nil, system.NewHTTPError500("golden build service not available")
	}

	err = s.goldenBuildService.CancelGoldenBuilds(r.Context(), project)
	if err != nil {
		return nil, &system.HTTPError{StatusCode: 409, Message: err.Error()}
	}

	return map[string]string{"message": "golden builds cancelled"}, nil
}

// deleteGoldenCacheFromSandboxes removes a project's golden Docker cache from
// every online sandbox. It returns how many sandboxes cleared it and a message
// per sandbox that failed.
func (s *HelixAPIServer) deleteGoldenCacheFromSandboxes(ctx context.Context, projectID string) (int, []string, error) {
	sandboxes, err := s.Store.ListSandboxInstances(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to list sandboxes: %w", err)
	}

	var errors []string
	deleted := 0
	for _, sb := range sandboxes {
		if sb.Status != "online" {
			continue
		}
		hydraClient := hydra.NewRevDialClient(s.connman, fmt.Sprintf("hydra-%s", sb.ID))
		deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := hydraClient.DeleteGoldenCache(deleteCtx, projectID)
		cancel()
		if err != nil {
			errors = append(errors, fmt.Sprintf("sandbox %s: %v", sb.ID, err))
		} else {
			deleted++
		}
	}
	return deleted, errors, nil
}

// deleteDockerCache godoc
// @Summary Clear golden Docker cache
// @Description Remove the golden Docker cache for a project from all sandboxes
// @Tags Projects
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/docker-cache [delete]
func (s *HelixAPIServer) deleteDockerCache(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	deleted, errors, err := s.deleteGoldenCacheFromSandboxes(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}
	if len(errors) > 0 && deleted == 0 {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to clear cache: %s", errors[0]))
	}

	if err := s.Store.DeleteGoldenBuilds(r.Context(), projectID); err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("Failed to reset docker cache status")
	}

	return map[string]string{"message": fmt.Sprintf("cache cleared on %d sandbox(es)", deleted)}, nil
}

// getDockerCacheZFSTree godoc
// @Summary Get ZFS snapshot/clone tree for project's Docker cache
// @Description Returns the ZFS snapshot and clone tree showing golden cache, snapshots, and active session clones.
// @Tags    projects
// @Produce json
// @Param   id path string true "Project ID"
// @Success 200 {object} types.ZFSTree
// @Router  /api/v1/projects/{id}/docker-cache/zfs-tree [get]
// @Security BearerAuth
func (s *HelixAPIServer) getDockerCacheZFSTree(_ http.ResponseWriter, r *http.Request) (*types.ZFSTree, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	project, err := s.Store.GetProject(r.Context(), projectID)
	if err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	err = s.authorizeUserToProject(r.Context(), user, project, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	sandboxes, err := s.Store.ListSandboxInstances(r.Context())
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list sandboxes: %v", err))
	}

	for _, sb := range sandboxes {
		if sb.Status != "online" {
			continue
		}
		hydraClient := hydra.NewRevDialClient(s.connman, fmt.Sprintf("hydra-%s", sb.ID))
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		tree, err := hydraClient.GetZFSTree(ctx, projectID)
		cancel()
		if err != nil {
			continue // try next sandbox
		}
		return tree, nil
	}

	// No sandbox available — return empty tree
	return &types.ZFSTree{Available: false}, nil
}

// PinnedProjectsResponse is the response body for pin/unpin endpoints
type PinnedProjectsResponse struct {
	PinnedProjectIDs []string `json:"pinned_project_ids"`
}

// pinProject godoc
// @Summary Pin a project
// @Description Pin a project for the current user so it appears at the top of the projects board
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} PinnedProjectsResponse
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/pin [post]
func (s *HelixAPIServer) pinProject(_ http.ResponseWriter, r *http.Request) (*PinnedProjectsResponse, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	// Only a project the caller can read may be pinned; "not found" either way
	// so the pin list is not an existence check on other tenants' projects.
	if err := s.authorizeUserToProjectByID(r.Context(), user, projectID, types.ActionGet); err != nil {
		return nil, system.NewHTTPError404("project not found")
	}

	userMeta, err := s.Store.EnsureUserMeta(r.Context(), types.UserMeta{ID: user.ID})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to load user meta: %v", err))
	}

	// Add project ID if not already pinned
	for _, id := range userMeta.Config.PinnedProjectIDs {
		if id == projectID {
			return &PinnedProjectsResponse{PinnedProjectIDs: userMeta.Config.PinnedProjectIDs}, nil
		}
	}
	userMeta.Config.PinnedProjectIDs = append(userMeta.Config.PinnedProjectIDs, projectID)

	if _, err := s.Store.UpdateUserMeta(r.Context(), *userMeta); err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to update user meta: %v", err))
	}

	return &PinnedProjectsResponse{PinnedProjectIDs: userMeta.Config.PinnedProjectIDs}, nil
}

// unpinProject godoc
// @Summary Unpin a project
// @Description Remove a project from the current user's pinned projects
// @Tags Projects
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Success 200 {object} PinnedProjectsResponse
// @Failure 401 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/{id}/pin [delete]
func (s *HelixAPIServer) unpinProject(_ http.ResponseWriter, r *http.Request) (*PinnedProjectsResponse, *system.HTTPError) {
	user := getRequestUser(r)
	projectID := getID(r)

	userMeta, err := s.Store.EnsureUserMeta(r.Context(), types.UserMeta{ID: user.ID})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to load user meta: %v", err))
	}

	// Remove project ID from pinned list
	updated := userMeta.Config.PinnedProjectIDs[:0]
	for _, id := range userMeta.Config.PinnedProjectIDs {
		if id != projectID {
			updated = append(updated, id)
		}
	}
	userMeta.Config.PinnedProjectIDs = updated

	if _, err := s.Store.UpdateUserMeta(r.Context(), *userMeta); err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to update user meta: %v", err))
	}

	return &PinnedProjectsResponse{PinnedProjectIDs: userMeta.Config.PinnedProjectIDs}, nil
}

// applyProject godoc
// @Summary Apply a project YAML
// @Description Idempotent upsert of a project from a declarative YAML spec
// @Tags Projects
// @Accept json
// @Produce json
// @Param request body types.ProjectApplyRequest true "Project apply request"
// @Success 200 {object} types.ProjectApplyResponse
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/projects/apply [put]
func (s *HelixAPIServer) applyProject(_ http.ResponseWriter, r *http.Request) (*types.ProjectApplyResponse, *system.HTTPError) {
	user := getRequestUser(r)
	if err := denyTaskCreationToConfinedKey(user); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	taskCreator, creatorErr := requestTurnProvenance(r.Context(), user)
	if creatorErr != nil {
		return nil, system.NewHTTPError403(creatorErr.Error())
	}

	var req types.ProjectApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}

	if req.Name == "" {
		return nil, system.NewHTTPError400("name is required")
	}

	// Validate repositories
	if err := req.Spec.ValidateRepositories(); err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	// Resolve org: if provided, verify membership; otherwise auto-resolve to user's only org
	orgID := req.OrganizationID
	if orgID != "" {
		// Org ID or name was provided - resolve it
		membership, err := s.authorizeOrgMember(r.Context(), user, orgID)
		if err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
		orgID = membership.OrganizationID // Normalize to ID (in case name was provided)
	} else {
		// No org specified - auto-resolve to user's only organization
		memberships, err := s.Store.ListOrganizationMemberships(r.Context(), &store.ListOrganizationMembershipsQuery{UserID: user.ID})
		if err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to list user organizations: %v", err))
		}
		if len(memberships) >= 1 {
			orgID = memberships[0].OrganizationID
		}
		// If len(memberships) == 0, orgID stays empty and project is user-scoped
	}

	// Idempotency: look up existing project by name + org/user
	var existingProjects []*types.Project
	var listErr error
	if orgID != "" {
		existingProjects, listErr = s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{OrganizationID: orgID})
	} else {
		existingProjects, listErr = s.Store.ListProjects(r.Context(), &store.ListProjectsQuery{UserID: user.ID})
	}
	if listErr != nil {
		return nil, system.NewHTTPError500(listErr.Error())
	}

	var project *types.Project
	for _, p := range existingProjects {
		if p.Name == req.Name {
			project = p
			break
		}
	}

	wasCreated := project == nil
	if wasCreated {
		project = &types.Project{
			ID:             system.GenerateProjectID(),
			Name:           req.Name,
			UserID:         user.ID,
			OrganizationID: orgID,
			Status:         "active",
		}
		if len(req.Spec.Tasks) > 0 {
			projectUser := *user
			projectUser.Admin = false
			if err := s.authorizeUserToProject(r.Context(), &projectUser, project, types.ActionCreate); err != nil {
				return nil, system.NewHTTPError403(err.Error())
			}
		}
	} else {
		// A name match in the org is not permission to change that project.
		if err := s.authorizeUserToProject(r.Context(), user, project, types.ActionUpdate); err != nil {
			return nil, system.NewHTTPError403(err.Error())
		}
		if len(req.Spec.Tasks) > 0 {
			if err := s.authorizeUserToProjectForTaskExecution(r.Context(), user, project.ID, types.ActionCreate); err != nil {
				return nil, system.NewHTTPError403(err.Error())
			}
		}
		if req.Spec.AutoStartBacklogTasks && !project.AutoStartBacklogTasks {
			if err := s.authorizeUserToProjectForTaskExecution(r.Context(), user, project.ID, types.ActionUpdate); err != nil {
				return nil, system.NewHTTPError403(err.Error())
			}
		}
	}

	// Authorize the agent app the apply will link or overwrite before writing
	// the project, so a refused app leaves no project or repository changes.
	var prevalidatedLinkedApp *types.App
	var prevalidatedExistingApp *types.App
	if req.Spec.Agent != nil {
		if req.AgentAppID != "" {
			linkedAgentApp, getErr := s.Store.GetApp(r.Context(), req.AgentAppID)
			if getErr != nil {
				if errors.Is(getErr, store.ErrNotFound) {
					return nil, system.NewHTTPError404("linked agent app not found")
				}
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to get linked agent app: %v", getErr))
			}
			// Linking an app as a project's DefaultHelixAppID grants project
			// editors ActionUpdate/ActionDelete on that app via
			// authorizeUserToApp, so linking requires ActionUpdate on the app.
			if authErr := s.authorizeUserToApp(r.Context(), user, linkedAgentApp, types.ActionUpdate); authErr != nil {
				if isOutsideTenant(authErr) {
					return nil, system.NewHTTPError404("linked agent app not found")
				}
				return nil, system.NewHTTPError403(authErr.Error())
			}
			if linkedAgentApp.OrganizationID != orgID {
				return nil, system.NewHTTPError400("linked agent app belongs to another organization")
			}
			prevalidatedLinkedApp = linkedAgentApp
		} else if !wasCreated && project.DefaultHelixAppID != "" {
			existingAgentApp, getErr := s.Store.GetApp(r.Context(), project.DefaultHelixAppID)
			if getErr != nil && !errors.Is(getErr, store.ErrNotFound) {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to get agent app: %v", getErr))
			}
			if existingAgentApp != nil {
				if authErr := s.authorizeUserToApp(r.Context(), user, existingAgentApp, types.ActionUpdate); authErr != nil {
					if isOutsideTenant(authErr) {
						return nil, system.NewHTTPError404("agent app not found")
					}
					return nil, system.NewHTTPError403(authErr.Error())
				}
				if existingAgentApp.OrganizationID != orgID {
					return nil, system.NewHTTPError400("linked agent app belongs to another organization")
				}
				prevalidatedExistingApp = existingAgentApp
			}
		}
	}

	// Resolve every repository before the project is written, so a rejected
	// repository never leaves a created or half-updated project behind.
	resolvedRepos := req.Spec.ResolvedRepositories()
	existingRepos := make([]*types.GitRepository, len(resolvedRepos))
	for i, repoSpec := range resolvedRepos {
		repo, err := s.findApplyRepositoryByURL(r.Context(), user, orgID, repoSpec.URL)
		if err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to look up repository %s: %v", repoSpec.URL, err))
		}
		if repo != nil {
			existingRepos[i] = repo
			continue
		}
		if s.gitRepositoryService == nil {
			return nil, system.NewHTTPError500("git repository service is not configured")
		}
		if err := s.gitProviderURLPolicy().ValidateURL(r.Context(), repoSpec.URL); err != nil {
			log.Warn().Err(err).Str("field", "repository url").Msg("rejected outbound URL")
			return nil, system.NewHTTPError400(fmt.Sprintf("repository %s is not an allowed destination", repoSpec.URL))
		}
	}

	// Apply spec fields
	if req.Spec.Description != "" {
		project.Description = req.Spec.Description
	}
	if len(req.Spec.Technologies) > 0 {
		project.Technologies = req.Spec.Technologies
	}
	if req.Spec.Guidelines != "" {
		project.Guidelines = req.Spec.Guidelines
	}
	if req.Spec.Startup != nil {
		// Prefer unified Script field, fall back to Install/Start for backward compatibility
		if req.Spec.Startup.Script != "" {
			project.StartupScriptYAML = req.Spec.Startup.Script // Store in database
			project.StartupInstall = ""                         // Clear legacy fields
			project.StartupStart = ""
		} else if req.Spec.Startup.Install != "" || req.Spec.Startup.Start != "" {
			// Synthesize script from legacy fields and store it
			project.StartupScriptYAML = synthesizeStartupScript(req.Spec.Startup.Install, req.Spec.Startup.Start)
			project.StartupInstall = req.Spec.Startup.Install
			project.StartupStart = req.Spec.Startup.Start
		}
		project.StartupScriptFromYAML = true
	}
	if req.Spec.AutoStartBacklogTasks {
		project.AutoStartBacklogTasks = true
	}
	if req.Spec.Kanban != nil && req.Spec.Kanban.WIPLimits != nil {
		if project.Metadata.BoardSettings == nil {
			project.Metadata.BoardSettings = &types.BoardSettings{}
		}
		project.Metadata.BoardSettings.WIPLimits = types.WIPLimits{
			Planning:       req.Spec.Kanban.WIPLimits.Planning,
			Implementation: req.Spec.Kanban.WIPLimits.Implementation,
			Review:         req.Spec.Kanban.WIPLimits.Review,
		}
	}

	if wasCreated {
		if _, err := s.Store.CreateProject(r.Context(), project); err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to create project: %v", err))
		}
	} else {
		if err := s.Store.UpdateProject(r.Context(), project); err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to update project: %v", err))
		}
	}

	// Attach repositories
	var primaryRepo *types.GitRepository
	for i, repoSpec := range resolvedRepos {
		// Find-or-create git repository by external URL (resolved above)
		repo := existingRepos[i]
		var err error
		repairedExistingRepo := false
		if repo == nil {
			// Derive a short human-readable name from the URL (e.g. "robot-hq" from
			// "https://github.com/binocarlos/robot-hq"). This name is used as the
			// workspace directory name inside the sandbox (/home/retro/work/<name>),
			// so it must never be the full URL string.
			repoName := strings.TrimSuffix(path.Base(repoSpec.URL), ".git")
			if repoName == "" || repoName == "." {
				repoName = repoSpec.URL
			}
			repo, err = s.gitRepositoryService.CreateRepository(r.Context(), &types.GitRepositoryCreateRequest{
				Name:           repoName,
				OwnerID:        user.ID,
				OrganizationID: orgID,
				RepoType:       types.GitRepositoryTypeCode,
				IsExternal:     true,
				ExternalURL:    repoSpec.URL,
				ExternalType:   externalRepositoryTypeForURL(repoSpec.URL),
				DefaultBranch:  repoSpec.DefaultBranch,
				CreatorName:    user.FullName,
				CreatorEmail:   user.Email,
			})
			if err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to create repository %s: %v", repoSpec.URL, err))
			}
			if repo.ExternalURL == "" || repo.CloneURL == "" || repo.LocalPath == "" {
				return nil, system.NewHTTPError500(fmt.Sprintf("created repository %s is incomplete", repoSpec.URL))
			}
		} else if repo.LocalPath == "" {
			if s.gitRepositoryService == nil {
				return nil, system.NewHTTPError500("git repository service is not configured")
			}
			var repairedRepo *types.GitRepository
			err = s.gitRepositoryService.WithRepoLock(repo.ID, func() error {
				var repairErr error
				repairedRepo, repairErr = s.gitRepositoryService.GetRepository(r.Context(), repo.ID)
				return repairErr
			})
			if err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to repair repository %s: %v", repoSpec.URL, err))
			}
			repo = repairedRepo
			repairedExistingRepo = true
		}
		if repairedExistingRepo && repo.ExternalType == "" {
			externalType := externalRepositoryTypeForURL(repoSpec.URL)
			if externalType != "" {
				repo, err = s.gitRepositoryService.UpdateRepository(r.Context(), repo.ID, &types.GitRepositoryUpdateRequest{
					ExternalType: externalType,
				}, "")
				if err != nil {
					return nil, system.NewHTTPError500(fmt.Sprintf("failed to repair repository provider %s: %v", repoSpec.URL, err))
				}
			}
		}
		if err := s.Store.AttachRepositoryToProject(r.Context(), project.ID, repo.ID); err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to attach repository %s: %v", repoSpec.URL, err))
		}
		if repoSpec.Primary {
			if err := s.Store.SetProjectPrimaryRepository(r.Context(), project.ID, repo.ID); err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to set primary repository: %v", err))
			}
			primaryRepo = repo
		}
	}

	// Write startup script to helix-specs branch in the primary repo.
	// For newly-created external repos (LocalPath == ""), trigger an async clone that
	// calls SaveStartupScriptToHelixSpecs once the clone completes.
	// For repos already cloned (LocalPath != ""), write the script synchronously.
	if primaryRepo != nil && req.Spec.Startup != nil {
		var startupScript string
		if req.Spec.Startup.Script != "" {
			startupScript = req.Spec.Startup.Script
		} else if req.Spec.Startup.Install != "" || req.Spec.Startup.Start != "" {
			startupScript = synthesizeStartupScript(req.Spec.Startup.Install, req.Spec.Startup.Start)
		}
		if startupScript != "" {
			userName := user.FullName
			userEmail := user.Email
			repoSvc := s.projectInternalRepoService

			if primaryRepo.LocalPath == "" {
				// Repo not yet cloned — trigger async clone; write startup script after clone succeeds.
				log.Info().Str("repo_id", primaryRepo.ID).Msg("Triggering async clone to initialize startup script in helix-specs")
				s.gitRepositoryService.CloneRepositoryAsync(primaryRepo, func(localPath string) {
					if _, err := repoSvc.SaveStartupScriptToHelixSpecs(localPath, startupScript, userName, userEmail); err != nil {
						log.Warn().Err(err).Str("repo_id", primaryRepo.ID).Msg("failed to write startup script to helix-specs after clone")
					} else {
						log.Info().Str("repo_id", primaryRepo.ID).Msg("Startup script written to helix-specs after async clone")
					}
				})
			} else {
				// Repo already cloned — write startup script synchronously.
				if _, err := repoSvc.SaveStartupScriptToHelixSpecs(primaryRepo.LocalPath, startupScript, userName, userEmail); err != nil {
					log.Warn().Err(err).Str("repo_id", primaryRepo.ID).Msg("failed to write startup script to helix-specs")
				}
			}
		}
	}

	// Seed Kanban tasks (idempotent by title — only creates tasks not already present)
	if len(req.Spec.Tasks) > 0 {
		existingTasks, err := s.Store.ListSpecTasks(r.Context(), &types.SpecTaskFilters{ProjectID: project.ID})
		if err != nil {
			return nil, system.NewHTTPError500(fmt.Sprintf("failed to list tasks: %v", err))
		}
		existingTitles := make(map[string]bool, len(existingTasks))
		for _, t := range existingTasks {
			existingTitles[t.Name] = true
		}
		for _, taskSpec := range req.Spec.Tasks {
			if taskSpec.Title == "" || existingTitles[taskSpec.Title] {
				continue
			}
			task := &types.SpecTask{
				ID:             system.GenerateUUID(),
				QueuedBy:       taskCreator,
				ProjectID:      project.ID,
				UserID:         user.ID,
				CreatedBy:      user.ID,
				OrganizationID: orgID,
				Name:           taskSpec.Title,
				Description:    taskSpec.Description,
				Status:         types.TaskStatusBacklog,
				Priority:       types.SpecTaskPriorityMedium,
				Type:           "task",
			}
			if err := s.Store.CreateSpecTask(r.Context(), task); err != nil {
				log.Warn().Err(err).Str("title", taskSpec.Title).Msg("failed to seed task")
			}
		}
	}

	// Create or update the project's agent app from the agent spec
	var agentAppID string
	if req.Spec.Agent != nil {
		agentSpec := req.Spec.Agent
		// Map runtime string → AgentType + CodeAgentRuntime.
		// When runtime is set, the agent runs inside a Zed desktop container (zed_external).
		// When omitted, a plain chat agent (helix_basic) is created.
		agentType, codeRuntime := projectAgentRuntimeToTypes(agentSpec.Runtime)

		// Default to api_key when the spec doesn't say otherwise. Claude Code
		// and Codex can legitimately carry "subscription"; everything else
		// must be api_key so GenerateZedMCPConfig writes agent.default_model
		// (start-zed-helix.sh greps for that literal key before launching Zed).
		credType := types.CodeAgentCredentialTypeAPIKey
		if (agentSpec.Credentials == "subscription" &&
			(codeRuntime == types.CodeAgentRuntimeClaudeCode || codeRuntime == types.CodeAgentRuntimeCodexCLI)) ||
			codeRuntime == types.CodeAgentRuntimeAntigravityCLI {
			credType = types.CodeAgentCredentialTypeSubscription
		}

		assistant := types.AssistantConfig{
			Name:                    agentSpec.Name,
			Model:                   agentSpec.Model,
			Provider:                agentSpec.Provider,
			AgentType:               agentType,
			CodeAgentRuntime:        codeRuntime,
			CodeAgentCredentialType: credType,
		}

		if codeRuntime == types.CodeAgentRuntimeGooseCode && agentSpec.Goose != nil {
			if httpErr := validateGooseAgentSpec(r.Context(), s.Store, orgID, resolvedRepos, agentSpec.Goose); httpErr != nil {
				return nil, httpErr
			}
			assistant.GooseRecipeRepoURL = agentSpec.Goose.RecipeRepoURL
			assistant.GooseRecipes = make([]types.AssistantGooseRecipe, len(agentSpec.Goose.Recipes))
			for i, r := range agentSpec.Goose.Recipes {
				assistant.GooseRecipes[i] = types.AssistantGooseRecipe{Name: r.Name, Path: r.Path}
			}
		}
		// zed_external runs as an agent (IsAgentMode), and the Apps UI
		// renders the model picker against generation_model / _provider —
		// not the top-level model / provider. Without mirroring the apply
		// spec into these fields too, the UI either shows blank or
		// whatever stale value was left behind by a previous app config.
		// Worse, the in-sandbox Zed config (GenerateZedMCPConfig) reads
		// generation_model when the runtime is api_key, so leaving it
		// empty means the agent boots with no model selected. Mirror the
		// spec's Provider/Model into the generation_model_* fields when
		// running zed_external; the smaller/reasoning slots stay empty
		// (helix-org doesn't expose them — operators can set them in the
		// Apps UI directly if they need a different split-brain model).
		if agentType == types.AgentTypeZedExternal {
			assistant.GenerationModel = agentSpec.Model
			assistant.GenerationModelProvider = agentSpec.Provider
		}
		if agentSpec.Tools != nil {
			assistant.WebSearch = types.AssistantWebSearch{Enabled: agentSpec.Tools.WebSearch}
			assistant.Browser = types.AssistantBrowser{Enabled: agentSpec.Tools.Browser}
			assistant.Calculator = types.AssistantCalculator{Enabled: agentSpec.Tools.Calculator}
		}
		if err := types.ValidateCodeAgentModelCompatibility(assistant); err != nil {
			return nil, system.NewHTTPError400(fmt.Sprintf("invalid agent configuration: %v", err))
		}

		appHelixConfig := types.AppHelixConfig{
			Name:             agentSpec.Name,
			Assistants:       []types.AssistantConfig{assistant},
			DefaultAgentType: agentType,
		}
		if agentType == types.AgentTypeZedExternal && agentSpec.Display != nil {
			appHelixConfig.ExternalAgentEnabled = true
			appHelixConfig.ExternalAgentConfig = &types.ExternalAgentConfig{
				Resolution:         agentSpec.Display.Resolution,
				DesktopType:        agentSpec.Display.DesktopType,
				DisplayRefreshRate: agentSpec.Display.FPS,
			}
		} else if agentType == types.AgentTypeZedExternal {
			appHelixConfig.ExternalAgentEnabled = true
		}

		var agentApp *types.App
		if req.AgentAppID != "" {
			agentApp = prevalidatedLinkedApp
			if len(agentApp.Config.Helix.Assistants) != 1 {
				return nil, system.NewHTTPError400("org-linked agent app must contain exactly one assistant")
			}
			project.DefaultHelixAppID = agentApp.ID
			if err := s.Store.UpdateProject(r.Context(), project); err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to link agent app to project: %v", err))
			}
		} else if project.DefaultHelixAppID != "" {
			agentApp = prevalidatedExistingApp
		}

		if req.AgentAppID != "" {
			agentAppID = agentApp.ID
		} else if agentApp != nil {
			if authErr := s.authorizeUserToApp(r.Context(), user, agentApp, types.ActionUpdate); authErr != nil {
				if isOutsideTenant(authErr) {
					return nil, system.NewHTTPError404("agent app not found")
				}
				return nil, system.NewHTTPError403(authErr.Error())
			}
			if agentApp.OrganizationID != orgID {
				return nil, system.NewHTTPError400("linked agent app belongs to another organization")
			}
			previousApp := *agentApp
			// Apply only owns name/runtime/provider/model/credentials/tools/
			// display/goose. User-edited skill config (MCPs, APIs, Zapier, …)
			// lives on the agent app via the Skills UI and must survive
			// re-apply — org-bot activation/restart calls ApplyProject on
			// every start, and wholesale-replacing Config.Helix used to wipe
			// those entries (so macroplane/etc. vanished after restart).
			if len(agentApp.Config.Helix.Assistants) > 0 {
				preserveAssistantSkillsFromExisting(&assistant, agentApp.Config.Helix.Assistants[0], agentSpec.Tools != nil)
				appHelixConfig.Assistants = []types.AssistantConfig{assistant}
			}
			// Same for display settings: only overwrite when the apply
			// spec supplied them; otherwise keep the operator's values.
			if agentSpec.Display == nil && agentApp.Config.Helix.ExternalAgentConfig != nil {
				appHelixConfig.ExternalAgentConfig = agentApp.Config.Helix.ExternalAgentConfig
			}
			agentApp.Config.Helix = appHelixConfig
			updatedApp, err := s.Store.UpdateApp(r.Context(), agentApp)
			if err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to update agent app: %v", err))
			}
			if err := s.syncOrgAgentProjectCodeAgentConfig(r.Context(), updatedApp); err != nil {
				if _, rollbackErr := s.Store.UpdateApp(context.WithoutCancel(r.Context()), &previousApp); rollbackErr != nil {
					return nil, system.NewHTTPError500(fmt.Sprintf("sync Org Bot execution config: %v; restore legacy App: %v", err, rollbackErr))
				}
				return nil, system.NewHTTPError500(fmt.Sprintf("sync Org Bot execution config: %v", err))
			}
			agentAppID = agentApp.ID
		} else {
			// AgentKind is left to the store's classifier: an apply spec always
			// produces a zed_external agent, so it lands as coding_agent and the
			// project can run spec tasks. Org-bot projects are not special-cased
			// here — the helix-org runtime reclassifies its own agent app to
			// org_agent after apply (see inProcHelixClient.ApplyProject).
			agentApp = &types.App{
				ID:             system.GenerateUUID(),
				Owner:          user.ID,
				OwnerType:      types.OwnerTypeUser,
				OrganizationID: orgID,
				Config: types.AppConfig{
					Helix: appHelixConfig,
				},
			}
			if _, err := s.Store.CreateApp(r.Context(), agentApp); err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to create agent app: %v", err))
			}
			agentAppID = agentApp.ID
			project.DefaultHelixAppID = agentApp.ID
			if err := s.Store.UpdateProject(r.Context(), project); err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to link agent app to project: %v", err))
			}
		}

		if agentApp != nil && agentType == types.AgentTypeZedExternal {
			codeAgentConfig, err := external_agent.MaterializeCodeAgentConfig(agentApp, nil)
			if err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to materialize project code-agent config: %v", err))
			}
			project.CodeAgentConfig = codeAgentConfig
			if err := s.Store.UpdateProject(r.Context(), project); err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to save project code-agent config: %v", err))
			}
		}
	}

	if !wasCreated {
		s.publishProjectConfigChanged(r.Context(), project.ID, configChangedFieldRepositories)
	}

	return &types.ProjectApplyResponse{
		ProjectID:  project.ID,
		Created:    wasCreated,
		AgentAppID: agentAppID,
	}, nil
}

func externalRepositoryTypeForURL(repoURL string) types.ExternalRepositoryType {
	parsed, err := url.Parse(repoURL)
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "github.com":
		return types.ExternalRepositoryTypeGitHub
	case "gitlab.com":
		return types.ExternalRepositoryTypeGitLab
	case "bitbucket.org":
		return types.ExternalRepositoryTypeBitbucket
	case "dev.azure.com":
		return types.ExternalRepositoryTypeADO
	default:
		if strings.HasSuffix(strings.ToLower(parsed.Hostname()), ".visualstudio.com") {
			return types.ExternalRepositoryTypeADO
		}
		return ""
	}
}

// preserveAssistantSkillsFromExisting copies skill / prompt fields from an
// existing assistant onto the apply-built assistant. ProjectAgentSpec does
// not declare MCPs, APIs, Zapier, knowledge, system prompt, etc. — those are
// configured out-of-band (Skills UI, agent settings). Without this merge,
// every ApplyProject update zeros them.
//
// toolsFromSpec is true when agentSpec.Tools was non-nil, in which case the
// apply path already set Browser/WebSearch/Calculator and those values win.
func preserveAssistantSkillsFromExisting(dst *types.AssistantConfig, src types.AssistantConfig, toolsFromSpec bool) {
	if dst == nil {
		return
	}
	dst.MCPs = src.MCPs
	dst.APIs = src.APIs
	dst.Zapier = src.Zapier
	dst.Email = src.Email
	dst.AzureDevOps = src.AzureDevOps
	dst.ProjectManager = src.ProjectManager
	dst.Knowledge = src.Knowledge
	dst.Tools = src.Tools
	dst.SystemPrompt = src.SystemPrompt
	dst.Description = src.Description
	dst.Avatar = src.Avatar
	dst.Image = src.Image
	dst.ConversationStarters = src.ConversationStarters
	dst.Memory = src.Memory
	dst.ContextLimit = src.ContextLimit
	dst.Temperature = src.Temperature
	dst.PresencePenalty = src.PresencePenalty
	dst.FrequencyPenalty = src.FrequencyPenalty
	dst.TopP = src.TopP
	dst.MaxTokens = src.MaxTokens
	dst.ReasoningEffort = src.ReasoningEffort
	dst.RAGSourceID = src.RAGSourceID
	dst.LoraID = src.LoraID
	dst.IsActionableTemplate = src.IsActionableTemplate
	dst.IsActionableHistoryLength = src.IsActionableHistoryLength
	dst.Tests = src.Tests
	// Reasoning / small model slots are not owned by ProjectAgentSpec
	// (org-bot apply only mirrors generation_model for zed_external).
	// Keep operator-tuned values.
	if dst.ReasoningModel == "" && src.ReasoningModel != "" {
		dst.ReasoningModel = src.ReasoningModel
		dst.ReasoningModelProvider = src.ReasoningModelProvider
		dst.ReasoningModelEffort = src.ReasoningModelEffort
	}
	if dst.SmallReasoningModel == "" && src.SmallReasoningModel != "" {
		dst.SmallReasoningModel = src.SmallReasoningModel
		dst.SmallReasoningModelProvider = src.SmallReasoningModelProvider
		dst.SmallReasoningModelEffort = src.SmallReasoningModelEffort
	}
	if dst.SmallGenerationModel == "" && src.SmallGenerationModel != "" {
		dst.SmallGenerationModel = src.SmallGenerationModel
		dst.SmallGenerationModelProvider = src.SmallGenerationModelProvider
	}
	if !toolsFromSpec {
		dst.WebSearch = src.WebSearch
		dst.Browser = src.Browser
		dst.Calculator = src.Calculator
	}
}

// synthesizeStartupScript builds a shell script from declarative startup fields
// (startup_install / startup_start) set via `helix apply -f project.yaml`.
// It is shown in the UI when no .helix/startup.sh exists in the git repo yet.
func synthesizeStartupScript(install, start string) string {
	var sb strings.Builder
	sb.WriteString("#!/bin/bash\nset -e\n")
	if install != "" {
		sb.WriteString("\n# Install dependencies\n")
		sb.WriteString(install)
		sb.WriteString("\n")
	}
	if start != "" {
		sb.WriteString("\n# Start services\n")
		sb.WriteString(start)
		sb.WriteString("\n")
	}
	return sb.String()
}

// projectAgentRuntimeToTypes maps the human-friendly runtime string from project.yaml
// to the internal AgentType + CodeAgentRuntime pair.
// When runtime is empty or unrecognised, defaults to claude_code (recommended: handles
// context compaction automatically, unlike Zed's built-in agent).
func projectAgentRuntimeToTypes(runtime string) (types.AgentType, types.CodeAgentRuntime) {
	switch runtime {
	case "zed", "zed_agent":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeZedAgent
	case "qwen_code":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeQwenCode
	case "gemini_cli":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeGeminiCLI
	case "codex_cli":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeCodexCLI
	case "antigravity_cli", "antigravity":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeAntigravityCLI
	case "goose_code":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeGooseCode
	case "opencode":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeOpenCode
	case "dsh", "deepseek_harness":
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeDeepSeekHarness
	default:
		// "claude_code" or empty/unrecognised → Claude Code CLI (default)
		return types.AgentTypeZedExternal, types.CodeAgentRuntimeClaudeCode
	}
}

// validateGooseAgentSpec checks the agent.goose block from a project YAML
// apply request: the recipe repo must be attached to the project (or
// resolvable as an org-scoped repo); recipe names must be unique; recipe
// paths must stay inside the repo (no ".." traversal).
func validateGooseAgentSpec(ctx context.Context, st store.Store, orgID string, resolvedRepos []types.ProjectRepositorySpec, goose *types.ProjectAgentGoose) *system.HTTPError {
	if goose == nil {
		return nil
	}

	// Resolve recipe_repo_url to a project-attached repo (or the primary
	// repo when omitted). The URL must match one of the project's attached
	// repos verbatim — we don't auto-attach here.
	if goose.RecipeRepoURL != "" {
		attached := false
		for _, r := range resolvedRepos {
			if r.URL == goose.RecipeRepoURL {
				attached = true
				break
			}
		}
		if !attached {
			return system.NewHTTPError400(fmt.Sprintf(
				"agent.goose.recipe_repo_url %q must also appear in the project's repositories list — attach the recipe repo to the project first",
				goose.RecipeRepoURL,
			))
		}
		// And the repo must already exist in the GitRepository table for
		// this org; CreateGitRepository in the apply loop above will set
		// it up if missing, so this check is mostly belt-and-braces for
		// projects where the apply order matters.
		if _, err := st.GetGitRepositoryByExternalURL(ctx, orgID, goose.RecipeRepoURL); err != nil && err != store.ErrNotFound {
			return system.NewHTTPError500(fmt.Sprintf("failed to look up recipe repo %s: %v", goose.RecipeRepoURL, err))
		}
	} else if len(resolvedRepos) == 0 {
		return system.NewHTTPError400("agent.goose.recipes requires at least one repository to be attached to the project, or agent.goose.recipe_repo_url to be set")
	}

	seen := make(map[string]bool, len(goose.Recipes))
	for _, recipe := range goose.Recipes {
		if recipe.Name == "" {
			return system.NewHTTPError400("agent.goose.recipes: each recipe needs a non-empty name")
		}
		if recipe.Path == "" {
			return system.NewHTTPError400(fmt.Sprintf("agent.goose.recipes[%s]: path is required", recipe.Name))
		}
		if seen[recipe.Name] {
			return system.NewHTTPError400(fmt.Sprintf("agent.goose.recipes: duplicate recipe name %q", recipe.Name))
		}
		seen[recipe.Name] = true

		// Containment check — paths are repo-relative, must stay inside.
		cleaned := filepath.Clean(recipe.Path)
		if strings.HasPrefix(cleaned, "..") || strings.HasPrefix(cleaned, "/") || cleaned == "." {
			return system.NewHTTPError400(fmt.Sprintf(
				"agent.goose.recipes[%s]: path %q must be a relative path inside the recipe repo (no leading / or ..)",
				recipe.Name, recipe.Path,
			))
		}
	}
	return nil
}
