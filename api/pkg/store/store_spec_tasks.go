package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// specTaskPRMatchJSON is the containment probe marshaled for the PRMatch
// filter's @> query. Field tags must match the RepoPR JSON keys persisted by
// the gorm json serializer.
type specTaskPRMatchJSON struct {
	RepositoryID string `json:"repository_id"`
	PRNumber     int    `json:"pr_number"`
}

// CreateSpecTask creates a new spec-driven task
func (s *PostgresStore) CreateSpecTask(ctx context.Context, task *types.SpecTask) error {
	if task.ID == "" {
		return fmt.Errorf("task ID is required")
	}

	if task.ProjectID == "" {
		return fmt.Errorf("project ID is required")
	}

	// Set StatusUpdatedAt to CreatedAt so new tasks appear at top of their column in Kanban
	if task.StatusUpdatedAt == nil {
		now := time.Now()
		task.StatusUpdatedAt = &now
	}

	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Omit("DependsOn").Create(task)
		if result.Error != nil {
			return result.Error
		}

		if err := syncSpecTaskDependsOn(ctx, tx, task); err != nil {
			return err
		}
		if task.Status == types.TaskStatusPreparing {
			return nil
		}

		return enqueueWebhookEventTx(tx, types.WebhookEventSpecTaskCreated, task.OrganizationID, task.ProjectID, types.SpecTaskWebhookData{
			SpecTaskID:      task.ID,
			ProjectID:       task.ProjectID,
			OrganizationID:  task.OrganizationID,
			Status:          task.Status,
			StatusUpdatedAt: task.StatusUpdatedAt,
		})
	})
	if err != nil {
		return fmt.Errorf("failed to create spec task: %w", err)
	}

	log.Info().
		Str("task_id", task.ID).
		Str("project_id", task.ProjectID).
		Str("status", task.Status.String()).
		Msg("Created spec task")

	if task.Status != types.TaskStatusPreparing {
		_ = s.notifyTaskUpdates(ctx, StoreEventOperationCreated, task)
	}

	return nil
}

func (s *PostgresStore) GetSpecTasksCount(ctx context.Context, query *GetSpecTasksCountQuery) (int64, error) {
	if query.UserID == "" && query.OrganizationID == "" {
		return 0, fmt.Errorf("user ID or organization ID is required")
	}

	q := s.gdb.WithContext(ctx).Model(&types.SpecTask{})

	if query.OrganizationID != "" {
		q = q.Where("organization_id = ?", query.OrganizationID)
	} else {
		q = q.Where("user_id = ?", query.UserID)
	}

	if !query.IncludeArchived {
		q = q.Where("archived = ?", false)
	}

	if !query.IncludeDone {
		q = q.Where("status != ?", types.TaskStatusDone)
	}

	var count int64

	err := q.Count(&count).Error
	if err != nil {
		return 0, fmt.Errorf("error getting spec tasks count: %w", err)
	}
	return count, nil
}

// GetSpecTask retrieves a spec-driven task by ID
func (s *PostgresStore) GetSpecTask(ctx context.Context, id string) (*types.SpecTask, error) {
	if id == "" {
		return nil, fmt.Errorf("task ID is required")
	}

	task := &types.SpecTask{}

	err := s.gdb.WithContext(ctx).Preload("DependsOn").Where("id = ?", id).First(&task).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("spec task not found: %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("failed to get spec task: %w", err)
	}

	return task, nil
}

