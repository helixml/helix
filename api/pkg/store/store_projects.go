package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
)

// CreateProject creates a new project
func (s *PostgresStore) CreateProject(ctx context.Context, project *types.Project) (*types.Project, error) {
	err := s.gdb.WithContext(ctx).Create(project).Error
	if err != nil {
		return nil, fmt.Errorf("error creating project: %w", err)
	}
	return project, nil
}

// GetProject gets a project by ID
func (s *PostgresStore) GetProject(ctx context.Context, projectID string) (*types.Project, error) {
	if projectID == "" {
		return nil, fmt.Errorf("project ID is required")
	}

	var project types.Project
	err := s.gdb.WithContext(ctx).Where("id = ?", projectID).First(&project).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("error getting project: %w", err)
	}
	return &project, nil
}

// UpdateProject updates an existing project
func (s *PostgresStore) UpdateProject(ctx context.Context, project *types.Project) error {
	if project.ID == "" {
		return fmt.Errorf("project ID is required")
	}

	err := s.gdb.WithContext(ctx).Save(project).Error
	if err != nil {
		return fmt.Errorf("error updating project: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetProjectsCount(ctx context.Context, query *GetProjectsCountQuery) (int64, error) {
	if query.UserID == "" && query.OrganizationID == "" {
		return 0, fmt.Errorf("user ID or organization ID is required")
	}

	var count int64
	q := s.gdb.WithContext(ctx).Model(&types.Project{})
	if query.UserID != "" {
		q = q.Where("user_id = ?", query.UserID)
	}
	if query.OrganizationID != "" {
		q = q.Where("organization_id = ?", query.OrganizationID)
	}
	err := q.Count(&count).Error
	if err != nil {
		return 0, fmt.Errorf("error getting projects count: %w", err)
	}
	return count, nil
}

// GetProjectCountsByOrganization counts projects per organization in one query.
// Organizations with no projects are absent from the result.
func (s *PostgresStore) GetProjectCountsByOrganization(ctx context.Context, orgIDs []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(orgIDs))
	if len(orgIDs) == 0 {
		return counts, nil
	}
	var rows []struct {
		OrganizationID string
		Count          int64
	}
	err := s.gdb.WithContext(ctx).Model(&types.Project{}).
		Select("organization_id, count(*) AS count").
		Where("organization_id IN ?", orgIDs).
		Group("organization_id").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("error getting project counts by organization: %w", err)
	}
	for _, row := range rows {
		counts[row.OrganizationID] = row.Count
	}
	return counts, nil
}

// ListProjects lists all projects for a given user
func (s *PostgresStore) ListProjects(ctx context.Context, req *ListProjectsQuery) ([]*types.Project, error) {
	if req.AllScopes && (req.UserID != "" || req.OrganizationID != "") {
		return nil, fmt.Errorf("all_scopes cannot be combined with a user or organization")
	}
	if req.UserID == "" && req.OrganizationID == "" && !req.AllScopes {
		return []*types.Project{}, nil
	}

	var projects []*types.Project

	q := s.gdb.WithContext(ctx).Model(&types.Project{})
	if req.SidebarSummary {
		q = q.Select("id", "name", "description", "git_hub_repo_url", "default_branch", "user_id", "organization_id", "default_repo_id", "default_helix_app_id", "created_at", "updated_at", "metadata")
	}

	if req.UserID != "" {
		q = q.Where("user_id = ?", req.UserID)
	}

	if req.OrganizationID != "" {
		q = q.Where("organization_id = ?", req.OrganizationID)
	} else if !req.AllScopes {
		// If we are listing just for the user, we don't want to filter by organization
		q = q.Where("organization_id IS NULL OR organization_id = ''")
	}

	err := q.Order("created_at DESC").Find(&projects).Error
	if err != nil {
		return nil, fmt.Errorf("error listing projects: %w", err)
	}

	if err := s.populateProjectLastActivity(ctx, projects); err != nil {
		return nil, fmt.Errorf("error populating project activity: %w", err)
	}

	if req.FilterSidebarWork {
		if err := s.populateProjectSidebarWork(ctx, projects, req.SidebarOwnerID, req.SidebarSpecTaskID, req.SidebarArchived); err != nil {
			return nil, fmt.Errorf("error populating sidebar project work: %w", err)
		}
	}

	if req.IncludeStats {
		err = s.populateProjectStats(ctx, projects)
		if err != nil {
			return nil, fmt.Errorf("error populating project stats: %w", err)
		}
	}

	return projects, nil
}

