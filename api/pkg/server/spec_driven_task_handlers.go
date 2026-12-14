// Spec-driven task handlers with audit logging integration
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/sandbox"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// populateQueueReasons fills task.QueueReason for any tasks in the slice that are
// in a queued state (queued_spec_generation / queued_implementation), explaining
// why the orchestrator is holding them queued. The reason is transient and
// recomputed on every read (it changes as the WIP queue drains), so it is never
// persisted. It shares the exact gate logic used by the orchestrator via
// services.PlanningQueueReason / services.ImplementationQueueReason.
func (s *HelixAPIServer) populateQueueReasons(ctx context.Context, projectID string, tasks []*types.SpecTask) {
	if projectID == "" {
		return
	}

	// Fast path: only do the extra loads if something is actually queued.
	hasQueued := false
	hasQueuedImplementation := false
	for _, t := range tasks {
		if t.Status == types.TaskStatusQueuedSpecGeneration || t.Status == types.TaskStatusQueuedImplementation {
			hasQueued = true
			if t.Status == types.TaskStatusQueuedImplementation {
				hasQueuedImplementation = true
			}
		}
	}
	if !hasQueued {
		return
	}

	project, err := s.Store.GetProject(ctx, projectID)
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("failed to load project for queue reason")
		return
	}
	// Load the full project task list with dependencies: it is both the WIP-count
	// basis and the source of each task's DependsOn (the incoming slice may not
	// have dependencies loaded).
	projectTasks, err := s.Store.ListSpecTasks(ctx, &types.SpecTaskFilters{ProjectID: projectID, WithDependsOn: true})
	if err != nil {
		log.Warn().Err(err).Str("project_id", projectID).Msg("failed to list tasks for queue reason")
		return
	}
	depsByID := make(map[string][]types.SpecTask, len(projectTasks))
	for _, t := range projectTasks {
		depsByID[t.ID] = t.DependsOn
	}
	implementationDefault := types.DefaultFreeImplementationTasks
	if hasQueuedImplementation {
		implementationDefault, err = services.ProjectImplementationWIPLimit(ctx, s.Store, project)
		if err != nil {
			log.Warn().Err(err).Str("project_id", projectID).Msg("failed to resolve implementation WIP limit")
			return
		}
	}

	for _, t := range tasks {
		switch t.Status {
		case types.TaskStatusQueuedSpecGeneration:
			probe := *t
			probe.DependsOn = depsByID[t.ID]
			t.QueueReason = services.PlanningQueueReason(project, projectTasks, &probe)
		case types.TaskStatusQueuedImplementation:
			probe := *t
			probe.DependsOn = depsByID[t.ID]
			t.QueueReason = services.ImplementationQueueReason(project, projectTasks, &probe, implementationDefault)
		}
	}
}

// validateAssigneeIsOrgMember returns nil if assigneeID is empty (unassigned is valid)
// or if the assignee is a member of the given organization. Returns the underlying
// store error otherwise — callers are responsible for logging context (task_id /
// project_id) and translating to an HTTP response.
func (s *HelixAPIServer) validateAssigneeIsOrgMember(ctx context.Context, orgID, assigneeID string) error {
	if assigneeID == "" {
		return nil
	}
	_, err := s.Store.GetOrganizationMembership(ctx, &store.GetOrganizationMembershipQuery{
		OrganizationID: orgID,
		UserID:         assigneeID,
	})
	return err
}

// createTaskFromPrompt godoc
// @Summary Create spec-driven task from simple prompt
// @Description Create a new task from a simple description and start spec generation
// @Tags    spec-driven-tasks
// @Accept  json
// @Produce json
// @Param   request body types.CreateTaskRequest true "Task creation request"
// @Success 201 {object} types.SpecTask
// @Failure 400 {object} types.APIError
// @Failure 413 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router  /api/v1/spec-tasks/from-prompt [post]
func (s *HelixAPIServer) createTaskFromPrompt(w http.ResponseWriter, r *http.Request) {
	s.createTaskFromPromptWithMaxRequestBytes(w, r, specTaskFromPromptMaxRequestBytes())
}