// UpdateSpecTask updates an existing spec-driven task
func (s *PostgresStore) UpdateSpecTask(ctx context.Context, task *types.SpecTask) error {
	if task.ID == "" {
		return fmt.Errorf("task ID is required")
	}

	task.UpdatedAt = time.Now()

	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var previous struct {
			Status types.SpecTaskStatus
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Model(&types.SpecTask{}).
			Select("status").Where("id = ?", task.ID).Take(&previous).Error; err != nil {
			return err
		}
		// ConfineAgentKey is fixed at creation: the keys minted for the
		// task's sessions carry it, so no update may change it.
		result := tx.Omit("DependsOn", "ConfineAgentKey").Save(task)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return fmt.Errorf("spec task not found: %s", task.ID)
		}

		if err := syncSpecTaskDependsOn(ctx, tx, task); err != nil {
			return err
		}

		if previous.Status == task.Status {
			return nil
		}
		return enqueueWebhookEventTx(tx, types.WebhookEventSpecTaskStatusChanged, task.OrganizationID, task.ProjectID, types.SpecTaskWebhookData{
			SpecTaskID:      task.ID,
			ProjectID:       task.ProjectID,
			OrganizationID:  task.OrganizationID,
			Status:          task.Status,
			PreviousStatus:  previous.Status,
			StatusUpdatedAt: task.StatusUpdatedAt,
		})
	})
	if err != nil {
		return fmt.Errorf("failed to update spec task: %w", err)
	}

	log.Info().
		Str("task_id", task.ID).
		Str("status", task.Status.String()).
		Str("planning_session_id", task.PlanningSessionID).
		Msg("Updated spec task")

	_ = s.notifyTaskUpdates(ctx, StoreEventOperationUpdated, task)

	return nil
}

// UpdateSpecTaskFields updates only the named columns. Callers holding a stale
// task snapshot must use this instead of Save so concurrent workflow
// transitions cannot be reverted.
func (s *PostgresStore) UpdateSpecTaskFields(ctx context.Context, taskID string, updates map[string]any) error {
	if taskID == "" {
		return fmt.Errorf("task ID is required")
	}
	if len(updates) == 0 {
		return nil
	}
	updates["updated_at"] = time.Now()
	result := s.gdb.WithContext(ctx).
		Model(&types.SpecTask{}).
		Where("id = ?", taskID).
		Updates(updates)
	if result.Error != nil {
		return fmt.Errorf("failed to update spec task fields: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("spec task not found: %s", taskID)
	}
	updated, err := s.GetSpecTask(ctx, taskID)
	if err == nil {
		_ = s.notifyTaskUpdates(ctx, StoreEventOperationUpdated, updated)
	}
	return nil
}

// RecordSpecTaskApprovalRetry deliberately skips task notifications: publishing
// the metadata write would make the approval subscription retry in a tight loop.
func (s *PostgresStore) RecordSpecTaskApprovalRetry(ctx context.Context, taskID, message string) error {
	if taskID == "" || message == "" {
		return fmt.Errorf("task ID and retry message are required")
	}
	return s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task types.SpecTask
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "status", "metadata").
			Where("id = ? AND status IN ?", taskID, []types.SpecTaskStatus{
				types.TaskStatusSpecApproved,
				types.TaskStatusImplementationQueued,
			}).Take(&task).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		metadata := make(map[string]interface{}, len(task.Metadata)+2)
		for key, value := range task.Metadata {
			metadata[key] = value
		}
		metadata["error"] = message
		metadata["error_timestamp"] = time.Now().Format(time.RFC3339)
		return tx.Model(&types.SpecTask{}).
			Where("id = ? AND status = ?", task.ID, task.Status).
			Select("metadata").
			Updates(&types.SpecTask{Metadata: metadata}).Error
	})
}

// TransitionSpecTaskStatus atomically updates a spec task's status, but only if its
// current status is in fromStatuses. Returns true if the row was updated (this caller
// won the race), false if no row matched (another caller already transitioned).
//
// This collapses the read-check-write pattern (GetSpecTask → check status →
// UpdateSpecTask) into a single SQL statement, eliminating the TOCTOU race window.
// extraFields lets callers set additional columns in the same UPDATE; status,
// status_updated_at, and updated_at are always set.
func (s *PostgresStore) TransitionSpecTaskStatus(
	ctx context.Context,
	taskID string,
	fromStatuses []types.SpecTaskStatus,
	newStatus types.SpecTaskStatus,
	extraFields map[string]any,
) (bool, error) {
	return s.transitionSpecTaskStatus(ctx, taskID, fromStatuses, newStatus, extraFields, nil)
}

