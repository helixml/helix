package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/data"
	"github.com/helixml/helix/api/pkg/model"
	oai "github.com/helixml/helix/api/pkg/openai"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/helixml/helix/api/pkg/util/llm"
	openai "github.com/sashabaranov/go-openai"
	"gorm.io/gorm"

	"github.com/rs/zerolog/log"
)

// liveExternalAgentStatus reconciles the session's stored external_agent_status
// against a live executor probe, and is the single place that decision is made.
// Both getSession and listTasks call it; they used to carry inline copies that
// had already drifted apart (the list one was right, the session one downgraded
// in-flight boots to "stopped").
//
// The rule:
//
//   - Status "starting" or "restarting" → trust the DB. A boot is in flight.
//     Hydra sets "starting" BEFORE the container exists, and
//     restartSessionContainer sets "restarting" before tearing the old one
//     down, so in both windows the executor legitimately doesn't know about the
//     session. Downgrading here is what made the UI show "Desktop Paused" and a
//     "Start sandbox" button for the whole 30-90s boot. It also must not
//     UPGRADE to "running": the container can be up in Docker before RevDial
//     connects, and claiming "running" early causes ScreenshotViewer 503s.
//   - No ContainerName → trust the DB. Nothing to probe.
//   - Otherwise (status "running" or "" with a container) → probe. A failed
//     probe means the container is genuinely gone, so "stopped".
func (apiServer *HelixAPIServer) liveExternalAgentStatus(session *types.Session) string {
	status := session.Metadata.ExternalAgentStatus

	if status == "starting" || status == "restarting" {
		return status
	}
	if session.Metadata.ContainerName == "" {
		return status
	}
	if apiServer.externalAgentExecutor == nil {
		return "stopped"
	}
	if _, err := apiServer.externalAgentExecutor.GetSession(session.ID); err != nil {
		return "stopped"
	}
	return "running"
}

// getSession godoc
// @Summary Get a session by ID
// @Description Get a session by ID
// @Tags    sessions
// @Success 200 {object} types.Session
// @Param id path string true "Session ID"
// @Param skipInteractions query string false "Set to '1' to omit interactions from the response"
// @Router /api/v1/sessions/{id} [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) getSession(rw http.ResponseWriter, req *http.Request) {
	id := mux.Vars(req)["id"]
	if id == "" {
		http.Error(rw, "cannot load session without id", http.StatusBadRequest)
		return
	}
	ctx := req.Context()
	user := getRequestUser(req)
	// This route sits on the optional-auth router; refuse anonymous callers
	// before the lookup so the response does not depend on whether the id exists.
	if !hasUser(user) {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return
	}

	session, err := apiServer.Store.GetSession(ctx, id)
	if err != nil {
		writeStoreLookupError(rw, err, "session")
		return
	}

	err = apiServer.authorizeUserToSession(ctx, user, session, types.ActionGet)
	if err != nil {
		log.Ctx(ctx).Debug().Err(err).Str("session_id", id).Msg("session access refused")
		http.Error(rw, "not authorized to access this session", http.StatusForbidden)
		return
	}

	// Determine external agent status (cheap RPC, no DB).
	agentStatus := apiServer.liveExternalAgentStatus(session)

	// Whether a message sent right now would reach the agent.
	//
	// agentStatus above answers "is the container up", which is the question
	// that has been silently standing in for this one. They come apart exactly
	// when it matters: container running, Zed never connected, every message
	// the customer sends dies in a stuck interaction.
	session.Metadata.ExternalAgentConnected = apiServer.isExternalAgentConnected(session.ID)

	// Compute a lightweight ETag from cheap metadata — avoids loading full interactions
	// on cache hits (the expensive part). Components: session row updated_at, interaction
	// count + max updated_at (single aggregate query), and runtime agent status.
	interactionCount, maxInteractionUpdated, err := apiServer.Store.GetInteractionsSummary(ctx, id, session.GenerationID)
	if err != nil {
		log.Ctx(ctx).Error().Err(err).Str("session_id", id).Msg("failed to load session interactions")
		http.Error(rw, "failed to load session", http.StatusInternalServerError)
		return
	}

	etag := fmt.Sprintf(`"%x-%x-%d-%x-%s-%t"`,
		session.Updated.UnixNano(),
		maxInteractionUpdated.UnixNano(),
		interactionCount,
		session.GenerationID,
		agentStatus,
		session.Metadata.ExternalAgentConnected,
	)

	rw.Header().Set("ETag", etag)
	// must-revalidate: cache the response but always revalidate with the server.
	// private: only the browser cache (not shared proxies like Caddy) may cache it.
	// must-revalidate is required (not just no-cache) because responses to requests
	// with Authorization headers are not cacheable otherwise per RFC 7234 §3.2.
	rw.Header().Set("Cache-Control", "private, no-cache, must-revalidate")

	if match := req.Header.Get("If-None-Match"); match == etag {
		rw.WriteHeader(http.StatusNotModified)
		return
	}

	// Cache miss — load interactions unless caller opts out.
	// EmbeddedSessionView passes skipInteractions=1 and fetches interactions
	// separately via the paginated interactions endpoint.
	if req.URL.Query().Get("skipInteractions") != "1" {
		interactions, _, err := apiServer.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
			SessionID:    id,
			GenerationID: session.GenerationID,
			PerPage:      1000,
		})
		if err != nil {
			log.Ctx(ctx).Error().Err(err).Str("session_id", id).Msg("failed to load session interactions")
			http.Error(rw, "failed to load session", http.StatusInternalServerError)
			return
		}
		session.Interactions = interactions
	}
	session.Metadata.ExternalAgentStatus = agentStatus

	rw.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(rw).Encode(session); err != nil {
		log.Ctx(ctx).Error().Err(err).Msg("failed to encode session response")
	}
}

// listSessions godoc
// @Summary List sessions
// @Description List sessions
// @Tags    sessions
// @Param   page            query    int     false  "Page number"
// @Param   page_size       query    int     false  "Page size"
// @Param   org_id				  query    string  false  "Organization slug or ID"
// @Param   app_id          query    string  false  "App ID"
// @Param   search          query    string  false  "Search sessions by name"
// @Param   project_id      query    string  false  "Project ID"
// @Param   project_scope   query    string  false  "Project grouping scope: project or none"
// @Param   sort            query    string  false  "Sort order: created, updated, or last_message"
// @Param   session_role    query    string  false  "Filter by session role (e.g. job)"
// @Param   include_external_agents query bool false "Include external agent sessions"
// @Param   external_agent_id query  string  false  "Only the sessions Helix created for threads opened on this external agent connection (session id the agent connected with). The connection session itself is not included. Implies include_external_agents."
// @Param   archived        query    bool    false  "Return only archived sessions instead of only unarchived ones"
// @Param   owner_id        query    string  false  "List another org member's sessions (requires org_id); limited to projects the caller can access unless they own the org"
// @Param   all_members     query    bool    false  "List every member's chats in one project (requires org_id, project_id and project_scope=project)"
// @Success 200 {object} types.PaginatedSessionsList
// @Router /api/v1/sessions [get]
// @Security BearerAuth
func (apiServer *HelixAPIServer) listSessions(_ http.ResponseWriter, req *http.Request) (*types.PaginatedSessionsList, error) {
	ctx := req.Context()
	user := getRequestUser(req)
	projectScope := req.URL.Query().Get("project_scope")
	if projectScope != "" && projectScope != "project" && projectScope != "none" {
		return nil, system.NewHTTPError400("project_scope must be project or none")
	}
	projectID := req.URL.Query().Get("project_id")
	if projectScope == "project" && projectID == "" {
		return nil, system.NewHTTPError400("project_id is required when project_scope is project")
	}
	sortBy := req.URL.Query().Get("sort")
	if sortBy != "" && sortBy != "created" && sortBy != "updated" && sortBy != "last_message" {
		return nil, system.NewHTTPError400("sort must be created, updated, or last_message")
	}
	// Archived sessions are hidden by default; ?archived=true is how the sidebar's
	// Archived view retrieves them so archiving stays reversible.
	archivedOnly := req.URL.Query().Get("archived") == "true"

	externalAgentID := req.URL.Query().Get("external_agent_id")

	query := store.ListSessionsQuery{
		Search:                req.URL.Query().Get("search"),
		AppID:                 req.URL.Query().Get("app_id"),
		ProjectID:             projectID,
		ProjectScope:          projectScope,
		SortBy:                sortBy,
		SessionRole:           req.URL.Query().Get("session_role"),
		IncludeExternalAgents: req.URL.Query().Get("include_external_agents") == "true" || externalAgentID != "",
		ExternalAgentID:       externalAgentID,
		ExcludeArchived:       !archivedOnly,
		ArchivedOnly:          archivedOnly,
	}
	query.Owner = user.ID
	query.OwnerType = user.Type

	// Another member's sessions are only meaningful inside an org: that is
	// where shared projects make them visible to the caller at all.
	ownerID := req.URL.Query().Get("owner_id")
	if ownerID == user.ID {
		ownerID = ""
	}
	allMembers := req.URL.Query().Get("all_members") == "true"

	// Extract organization_id query parameter if present
	orgID := req.URL.Query().Get("org_id")
	if orgID == "" && user.TokenType == types.TokenTypeAPIKey {
		orgID = user.OrganizationID
	}
	if orgID != "" {
		// Lookup org
		// An unknown org and one the caller cannot use answer the same 404
		// without echoing the requested reference.
		org, err := apiServer.lookupOrg(ctx, orgID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, system.NewHTTPError404("organization not found")
			}
			log.Ctx(ctx).Error().Err(err).Msg("failed to look up organization for session list")
			return nil, system.NewHTTPError500("failed to look up organization")
		}

		orgID = org.ID

		membership, err := apiServer.authorizeOrgMember(ctx, user, orgID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) || errors.Is(err, orgstore.ErrKeyOrgScope) {
				return nil, system.NewHTTPError404("organization not found")
			}
			log.Ctx(ctx).Error().Err(err).Msg("failed to check organization membership for session list")
			return nil, system.NewHTTPError500("failed to check organization membership")
		}

		query.OrganizationID = orgID

		if ownerID != "" {
			if err := apiServer.scopeSessionsToOrgMember(ctx, &query, user, membership, ownerID); err != nil {
				return nil, err
			}
		}
		if allMembers {
			// One project, everyone in it. Project access is exactly the
			// condition under which authorizeUserToSession lets the caller
			// open any of these sessions, so the same check gates the list.
			if projectScope != "project" {
				return nil, system.NewHTTPError400("all_members requires project_id and project_scope=project")
			}
			if err := apiServer.authorizeUserToProjectByID(ctx, user, projectID, types.ActionGet); err != nil {
				return nil, system.NewHTTPError403(err.Error())
			}
			query.AnyOwner = true
		}
	} else if ownerID != "" || allMembers {
		return nil, system.NewHTTPError400("owner_id and all_members require org_id")
	} else {
		// When no organization is specified, we only want personal sessions
		// Setting empty string explicitly ensures we only get sessions with no organization
		query.OrganizationID = ""
	}

	// A project-scoped key lists only its own project's sessions.
	if user.ProjectID != "" {
		if projectID != "" && projectID != user.ProjectID {
			return nil, system.NewHTTPError403(errProjectScopedKey.Error())
		}
		allowed := []string{user.ProjectID}
		if query.RestrictToProjects {
			// Already bounded (e.g. owner_id): keep only the key's project.
			allowed = allowed[:0]
			for _, id := range query.ProjectIDs {
				if id == user.ProjectID {
					allowed = append(allowed, id)
				}
			}
		}
		query.RestrictToProjects = true
		query.ProjectIDs = allowed
	}
	// A task-confined key lists only its own task's sessions.
	if user.TaskConfined {
		query.SpecTaskID = user.SpecTaskID
	}

	// Parse query parameters
	page, err := strconv.Atoi(req.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 0
	}

	pageSize, err := strconv.Atoi(req.URL.Query().Get("page_size"))
	if err != nil || pageSize < 1 {
		pageSize = 50 // Default page size
	}

	query.Page = page
	query.PerPage = pageSize

	sessions, totalCount, err := apiServer.Store.ListSessions(ctx, query)
	if err != nil {
		return nil, err
	}

	sessionSummaries := []*types.SessionSummary{}
	appsByID := make(map[string]*types.App)
	missingApps := make(map[string]struct{})
	for _, session := range sessions {
		summary, err := data.GetSessionSummary(session)
		if err != nil {
			log.Error().Err(err).Str("session_id", session.ID).Msg("failed to get session summary")
			continue
		}
		if summary.AppID != "" {
			app, ok := appsByID[summary.AppID]
			if !ok {
				if _, missing := missingApps[summary.AppID]; !missing {
					app, err = apiServer.Store.GetApp(ctx, summary.AppID)
					if err != nil {
						missingApps[summary.AppID] = struct{}{}
						log.Warn().Err(err).Str("app_id", summary.AppID).Msg("failed to resolve current agent config for session summary")
					} else {
						appsByID[summary.AppID] = app
					}
				}
			}
			if app != nil {
				applyCurrentAgentInfoToSummary(summary, app)
			}
		}
		sessionSummaries = append(sessionSummaries, summary)
	}

	return &types.PaginatedSessionsList{
		Sessions:   sessionSummaries,
		Page:       page,
		PageSize:   pageSize,
		TotalCount: totalCount,
		TotalPages: int(math.Ceil(float64(totalCount) / float64(pageSize))),
	}, nil
}

// scopeSessionsToOrgMember points a session list at another org member's
// sessions, bounded to the projects the caller can read (every project for an
// org owner, subject to their credential's project scope). Chats outside any
// project are personal and never listed for someone else, owner or not —
// the sidebar's rule, one notch stricter than authorizeUserToSession.
func (apiServer *HelixAPIServer) scopeSessionsToOrgMember(
	ctx context.Context,
	query *store.ListSessionsQuery,
	user *types.User,
	membership *types.OrganizationMembership,
	ownerID string,
) error {
	if _, err := apiServer.Store.GetOrganizationMembership(ctx, &store.GetOrganizationMembershipQuery{
		OrganizationID: query.OrganizationID,
		UserID:         ownerID,
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return system.NewHTTPError404("owner is not a member of this organization")
		}
		return system.NewHTTPError500(err.Error())
	}

	query.Owner = ownerID
	query.OwnerType = types.OwnerTypeUser

	projects, err := apiServer.visibleOrganizationProjects(ctx, user, query.OrganizationID, membership, types.ActionGet, false)
	if err != nil {
		return system.NewHTTPError500(err.Error())
	}
	query.RestrictToProjects = true
	query.ProjectIDs = make([]string, 0, len(projects))
	for _, project := range projects {
		query.ProjectIDs = append(query.ProjectIDs, project.ID)
	}
	return nil
}

func currentAgentInfo(app *types.App, assistantID string) (types.CodeAgentRuntime, string, bool) {
	assistant := data.GetAssistant(app, assistantID)
	if assistant == nil || assistant.AgentType != types.AgentTypeZedExternal {
		return "", "", false
	}
	runtime := assistant.CodeAgentRuntime
	if runtime == "" {
		runtime = types.CodeAgentRuntimeZedAgent
	}
	modelName := assistant.Model
	if runtime == types.CodeAgentRuntimeClaudeCode &&
		assistant.CodeAgentCredentialType.IsSubscription() &&
		assistant.ClaudeSubscriptionModel != "" {
		modelName = assistant.ClaudeSubscriptionModel
	}
	if modelName == "" {
		modelName = assistant.GenerationModel
	}
	return runtime, modelName, true
}

func applyCurrentAgentInfoToSummary(summary *types.SessionSummary, app *types.App) {
	if summary.Metadata.CodeAgentConfig != nil {
		return
	}
	runtime, modelName, ok := currentAgentInfo(app, summary.Metadata.AssistantID)
	if !ok {
		return
	}
	summary.Metadata.CodeAgentRuntime = runtime
	summary.Metadata.ZedAgentName = runtime.ZedAgentName()
	// The session's model_name is only the Helix inference model captured when
	// the row was created. ACP harnesses resolve their model from the app, which
	// may change later, so the app is authoritative for this projection.
	summary.ModelName = modelName
}