func (s *HelixAPIServer) createTaskFromPromptWithMaxRequestBytes(w http.ResponseWriter, r *http.Request, requestMaxBytes int64) {
	addCorsHeaders(w)
	if r.Method == http.MethodOptions {
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := denyTaskCreationToConfinedKey(user); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	var req types.CreateTaskRequest
	r.Body = http.MaxBytesReader(w, r.Body, requestMaxBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Error().Err(err).Msg("Failed to decode create task request")
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "request body exceeds inline attachment size limit", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	// Detach from request context so DB mutations complete even if client disconnects
	timeout := 30 * time.Second
	if len(req.Attachments) > 0 {
		timeout = types.SpecTaskInlineAttachmentIngestionTimeout
	}
	ctx, cancel := detachContext(r.Context(), timeout)
	defer cancel()

	// Authorize user to create task in the project
	if err := s.authorizeUserToProjectForTaskExecution(ctx, user, req.ProjectID, types.ActionCreate); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	// Validate assignee (if provided) is a member of the project's organization
	if req.AssigneeID != "" {
		project, err := s.Store.GetProject(ctx, req.ProjectID)
		if err != nil {
			log.Error().Err(err).Str("project_id", req.ProjectID).Msg("Failed to load project for assignee validation")
			http.Error(w, "failed to load project", http.StatusInternalServerError)
			return
		}
		if err := s.validateAssigneeIsOrgMember(ctx, project.OrganizationID, req.AssigneeID); err != nil {
			log.Warn().
				Str("project_id", req.ProjectID).
				Str("assignee_id", req.AssigneeID).
				Str("org_id", project.OrganizationID).
				Err(err).
				Msg("Assignee is not an organization member")
			http.Error(w, "assignee must be an organization member", http.StatusBadRequest)
			return
		}
	}

	// Set user ID and email from context
	req.UserID = user.ID
	req.UserEmail = user.Email
	orgBot, err := s.orgBotForRequestUser(ctx, user)
	if err != nil {
		log.Error().Err(err).Str("session_id", user.SessionID).Msg("Failed to resolve Org Bot for task creation")
		http.Error(w, fmt.Sprintf("failed to resolve creating agent: %v", err), http.StatusInternalServerError)
		return
	}
	req.CreatedByOrgBot = orgBot

	// Strip null bytes that Postgres rejects (SQLSTATE 22021)
	req.Prompt = strings.ReplaceAll(req.Prompt, "\x00", "")

	// Validate request
	if req.Prompt == "" {
		http.Error(w, "prompt is required", http.StatusBadRequest)
		return
	}
	if err := types.ValidateSpecTaskTypeAndPriority(req.Type, req.Priority); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := types.ValidateSpecTaskName(strings.TrimSpace(req.Name)); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.AppID != "" || req.CodeAgentOverrides != nil {
		http.Error(w, "app_id and code_agent_overrides are no longer supported; provide code_agent_config", http.StatusBadRequest)
		return
	}
	if err := req.ValidateBranchFields(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.SandboxResourceOverrides != nil && !req.SandboxResourceOverrides.ValidPreset() {
		http.Error(w, "sandbox size must be one of "+types.SpecTaskSandboxPresetList(), http.StatusBadRequest)
		return
	}
	if err := req.SandboxDisplay.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !types.ValidSpecTaskSandboxRuntime(req.SandboxRuntime) {
		http.Error(w, "sandbox runtime must be ubuntu-desktop or headless-ubuntu", http.StatusBadRequest)
		return
	}
	// A task pinned to the streamed desktop can never start on a fleet with no
	// render node. Say so now rather than letting it sit in the backlog and
	// fail at placement. The runtime is immutable once the task exists, so
	// this is the only chance to catch it.
	if types.EffectiveSpecTaskSandboxRuntime(req.SandboxRuntime) == types.SandboxRuntimeUbuntuDesktop {
		hasDisplay, err := s.sandboxController.HasDisplayCapableHost(ctx)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to check display-capable hosts; allowing desktop spec task")
		} else if !hasDisplay {
			http.Error(w, sandbox.ErrNoDisplayCapableHost.Error()+
				" — create the task with sandbox_runtime \"headless-ubuntu\"", http.StatusBadRequest)
			return
		}
	}
	if req.CodeAgentConfig != nil || req.PlanningCodeAgentConfig != nil {
		project, err := s.Store.GetProject(ctx, req.ProjectID)
		if err != nil {
			http.Error(w, "project not found", http.StatusBadRequest)
			return
		}
		if req.CodeAgentConfig != nil {
			if err := s.validateCodeAgentExecutionConfig(ctx, req.CodeAgentConfig, user.ID, user.ID, project.OrganizationID); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		if req.PlanningCodeAgentConfig != nil {
			if err := s.validateCodeAgentExecutionConfig(ctx, req.PlanningCodeAgentConfig, user.ID, user.ID, project.OrganizationID); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
	}

	if err := validateInlineSpecTaskAttachments(req.Attachments); err != nil {
		writeSpecTaskAttachmentInputError(w, err)
		return
	}
	inlineAttachments := req.Attachments
	// Drop the encoded payload before passing the request deeper. Attachment-bearing
	// tasks are first created in a durable, non-dispatchable preparing state.
	req.Attachments = nil

	creator, err := requestTurnProvenance(ctx, user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	// Create task via spec-driven service
	var task *types.SpecTask
	if len(inlineAttachments) == 0 {
		task, err = s.specDrivenTaskService.CreateTaskFromPrompt(ctx, &req, creator)
	} else {
		task, err = s.specDrivenTaskService.CreateTaskFromPromptPreparingAttachments(ctx, &req, creator)
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to create task from prompt")
		http.Error(w, fmt.Sprintf("failed to create task: %v", err), http.StatusInternalServerError)
		return
	}
	if len(inlineAttachments) > 0 {
		for i := range inlineAttachments {
			attachment, prepareErr := prepareInlineSpecTaskAttachment(inlineAttachments[i])
			inlineAttachments[i].ContentBase64 = ""
			if prepareErr != nil {
				s.cleanupFailedInlineSpecTask(ctx, task.ID)
				writeSpecTaskAttachmentInputError(w, prepareErr)
				return
			}
			_, persistErr := s.persistSpecTaskAttachment(ctx, task.ID, req.ProjectID, user.ID, attachment)
			attachment.body = nil
			if persistErr != nil {
				s.cleanupFailedInlineSpecTask(ctx, task.ID)
				log.Error().Err(persistErr).Str("task_id", task.ID).Msg("Failed to persist inline task attachment")
				http.Error(w, "failed to save task attachments", http.StatusInternalServerError)
				return
			}
		}
		if err := s.specDrivenTaskService.PublishTaskFromPromptAttachments(ctx, task, &req); err != nil {
			s.cleanupFailedInlineSpecTask(ctx, task.ID)
			log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to publish task after attachment ingestion")
			http.Error(w, "failed to publish task attachments", http.StatusInternalServerError)
			return
		}
	}

	// Log audit event for task creation
	if s.auditLogService != nil {
		s.auditLogService.LogTaskCreated(ctx, task, user.ID, user.Email)
	}

	log.Info().
		Str("task_id", task.ID).
		Str("user_id", user.ID).
		Str("project_id", req.ProjectID).
		Msg("Task created from prompt")

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(task)
}

// getTask godoc
// @Summary Get spec-driven task details
// @Description Get detailed information about a specific spec-driven task
// @Tags    spec-driven-tasks
// @Produce json
// @Param   taskId path string true "Task ID"
// @Success 200 {object} types.SpecTask
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router  /api/v1/spec-tasks/{taskId} [get]
func (s *HelixAPIServer) getTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	taskID := vars["taskId"]

	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get task")
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	if task.Status == types.TaskStatusPreparing {
		http.Error(w, "SpecTask not found", http.StatusNotFound)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to get task in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionGet); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}

	// Compute PR URLs for RepoPullRequests array
	for i, repoPR := range task.RepoPullRequests {
		if repoPR.PRURL == "" && repoPR.PRID != "" {
			repo, err := s.Store.GetGitRepository(ctx, repoPR.RepositoryID)
			if err == nil && repo.ExternalURL != "" {
				task.RepoPullRequests[i].PRURL = services.GetPullRequestURL(repo, repoPR.PRID)
			}
		}
	}

	// getTask does not go through the listTasks read path, so compute the same
	// derived fields explicitly: why a queued task hasn't started yet, and the
	// live sandbox/agent state. Without the second call sandbox_state comes back
	// null here while the board reports "running" for the same task.
	s.populateQueueReasons(ctx, task.ProjectID, []*types.SpecTask{task})
	s.populateSessionState(ctx, []*types.SpecTask{task})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(task)
}

func rejectPreparingSpecTaskMutation(w http.ResponseWriter, task *types.SpecTask) bool {
	if task == nil || task.Status != types.TaskStatusPreparing {
		return false
	}
	http.Error(w, "task attachment intake is still in progress", http.StatusConflict)
	return true
}

// orgBotForRequestUser names the Org Bot behind a request, or "".
// A Bot works with a session-scoped API key; the session it names carries
// the Bot's org_worker_id. People and ordinary keys have no session. The
// key→session binding is server-minted, so a session that cannot be loaded
// is an inconsistency, not a case to attribute around.
func (s *HelixAPIServer) orgBotForRequestUser(ctx context.Context, user *types.User) (string, error) {
	if user == nil || user.SessionID == "" {
		return "", nil
	}
	session, err := s.Store.GetSession(ctx, user.SessionID)
	if err != nil {
		return "", fmt.Errorf("load session %s for credential: %w", user.SessionID, err)
	}
	return session.Metadata.OrgWorkerID, nil
}

// listTasks godoc
// @Summary List spec-driven tasks
// @Description List spec-driven tasks with optional filtering by project, status, or user. Pass organization_id instead of project_id to list across every project the caller can access.
// @Tags    spec-driven-tasks
// @Produce json
// @Param   project_id query string false "Project ID (required unless organization_id is set)"
// @Param   organization_id query string false "Organization slug or ID: list tasks across all accessible projects"
// @Param   status query string false "Filter by status"
// @Param   user_id query string false "Filter by user ID"
// @Param   participant_ids query string false "Filter by creator or assignee user IDs (comma-separated, OR semantics)"
// @Param   created_by_org_bot query string false "Only tasks created by this Org Bot handle"
// @Param   include_archived query bool false "Include archived tasks" default(false)
// @Param   with_depends_on query bool false "Include depends on tasks" default(false)
// @Param   labels query string false "Filter by labels (comma-separated, AND semantics)"
// @Param   sort query string false "Sort order: created, updated, or last_message" default(updated)
// @Param   limit query int false "Limit number of results" default(50)
// @Param   offset query int false "Offset for pagination" default(0)
// @Success 200 {array} types.SpecTask
// @Failure 500 {object} types.APIError
// @Router  /api/v1/spec-tasks [get]
func (s *HelixAPIServer) listTasks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()

	projectID := query.Get("project_id")
	orgRef := query.Get("organization_id")

	if projectID == "" && orgRef == "" {
		http.Error(w, "project_id or organization_id is required", http.StatusBadRequest)
		return
	}

	sortBy := query.Get("sort")
	if sortBy != "" && sortBy != "created" && sortBy != "updated" && sortBy != "last_message" {
		http.Error(w, "sort must be created, updated, or last_message", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// A project listing is authorized against that project. An org-wide
	// listing is bounded to the projects the caller can read, which is the
	// same set the projects page shows them.
	var (
		filterProjectIDs bool
		projectIDs       []string
	)
	if projectID != "" {
		if err := s.authorizeUserToProjectForTaskRead(ctx, user, projectID, types.ActionList); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
	} else {
		org, err := s.lookupOrg(ctx, orgRef)
		if err != nil {
			http.Error(w, "organization not found", http.StatusNotFound)
			return
		}
		membership, err := s.authorizeOrgMember(ctx, user, org.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		projects, err := s.visibleOrganizationProjects(ctx, user, org.ID, membership, types.ActionList, false)
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to list projects: %v", err), http.StatusInternalServerError)
			return
		}
		filterProjectIDs = true
		for _, project := range projects {
			projectIDs = append(projectIDs, project.ID)
		}
	}

	var labelFilter []string
	if labelsParam := query.Get("labels"); labelsParam != "" {
		for _, l := range strings.Split(labelsParam, ",") {
			if trimmed := strings.TrimSpace(l); trimmed != "" {
				labelFilter = append(labelFilter, trimmed)
			}
		}
	}

	var participantIDs []string
	participantIDSet := make(map[string]struct{})
	if participantsParam := query.Get("participant_ids"); participantsParam != "" {
		for _, participantID := range strings.Split(participantsParam, ",") {
			participantID = strings.TrimSpace(participantID)
			if participantID == "" {
				continue
			}
			if _, exists := participantIDSet[participantID]; exists {
				continue
			}
			participantIDSet[participantID] = struct{}{}
			participantIDs = append(participantIDs, participantID)
		}
	}

	filters := &types.SpecTaskFilters{
		ProjectID:          projectID,
		Status:             types.SpecTaskStatus(query.Get("status")),
		UserID:             query.Get("user_id"),
		FilterParticipants: query.Has("participant_ids"),
		ParticipantIDs:     participantIDs,
		FilterProjectIDs:   filterProjectIDs,
		ProjectIDs:         projectIDs,
		CreatedByOrgBot:    query.Get("created_by_org_bot"),
		WithDependsOn:      query.Get("with_depends_on") == "true",
		Limit:              parseIntQuery(query.Get("limit"), 0), // 0 = no limit, return all tasks
		Offset:             parseIntQuery(query.Get("offset"), 0),
		SortBy:             sortBy,
		IncludeArchived:    query.Get("include_archived") == "true",
		ArchivedOnly:       query.Get("archived_only") == "true",
		Labels:             labelFilter,
		ExcludeStatuses:    []types.SpecTaskStatus{types.TaskStatusPreparing},
	}
	scopeSpecTaskFiltersToKey(user, filters)

	tasks, err := s.Store.ListSpecTasks(ctx, filters)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list tasks")
		http.Error(w, fmt.Sprintf("failed to list tasks: %v", err), http.StatusInternalServerError)
		return
	}

	// Ensure we return an empty array instead of null for empty results
	if tasks == nil {
		tasks = []*types.SpecTask{}
	}

	// Compute PR URLs for RepoPullRequests array.
	// Batch load repos for RepoPullRequests URL computation
	// Collect all unique repo IDs from all tasks
	repoIDsMap := make(map[string]bool)
	for _, task := range tasks {
		for _, repoPR := range task.RepoPullRequests {
			if repoPR.PRURL == "" && repoPR.PRID != "" {
				repoIDsMap[repoPR.RepositoryID] = true
			}
		}
	}

	// Load repos and build lookup map
	repoMap := make(map[string]*types.GitRepository)
	for repoID := range repoIDsMap {
		repo, err := s.Store.GetGitRepository(ctx, repoID)
		if err == nil {
			repoMap[repoID] = repo
		}
	}

	// Compute URLs for RepoPullRequests
	for _, task := range tasks {
		for i, repoPR := range task.RepoPullRequests {
			if repoPR.PRURL == "" && repoPR.PRID != "" {
				if repo, ok := repoMap[repoPR.RepositoryID]; ok && repo.ExternalURL != "" {
					task.RepoPullRequests[i].PRURL = services.GetPullRequestURL(repo, repoPR.PRID)
				}
			}
		}
	}

	// Surface why any queued task hasn't started yet (WIP capacity / dependency).
	// Recomputed each read so it clears as the queue drains.
	s.populateQueueReasons(ctx, projectID, tasks)

	s.populateSessionState(ctx, tasks)

	// ETag support: hash the response to avoid sending unchanged data
	jsonBytes, err := json.Marshal(tasks)
	if err != nil {
		http.Error(w, "failed to encode response", http.StatusInternalServerError)
		return
	}

	h := fnv.New64a()
	h.Write(jsonBytes)
	etag := fmt.Sprintf(`"%x"`, h.Sum64())

	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache, must-revalidate")

	if match := r.Header.Get("If-None-Match"); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write(jsonBytes) //nolint:errcheck
}

// populateSessionState fills the computed, non-persisted session fields on each
// task: SessionUpdatedAt, SandboxState, SandboxStatusMessage and AgentWorkState.
// Shared by listTasks and getTask so a single-task fetch reports the same
// sandbox state the board does — callers polling GET /spec-tasks/{id} for
// sandbox_state used to see null forever while the container was running.
func (s *HelixAPIServer) populateSessionState(ctx context.Context, tasks []*types.SpecTask) {
	// Collect all session IDs and batch query for efficiency
	sessionIDs := make([]string, 0)
	for _, task := range tasks {
		if task.PlanningSessionID != "" {
			sessionIDs = append(sessionIDs, task.PlanningSessionID)
		}
	}
	if len(sessionIDs) > 0 {
		sessions, err := s.Store.GetSessionsByIDs(ctx, sessionIDs)
		if err == nil {
			// Build a map for quick lookup
			sessionMap := make(map[string]*types.Session)
			for _, session := range sessions {
				sessionMap[session.ID] = session
			}
			// Populate SessionUpdatedAt and SandboxState on each task.
			// Live-check the executor to avoid stale DB metadata after sandbox restarts
			// (same pattern as getSession in session_handlers.go).
			for _, task := range tasks {
				if session, ok := sessionMap[task.PlanningSessionID]; ok {
					task.SessionUpdatedAt = &session.Updated

					// Live-check container status against the executor, overriding stale DB values.
					// Shared with getSession — see liveExternalAgentStatus for the rule.
					cfg := session.Metadata
					cfg.ExternalAgentStatus = s.liveExternalAgentStatus(session)

					status := cfg.ExternalAgentStatus
					hasContainer := cfg.ContainerName != ""
					switch {
					case status == "stopped" || status == "terminated_idle":
						task.SandboxState = "absent"
					case status == "starting" || status == "restarting":
						task.SandboxState = "starting"
					case status == "running":
						task.SandboxState = "running"
					case hasContainer:
						task.SandboxState = "running"
					default:
						task.SandboxState = "absent"
					}
					task.SandboxStatusMessage = cfg.StatusMessage
				}
			}

			// Derive AgentWorkState from sandbox state + latest interaction state.
			// This drives the per-card "In Progress vs Idle" indicator so the timer
			// only ticks when the agent is actually streaming a response.
			// On query error: leave AgentWorkState empty so the UI falls back to the
			// existing "In Progress" label rather than mass-flipping every running
			// card to "Idle".
			latestInteractions, err := s.Store.GetLatestInteractionsForSessions(ctx, sessionIDs)
			if err != nil {
				log.Warn().Err(err).Msg("failed to fetch latest interactions for agent_work_state derivation")
			} else {
				for _, task := range tasks {
					task.AgentWorkState = deriveAgentWorkState(task, latestInteractions[task.PlanningSessionID])
				}
			}
		}
	}
}

// approveSpecs godoc
// @Summary Approve or reject generated specifications
// @Description Human approval/rejection of specs generated by AI agent
// @Tags    spec-driven-tasks
// @Accept  json
// @Produce json
// @Param   taskId path string true "Task ID"
// @Param   request body types.SpecApprovalResponse true "Approval response"
// @Success 200 {object} types.SpecTask
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router  /api/v1/spec-tasks/{taskId}/approve-specs [post]
func (s *HelixAPIServer) approveSpecs(w http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	vars := mux.Vars(r)
	taskID := vars["taskId"]

	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	// Detach from request context so DB mutations complete even if client disconnects
	ctx, cancel := detachContext(r.Context(), 30*time.Second)
	defer cancel()

	// Return updated task
	existingTask, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get updated task")
		http.Error(w, "failed to get updated task", http.StatusInternalServerError)
		return
	}

	// Authorize user to approve specs in the project
	if err := s.authorizeUserToSpecTask(ctx, user, existingTask, types.ActionUpdate); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}

	var req types.SpecApprovalResponse
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Error().Err(err).Msg("Failed to decode approval request")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	// When approving specs, validate the approver has provider OAuth so their
	// credentials can be used for commits and push during implementation.
	if req.Approved {
		project, err := s.Store.GetProject(ctx, existingTask.ProjectID)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get project: %v", err), http.StatusInternalServerError)
			return
		}
		if project.DefaultRepoID != "" {
			repo, err := s.Store.GetGitRepository(ctx, project.DefaultRepoID)
			if err != nil {
				http.Error(w, fmt.Sprintf("Failed to get repository: %v", err), http.StatusInternalServerError)
				return
			}
			if err := s.gitRepositoryService.ValidateUserOAuth(ctx, repo, user.ID); err != nil {
				var oauthErr *services.OAuthRequiredError
				if errors.As(err, &oauthErr) {
					writeResponse(w, map[string]interface{}{
						"error":         "oauth_required",
						"message":       oauthErr.Error(),
						"provider_type": oauthErr.ProviderType,
					}, http.StatusUnprocessableEntity)
					return
				}
				// Non-OAuthRequired error (usually transient store error).
				// Don't block approval on infra hiccups; the downstream push
				// will surface any real auth failure to the user.
				log.Warn().Err(err).Str("task_id", taskID).Msg("Non-OAuthRequired error validating approver OAuth; proceeding with approval")
			}
		}

		// Refuse to queue implementation if the agent's provider/model
		// snapshot is stale or empty — same backstop as start-planning, so
		// post-spec approval can't sneak past with a broken config.
		if reason, vErr := s.validateSpecTaskAgentConfig(ctx, existingTask, user.ID, types.SpecTaskPhaseImplementation); vErr != nil {
			log.Warn().Err(vErr).Str("task_id", taskID).Msg("Failed to pre-validate agent config; proceeding with approval")
		} else if reason != "" {
			writeResponse(w, map[string]interface{}{
				"error":   "agent_misconfigured",
				"message": reason,
			}, http.StatusUnprocessableEntity)
			return
		}
	}

	reviewer, reviewerErr := requestTurnProvenance(r.Context(), user)
	if reviewerErr != nil {
		http.Error(w, reviewerErr.Error(), http.StatusForbidden)
		return
	}

	now := time.Now()
	req.TaskID = taskID
	req.ApprovedBy = user.ID
	req.ApprovedAt = now
	existingTask.SpecApproval = &req
	existingTask.StatusUpdatedAt = &now
	existingTask.QueuedBy = reviewer
	specApprovalJSON, err := json.Marshal(req)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to encode spec approval: %v", err), http.StatusInternalServerError)
		return
	}

	var nextStatus types.SpecTaskStatus
	var fromStatuses []types.SpecTaskStatus
	// Approving queues implementation and rejecting queues a revision; both
	// are sent later by the orchestrator in the reviewer's name.
	extraFields := map[string]any{"spec_approval": string(specApprovalJSON), "queued_by": reviewer}
	if req.Approved {
		existingTask.SpecApprovedBy = user.ID
		existingTask.SpecApprovedAt = &now
		nextStatus = types.TaskStatusSpecApproved
		fromStatuses = []types.SpecTaskStatus{
			types.TaskStatusSpecGeneration,
			types.TaskStatusSpecReview,
			types.TaskStatusSpecRevision,
			types.TaskStatusSpecApproved,
		}
		extraFields["spec_approved_by"] = user.ID
		extraFields["spec_approved_at"] = now
	} else {
		nextStatus = types.TaskStatusSpecRevision
		fromStatuses = []types.SpecTaskStatus{
			types.TaskStatusSpecGeneration,
			types.TaskStatusSpecReview,
			types.TaskStatusSpecRevision,
			types.TaskStatusSpecApproved,
		}
	}

	if req.Approved && (existingTask.Status == types.TaskStatusImplementationQueued ||
		existingTask.Status == types.TaskStatusImplementation ||
		existingTask.Status == types.TaskStatusQueuedImplementation) {
		// A previous request already claimed or completed the handoff. Do not
		// write an older status back; ApproveSpecs will re-drive pending work.
	} else {
		transitioned, transitionErr := s.Store.TransitionSpecTaskStatus(
			ctx, taskID, fromStatuses, nextStatus, extraFields,
		)
		if transitionErr != nil {
			log.Error().Err(transitionErr).Str("task_id", taskID).Msg("Failed to update task approval")
			http.Error(w, fmt.Sprintf("failed to update task approval: %v", transitionErr), http.StatusInternalServerError)
			return
		}
		if !transitioned {
			http.Error(w, "task is no longer awaiting spec approval", http.StatusConflict)
			return
		}
		existingTask.Status = nextStatus
	}

	// Log audit event for spec approval
	if req.Approved && s.auditLogService != nil {
		s.auditLogService.LogTaskApproved(ctx, existingTask, user.ID, user.Email)
	}

	// Keep DesignReview record in sync — callers of this endpoint bypass
	// submitDesignReview, so the review record would otherwise stay "pending"
	// while the task advances to implementation.
	if req.Approved {
		reviews, listErr := s.Store.ListSpecTaskDesignReviews(ctx, taskID)
		if listErr == nil && len(reviews) > 0 {
			latest := &reviews[len(reviews)-1]
			if latest.Status != types.SpecTaskDesignReviewStatusApproved {
				latest.Status = types.SpecTaskDesignReviewStatusApproved
				latest.ApprovedAt = existingTask.SpecApprovedAt
				if updateErr := s.Store.UpdateSpecTaskDesignReview(ctx, latest); updateErr != nil {
					log.Warn().Err(updateErr).Str("review_id", latest.ID).Msg("Failed to sync design review status (continuing)")
				}
			}
		}
	}

	// Approval is not complete until the durable implementation handoff exists.
	// Returning 200 before this point leaves the approver with a task that can be
	// stuck without any visible failure.
	if err := s.specDrivenTaskService.ApproveSpecs(ctx, existingTask); err != nil {
		if errors.Is(err, services.ErrImplementationHandoffAlreadyClaimed) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		s.persistSpecApprovalError(ctx, taskID, err)
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to process spec approval")
		http.Error(w, fmt.Sprintf("failed to start implementation: %v", err), http.StatusInternalServerError)
		return
	}
	if refreshed, refreshErr := s.Store.GetSpecTask(ctx, taskID); refreshErr == nil {
		existingTask = refreshed
	}

	log.Info().
		Str("task_id", taskID).
		Str("user_id", user.ID).
		Bool("approved", req.Approved).
		Msg("Spec approval processed")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(existingTask)
}

