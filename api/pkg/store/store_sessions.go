package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *PostgresStore) ListSessions(ctx context.Context, query ListSessionsQuery) ([]*types.Session, int64, error) {
	// Start with the basic query builder
	q := s.gdb.WithContext(ctx).Model(&types.Session{})

	// Add owner and owner type conditions
	if !query.AnyOwner {
		q = q.Where("owner = ? AND owner_type = ?", query.Owner, query.OwnerType)
	}

	// Add parent session condition if specified
	if query.ParentSession != "" {
		q = q.Where("parent_session = ?", query.ParentSession)
	}

	if query.OrganizationID != "" {
		q = q.Where("organization_id = ?", query.OrganizationID)
	} else if !query.AnyOrganization {
		q = q.Where("organization_id IS NULL OR organization_id = ''")
	}

	if len(query.ProviderRecoveryProviders) > 0 {
		q = q.Where("config->'provider_recovery'->>'provider' IN ?", query.ProviderRecoveryProviders)
	}

	if len(query.CodeAgentModels) > 0 {
		q = q.Where("(config->'code_agent_config'->>'model' IN ? OR config->'code_agent_overrides'->>'model' IN ?)",
			query.CodeAgentModels, query.CodeAgentModels)
	}

	if query.AppID != "" {
		q = q.Where("parent_app = ?", query.AppID)
	}

	if query.RestrictToProjects {
		if len(query.ProjectIDs) == 0 {
			q = q.Where("1 = 0")
		} else {
			q = q.Where("project_id IN ?", query.ProjectIDs)
		}
	}

	if query.SpecTaskID != "" {
		q = q.Where("config->>'spec_task_id' = ?", query.SpecTaskID)
	}

	if query.ExternalAgentID != "" {
		q = q.Where("config->>'external_agent_id' = ?", query.ExternalAgentID)
	}

	switch query.ProjectScope {
	case "none":
		q = q.Where("project_id IS NULL OR project_id = ''")
	case "project":
		q = q.Where(
			"project_id = ? AND COALESCE(config->>'spec_task_id', '') = ''",
			query.ProjectID,
		)
	default:
		if query.ProjectID != "" {
			q = q.Where("project_id = ?", query.ProjectID)
		}
	}

	// `sessions.archived` is deliberately unindexed: the default predicate matches
	// nearly every row, so the planner would never choose a plain boolean index,
	// and AutoMigrate builds indexes non-concurrently — an ACCESS EXCLUSIVE lock
	// on `sessions` for the length of the build.
	switch {
	case query.ArchivedOnly:
		q = q.Where("archived = true")
	case query.ExcludeArchived:
		q = q.Where("archived = false OR archived IS NULL")
	}

	if query.SessionRole != "" {
		q = q.Where("config->>'session_role' = ?", query.SessionRole)
	}

	if len(query.ExcludeRoles) > 0 {
		for _, role := range query.ExcludeRoles {
			q = q.Where("(config->>'session_role' IS NULL OR config->>'session_role' != ?)", role)
		}
	}

	if !query.IncludeExternalAgents {
		q = q.Where("model_name != 'external_agent'")
	}

	// Last-message order is computed in SQL before pagination. Session.Updated is
	// also changed by metadata, title, and sandbox lifecycle writes, so it is not
	// a conversation timestamp.
	if query.SortBy == "last_message" {
		const lastMessageAt = `COALESCE(
			(SELECT MAX(interactions.created)
			 FROM interactions
			 WHERE interactions.session_id = sessions.id),
			sessions.created
		)`
		q = q.
			Select("sessions.*, " + lastMessageAt + " AS last_message_at").
			Order(lastMessageAt + " DESC, sessions.created DESC, sessions.id DESC")
	} else if query.SortBy == "updated" {
		q = q.Order("updated DESC, created DESC")
	} else {
		q = q.Order("created DESC")
	}

	if query.PerPage == 0 {
		query.PerPage = -1
	}

	var offset int

	if query.Page > 0 {
		offset = (query.Page - 1) * query.PerPage
	}

	if query.Search != "" {
		q = q.Where("name LIKE ?", "%"+query.Search+"%")
	}

	totalCount := int64(0)

	err := q.Count(&totalCount).Error
	if err != nil {
		return nil, 0, err
	}

	// Execute query and return results
	var sessions []*types.Session
	err = q.Offset(offset).Limit(query.PerPage).Find(&sessions).Error
	if err != nil {
		return nil, 0, err
	}

	return sessions, totalCount, nil
}