type projectSidebarWorkRow struct {
	ProjectID string `gorm:"column:project_id"`
	HasWork   bool   `gorm:"column:has_work"`
}

func (s *PostgresStore) populateProjectSidebarWork(ctx context.Context, projects []*types.Project, ownerID, specTaskID string, archived bool) error {
	projectIDs := make([]string, 0, len(projects))
	for _, project := range projects {
		if project != nil && project.ID != "" {
			projectIDs = append(projectIDs, project.ID)
		}
	}
	if len(projectIDs) == 0 {
		return nil
	}

	ownerSessionClause := ""
	ownerTaskClause := ""
	taskScopeClause := ""
	args := []any{archived}
	if ownerID != "" {
		ownerSessionClause = " AND sessions.owner = ? AND sessions.owner_type = ?"
		ownerTaskClause = " AND spec_tasks.assignee_id = ?"
		args = append(args, ownerID, types.OwnerTypeUser)
	}
	if specTaskID != "" {
		ownerSessionClause += " AND 1 = 0"
		taskScopeClause = " AND spec_tasks.id = ?"
	}
	args = append(args, archived)
	if ownerID != "" {
		args = append(args, ownerID)
	}
	if specTaskID != "" {
		args = append(args, specTaskID)
	}
	args = append(args, projectIDs)

	var rows []projectSidebarWorkRow
	err := s.gdb.WithContext(ctx).Raw(`
		SELECT projects.id AS project_id,
			(EXISTS (
				SELECT 1 FROM sessions
				WHERE sessions.project_id = projects.id
					AND sessions.deleted_at IS NULL
					AND sessions.organization_id = projects.organization_id
					AND COALESCE(sessions.archived, false) = ?
					AND `+projectChatSessionCondition+ownerSessionClause+`
			) OR EXISTS (
				SELECT 1 FROM spec_tasks
				WHERE spec_tasks.project_id = projects.id
					AND COALESCE(spec_tasks.archived, false) = ?`+ownerTaskClause+taskScopeClause+`
			)) AS has_work
		FROM projects
		WHERE projects.id IN ?
	`, args...).Scan(&rows).Error
	if err != nil {
		return err
	}

	workByProjectID := make(map[string]bool, len(rows))
	for _, row := range rows {
		workByProjectID[row.ProjectID] = row.HasWork
	}
	for _, project := range projects {
		hasWork := workByProjectID[project.ID]
		project.HasMatchingSidebarWork = &hasWork
	}
	return nil
}

type projectActivityRow struct {
	ProjectID      string     `gorm:"column:project_id"`
	LastActivityAt *time.Time `gorm:"column:last_activity_at"`
}

func (s *PostgresStore) populateProjectLastActivity(ctx context.Context, projects []*types.Project) error {
	projectIDs := make([]string, 0, len(projects))
	for _, project := range projects {
		if project != nil && project.ID != "" {
			projectIDs = append(projectIDs, project.ID)
		}
	}
	if len(projectIDs) == 0 {
		return nil
	}

	var rows []projectActivityRow
	err := s.gdb.WithContext(ctx).Raw(`
		SELECT project_id, MAX(activity_at) AS last_activity_at
		FROM (
			SELECT sessions.project_id,
				MAX(COALESCE(
					(SELECT MAX(interactions.created)
					 FROM interactions
					 WHERE interactions.session_id = sessions.id),
					sessions.created
				)) AS activity_at
			FROM sessions
			WHERE sessions.project_id IN ?
				AND sessions.deleted_at IS NULL
				AND (sessions.archived = false OR sessions.archived IS NULL)
				AND NOT EXISTS (
					SELECT 1
					FROM spec_tasks archived_task
					WHERE archived_task.archived = true
						AND (
							archived_task.planning_session_id = sessions.id
							OR archived_task.id = COALESCE(sessions.config->>'spec_task_id', '')
						)
				)
			GROUP BY sessions.project_id
			UNION ALL
			SELECT project_id, MAX(created_at) AS activity_at
			FROM spec_tasks
			WHERE project_id IN ?
				AND (archived = false OR archived IS NULL)
			GROUP BY project_id
		) AS project_activity
		GROUP BY project_id
	`, projectIDs, projectIDs).Scan(&rows).Error
	if err != nil {
		return err
	}

	activityByProjectID := make(map[string]*time.Time, len(rows))
	for _, row := range rows {
		activityByProjectID[row.ProjectID] = row.LastActivityAt
	}
	for _, project := range projects {
		project.LastActivityAt = activityByProjectID[project.ID]
	}
	return nil
}

