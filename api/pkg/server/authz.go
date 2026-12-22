package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// orgAuthorizer builds an org authorizer over the server's store. The org
// authorization logic lives in api/pkg/orgstore (shared with downstream
// services); these methods delegate to it so there is a single implementation.
func (apiServer *HelixAPIServer) orgAuthorizer() *orgstore.Authorizer {
	return orgstore.NewAuthorizer(apiServer.Store)
}

// authorizeOrgOwner checks if the user is an owner of the organization.
func (apiServer *HelixAPIServer) authorizeOrgOwner(ctx context.Context, user *types.User, orgID string) (*types.OrganizationMembership, error) {
	return apiServer.orgAuthorizer().AuthorizeOrgOwner(ctx, user, orgID)
}

// authorizeOrgMember checks if the user is a member of the organization.
func (apiServer *HelixAPIServer) authorizeOrgMember(ctx context.Context, user *types.User, orgID string) (*types.OrganizationMembership, error) {
	return apiServer.orgAuthorizer().AuthorizeOrgMember(ctx, user, orgID)
}

func (apiServer *HelixAPIServer) resolveOrgID(ctx context.Context, orgRef string) (string, error) {
	if orgRef == "" {
		return "", fmt.Errorf("organization ID is required")
	}

	org, err := apiServer.lookupOrg(ctx, orgRef)
	if err != nil {
		return "", err
	}

	return org.ID, nil
}

// authorizeUserToAppAccessGrants checks if the user is a member of the organization or the app owner
// and has the necessary permissions to perform the action on the access grant
func (apiServer *HelixAPIServer) authorizeUserToAppAccessGrants(ctx context.Context, user *types.User, app *types.App, action types.Action) error {
	if err := denyAccessGrantsToScopedKey(user); err != nil {
		return err
	}

	// Check if user is a member of the org
	orgMembership, err := apiServer.authorizeOrgMember(ctx, user, app.OrganizationID)
	if err != nil {
		return err
	}

	// App owner can always access the app
	if user.ID == app.Owner {
		return nil
	}

	// Org owner can always access the app
	if orgMembership.Role == types.OrganizationRoleOwner {
		return nil
	}

	return apiServer.authorizeUserToResource(ctx, user, app.OrganizationID, app.ID, types.ResourceAccessGrants, action)
}

// authorizeUserToApp checks if a user has access to an app
// This is a server-level method that centralizes the authorization logic
func (apiServer *HelixAPIServer) authorizeUserToApp(ctx context.Context, user *types.User, app *types.App, action types.Action) error {
	// Scope check first: the owner and org-owner shortcuts below would
	// otherwise let a project-scoped key reach any app its owner can.
	if err := apiServer.enforceKeyAppScope(ctx, user, app, action); err != nil {
		return err
	}

	// If the organization ID is not set and the user is not the app owner, then error
	if app.OrganizationID == "" {
		// This is the old style app logic, where the app is owned by a user and optionally made global

		// If the user is the owner of the app, they can access it
		if callerOwns(user, app.Owner, "") {
			return nil
		}

		// If the app is global, the user can access it
		if app.Global {
			// But only admins can update or delete global apps
			if action == types.ActionUpdate || action == types.ActionDelete {
				if !isAdmin(user) {
					return fmt.Errorf("only admin users can update or delete global apps")
				}
			}

			// If the app is global, the user can access it
			return nil
		}

		// Otherwise the user is not allowed to access the app
		return errNotAppOwner
	}

	// If organization ID is set, authorize the user against the organization
	orgMembership, err := apiServer.authorizeOrgMember(ctx, user, app.OrganizationID)
	if err != nil {
		return err
	}

	// App owner can always access the app
	if user.ID == app.Owner {
		return nil
	}

	// Org owner can always access the app
	if orgMembership.Role == types.OrganizationRoleOwner {
		return nil
	}

	err = apiServer.authorizeUserToResource(ctx, user, app.OrganizationID, app.ID, types.ResourceApplication, action)
	if err == nil {
		return nil
	}

	// List all projects in the org and check if the app is referenced by any project
	// the user has access to. We can't filter by UserID here because that only matches
	// the project owner, not users who were granted access via RBAC.
	projects, err := apiServer.Store.ListProjects(ctx, &store.ListProjectsQuery{
		OrganizationID: app.OrganizationID,
	})
	if err != nil {
		return err
	}

	for _, project := range projects {
		if project.DefaultHelixAppID != app.ID &&
			project.ProjectManagerHelixAppID != app.ID &&
			project.PullRequestReviewerHelixAppID != app.ID {
			continue
		}
		// App is referenced by this project — the user needs the same action on
		// the project: reading a project must not grant editing its apps.
		if err := apiServer.authorizeUserToProject(ctx, user, project, action); err == nil {
			return nil
		}
	}

	return fmt.Errorf("user does not have access to the app")
}