// deleteSession godoc
// @Summary Delete a session by ID
// @Description Delete a session by ID
// @Tags    sessions
// @Success 200 {object} types.Session
// @Param id path string true "Session ID"
// @Router /api/v1/sessions/{id} [delete]
// @Security BearerAuth
func (apiServer *HelixAPIServer) deleteSession(_ http.ResponseWriter, req *http.Request) (*types.Session, *system.HTTPError) {

	id := mux.Vars(req)["id"]
	if id == "" {
		return nil, system.NewHTTPError400("cannot load session without id")
	}
	ctx := req.Context()
	user := getRequestUser(req)

	session, err := apiServer.Store.GetSession(ctx, id)
	if err != nil {
		return nil, storeLookupError(err, "session")
	}

	err = apiServer.authorizeUserToSession(ctx, user, session, types.ActionDelete)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if apiServer.externalAgentExecutor != nil &&
		(session.ModelName == "external_agent" || session.Metadata.AgentType == string(types.AgentTypeZedExternal)) {
		if err := destroyDesktopUnlessHostGone(ctx, apiServer.externalAgentExecutor, session.ID, ""); err != nil {
			return nil, system.NewHTTPError500(err.Error())
		}
	}

	// Revoke any preview-token vhost routes pointing at this session
	// before the session row disappears; otherwise the share-* URLs
	// would 502 with no path to clean them up.
	if err := apiServer.Store.DeleteVHostRoutesByTarget(ctx, types.VHostTargetSandboxPreview, session.ID); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Msg("failed to revoke preview tokens before session delete")
	}

	// Remove any inline visualizations (html_render pages) stored for the
	// session so they are deleted with the thread. Best-effort: a missing
	// folder is fine and must not block deletion.
	if apiServer.Controller != nil {
		if err := apiServer.Controller.FilestoreVisualizationsDelete(ctx, session.Owner, session.ID); err != nil {
			log.Debug().Err(err).Str("session_id", session.ID).Msg("no visualizations to clean up (or cleanup failed)")
		}
	}

	// The desktop is gone by now, so no new samples arrive; the tombstone
	// drops any still in flight.
	if err := apiServer.deleteSessionResources([]string{session.ID}); err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to remove resource history: %s", err))
	}

	return system.DefaultController(apiServer.Store.DeleteSession(req.Context(), session.ID))
}