// sandboxCapacityAdmissionLockKey is the Postgres advisory-lock key that
// serializes capacity-checked spec-task promotions across API replicas.
const sandboxCapacityAdmissionLockKey int64 = 0x48656c6978534341 // "HelixSCA"

// TransitionSpecTaskStatusWithinCapacity is TransitionSpecTaskStatus with an
// admission check that is atomic across API replicas. Inside the claim's
// transaction it takes a cluster-wide advisory lock, counts the tasks already
// moved into newStatus since settleSince (claims whose sandboxes may not yet
// show up in Runner heartbeats), and only claims when that count is below
// budget (the free sandbox slots the caller measured from heartbeats).
// Concurrent replicas therefore serialize on the lock and each sees the
// previous one's claim, so they cannot both take the last free slot.
//
// Returns claimed=true when this caller moved the task, capacityFull=true when
// it was refused because the budget is used up.
func (s *PostgresStore) TransitionSpecTaskStatusWithinCapacity(
	ctx context.Context,
	taskID string,
	fromStatuses []types.SpecTaskStatus,
	newStatus types.SpecTaskStatus,
	settleSince time.Time,
	budget int,
) (claimed bool, capacityFull bool, err error) {
	full := false
	claimed, err = s.transitionSpecTaskStatus(ctx, taskID, fromStatuses, newStatus, nil, func(tx *gorm.DB) (bool, error) {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", sandboxCapacityAdmissionLockKey).Error; err != nil {
			return false, fmt.Errorf("acquire sandbox admission lock: %w", err)
		}
		var recent int64
		if err := tx.Model(&types.SpecTask{}).
			Where("status = ? AND status_updated_at > ? AND archived = ?", newStatus, settleSince, false).
			Count(&recent).Error; err != nil {
			return false, fmt.Errorf("count recent sandbox admissions: %w", err)
		}
		if recent >= int64(budget) {
			full = true
			return false, nil
		}
		return true, nil
	})
	return claimed, full, err
}

// transitionSpecTaskStatus performs the conditional status transition. When
// admit is non-nil it runs first inside the same transaction; returning false
// aborts the transition without error.
func (s *PostgresStore) transitionSpecTaskStatus(
	ctx context.Context,
	taskID string,
	fromStatuses []types.SpecTaskStatus,
	newStatus types.SpecTaskStatus,
	extraFields map[string]any,
	admit func(tx *gorm.DB) (bool, error),
) (bool, error) {
	if taskID == "" {
		return false, fmt.Errorf("task ID is required")
	}
	if len(fromStatuses) == 0 {
		return false, fmt.Errorf("at least one from-status is required")
	}

	now := time.Now()
	updates := map[string]any{
		"status":            newStatus,
		"status_updated_at": now,
		"updated_at":        now,
	}
	for k, v := range extraFields {
		updates[k] = v
	}

	fromStrs := make([]string, len(fromStatuses))
	for i, st := range fromStatuses {
		fromStrs[i] = string(st)
	}

	var updated types.SpecTask
	transitioned := false
	published := false
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if admit != nil {
			ok, err := admit(tx)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
		var previous struct {
			Status types.SpecTaskStatus
		}
		lockQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Model(&types.SpecTask{}).
			Select("status").
			Where("id = ? AND status IN ?", taskID, fromStrs)
		if newStatus == types.TaskStatusImplementationQueued {
			lockQuery = lockQuery.Where("archived = ?", false)
		}
		err := lockQuery.Take(&previous).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}

		updateQuery := tx.Model(&types.SpecTask{}).Where("id = ? AND status = ?", taskID, previous.Status)
		if newStatus == types.TaskStatusImplementationQueued {
			updateQuery = updateQuery.Where("archived = ?", false)
		}
		result := updateQuery.Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return nil
		}
		if err := tx.Where("id = ?", taskID).Take(&updated).Error; err != nil {
			return err
		}

		if previous.Status == types.TaskStatusPreparing {
			if err := enqueueWebhookEventTx(tx, types.WebhookEventSpecTaskCreated, updated.OrganizationID, updated.ProjectID, types.SpecTaskWebhookData{
				SpecTaskID:      updated.ID,
				ProjectID:       updated.ProjectID,
				OrganizationID:  updated.OrganizationID,
				Status:          updated.Status,
				StatusUpdatedAt: updated.StatusUpdatedAt,
			}); err != nil {
				return err
			}
			published = true
		}

		transitioned = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("failed to transition spec task status: %w", err)
	}
	if !transitioned {
		return false, nil
	}

	log.Info().
		Str("task_id", taskID).
		Str("new_status", string(newStatus)).
		Msg("Atomically transitioned spec task status")

	operation := StoreEventOperationUpdated
	if published {
		operation = StoreEventOperationCreated
	}
	_ = s.notifyTaskUpdates(ctx, operation, &updated)
	return true, nil
}