// authorizeUserToProjectByID helper function to authorize a user to a project by ID, used
// for RBAC for project sub-resources such as spec-driven tasks, work sessions, etc
func (apiServer *HelixAPIServer) authorizeUserToProjectByID(ctx context.Context, user *types.User, projectID string, action types.Action) error {
	if projectID == "" {
		return fmt.Errorf("project ID is required")
	}

	project, err := apiServer.Store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}

	return apiServer.authorizeUserToProject(ctx, user, project, action)
}

// authorizeUserToProjectForTaskExecution applies ordinary project RBAC even
// when the caller is a platform administrator. Administrators can inspect tasks,
// but must hold the same project access as any other user before
// launching work inside one.
func (apiServer *HelixAPIServer) authorizeUserToProjectForTaskExecution(ctx context.Context, user *types.User, projectID string, action types.Action) error {
	if user == nil {
		return fmt.Errorf("user is required")
	}
	projectUser := *user
	projectUser.Admin = false
	return apiServer.authorizeUserToProjectByID(ctx, &projectUser, projectID, action)
}

func (apiServer *HelixAPIServer) authorizeSpecTaskExecutionAs(ctx context.Context, task *types.SpecTask, userID string) error {
	user, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: userID})
	if err != nil {
		return permanentTaskExecutionDenial(err)
	}
	if user == nil {
		return fmt.Errorf("%w: task execution user not found", services.ErrTaskExecutionUnauthorized)
	}
	if err := user.AccountAccessError(); err != nil {
		return permanentTaskExecutionDenial(err)
	}
	return permanentTaskExecutionDenial(apiServer.authorizeUserToProjectForTaskExecution(ctx, user, task.ProjectID, types.ActionUpdate))
}

func permanentTaskExecutionDenial(err error) error {
	if err == nil {
		return nil
	}
	var accountDenied types.AccountAccessDenied
	if errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, orgstore.ErrAccessDenied) ||
		errors.Is(err, orgstore.ErrKeyOrgScope) ||
		errors.Is(err, errProjectScopedKey) ||
		errors.Is(err, errNotProjectOwner) ||
		errors.As(err, &accountDenied) {
		return fmt.Errorf("%w: %w", services.ErrTaskExecutionUnauthorized, err)
	}
	return err
}

func (apiServer *HelixAPIServer) authorizeUserToProjectForTaskRead(ctx context.Context, user *types.User, projectID string, action types.Action) error {
	project, err := apiServer.Store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if err := enforceKeyProjectScope(user, project.ID); err != nil {
		return err
	}
	if err := orgstore.EnforceKeyOrgScope(user, project.OrganizationID); err != nil {
		return err
	}
	if user != nil && user.Admin && user.OrganizationID == "" && user.ProjectID == "" && user.SessionID == "" {
		return nil
	}
	return apiServer.authorizeUserToProject(ctx, user, project, action)
}

// errProjectScopedKey is returned when a project-scoped credential is used
// against a different project.
var errProjectScopedKey = errors.New("credential is scoped to another project")