// updateSession godoc
// @Summary Update a session by ID
// @Description Update a session by ID
// @Tags    sessions
// @Param id path string true "Session ID"
// @Param request body types.Session true "Session to update"
// @Success 200 {object} types.Session
// @Router /api/v1/sessions/{id} [put]
// @Security BearerAuth
func (apiServer *HelixAPIServer) updateSession(_ http.ResponseWriter, req *http.Request) (*types.Session, *system.HTTPError) {
	id := mux.Vars(req)["id"]
	if id == "" {
		return nil, system.NewHTTPError400("cannot load session without id")
	}
	ctx := req.Context()
	user := getRequestUser(req)

	session, err := apiServer.Store.GetSession(ctx, id)
	if err != nil {
		return nil, storeLookupError(err, "session")
	}

	err = apiServer.authorizeUserToSession(ctx, user, session, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	var update struct {
		Name      *string `json:"name"`
		Provider  *string `json:"provider"`
		ModelName *string `json:"model_name"`
	}

	err = json.NewDecoder(req.Body).Decode(&update)
	if err != nil {
		return nil, jsonDecodeHTTPError(err)
	}

	if update.Name != nil {
		session.Name = *update.Name
	}
	if update.Provider != nil {
		if err := apiServer.validateSessionProviderRef(ctx, *update.Provider, session.OrganizationID, session.Owner); err != nil {
			return nil, system.NewHTTPError400(err.Error())
		}
		session.Provider = *update.Provider
	}
	if update.ModelName != nil {
		session.ModelName = *update.ModelName
	}

	updated, err := apiServer.Store.UpdateSession(req.Context(), *session)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return updated, nil
}

// archiveSession godoc
// @Summary Archive or unarchive a session
// @Description Archive a session to hide it from normal session lists, or unarchive it to restore it
// @Tags sessions
// @Accept json
// @Produce json
// @Param id path string true "Session ID"
// @Param request body types.SessionArchiveRequest true "Archive request"
// @Success 200 {object} types.Session
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Router /api/v1/sessions/{id}/archive [patch]
// @Security BearerAuth
func (s *HelixAPIServer) archiveSession(_ http.ResponseWriter, req *http.Request) (*types.Session, *system.HTTPError) {
	sessionID := mux.Vars(req)["id"]
	if sessionID == "" {
		return nil, system.NewHTTPError400("session ID is required")
	}

	var archiveReq types.SessionArchiveRequest
	if err := json.NewDecoder(req.Body).Decode(&archiveReq); err != nil {
		return nil, system.NewHTTPError400("invalid archive request")
	}

	ctx, cancel := detachContext(req.Context(), 30*time.Second)
	defer cancel()

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, system.NewHTTPError404("session not found")
	}
	if err := s.authorizeUserToSession(ctx, getRequestUser(req), session, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if session.Archived == archiveReq.Archived {
		return session, nil
	}

	if archiveReq.Archived && session.Metadata.AgentType == "zed_external" && s.externalAgentExecutor != nil {
		orgAgentSession, err := s.isOrgAgentSession(ctx, session)
		if err != nil {
			return nil, system.NewHTTPError500(err.Error())
		}
		if !orgAgentSession {
			if err := s.externalAgentExecutor.StopDesktop(ctx, sessionID); err != nil {
				return nil, system.NewHTTPError500(fmt.Sprintf("failed to stop external agent while archiving session: %s", err))
			}
		}
	}

	session.Archived = archiveReq.Archived
	updated, err := s.Store.UpdateSession(ctx, *session)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	log.Info().Str("session_id", sessionID).Bool("archived", archiveReq.Archived).Msg("updated session archive state")
	return updated, nil
}

func (s *HelixAPIServer) isOrgAgentSession(ctx context.Context, session *types.Session) (bool, error) {
	if session.Metadata.OrgWorkerID != "" {
		return true, nil
	}
	if session.OrganizationID == "" || session.ParentApp == "" || s.helixOrg == nil || s.helixOrg.store == nil || s.helixOrg.store.Nodes == nil {
		return false, nil
	}

	nodes, err := s.helixOrg.store.Nodes.List(ctx, session.OrganizationID)
	if err != nil {
		return false, fmt.Errorf("list Org Bots while archiving session: %w", err)
	}
	for _, node := range nodes {
		if node.AgentID == session.ParentApp {
			return true, nil
		}
	}
	return false, nil
}

// startSessionHandler godoc
// @Summary Start new text completion session
// @Description Start new text completion session. Can be used to start or continue a session with the Helix API.
// @Tags    chat

// @Success 200 {object} types.OpenAIResponse
// @Param request    body types.SessionChatRequest true "Request body with the message and model to start chat completion.")
// @Router /api/v1/sessions/chat [post]
// @Security BearerAuth
func (s *HelixAPIServer) startChatSessionHandler(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	user := getRequestUser(req)

	body, err := io.ReadAll(io.LimitReader(req.Body, 10*MEGABYTE))
	if err != nil {
		log.Error().Err(err).Msg("error reading body")
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}

	var startReq types.SessionChatRequest
	err = json.Unmarshal(body, &startReq)
	if err != nil {
		http.Error(rw, jsonDecodeErrorMessage(err), http.StatusBadRequest)
		return
	}
	provenance, err := requestTurnProvenance(ctx, user)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}

	// Priority is to use the app ID coming from the authentication context,
	// this means that the caller is using app specific API key
	if user.AppID != "" {
		startReq.AppID = user.AppID
	} else {
		// Allow overriding from URL queries
		if appID := req.URL.Query().Get("app_id"); appID != "" {
			startReq.AppID = appID
		}
	}

	var (
		generateSessionNameProvider string
		generateSessionNameModel    string
	)

	ctx = oai.SetContextAppID(ctx, startReq.AppID)

	if assistantID := req.URL.Query().Get("assistant_id"); assistantID != "" {
		startReq.AssistantID = assistantID
	}

	// messageContextLimit - how many messages to keep in the context,
	// configured by the app
	var messageContextLimit int
	var agentType string
	// orgBotApp is set when the chat is with an Org Bot's app.
	var orgBotApp *types.App

	if startReq.AppID == "" {
		// If organization ID is set, check if user is a member of the organization
		if startReq.OrganizationID != "" {
			_, err := s.authorizeOrgMember(req.Context(), user, startReq.OrganizationID)
			if err != nil {
				http.Error(rw, "You do not have access to the organization with the id: "+startReq.OrganizationID, http.StatusForbidden)
				return
			}
		}

		// Setting default message context limit
		messageContextLimit = s.Cfg.Inference.DefaultContextLimit
		agentType = startReq.AgentType
	} else {
		// If app ID is set, load the app
		app, err := s.Store.GetAppWithTools(req.Context(), startReq.AppID)
		if err != nil {
			log.Error().Err(err).Str("app_id", startReq.AppID).Msg("Failed to load app")
			http.Error(rw, "Failed to load app: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// Check if the user has access to the app
		if err := s.authorizeUserToApp(req.Context(), user, app, types.ActionGet); err != nil {
			log.Error().Err(err).Str("app_id", startReq.AppID).Str("user_id", user.ID).Msg("User doesn't have access to app")
			http.Error(rw, "You do not have access to the app with the id: "+startReq.AppID, http.StatusForbidden)
			return
		}

		if app.AgentKind == types.AgentKindOrg {
			orgBotApp = app
		}

		// Set organization ID if not set yet
		if app.OrganizationID != "" {
			startReq.OrganizationID = app.OrganizationID
		}

		// Determine agent type from assistant configuration
		agentType = getAgentTypeFromApp(app, startReq)
		log.Debug().
			Str("app_id", startReq.AppID).
			Str("determined_agent_type", agentType).
			Msg("Determined agent type from app configuration")

		// Load external agent config from app if agent type is external
		if agentType == "zed_external" && startReq.ExternalAgentConfig == nil {
			if app.Config.Helix.ExternalAgentConfig != nil {
				// Check if the config has meaningful values (display settings)
				appConfig := app.Config.Helix.ExternalAgentConfig
				if appConfig.Resolution != "" || appConfig.DesktopType != "" || appConfig.DisplayWidth > 0 {
					startReq.ExternalAgentConfig = appConfig
					log.Debug().
						Str("app_id", startReq.AppID).
						Msg("Loaded external agent config from app configuration")
				}
			}
		}

		// Get the assistant from the app (use AssistantID if specified, otherwise default to first assistant)
		{
			var assistant *types.AssistantConfig
			assistantID := startReq.AssistantID
			if assistantID == "" {
				assistantID = "0" // Default to first assistant
			}
			assistant = data.GetAssistant(app, assistantID)

			// Update the model if the assistant has one. For helix_agent the
			// GenerationModel field carries the real selection; for external
			// agents (zed_external) the source of truth is Model/Provider —
			// GenerationModel there is a stale helix_agent template default
			// (gpt-4o) that must not win.
			if assistant.AgentType == types.AgentTypeHelixAgent && assistant.GenerationModel != "" {
				startReq.Model = assistant.GenerationModel
				if assistant.GenerationModelProvider != "" {
					startReq.Provider = types.Provider(assistant.GenerationModelProvider)
				}
			} else if assistant.Model != "" {
				startReq.Model = assistant.Model
			} else if assistant.GenerationModel != "" {
				startReq.Model = assistant.GenerationModel
				if assistant.GenerationModelProvider != "" {
					startReq.Provider = types.Provider(assistant.GenerationModelProvider)
				}
			}

			// Override provider if explicitly set on assistant
			if assistant.Provider != "" {
				startReq.Provider = types.Provider(assistant.Provider)
			}

			if assistant.ContextLimit > 0 {
				messageContextLimit = assistant.ContextLimit
			}

			// Set model for session name generation based on agent type
			if assistant.AgentType == types.AgentTypeHelixAgent {
				// For agent mode, use small generation model
				generateSessionNameProvider = assistant.SmallGenerationModelProvider
				generateSessionNameModel = assistant.SmallGenerationModel
			} else {
				// For basic/external mode, prefer Model/Provider (the real pick);
				// fall back to GenerationModel only when Model is unset.
				if assistant.Model != "" {
					generateSessionNameProvider = assistant.Provider
					generateSessionNameModel = assistant.Model
				} else if assistant.GenerationModel != "" {
					generateSessionNameProvider = assistant.GenerationModelProvider
					generateSessionNameModel = assistant.GenerationModel
				}
			}
		}
	}

	if len(startReq.Messages) == 0 {
		http.Error(rw, "messages must not be empty", http.StatusBadRequest)
		return
	}

	// If more than one message - session regeneration
	if len(startReq.Messages) > 1 {
		log.Info().Msg("session regeneration requested")
	}

	if err := validateReasoningEffort(startReq.ReasoningEffort); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}

	modelName, err := model.ProcessModelName(s.Cfg.Inference.Provider, startReq.Model, types.SessionTypeText)
	if err != nil {
		http.Error(rw, "invalid model name: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Default to text
	if startReq.Type == "" {
		startReq.Type = types.SessionTypeText
	}

	// If there's no app and no system prompt, prefer the user's stored chat default,
	// then fall back to the platform default.
	if startReq.AppID == "" && startReq.SystemPrompt == "" {
		if meta, err := s.Store.GetUserMeta(ctx, user.ID); err == nil && meta.ChatSettings.SystemPrompt != "" {
			startReq.SystemPrompt = meta.ChatSettings.SystemPrompt
		} else {
			startReq.SystemPrompt = `You are a helpful assistant called Helix, built on a platform called HelixML enabling private deployment of GenAI models enabling privacy, security and compliance. If the user's query includes sections in square brackets [like this], indicating that some values are missing, you should ask for the missing values, but DO NOT include the square brackets in your response - instead make the response seem natural and extremely concise - only asking the required questions asking for the values to be filled in. To reiterate, do NOT include square brackets in the response.

EXAMPLE:
If the query includes "prepare a pitch for [a specific topic]", ask "What topic would you like to prepare a pitch for?" instead of "please specify the [specific topic]"

If the user asks for information about Helix or installing Helix, refer them to the Helix website at https://helix.ml or the docs at https://helix.ml/docs using markdown links. Only offer the links if the user asks for information about Helix or installing Helix.`
		}
	}

	message, ok := startReq.Message()
	if !ok {
		http.Error(rw, "invalid message", http.StatusBadRequest)
		return
	}

	var (
		session    *types.Session
		newSession bool
	)

	// A new chat with an Org Bot's app is a new instance of that Bot: its own
	// sandbox with the Bot's identity. The message is then an ordinary turn in
	// that instance. Validate client input before launching its sandbox.
	if orgBotApp != nil && startReq.SessionID == "" {
		if err := validateNewBotChatRequest(&startReq); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		instance, httpErr := s.createBotInstanceForChat(ctx, user, orgBotApp)
		if httpErr != nil {
			http.Error(rw, httpErr.Message, httpErr.StatusCode)
			return
		}
		startReq.SessionID = instance.ID
	}

	if startReq.SessionID != "" {
		session, err = s.Store.GetSession(ctx, startReq.SessionID)
		if err != nil {
			writeStoreLookupError(rw, err, "session")
			return
		}

		// Authorize via the unified session RBAC (org owner / project owner /
		// project grant), NOT a strict owner-equality check. The read path
		// (getSessionHandler) already uses authorizeUserToSession for ActionGet,
		// so an org member who can VIEW a session could not chat into it — the
		// inconsistency that left org-shared sessions (helix-org Worker "Human
		// Desktop", team desktops) un-chattable by anyone but the literal owner,
		// surfacing as a repeated 401 on POST /sessions/chat. ActionUpdate keeps
		// read-only members from driving the agent.
		if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
			http.Error(rw, err.Error(), http.StatusForbidden)
			return
		}
		// An app key speaks for its app alone, not for every session its
		// owner can reach.
		if user.AppID != "" && session.ParentApp != user.AppID {
			http.Error(rw, "this app API key may only chat in sessions of its own app", http.StatusForbidden)
			return
		}

		if pauseErr := requireUnpaused(session); pauseErr != nil {
			http.Error(rw, pauseErr.Message, pauseErr.StatusCode)
			return
		}

		if reconcileErr := s.reconcileSessionAgentWithApp(ctx, session, provenance); reconcileErr != nil {
			http.Error(rw, reconcileErr.Message, reconcileErr.StatusCode)
			return
		}

		// Load interactions for the session
		interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
			SessionID:    session.ID,
			GenerationID: session.GenerationID,
		})
		if err != nil {
			http.Error(rw, fmt.Sprintf("failed to get interactions for session %s, error: %s", startReq.SessionID, err), http.StatusInternalServerError)
			return
		}

		log.Info().
			Int("interactions", len(interactions)).
			Str("session_id", session.ID).
			Int("generation_id", session.GenerationID).
			Msg("session loaded")

		// Updating session interactions
		session.Interactions = interactions

		startReq.OrganizationID = session.OrganizationID
		startReq.ProjectID = session.ProjectID
		startReq.ReasoningEffort = applySessionReasoningEffort(session, startReq.ReasoningEffort)

		// If the session has an AppID, use it as the next interaction
		if session.ParentApp != "" {
			startReq.AppID = session.ParentApp
		}

		// If the provider is not set, use the provider from the session
		if startReq.Provider == "" {
			startReq.Provider = types.Provider(session.Provider)
		} else {
			// Update provider for the session — validate that a pe_… reference
			// is visible in this session's scope before persisting.
			if err := s.validateSessionProviderRef(ctx, string(startReq.Provider), session.OrganizationID, session.Owner); err != nil {
				http.Error(rw, err.Error(), http.StatusBadRequest)
				return
			}
			session.Provider = string(startReq.Provider)
		}

		// Updating session model and provider
		session.ModelName = startReq.Model

	} else {
		// Create session
		newSession = true

		// A new chat can bind itself to a project, which gives its desktop
		// access to the project's repositories and dev secrets. Authorize that
		// project rather than trusting the request body. An app key speaks for
		// one app and must never bind a session to a project.
		if startReq.ProjectID != "" {
			if user.APIKeyType == types.APIkeytypeApp || user.AppID != "" {
				http.Error(rw, "an app API key cannot create a session bound to a project", http.StatusForbidden)
				return
			}
			project, projectErr := s.Store.GetProject(ctx, startReq.ProjectID)
			if projectErr != nil {
				if errors.Is(projectErr, store.ErrNotFound) {
					http.Error(rw, "project not found", http.StatusNotFound)
				} else {
					http.Error(rw, "failed to load project", http.StatusInternalServerError)
				}
				return
			}
			if authErr := s.authorizeUserToProject(ctx, user, project, types.ActionGet); authErr != nil {
				if isOutsideTenant(authErr) {
					http.Error(rw, "project not found", http.StatusNotFound)
				} else {
					http.Error(rw, "not authorized to access project", http.StatusForbidden)
				}
				return
			}
			if startReq.OrganizationID != "" && project.OrganizationID != startReq.OrganizationID {
				http.Error(rw, "project does not belong to the specified organization", http.StatusBadRequest)
				return
			}
			if startReq.OrganizationID == "" && project.OrganizationID != "" {
				startReq.OrganizationID = project.OrganizationID
			}
		}

		if startReq.AppID != "" {
			app, appErr := s.Store.GetApp(ctx, startReq.AppID)
			if appErr != nil {
				http.Error(rw, "selected agent not found", http.StatusBadRequest)
				return
			}
			if appErr := requireAgentKind(app, types.AgentKindHelix, "chat"); appErr != nil {
				http.Error(rw, appErr.Error(), http.StatusBadRequest)
				return
			}
		}

		// Set default agent type if not specified
		if startReq.AgentType == "" {
			startReq.AgentType = "helix"
		}

		if err := s.validateSessionProviderRef(ctx, string(startReq.Provider), startReq.OrganizationID, user.ID); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}

		session = &types.Session{
			ID:             system.GenerateSessionID(),
			Name:           s.getTemporarySessionName(message),
			Created:        time.Now(),
			Updated:        time.Now(),
			ProjectID:      startReq.ProjectID,
			Mode:           types.SessionModeInference,
			Type:           types.SessionTypeText,
			Provider:       string(startReq.Provider),
			ModelName:      startReq.Model,
			ParentApp:      startReq.AppID,
			OrganizationID: startReq.OrganizationID,
			Owner:          user.ID,
			OwnerType:      user.Type,
			Metadata: types.SessionMetadata{
				Stream:              startReq.Stream,
				SystemPrompt:        startReq.SystemPrompt,
				ReasoningEffort:     startReq.ReasoningEffort,
				AssistantID:         startReq.AssistantID,
				HelixVersion:        data.GetHelixVersion(),
				AgentType:           agentType,
				ExternalAgentConfig: startReq.ExternalAgentConfig,
				SpecTaskID:          user.SpecTaskID,
				ProjectID:           startReq.ProjectID,
				SessionRole:         startReq.SessionRole,
				CallbackURL:         startReq.CallbackURL,
			},
		}

		// Set the session ID in the context to enable document ID tracking
		ctx = oai.SetContextSessionID(ctx, session.ID)
		log.Debug().
			Str("session_id", session.ID).
			Str("app_id", startReq.AppID).
			Msg("new session: set session ID in context for document tracking")
	}

	if !newSession && session.Metadata.AgentType == "zed_external" {
		if httpErr := s.moveChatAttachmentsToWorkspace(ctx, user, session, &startReq); httpErr != nil {
			http.Error(rw, httpErr.Message, httpErr.StatusCode)
			return
		}
	}

	session, err = appendOrOverwrite(session, &startReq, provenance)
	if err != nil {
		http.Error(rw, "failed to process session messages: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.snapshotLatestCodeAgentInteraction(req.Context(), session); err != nil {
		http.Error(rw, "failed to snapshot coding configuration: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Set the organization ID in the context for OAuth token retrieval
	ctx = oai.SetContextOrganizationID(ctx, session.OrganizationID)

	// Write the initial session
	err = s.Controller.WriteSession(req.Context(), session)
	if err != nil {
		http.Error(rw, "failed to write session: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Track which interactions are new (for external agent notification).
	//
	// appendOrOverwrite always appends exactly ONE new user interaction — the prompt
	// being sent — as the last element of session.Interactions (both the single-message
	// and the regenerate paths). So the only genuinely-new interaction is the last one.
	//
	// We previously derived this by scanning backwards for the first interaction whose
	// GenerationID < session.GenerationID. That was broken (#2642): on a long-lived
	// session whose interactions all share the current generation (the common case — the
	// generation only bumps on regenerate, and the regenerate path rewrites every kept
	// interaction to the new generation at appendOrOverwrite), the scan found no boundary,
	// left the start index at 0, and re-notified the ENTIRE history (~1381 Notify calls
	// observed for one message → "external agent send channel full"). Notify only the new
	// interaction.
	newInteractionsStartIndex := 0
	if len(session.Interactions) > 0 {
		newInteractionsStartIndex = len(session.Interactions) - 1
	}

	interactionsToWrite := session.Interactions
	if len(startReq.Messages) == 1 {
		interactionsToWrite = session.Interactions[newInteractionsStartIndex:]
	}

	// Write the interactions changed by this request.
	err = s.Controller.WriteInteractions(req.Context(), interactionsToWrite...)
	if err != nil {
		http.Error(rw, "failed to write interactions: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// CRITICAL: For external agent sessions, publish session update to frontend immediately
	// This ensures the frontend receives the new interaction (with user's prompt_message)
	// without waiting for the 2-second refetch interval
	if agentType == "zed_external" && len(session.Interactions) > 0 {
		lastInteraction := session.Interactions[len(session.Interactions)-1]
		if err := s.publishSessionUpdateToFrontend(session, lastInteraction); err != nil {
			log.Error().Err(err).
				Str("session_id", session.ID).
				Str("interaction_id", lastInteraction.ID).
				Msg("Failed to publish initial session update to frontend for external agent")
		} else {
			log.Info().
				Str("session_id", session.ID).
				Str("interaction_id", lastInteraction.ID).
				Int("prompt_message_len", len(lastInteraction.PromptMessage)).
				Msg("📤 [HELIX] Published initial session update to frontend for external agent")
		}
	}

	// Notify external agents ONLY of NEW interactions (not replaying history).
	//
	// For zed_external sessions, /sessions/chat routes the prompt through
	// handleStreamingSession → RunExternalAgent, which is the sole chat_message
	// sender. Calling Notify here as well double-sends the same prompt under
	// two request_ids (int_… vs req_…), so the waiter never sees done and the
	// 180s timeout clobbers the finished reply. Fire-and-forget paths
	// (POST /sessions/{id}/messages, queue drain) still use Notify alone.
	if session.Metadata.AgentType == "zed_external" {
		log.Info().
			Str("session_id", session.ID).
			Str("agent_type", session.Metadata.AgentType).
			Msg("skipping NotifyExternalAgentOfNewInteraction; RunExternalAgent will send chat_message")
	} else {
		for i := newInteractionsStartIndex; i < len(session.Interactions); i++ {
			interaction := session.Interactions[i]
			log.Debug().
				Str("session_id", session.ID).
				Str("interaction_id", interaction.ID).
				Str("agent_type", agentType).
				Int("interaction_index", i).
				Msg("NotifyExternalAgentOfNewInteraction")
			if err := s.NotifyExternalAgentOfNewInteraction(session.ID, interaction); err != nil {
				log.Warn().Err(err).
					Str("session_id", session.ID).
					Str("interaction_id", interaction.ID).
					Msg("Failed to notify external agent of new interaction")
			}
		}
	}

	// Validate external agent configuration if specified
	if agentType == "zed_external" {
		if startReq.ExternalAgentConfig == nil {
			log.Info().
				Str("session_id", session.ID).
				Str("user_id", user.ID).
				Msg("External agent type specified with no configuration, using defaults")

			// Create empty configuration - executor handles workspace paths
			startReq.ExternalAgentConfig = &types.ExternalAgentConfig{}
		}

		log.Info().
			Str("session_id", session.ID).
			Str("user_id", user.ID).
			Msg("Launching external agent for Zed session")
	}

	// Handle external agent routing if agent type is zed_external
	if newSession && agentType == "zed_external" {
		// Register the session in the external agent executor before launching
		if s.externalAgentExecutor != nil {
			// Create a ZedAgent struct with session info for registration
			zedAgent := &types.DesktopAgent{
				OrganizationID: session.OrganizationID,
				ProjectID:      session.ProjectID,
				SessionID:      session.ID,
				UserID:         user.ID,
				Input:          "Initialize Zed development environment",
				ProjectPath:    "workspace", // Use relative path
			}

			// Load project repositories so the container clones them on startup
			if session.ProjectID != "" {
				projectRepos, repoErr := s.Controller.Options.Store.ListGitRepositories(req.Context(), &types.ListGitRepositoriesRequest{
					ProjectID: session.ProjectID,
				})
				if repoErr == nil && len(projectRepos) > 0 {
					zedAgent.RepositoryIDs = make([]string, 0, len(projectRepos))
					for _, repo := range projectRepos {
						if repo.ID != "" {
							zedAgent.RepositoryIDs = append(zedAgent.RepositoryIDs, repo.ID)
						}
					}
					project, projErr := s.Controller.Options.Store.GetProject(req.Context(), session.ProjectID)
					if projErr == nil && project != nil {
						primaryRepoID := project.DefaultRepoID
						if primaryRepoID == "" {
							primaryRepoID = projectRepos[0].ID
						}
						zedAgent.PrimaryRepositoryID = primaryRepoID
					}
				}
			}

			// Apply display settings from external agent configuration
			if startReq.ExternalAgentConfig != nil {
				if startReq.ExternalAgentConfig.DisplayWidth > 0 {
					zedAgent.DisplayWidth = startReq.ExternalAgentConfig.DisplayWidth
				}
				if startReq.ExternalAgentConfig.DisplayHeight > 0 {
					zedAgent.DisplayHeight = startReq.ExternalAgentConfig.DisplayHeight
				}
				if startReq.ExternalAgentConfig.DisplayRefreshRate > 0 {
					zedAgent.DisplayRefreshRate = startReq.ExternalAgentConfig.DisplayRefreshRate
				}
				// CRITICAL: Also copy resolution preset, zoom level, and desktop type
				// These are needed for proper GNOME 2x HiDPI scaling
				if startReq.ExternalAgentConfig.Resolution != "" {
					zedAgent.Resolution = startReq.ExternalAgentConfig.Resolution
				}
				if startReq.ExternalAgentConfig.ZoomLevel > 0 {
					zedAgent.ZoomLevel = startReq.ExternalAgentConfig.ZoomLevel
				}
				if startReq.ExternalAgentConfig.DesktopType != "" {
					zedAgent.DesktopType = startReq.ExternalAgentConfig.DesktopType
				}
			}

			// Add user's API token inside session lock via OnBeforeCreate hook
			// This is REQUIRED - without it, Zed's agent won't be able to make LLM calls
			sessionOwner := session.Owner
			zedAgent.OnBeforeCreate = func(hookCtx context.Context, a *types.DesktopAgent) error {
				return s.addUserAPITokenToAgent(hookCtx, a, sessionOwner)
			}

			// Register session in executor so RDP endpoint can find it
			agentResp, regErr := s.externalAgentExecutor.StartDesktop(req.Context(), zedAgent)
			if regErr != nil {
				log.Error().Err(regErr).Str("session_id", session.ID).Msg("Failed to register session in external agent executor")
				http.Error(rw, fmt.Sprintf("failed to initialize external agent: %s", regErr.Error()), http.StatusInternalServerError)
				return
			}

			// Store container ID and sandbox ID in session.
			// Re-fetch from DB first because StartDesktop already wrote ContainerName
			// and ExternalAgentStatus — using the stale local session would overwrite those.
			if agentResp.DevContainerID != "" || agentResp.SandboxID != "" {
				freshSession, fetchErr := s.Controller.Options.Store.GetSession(req.Context(), session.ID)
				if fetchErr != nil {
					log.Error().Err(fetchErr).Str("session_id", session.ID).Msg("Failed to re-fetch session after StartDesktop")
				} else {
					freshSession.Metadata.DevContainerID = agentResp.DevContainerID
					freshSession.SandboxID = agentResp.SandboxID
					_, err := s.Controller.Options.Store.UpdateSession(req.Context(), *freshSession)
					if err != nil {
						log.Error().Err(err).Str("session_id", session.ID).Msg("Failed to store container data in session")
					} else {
						log.Info().
							Str("session_id", session.ID).
							Str("container_id", agentResp.DevContainerID).
							Str("sandbox_id", agentResp.SandboxID).
							Msg("✅ Stored container ID and sandbox ID in session (chat endpoint)")
					}
				}
			}

			log.Info().Str("session_id", session.ID).Msg("External agent session registered successfully")
		}

		// External agent session created successfully
		// Message routing will be handled by handleExternalAgentStreaming when messages are sent
		log.Info().Str("session_id", session.ID).Msg("External agent session created, ready for WebSocket communication")
	}

	if newSession {
		go func(sessionAgentType string) {
			// Use default name for external agent sessions instead of generating via LLM
			if sessionAgentType == "zed_external" {
				defaultName := "External Agent Session"
				log.Debug().
					Str("session_id", session.ID).
					Str("agent_type", startReq.AgentType).
					Str("default_name", defaultName).
					Msg("Using default name for external agent session")

				session.Name = defaultName
				err := s.Controller.UpdateSessionName(req.Context(), user.ID, session.ID, defaultName)
				if err != nil {
					log.Error().Err(err).Msg("error updating session name for external agent")
				}
				return
			}

			var (
				provider string
				model    string
			)

			if generateSessionNameProvider != "" && generateSessionNameModel != "" {
				provider = generateSessionNameProvider
				model = generateSessionNameModel
			} else {
				provider = string(startReq.Provider)
				model = modelName
			}

			name, err := s.generateSessionName(ctx, user, startReq.OrganizationID, session, provider, model, message)
			if err != nil {
				log.Error().Err(err).Msg("error generating session name")
				return
			}

			session.Name = name

			err = s.Controller.UpdateSessionName(req.Context(), user.ID, session.ID, name)
			if err != nil {
				log.Error().Err(err).Msg("error updating session name")
			}
		}(agentType)
	}

	ownerID := user.ID

	lastInteraction := session.Interactions[len(session.Interactions)-1]

	projectID := user.ProjectID
	if startReq.ProjectID != "" {
		projectID = startReq.ProjectID
		ctx = types.SetHelixProjectContext(ctx, projectID)
	}

	ctx = oai.SetContextValues(ctx, &oai.ContextValues{
		OwnerID:         ownerID,
		SessionID:       session.ID,
		InteractionID:   lastInteraction.ID,
		ProjectID:       projectID,
		SpecTaskID:      user.SpecTaskID,
		OriginalRequest: body,
	})

	var (
		chatCompletionRequest = openai.ChatCompletionRequest{
			Model:    modelName,
			Messages: []openai.ChatCompletionMessage{},
		}
		options = &controller.ChatCompletionOptions{
			OrganizationID:  startReq.OrganizationID,
			AppID:           startReq.AppID,
			AssistantID:     startReq.AssistantID,
			Provider:        string(startReq.Provider),
			ReasoningEffort: startReq.ReasoningEffort,
			QueryParams: func() map[string]string {
				params := make(map[string]string)
				for key, values := range req.URL.Query() {
					if len(values) > 0 {
						params[key] = values[0]
					}
				}
				return params
			}(),
		}
	)

	// TODO: replace with summary
	messagesToInclude := limitInteractions(session.Interactions, messageContextLimit)

	chatCompletionRequest.Messages = types.InteractionsToOpenAIMessages(startReq.SystemPrompt, messagesToInclude)

	if !startReq.Stream {
		err := s.handleBlockingSession(ctx, user, session, lastInteraction, chatCompletionRequest, options, rw)
		if err != nil {
			log.Err(err).Msg("error handling blocking session")
		}
		return
	}

	err = s.handleStreamingSession(ctx, user, session, lastInteraction, chatCompletionRequest, options, rw)
	if err != nil {
		log.Err(err).Msg("error handling streaming session")
	}
}

func validateReasoningEffort(effort string) error {
	// "" means the session keeps whatever it already had. Everything else must be
	// a tier the rest of the platform recognises — notably "none", which the agent
	// settings UI offers and which llm_client.go maps to "reasoning disabled".
	if effort == "" || types.ValidReasoningEffort(effort) {
		return nil
	}
	return fmt.Errorf("reasoning_effort must be one of none, low, medium, or high")
}

func applySessionReasoningEffort(session *types.Session, requested string) string {
	if requested == "" {
		return session.Metadata.ReasoningEffort
	}
	session.Metadata.ReasoningEffort = requested
	return requested
}

// appendOrOverwrite appends the new message to the session or overwrites the existing messages
//   - If only a single message is provided, it will be appended to the session
//   - If multiple messages are provided, it will overwrite the existing messages from the beginning of the session,
//     this allows user to regenerate responses from any point in the session conversation. If user overwrites
//     the message in the middle of the conversation, all messages after it will be removed.
//   - If multiple messages are provided, the last message is always from the user. This allows to always correctly regenerate
//     the response
func appendOrOverwrite(session *types.Session, req *types.SessionChatRequest, provenance types.TurnProvenance) (*types.Session, error) {
	if len(req.Messages) == 0 {
		return session, fmt.Errorf("no messages provided")
	}

	if len(req.Messages) == 1 {
		// If regenerate is true, remove all existing interactions
		if req.Regenerate {
			session.Interactions = []*types.Interaction{}
			session.GenerationID++ // Increment generation ID to start a new generation
		}

		// Append the message
		message, _ := req.Message()
		messageContent := req.MessageContent()

		// Each alternating between user and assistant messages
		// must create a new single interaction

		interaction := &types.Interaction{
			ID:                   system.GenerateInteractionID(),
			AppID:                session.ParentApp,
			SessionID:            session.ID,
			GenerationID:         session.GenerationID,
			UserID:               session.Owner,
			Created:              time.Now(),
			Updated:              time.Now(),
			Scheduled:            time.Now(),
			Completed:            time.Now(),
			Mode:                 types.SessionModeInference,
			SystemPrompt:         session.Metadata.SystemPrompt,
			PromptMessage:        message,
			PromptMessageContent: messageContent,
			Trigger:              req.InteractionTrigger,
			Provenance:           provenance,
			State:                types.InteractionStateWaiting, // Will be updated once inference is complete
		}

		session.Interactions = append(session.Interactions, interaction)

		return session, nil
	}

	// Multiple messages, we are in "regenerate" mode
	if req.InteractionID == "" {
		return session, fmt.Errorf("interaction_id is required for multiple messages when regenerating")
	}

	// Last message must be from the user
	if req.Messages[len(req.Messages)-1].Role != openai.ChatMessageRoleUser {
		return session, fmt.Errorf("last message must be from the user")
	}

	session.GenerationID++ // Increment generation ID to start a new generation

	// Cut existing interactions to this index
	session.Interactions = session.Interactions[:getInteractionIndex(session.Interactions, req)]

	// Update all existing interactions to have the new generation ID
	for idx := range session.Interactions {
		session.Interactions[idx].GenerationID = session.GenerationID
	}

	message, ok := req.Message()
	if !ok {
		return session, fmt.Errorf("invalid message")
	}

	messageContent := req.MessageContent()

	// Append the new message
	session.Interactions = append(session.Interactions,
		&types.Interaction{
			ID:                   system.GenerateInteractionID(),
			AppID:                session.ParentApp,
			Created:              time.Now(),
			Updated:              time.Now(),
			Scheduled:            time.Now(),
			Completed:            time.Now(),
			SessionID:            session.ID,
			GenerationID:         session.GenerationID,
			UserID:               session.Owner,
			Mode:                 types.SessionModeInference,
			State:                types.InteractionStateWaiting,
			SystemPrompt:         session.Metadata.SystemPrompt,
			PromptMessage:        message,
			PromptMessageContent: messageContent,
			Trigger:              req.InteractionTrigger,
			Provenance:           provenance,
		},
	)

	return session, nil
}

// getAgentTypeFromApp determines the agent type from the app's assistant configuration
func getAgentTypeFromApp(app *types.App, startReq types.SessionChatRequest) string {
	// Default to request agent type if no app
	if app == nil {
		return startReq.AgentType
	}

	// Get the assistant configuration
	var assistant *types.AssistantConfig
	if startReq.AssistantID != "" {
		assistant = data.GetAssistant(app, startReq.AssistantID)
	} else if len(app.Config.Helix.Assistants) > 0 {
		assistant = &app.Config.Helix.Assistants[0]
	}

	// Use assistant agent type if available and non-empty
	if assistant != nil && assistant.AgentType != "" {
		return string(assistant.AgentType)
	}

	// Fall back to app's default agent type
	if app.Config.Helix.DefaultAgentType != "" {
		return string(app.Config.Helix.DefaultAgentType)
	}

	return startReq.AgentType
}

func getInteractionIndex(interactions []*types.Interaction, req *types.SessionChatRequest) int {
	// Get last message interaction ID
	if len(req.Messages) == 0 {
		return 0
	}

	// Cut interactions until the last message interaction
	for i, interaction := range interactions {
		if interaction.ID == req.InteractionID {
			return i
		}
	}

	return 0
}

// limitInteractions keeps the newest interactions within the context limit.
// The final interaction is the pending user turn and must always be included;
// excluding it makes external-agent requests fail with "no user message found".
func limitInteractions(interactions []*types.Interaction, limit int) []*types.Interaction {
	if limit > 0 && len(interactions) > limit {
		startIdx := len(interactions) - limit
		return interactions[startIdx:]
	}
	return interactions
}

const titleGenPrompt = `Generate a concise 3-5 word title for the given user input. Follow these rules strictly:

1. Use exactly 3-5 words.
2. Do not use the word "title" in your response.
3. Capture the essence of the user's query or topic.
4. Provide only the title, without any additional commentary.

Examples:

User: "Tell me about the Roman Empire's early days and how it was formed."
Response: Roman Empire's formation

User: "What is the best way to cook a steak?"
Response: Perfect steak cooking techniques

Now, generate a title for the following user input:

%s`

func (s *HelixAPIServer) getTemporarySessionName(prompt string) string {
	// return first few words of the prompt
	words := strings.Split(prompt, " ")
	if len(words) > 5 {
		return strings.Join(words[:5], " ")
	}
	return strings.Join(words, " ")
}

func (s *HelixAPIServer) generateSessionName(ctx context.Context, user *types.User, orgID string, session *types.Session, provider, model, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	ownerID := user.ID

	// Get last interaction ID
	lastInteractionID := "n/a"
	if len(session.Interactions) > 0 {
		lastInteractionID = session.Interactions[len(session.Interactions)-1].ID
	}

	ctx = oai.SetContextValues(ctx, &oai.ContextValues{
		OwnerID:       ownerID,
		SessionID:     session.ID,
		InteractionID: lastInteractionID,
		ProjectID:     user.ProjectID,
		SpecTaskID:    user.SpecTaskID,
	})

	ctx = oai.SetStep(ctx, &oai.Step{
		Step: types.LLMCallStepGenerateTitle,
	})

	req := openai.ChatCompletionRequest{
		Model: model,
		Messages: []openai.ChatCompletionMessage{
			{
				Role:    openai.ChatMessageRoleSystem,
				Content: "You are a helpful assistant that generates a concise title for a given user input.",
			},
			{
				Role:    openai.ChatMessageRoleUser,
				Content: fmt.Sprintf(titleGenPrompt, prompt),
			},
		},
	}

	options := &controller.ChatCompletionOptions{
		OrganizationID: orgID,
		Provider:       provider,
	}

	resp, _, err := s.Controller.ChatCompletion(ctx, user, req, options)
	if err != nil {
		return "", err
	}

	if len(resp.Choices) == 0 {
		return "", errors.New("no data in the LLM response")
	}

	return llm.StripThinkingTags(resp.Choices[0].Message.Content), nil
}

func (s *HelixAPIServer) handleBlockingSession(
	ctx context.Context,
	user *types.User,
	session *types.Session,
	interaction *types.Interaction,
	chatCompletionRequest openai.ChatCompletionRequest,
	options *controller.ChatCompletionOptions, rw http.ResponseWriter,
) error {
	// Ensure request is not streaming
	chatCompletionRequest.Stream = false

	// Set the session ID in the context to enable document ID tracking
	ctx = oai.SetContextSessionID(ctx, session.ID)
	// Also set the app ID in the context for OAuth token retrieval
	ctx = oai.SetContextAppID(ctx, session.ParentApp)
	// Make sure the app ID is also set in the options
	if session.ParentApp != "" {
		options.AppID = session.ParentApp
	}
	log.Info().
		Str("session_id", session.ID).
		Str("interaction_id", interaction.ID).
		Str("app_id", session.ParentApp).
		Msg("handleBlockingSession: set session ID in context for document tracking")

	start := time.Now()

	// Check if this is an external agent session
	if session.Metadata.AgentType == "zed_external" {
		log.Info().
			Str("session_id", session.ID).
			Str("agent_type", session.Metadata.AgentType).
			Msg("Routing non-streaming session to external agent")

		return s.handleExternalAgentStreaming(ctx, session, chatCompletionRequest, rw, start)
	}

	// Call the LLM
	chatCompletionResponse, _, err := s.Controller.ChatCompletion(ctx, user, chatCompletionRequest, options)
	if err != nil {
		// Update the session with the response
		interaction.Error = err.Error()
		interaction.State = types.InteractionStateError
		interaction.Completed = time.Now()
		interaction.DurationMs = int(time.Since(start).Milliseconds())

		// Create new context with a timeout for persisting session to the database.
		// Do not inherit the context from the caller, as it may be cancelled.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		writeErr := s.Controller.UpdateInteraction(ctx, session, interaction)
		if writeErr != nil {
			return fmt.Errorf("error writing session: %w", writeErr)
		}

		http.Error(rw, fmt.Sprintf("error running LLM: %s", err.Error()), http.StatusInternalServerError)
		return nil
	}

	if len(chatCompletionResponse.Choices) == 0 {
		return errors.New("no data in the LLM response")
	}

	// Update the session with the response
	interaction.ResponseMessage = chatCompletionResponse.Choices[0].Message.Content
	interaction.Completed = time.Now()
	interaction.State = types.InteractionStateComplete
	interaction.DurationMs = int(time.Since(start).Milliseconds())

	// Create new context with a timeout for persisting session to the database.
	// Do not inherit the context from the caller, as it may be cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Update session.Updated so the frontend can detect session changes
	session.Updated = time.Now()
	if _, err := s.Store.UpdateSession(ctx, *session); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Msg("failed to update session timestamp after blocking completion")
	}

	err = s.Controller.UpdateInteraction(ctx, session, interaction)
	if err != nil {
		return err
	}

	// Trigger async summary generation for this interaction and session title update
	s.triggerSummaryGeneration(session, interaction, user.ID)

	chatCompletionResponse.ID = session.ID

	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusOK)
	err = json.NewEncoder(rw).Encode(chatCompletionResponse)
	if err != nil {
		log.Err(err).Msg("error writing response")
	}

	return nil
}

func (s *HelixAPIServer) handleStreamingSession(ctx context.Context, user *types.User, session *types.Session, interaction *types.Interaction, chatCompletionRequest openai.ChatCompletionRequest, options *controller.ChatCompletionOptions, rw http.ResponseWriter) error {
	// Ensure request is streaming
	chatCompletionRequest.Stream = true

	// Set the session ID in the context to enable document ID tracking
	ctx = oai.SetContextSessionID(ctx, session.ID)
	// Also set the app ID in the context for OAuth token retrieval
	ctx = oai.SetContextAppID(ctx, session.ParentApp)
	// Make sure the app ID is also set in the options
	if session.ParentApp != "" {
		options.AppID = session.ParentApp
	}
	log.Info().
		Str("session_id", session.ID).
		Str("interaction_id", interaction.ID).
		Str("app_id", session.ParentApp).
		Msg("handleStreamingSession: set session ID in context for document tracking")

	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache")
	rw.Header().Set("Connection", "keep-alive")
	rw.Header().Set("X-Interaction-ID", interaction.ID)

	// Write an empty response to start chunk that contains the session id
	bts, err := json.Marshal(&openai.ChatCompletionStreamResponse{
		Object: "chat.completion.chunk",
		ID:     session.ID,
		Model:  chatCompletionRequest.Model,
	})
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return err
	}

	if err := writeChunk(rw, bts); err != nil {
		log.Error().Err(err).Msg("failed to write chunk")
	}

	start := time.Now()

	// Check if this is an external agent session
	if session.Metadata.AgentType == "zed_external" {
		log.Info().
			Str("session_id", session.ID).
			Str("agent_type", session.Metadata.AgentType).
			Msg("Routing session to external agent")

		return s.handleExternalAgentStreaming(ctx, session, chatCompletionRequest, rw, start)
	}

	// Instruct the agent to send thoughts about tools and decisions
	options.Conversational = true

	// Call the LLM
	stream, _, err := s.Controller.ChatCompletionStream(ctx, user, chatCompletionRequest, options)
	if err != nil {
		log.Error().
			Str("app_id", options.AppID).
			Str("session_id", session.ID).
			Err(err).
			Msg("error running controller chat completion stream")

		// Update the session with the response
		interaction.Error = err.Error()
		interaction.Completed = time.Now()
		interaction.State = types.InteractionStateError
		interaction.DurationMs = int(time.Since(start).Milliseconds())

		// Create new context with a timeout for persisting session to the database.
		// Do not inherit the context from the caller, as it may be cancelled.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// Reload session to get any metadata updates that happened during streaming
		// (e.g., document IDs from knowledge/RAG results). This prevents the WebSocket
		// event from UpdateInteraction overriding the correct metadata sent earlier.
		if updatedSession, err := s.Store.GetSession(ctx, session.ID); err != nil {
			log.Warn().Err(err).Str("session_id", session.ID).Msg("failed to reload session metadata for initial error update")
		} else {
			// Preserve the interactions array from the original session object
			// but use the updated metadata from the database
			updatedSession.Interactions = session.Interactions
			session = updatedSession
			log.Debug().
				Str("session_id", session.ID).
				Interface("document_ids", session.Metadata.DocumentIDs).
				Msg("reloaded session metadata before initial error WebSocket update")
		}

		writeErr := s.Controller.UpdateInteraction(ctx, session, interaction)
		if writeErr != nil {
			return fmt.Errorf("error writing session: %w", writeErr)
		}

		// Write error message
		errorMsg := fmt.Sprintf("data: {\"error\":{\"message\":\"%s\"}}\n\n", err.Error())
		if _, err := rw.Write([]byte(errorMsg)); err != nil {
			log.Error().Err(err).Msg("failed to write error chunk")
		}

		if f, ok := rw.(http.Flusher); ok {
			f.Flush()
		}
		return nil
	}
	defer stream.Close()

	var fullResponse string

	// Write the stream into the response
	for {
		response, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			log.Error().
				Str("app_id", options.AppID).
				Str("session_id", session.ID).
				Any("response", response).
				Err(err).
				Msg("error receiving stream")

			// Update the interaction with what we have got so far
			interaction.ResponseMessage = fullResponse
			interaction.Completed = time.Now()
			interaction.State = types.InteractionStateError
			interaction.Error = err.Error()
			interaction.DurationMs = int(time.Since(start).Milliseconds())

			// Create new context with a timeout for persisting session to the database.
			// Do not inherit the context from the caller, as it may be cancelled.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			// Reload session to get any metadata updates that happened during streaming
			// (e.g., document IDs from knowledge/RAG results). This prevents the WebSocket
			// event from UpdateInteraction overriding the correct metadata sent earlier.
			if updatedSession, err := s.Store.GetSession(ctx, session.ID); err != nil {
				log.Warn().Err(err).Str("session_id", session.ID).Msg("failed to reload session metadata for error update")
			} else {
				// Preserve the interactions array from the original session object
				// but use the updated metadata from the database
				updatedSession.Interactions = session.Interactions
				session = updatedSession
				log.Debug().
					Str("session_id", session.ID).
					Interface("document_ids", session.Metadata.DocumentIDs).
					Msg("reloaded session metadata before error WebSocket update")
			}

			return s.Controller.UpdateInteraction(ctx, session, interaction)
		}

		// Accumulate the response
		if len(response.Choices) > 0 {
			fullResponse += response.Choices[0].Delta.Content
		}
		// Update the response with the interaction ID
		response.ID = session.ID

		// Write the response to the client
		bts, err := json.Marshal(response)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return err
		}

		if err := writeChunk(rw, bts); err != nil {
			log.Error().Err(err).Msg("failed to write chunk")
		}
	}

	// Write last data: [DONE] chunk
	_ = writeChunk(rw, []byte("[DONE]"))

	// Update last interaction
	interaction.ResponseMessage = fullResponse
	interaction.Completed = time.Now()
	interaction.State = types.InteractionStateComplete
	interaction.DurationMs = int(time.Since(start).Milliseconds())

	// Create new context with a timeout for persisting session to the database.
	// Do not inherit the context from the caller, as it may be cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Reload session to get any metadata updates that happened during streaming
	// (e.g., document IDs from knowledge/RAG results). This prevents the WebSocket
	// event from UpdateInteraction overriding the correct metadata sent earlier.
	if updatedSession, err := s.Store.GetSession(ctx, session.ID); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Msg("failed to reload session metadata for final update")
	} else {
		// Preserve the interactions array from the original session object
		// but use the updated metadata from the database
		updatedSession.Interactions = session.Interactions
		session = updatedSession
		log.Debug().
			Str("session_id", session.ID).
			Interface("document_ids", session.Metadata.DocumentIDs).
			Msg("reloaded session metadata before final WebSocket update")
	}

	// Update session.Updated so the frontend can detect session changes
	session.Updated = time.Now()
	if _, err := s.Store.UpdateSession(ctx, *session); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Msg("failed to update session timestamp after streaming")
	}

	err = s.Controller.UpdateInteraction(ctx, session, interaction)
	if err != nil {
		return fmt.Errorf("error updating interaction: %w", err)
	}

	// Trigger async summary generation for this interaction and session title update
	s.triggerSummaryGeneration(session, interaction, session.Owner)

	return nil
}