func (s *PostgresStore) CreateSession(ctx context.Context, session types.Session) (*types.Session, error) {
	if session.ID == "" {
		session.ID = system.GenerateSessionID()
	}

	if session.Created.IsZero() {
		session.Created = time.Now()
	}

	// Truncate name to fit varchar(255) column
	if len([]rune(session.Name)) > 255 {
		session.Name = string([]rune(session.Name)[:255])
	}

	err := s.gdb.WithContext(ctx).Omit(clause.Associations).Create(&session).Error
	if err != nil {
		return nil, err
	}

	_ = s.notifySessionUpdates(ctx, StoreEventOperationCreated, &session)

	return &session, nil
}

func (s *PostgresStore) GetSession(ctx context.Context, sessionID string) (*types.Session, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("sessionID cannot be empty")
	}

	var session types.Session
	err := s.gdb.WithContext(ctx).Where("id = ?", sessionID).First(&session).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	return &session, nil
}

// GetSessionsByIDs retrieves multiple sessions by their IDs in a single query
// Used for batch operations like populating SessionUpdatedAt for task lists
func (s *PostgresStore) GetSessionsByIDs(ctx context.Context, sessionIDs []string) ([]*types.Session, error) {
	if len(sessionIDs) == 0 {
		return []*types.Session{}, nil
	}

	var sessions []*types.Session
	err := s.gdb.WithContext(ctx).Where("id IN ?", sessionIDs).Find(&sessions).Error
	if err != nil {
		return nil, err
	}

	return sessions, nil
}

// GetSessionIncludingDeleted retrieves a session including soft-deleted ones
// Used by cleanup code to get lobby credentials even after session deletion
func (s *PostgresStore) GetSessionIncludingDeleted(ctx context.Context, sessionID string) (*types.Session, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("sessionID cannot be empty")
	}

	var session types.Session
	err := s.gdb.WithContext(ctx).Unscoped().Where("id = ?", sessionID).First(&session).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	return &session, nil
}

func (s *PostgresStore) UpdateSession(ctx context.Context, session types.Session) (*types.Session, error) {
	if session.ID == "" {
		return nil, fmt.Errorf("id not specified")
	}

	// Truncate name to fit varchar(255) column
	if len([]rune(session.Name)) > 255 {
		session.Name = string([]rune(session.Name)[:255])
	}

	// Always bump the updated timestamp. The field is named "Updated" (not
	// "UpdatedAt") so GORM doesn't auto-update it. Without this, callers
	// that read-modify-write a session (e.g. StartDesktop) silently
	// preserve the old timestamp, which causes the idle checker to
	// immediately kill just-restarted sessions.
	session.Updated = time.Now()

	// Log session metadata before update
	ragResultsCount := 0
	if session.Metadata.SessionRAGResults != nil {
		ragResultsCount = len(session.Metadata.SessionRAGResults)
	}

	log.Debug().
		Str("session_id", session.ID).
		Interface("document_ids", session.Metadata.DocumentIDs).
		Str("parent_app", session.ParentApp).
		Int("rag_results_count", ragResultsCount).
		Bool("has_rag_results", session.Metadata.SessionRAGResults != nil).
		Msg("🔍 Before UpdateSession - session metadata")

	// Create a debug SQL logger to see the actual SQL query
	debugDB := s.gdb.WithContext(ctx).Debug()

	err := debugDB.Omit(clause.Associations).Save(&session).Error
	if err != nil {
		log.Error().Err(err).Str("session_id", session.ID).Msg("❌ Failed to update session")
		return nil, err
	}

	_ = s.notifySessionUpdates(ctx, StoreEventOperationUpdated, &session)

	return s.GetSession(ctx, session.ID)
}