// enforceKeyProjectScope confines a project-scoped credential to its own
// project.
//
// Sandbox agents authenticate with a session key minted for one spec task
// (services.GetOrCreateSessionAPIKey). That key carries the task's project but
// belongs to the human who created the task, so plain user RBAC answers "may
// this user reach that project?" — true for every project they are a member
// of. Without this check an agent can read and write artifacts, tasks and
// other project sub-resources belonging to projects it was never dispatched
// to.
//
// Only credentials that carry a project are constrained here. Keycloak
// sessions and ordinary user keys leave User.ProjectID empty and are
// unaffected; session keys minted for work with no project are confined to
// their own session by enforceKeySessionScope.
func enforceKeyProjectScope(user *types.User, projectID string) error {
	if user == nil || user.ProjectID == "" || user.ProjectID == projectID {
		return nil
	}
	return fmt.Errorf("%w: key is scoped to project %s, request targets %s", errProjectScopedKey, user.ProjectID, projectID)
}

// errSessionScopedKey is returned when a key minted for one session (and no
// project) is used against another session.
var errSessionScopedKey = errors.New("credential is scoped to another session")

// enforceKeySessionScope confines a project-scoped credential to sessions of
// its own project (and to the session it was minted for), and a key minted
// for a session outside any project (a plain chat's desktop, a helix-org
// worker) to that one session: it belongs to the session's owner, so
// without this it would read every other session the owner has.
func enforceKeySessionScope(user *types.User, session *types.Session) error {
	if user == nil {
		return nil
	}
	if user.TaskConfined {
		if user.SessionID != "" && session.ID == user.SessionID {
			return nil
		}
		return enforceKeyTaskScope(user, session.Metadata.SpecTaskID)
	}
	if user.ProjectID == "" {
		if user.SessionID != "" && session.ID != user.SessionID {
			return fmt.Errorf("%w: key is scoped to session %s, request targets %s", errSessionScopedKey, user.SessionID, session.ID)
		}
		return nil
	}
	if user.SessionID != "" && session.ID == user.SessionID {
		return nil
	}
	projectID := session.ProjectID
	if projectID == "" {
		projectID = session.Metadata.ProjectID
	}
	if projectID == user.ProjectID {
		return nil
	}
	return fmt.Errorf("%w: key is scoped to project %s, session %s is outside it", errProjectScopedKey, user.ProjectID, session.ID)
}

// errTaskConfinedKey is returned when a task-confined key reaches outside
// its spec task. Such a caller is outside the object's tenant as far as the
// key is concerned (isOutsideTenant): it gets 404, as for an unknown id.
var errTaskConfinedKey = errors.New("credential is confined to another spec task")

// enforceKeyTaskScope confines a task-confined key to its own spec task.
//
// A spec task created with confine_agent_key gets session keys carrying
// ApiKey.TaskConfined (services.GetOrCreateSessionAPIKey). The project scope
// alone lets such a key reach every task and session of its project; that is
// too wide when the project runs lanes that must not reach each other (a
// finder lane must not message or pre-create its verifier's work). specTaskID
// is the task the request targets, "" for none. A confined key without a task
// of its own reaches nothing (fail closed).
func enforceKeyTaskScope(user *types.User, specTaskID string) error {
	if user == nil || !user.TaskConfined {
		return nil
	}
	if user.SpecTaskID != "" && specTaskID == user.SpecTaskID {
		return nil
	}
	return fmt.Errorf("%w: key is confined to spec task %s, request targets %q", errTaskConfinedKey, user.SpecTaskID, specTaskID)
}

// errTaskConfinedKeyCreate refuses spec task creation to a task-confined key.
var errTaskConfinedKeyCreate = errors.New("a task-confined key cannot create spec tasks")

// denyTaskCreationToConfinedKey refuses every spec task creation path (from a
// prompt, clone, quick-create, project spec apply) to a task-confined key: a
// lane that could create tasks could pre-create the work of the lane meant to
// check it.
func denyTaskCreationToConfinedKey(user *types.User) error {
	if user != nil && user.TaskConfined {
		return errTaskConfinedKeyCreate
	}
	return nil
}

// errTaskConfinedKeyProject refuses project mutations to a task-confined key.
var errTaskConfinedKeyProject = errors.New("a task-confined key cannot change its project")