// handleExternalAgentStreaming routes chat messages to external Zed agent via WebSocket.
// For stream=true, it streams chunks to SSE. For stream=false, it returns a full JSON response.
func (s *HelixAPIServer) handleExternalAgentStreaming(ctx context.Context, session *types.Session, chatCompletionRequest openai.ChatCompletionRequest, rw http.ResponseWriter, start time.Time) error {
	mode := controller.ExternalAgentModeStreaming
	if !chatCompletionRequest.Stream {
		mode = controller.ExternalAgentModeBlocking
	}

	result, err := s.Controller.RunExternalAgent(ctx, controller.RunExternalAgentRequest{
		Session:               session,
		ChatCompletionRequest: chatCompletionRequest,
		Mode:                  mode,
		Start:                 start,
	})
	if err != nil {
		log.Error().Err(err).Str("session_id", session.ID).Msg("external agent request failed")
		if mode == controller.ExternalAgentModeBlocking {
			http.Error(rw, fmt.Sprintf("external agent error: %s", err.Error()), http.StatusInternalServerError)
			return nil
		}
		return s.writeErrorResponse(rw, err.Error())
	}

	if mode == controller.ExternalAgentModeBlocking {
		response := &openai.ChatCompletionResponse{
			ID:     session.ID,
			Object: "chat.completion",
			Model:  result.Model,
			Choices: []openai.ChatCompletionChoice{
				{
					Index: 0,
					Message: openai.ChatCompletionMessage{
						Role:    openai.ChatMessageRoleAssistant,
						Content: result.FullResponse,
					},
					FinishReason: openai.FinishReasonStop,
				},
			},
		}

		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		if err := json.NewEncoder(rw).Encode(response); err != nil {
			log.Err(err).Msg("error writing response")
		}
		return nil
	}

	if result.Stream == nil {
		return s.writeErrorResponse(rw, "external agent stream not available")
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case chunk, ok := <-result.Stream.Chunks:
			if !ok {
				continue
			}

			streamResponse := &openai.ChatCompletionStreamResponse{
				Object: "chat.completion.chunk",
				ID:     session.ID,
				Model:  result.Model,
				Choices: []openai.ChatCompletionStreamChoice{
					{
						Index: 0,
						Delta: openai.ChatCompletionStreamChoiceDelta{
							Content: chunk,
						},
					},
				},
			}
			bts, marshalErr := json.Marshal(streamResponse)
			if marshalErr != nil {
				log.Error().Err(marshalErr).Msg("failed to marshal stream response")
				continue
			}
			if writeErr := writeChunk(rw, bts); writeErr != nil {
				return writeErr
			}
		case <-result.Stream.Done:
			doneResponse := &openai.ChatCompletionStreamResponse{
				Object: "chat.completion.chunk",
				ID:     session.ID,
				Model:  result.Model,
				Choices: []openai.ChatCompletionStreamChoice{
					{
						Index:        0,
						Delta:        openai.ChatCompletionStreamChoiceDelta{},
						FinishReason: "stop",
					},
				},
			}

			bts, marshalErr := json.Marshal(doneResponse)
			if marshalErr == nil {
				_ = writeChunk(rw, bts)
			}
			if err := writeChunk(rw, []byte("[DONE]")); err != nil {
				log.Error().Err(err).Msg("failed to write done signal")
			}
			return nil
		case streamErr, ok := <-result.Stream.Errors:
			if !ok || streamErr == nil {
				continue
			}
			return s.writeErrorResponse(rw, "External agent error: "+streamErr.Error())
		}
	}
}