func (s *PostgresStore) UpdateSessionMeta(ctx context.Context, data types.SessionMetaUpdate) (*types.Session, error) {
	if data.ID == "" {
		return nil, fmt.Errorf("id not specified")
	}

	// Truncate name to fit varchar(255) column
	if len([]rune(data.Name)) > 255 {
		data.Name = string([]rune(data.Name)[:255])
	}

	err := s.gdb.WithContext(ctx).Where(&types.Session{
		ID: data.ID,
	}).Updates(&types.Session{
		Name:      data.Name,
		Owner:     data.Owner,
		OwnerType: data.OwnerType,
	}).Error
	if err != nil {
		return nil, err
	}

	session, err := s.GetSession(ctx, data.ID)
	if err != nil {
		return nil, err
	}

	_ = s.notifySessionUpdates(ctx, StoreEventOperationUpdated, session)

	return session, nil
}

func (s *PostgresStore) UpdateSessionName(ctx context.Context, sessionID, name string) error {
	if sessionID == "" {
		return fmt.Errorf("id not specified")
	}

	if name == "" {
		return fmt.Errorf("name not specified")
	}

	// Cap name to 255 chars to fit varchar(255) column
	if len([]rune(name)) > 255 {
		name = string([]rune(name)[:255])
	}

	err := s.gdb.WithContext(ctx).Model(&types.Session{}).Where("id = ?", sessionID).Update("name", name).Error
	if err != nil {
		return err
	}

	return nil
}

// UpdateSessionMetadata updates only the session metadata (config column)
func (s *PostgresStore) UpdateSessionMetadata(ctx context.Context, sessionID string, metadata types.SessionMetadata) error {
	if sessionID == "" {
		return fmt.Errorf("id not specified")
	}

	// Use the column name "config" which is how Metadata is stored in the database
	err := s.gdb.WithContext(ctx).Model(&types.Session{}).Where("id = ?", sessionID).Update("config", metadata).Error
	if err != nil {
		return err
	}
	return nil
}

func (s *PostgresStore) SetSessionProviderRecovery(ctx context.Context, sessionID string, recovery *types.ProviderRecovery) error {
	if sessionID == "" {
		return fmt.Errorf("id not specified")
	}
	update := gorm.Expr("config - 'provider_recovery'")
	if recovery != nil {
		payload, err := json.Marshal(map[string]any{"provider_recovery": recovery})
		if err != nil {
			return err
		}
		update = gorm.Expr("config || ?::jsonb", string(payload))
	}
	return s.gdb.WithContext(ctx).Model(&types.Session{}).Where("id = ?", sessionID).Update("config", update).Error
}

func (s *PostgresStore) ClearSessionProviderRecovery(ctx context.Context, sessionID, promptID, interactionID string) (bool, error) {
	result := s.gdb.WithContext(ctx).Model(&types.Session{}).
		Where("id = ? AND config->'provider_recovery'->>'prompt_id' = ? AND COALESCE(config->'provider_recovery'->>'interaction_id', '') = ?", sessionID, promptID, interactionID).
		Update("config", gorm.Expr("config - 'provider_recovery'"))
	return result.RowsAffected > 0, result.Error
}

func (s *PostgresStore) RecordSessionAgentConfigApplied(ctx context.Context, sessionID string, appliedAt time.Time, handoffDelivered bool) error {
	if sessionID == "" {
		return fmt.Errorf("id not specified")
	}
	metadata := map[string]time.Time{"agent_config_applied_at": appliedAt}
	if handoffDelivered {
		metadata["agent_handoff_delivered_at"] = appliedAt
	}
	payload, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode agent config applied timestamps: %w", err)
	}
	return s.gdb.WithContext(ctx).Model(&types.Session{}).Where("id = ?", sessionID).
		Update("config", gorm.Expr("config || ?::jsonb", string(payload))).Error
}

