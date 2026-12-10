package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"

	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// desktopWorkDir is where desktop containers clone repos (helix-workspace-setup.sh).
const desktopWorkDir = "/home/retro/work"

// maxAddSessionWorktreeBody bounds the request body: it only carries a path.
const maxAddSessionWorktreeBody = 4096

// Config fields published to a session's settings-sync-daemon when project
// state that a running desktop mirrors has changed. The daemon re-fetches
// zed-config on any config_changed event; the field is for logs.
const (
	configChangedFieldRepositories = "repositories"
	configChangedFieldMCP          = "mcp"
)

// publishProjectConfigChanged tells every live desktop of a project to re-sync
// its Zed config, so attached repos and project MCPs reach running spec-task,
// exploratory and org-bot sessions without a restart. Best-effort: pubsub does
// not retain, and the daemon's 30s poll repairs a missed event.
func (s *HelixAPIServer) publishProjectConfigChanged(ctx context.Context, projectID, field string) {
	if s.externalAgentExecutor == nil || projectID == "" {
		return
	}
	payload, err := json.Marshal(map[string]string{"type": "config_changed", "field": field})
	if err != nil {
		log.Warn().Err(err).Msg("hot-plug: failed to marshal config_changed event")
		return
	}
	for _, live := range s.externalAgentExecutor.ListSessions() {
		if live.ProjectID != projectID || live.SessionID == "" {
			continue
		}
		session, err := s.Store.GetSession(ctx, live.SessionID)
		if err != nil {
			log.Warn().Err(err).Str("session_id", live.SessionID).Msg("hot-plug: failed to load live session")
			continue
		}
		topic := pubsub.GetSessionQueue(session.Owner, session.ID)
		if err := s.pubsub.Publish(ctx, topic, payload); err != nil {
			log.Warn().Err(err).Str("topic", topic).Msg("hot-plug: failed to publish config_changed")
			continue
		}
		log.Info().Str("session_id", session.ID).Str("project_id", projectID).Str("field", field).Msg("hot-plug: published config_changed")
	}
}

// sessionRepositories lists the repos a session's desktop should have cloned:
// the project's currently attached repos, minus deprecated internal repos (the
// same set helix-workspace-setup.sh clones at boot from HELIX_REPOSITORIES).
func (s *HelixAPIServer) sessionRepositories(ctx context.Context, projectID string) ([]types.ZedRepository, error) {
	if projectID == "" {
		return nil, nil
	}
	repos, err := s.Store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list git repositories for project %s: %w", projectID, err)
	}
	out := make([]types.ZedRepository, 0, len(repos))
	for _, repo := range repos {
		if repo == nil || repo.ID == "" || repo.RepoType == types.GitRepositoryTypeInternal {
			continue
		}
		out = append(out, types.ZedRepository{ID: repo.ID, Name: repo.Name})
	}
	return out, nil
}

// AddSessionWorktreeRequest names a directory the session's desktop has just
// cloned, to be opened in its running Zed.
type AddSessionWorktreeRequest struct {
	Path string `json:"path"`
}

// AddSessionWorktreeResponse acknowledges a delivered add_worktree.
type AddSessionWorktreeResponse struct {
	Status string `json:"status"`
}

// addSessionWorktree godoc
// @Summary Open a hot-plugged repo in the session's Zed
// @Description Called by the desktop's settings-sync-daemon after cloning a repo attached to the project mid-session. Sends add_worktree to the connected Zed.
// @Tags Sessions
// @Accept json
// @Produce json
// @Param id path string true "Session ID"
// @Param request body AddSessionWorktreeRequest true "Directory under the desktop work dir"
// @Success 200 {object} AddSessionWorktreeResponse
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 409 {object} system.HTTPError
// @Security BearerAuth
// @Router /api/v1/sessions/{id}/worktrees [post]
func (apiServer *HelixAPIServer) addSessionWorktree(_ http.ResponseWriter, req *http.Request) (*AddSessionWorktreeResponse, *system.HTTPError) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("unauthenticated")
	}
	sessionID := mux.Vars(req)["id"]
	session, err := apiServer.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, system.NewHTTPError404(fmt.Sprintf("session %s not found", sessionID))
	}
	if err := apiServer.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}

	var body AddSessionWorktreeRequest
	if err := json.NewDecoder(io.LimitReader(req.Body, maxAddSessionWorktreeBody)).Decode(&body); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}
	if !isDesktopRepoDir(body.Path) {
		return nil, system.NewHTTPError400("path must be a directory directly under " + desktopWorkDir)
	}

	// Never wake a stopped sandbox for this: the daemon only calls from a
	// running desktop, and the folders file reopens the repo on Zed's next start.
	if conn, ok := apiServer.externalAgentWSManager.getConnection(session.ID); !ok || conn == nil {
		return nil, system.NewHTTPError409("zed is not connected")
	}
	if err := apiServer.sendCommandToExternalAgent(session.ID, types.ExternalAgentCommand{
		Type: "add_worktree",
		Data: map[string]interface{}{"path": body.Path},
	}); err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("send add_worktree: %v", err))
	}
	log.Info().Str("session_id", session.ID).Str("path", body.Path).Msg("hot-plug: sent add_worktree to Zed")
	return &AddSessionWorktreeResponse{Status: "ok"}, nil
}

func isDesktopRepoDir(path string) bool {
	if path != filepath.Clean(path) || filepath.Dir(path) != desktopWorkDir {
		return false
	}
	name := filepath.Base(path)
	return name != "" && !strings.HasPrefix(name, ".")
}