// waitForExternalAgentReady waits for the external agent WebSocket connection to be established
func (s *HelixAPIServer) waitForExternalAgentReady(ctx context.Context, sessionID string, timeout time.Duration) error {
	// Existing /sessions/chat requests reach this waiter before SendCommand.
	// SendCommand normally wakes a disconnected desktop, but it cannot do that
	// while this function is still waiting for the WebSocket it expects the
	// desktop to create. Kick the same canonical auto-start path immediately so
	// stopped exploratory/org-worker sessions do not sit here until the
	// stuck-interaction watchdog eventually notices them.
	if _, connected := s.externalAgentWSManager.getConnection(sessionID); !connected {
		log.Info().
			Str("session_id", sessionID).
			Msg("External agent is disconnected; starting desktop before readiness wait")
		go s.autoStartDevContainerForSession(context.Background(), sessionID)
	}

	log.Info().
		Str("session_id", sessionID).
		Dur("timeout", timeout).
		Msg("Waiting for external agent to be ready")

	startCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	startTime := time.Now()
	attemptCount := 0

	for {
		select {
		case <-startCtx.Done():
			elapsed := time.Since(startTime)
			log.Error().
				Str("session_id", sessionID).
				Dur("elapsed", elapsed).
				Int("attempts", attemptCount).
				Msg("Timeout waiting for external agent to be ready")
			return fmt.Errorf("timeout waiting for external agent to be ready after %v (%d attempts)", elapsed, attemptCount)
		case <-ticker.C:
			attemptCount++

			// Check if THIS session's agent WebSocket has actually
			// connected. The previous check looked at the global
			// connection list (>0), which falsely returned ready as
			// soon as any other session's agent was connected — so a
			// brand-new session that hadn't yet dialed home got a
			// premature "ready", and the immediately-following
			// dispatch failed with "no external agent WebSocket
			// connection". Per-session check fixes the race.
			if _, ok := s.externalAgentWSManager.getConnection(sessionID); ok {
				elapsed := time.Since(startTime)
				log.Info().
					Str("session_id", sessionID).
					Dur("elapsed", elapsed).
					Int("attempts", attemptCount).
					Msg("External agent is ready")
				return nil
			}

			// Log periodic status updates
			elapsed := time.Since(startTime)
			if attemptCount%10 == 0 || elapsed > 10*time.Second {
				timeLeft := timeout - elapsed
				log.Debug().
					Str("session_id", sessionID).
					Dur("elapsed", elapsed).
					Dur("time_left", timeLeft).
					Int("attempt", attemptCount).
					Msg("Still waiting for external agent to connect")
			}
		}
	}
}

// Response channel management for external agent requests
var responseChannels = make(map[string]map[string]chan string)
var doneChannels = make(map[string]map[string]chan bool)
var errorChannels = make(map[string]map[string]chan error)
var channelMutex sync.RWMutex

// storeResponseChannel stores response channels for a request
func (s *HelixAPIServer) storeResponseChannel(sessionID, requestID string, responseChan chan string, doneChan chan bool, errorChan chan error) {
	channelMutex.Lock()
	defer channelMutex.Unlock()

	if responseChannels[sessionID] == nil {
		responseChannels[sessionID] = make(map[string]chan string)
		doneChannels[sessionID] = make(map[string]chan bool)
		errorChannels[sessionID] = make(map[string]chan error)
	}

	responseChannels[sessionID][requestID] = responseChan
	doneChannels[sessionID][requestID] = doneChan
	errorChannels[sessionID][requestID] = errorChan
}

// cleanupResponseChannel cleans up channels for a request.
//
// releaseDispatchClaim must be true only for the caller that won the dispatch
// claim for this turn. A caller that lost the claim attaches its channels to
// the winner's request_id, so releasing on its teardown would free a claim that
// is still in flight and let the reconnect / agent-switch path re-send the same
// turn — the exact duplicate-ACP-thread case the claim exists to prevent.
func (s *HelixAPIServer) cleanupResponseChannel(sessionID, requestID string, releaseDispatchClaim bool) {
	// Tearing down the channels is the point the turn is over however it ended,
	// so it is also where the interaction's dispatch claim is dropped. Done
	// before taking channelMutex — these two locks are never nested.
	if releaseDispatchClaim {
		s.releaseDispatchClaimByRequest(requestID)
	}

	channelMutex.Lock()
	defer channelMutex.Unlock()

	if responseChannels[sessionID] != nil {
		delete(responseChannels[sessionID], requestID)
		delete(doneChannels[sessionID], requestID)
		delete(errorChannels[sessionID], requestID)

		if len(responseChannels[sessionID]) == 0 {
			delete(responseChannels, sessionID)
			delete(doneChannels, sessionID)
			delete(errorChannels, sessionID)
		}
	}
}

// signalExternalAgentResponseDone unblocks waitForExternalAgentResponse for the
// given request. Safe to call when no channel is registered (no-op) and when
// done was already signaled (buffered channel / default branch).
func (s *HelixAPIServer) signalExternalAgentResponseDone(sessionID, requestID string) {
	if sessionID == "" || requestID == "" {
		return
	}
	_, doneChan, _, exists := s.getResponseChannel(sessionID, requestID)
	if !exists || doneChan == nil {
		return
	}
	select {
	case doneChan <- true:
		log.Debug().
			Str("session_id", sessionID).
			Str("request_id", requestID).
			Msg("sent done signal to external agent waiter")
	default:
		log.Debug().
			Str("session_id", sessionID).
			Str("request_id", requestID).
			Msg("done channel already full (waiter already signaled)")
	}
}

// getResponseChannel gets response channels for a request
func (s *HelixAPIServer) getResponseChannel(sessionID, requestID string) (chan string, chan bool, chan error, bool) {
	channelMutex.RLock()
	defer channelMutex.RUnlock()

	if responseChannels[sessionID] != nil {
		responseChan, responseExists := responseChannels[sessionID][requestID]
		doneChan, doneExists := doneChannels[sessionID][requestID]
		errorChan, errorExists := errorChannels[sessionID][requestID]

		if responseExists && doneExists && errorExists {
			return responseChan, doneChan, errorChan, true
		}
	}

	return nil, nil, nil, false
}

// writeErrorResponse writes an error response in SSE format
func (s *HelixAPIServer) writeErrorResponse(rw http.ResponseWriter, errorMsg string) error {
	// Write error message in SSE format
	errorMsg = fmt.Sprintf("data: {\"error\":{\"message\":\"%s\"}}\n\n", errorMsg)
	_, err := rw.Write([]byte(errorMsg))
	if err != nil {
		return err
	}

	if f, ok := rw.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

// Helper function to create string pointer
func stringPtr(s string) *string {
	return &s
}

// getSessionStepInfo godoc
// @Summary Get session step info
// @Description Get session step info
// @Tags    session

// @Success 200 {array} types.StepInfo
// @Router /api/v1/sessions/{id}/step-info [get]
// @Security BearerAuth
func (s *HelixAPIServer) getSessionStepInfo(_ http.ResponseWriter, req *http.Request) ([]*types.StepInfo, *system.HTTPError) {
	ctx := req.Context()
	user := getRequestUser(req)
	id := mux.Vars(req)["id"]

	session, err := s.Store.GetSession(ctx, id)
	if err != nil {
		return nil, storeLookupError(err, "session")
	}

	err = s.authorizeUserToSession(ctx, user, session, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	stepInfos, err := s.Store.ListStepInfos(ctx, &store.ListStepInfosQuery{
		SessionID: id,
	})
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to get step infos for session %s, error: %s", id, err))
	}

	return stepInfos, nil
}

// getSessionRDPConnection godoc
// @Summary Get streaming connection info for a session
// @Description Get streaming connection details for accessing a session
// @Tags    sessions
// @Success 200 {object} map[string]interface{}
// @Param id path string true "Session ID"
// @Router /api/v1/sessions/{id}/rdp-connection [get]
// @Security BearerAuth
func (s *HelixAPIServer) getSessionRDPConnection(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return
	}

	vars := mux.Vars(req)
	id := vars["id"]

	// Get the session to validate ownership
	session, err := s.Store.GetSession(ctx, id)
	if err != nil {
		http.Error(rw, fmt.Sprintf("session %s not found", id), http.StatusNotFound)
		return
	}

	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		http.Error(rw, "you are not allowed to access this session", http.StatusForbidden)
		return
	}

	// Check if this is an external agent session
	if session.Metadata.AgentType != "zed_external" {
		log.Error().
			Str("session_id", id).
			Str("agent_type", session.Metadata.AgentType).
			Msg("Session is not an external agent session - streaming not available")
		http.Error(rw, "Streaming not available for this session", http.StatusNotFound)
		return
	}

	if s.externalAgentExecutor == nil {
		http.Error(rw, "external agent executor not available", http.StatusServiceUnavailable)
		return
	}

	// Get the external agent session info
	agentSession, err := s.externalAgentExecutor.GetSession(id)
	if err != nil {
		log.Error().
			Err(err).
			Str("session_id", id).
			Msg("Failed to find external agent session")
		http.Error(rw, fmt.Sprintf("session %s not found: %s", id, err.Error()), http.StatusNotFound)
		return
	}

	log.Info().
		Str("session_id", id).
		Str("status", agentSession.Status).
		Msg("Found external agent session")

	// Return streaming connection details with WebSocket info
	connectionInfo := types.ExternalAgentConnectionInfo{
		SessionID:          agentSession.SessionID,
		ScreenshotURL:      fmt.Sprintf("/api/v1/external-agents/%s/screenshot", agentSession.SessionID),
		StreamURL:          fmt.Sprintf("wss://%s/api/v1/external-agents/%s/ws/stream", req.Host, agentSession.SessionID),
		Status:             agentSession.Status,
		WebsocketURL:       fmt.Sprintf("wss://%s/api/v1/external-agents/sync?session_id=%s", req.Host, agentSession.SessionID),
		WebsocketConnected: s.isExternalAgentConnected(agentSession.SessionID),
	}

	log.Info().
		Str("session_id", agentSession.SessionID).
		Str("status", agentSession.Status).
		Bool("websocket_connected", connectionInfo.WebsocketConnected).
		Msg("Returning streaming connection info")

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(connectionInfo)
}