type projectTaskStats struct {
	ProjectID              string  `gorm:"column:project_id"`
	TotalTasks             int     `gorm:"column:total_tasks"`
	BacklogTasks           int     `gorm:"column:backlog_tasks"`
	PlanningTasks          int     `gorm:"column:planning_tasks"`
	InProgressTasks        int     `gorm:"column:in_progress_tasks"`
	PendingReviewTasks     int     `gorm:"column:pending_review_tasks"`
	CompletedTasks         int     `gorm:"column:completed_tasks"`
	TotalCompletionHours   float64 `gorm:"column:total_completion_hours"`
	CompletedTasksWithTime int     `gorm:"column:completed_tasks_with_time"`
}

func (s *PostgresStore) populateProjectStats(ctx context.Context, projects []*types.Project) error {
	if len(projects) == 0 {
		return nil
	}

	projectIDs := make([]string, len(projects))
	for i, p := range projects {
		projectIDs[i] = p.ID
	}

	var stats []projectTaskStats
	err := s.gdb.WithContext(ctx).Raw(`
		SELECT
			project_id,
			COUNT(*) as total_tasks,
			COUNT(*) FILTER (WHERE status = 'done') as completed_tasks,
			COUNT(*) FILTER (WHERE status IN ('spec_generation', 'implementation', 'spec_revision', 'queued_implementation', 'queued_spec_generation')) as in_progress_tasks,
			COUNT(*) FILTER (WHERE status = 'backlog') as backlog_tasks,
			COUNT(*) FILTER (WHERE status = 'planning') as planning_tasks,
			COUNT(*) FILTER (WHERE status IN ('spec_review', 'implementation_review', 'pull_request')) as pending_review_tasks,
			COALESCE(SUM(EXTRACT(EPOCH FROM (completed_at - created_at)) / 3600) FILTER (WHERE status = 'done' AND completed_at IS NOT NULL), 0) as total_completion_hours,
			COUNT(*) FILTER (WHERE status = 'done' AND completed_at IS NOT NULL) as completed_tasks_with_time
		FROM spec_tasks
		WHERE project_id IN (?) AND archived = false
		GROUP BY project_id
	`, projectIDs).Scan(&stats).Error
	if err != nil {
		return fmt.Errorf("error fetching project stats: %w", err)
	}

	statsMap := make(map[string]projectTaskStats)
	for _, s := range stats {
		statsMap[s.ProjectID] = s
	}

	for _, p := range projects {
		if s, ok := statsMap[p.ID]; ok {
			p.Stats = types.ProjectStats{
				TotalTasks:         s.TotalTasks,
				CompletedTasks:     s.CompletedTasks,
				InProgressTasks:    s.InProgressTasks,
				BacklogTasks:       s.BacklogTasks,
				PlanningTasks:      s.PlanningTasks,
				PendingReviewTasks: s.PendingReviewTasks,
			}
			if s.CompletedTasksWithTime > 0 {
				p.Stats.AverageTaskTime = s.TotalCompletionHours / float64(s.CompletedTasksWithTime)
			}
		}
	}

	return nil
}

// DeleteProject soft-deletes a project by ID. Repository rows and their
// project attachments are retained as restore metadata.
func (s *PostgresStore) DeleteProject(ctx context.Context, projectID string) error {
	if projectID == "" {
		return fmt.Errorf("project ID is required")
	}

	err := s.gdb.WithContext(ctx).Delete(&types.Project{}, "id = ?", projectID).Error
	if err != nil {
		return fmt.Errorf("error deleting project: %w", err)
	}
	return nil
}

// GetProjectRepositories gets all repositories attached to a project
// func (s *PostgresStore) GetProjectRepositories(ctx context.Context, projectID string) ([]*types.GitRepository, error) {
// 	if projectID == "" {
// 		return nil, fmt.Errorf("project id not specified")
// 	}

// 	var repos []*types.GitRepository
// 	err := s.gdb.WithContext(ctx).Where("project_id = ?", projectID).Find(&repos).Error
// 	if err != nil {
// 		return nil, fmt.Errorf("error getting project repositories: %w", err)
// 	}
// 	return repos, nil
// }