func (s *HelixAPIServer) persistSpecApprovalError(ctx context.Context, taskID string, approvalErr error) {
	ctx = context.WithoutCancel(ctx)
	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to load task for approval error")
		return
	}
	metadata := make(map[string]interface{}, len(task.Metadata)+2)
	for key, value := range task.Metadata {
		metadata[key] = value
	}
	metadata["error"] = approvalErr.Error()
	metadata["error_timestamp"] = time.Now().Format(time.RFC3339)
	if err := s.Store.UpdateSpecTaskFields(ctx, taskID, map[string]any{"metadata": metadata}); err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to persist approval error")
	}
}

// getTaskSpecs godoc
// @Summary Get task specifications for review
// @Description Get the generated specifications for human review
// @Tags    spec-driven-tasks
// @Produce json
// @Param   taskId path string true "Task ID"
// @Success 200 {object} TaskSpecsResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router  /api/v1/spec-tasks/{taskId}/specs [get]
func (s *HelixAPIServer) getTaskSpecs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	taskID := vars["taskId"]

	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get task")
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to get specs in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionGet); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}

	// Only return specs if they've been generated
	if task.Status == types.TaskStatusBacklog || task.Status == types.TaskStatusSpecGeneration {
		http.Error(w, "specifications not yet generated", http.StatusNotFound)
		return
	}

	response := TaskSpecsResponse{
		TaskID:             task.ID,
		Status:             task.Status,
		OriginalPrompt:     task.OriginalPrompt,
		RequirementsSpec:   task.RequirementsSpec,
		TechnicalDesign:    task.TechnicalDesign,
		ImplementationPlan: task.ImplementationPlan,
		SpecApprovedBy:     task.SpecApprovedBy,
		SpecApprovedAt:     task.SpecApprovedAt,
		SpecRevisionCount:  task.SpecRevisionCount,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// getTaskProgress godoc
// @Summary Get spec-driven task progress
// @Description Get detailed progress information for a spec-driven task including specification and implementation phases
// @Tags    spec-driven-tasks
// @Produce json
// @Param   taskId path string true "Task ID"
// @Success 200 {object} TaskProgressResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router  /api/v1/spec-tasks/{taskId}/progress [get]
func (s *HelixAPIServer) getTaskProgress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	taskID := vars["taskId"]

	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get task")
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to get progress in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionGet); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}

	// Build progress response
	progress := TaskProgressResponse{
		TaskID:    task.ID,
		Status:    getSpecificationStatus(task.Status),
		CreatedAt: task.CreatedAt,
		UpdatedAt: task.UpdatedAt,
		Specification: PhaseProgress{
			Status:        getSpecificationStatus(task.Status),
			Agent:         "", // No separate agent field needed
			SessionID:     task.PlanningSessionID,
			StartedAt:     &task.CreatedAt, // Spec generation starts when task is created
			CompletedAt:   task.SpecApprovedAt,
			RevisionCount: task.SpecRevisionCount,
		},
		Implementation: PhaseProgress{
			Status:    getImplementationStatus(task.Status),
			Agent:     "",                     // No separate agent - reuses planning agent
			SessionID: task.PlanningSessionID, // Same session continues into implementation
			StartedAt: task.SpecApprovedAt,
			// CompletedAt will be set when implementation is done
		},
	}

	// Try to get checklist progress from tasks.md in helix-specs branch
	checklistProgress := s.getChecklistProgress(ctx, task)
	if checklistProgress != nil {
		progress.Checklist = checklistProgress
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(progress)
}