// denyProjectMutationToConfinedKey refuses changing the project itself
// (settings, repositories, secrets, web service, move, delete) to a
// task-confined key. Writing project files, artifacts and git stays allowed.
func denyProjectMutationToConfinedKey(user *types.User) error {
	if user != nil && user.TaskConfined {
		return errTaskConfinedKeyProject
	}
	return nil
}

// errTaskConfinedKeyOrg refuses the helix-org surface to a task-confined key.
var errTaskConfinedKeyOrg = errors.New("a task-confined key cannot use helix-org")

// errScopedKeyOrgWiring refuses org-wide REST mutations made with a project- or
// session-scoped key, even when the key's owner is an org owner or admin. A bot
// changes that wiring through its helix MCP tools, which check its tool grants.
var errScopedKeyOrgWiring = errors.New("project- and session-scoped keys cannot change org-wide settings, triggers, processors or assets over REST, even when the key's owner is an organization owner or admin; bots must use their helix MCP tools instead (create_trigger, create_processor, update_processor, delete_processor, asset tools)")

// denyHelixOrgToConfinedKey refuses the org graph (bots, chat, activations,
// topics, processors, settings, Slack, the org MCP) to a task-confined key:
// an org Bot acts on its own authority across the organization, so reaching
// one would carry the key past its task.
func denyHelixOrgToConfinedKey(user *types.User) error {
	if user != nil && user.TaskConfined {
		return errTaskConfinedKeyOrg
	}
	return nil
}

// authorizeUserToSpecTask checks access to a spec task through its project;
// a task-confined key reaches only its own task.
func (apiServer *HelixAPIServer) authorizeUserToSpecTask(ctx context.Context, user *types.User, specTask *types.SpecTask, action types.Action) error {
	if err := enforceKeyTaskScope(user, specTask.ID); err != nil {
		return err
	}
	if action != types.ActionGet && action != types.ActionList {
		return apiServer.authorizeUserToProjectForTaskExecution(ctx, user, specTask.ProjectID, action)
	}
	return apiServer.authorizeUserToProjectForTaskRead(ctx, user, specTask.ProjectID, action)
}

// scopeSpecTaskFiltersToKey confines a task listing to the caller's own task
// when it holds a task-confined key.
func scopeSpecTaskFiltersToKey(user *types.User, filters *types.SpecTaskFilters) {
	if user == nil || !user.TaskConfined {
		return
	}
	filters.ID = user.SpecTaskID
	if filters.ID == "" {
		filters.FilterProjectIDs = true
		filters.ProjectIDs = nil
	}
}

// enforceKeyAppScope confines a project-scoped credential to the apps its
// project uses: the project's configured apps and the app of the session the
// key was minted for. Global apps stay readable, as they are for everyone.
func (apiServer *HelixAPIServer) enforceKeyAppScope(ctx context.Context, user *types.User, app *types.App, action types.Action) error {
	if user == nil || user.ProjectID == "" {
		return nil
	}
	readOnly := action == types.ActionGet || action == types.ActionList || action == types.ActionUseAction
	// The project's agents (and their triggers) serve every task of the
	// project: changing them is a project change.
	if !readOnly {
		if err := denyProjectMutationToConfinedKey(user); err != nil {
			return err
		}
	}
	if app.OrganizationID == "" && app.Global && readOnly {
		return nil
	}
	project, err := apiServer.Store.GetProject(ctx, user.ProjectID)
	if err != nil {
		return fmt.Errorf("%w: %v", errProjectScopedKey, err)
	}
	return apiServer.keyProjectAppScope(ctx, user, project, app, action)
}

// keyProjectAppScope is enforceKeyAppScope with the key's project already
// loaded, for callers checking many apps.
func (apiServer *HelixAPIServer) keyProjectAppScope(ctx context.Context, user *types.User, project *types.Project, app *types.App, action types.Action) error {
	readOnly := action == types.ActionGet || action == types.ActionList || action == types.ActionUseAction
	if app.OrganizationID == "" && app.Global && readOnly {
		return nil
	}
	if project.DefaultHelixAppID == app.ID ||
		project.ProjectManagerHelixAppID == app.ID ||
		project.PullRequestReviewerHelixAppID == app.ID {
		return nil
	}
	if readOnly && user.SessionID != "" {
		session, err := apiServer.Store.GetSession(ctx, user.SessionID)
		if err == nil && session.ParentApp == app.ID {
			return nil
		}
	}
	return fmt.Errorf("%w: key is scoped to project %s, app %s is not used by it", errProjectScopedKey, user.ProjectID, app.ID)
}