// resumeSession godoc
// @Summary Resume a paused external agent session
// @Description Restarts the external agent container for a session that has been stopped
// @Tags    sessions
// @Success 200 {object} map[string]interface{}
// @Param id path string true "Session ID"
// @Router /api/v1/sessions/{id}/resume [post]
// @Security BearerAuth
func (s *HelixAPIServer) resumeSession(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		http.Error(rw, "unauthorized", http.StatusUnauthorized)
		return
	}

	id := mux.Vars(req)["id"]

	log.Info().
		Str("session_id", id).
		Str("user_id", user.ID).
		Msg("Resume session request")

	session, err := s.Controller.Options.Store.GetSession(ctx, id)
	if err != nil {
		log.Error().
			Err(err).
			Str("session_id", id).
			Msg("Failed to get session for resume")
		writeStoreLookupError(rw, err, "session")
		return
	}

	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}

	if session.Metadata.AgentType != "zed_external" {
		log.Warn().
			Str("session_id", id).
			Str("agent_type", session.Metadata.AgentType).
			Msg("Session is not an external agent session - cannot resume")
		http.Error(rw, "only external agent sessions can be resumed", http.StatusBadRequest)
		return
	}

	if s.externalAgentExecutor == nil {
		http.Error(rw, "external agent executor not available", http.StatusServiceUnavailable)
		return
	}

	result, err := s.resumeSessionInternal(ctx, user, session)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusInternalServerError)
		return
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(result)
}

// resumeSessionInternal starts or restarts the external Zed agent container for an
// existing session, preserving session.Metadata.ZedThreadID so the new container
// reattaches to the existing thread on reconnect. Zed reloads the thread from the
// persistent threads.db in the session's workspace volume, and the underlying agent
// (claude-code, qwen, gemini, codex, etc.) reloads its own session state from the
// same volume — so prior conversation context is preserved across restart.
//
// Callers must validate the session (auth, AgentType == "zed_external", executor
// available) before invoking. Used by /sessions/{id}/resume (user clicks Resume
// on a stopped session) and /sessions/{id}/restart-agent (user clicks Restart
// after the in-container agent process crashed).
func (s *HelixAPIServer) resumeSessionInternal(ctx context.Context, user *types.User, session *types.Session) (*types.SessionResumeResponse, error) {
	id := session.ID
	specTaskID := session.Metadata.SpecTaskID
	if specTaskID != "" {
		task, err := s.Store.GetSpecTask(ctx, specTaskID)
		if err != nil {
			return nil, fmt.Errorf("load task for resume authorization: %w", err)
		}
		if err := s.authorizeSpecTaskExecutionAs(ctx, task, session.Owner); err != nil {
			return nil, fmt.Errorf("task resume authorization failed: %w", err)
		}
	}
	if err := s.reopenDoneTaskForAgentStart(ctx, specTaskID); err != nil {
		return nil, err
	}

	agent := &types.DesktopAgent{
		SessionID:   id,
		SandboxID:   session.SandboxID,
		UserID:      user.ID,
		Input:       "Resume session",
		ProjectPath: "workspace",
		SpecTaskID:  specTaskID,
	}

	if specTaskID != "" {
		specTask, err := s.Controller.Options.Store.GetSpecTask(ctx, specTaskID)
		if err != nil {
			log.Warn().
				Err(err).
				Str("spec_task_id", specTaskID).
				Msg("Failed to load spec task for resume, continuing without repository info")
		} else {
			agent.ApplySandboxDisplay(specTask.SandboxDisplay)
			if specTask.ProjectID != "" {
				agent.ProjectID = specTask.ProjectID
				agent.OrganizationID = specTask.OrganizationID
			}
		}
	} else if session.Metadata.ProjectID != "" {
		agent.ProjectID = session.Metadata.ProjectID
		agent.OrganizationID = session.OrganizationID
		log.Info().
			Str("session_id", id).
			Str("project_id", agent.ProjectID).
			Msg("Loading project context for exploratory session resume")
	} else if session.ProjectID != "" {
		agent.ProjectID = session.ProjectID
		agent.OrganizationID = session.OrganizationID
	}

	// Resume path: project must exist (return 500 if it doesn't). The repo
	// loading below tolerates a missing project, but this code path is the
	// one that owns the "project must be present" contract for the session.
	if _, err := s.Controller.Options.Store.GetProject(ctx, agent.ProjectID); err != nil {
		return nil, fmt.Errorf("failed to get project '%s': %w", agent.ProjectID, err)
	}

	if err := s.attachProjectContext(ctx, agent, agent.ProjectID); err != nil {
		return nil, fmt.Errorf("attach project context: %w", err)
	}

	// Spec tasks own their display (task.SandboxDisplay, applied above).
	if specTaskID == "" && session.ParentApp != "" {
		app, err := s.Controller.Options.Store.GetApp(ctx, session.ParentApp)
		if err == nil && app != nil && app.Config.Helix.ExternalAgentConfig != nil {
			width, height := app.Config.Helix.ExternalAgentConfig.GetEffectiveResolution()
			agent.DisplayWidth = width
			agent.DisplayHeight = height
			if app.Config.Helix.ExternalAgentConfig.DisplayRefreshRate > 0 {
				agent.DisplayRefreshRate = app.Config.Helix.ExternalAgentConfig.DisplayRefreshRate
			}
			agent.Resolution = app.Config.Helix.ExternalAgentConfig.Resolution
			agent.ZoomLevel = app.Config.Helix.ExternalAgentConfig.GetEffectiveZoomLevel()
			agent.DesktopType = app.Config.Helix.ExternalAgentConfig.GetEffectiveDesktopType()
			log.Debug().
				Str("session_id", id).
				Str("app_id", session.ParentApp).
				Int("display_width", width).
				Int("display_height", height).
				Int("display_refresh_rate", agent.DisplayRefreshRate).
				Str("resolution", agent.Resolution).
				Int("zoom_level", agent.ZoomLevel).
				Str("desktop_type", agent.DesktopType).
				Msg("Using display settings from app's ExternalAgentConfig for session resume")
		}
	}

	// Add user's API token inside the session lock (via OnBeforeCreate hook)
	// to prevent a race where StopDesktop revokes the key between token creation
	// and container creation.
	ownerID := session.Owner
	agent.OnBeforeCreate = func(hookCtx context.Context, a *types.DesktopAgent) error {
		return s.addUserAPITokenToAgent(hookCtx, a, ownerID)
	}

	log.Info().
		Str("session_id", id).
		Str("spec_task_id", specTaskID).
		Msg("Resuming external agent session")

	response, err := s.externalAgentExecutor.StartDesktop(ctx, agent)
	if err != nil {
		log.Error().
			Err(err).
			Str("session_id", id).
			Msg("Failed to resume external agent")
		return nil, fmt.Errorf("failed to resume agent: %w", err)
	}

	// Re-fetch the session after StartDesktop to get updated metadata (SwayVersion, GPUVendor, etc.)
	// StartDesktop updates the session in DB - using the stale session would overwrite those changes.
	if refetched, refetchErr := s.Controller.Options.Store.GetSession(ctx, id); refetchErr != nil {
		log.Error().
			Err(refetchErr).
			Str("session_id", id).
			Msg("Failed to re-fetch session after StartDesktop")
	} else {
		session = refetched
		if response.DevContainerID != "" {
			session.Metadata.DevContainerID = response.DevContainerID
		}
		// CRITICAL: Clear PausedScreenshotPath when resuming
		// Otherwise the screenshot API returns the old saved screenshot instead of live RevDial fetch
		session.Metadata.PausedScreenshotPath = ""
		if _, updateErr := s.Controller.Options.Store.UpdateSession(ctx, *session); updateErr != nil {
			log.Error().
				Err(updateErr).
				Str("session_id", id).
				Msg("Failed to update session metadata with new lobby info")
		}
	}

	log.Info().
		Str("session_id", id).
		Str("dev_container_id", response.DevContainerID).
		Msg("External agent session resumed successfully")

	return &types.SessionResumeResponse{
		SessionID:      id,
		Status:         "resumed",
		DevContainerID: response.DevContainerID,
		ScreenshotURL:  response.ScreenshotURL,
	}, nil
}

// sendOpenThreadCommand sends an open_thread command to Zed via WebSocket
// to tell it to open a specific thread in the AgentPanel UI.
// agentName specifies which ACP agent to use (e.g., "qwen", "claude", "gemini", "codex")
// or empty string for NativeAgent (Zed's built-in agent).
func (s *HelixAPIServer) sendOpenThreadCommand(sessionID string, acpThreadID string, agentName string) error {
	data := map[string]interface{}{
		"acp_thread_id": acpThreadID,
	}
	// Only include agent_name if it's set (ACP agents need this, NativeAgent doesn't)
	if agentName != "" {
		data["agent_name"] = agentName
	}

	command := types.ExternalAgentCommand{
		Type: "open_thread",
		Data: data,
	}

	// Use the unified sendCommandToExternalAgent which handles connection lookup and routing
	return s.sendCommandToExternalAgent(sessionID, command)
}

// cancelSessionTurn godoc
// @Summary Cancel the current agent turn
// @Description Sends cancel_current_turn to the active Zed agent and waits for acknowledgement.
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/cancel [post]
func (s *HelixAPIServer) cancelSessionTurn(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	vars := mux.Vars(r)
	sessionID := vars["id"]

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, system.NewHTTPError404("session not found")
	}

	err = s.authorizeUserToSession(ctx, user, session, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	status, err := s.cancelActiveTurn(ctx, sessionID)
	if err != nil {
		return nil, system.NewHTTPError500(err.Error())
	}

	return map[string]string{"status": status}, nil
}

// stopExternalAgentSession godoc
// @Summary Stop external Zed agent session
// @Description Stop the external Zed agent for any session (stops container, keeps session record)
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} map[string]string
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/stop-external-agent [delete]
func (s *HelixAPIServer) stopExternalAgentSession(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	vars := mux.Vars(r)
	sessionID := vars["id"]

	// Get session to verify access and check if it's an external agent session
	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to get session")
		return nil, system.NewHTTPError404("session not found")
	}

	err = s.authorizeUserToSession(ctx, user, session, types.ActionUpdate)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// Check if this is an external agent session
	if session.Metadata.AgentType != "zed_external" {
		return nil, system.NewHTTPError400("session does not have an external Zed agent")
	}

	if err := s.stopSessionAgent(ctx, sessionID, "external agent session stopped"); err != nil {
		log.Error().
			Err(err).
			Str("session_id", sessionID).
			Msg("Failed to stop external Zed agent")
		return nil, system.NewHTTPError500("failed to stop external Zed agent")
	}
	s.failRunningTriggerExecution(sessionID, "External agent session was stopped before task completion")

	log.Info().
		Str("session_id", sessionID).
		Str("user_id", user.ID).
		Msg("External Zed agent stopped successfully")

	return map[string]string{
		"message":    "external Zed agent stopped",
		"session_id": sessionID,
	}, nil
}

// SessionMessageRequest is the request body for POST /sessions/{id}/messages.
type SessionMessageRequest struct {
	Content   string `json:"content"`
	Interrupt bool   `json:"interrupt,omitempty"`
	// Steer delivers the message into the agent's running turn without
	// cancelling it when the agent supports steering; otherwise it waits for
	// the turn like a queued message. Mutually exclusive with Interrupt.
	Steer        bool   `json:"steer,omitempty"`
	NotifyUserID string `json:"notify_user_id,omitempty"`
}

// SessionMessageResponse is returned from POST /sessions/{id}/messages.
// The message is enqueued onto the session-scoped prompt queue and dispatched
// asynchronously (deferred until the agent is idle, steered into the running
// turn for steer=true, or cancel-then-send for interrupt=true), so the interaction/request id are not known at return time.
// prompt_id is the queue-entry handle; the streamed response arrives on
// /api/v1/ws/user for the session.
type SessionMessageResponse struct {
	PromptID string `json:"prompt_id"`
}

// sessionMessageDelivery maps the request's flags to a delivery: queue unless
// the caller asks for interrupt or steer.
func sessionMessageDelivery(body SessionMessageRequest) (types.PromptDelivery, error) {
	switch {
	case body.Interrupt && body.Steer:
		return "", fmt.Errorf("interrupt and steer are mutually exclusive")
	case body.Steer:
		return types.PromptDeliverySteer, nil
	default:
		return types.PromptDeliveryFromInterrupt(body.Interrupt), nil
	}
}

// sendSessionMessage godoc
// @Summary Queue a message to a session's external agent
// @Description Persists a Waiting interaction and dispatches it via the external-agent
// @Description WebSocket. If no agent is connected the interaction is held until the
// @Description agent reconnects, at which point the reconnect resume path delivers it —
// @Description callers do not need to manage WebSocket readiness or retries.
// @Description Distinct from POST /sessions/chat (synchronous SSE chat); use this
// @Description endpoint for fire-and-forget delivery to an external (e.g. desktop) agent.
// @Tags    Sessions
// @Accept  json
// @Produce json
// @Param   id path string true "Session ID"
// @Param   request body SessionMessageRequest true "Message payload"
// @Success 200 {object} SessionMessageResponse
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/messages [post]
func (s *HelixAPIServer) sendSessionMessage(_ http.ResponseWriter, r *http.Request) (*SessionMessageResponse, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	sessionID := mux.Vars(r)["id"]
	if sessionID == "" {
		return nil, system.NewHTTPError400("session id is required")
	}

	var body SessionMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}
	if strings.TrimSpace(body.Content) == "" {
		return nil, system.NewHTTPError400("content is required")
	}
	delivery, err := sessionMessageDelivery(body)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, system.NewHTTPError404("session not found")
	}
	if session == nil {
		return nil, system.NewHTTPError404("session not found")
	}

	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if err := requireUnpaused(session); err != nil {
		return nil, err
	}

	provenance, err := requestTurnProvenance(ctx, user)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	if reconcileErr := s.reconcileSessionAgentWithApp(ctx, session, provenance); reconcileErr != nil {
		return nil, reconcileErr
	}

	// Enqueue onto the session-scoped prompt queue (the single sender path).
	// Delivery honours the caller's request (queue by default); org activations
	// pass steer=true.
	promptID, err := s.enqueueAgentMessageAs(ctx, sessionID, body.Content, delivery, body.NotifyUserID, "", provenance)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to queue session message")
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to queue session message: %v", err))
	}

	return &SessionMessageResponse{
		PromptID: promptID,
	}, nil
}

// foregroundSessionThread godoc
// @Summary Foreground this session's Zed thread on the desktop
// @Description Tells the per-spec-task Zed desktop to open (foreground) the thread that
// @Description belongs to THIS session, so the streamed desktop tracks the session the
// @Description user is viewing. A spec task can have multiple sessions/threads sharing one
// @Description desktop; the chat panel and message routing are already session-scoped, but
// @Description nothing previously told the desktop to follow the selected session — so the
// @Description foregrounded thread could differ from the one messages were sent to. This is
// @Description session-scoped and never guesses a "latest" thread. It no-ops (200) when the
// @Description session has no thread yet or the desktop WS is not connected, and crucially
// @Description NEVER auto-starts a dev container (foregrounding must not boot a desktop).
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} map[string]string
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/foreground-thread [post]
func (s *HelixAPIServer) foregroundSessionThread(_ http.ResponseWriter, r *http.Request) (map[string]string, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	sessionID := mux.Vars(r)["id"]
	if sessionID == "" {
		return nil, system.NewHTTPError400("session id is required")
	}

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil || session == nil {
		return nil, system.NewHTTPError404("session not found")
	}

	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if session.Metadata.AgentType != "zed_external" {
		return nil, system.NewHTTPError400("session does not have an external Zed agent")
	}

	if session.Metadata.ZedThreadID == "" {
		// No thread to foreground yet (e.g. first message not sent). Not an error.
		return map[string]string{"status": "noop", "reason": "no_thread"}, nil
	}

	// CRITICAL: gate on a live connection. sendOpenThreadCommand →
	// sendCommandToExternalAgent auto-starts a dev container on a connection miss;
	// foregrounding a thread must never boot a desktop. If the desktop isn't
	// connected there is nothing to foreground.
	if _, connected := s.externalAgentWSManager.getConnection(sessionID); !connected {
		return map[string]string{"status": "noop", "reason": "desktop_not_connected"}, nil
	}

	agentName := s.getAgentNameForSession(ctx, session)
	if err := s.sendOpenThreadCommand(sessionID, session.Metadata.ZedThreadID, agentName); err != nil {
		// A reconnect race can close the connection between the check above and the
		// send. This is best-effort foregrounding, not a state mutation — surface as
		// a no-op rather than a 500.
		log.Warn().Err(err).
			Str("session_id", sessionID).
			Str("zed_thread_id", session.Metadata.ZedThreadID).
			Msg("foreground-thread: open_thread send failed")
		return map[string]string{"status": "noop", "reason": "send_failed"}, nil
	}

	return map[string]string{"status": "ok"}, nil
}