// BatchTaskProgressResponse contains progress for all tasks in a project
type BatchTaskProgressResponse struct {
	ProjectID string                          `json:"project_id"`
	Tasks     map[string]TaskProgressResponse `json:"tasks"` // keyed by task_id
}

// getBatchTaskProgress godoc
// @Summary Get progress for all tasks in a project
// @Description Get progress information for all spec-driven tasks in a project in a single request. This is more efficient than calling the individual progress endpoint for each task.
// @Tags    spec-driven-tasks
// @Produce json
// @Param   id path string true "Project ID"
// @Param   include_checklist query bool false "Include checklist progress (slower, parses git files)" default(false)
// @Success 200 {object} BatchTaskProgressResponse
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router  /api/v1/projects/{id}/tasks-progress [get]
func (s *HelixAPIServer) getBatchTaskProgress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	projectID := vars["id"]

	if projectID == "" {
		http.Error(w, "project ID is required", http.StatusBadRequest)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to access the project
	if err := s.authorizeUserToProjectByID(ctx, user, projectID, types.ActionGet); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	// Check if checklist progress is requested (it's slower due to git file parsing)
	includeChecklist := r.URL.Query().Get("include_checklist") == "true"

	// Get all non-archived tasks for this project in a single query
	filters := &types.SpecTaskFilters{
		ProjectID:       projectID,
		IncludeArchived: false,
		ExcludeStatuses: []types.SpecTaskStatus{types.TaskStatusPreparing},
	}
	scopeSpecTaskFiltersToKey(user, filters)
	tasks, err := s.Store.ListSpecTasks(ctx, filters)
	if err != nil {
		log.Error().Err(err).Str("project_id", projectID).Msg("Failed to list tasks for batch progress")
		http.Error(w, "failed to list tasks", http.StatusInternalServerError)
		return
	}

	// Build response with progress for each task
	response := BatchTaskProgressResponse{
		ProjectID: projectID,
		Tasks:     make(map[string]TaskProgressResponse, len(tasks)),
	}

	for _, task := range tasks {
		progress := TaskProgressResponse{
			TaskID:    task.ID,
			Status:    getSpecificationStatus(task.Status),
			CreatedAt: task.CreatedAt,
			UpdatedAt: task.UpdatedAt,
			Specification: PhaseProgress{
				Status:        getSpecificationStatus(task.Status),
				SessionID:     task.PlanningSessionID,
				StartedAt:     &task.CreatedAt,
				CompletedAt:   task.SpecApprovedAt,
				RevisionCount: task.SpecRevisionCount,
			},
			Implementation: PhaseProgress{
				Status:    getImplementationStatus(task.Status),
				SessionID: task.PlanningSessionID,
				StartedAt: task.SpecApprovedAt,
			},
		}

		response.Tasks[task.ID] = progress
	}

	// Fetch checklists in parallel if requested (expensive but parallelizable)
	if includeChecklist && len(tasks) > 0 {
		var wg sync.WaitGroup
		var mu sync.Mutex

		// Limit concurrency to avoid overwhelming the filesystem
		semaphore := make(chan struct{}, 10)

		for _, task := range tasks {
			// Skip checklist parsing for finished tasks — the UI doesn't show
			// checklists for done/pull_request/failed tasks, and parsing git
			// files for 169+ completed tasks is expensive and wasteful.
			switch task.Status {
			case types.TaskStatusDone, types.TaskStatusPullRequest,
				types.TaskStatusSpecFailed, types.TaskStatusImplementationFailed:
				continue
			}

			wg.Add(1)
			go func(t *types.SpecTask) {
				defer wg.Done()

				// Acquire semaphore
				semaphore <- struct{}{}
				defer func() { <-semaphore }()

				checklistProgress := s.getChecklistProgress(ctx, t)
				if checklistProgress != nil {
					mu.Lock()
					if progress, ok := response.Tasks[t.ID]; ok {
						progress.Checklist = checklistProgress
						response.Tasks[t.ID] = progress
					}
					mu.Unlock()
				}
			}(task)
		}

		wg.Wait()
	}

	writeResponseWithETag(w, r, response)
}