// enforceKeyRepositoryScope confines a project-scoped credential to the
// repositories attached to its project.
func (apiServer *HelixAPIServer) enforceKeyRepositoryScope(ctx context.Context, user *types.User, repository *types.GitRepository) error {
	if user == nil || user.ProjectID == "" {
		return nil
	}
	links, err := apiServer.Store.ListProjectRepositories(ctx, &types.ListProjectRepositoriesQuery{
		ProjectID:    user.ProjectID,
		RepositoryID: repository.ID,
	})
	if err != nil {
		return fmt.Errorf("%w: %v", errProjectScopedKey, err)
	}
	for _, link := range links {
		if link.RepositoryID == repository.ID {
			return nil
		}
	}
	return fmt.Errorf("%w: key is scoped to project %s, repository %s is not attached to it", errProjectScopedKey, user.ProjectID, repository.ID)
}

// callerOwns reports whether user owns a resource (ownerID) of organization
// orgID ("" for none) and holds a credential whose organization scope
// reaches it. Every owner shortcut goes through it: an org-scoped key
// (orgstore.EnforceKeyOrgScope) must not carry its owner's ownership into
// their other organizations or onto their personal resources.
func callerOwns(user *types.User, ownerID, orgID string) bool {
	return user != nil && user.ID != "" && ownerID == user.ID && orgstore.EnforceKeyOrgScope(user, orgID) == nil
}

// isAgentScopedKey reports whether the caller authenticated with a key minted
// for a project, session or spec task, as handed to sandbox agents.
func isAgentScopedKey(user *types.User) bool {
	return user != nil && (user.ProjectID != "" || user.SessionID != "" || user.SpecTaskID != "" || user.TaskConfined)
}

// errAgentKeyDecision is returned when a project- or session-scoped key tries
// to take a decision reserved for a human: approving its own pull requests or
// completion, or enabling auto-approval.
var errAgentKeyDecision = errors.New("this decision cannot be made with a project- or session-scoped key")

// denyAccessGrantsToScopedKey refuses access-grant management to a
// project-scoped credential: changing who may reach a resource is never part
// of the work such a key is minted for.
func denyAccessGrantsToScopedKey(user *types.User) error {
	if user == nil || user.ProjectID == "" {
		return nil
	}
	return fmt.Errorf("%w: project-scoped keys cannot manage access grants", errProjectScopedKey)
}

func (apiServer *HelixAPIServer) authorizeUserToProject(ctx context.Context, user *types.User, project *types.Project, action types.Action) error {
	// Scope check first: a project-scoped key must not reach another project
	// even when its owner would otherwise be authorized.
	if err := enforceKeyProjectScope(user, project.ID); err != nil {
		return err
	}

	// If the organization ID is not set and the user is not the project owner, then error
	if project.OrganizationID == "" {
		// This is the old style project logic, where the project is owned by a user and optionally made global

		// If the user is the owner of the project, they can access it
		if callerOwns(user, project.UserID, "") {
			return nil
		}

		// Otherwise the user is not allowed to access the project
		return errNotProjectOwner
	}

	// If organization ID is set, authorize the user against the organization
	orgMembership, err := apiServer.authorizeOrgMember(ctx, user, project.OrganizationID)
	if err != nil {
		return err
	}

	// Project owner can always access the project (they still have to have
	// org membership)
	if user.ID == project.UserID {
		return nil
	}

	// Org owner can always access the app
	if orgMembership.Role == types.OrganizationRoleOwner {
		return nil
	}
	if project.Metadata.OrgMembersAccess && (action == types.ActionGet || action == types.ActionList || action == types.ActionUseAction) {
		return nil
	}

	return apiServer.authorizeUserToResource(ctx, user, project.OrganizationID, project.ID, types.ResourceProject, action)
}