// restartCrashedAgentThread godoc
// @Summary Restart the external agent after an in-container crash
// @Description Tears down the half-dead desktop container and brings up a fresh one
// @Description via the resume path. The conversation thread is PRESERVED when the
// @Description session's last turn completed cleanly (the common "reboot to refresh
// @Description the environment" case) so context is not lost; it is reset only when
// @Description the last turn is mid-flight or errored, which signals a possibly
// @Description poisoned thread that would just reproduce the wedge on reattach. The
// @Description workspace volume persists, so files and the agent's own state survive
// @Description regardless. Crashed prompts are reset to pending and the queue is
// @Description kicked so they re-dispatch on the new container.
// @Description Requires the session to be an external Zed agent. Returns the count of
// @Description prompts that were reset.
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} map[string]any
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/restart-agent [post]
func (s *HelixAPIServer) restartCrashedAgentThread(_ http.ResponseWriter, r *http.Request) (map[string]any, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}
	sessionID := mux.Vars(r)["id"]

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to get session for restart")
		return nil, system.NewHTTPError404("session not found")
	}
	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	// A human clicking Restart almost always means "reboot the container, keep my
	// conversation" — most often to apply a settings change (e.g. api_key →
	// subscription, which needs the desktop recreated to pick up the new agent
	// env). Only reset the thread on POSITIVE evidence it is genuinely wedged.
	// An in-flight (waiting) turn or a turn that errored on auth / rate-limit /
	// provider / transport / cancel leaves the conversation thread perfectly
	// intact — resetting on those is silent, total context loss. See
	// design/2026-07-21-restart-discards-thread-on-nonclean-turn.md (and the
	// earlier design/2026-07-20-restart-clears-zed-thread-context-loss.md).
	resetThread := s.threadIsWedged(ctx, session)

	resetCount, herr := s.restartSessionContainer(ctx, user, session, resetThread)
	if herr != nil {
		return nil, herr
	}

	return map[string]any{
		"session_id":    sessionID,
		"prompts_reset": resetCount,
		"thread_reset":  resetThread,
	}, nil
}

// threadIsWedged reports whether the session's Zed thread is genuinely wedged —
// i.e. the ACP agent/thread itself can no longer be driven, so reattaching would
// just reproduce the wedge and a fresh thread is the only recovery. This is the
// ONLY condition under which a human Restart discards the conversation pointer.
//
// A thread is wedged only when the most recent interaction errored with positive
// evidence of an agent crash or an authoritative missing-thread report (the same
// signals autonomous crash recovery keys on). Everything else keeps the thread:
//   - complete / interrupted → the turn finished cleanly.
//   - waiting / editing → the turn is still in-flight; the reconnect open_thread
//     reattaches, and if that in-flight turn is truly dead the lazy
//     recoverMissingThread path cleans it up on the next thread_load_error —
//     strictly better than pre-emptively zeroing a large, healthy thread.
//   - error from auth (401), rate-limit (429), a provider outage, a transport
//     drop, or a user-cancel → the LLM call failed, the thread did not.
//
// On a query error, or with zero interactions, we treat the thread as healthy
// (preserve): a wrongly-preserved poisoned thread is a boot that hangs and can be
// retried, whereas a wrongly-cleared healthy thread is silent, unrecoverable
// context loss — always err toward keeping the conversation. See
// design/2026-07-21-restart-discards-thread-on-nonclean-turn.md.
func (s *HelixAPIServer) threadIsWedged(ctx context.Context, session *types.Session) bool {
	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: session.GenerationID,
		PerPage:      1,
		Order:        "created DESC, id DESC",
	})
	if err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).
			Msg("restart: could not read last interaction to assess thread health — assuming healthy to avoid discarding conversation context")
		return false
	}
	if len(interactions) == 0 {
		return false
	}
	last := interactions[0]
	if last.State != types.InteractionStateError {
		// Healthy or still in-flight — never a wedge. A red flag would be
		// clearing a complete/waiting thread, which this branch prevents.
		return false
	}
	// The last turn errored: reset ONLY if the error is a genuine thread/agent
	// wedge. Auth/provider/rate-limit/transport/cancel errors are not.
	return isAgentCrashError(last.Error) || isAuthoritativeMissingThreadError(last.Error)
}

// lastTurnFailedToConnectAgent reports whether the session's last turn failed
// because the agent never connected (see isAgentConnectError). A read error
// returns false, which keeps auto-restart's default of resetting the thread.
func (s *HelixAPIServer) lastTurnFailedToConnectAgent(ctx context.Context, session *types.Session) bool {
	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: session.GenerationID,
		PerPage:      1,
		Order:        "created DESC, id DESC",
	})
	if err != nil || len(interactions) == 0 {
		return false
	}
	last := interactions[0]
	return last.State == types.InteractionStateError && isAgentConnectError(last.Error)
}

// restartSessionContainer is the single canonical "restart the agent" backend
// operation. It tears down the existing desktop container and recreates it
// from scratch, so a stuck or crashed worker is genuinely recovered (as
// opposed to a SendMessage continuation, which reuses the same container).
//
// Every restart entrypoint funnels through here — the in-chat
// /sessions/{id}/restart-agent button, the worker-page "Restart agent session"
// button (via the helix-org runtime), and the spec-task detail page — so the
// meaning of "restart" cannot diverge across surfaces again.
//
// resetThread controls whether the conversation is discarded:
//   - resetThread=true  → clear ZedThreadID so Zed opens a FRESH thread. Used by
//     autonomous crash recovery (maybeAutoRestartCrashedAgent), where the trigger
//     is a real crash — often a poisoned thread (a wedged ACP turn, a
//     half-written threads.db row, a thread_load_error) that would just reproduce
//     the wedge on reattach. Verified on a live wedged session: a recreate that
//     preserved the thread never reached agent_ready, but a fresh thread came
//     ready in seconds.
//   - resetThread=false → KEEP ZedThreadID so the reconnect handler re-attaches
//     to the existing thread and the next message resumes the conversation. This
//     is the human-button default for a healthy session ("reboot to refresh the
//     env, keep my context"). Clearing a healthy thread is silent total context
//     loss — see design/2026-07-20-restart-clears-zed-thread-context-loss.md.
//
// The workspace volume (files + the agent's own session state, e.g. the Claude
// Code thread jsonl) persists across the recreate either way; resetThread only
// governs the Helix→Zed thread POINTER.
//
// Steps: validate it's an external Zed agent → StopDesktop →
// [optionally] clear ZedThreadID → resumeSessionInternal (StartDesktop) → reset
// crashed prompts → kick the queue. Returns the count of prompts that were
// reset. Callers must have already authorized the user against the session.
func (s *HelixAPIServer) restartSessionContainer(ctx context.Context, user *types.User, session *types.Session, resetThread bool) (int, *system.HTTPError) {
	return s.restartSessionContainerWith(ctx, user, session, resetThread, nil)
}

// restartSessionContainerWith runs afterStop once the old container is gone
// and before the new one starts, so state the old container owned can be
// settled without racing it.
func (s *HelixAPIServer) restartSessionContainerWith(ctx context.Context, user *types.User, session *types.Session, resetThread bool, afterStop func(context.Context) error) (int, *system.HTTPError) {
	sessionID := session.ID

	if session.Metadata.AgentType != "zed_external" {
		return 0, system.NewHTTPError400("session does not have an external Zed agent")
	}
	if s.externalAgentExecutor == nil {
		return 0, system.NewHTTPError500("external agent executor not available")
	}

	previousThreadID := session.Metadata.ZedThreadID

	// Tear down the half-dead container so the resume path below brings up a clean
	// one — the in-container agent process has crashed but the surrounding Zed
	// wrapper / container may still be running with stale state. If teardown
	// fails, abort rather than reusing a live container whose session
	// key or state may no longer match the control plane.
	if err := s.externalAgentExecutor.StopDesktop(ctx, sessionID); err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("StopDesktop during crash-restart failed")
		return 0, system.NewHTTPError500(fmt.Sprintf("failed to stop agent for restart: %s", err.Error()))
	}
	if afterStop != nil {
		if err := afterStop(ctx); err != nil {
			return 0, system.NewHTTPError500(fmt.Sprintf("failed to settle the stopped agent's work: %s", err.Error()))
		}
	}

	// Mark the boot only after teardown succeeds. A failed stop leaves the old
	// container alive, so its previous running state must remain visible.
	if err := s.Store.MarkSessionRestarting(ctx, sessionID); err != nil {
		log.Warn().Err(err).Str("session_id", sessionID).Msg("Failed to mark session restarting (continuing — UI may briefly show stopped)")
	}
	clearRestarting := func() {
		if _, err := s.Store.ClearSessionStartingStatus(ctx, sessionID); err != nil {
			log.Warn().Err(err).Str("session_id", sessionID).Msg("Failed to clear restarting status after failed restart")
		}
	}

	// Clear the Zed thread ONLY when the caller asked for a reset (poisoned-thread
	// recovery). Persist the clear because the reconnect handler reloads the
	// session from the store, so an in-memory clear alone would be overwritten by
	// the stale thread id. On the first message Zed mints a new thread and
	// thread_created repopulates ZedThreadID. When resetThread=false we leave
	// ZedThreadID intact so the reconnect open_thread re-attaches to the existing
	// conversation.
	threadReset := previousThreadID != "" && resetThread
	if threadReset {
		session.Metadata.ZedThreadID = ""
		if err := s.Store.UpdateSessionMetadata(ctx, sessionID, session.Metadata); err != nil {
			log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to clear zed thread for crash-restart")
			clearRestarting()
			return 0, system.NewHTTPError500(fmt.Sprintf("failed to clear zed thread for restart: %s", err.Error()))
		}
	}

	// Recreate the container via the shared resume path. If the thread was reset,
	// Zed opens a fresh thread on reconnect; otherwise it re-attaches to the
	// preserved thread. The agent reloads its workspace volume either way, so
	// files and state persist across the restart.
	if _, err := s.resumeSessionInternal(ctx, user, session); err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to resume session during crash-restart")
		clearRestarting()
		return 0, system.NewHTTPError500(fmt.Sprintf("failed to restart agent: %s", err.Error()))
	}

	resetCount, err := s.Store.ResetCrashedPromptsForSession(ctx, sessionID)
	if err != nil {
		// No clearRestarting() here: the new container is already up and owns
		// the status ("starting" → "running"). Only the prompt reset failed.
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to reset crashed prompts for restart")
		return 0, system.NewHTTPError500(fmt.Sprintf("failed to reset crashed prompts: %s", err.Error()))
	}

	log.Info().
		Str("session_id", sessionID).
		Str("user_id", user.ID).
		Str("previous_zed_thread_id", previousThreadID).
		Bool("thread_reset", threadReset).
		Int("prompts_reset", resetCount).
		Msg("🔄 [HELIX] Restart agent session — recreated container, reset crashed prompts (thread_reset indicates whether the conversation thread was discarded)")

	// Kick the queue so the reset prompts get dispatched on the new container.
	go s.processAnyPendingPrompt(context.Background(), sessionID)

	return resetCount, nil
}

// autoRestartMaxAttempts bounds how many times Helix will automatically
// recreate a crashed autonomous-surface (spec-task / org-worker) container
// without an intervening successful turn. Past this we stop and leave the
// prompt crash-marked (terminal) for a human to investigate, so a
// boot-crash-looping agent can't trigger an endless container-rebuild storm.
const autoRestartMaxAttempts = 3

// autoRestartMinBackoff is the base gap before an automatic restart. The actual
// wait grows exponentially per consecutive attempt (autoRestartMinBackoff <<
// count → 15s, 30s, 60s), so a fast crash loop is throttled. It is a var (not a
// const) only so tests can drop it to zero; production never reassigns it.
// errDeliveryIDConflict means a caller-supplied delivery id is already bound to
// a different session or message. Retrying the same delivery can never succeed.
var errDeliveryIDConflict = errors.New("delivery ID conflict")

var autoRestartMinBackoff = 15 * time.Second

// maybeAutoRestartCrashedAgent automatically recovers a crashed external agent
// for AUTONOMOUS surfaces — spec tasks and org workers — where no human is
// present to click the in-chat Restart button. It is called from the websocket
// crash handlers right after a prompt is crash-marked.
//
// Human desktop sessions (Metadata.AutoRestartOnCrash == false) are left
// untouched: they keep the explicit button. The recovery itself reuses the
// canonical restartSessionContainer primitive (StopDesktop → recreate → reset
// crashed prompts → kick queue), so "restart" cannot diverge across surfaces.
//
// Guard rails against a boot-crash loop: a sync.Map dedupes concurrent triggers
// (a single crash can surface as both thread_load_error and chat_response_error);
// Metadata.AutoRestartCount bounds consecutive restarts without an intervening
// success (reset to 0 on the next successful completion); and an exponential
// backoff throttles the cadence.
func (s *HelixAPIServer) maybeAutoRestartCrashedAgent(sessionID string) {
	if sessionID == "" {
		return
	}

	// Dedupe concurrent triggers for the same session — a crash can arrive via
	// both thread_load_error and chat_response_error. First caller wins; the
	// rest no-op until this one finishes.
	if _, inflight := s.autoRestartInflight.LoadOrStore(sessionID, struct{}{}); inflight {
		return
	}
	defer s.autoRestartInflight.Delete(sessionID)

	ctx := context.Background()
	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil || session == nil {
		log.Warn().Err(err).Str("session_id", sessionID).Msg("Auto-restart: session lookup failed — skipping")
		return
	}

	// Only autonomous surfaces opt in; human desktop sessions keep the button.
	if !session.Metadata.AutoRestartOnCrash {
		return
	}
	if session.Metadata.AgentType != "zed_external" {
		return
	}

	// Anti-storm: stop after the budget is spent. The crash stays terminal
	// (prompt crash-marked) so the failure is visible rather than silently
	// churning containers forever.
	if session.Metadata.AutoRestartCount >= autoRestartMaxAttempts {
		log.Error().
			Str("session_id", sessionID).
			Int("attempts", session.Metadata.AutoRestartCount).
			Msg("🛑 [HELIX] Auto-restart budget exhausted — leaving crashed agent terminal (avoids container-rebuild storm)")
		return
	}

	attempt := session.Metadata.AutoRestartCount
	backoff := autoRestartMinBackoff * time.Duration(int64(1)<<uint(attempt))

	// The autonomous surface's session owner (spec-task creator / worker
	// service user) is already authorized for this session — drive the restart
	// as them.
	user, err := s.Store.GetUser(ctx, &store.GetUserQuery{ID: session.Owner})
	if err != nil || user == nil {
		log.Error().Err(err).Str("session_id", sessionID).Str("owner", session.Owner).
			Msg("Auto-restart: owner lookup failed — skipping")
		return
	}

	log.Warn().
		Str("session_id", sessionID).
		Int("attempt", attempt+1).
		Int("max", autoRestartMaxAttempts).
		Dur("backoff", backoff).
		Msg("♻️ [HELIX] Auto-restarting crashed autonomous agent (no human present to click Restart)")

	time.Sleep(backoff)

	// Persist the incremented budget BEFORE restarting, on a fresh read, so a
	// restart that itself boot-crashes still counts toward the cap and a
	// concurrent metadata write isn't clobbered. The counter lives on the
	// session, so ResetCrashedPromptsForSession (inside restartSessionContainer)
	// won't zero it — only a successful completion resets it.
	fresh, err := s.Store.GetSession(ctx, sessionID)
	if err != nil || fresh == nil {
		log.Warn().Err(err).Str("session_id", sessionID).Msg("Auto-restart: re-read failed — skipping")
		return
	}
	fresh.Metadata.AutoRestartCount = attempt + 1
	fresh.Metadata.LastAutoRestartAt = time.Now()
	if _, err := s.Store.UpdateSession(ctx, *fresh); err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Auto-restart: failed to persist restart budget — skipping")
		return
	}

	// Autonomous crash recovery resets the thread: the trigger is a genuine
	// crash (thread_load_error / chat_response_error), which frequently means a
	// poisoned thread that would reproduce the wedge on reattach. Boot progress
	// (a fresh thread that reaches agent_ready) is worth more than the lost
	// conversation for an unattended surface, and the crashed prompt is re-fed.
	//
	// The exception is an agent that never connected (its npm install failed,
	// say, because DNS was broken). No session was loaded, so the thread is not
	// poisoned, and resetting it would throw away the whole conversation over a
	// fault in the environment. Keep it so the restart reloads it.
	resetThread := !s.lastTurnFailedToConnectAgent(ctx, fresh)
	if !resetThread {
		log.Info().
			Str("session_id", sessionID).
			Str("zed_thread_id", fresh.Metadata.ZedThreadID).
			Msg("Auto-restart: agent never connected — keeping the thread")
	}
	if _, herr := s.restartSessionContainer(ctx, user, fresh, resetThread); herr != nil {
		log.Error().
			Str("session_id", sessionID).
			Str("error", herr.Error()).
			Int("attempt", attempt+1).
			Msg("Auto-restart of crashed agent failed")
		return
	}

	log.Info().
		Str("session_id", sessionID).
		Int("attempt", attempt+1).
		Msg("✅ [HELIX] Auto-restarted crashed autonomous agent — container recreated, prompts re-queued")
}