// Helper functions
func parseIntQuery(value string, defaultValue int) int {
	if value == "" {
		return defaultValue
	}
	// Simple parsing - you might want to use strconv.Atoi with error handling
	var result int
	if _, err := fmt.Sscanf(value, "%d", &result); err != nil {
		return defaultValue
	}
	return result
}

// startPlanning godoc
// @Summary Start planning for a SpecTask
// @Description Explicitly start spec generation (planning phase) for a backlog task. This transitions the task to planning status and starts a spec generation session.
// @Tags spec-driven-tasks
// @Accept json
// @Produce json
// @Param taskId path string true "SpecTask ID"
// @Param keyboard query string false "XKB keyboard layout code (e.g., 'us', 'fr', 'de') - for testing browser locale detection"
// @Param timezone query string false "IANA timezone (e.g., 'Europe/Paris') - for testing browser locale detection"
// @Param languages query string false "Comma-separated browser languages (e.g., 'en-GB,en') - sets the desktop browser's Accept-Language"
// @Success 200 {object} types.SpecTask
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/spec-tasks/{taskId}/start-planning [post]
// @Security BearerAuth
func (s *HelixAPIServer) startPlanning(w http.ResponseWriter, r *http.Request) {
	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	starter, err := requestTurnProvenance(r.Context(), user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	vars := mux.Vars(r)
	taskID := vars["taskId"]
	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	// Detach from request context so DB mutations complete even if client disconnects
	ctx, cancel := detachContext(r.Context(), 60*time.Second)
	defer cancel()

	// Parse optional query parameters for browser locale settings
	// These allow testing keyboard layout detection via ?keyboard=fr&timezone=Europe/Paris
	opts := types.StartPlanningOptions{
		KeyboardLayout: r.URL.Query().Get("keyboard"),
		Timezone:       r.URL.Query().Get("timezone"),
		Languages:      types.SanitizeBrowserLanguages(r.URL.Query().Get("languages")),
	}

	// Get the task
	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get SpecTask")
		http.Error(w, "SpecTask not found", http.StatusNotFound)
		return
	}

	// Authorize user to start planning in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionUpdate); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}
	if rejectPreparingSpecTaskMutation(w, task) {
		return
	}

	// Verify task is in backlog status
	if task.Status != types.TaskStatusBacklog {
		http.Error(w, fmt.Sprintf("task is not in backlog status (current: %s)", task.Status), http.StatusBadRequest)
		return
	}

	// The user who starts planning becomes the actor for planning-phase
	// commits/pushes, so their provider OAuth must be connected up front.
	// Otherwise the agent would push specs using either no credentials or
	// the task creator's token — both are wrong.
	if project, projErr := s.Store.GetProject(ctx, task.ProjectID); projErr == nil && project.DefaultRepoID != "" {
		if repo, repoErr := s.Store.GetGitRepository(ctx, project.DefaultRepoID); repoErr == nil {
			if err := s.gitRepositoryService.ValidateUserOAuth(ctx, repo, user.ID); err != nil {
				var oauthErr *services.OAuthRequiredError
				if errors.As(err, &oauthErr) {
					writeResponse(w, map[string]interface{}{
						"error":         "oauth_required",
						"message":       oauthErr.Error(),
						"provider_type": oauthErr.ProviderType,
					}, http.StatusUnprocessableEntity)
					return
				}
				log.Warn().Err(err).Str("task_id", taskID).
					Msg("Non-OAuthRequired error validating planner OAuth; proceeding with planning")
			}
		}
	}

	// Refuse to queue if the agent's provider/model snapshot is stale or
	// empty — otherwise the orchestrator would spawn a desktop that boots
	// fine but can't reach a routable model, and the user has to dig
	// through API logs to find the cause.
	phase := types.SpecTaskPhasePlanning
	if task.JustDoItMode {
		phase = types.SpecTaskPhaseImplementation
	}
	if reason, vErr := s.validateSpecTaskAgentConfig(ctx, task, user.ID, phase); vErr != nil {
		log.Warn().Err(vErr).Str("task_id", taskID).Msg("Failed to pre-validate agent config; proceeding with planning")
	} else if reason != "" {
		writeResponse(w, map[string]interface{}{
			"error":   "agent_misconfigured",
			"message": reason,
		}, http.StatusUnprocessableEntity)
		return
	}

	task.PlanningOptions = opts
	task.UpdatedAt = time.Now()

	// Check if Just Do It mode is enabled - skip spec and go straight to implementation
	now := time.Now()
	if task.JustDoItMode {
		task.Status = types.TaskStatusQueuedImplementation
	} else {
		// Normal mode: Start spec generation
		task.Status = types.TaskStatusQueuedSpecGeneration
	}
	task.StatusUpdatedAt = &now
	// Record who kicked off planning so downstream push-credential and
	// container git-identity resolution can attribute to them.
	task.PlanningStartedBy = user.ID
	task.QueuedBy = starter
	// The person who starts the task owns its execution, replacing any
	// pre-start assignment.
	task.AssigneeID = user.ID

	// A failed launch may still have created a desktop and session key. Tear it
	// down before releasing the session claim for an explicit retry.
	stalePlanningSessionID := ""
	if task.PlanningSessionID != "" && task.Metadata != nil {
		if errorMessage, ok := task.Metadata["error"].(string); ok && strings.TrimSpace(errorMessage) != "" {
			stalePlanningSessionID = task.PlanningSessionID
			if err := s.stopSessionAgent(ctx, stalePlanningSessionID, "retrying failed spec task"); err != nil {
				if !sandboxHostGone(err, stalePlanningSessionID) {
					log.Warn().Err(err).Str("task_id", task.ID).Str("session_id", stalePlanningSessionID).
						Msg("Failed to stop agent session before retrying task")
					http.Error(w, "failed to stop agent session", http.StatusInternalServerError)
					return
				}
				if _, err := s.Store.ReapWaitingInteractions(ctx, stalePlanningSessionID, types.InteractionStateInterrupted, "retrying failed spec task"); err != nil {
					log.Warn().Err(err).Str("task_id", task.ID).Str("session_id", stalePlanningSessionID).
						Msg("Failed to interrupt agent session before retrying task")
					http.Error(w, "failed to interrupt agent session", http.StatusInternalServerError)
					return
				}
			}
			task.PlanningSessionID = ""
			task.ExternalAgentID = ""
			task.ZedInstanceID = ""
		}
	}

	// Save the task with queued status first (so response reflects immediate status)
	err = s.Store.UpdateSpecTask(ctx, task)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to update SpecTask to queued status")
		http.Error(w, fmt.Sprintf("failed to update SpecTask: %v", err), http.StatusInternalServerError)
		return
	}
	if stalePlanningSessionID != "" {
		if _, err := s.Store.DeleteSession(ctx, stalePlanningSessionID); err != nil {
			log.Warn().Err(err).
				Str("task_id", task.ID).
				Str("session_id", stalePlanningSessionID).
				Msg("Failed to delete stale session while retrying task launch")
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(task)
}

// updateSpecTask handles PUT /api/v1/spec-tasks/{taskId}
// @Summary Update SpecTask
// @Description Update SpecTask status, priority, or other fields
// @Tags spec-driven-tasks
// @Accept json
// @Produce json
// @Param taskId path string true "SpecTask ID"
// @Param request body types.SpecTaskUpdateRequest true "Update request"
// @Success 200 {object} types.SpecTask
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/spec-tasks/{taskId} [put]
// @Security BearerAuth
func (s *HelixAPIServer) updateSpecTask(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	taskID := vars["taskId"]
	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	// Detach from request context so DB mutations complete even if client disconnects
	ctx, cancel := detachContext(r.Context(), 30*time.Second)
	defer cancel()

	var updateReq types.SpecTaskUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&updateReq); err != nil {
		log.Error().Err(err).Msg("Failed to decode SpecTask update request")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := types.ValidateSpecTaskTypeAndPriority("", updateReq.Priority); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := types.ValidateSpecTaskName(strings.TrimSpace(updateReq.Name)); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if updateReq.UserShortTitle != nil {
		if err := types.ValidateSpecTaskName(*updateReq.UserShortTitle); err != nil {
			http.Error(w, "user_short_title: "+err.Error(), http.StatusBadRequest)
			return
		}
	}

	// Get existing task
	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get SpecTask for update")
		http.Error(w, "SpecTask not found", http.StatusNotFound)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to update task in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionUpdate); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}
	if rejectPreparingSpecTaskMutation(w, task) {
		return
	}
	// PUT used to accept "archived" and ignore it, answering 200 for a change
	// it never made. Echoing the stored value back is fine (clients send the
	// object they read); changing it goes through the archive endpoint.
	if updateReq.Archived != nil && *updateReq.Archived != task.Archived {
		http.Error(w, "archived cannot be changed with PUT; use PATCH /api/v1/spec-tasks/{taskId}/archive", http.StatusBadRequest)
		return
	}
	if updateReq.ConfineAgentKey != nil && *updateReq.ConfineAgentKey != task.ConfineAgentKey {
		http.Error(w, "confine_agent_key is fixed when the task is created", http.StatusBadRequest)
		return
	}
	if updateReq.Status == types.TaskStatusPreparing {
		http.Error(w, "preparing is an internal task status", http.StatusBadRequest)
		return
	}
	resetPlanningSessionID := ""
	if updateReq.Status == types.TaskStatusBacklog {
		resetPlanningSessionID = task.PlanningSessionID
	}

	// Update fields if provided
	if updateReq.Status != "" {
		previousStatus := task.Status
		task.Status = updateReq.Status
		// Update StatusUpdatedAt so task appears at top of new column in Kanban
		now := time.Now()
		task.StatusUpdatedAt = &now
		// Moving the task by hand answers any pending completion request.
		if updateReq.Status != previousStatus && task.CompletionRequestedAt != nil {
			if err := s.Store.DismissAttentionEventByKey(ctx, services.CompletionRequestAttentionKey(task)); err != nil {
				log.Warn().Err(err).Str("task_id", task.ID).Msg("Failed to dismiss completion request")
			}
			task.CompletionRequestedAt = nil
			task.CompletionRequestSummary = ""
		}
		if previousStatus == types.TaskStatusDone && updateReq.Status != types.TaskStatusDone {
			task.CompletedAt = nil
			task.MergedToMain = false
			task.MergedAt = nil
			task.MergeCommitHash = ""
		}

		// When moving back to backlog, clear lifecycle fields so the task
		// starts fresh. Without this, the orchestrator sees old specs and
		// immediately transitions to spec_review without generating new ones.
		if updateReq.Status == types.TaskStatusBacklog {
			task.RequirementsSpec = ""
			task.TechnicalDesign = ""
			task.ImplementationPlan = ""
			task.DesignDocsPushedAt = nil
			task.SpecApprovedBy = ""
			task.SpecApprovedAt = nil
			task.SpecApproval = nil
			task.SpecRevisionCount = 0
			task.ImplementationApprovedBy = ""
			task.ImplementationApprovedAt = nil
			task.PlanningSessionID = ""
			task.ExternalAgentID = ""
			task.ZedInstanceID = ""
			task.LastPushCommitHash = ""
			task.LastPushAt = nil
			task.StartedAt = nil
			task.CompletedAt = nil
			task.PlanningStartedAt = nil
			task.MergedToMain = false
			task.MergedAt = nil
			task.MergeCommitHash = ""
			task.RepoPullRequests = nil
			task.BranchName = "" // Force fresh branch so orchestrator doesn't see the old merged branch
			task.BranchMode = types.BranchModeNew
			task.KeepAlive = false
		}
	}
	if updateReq.Priority != "" {
		task.Priority = updateReq.Priority
	}
	if updateReq.Description != "" {
		task.Description = updateReq.Description
	}
	if name := strings.TrimSpace(updateReq.Name); name != "" {
		task.Name = name
	}
	if updateReq.JustDoItMode != nil {
		task.JustDoItMode = *updateReq.JustDoItMode
	}
	if updateReq.HelixAppID != "" {
		http.Error(w, "helix_app_id is no longer supported; use the execution-config endpoint", http.StatusBadRequest)
		return
	}
	// Update user short title (pointer allows clearing with empty string)
	if updateReq.UserShortTitle != nil {
		task.UserShortTitle = *updateReq.UserShortTitle
	}
	// Update public design docs setting (pointer allows explicit false)
	if updateReq.PublicDesignDocs != nil {
		task.PublicDesignDocs = *updateReq.PublicDesignDocs
	}
	// Update keep alive setting (pointer allows explicit false)
	previousKeepAlive := task.KeepAlive
	if updateReq.KeepAlive != nil {
		task.KeepAlive = *updateReq.KeepAlive
	}
	if updateReq.AutoApprovePullRequests != nil && isAgentScopedKey(user) {
		http.Error(w, errAgentKeyDecision.Error(), http.StatusForbidden)
		return
	}
	if updateReq.AutoApprovePullRequests != nil {
		// Proposals are auto-approved with the provider credentials of
		// whoever turned this on.
		task.AutoApprovePullRequests = *updateReq.AutoApprovePullRequests
		if task.AutoApprovePullRequests {
			task.AutoApprovePullRequestsBy = user.ID
		}
	}
	// Update assignee (pointer allows clearing with empty string to unassign)
	if updateReq.AgentTools != nil {
		task.AgentTools = sanitizeAgentTools(*updateReq.AgentTools)
	}

	if updateReq.AssigneeID != nil {
		newAssigneeID := *updateReq.AssigneeID
		if err := s.validateAssigneeIsOrgMember(ctx, task.OrganizationID, newAssigneeID); err != nil {
			log.Warn().
				Str("task_id", taskID).
				Str("assignee_id", newAssigneeID).
				Str("org_id", task.OrganizationID).
				Err(err).
				Msg("Assignee is not an organization member")
			http.Error(w, "assignee must be an organization member", http.StatusBadRequest)
			return
		}
		task.AssigneeID = newAssigneeID
	}

	// If depends_on is provided, pass IDs to store via task.DependsOn and let UpdateSpecTask sync associations.
	if updateReq.DependsOn != nil {
		task.DependsOn = make([]types.SpecTask, 0, len(updateReq.DependsOn))
		for _, dependsOnID := range updateReq.DependsOn {
			if dependsOnID == "" {
				continue
			}
			task.DependsOn = append(task.DependsOn, types.SpecTask{ID: dependsOnID})
		}
	}

	if resetPlanningSessionID != "" {
		if err := s.stopSessionAgent(ctx, resetPlanningSessionID, "spec task reset to backlog"); err != nil {
			log.Warn().Err(err).Str("task_id", task.ID).Str("session_id", resetPlanningSessionID).
				Msg("Failed to stop agent session before resetting task")
			http.Error(w, "failed to stop agent session", http.StatusInternalServerError)
			return
		}
	}

	// Update in store
	err = s.Store.UpdateSpecTask(ctx, task)
	if err != nil {
		if updateReq.DependsOn != nil {
			switch {
			case err.Error() == "failed to update spec task: task cannot depend on itself",
				err.Error() == "failed to update spec task: depends on task not found",
				err.Error() == "failed to update spec task: depends on task must be in same project",
				err.Error() == "failed to update spec task: circular dependency detected":
				http.Error(w, strings.TrimPrefix(err.Error(), "failed to update spec task: "), http.StatusBadRequest)
				return
			}
		}
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to update SpecTask")
		http.Error(w, fmt.Sprintf("failed to update SpecTask: %v", err), http.StatusInternalServerError)
		return
	}

	// If the user just turned KeepAlive off on a task that already reached Done,
	// the orchestrator's handleDone() has already exited without stopping the
	// desktop (because KeepAlive was true at the time). Release the desktop now
	// so the user has an explicit way to free the resources after merge.
	if previousKeepAlive && !task.KeepAlive && task.Status == types.TaskStatusDone && task.PlanningSessionID != "" {
		stopErr := s.externalAgentExecutor.StopDesktop(ctx, task.PlanningSessionID)
		if stopErr != nil {
			log.Warn().
				Err(stopErr).
				Str("task_id", taskID).
				Str("session_id", task.PlanningSessionID).
				Msg("Failed to stop desktop after KeepAlive turned off on Done task (continuing)")
		} else {
			log.Info().
				Str("task_id", taskID).
				Str("session_id", task.PlanningSessionID).
				Msg("Stopped desktop after KeepAlive turned off on Done task")
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(task)
}

// deleteSpecTask godoc
// @Summary Delete a spec task
// @Description Delete a spec task
// @Tags spec-driven-tasks
// @Accept json
// @Produce json
// @Param taskId path string true "Task ID"
// @Success 204 {object} types.SpecTask
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/spec-tasks/{taskId} [delete]
// @Security BearerAuth
func (s *HelixAPIServer) deleteSpecTask(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	taskID := vars["taskId"]
	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	// Detach from request context so DB mutations complete even if client disconnects
	ctx, cancel := detachContext(r.Context(), 30*time.Second)
	defer cancel()

	// Get existing task
	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get SpecTask for archiving")
		http.Error(w, "SpecTask not found", http.StatusNotFound)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to delete task in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionUpdate); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}
	if rejectPreparingSpecTaskMutation(w, task) {
		return
	}

	// It must be archived to be deleted
	if !task.Archived {
		http.Error(w, "task is not archived, please archive it before deleting", http.StatusBadRequest)
		return
	}

	if err := s.deleteSpecTaskCascade(ctx, task); err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to delete SpecTask")
		http.Error(w, fmt.Sprintf("failed to delete SpecTask: %v", err), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// deleteSpecTaskCascade removes a spec task's sandbox resource history, its
// attachment rows and filestore blobs, then the task row (and its child rows)
// itself. Attachment cleanup is
// best-effort — an orphaned blob must never block a delete — while the task
// delete is authoritative and its error is returned. Shared by the task delete
// endpoint and project deletion, so a project's tasks can never outlive the
// project and churn through the orchestrator forever.
func (s *HelixAPIServer) deleteSpecTaskCascade(ctx context.Context, task *types.SpecTask) error {
	taskID := task.ID
	sessionIDs, err := s.specTaskSessionIDs(ctx, task)
	if err != nil {
		return fmt.Errorf("list task sessions: %w", err)
	}
	if err := s.deleteSessionResources(sessionIDs); err != nil {
		return fmt.Errorf("delete task resource history: %w", err)
	}
	if err := s.Store.DeleteSpecTaskAttachmentsByTaskID(ctx, taskID); err != nil {
		log.Warn().Err(err).Str("task_id", taskID).Msg("Failed to delete attachment rows for task")
	}
	if err := s.Controller.FilestoreSpecTaskAttachmentsDeleteAll(ctx, taskID); err != nil {
		log.Warn().Err(err).Str("task_id", taskID).Msg("Failed to delete attachment blobs for task")
	}
	return s.Store.DeleteSpecTask(ctx, taskID)
}

// archiveSpecTask godoc
// @Summary Archive or unarchive a spec task
// @Description Archive a spec task to hide it from the main view, or unarchive to restore it. Archiving stops the task's agent and frees its sandbox by default (stop_agent, default true); pass stop_agent=false for bookkeeping only. A live agent mid-turn is never stopped unless stop_agent is sent explicitly. Pass destroy_workspace=true to destroy the desktop instead of stopping it, deleting its container data and the task's workspace checkout (ignored when unarchiving, with stop_agent=false, or for a Keep Alive task).
// @Tags spec-driven-tasks
// @Accept json
// @Produce json
// @Param taskId path string true "Task ID"
// @Param request body types.SpecTaskArchiveRequest true "Archive request"
// @Success 200 {object} types.SpecTask
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Failure 500 {object} types.APIError
// @Router /api/v1/spec-tasks/{taskId}/archive [patch]
// @Security BearerAuth
func (s *HelixAPIServer) archiveSpecTask(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	taskID := vars["taskId"]
	if taskID == "" {
		http.Error(w, "task ID is required", http.StatusBadRequest)
		return
	}

	var req types.SpecTaskArchiveRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Error().Err(err).Msg("Failed to decode archive request")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	// Detach from request context so DB mutations complete even if client disconnects
	ctx, cancel := detachContext(r.Context(), 30*time.Second)
	defer cancel()

	// Get existing task
	task, err := s.Store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get SpecTask for archiving")
		http.Error(w, "SpecTask not found", http.StatusNotFound)
		return
	}

	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Authorize user to archive task in the project
	if err := s.authorizeUserToSpecTask(ctx, user, task, types.ActionUpdate); err != nil {
		writeSpecTaskAuthzError(w, err)
		return
	}
	if rejectPreparingSpecTaskMutation(w, task) {
		return
	}

	// When archiving, by default stop any external agent still holding a
	// desktop for the task, so releasing a finished lane frees the sandbox.
	// That is the documented behaviour callers rely on (issue #3427); the
	// caller can now opt out with stop_agent=false.
	//
	// Stopping a desktop is slow (screenshot capture, container teardown,
	// billing settle, key revocation) and must not block the archive response.
	//
	// A live agent is a different matter: the default is deliberately safe and
	// refuses to kill an agent mid-turn, because a caller clearing finished
	// lanes while other work runs must not destroy an in-flight turn. Opting
	// in to stopping a live agent is explicit and logged.
	//
	// A stop keeps the workspace for a warm restart. destroy_workspace=true
	// destroys the desktop instead, under the same guards, so an automated
	// client that archives each finished task frees its disk immediately
	// rather than waiting for the orphan reaper's grace period.
	if req.Archived && req.StopAgentEnabled() {
		planningSessionID := task.PlanningSessionID
		keepAlive := task.KeepAlive
		stopCtx, stopCancel := detachContext(r.Context(), 5*time.Minute)
		go func() {
			defer stopCancel()

			// A live agent is only stopped when the caller asked for it. The
			// task status alone is not enough: a task can sit in an active
			// status while its agent is idle, and conversely an agent may
			// still be finishing after the status went terminal.
			if s.specTaskAgentIsLive(stopCtx, taskID, planningSessionID) {
				if !req.StopAgentExplicit {
					log.Info().
						Str("task_id", taskID).
						Str("session_id", planningSessionID).
						Str("status", string(task.Status)).
						Msg("Skipping agent stop when archiving: agent is still live (pass stop_agent=true to stop it anyway)")
					return
				}
				log.Info().
					Str("task_id", taskID).
					Str("session_id", planningSessionID).
					Str("status", string(task.Status)).
					Msg("Stopping live agent on archive: stop_agent was requested explicitly")
			}

			// Stop the external agent if it's running
			if planningSessionID != "" {
				session, sessionErr := s.Store.GetSession(stopCtx, planningSessionID)
				if sessionErr == nil && session.Metadata.AgentType == "zed_external" {
					s.teardownArchivedTaskDesktop(stopCtx, taskID, planningSessionID, keepAlive, req.DestroysWorkspace())
				}
			}

			// Stop any implementation session agents
			// Get all sessions for this task's project and stop ones related to this task
			externalAgent, agentErr := s.Store.GetSpecTaskExternalAgent(stopCtx, taskID)
			if agentErr == nil && externalAgent != nil && externalAgent.Status == "running" {
				stopErr := s.externalAgentExecutor.StopDesktop(stopCtx, externalAgent.ID)
				if stopErr != nil {
					log.Warn().
						Err(stopErr).
						Str("task_id", taskID).
						Str("agent_id", externalAgent.ID).
						Msg("Failed to stop external agent when archiving (continuing anyway)")
				} else {
					// Update agent status
					externalAgent.Status = "stopped"
					_ = s.Store.UpdateSpecTaskExternalAgent(stopCtx, externalAgent)

					log.Info().
						Str("task_id", taskID).
						Str("agent_id", externalAgent.ID).
						Msg("Stopped external agent when archiving")
				}
			}
		}()
	}

	// Update archived status
	task.Archived = req.Archived

	// Update in store
	err = s.Store.UpdateSpecTask(ctx, task)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to archive SpecTask")
		http.Error(w, fmt.Sprintf("failed to archive SpecTask: %v", err), http.StatusInternalServerError)
		return
	}

	action := "archived"
	if !req.Archived {
		action = "unarchived"
	}
	log.Info().Str("task_id", taskID).Bool("archived", req.Archived).Msgf("SpecTask %s", action)

	// Log audit event for archive/unarchive
	if s.auditLogService != nil {
		if req.Archived {
			s.auditLogService.LogTaskArchived(ctx, task, user.ID, user.Email)
		} else {
			s.auditLogService.LogTaskUnarchived(ctx, task, user.ID, user.Email)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(task)
}

// teardownArchivedTaskDesktop releases the planning-session desktop of a task
// being archived. A plain stop keeps the workspace for a warm restart; destroy
// also deletes the container's on-host data and the task's workspace checkout,
// which is what frees the disk. Destroy works on a desktop that is already
// stopped or that hydra no longer tracks: hydra removes whatever is still on
// disk. Keep Alive is an explicit instruction to keep the task's workspace, so
// it downgrades a destroy to a stop.
func (s *HelixAPIServer) teardownArchivedTaskDesktop(ctx context.Context, taskID, sessionID string, keepAlive, destroy bool) {
	logger := log.With().
		Str("task_id", taskID).
		Str("session_id", sessionID).
		Logger()

	if destroy && keepAlive {
		logger.Info().Msg("Not destroying workspace when archiving: task has Keep Alive; stopping instead")
		destroy = false
	}

	if destroy {
		if err := s.destroySessionAgent(ctx, sessionID, taskID, "spec task archived"); err != nil {
			logger.Warn().Err(err).Msg("Failed to destroy agent desktop and workspace when archiving (continuing anyway)")
			return
		}
		logger.Info().Msg("Destroyed agent desktop and workspace when archiving")
		return
	}

	if err := s.stopSessionAgent(ctx, sessionID, "spec task archived"); err != nil {
		logger.Warn().Err(err).Msg("Failed to stop agent session when archiving (continuing anyway)")
		return
	}
	logger.Info().Msg("Stopped agent session when archiving")
}

func getSpecificationStatus(taskStatus types.SpecTaskStatus) string {
	switch taskStatus {
	case types.TaskStatusBacklog:
		return "pending"
	case types.TaskStatusSpecGeneration:
		return "in_progress"
	case types.TaskStatusSpecReview:
		return "awaiting_review"
	case types.TaskStatusSpecRevision:
		return "revision_requested"
	case types.TaskStatusSpecApproved:
		return "completed"
	case types.TaskStatusSpecFailed:
		return "failed"
	default:
		if isImplementationStatus(taskStatus) {
			return "completed"
		}
		return "unknown"
	}
}

func getImplementationStatus(taskStatus types.SpecTaskStatus) string {
	switch taskStatus {
	case types.TaskStatusImplementationQueued:
		return "queued"
	case types.TaskStatusImplementation:
		return "in_progress"
	case types.TaskStatusImplementationReview:
		return "code_review"
	case types.TaskStatusDone:
		return "completed"
	case types.TaskStatusImplementationFailed:
		return "failed"
	default:
		return "pending"
	}
}

func isImplementationStatus(status types.SpecTaskStatus) bool {
	implementationStatuses := []types.SpecTaskStatus{
		types.TaskStatusImplementationQueued,
		types.TaskStatusImplementation,
		types.TaskStatusImplementationReview,
		types.TaskStatusDone,
		types.TaskStatusImplementationFailed,
	}
	for _, s := range implementationStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// Response types
type TaskSpecsResponse struct {
	TaskID             string               `json:"task_id"`
	Status             types.SpecTaskStatus `json:"status"`
	OriginalPrompt     string               `json:"original_prompt"`
	RequirementsSpec   string               `json:"requirements_spec"`
	TechnicalDesign    string               `json:"technical_design"`
	ImplementationPlan string               `json:"implementation_plan"`
	SpecApprovedBy     string               `json:"spec_approved_by,omitempty"`
	SpecApprovedAt     *time.Time           `json:"spec_approved_at,omitempty"`
	SpecRevisionCount  int                  `json:"spec_revision_count"`
}

type TaskProgressResponse struct {
	TaskID         string                   `json:"task_id"`
	Status         string                   `json:"status"`
	CreatedAt      time.Time                `json:"created_at"`
	UpdatedAt      time.Time                `json:"updated_at"`
	Specification  PhaseProgress            `json:"specification"`
	Implementation PhaseProgress            `json:"implementation"`
	Checklist      *types.ChecklistProgress `json:"checklist,omitempty"` // Progress from tasks.md
}

type PhaseProgress struct {
	Status        string     `json:"status"`
	Agent         string     `json:"agent,omitempty"`
	SessionID     string     `json:"session_id,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
	RevisionCount int        `json:"revision_count,omitempty"`
}

// getChecklistProgress fetches task checklist progress from helix-specs branch
func (s *HelixAPIServer) getChecklistProgress(ctx context.Context, task *types.SpecTask) *types.ChecklistProgress {
	// Get the project's default repository
	project, err := s.Store.GetProject(ctx, task.ProjectID)
	if err != nil {
		log.Debug().Err(err).Str("project_id", task.ProjectID).Msg("Could not get project for checklist progress")
		return nil
	}

	if project.DefaultRepoID == "" {
		return nil
	}

	// Get repository path
	repo, err := s.gitRepositoryService.GetRepository(ctx, project.DefaultRepoID)
	if err != nil {
		log.Debug().Err(err).Str("repo_id", project.DefaultRepoID).Msg("Could not get repository for checklist progress")
		return nil
	}

	// Parse task progress from tasks.md in helix-specs branch.
	// No need to sync from upstream - helix-specs is only written by Helix agents,
	// so our middle repo always has the latest data.
	taskProgress, parseErr := services.ParseTaskProgress(repo.LocalPath, task.ID, task.DesignDocPath)
	if parseErr != nil {
		log.Debug().Err(parseErr).Str("task_id", task.ID).Msg("Could not parse task progress from helix-specs")
		return nil
	}

	// Convert to response type
	checklist := &types.ChecklistProgress{
		Tasks:          make([]types.ChecklistItem, len(taskProgress.Tasks)),
		TotalTasks:     taskProgress.TotalTasks,
		CompletedTasks: taskProgress.CompletedTasks,
		ProgressPct:    taskProgress.ProgressPct,
	}

	for i, t := range taskProgress.Tasks {
		checklist.Tasks[i] = types.ChecklistItem{
			Index:       t.Index,
			Description: t.Description,
			Status:      string(t.Status),
		}
	}

	if taskProgress.InProgressTask != nil {
		checklist.InProgressTask = &types.ChecklistItem{
			Index:       taskProgress.InProgressTask.Index,
			Description: taskProgress.InProgressTask.Description,
			Status:      string(taskProgress.InProgressTask.Status),
		}
	}

	return checklist
}

// getBoardSettings godoc
// @Summary Get board settings for spec tasks
// @Description Get the Kanban board settings (WIP limits) of a project
// @Tags spec-driven-tasks
// @Produce json
// @Param project_id query string true "Project ID"
// @Success 200 {object} types.BoardSettings
// @Failure 400 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Router /api/v1/spec-tasks/board-settings [get]
// @Security BearerAuth
func (s *HelixAPIServer) getBoardSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	project, ok := s.loadBoardSettingsProject(w, r, types.ActionGet)
	if !ok {
		return
	}

	boardSettings := types.BoardSettings{
		WIPLimits: types.WIPLimits{Planning: 3, Review: 2},
	}
	if project.Metadata.BoardSettings != nil {
		boardSettings = *project.Metadata.BoardSettings
	}
	if boardSettings.WIPLimits.Implementation <= 0 {
		limit, err := services.ProjectImplementationWIPLimit(ctx, s.Store, project)
		if err != nil {
			log.Error().Err(err).Str("project_id", project.ID).Msg("failed to resolve implementation WIP limit")
			http.Error(w, "failed to resolve board settings", http.StatusInternalServerError)
			return
		}
		boardSettings.WIPLimits.Implementation = limit
	}

	writeResponse(w, boardSettings, http.StatusOK)
}

// updateBoardSettings godoc
// @Summary Update board settings for spec tasks
// @Description Update the Kanban board settings (WIP limits) of a project
// @Tags spec-driven-tasks
// @Accept json
// @Produce json
// @Param project_id query string true "Project ID"
// @Param request body types.BoardSettings true "Board settings"
// @Success 200 {object} types.BoardSettings
// @Failure 400 {object} types.APIError
// @Failure 403 {object} types.APIError
// @Failure 404 {object} types.APIError
// @Router /api/v1/spec-tasks/board-settings [put]
// @Security BearerAuth
func (s *HelixAPIServer) updateBoardSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	project, ok := s.loadBoardSettingsProject(w, r, types.ActionUpdate)
	if !ok {
		return
	}

	var settings types.BoardSettings
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
		http.Error(w, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}
	if settings.WIPLimits.Planning < 0 || settings.WIPLimits.Review < 0 || settings.WIPLimits.Implementation < 0 {
		http.Error(w, "WIP limits must not be negative", http.StatusBadRequest)
		return
	}

	project.Metadata.BoardSettings = &settings
	project.UpdatedAt = time.Now()
	if err := s.Store.UpdateProject(ctx, project); err != nil {
		log.Error().Err(err).Str("project_id", project.ID).Msg("failed to save board settings")
		http.Error(w, "failed to save board settings", http.StatusInternalServerError)
		return
	}

	writeResponse(w, settings, http.StatusOK)
}

// loadBoardSettingsProject resolves the project named by the required
// project_id query parameter and authorizes the caller for action. A missing
// project and one the caller cannot read answer the same 404; a reader who
// may not update gets 403.
func (s *HelixAPIServer) loadBoardSettingsProject(w http.ResponseWriter, r *http.Request, action types.Action) (*types.Project, bool) {
	ctx := r.Context()
	user := getRequestUser(r)
	projectID := r.URL.Query().Get("project_id")
	if projectID == "" {
		http.Error(w, "project_id is required", http.StatusBadRequest)
		return nil, false
	}

	project, err := s.Store.GetProject(ctx, projectID)
	if err != nil {
		writeStoreLookupError(w, err, "project")
		return nil, false
	}
	if err := s.authorizeUserToProject(ctx, user, project, types.ActionGet); err != nil {
		http.Error(w, "project not found", http.StatusNotFound)
		return nil, false
	}
	if action != types.ActionGet {
		if err := s.authorizeUserToProject(ctx, user, project, action); err != nil {
			http.Error(w, "not authorized to change this project's board settings", http.StatusForbidden)
			return nil, false
		}
	}
	return project, true
}

// deriveAgentWorkState maps the SandboxState + latest-interaction state to a
// coarse work-state used by the project board card UI.
//
//	sandbox=absent/starting → ""        (UI falls back to sandbox status hint)
//	sandbox=running, latest=Waiting     → "working"
//	sandbox=running, anything else      → "idle"
//
// Only InteractionStateWaiting counts as "working". Editing/None/Complete/Error
// and a missing interaction all collapse to "idle" — the brief gap between row
// insert (state="") and the worker setting state="waiting" can flicker a card
// to "Idle" at poll time, which is acceptable at 30s polling.
func deriveAgentWorkState(task *types.SpecTask, latest *types.Interaction) types.AgentWorkState {
	if task.SandboxState != "running" {
		return ""
	}

	if latest != nil && latest.State == types.InteractionStateWaiting {
		return types.AgentWorkStateWorking
	}
	return types.AgentWorkStateIdle
}

// specTaskAgentIsLive reports whether the task still has an agent that would
// lose in-flight work if its desktop were stopped right now.
//
// Archiving a spec task is bookkeeping (issue #3427): it must not kill an agent
// that is still working. Callers use this to decide whether stopping is safe.
// It is deliberately pessimistic — any of the following counts as live, because
// the cost of wrongly stopping is a lost agent turn while the cost of wrongly
// skipping is a desktop that the caller can stop explicitly:
//
//   - the external-agent row says "running" or "starting", or
//   - the session reports the agent as "running" / "starting" / "restarting", or
//   - the latest interaction is still waiting (the agent is mid-turn).
func (s *HelixAPIServer) specTaskAgentIsLive(ctx context.Context, taskID, planningSessionID string) bool {
	// The external-agent probe is best-effort: "no agent row" is an ordinary
	// store error here and means nothing is running, so only the session and
	// interaction probes below can claim the agent is live.
	agent, err := s.Store.GetSpecTaskExternalAgent(ctx, taskID)
	if err == nil && agent != nil {
		switch agent.Status {
		case "running", "starting":
			return true
		}
	}

	if planningSessionID == "" {
		return false
	}

	session, err := s.Store.GetSession(ctx, planningSessionID)
	if err != nil {
		log.Warn().Err(err).Str("task_id", taskID).Str("session_id", planningSessionID).
			Msg("Session liveness probe failed; treating the agent as live so archiving does not stop it")
		return true
	}
	if session != nil {
		switch session.Metadata.ExternalAgentStatus {
		case "running", "starting", "restarting":
			return true
		}
	}

	latestBySession, err := s.Store.GetLatestInteractionsForSessions(ctx, []string{planningSessionID})
	if err != nil {
		log.Warn().Err(err).Str("task_id", taskID).Str("session_id", planningSessionID).
			Msg("Interaction liveness probe failed; treating the agent as live so archiving does not stop it")
		return true
	}
	if latest := latestBySession[planningSessionID]; latest != nil && latest.State == types.InteractionStateWaiting {
		return true
	}

	return false
}