// SetPlanningSessionIDIfEmpty atomically writes planning_session_id only when the
// existing column is empty (NULL or ”). Returns true if this caller claimed the
// slot, false if another caller had already populated it.
//
// This is the single source of truth for "who owns the planning session?" — every
// caller in StartSpecGeneration must use it instead of the read-check-write pattern
// at line 414-423 of spec_driven_task_service.go (which lets two concurrent goroutines
// each see an empty value and each go on to create a session and spawn a dev
// container against the shared workspace, corrupting the git clone).
func (s *PostgresStore) SetPlanningSessionIDIfEmpty(ctx context.Context, taskID string, sessionID string) (bool, error) {
	if taskID == "" {
		return false, fmt.Errorf("task ID is required")
	}
	if sessionID == "" {
		return false, fmt.Errorf("session ID is required")
	}

	now := time.Now()
	result := s.gdb.WithContext(ctx).
		Model(&types.SpecTask{}).
		Where("id = ? AND (planning_session_id IS NULL OR planning_session_id = '')", taskID).
		Updates(map[string]any{
			"planning_session_id": sessionID,
			"updated_at":          now,
		})

	if result.Error != nil {
		return false, fmt.Errorf("failed to claim planning_session_id: %w", result.Error)
	}
	return result.RowsAffected > 0, nil
}

func syncSpecTaskDependsOn(ctx context.Context, tx *gorm.DB, task *types.SpecTask) error {
	if task.DependsOn == nil {
		return nil
	}

	dependencyIDs := extractSpecTaskDependencyIDs(task.DependsOn)
	for _, dependencyID := range dependencyIDs {
		if dependencyID == task.ID {
			return fmt.Errorf("task cannot depend on itself")
		}
	}

	if len(dependencyIDs) == 0 {
		if err := tx.WithContext(ctx).Model(task).Association("DependsOn").Clear(); err != nil {
			return fmt.Errorf("failed to clear spec task dependencies: %w", err)
		}
		return nil
	}

	var dependencies []types.SpecTask
	err := tx.WithContext(ctx).Where("id IN ?", dependencyIDs).Find(&dependencies).Error
	if err != nil {
		return fmt.Errorf("failed to load spec task dependencies: %w", err)
	}
	if len(dependencies) != len(dependencyIDs) {
		return fmt.Errorf("depends on task not found")
	}

	for _, dependency := range dependencies {
		if dependency.ProjectID != task.ProjectID {
			return fmt.Errorf("depends on task must be in same project")
		}
	}

	if err := validateSpecTaskDependencyGraph(ctx, tx, task.ProjectID, task.ID, dependencyIDs); err != nil {
		return err
	}

	args := make([]interface{}, 0, len(dependencies))
	for i := range dependencies {
		args = append(args, &dependencies[i])
	}

	if err := tx.WithContext(ctx).Model(task).Association("DependsOn").Replace(args...); err != nil {
		return fmt.Errorf("failed to sync spec task dependencies: %w", err)
	}

	return nil
}

type specTaskDependencyEdge struct {
	SpecTaskID  string
	DependsOnID string
}