// errNotAppOwner refuses a personal (org-less) app to anyone but its owner.
var errNotAppOwner = errors.New("user is not the owner of the app")

// errNotProjectOwner refuses a personal (org-less) project to anyone but its
// owner.
var errNotProjectOwner = errors.New("user is not the owner of the project")

// isOutsideTenant reports whether an authorization error means the caller is
// outside the resource's tenant: not a member of its organization, holding a
// key scoped to another organization or project, or not the owner of a
// personal resource. Such callers get the same 404 as for a resource that
// does not exist, so a status code cannot reveal that another tenant's ID is
// real. Members refused by role or grant are inside the tenant and get 403.
func isOutsideTenant(err error) bool {
	return errors.Is(err, store.ErrNotFound) || errors.Is(err, orgstore.ErrKeyOrgScope) ||
		errors.Is(err, errProjectScopedKey) || errors.Is(err, errNotAppOwner) ||
		errors.Is(err, errNotProjectOwner) || errors.Is(err, errNotRepositoryOwner) ||
		errors.Is(err, errTaskConfinedKey)
}

// writeSpecTaskAuthzError answers a failed project authorization for a spec
// task the caller addressed by ID: 404 "task not found" from outside the
// tenant (as for an unknown ID), 403 for a member without access.
func writeSpecTaskAuthzError(w http.ResponseWriter, err error) {
	if isOutsideTenant(err) {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	log.Debug().Err(err).Msg("spec task access refused")
	http.Error(w, "not authorized to access this task", http.StatusForbidden)
}

// specTaskAuthzHTTPError is writeSpecTaskAuthzError for handlers that
// return a *system.HTTPError.
func specTaskAuthzHTTPError(err error) *system.HTTPError {
	if isOutsideTenant(err) {
		return system.NewHTTPError404("task not found")
	}
	log.Debug().Err(err).Msg("spec task access refused")
	return system.NewHTTPError403("not authorized to access this task")
}

// errNotRepositoryOwner refuses a personal (org-less) repository to anyone but
// its owner.
var errNotRepositoryOwner = errors.New("user is not the owner of the repository")

// writeRepositoryAuthzError answers a failed authorizeUserToRepository: a
// caller outside the repository's tenant (not a member of its org, a key
// scoped to another org or project, or not the owner of a personal repository)
// gets the same 404 as for a repository that does not exist; an org member
// without a grant gets 403. Neither carries the internal error text.
func writeRepositoryAuthzError(w http.ResponseWriter, err error) {
	switch {
	case isOutsideTenant(err):
		http.Error(w, "repository not found", http.StatusNotFound)
	default:
		log.Debug().Err(err).Msg("repository access refused")
		http.Error(w, "not authorized to access this repository", http.StatusForbidden)
	}
}

// RepositoryAuthorizer decides whether user may perform action on repository;
// authorizeUserToRepository is the implementation handed to MCP backends.
type RepositoryAuthorizer func(ctx context.Context, user *types.User, repository *types.GitRepository, action types.Action) error

func (apiServer *HelixAPIServer) authorizeUserToRepository(ctx context.Context, user *types.User, repository *types.GitRepository, action types.Action) error {
	// Scope check first: the owner and org-owner shortcuts below would
	// otherwise let a project-scoped key reach any repository its owner can.
	if err := apiServer.enforceKeyRepositoryScope(ctx, user, repository); err != nil {
		return err
	}

	// If the organization ID is not set, only the owner can access
	if repository.OrganizationID == "" {
		if callerOwns(user, repository.OwnerID, "") {
			return nil
		}
		return errNotRepositoryOwner
	}

	// If organization ID is set, authorize the user against the organization
	orgMembership, err := apiServer.authorizeOrgMember(ctx, user, repository.OrganizationID)
	if err != nil {
		return err
	}

	// Repository owner can always access the repository (they still have to have
	// org membership)
	if user.ID == repository.OwnerID {
		return nil
	}

	// Org owner can always access the repository
	if orgMembership.Role == types.OrganizationRoleOwner {
		return nil
	}

	err = apiServer.authorizeUserToResource(ctx, user, repository.OrganizationID, repository.ID, types.ResourceGitRepository, action)
	if err == nil {
		return nil
	}

	// List all projects in the org and check if the repository is attached to any project
	// the user has access to. We can't filter by UserID here because that only matches
	// the project owner, not users who were granted access via RBAC.
	projects, err := apiServer.Store.ListProjects(ctx, &store.ListProjectsQuery{
		OrganizationID: repository.OrganizationID,
	})
	if err != nil {
		return err
	}

	for _, project := range projects {
		projectRepositories, err := apiServer.Store.ListProjectRepositories(ctx, &types.ListProjectRepositoriesQuery{
			ProjectID:    project.ID,
			RepositoryID: repository.ID,
		})
		if err != nil {
			return err
		}
		for _, projectRepository := range projectRepositories {
			if projectRepository.RepositoryID == repository.ID {
				// Repo is attached to this project — check if user has access to the project
				if err := apiServer.authorizeUserToProject(ctx, user, project, action); err == nil {
					return nil
				}
			}
		}
	}

	return fmt.Errorf("user does not have access to the repository")
}

func (apiServer *HelixAPIServer) authorizeUserToSession(ctx context.Context, user *types.User, session *types.Session, action types.Action) error {
	// Scope check first: the owner and org-owner shortcuts below would
	// otherwise let a project-scoped key read its owner's sessions in other
	// projects and their chats outside any project.
	if err := enforceKeySessionScope(user, session); err != nil {
		return err
	}
	taskMutation := action != types.ActionGet && action != types.ActionList
	adminTaskRead := user != nil && user.Admin
	if session.Metadata.SpecTaskID != "" && (taskMutation || adminTaskRead) {
		if err := enforceKeyTaskScope(user, session.Metadata.SpecTaskID); err != nil {
			return err
		}
		task, err := apiServer.Store.GetSpecTask(ctx, session.Metadata.SpecTaskID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) && session.ProjectID != "" {
				if taskMutation {
					return apiServer.authorizeUserToProjectForTaskExecution(ctx, user, session.ProjectID, action)
				}
				return apiServer.authorizeUserToProjectForTaskRead(ctx, user, session.ProjectID, action)
			}
			return err
		}
		return apiServer.authorizeUserToSpecTask(ctx, user, task, action)
	}

	// If the organization ID is not set and the user is not the project owner, then error
	if session.OrganizationID == "" {
		// This is the old style project logic, where the project is owned by a user and optionally made global

		// If the user is the owner of the project, they can access it
		if callerOwns(user, session.Owner, "") {
			return nil
		}

		// Otherwise the user is not allowed to access the app
		return errNotAppOwner
	}

	// If organization ID is set, authorize the user against the organization
	orgMembership, err := apiServer.authorizeOrgMember(ctx, user, session.OrganizationID)
	if err != nil {
		return err
	}

	// Project owner can always access the project (they still have to have
	// org membership)
	if user.ID == session.Owner {
		return nil
	}

	// Org owner can always access the app
	if orgMembership.Role == types.OrganizationRoleOwner {
		return nil
	}

	if session.ProjectID == "" {
		return fmt.Errorf("not authorized to access session without a project")
	}

	project, err := apiServer.Store.GetProject(ctx, session.ProjectID)
	if err != nil {
		return err
	}
	return apiServer.authorizeUserToProject(ctx, user, project, projectSessionAction(project, action))
}

// projectSessionAction is the project action that grants action on one of the
// project's sessions: in a project open to org members (helix-org Bot
// projects), any member who can read it may also send messages.
func projectSessionAction(project *types.Project, action types.Action) types.Action {
	if project.Metadata.OrgMembersAccess && action == types.ActionUpdate {
		return types.ActionGet
	}
	return action
}

// authorizeUserToResource evaluates the user's team + direct access grants for a
// resource. Delegates to the shared orgstore authorizer.
func (apiServer *HelixAPIServer) authorizeUserToResource(ctx context.Context, user *types.User, orgID, resourceID string, resourceType types.Resource, action types.Action) error {
	return apiServer.orgAuthorizer().AuthorizeUserToResource(ctx, user, orgID, resourceID, resourceType, action)
}