func (s *PostgresStore) ClaimSessionAutoRestart(ctx context.Context, sessionID string, restartedAt, before time.Time) (bool, error) {
	if sessionID == "" {
		return false, fmt.Errorf("id not specified")
	}

	metadata, err := json.Marshal(map[string]time.Time{"last_auto_restart_at": restartedAt})
	if err != nil {
		return false, fmt.Errorf("encode restart time: %w", err)
	}
	result := s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("id = ? AND (config->>'last_auto_restart_at' IS NULL OR (config->>'last_auto_restart_at')::timestamptz < ?)", sessionID, before).
		Update("config", gorm.Expr("config || ?::jsonb", string(metadata)))
	if result.Error != nil {
		return false, fmt.Errorf("claim session auto-restart: %w", result.Error)
	}
	return result.RowsAffected == 1, nil
}

func (s *PostgresStore) SetSessionBotInstanceProfile(ctx context.Context, sessionID string, profile types.BotInstanceProfile) error {
	if sessionID == "" {
		return errors.New("session_id is required")
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		return fmt.Errorf("encode instance profile: %w", err)
	}
	// Targeted JSONB merge (not a full-row save): an instance mid-boot has its
	// external_agent_status and zed_thread_id written concurrently.
	result := s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("id = ?", sessionID).
		Update("config", gorm.Expr(`config || jsonb_build_object('bot_instance', ?::jsonb)`, string(encoded)))
	if result.Error != nil {
		return fmt.Errorf("set instance profile: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchSession updates only the Updated timestamp on a session.
func (s *PostgresStore) TouchSession(ctx context.Context, sessionID string) error {
	return s.gdb.WithContext(ctx).Model(&types.Session{}).Where("id = ?", sessionID).Update("updated", time.Now()).Error
}

func (s *PostgresStore) DeleteSession(ctx context.Context, sessionID string) (*types.Session, error) {
	existing, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}

	err = s.gdb.WithContext(ctx).Delete(&types.Session{
		ID: sessionID,
	}).Error
	if err != nil {
		return nil, err
	}

	_ = s.notifySessionUpdates(ctx, StoreEventOperationDeleted, existing)

	return existing, nil
}

// GetProjectExploratorySession gets the active exploratory session for a project
// Returns the session if found and active, nil if not found or inactive
//
// Hot path: the org-bot transcript Mirror calls this every 5s per tracked
// worker. The config->>'project_id' / config->>'session_role' expressions are
// backed by idx_sessions_config_project_id_session_role (created in
// runMigrations — GORM tags cannot express this index, and dropping it turns
// every call into a full parallel seq scan of sessions).
func (s *PostgresStore) GetProjectExploratorySession(ctx context.Context, projectID string) (*types.Session, error) {
	var session types.Session

	// Query for sessions with matching project_id in config (metadata) and role=exploratory
	// Note: column is named 'config' for backward compatibility but contains SessionMetadata
	err := s.gdb.WithContext(ctx).
		Where("config->>'project_id' = ?", projectID).
		Where("config->>'session_role' = ?", types.SessionRoleExploratory).
		Order("created DESC").
		First(&session).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil // No exploratory session found (not an error)
		}
		return nil, err
	}

	return &session, nil
}

// ClearStaleStartingSessions marks sessions stuck in "starting" or "restarting"
// state since before the given time as "stopped" and clears status_message.
// The leader calls it with its own start time: a start begun before that was
// orchestrated by a process that is gone (MarkSessionStartingIfIdle and
// MarkSessionRestarting set updated), and a restart
// interrupted mid-teardown would otherwise pin the session on a spinner forever
// (nothing else clears "restarting"). "stopped", not "": a session with no
// lifecycle state reads as one whose first launch has not begun yet. Discovery
// upgrades the row to "running" if the container did come up.
func (s *PostgresStore) ClearStaleStartingSessions(ctx context.Context, before time.Time) (int64, error) {
	result := s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("config->>'external_agent_status' IN ?", []string{"starting", "restarting"}).
		Where("updated < ?", before).
		Updates(map[string]interface{}{
			"config": gorm.Expr(`config || '{"external_agent_status":"stopped","status_message":""}'::jsonb`),
		})
	return result.RowsAffected, result.Error
}