func validateSpecTaskDependencyGraph(ctx context.Context, tx *gorm.DB, projectID, taskID string, dependencyIDs []string) error {
	var edges []specTaskDependencyEdge
	if err := tx.WithContext(ctx).Raw(`
		SELECT std.spec_task_id, std.depends_on_id
		FROM spec_task_dependencies std
		JOIN spec_tasks owner ON owner.id = std.spec_task_id
		JOIN spec_tasks dependency ON dependency.id = std.depends_on_id
		WHERE owner.project_id = ? AND dependency.project_id = ?
	`, projectID, projectID).Scan(&edges).Error; err != nil {
		return fmt.Errorf("failed to load spec task dependency graph: %w", err)
	}

	graph := make(map[string][]string, len(edges)+1)
	for _, edge := range edges {
		graph[edge.SpecTaskID] = append(graph[edge.SpecTaskID], edge.DependsOnID)
	}
	graph[taskID] = dependencyIDs

	for _, dependencyID := range dependencyIDs {
		if hasSpecTaskDependencyPath(graph, dependencyID, taskID) {
			return fmt.Errorf("circular dependency detected")
		}
	}

	return nil
}

func hasSpecTaskDependencyPath(graph map[string][]string, fromID, toID string) bool {
	if fromID == toID {
		return true
	}

	visited := map[string]struct{}{fromID: {}}
	stack := append([]string(nil), graph[fromID]...)

	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if current == toID {
			return true
		}
		if _, ok := visited[current]; ok {
			continue
		}
		visited[current] = struct{}{}
		stack = append(stack, graph[current]...)
	}

	return false
}

func extractSpecTaskDependencyIDs(dependsOn []types.SpecTask) []string {
	if len(dependsOn) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(dependsOn))
	dependencyIDs := make([]string, 0, len(dependsOn))
	for _, dependency := range dependsOn {
		if dependency.ID == "" {
			continue
		}
		if _, exists := seen[dependency.ID]; exists {
			continue
		}
		seen[dependency.ID] = struct{}{}
		dependencyIDs = append(dependencyIDs, dependency.ID)
	}

	return dependencyIDs
}

func (s *PostgresStore) DeleteSpecTask(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("task ID is required")
	}

	task, err := s.GetSpecTask(ctx, id)
	if err != nil {
		return err
	}

	err = s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Some installations still have legacy NO ACTION constraints alongside
		// the newer cascade constraints. Delete thread/session tracking explicitly
		// so tasks remain deletable after an ACP thread handoff.
		for _, child := range []any{
			&types.SpecTaskZedThread{},
			&types.SpecTaskImplementationTask{},
			&types.SpecTaskWorkSession{},
			&types.SpecTaskPRProposal{},
		} {
			if deleteErr := tx.Where("spec_task_id = ?", id).Delete(child).Error; deleteErr != nil {
				return deleteErr
			}
		}
		if deleteErr := tx.Exec(
			"DELETE FROM spec_task_dependencies WHERE spec_task_id = ? OR depends_on_id = ?", id, id,
		).Error; deleteErr != nil {
			return deleteErr
		}

		result := tx.Delete(&types.SpecTask{}, "id = ?", id)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return fmt.Errorf("spec task not found: %s", id)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to delete spec task: %w", err)
	}

	log.Info().
		Str("task_id", id).
		Msg("Deleted spec task")

	_ = s.notifyTaskUpdates(ctx, StoreEventOperationDeleted, task)

	return nil
}