// attachProjectContext sets agent.ProjectID and loads the project's
// repositories, populating agent.RepositoryIDs and agent.PrimaryRepositoryID
// via DesktopAgent.SetRepoContext. No-op when projectID is empty.
//
// All desktop-launch sites in this package must call this before handing the
// agent to externalAgentExecutor.StartDesktop, otherwise HELIX_REPOSITORIES
// will be empty in the container and helix-workspace-setup.sh will abort.
func (s *HelixAPIServer) attachProjectContext(ctx context.Context, agent *types.DesktopAgent, projectID string) error {
	if projectID == "" {
		return nil
	}
	agent.ProjectID = projectID

	repos, err := s.Store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{ProjectID: projectID})
	if err != nil {
		return fmt.Errorf("list git repositories for project %s: %w", projectID, err)
	}
	if len(repos) == 0 {
		return nil
	}

	var defaultRepoID string
	if project, err := s.Store.GetProject(ctx, projectID); err == nil && project != nil {
		defaultRepoID = project.DefaultRepoID
	}
	agent.SetRepoContext(repos, defaultRepoID)
	return nil
}

// getSessionOutput godoc
// StartExternalAgentSession creates a new external agent session programmatically.
// This implements cron.ExternalAgentStarter for use by the cron trigger system.
func (s *HelixAPIServer) StartExternalAgentSession(ctx context.Context, req *types.SessionChatRequest, userID string, provenance types.TurnProvenance) (*types.Session, error) {
	if s.externalAgentExecutor == nil {
		return nil, fmt.Errorf("external agent executor not configured")
	}

	message, ok := req.Message()
	if !ok {
		return nil, fmt.Errorf("invalid message in session chat request")
	}

	if req.AgentType == "" {
		req.AgentType = "zed_external"
	}

	modelName, err := model.ProcessModelName(s.Cfg.Inference.Provider, req.Model, types.SessionTypeText)
	if err != nil {
		return nil, fmt.Errorf("invalid model name: %w", err)
	}

	user, err := s.Store.GetUser(ctx, &store.GetUserQuery{ID: userID})
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	if req.OrganizationID == "" && user.OrganizationID != "" {
		req.OrganizationID = user.OrganizationID
	}

	if err := s.validateSessionProviderRef(ctx, string(req.Provider), req.OrganizationID, userID); err != nil {
		return nil, err
	}

	// Exploratory sessions are project-scoped singletons — at most one
	// row per (project_id, session_role="exploratory") so the UI's
	// GetProjectExploratorySession LIMIT 1 lookup can't disagree with
	// whichever id StartDesktop registered against the hydra session
	// map. Reuse the existing row instead of minting a parallel one;
	// minting a parallel one was the bug operators saw as "Resume
	// Human Desktop succeeds but the project still shows stopped"
	// (helix-specs:002090_ffs-looks-like-the-human).
	var session *types.Session
	if req.SessionRole == "exploratory" && req.ProjectID != "" {
		existing, lookupErr := s.Store.GetProjectExploratorySession(ctx, req.ProjectID)
		if lookupErr == nil && existing != nil {
			session = existing
		}
	}
	if session == nil {
		sessionID := req.SessionID
		if sessionID == "" {
			sessionID = system.GenerateSessionID()
		}
		session = &types.Session{
			ID:             sessionID,
			Name:           s.getTemporarySessionName(message),
			Created:        time.Now(),
			Updated:        time.Now(),
			ProjectID:      req.ProjectID,
			Mode:           types.SessionModeInference,
			Type:           types.SessionTypeText,
			Provider:       string(req.Provider),
			ModelName:      modelName,
			ParentApp:      req.AppID,
			OrganizationID: req.OrganizationID,
			Owner:          userID,
			OwnerType:      user.Type,
			Metadata: types.SessionMetadata{
				Stream:       true,
				SystemPrompt: req.SystemPrompt,
				HelixVersion: data.GetHelixVersion(),
				AgentType:    req.AgentType,
				ProjectID:    req.ProjectID,
				SessionRole:  req.SessionRole,
				CallbackURL:  req.CallbackURL,
			},
		}
	}

	// Name the session before the desktop starts: StartDesktop labels the
	// sandbox billing row after the session, so a name applied afterwards
	// would leave the row carrying the first-prompt placeholder.
	if req.SessionName != "" && session.Name != req.SessionName {
		session.Name = req.SessionName
	}

	// Autonomous surfaces (org workers) ask for crash auto-recovery. Set it on
	// the metadata after the build/reuse branch so it sticks on the reused
	// exploratory singleton too, not only on a freshly minted row.
	if req.AutoRestartOnCrash {
		session.Metadata.AutoRestartOnCrash = true
	}
	if req.OrgWorkerID != "" {
		if req.RuntimeInstructions == "" {
			return nil, fmt.Errorf("runtime instructions are required for org worker %s", req.OrgWorkerID)
		}
		session.Metadata.OrgWorkerID = req.OrgWorkerID
		session.Metadata.RuntimeInstructions = req.RuntimeInstructions
		// Sandbox launch config travels with the worker identity: the
		// executor reads it on every StartDesktop for this session.
		session.Metadata.SandboxRuntime = req.SandboxRuntime
		session.Metadata.SandboxResourceOverrides = req.SandboxResourceOverrides
	}

	if req.AppID != "" && session.Metadata.CodeAgentConfig == nil {
		app, err := s.Store.GetApp(ctx, req.AppID)
		if err != nil {
			return nil, fmt.Errorf("failed to get session app: %w", err)
		}
		assistant := data.GetAssistant(app, req.AssistantID)
		if assistant == nil {
			return nil, fmt.Errorf("assistant %q not found in app %s", req.AssistantID, req.AppID)
		}
		runtime := assistant.CodeAgentRuntime
		if runtime == "" {
			runtime = types.CodeAgentRuntimeZedAgent
		}
		session.Metadata.AssistantID = req.AssistantID
		session.Metadata.CodeAgentRuntime = runtime
		session.Metadata.ZedAgentName = runtime.ZedAgentName()
	}
	if session.Metadata.CodeAgentConfig != nil {
		if reconcileErr := s.reconcileSessionAgentWithApp(ctx, session, provenance); reconcileErr != nil {
			return nil, fmt.Errorf("failed to reconcile session coding runtime: %s", reconcileErr.Message)
		}
	}

	var existingDelivery *types.Interaction
	if req.InteractionID != "" {
		existingDelivery, err = s.Store.GetInteraction(ctx, req.InteractionID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("load existing activation interaction: %w", err)
		}
		if existingDelivery != nil {
			if existingDelivery.SessionID != session.ID || existingDelivery.PromptMessage != message {
				return nil, fmt.Errorf("%w: interaction delivery ID %s conflicts with another message", errDeliveryIDConflict, req.InteractionID)
			}
			if existingDelivery.State != types.InteractionStateWaiting {
				return session, nil
			}
		}
	}
	if existingDelivery == nil {
		session, err = appendOrOverwrite(session, req, provenance)
		if err != nil {
			return nil, fmt.Errorf("failed to process session messages: %w", err)
		}
		if req.InteractionID != "" {
			session.Interactions[len(session.Interactions)-1].ID = req.InteractionID
		}
	}
	if err := s.snapshotLatestCodeAgentInteraction(ctx, session); err != nil {
		return nil, fmt.Errorf("failed to snapshot coding configuration: %w", err)
	}

	if err := s.Controller.WriteSession(ctx, session); err != nil {
		return nil, fmt.Errorf("failed to write session: %w", err)
	}

	if existingDelivery == nil {
		interactionsToWrite := session.Interactions
		if len(req.Messages) == 1 {
			interactionsToWrite = session.Interactions[len(session.Interactions)-1:]
		}
		if err := s.Controller.WriteInteractions(ctx, interactionsToWrite...); err != nil {
			return nil, fmt.Errorf("failed to write interactions: %w", err)
		}
	}

	zedAgent := &types.DesktopAgent{
		OrganizationID: session.OrganizationID,
		SessionID:      session.ID,
		SandboxID:      session.SandboxID,
		UserID:         userID,
		Input:          "Initialize Zed development environment",
		ProjectPath:    "workspace",
	}

	// Load the project's repos so HELIX_REPOSITORIES is populated in the
	// container. Without this, helix-workspace-setup.sh aborts and
	// start-zed-helix.sh loops on the setup-failed marker forever.
	if err := s.attachProjectContext(ctx, zedAgent, session.ProjectID); err != nil {
		return nil, fmt.Errorf("attach project context: %w", err)
	}

	zedAgent.OnBeforeCreate = func(hookCtx context.Context, a *types.DesktopAgent) error {
		return s.addUserAPITokenToAgent(hookCtx, a, userID)
	}

	if _, err := s.externalAgentExecutor.StartDesktop(ctx, zedAgent); err != nil {
		return nil, fmt.Errorf("failed to start external agent: %w", err)
	}

	// StartDesktop has already persisted the container metadata onto the
	// session row (container_name, external_agent_status="running",
	// container_id, dev_container_id, sandbox_id). Re-fetch the fresh row
	// instead of re-saving our stale in-memory copy: the in-memory struct was
	// last written before StartDesktop ran, so persisting it back wipes
	// container_name/external_agent_status and makes the desktop viewer render
	// "paused" while the container is actually running.
	if fresh, err := s.Store.GetSession(ctx, session.ID); err == nil {
		session = fresh
	} else {
		log.Warn().Err(err).Str("session_id", session.ID).Msg("Failed to reload session after starting desktop; returning pre-start copy")
	}

	log.Info().
		Str("session_id", session.ID).
		Str("user_id", userID).
		Msg("External agent session started via programmatic API")

	return session, nil
}

// @Summary Get session output
// @Description Returns the last interaction's response for a session
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} types.SessionOutputResponse
// @Failure 401 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/output [get]
func (s *HelixAPIServer) getSessionOutput(_ http.ResponseWriter, r *http.Request) (*types.SessionOutputResponse, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	vars := mux.Vars(r)
	sessionID := vars["id"]

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, system.NewHTTPError404("session not found")
	}

	err = s.authorizeUserToSession(ctx, user, session, types.ActionGet)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	interactions, _, err := s.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: sessionID,
		PerPage:   1000,
	})
	if err != nil {
		return nil, system.NewHTTPError500("failed to list interactions")
	}

	resp := &types.SessionOutputResponse{
		SessionID:  sessionID,
		Status:     "complete",
		DurationMs: session.Updated.Sub(session.Created).Milliseconds(),
	}

	if len(interactions) > 0 {
		last := interactions[len(interactions)-1]
		resp.InteractionID = last.ID
		resp.Status = string(last.State)
		resp.Output = types.TextFromInteraction(last)
		if resp.Output == "" && last.State == types.InteractionStateError {
			resp.Output = last.Error
		}
		resp.DurationMs = last.Updated.Sub(last.Created).Milliseconds()
	}

	return resp, nil
}

// validateSessionProviderRef rejects a session being persisted with a provider
// reference (a pe_… DB ID) that isn't visible to the session's owner. Without
// this fence, the frontend can leak a previously-selected pe_… across an org
// switch — the row is written, then inference fails downstream with a cryptic
// "no client found for provider: pe_… , available providers: [...]" because
// MultiClientManager.GetClient correctly only sees the new org's providers.
//
// Empty refs and non-pe_ refs (env-baked global names like "openai") are
// accepted: those are resolved at request time. Only ID-shaped refs need this
// pre-flight check.
//
// A provider is visible if:
//   - it is a global endpoint (ProviderEndpointTypeGlobal), or
//   - its owner is the session's organization, or
//   - its owner is the session's user (personal providers).
//
// Anything else returns an explicit "not visible" error so the UI can surface
// the mismatch instead of inference 500-ing.
func (s *HelixAPIServer) validateSessionProviderRef(ctx context.Context, providerRef, organizationID, userID string) error {
	if providerRef == "" || !strings.HasPrefix(providerRef, system.ProviderEndpointPrefix) {
		return nil
	}
	endpoint, err := s.Store.GetProviderEndpoint(ctx, &store.GetProviderEndpointsQuery{ID: providerRef})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("provider %q not found", providerRef)
		}
		return fmt.Errorf("looking up provider %q: %w", providerRef, err)
	}
	if endpoint.EndpointType == types.ProviderEndpointTypeGlobal {
		return nil
	}
	if organizationID != "" && endpoint.Owner == organizationID {
		return nil
	}
	if userID != "" && endpoint.Owner == userID {
		return nil
	}
	return fmt.Errorf("provider %q is not visible to this session", providerRef)
}

// triggerSummaryGeneration triggers async summary generation for an interaction
// and session title update. This is called when an interaction completes.
func (s *HelixAPIServer) triggerSummaryGeneration(session *types.Session, interaction *types.Interaction, ownerID string) {
	if s.summaryService == nil {
		return
	}

	// Skip summary generation for internal requests (avoid infinite loops)
	// These are identified by special session metadata or missing user context
	if session.Metadata.SystemSession {
		log.Debug().
			Str("session_id", session.ID).
			Msg("Skipping summary generation for system session")
		return
	}

	// Use a fresh context (not tied to request context which may be cancelled)
	ctx := context.Background()

	// Generate summary for the interaction
	s.summaryService.GenerateInteractionSummaryAsync(ctx, interaction, ownerID)

	// Update session title based on TOC
	s.summaryService.UpdateSessionTitleAsync(ctx, session.ID, ownerID)
}

// EnsureAgentResponse reports whether the agent can receive a message right now,
// and whether a boot was started on this call.
type EnsureAgentResponse struct {
	Connected bool `json:"connected"`
	Starting  bool `json:"starting"`
}

// ensureSessionAgent godoc
// @Summary Ensure this session's agent is connected, starting it if not
// @Description Reports whether the agent currently holds a live sync WebSocket — whether
// @Description a message sent now would actually reach it — and kicks the canonical
// @Description dev-container auto-start when it does not.
// @Description
// @Description For EMBEDDERS. GET /sessions/{id} reports external_agent_status "running"
// @Description as soon as the container is up, which is not the same as reachable: a
// @Description container can run for hours with Zed never having dialled home
// @Description (helixml/helix#2397). Find AI presented a chat box to candidates on the
// @Description strength of "running"; messages died in stuck interactions and the customer
// @Description was shown "The system has encountered an error". An embedder needs to ask
// @Description "can I send?" and to be able to do something about "no".
// @Description
// @Description Idempotent and cheap: connected sessions return immediately without
// @Description touching the container. Returns promptly rather than waiting for boot —
// @Description poll until connected is true.
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} EnsureAgentResponse
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/ensure-agent [post]
func (s *HelixAPIServer) ensureSessionAgent(_ http.ResponseWriter, r *http.Request) (*EnsureAgentResponse, *system.HTTPError) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	sessionID := mux.Vars(r)["id"]
	if sessionID == "" {
		return nil, system.NewHTTPError400("session id is required")
	}

	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil || session == nil {
		return nil, system.NewHTTPError404("session not found")
	}
	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	if s.isExternalAgentConnected(sessionID) {
		return &EnsureAgentResponse{Connected: true}, nil
	}

	// A paused session is paused deliberately; booting it from here would
	// override a human decision with a page load.
	if err := requireUnpaused(session); err != nil {
		return &EnsureAgentResponse{}, nil
	}

	// Same canonical path waitForExternalAgentReady uses. Detached, because the
	// caller is polling rather than waiting on this request.
	go s.autoStartDevContainerForSession(context.Background(), sessionID)

	return &EnsureAgentResponse{Starting: true}, nil
}