// MarkSessionStartingIfIdle atomically flips external_agent_status to "starting"
// and status_message to "Starting Desktop..." for the named session, but ONLY
// if the current external_agent_status is none of "starting", "restarting" or
// "running" — all three already mean a boot is in flight or the desktop is up.
// Targeted JSONB merge — does NOT use GORM Save, so it can't race with the
// streaming path's full-row writes (see auto_wake_stuck_interactions.go header
// at lines 75-86 for the original incident this pattern guards against).
//
// Returns true when the row was updated. False (with err=nil) means the row
// already showed a boot-in-flight or running status — caller can log a no-op
// and move on.
//
// Used by syncPromptHistory to close the cache-vs-backend race that causes
// the "Starting Desktop..." spinner to flicker off when chatting to an idle
// spec-task session: by marking the row synchronously before firing the
// async wake goroutine, the frontend's first refetch sees "starting" and
// agrees with the optimistic React Query cache write. See spec
// design/tasks/002047_yet-again-sending-a/design.md.
func (s *PostgresStore) MarkSessionStartingIfIdle(ctx context.Context, sessionID string) (bool, error) {
	if sessionID == "" {
		return false, errors.New("session_id is required")
	}
	result := s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("id = ?", sessionID).
		Where("COALESCE(config->>'external_agent_status', '') NOT IN ('starting', 'restarting', 'running')").
		Updates(map[string]interface{}{
			"config":  gorm.Expr(`config || '{"external_agent_status":"starting","status_message":"Starting Desktop..."}'::jsonb`),
			"updated": gorm.Expr("NOW()"),
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// MarkSessionRestarting flips external_agent_status to "restarting" and
// status_message to "Restarting desktop..." for the named session, regardless
// of the current status — a restart is clicked precisely because the desktop is
// running, so the MarkSessionStartingIfIdle guard would be wrong here.
//
// The marker is written BEFORE StopDesktop tears the container down, and
// StopDesktop deliberately preserves it, so the whole teardown+boot window
// reads as "a boot is in flight" rather than "stopped". Without it the session
// briefly has no status while the container name is still set, and the live
// executor probe in getSession downgrades it to "stopped" — which is what made
// the UI offer a "Start sandbox" button mid-restart.
//
// Targeted JSONB merge (not GORM Save) for the same race reasons as
// MarkSessionStartingIfIdle.
func (s *PostgresStore) MarkSessionRestarting(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("session_id is required")
	}
	return s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("id = ?", sessionID).
		Updates(map[string]interface{}{
			"config":  gorm.Expr(`config || '{"external_agent_status":"restarting","status_message":"Restarting desktop..."}'::jsonb`),
			"updated": gorm.Expr("NOW()"),
		}).Error
}

// ClearSessionStartingStatus moves external_agent_status from "starting" or
// "restarting" to "stopped" (and clears status_message), but ONLY if a boot is
// actually marked in flight. Used by the auto-wake worker after retry
// exhaustion, and by the restart handler on its error paths, so the frontend
// spinner returns to "Desktop Paused" with a Start button instead of sitting on
// "Starting Desktop..." forever. Targeted JSONB merge for the same race reasons
// as MarkSessionStartingIfIdle.
func (s *PostgresStore) ClearSessionStartingStatus(ctx context.Context, sessionID string) (bool, error) {
	if sessionID == "" {
		return false, errors.New("session_id is required")
	}
	result := s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("id = ?", sessionID).
		Where("config->>'external_agent_status' IN ?", []string{"starting", "restarting"}).
		Updates(map[string]interface{}{
			"config": gorm.Expr(`config || '{"external_agent_status":"stopped","status_message":""}'::jsonb`),
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// ListSessionsBySandbox returns all sessions associated with a specific sandbox
// Used to clean up session metadata when a sandbox disconnects
func (s *PostgresStore) ListSessionsBySandbox(ctx context.Context, sandboxID string) ([]*types.Session, error) {
	var sessions []*types.Session

	err := s.gdb.WithContext(ctx).
		Where("sandbox_id = ?", sandboxID).
		Find(&sessions).Error

	if err != nil {
		return nil, err
	}

	return sessions, nil
}

// ListSessionsByOwner returns every live session owned by this user, regardless
// of org membership, owner_type, or model_name. Used by user-scoped fan-out
// (e.g. the color-scheme push), where ListSessions's default filters would
// silently exclude spec-task sessions (model_name=external_agent,
// organization_id set).
func (s *PostgresStore) ListSessionsByOwner(ctx context.Context, ownerID string) ([]*types.Session, error) {
	var sessions []*types.Session
	err := s.gdb.WithContext(ctx).
		Where("owner = ?", ownerID).
		Find(&sessions).Error
	if err != nil {
		return nil, err
	}
	return sessions, nil
}

// ListIdleDesktops returns one representative session per desktop (identified by
// external_agent_id) where no interaction has been created or updated since
// idleSince. For desktops with no interactions at all, the session's own
// updated timestamp is used as the activity marker. Golden build sessions never
// have interactions but are working, not idle; they are bounded by the golden
// build timeout instead, so they are never returned. Nor are desktops pinned
// with Keep Alive: a spec task's, or an org bot's (org_bots.keep_alive).
func (s *PostgresStore) ListIdleDesktops(ctx context.Context, idleSince time.Time) ([]*types.Session, error) {
	// CTE computes the last activity time per desktop, then the outer query
	// selects one session per desktop that is past the idle threshold.
	query := `
WITH desktop_last_activity AS (
    SELECT
        s.config->>'dev_container_id' AS container_id,
        GREATEST(COALESCE(MAX(i.updated), '1970-01-01'::timestamptz), MAX(s.updated)) AS last_activity
    FROM sessions s
    LEFT JOIN interactions i ON i.session_id = s.id
    WHERE s.deleted_at IS NULL
      AND s.config->>'external_agent_status' = 'running'
      AND s.config->>'dev_container_id' IS NOT NULL
      AND s.config->>'dev_container_id' != ''
      AND COALESCE((s.config->>'golden_build')::boolean, false) = false
      AND NOT EXISTS (
          SELECT 1 FROM spec_tasks st
          WHERE st.planning_session_id = s.id
            AND st.keep_alive = true
      )
      AND NOT EXISTS (
          SELECT 1 FROM org_bots b
          WHERE b.id = s.config->>'org_worker_id'
            AND b.org_id = s.organization_id
            AND b.keep_alive = true
      )
    GROUP BY s.config->>'dev_container_id'
)
SELECT DISTINCT ON (s.config->>'dev_container_id') s.*
FROM sessions s
JOIN desktop_last_activity da ON da.container_id = s.config->>'dev_container_id'
WHERE s.deleted_at IS NULL
  AND da.last_activity < ?
ORDER BY s.config->>'dev_container_id', s.created ASC`

	var sessions []*types.Session
	err := s.gdb.WithContext(ctx).Raw(query, idleSince).Scan(&sessions).Error
	if err != nil {
		return nil, err
	}
	return sessions, nil
}

// ListExternalAgentSessionIDs returns the IDs of external-agent (hydra) sessions
// that should be considered LIVE for the purposes of the orphan-resource reaper.
//
// A session is live if it is a desktop session outside a deleted project and
// ANY of:
//   - its external_agent_status is "running" (a desktop container is up), OR
//   - it was updated at or after cutoff (recent activity — covers sessions
//     mid-startup or recently stopped whose container row hasn't settled), OR
//   - it backs a spec-task marked keep_alive = true (never auto-reap).
//
// Only the live set is returned. The reaper subtracts this from what's on disk,
// so anything omitted here becomes a reap candidate (still subject to hydra's
// grace period). Note: the sessions table uses the column `updated` (NOT
// updated_at).
func (s *PostgresStore) ListExternalAgentSessionIDs(ctx context.Context, cutoff time.Time) ([]string, error) {
	var ids []string
	err := s.desktopSessions(ctx).
		Where(s.gdb.
			Where("config->>'external_agent_status' = ?", "running").
			Or("updated >= ?", cutoff).
			Or(`EXISTS (
				SELECT 1 FROM spec_tasks st
				WHERE st.planning_session_id = sessions.id
				  AND st.keep_alive = true
			)`)).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list external agent session ids: %w", err)
	}
	return ids, nil
}

// ListActiveDesktopSessionIDs returns the IDs of desktop sessions whose
// desktop is up or being (re)started right now — external_agent_status
// "running", "starting" or "restarting" — outside a deleted project.
//
// Unlike ListExternalAgentSessionIDs it has no recency window: a desktop that
// stopped a minute ago is not active. The orphan reaper uses it to decide
// whether a finished task's workspace is still somebody's cwd; padding that
// with recency would add a second grace period on top of hydra's own.
func (s *PostgresStore) ListActiveDesktopSessionIDs(ctx context.Context) ([]string, error) {
	var ids []string
	err := s.desktopSessions(ctx).
		Where("config->>'external_agent_status' IN ?", []string{"running", "starting", "restarting"}).
		Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list active desktop session ids: %w", err)
	}
	return ids, nil
}

// desktopSessions scopes a query to the desktop sessions the orphan reaper
// reasons about.
func (s *PostgresStore) desktopSessions(ctx context.Context) *gorm.DB {
	return s.gdb.WithContext(ctx).
		Model(&types.Session{}).
		Where("deleted_at IS NULL").
		// Desktop sessions: spec-task sessions carry model_name external_agent;
		// org bot and exploratory sessions carry their real model name.
		Where("(model_name = ? OR config->>'agent_type' = ?)", "external_agent", "zed_external").
		// A deleted project's desktops are gone; its leftovers are orphans.
		Where("NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = sessions.project_id AND p.deleted_at IS NOT NULL)")
}

func (s *PostgresStore) notifySessionUpdates(ctx context.Context, operation StoreEventOperation, session *types.Session) error {
	return s.publishStoreEvent(ctx, operation, session)
}

// backfillSessionAgentConnections records the agent connection on child
// sessions whose thread was bound before connections were recorded, so thread
// lookups that only accept sessions recorded on the reporting connection still
// find them after an upgrade.
//
// The connection is taken only from the session's own parent_session (child
// sessions created for agent-opened threads carry their connection's session
// there), and only when that parent belongs to the same spec task. A task's
// current planning session is NOT used: forks, backlog resets and launch
// retries replace it, so an older top-level session (possibly another user's)
// would be recorded on a newer lane's connection. Top-level sessions are never
// touched. Idempotent: it only fills an empty external_agent_id.
func (s *PostgresStore) backfillSessionAgentConnections(ctx context.Context) error {
	if !s.gdb.Migrator().HasTable(&types.Session{}) {
		return nil
	}
	// Sessions s missing the link to their parent agent session p.
	const unlinked = `FROM sessions s JOIN sessions p ON p.id = s.parent_session
		WHERE COALESCE(s.parent_session, '') <> ''
		  AND p.id <> s.id
		  AND COALESCE(s.config->>'spec_task_id', '') <> ''
		  AND p.config->>'spec_task_id' = s.config->>'spec_task_id'
		  AND COALESCE(s.config->>'zed_thread_id', '') <> ''
		  AND COALESCE(s.config->>'external_agent_id', '') = ''
		  AND s.deleted_at IS NULL`
	found, err := s.exists(ctx, "SELECT 1 "+unlinked)
	if err != nil {
		return fmt.Errorf("probe sessions.config.external_agent_id backfill: %w", err)
	}
	if !found {
		return nil
	}
	err = s.execBatches(ctx, fmt.Sprintf(`
		UPDATE sessions
		SET config = jsonb_set(sessions.config::jsonb, '{external_agent_id}', to_jsonb(p.id))
		FROM sessions p
		WHERE p.id = sessions.parent_session
		  AND sessions.id IN (SELECT s.id %s LIMIT %d)`, unlinked, backfillBatchSize))
	if err != nil {
		return fmt.Errorf("backfill sessions.config.external_agent_id: %w", err)
	}
	return nil
}