// ListSpecTasks retrieves spec-driven tasks with optional filtering
func (s *PostgresStore) ListSpecTasks(ctx context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error) {
	var tasks []*types.SpecTask

	db := s.gdb.WithContext(ctx)

	// Apply filters using GORM query builder

	if filters.WithDependsOn {
		db = db.Preload("DependsOn")
	}
	if filters.ID != "" {
		db = db.Where("id = ?", filters.ID)
	}
	if filters.ProjectID != "" {
		db = db.Where("project_id = ?", filters.ProjectID)
	}
	if filters.FilterProjectIDs {
		if len(filters.ProjectIDs) == 0 {
			db = db.Where("1 = 0")
		} else {
			db = db.Where("project_id IN ?", filters.ProjectIDs)
		}
	}
	if filters.Status != "" {
		db = db.Where("status = ?", filters.Status)
	}
	if len(filters.ExcludeStatuses) > 0 {
		db = db.Where("status NOT IN ?", filters.ExcludeStatuses)
	}
	if filters.UserID != "" {
		db = db.Where("created_by = ?", filters.UserID)
	}
	if filters.CreatedByOrgBot != "" {
		db = db.Where("created_by_org_agent = ?", filters.CreatedByOrgBot)
	}
	if filters.FilterParticipants {
		if len(filters.ParticipantIDs) == 0 {
			db = db.Where("1 = 0")
		} else {
			db = db.Where("assignee_id IN ?", filters.ParticipantIDs)
		}
	}
	if filters.Type != "" {
		db = db.Where("type = ?", filters.Type)
	}
	if filters.Priority != "" {
		db = db.Where("priority = ?", filters.Priority)
	}
	// Archive filtering logic
	if filters.ArchivedOnly {
		db = db.Where("archived = ?", true)
	} else if !filters.IncludeArchived {
		db = db.Where("archived = ? OR archived IS NULL", false)
	}
	if filters.ExcludeDeletedProjects {
		db = db.Where("NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = spec_tasks.project_id AND p.deleted_at IS NOT NULL)")
	}
	// DesignDocPath filter - used for matching pushed design doc directories to tasks
	if filters.DesignDocPath != "" {
		db = db.Where("design_doc_path = ?", filters.DesignDocPath)
	}
	// BranchName filter - used for uniqueness check across projects
	if filters.BranchName != "" {
		db = db.Where("branch_name = ?", filters.BranchName)
	}
	// PlanningSessionID filter - reverse lookup from session to spec task
	if filters.PlanningSessionID != "" {
		db = db.Where("planning_session_id = ?", filters.PlanningSessionID)
	}
	// Labels filter - tasks must have ALL specified labels (AND semantics via JSONB containment)
	for _, label := range filters.Labels {
		labelJSON := `["` + label + `"]`
		db = db.Where("labels @> ?::jsonb", labelJSON)
	}
	// PRMatch filter - tasks tracking this repo + PR (GitHub webhook correlation
	// via JSONB containment against the RepoPullRequests array; the repository
	// row's org ownership is the tenant boundary)
	if filters.PRMatch != nil {
		// json.Marshal, not fmt.Sprintf: the id is arbitrary row data and %q
		// produces Go-quoted, not JSON-escaped, strings (control characters
		// would break the ::jsonb cast and 500 the query).
		// The probe is a one-element array: RepoPullRequests is a JSONB
		// array, and an array only contains an object nested in an array.
		matchJSON, err := json.Marshal([]specTaskPRMatchJSON{{
			RepositoryID: filters.PRMatch.RepositoryID,
			PRNumber:     filters.PRMatch.PRNumber,
		}})
		if err != nil {
			return nil, fmt.Errorf("marshal PR match filter: %w", err)
		}
		db = db.Where("repo_pull_requests @> ?::jsonb", string(matchJSON))
	}

	if filters.Limit > 0 {
		db = db.Limit(filters.Limit)
	}
	if filters.Offset > 0 {
		db = db.Offset(filters.Offset)
	}

	if filters.SortBy == "created" {
		db = db.Order("created_at DESC")
	} else if filters.SortBy == "last_message" {
		const lastMessageAt = `COALESCE(
			(SELECT MAX(interactions.created)
			 FROM interactions
			 WHERE interactions.session_id = spec_tasks.planning_session_id),
			spec_tasks.created_at
		)`
		db = db.
			Select("spec_tasks.*, " + lastMessageAt + " AS last_message_at").
			Order(lastMessageAt + " DESC, spec_tasks.created_at DESC, spec_tasks.id DESC")
	} else {
		// Sort by status_updated_at first (so recently-moved tasks appear at top of their column),
		// then by created_at for tasks without status_updated_at set.
		db = db.Order("status_updated_at DESC NULLS LAST, created_at DESC")
	}

	err := db.Find(&tasks).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list spec tasks: %w", err)
	}

	return tasks, nil
}

