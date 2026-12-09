package server

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rs/zerolog/log"

	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/types"
)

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