// SubscribeForTasks subscribes to task updates with optional filtering by status and project.
// Returns a subscription that receives task updates matching the filter criteria.
// Supports multiple concurrent subscribers in a broadcast style.
func (s *PostgresStore) SubscribeForTasks(ctx context.Context, filter *SpecTaskSubscriptionFilter, handler func(task *types.SpecTask) error) (pubsub.Subscription, error) {
	storeFilter := &StoreEventSubscriptionFilter{
		ResourceType: StoreEventResourceTypeSpecTask,
	}
	if filter != nil {
		storeFilter.ProjectID = filter.ProjectID
	}
	return s.subscribeStoreEvents(ctx, storeFilter, func(event *StoreEvent) error {
		var task types.SpecTask

		if err := event.UnmarshalResource(&task); err != nil {
			return fmt.Errorf("failed to unmarshal task: %w", err)
		}
		if !filter.Matches(&task) {
			return nil
		}

		return handler(&task)
	})
}

func (s *PostgresStore) notifyTaskUpdates(ctx context.Context, operation StoreEventOperation, task *types.SpecTask) error {
	return s.publishStoreEvent(ctx, operation, task)
}

type SpecTaskSubscriptionFilter struct {
	Statuses  []types.SpecTaskStatus
	ProjectID string
}

func (f *SpecTaskSubscriptionFilter) Matches(task *types.SpecTask) bool {
	if f == nil {
		return true
	}

	if len(f.Statuses) > 0 {
		for _, status := range f.Statuses {
			if task.Status == status {
				return true
			}
		}
		return false
	}

	return true
}

type SpecTaskSubscription interface {
	Unsubscribe()
}

// ListProjectLabels returns all unique labels used across spec tasks in a project, sorted alphabetically.
func (s *PostgresStore) ListProjectLabels(ctx context.Context, projectID string) ([]string, error) {
	if projectID == "" {
		return nil, fmt.Errorf("project ID is required")
	}

	var labels []string
	err := s.gdb.WithContext(ctx).Raw(`
		SELECT DISTINCT jsonb_array_elements_text(labels) AS label
		FROM spec_tasks
		WHERE project_id = ? AND (archived = false OR archived IS NULL)
		ORDER BY label
	`, projectID).Scan(&labels).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list project labels: %w", err)
	}
	if labels == nil {
		labels = []string{}
	}
	return labels, nil
}

// AddSpecTaskLabel adds a label to a spec task. No-op if the label already exists.
func (s *PostgresStore) AddSpecTaskLabel(ctx context.Context, taskID string, label string) error {
	if taskID == "" {
		return fmt.Errorf("task ID is required")
	}
	if label == "" {
		return fmt.Errorf("label is required")
	}

	task, err := s.GetSpecTask(ctx, taskID)
	if err != nil {
		return err
	}

	for _, l := range task.Labels {
		if l == label {
			return nil // already present
		}
	}

	task.Labels = append(task.Labels, label)
	return s.UpdateSpecTask(ctx, task)
}

// RemoveSpecTaskLabel removes a label from a spec task. No-op if the label does not exist.
func (s *PostgresStore) RemoveSpecTaskLabel(ctx context.Context, taskID string, label string) error {
	if taskID == "" {
		return fmt.Errorf("task ID is required")
	}
	if label == "" {
		return fmt.Errorf("label is required")
	}

	task, err := s.GetSpecTask(ctx, taskID)
	if err != nil {
		return err
	}

	filtered := task.Labels[:0]
	for _, l := range task.Labels {
		if l != label {
			filtered = append(filtered, l)
		}
	}

	if len(filtered) == len(task.Labels) {
		return nil // label not found, no-op
	}

	task.Labels = filtered
	return s.UpdateSpecTask(ctx, task)
}
