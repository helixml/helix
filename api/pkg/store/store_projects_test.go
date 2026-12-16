package store

import (
	"context"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestDeleteProjectPreservesRepositoryAndAttachment(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Project{}, &types.GitRepository{}, &types.ProjectRepository{}))
	project := &types.Project{ID: "project-agent", Name: "Agent Project"}
	repository := &types.GitRepository{ID: "repo-agent", Name: "agent-repo"}
	attachment := &types.ProjectRepository{ProjectID: project.ID, RepositoryID: repository.ID, OrganizationID: "org-test"}
	require.NoError(t, db.Create(project).Error)
	require.NoError(t, db.Create(repository).Error)
	require.NoError(t, db.Create(attachment).Error)
	store := &PostgresStore{gdb: db}

	require.NoError(t, store.DeleteProject(context.Background(), project.ID))
	require.ErrorIs(t, db.First(&types.Project{}, "id = ?", project.ID).Error, gorm.ErrRecordNotFound)
	require.NoError(t, db.First(&types.GitRepository{}, "id = ?", repository.ID).Error)
	require.NoError(t, db.First(&types.ProjectRepository{}, "project_id = ? AND repository_id = ?", project.ID, repository.ID).Error)
}

func TestGetProjectMapsRecordNotFound(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Project{}))
	projectStore := &PostgresStore{gdb: db}

	_, err = projectStore.GetProject(context.Background(), "missing-project")
	require.ErrorIs(t, err, ErrNotFound)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_EmptyProject() {
	project := &types.Project{
		ID:     "proj-stats-empty-" + system.GenerateUUID(),
		Name:   "Empty Project",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(0, projects[0].Stats.TotalTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
	suite.Equal(0, projects[0].Stats.InProgressTasks)
	suite.Equal(0, projects[0].Stats.BacklogTasks)
	suite.Equal(0, projects[0].Stats.PendingReviewTasks)
	suite.Equal(float64(0), projects[0].Stats.AverageTaskTime)
}

func (suite *PostgresStoreTestSuite) TestListProjects_PopulatesLastActiveTaskOrChatActivity() {
	project := &types.Project{
		ID:     "proj-activity-" + system.GenerateUUID(),
		Name:   "Project activity",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)

	activeAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	archivedAt := activeAt.Add(time.Hour)
	activeSession := types.Session{
		ID:        system.GenerateSessionID(),
		ProjectID: project.ID,
		Owner:     project.UserID,
		Created:   activeAt.Add(-time.Hour),
		Updated:   archivedAt,
	}
	archivedSession := types.Session{
		ID:        system.GenerateSessionID(),
		ProjectID: project.ID,
		Owner:     project.UserID,
		Created:   archivedAt,
		Updated:   archivedAt,
		Archived:  true,
	}
	_, err = suite.db.CreateSession(suite.ctx, activeSession)
	suite.Require().NoError(err)
	_, err = suite.db.CreateSession(suite.ctx, archivedSession)
	suite.Require().NoError(err)
	_, err = suite.db.CreateInteraction(suite.ctx, &types.Interaction{
		ID:        system.GenerateInteractionID(),
		SessionID: activeSession.ID,
		UserID:    project.UserID,
		Created:   activeAt,
	})
	suite.Require().NoError(err)
	_, err = suite.db.CreateInteraction(suite.ctx, &types.Interaction{
		ID:        system.GenerateInteractionID(),
		SessionID: archivedSession.ID,
		UserID:    project.UserID,
		Created:   archivedAt,
	})
	suite.Require().NoError(err)
	statusUpdatedAt := archivedAt
	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, &types.SpecTask{
		ID:              "task-activity-" + system.GenerateUUID(),
		ProjectID:       project.ID,
		Name:            "Lifecycle update is not a message",
		Status:          types.TaskStatusImplementation,
		CreatedAt:       activeAt.Add(-2 * time.Hour),
		StatusUpdatedAt: &statusUpdatedAt,
	}))
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), activeSession.ID)
		_, _ = suite.db.DeleteSession(context.Background(), archivedSession.ID)
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{UserID: project.UserID})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)
	suite.Require().NotNil(projects[0].LastActivityAt)
	suite.WithinDuration(activeAt, *projects[0].LastActivityAt, time.Microsecond)
}

func (suite *PostgresStoreTestSuite) TestListProjects_SidebarWorkMatchesOwnerAndArchiveState() {
	orgID := "org-sidebar-" + system.GenerateUUID()
	ownerID := "user-sidebar-" + system.GenerateUUID()
	activeProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Active", UserID: ownerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	archivedProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Archived", UserID: ownerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)

	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, &types.SpecTask{
		ID: system.GenerateUUID(), ProjectID: activeProject.ID,
		AssigneeID: ownerID, Name: "Active task",
	}))
	archivedSession, err := suite.db.CreateSession(suite.ctx, types.Session{
		ID: system.GenerateSessionID(), ProjectID: archivedProject.ID, OrganizationID: orgID,
		Owner: ownerID, OwnerType: types.OwnerTypeUser, Name: "Archived chat", Archived: true,
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), archivedSession.ID)
		_ = suite.db.DeleteProject(context.Background(), activeProject.ID)
		_ = suite.db.DeleteProject(context.Background(), archivedProject.ID)
	})

	active, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarOwnerID: ownerID,
	})
	suite.Require().NoError(err)
	activeByID := make(map[string]*types.Project, len(active))
	for _, project := range active {
		activeByID[project.ID] = project
	}
	suite.Require().NotNil(activeByID[activeProject.ID].HasMatchingSidebarWork)
	suite.True(*activeByID[activeProject.ID].HasMatchingSidebarWork)
	suite.Require().NotNil(activeByID[archivedProject.ID].HasMatchingSidebarWork)
	suite.False(*activeByID[archivedProject.ID].HasMatchingSidebarWork)
	otherOwner, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarOwnerID: "user_other",
	})
	suite.Require().NoError(err)
	for _, project := range otherOwner {
		suite.Require().NotNil(project.HasMatchingSidebarWork)
		suite.False(*project.HasMatchingSidebarWork)
	}

	archived, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true,
		SidebarOwnerID: ownerID, SidebarArchived: true,
	})
	suite.Require().NoError(err)
	archivedByID := make(map[string]*types.Project, len(archived))
	for _, project := range archived {
		archivedByID[project.ID] = project
	}
	suite.False(*archivedByID[activeProject.ID].HasMatchingSidebarWork)
	suite.True(*archivedByID[archivedProject.ID].HasMatchingSidebarWork)
}

func (suite *PostgresStoreTestSuite) TestListProjects_SidebarWorkTreatsPlanningSessionsAsTaskWork() {
	orgID := "org-sidebar-planning-" + system.GenerateUUID()
	taskOwnerID := "user-task-owner-" + system.GenerateUUID()
	chatOwnerID := "user-chat-owner-" + system.GenerateUUID()
	archivedTaskProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Archived task", UserID: taskOwnerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	activeTaskProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Active task", UserID: taskOwnerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	ownerMismatchProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Owner mismatch", UserID: taskOwnerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	plainChatProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Plain chat", UserID: chatOwnerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)

	archivedTaskSession, err := suite.db.CreateSession(suite.ctx, types.Session{
		ID: system.GenerateSessionID(), ProjectID: archivedTaskProject.ID, OrganizationID: orgID,
		Owner: taskOwnerID, OwnerType: types.OwnerTypeUser, Name: "Active session for archived task",
	})
	suite.Require().NoError(err)
	activeTaskSession, err := suite.db.CreateSession(suite.ctx, types.Session{
		ID: system.GenerateSessionID(), ProjectID: activeTaskProject.ID, OrganizationID: orgID,
		Owner: taskOwnerID, OwnerType: types.OwnerTypeUser, Name: "Archived session for active task", Archived: true,
	})
	suite.Require().NoError(err)
	ownerMismatchSession, err := suite.db.CreateSession(suite.ctx, types.Session{
		ID: system.GenerateSessionID(), ProjectID: ownerMismatchProject.ID, OrganizationID: orgID,
		Owner: chatOwnerID, OwnerType: types.OwnerTypeUser, Name: "Task session with another owner",
	})
	suite.Require().NoError(err)
	plainChatSession, err := suite.db.CreateSession(suite.ctx, types.Session{
		ID: system.GenerateSessionID(), ProjectID: plainChatProject.ID, OrganizationID: orgID,
		Owner: chatOwnerID, OwnerType: types.OwnerTypeUser, Name: "Plain chat",
	})
	suite.Require().NoError(err)

	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, &types.SpecTask{
		ID: system.GenerateUUID(), ProjectID: archivedTaskProject.ID, AssigneeID: taskOwnerID,
		Name: "Archived task", PlanningSessionID: archivedTaskSession.ID, Archived: true,
	}))
	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, &types.SpecTask{
		ID: system.GenerateUUID(), ProjectID: activeTaskProject.ID, AssigneeID: taskOwnerID,
		Name: "Active task", PlanningSessionID: activeTaskSession.ID,
	}))
	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, &types.SpecTask{
		ID: system.GenerateUUID(), ProjectID: ownerMismatchProject.ID, AssigneeID: taskOwnerID,
		Name: "Task assigned to another owner", PlanningSessionID: ownerMismatchSession.ID,
	}))
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), archivedTaskSession.ID)
		_, _ = suite.db.DeleteSession(context.Background(), activeTaskSession.ID)
		_, _ = suite.db.DeleteSession(context.Background(), ownerMismatchSession.ID)
		_, _ = suite.db.DeleteSession(context.Background(), plainChatSession.ID)
		_ = suite.db.DeleteProject(context.Background(), archivedTaskProject.ID)
		_ = suite.db.DeleteProject(context.Background(), activeTaskProject.ID)
		_ = suite.db.DeleteProject(context.Background(), ownerMismatchProject.ID)
		_ = suite.db.DeleteProject(context.Background(), plainChatProject.ID)
	})

	active, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true,
	})
	suite.Require().NoError(err)
	activeByID := make(map[string]*types.Project, len(active))
	for _, project := range active {
		activeByID[project.ID] = project
	}
	suite.False(*activeByID[archivedTaskProject.ID].HasMatchingSidebarWork)
	suite.True(*activeByID[activeTaskProject.ID].HasMatchingSidebarWork)

	chatOwner, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarOwnerID: chatOwnerID,
	})
	suite.Require().NoError(err)
	chatOwnerByID := make(map[string]*types.Project, len(chatOwner))
	for _, project := range chatOwner {
		chatOwnerByID[project.ID] = project
	}
	suite.False(*chatOwnerByID[ownerMismatchProject.ID].HasMatchingSidebarWork)
	suite.True(*chatOwnerByID[plainChatProject.ID].HasMatchingSidebarWork)

	archived, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true,
		SidebarOwnerID: taskOwnerID, SidebarArchived: true,
	})
	suite.Require().NoError(err)
	archivedByID := make(map[string]*types.Project, len(archived))
	for _, project := range archived {
		archivedByID[project.ID] = project
	}
	suite.True(*archivedByID[archivedTaskProject.ID].HasMatchingSidebarWork)
	suite.False(*archivedByID[activeTaskProject.ID].HasMatchingSidebarWork)
}

func (suite *PostgresStoreTestSuite) TestListProjects_SidebarWorkRestrictsSpecTaskScope() {
	orgID := "org-sidebar-task-scope-" + system.GenerateUUID()
	ownerID := "user-sidebar-task-scope-" + system.GenerateUUID()
	targetProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Target task", UserID: ownerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	otherTaskProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Other task", UserID: ownerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	plainChatProject, err := suite.db.CreateProject(suite.ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Plain chat", UserID: ownerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)

	targetTaskID := system.GenerateUUID()
	targetTask := &types.SpecTask{
		ID: targetTaskID, ProjectID: targetProject.ID, AssigneeID: ownerID, Name: "Target task",
	}
	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, targetTask))
	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, &types.SpecTask{
		ID: system.GenerateUUID(), ProjectID: otherTaskProject.ID, AssigneeID: ownerID, Name: "Other task",
	}))
	plainChatSession, err := suite.db.CreateSession(suite.ctx, types.Session{
		ID: system.GenerateSessionID(), ProjectID: plainChatProject.ID, OrganizationID: orgID,
		Owner: ownerID, OwnerType: types.OwnerTypeUser, Name: "Plain chat",
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), plainChatSession.ID)
		_ = suite.db.DeleteProject(context.Background(), targetProject.ID)
		_ = suite.db.DeleteProject(context.Background(), otherTaskProject.ID)
		_ = suite.db.DeleteProject(context.Background(), plainChatProject.ID)
	})

	for _, query := range []*ListProjectsQuery{
		{OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarSpecTaskID: targetTaskID},
		{OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarSpecTaskID: targetTaskID, SidebarOwnerID: ownerID},
	} {
		projects, err := suite.db.ListProjects(suite.ctx, query)
		suite.Require().NoError(err)
		byID := make(map[string]*types.Project, len(projects))
		for _, project := range projects {
			byID[project.ID] = project
		}
		suite.True(*byID[targetProject.ID].HasMatchingSidebarWork)
		suite.False(*byID[otherTaskProject.ID].HasMatchingSidebarWork)
		suite.False(*byID[plainChatProject.ID].HasMatchingSidebarWork)
	}

	for _, query := range []*ListProjectsQuery{
		{OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarSpecTaskID: targetTaskID, SidebarOwnerID: "another-user"},
		{OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarSpecTaskID: targetTaskID, SidebarArchived: true},
	} {
		projects, err := suite.db.ListProjects(suite.ctx, query)
		suite.Require().NoError(err)
		for _, project := range projects {
			suite.False(*project.HasMatchingSidebarWork)
		}
	}

	targetTask.Archived = true
	suite.Require().NoError(suite.db.UpdateSpecTask(suite.ctx, targetTask))
	for _, query := range []*ListProjectsQuery{
		{OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarSpecTaskID: targetTaskID, SidebarArchived: true},
		{OrganizationID: orgID, SidebarSummary: true, FilterSidebarWork: true, SidebarSpecTaskID: targetTaskID, SidebarOwnerID: ownerID, SidebarArchived: true},
	} {
		projects, err := suite.db.ListProjects(suite.ctx, query)
		suite.Require().NoError(err)
		byID := make(map[string]*types.Project, len(projects))
		for _, project := range projects {
			byID[project.ID] = project
		}
		suite.True(*byID[targetProject.ID].HasMatchingSidebarWork)
		suite.False(*byID[otherTaskProject.ID].HasMatchingSidebarWork)
		suite.False(*byID[plainChatProject.ID].HasMatchingSidebarWork)
	}
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_BasicCounts() {
	project := &types.Project{
		ID:     "proj-stats-basic-" + system.GenerateUUID(),
		Name:   "Project with Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	statuses := []types.SpecTaskStatus{
		types.TaskStatusBacklog,
		types.TaskStatusBacklog,
		types.TaskStatusSpecGeneration,
		types.TaskStatusImplementation,
		types.TaskStatusSpecReview,
		types.TaskStatusDone,
		types.TaskStatusDone,
	}

	for i, status := range statuses {
		task := &types.SpecTask{
			ID:             "task-stats-" + system.GenerateUUID(),
			ProjectID:      project.ID,
			Name:           "Task " + string(rune('A'+i)),
			Type:           "feature",
			Priority:       types.SpecTaskPriorityMedium,
			Status:         status,
			OriginalPrompt: "Prompt",
			CreatedBy:      "test-user",
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		err := suite.db.CreateSpecTask(suite.ctx, task)
		suite.Require().NoError(err)
	}

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(7, projects[0].Stats.TotalTasks)
	suite.Equal(2, projects[0].Stats.CompletedTasks)
	suite.Equal(2, projects[0].Stats.InProgressTasks)
	suite.Equal(2, projects[0].Stats.BacklogTasks)
	suite.Equal(1, projects[0].Stats.PendingReviewTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_AllInProgressStatuses() {
	project := &types.Project{
		ID:     "proj-stats-inprog-" + system.GenerateUUID(),
		Name:   "Project with In Progress Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	inProgressStatuses := []types.SpecTaskStatus{
		types.TaskStatusSpecGeneration,
		types.TaskStatusImplementation,
		types.TaskStatusSpecRevision,
		types.TaskStatusQueuedImplementation,
		types.TaskStatusQueuedSpecGeneration,
	}

	for i, status := range inProgressStatuses {
		task := &types.SpecTask{
			ID:             "task-inprog-" + system.GenerateUUID(),
			ProjectID:      project.ID,
			Name:           "In Progress Task " + string(rune('A'+i)),
			Type:           "feature",
			Priority:       types.SpecTaskPriorityMedium,
			Status:         status,
			OriginalPrompt: "Prompt",
			CreatedBy:      "test-user",
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		err := suite.db.CreateSpecTask(suite.ctx, task)
		suite.Require().NoError(err)
	}

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(5, projects[0].Stats.TotalTasks)
	suite.Equal(5, projects[0].Stats.InProgressTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
	suite.Equal(0, projects[0].Stats.BacklogTasks)
	suite.Equal(0, projects[0].Stats.PendingReviewTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_AllReviewStatuses() {
	project := &types.Project{
		ID:     "proj-stats-review-" + system.GenerateUUID(),
		Name:   "Project with Review Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	reviewStatuses := []types.SpecTaskStatus{
		types.TaskStatusSpecReview,
		types.TaskStatusImplementationReview,
		types.TaskStatusPullRequest,
	}

	for i, status := range reviewStatuses {
		task := &types.SpecTask{
			ID:             "task-review-" + system.GenerateUUID(),
			ProjectID:      project.ID,
			Name:           "Review Task " + string(rune('A'+i)),
			Type:           "feature",
			Priority:       types.SpecTaskPriorityMedium,
			Status:         status,
			OriginalPrompt: "Prompt",
			CreatedBy:      "test-user",
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		err := suite.db.CreateSpecTask(suite.ctx, task)
		suite.Require().NoError(err)
	}

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(3, projects[0].Stats.TotalTasks)
	suite.Equal(3, projects[0].Stats.PendingReviewTasks)
	suite.Equal(0, projects[0].Stats.InProgressTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
	suite.Equal(0, projects[0].Stats.BacklogTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_AverageTaskTime() {
	project := &types.Project{
		ID:     "proj-stats-avgtime-" + system.GenerateUUID(),
		Name:   "Project with Completed Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	now := time.Now()
	completedAt1 := now
	createdAt1 := now.Add(-2 * time.Hour)

	completedAt2 := now
	createdAt2 := now.Add(-4 * time.Hour)

	task1 := &types.SpecTask{
		ID:             "task-avgtime-1-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Completed Task 1",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusDone,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		CreatedAt:      createdAt1,
		UpdatedAt:      now,
		CompletedAt:    &completedAt1,
	}
	err = suite.db.CreateSpecTask(suite.ctx, task1)
	suite.Require().NoError(err)

	task2 := &types.SpecTask{
		ID:             "task-avgtime-2-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Completed Task 2",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusDone,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		CreatedAt:      createdAt2,
		UpdatedAt:      now,
		CompletedAt:    &completedAt2,
	}
	err = suite.db.CreateSpecTask(suite.ctx, task2)
	suite.Require().NoError(err)

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(2, projects[0].Stats.TotalTasks)
	suite.Equal(2, projects[0].Stats.CompletedTasks)
	suite.InDelta(3.0, projects[0].Stats.AverageTaskTime, 0.1)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_CompletedWithoutCompletedAt() {
	project := &types.Project{
		ID:     "proj-stats-notime-" + system.GenerateUUID(),
		Name:   "Project with Done Tasks without CompletedAt",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	task := &types.SpecTask{
		ID:             "task-notime-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Done Task without CompletedAt",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusDone,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
		CompletedAt:    nil,
	}
	err = suite.db.CreateSpecTask(suite.ctx, task)
	suite.Require().NoError(err)

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(1, projects[0].Stats.TotalTasks)
	suite.Equal(1, projects[0].Stats.CompletedTasks)
	suite.Equal(float64(0), projects[0].Stats.AverageTaskTime)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_ExcludesArchivedTasks() {
	project := &types.Project{
		ID:     "proj-stats-archived-" + system.GenerateUUID(),
		Name:   "Project with Archived Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	activeTask := &types.SpecTask{
		ID:             "task-active-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Active Task",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusBacklog,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		Archived:       false,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	err = suite.db.CreateSpecTask(suite.ctx, activeTask)
	suite.Require().NoError(err)

	archivedTask := &types.SpecTask{
		ID:             "task-archived-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Archived Task",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusDone,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		Archived:       true,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	err = suite.db.CreateSpecTask(suite.ctx, archivedTask)
	suite.Require().NoError(err)

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(1, projects[0].Stats.TotalTasks)
	suite.Equal(1, projects[0].Stats.BacklogTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_MultipleProjects() {
	userID := "test-user-multi-" + system.GenerateUUID()

	project1 := &types.Project{
		ID:     "proj-stats-multi1-" + system.GenerateUUID(),
		Name:   "Project 1",
		UserID: userID,
	}
	createdProject1, err := suite.db.CreateProject(suite.ctx, project1)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject1.ID)
	})

	project2 := &types.Project{
		ID:     "proj-stats-multi2-" + system.GenerateUUID(),
		Name:   "Project 2",
		UserID: userID,
	}
	createdProject2, err := suite.db.CreateProject(suite.ctx, project2)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject2.ID)
	})

	for i := 0; i < 3; i++ {
		task := &types.SpecTask{
			ID:             "task-p1-" + system.GenerateUUID(),
			ProjectID:      project1.ID,
			Name:           "Project 1 Task " + string(rune('A'+i)),
			Type:           "feature",
			Priority:       types.SpecTaskPriorityMedium,
			Status:         types.TaskStatusBacklog,
			OriginalPrompt: "Prompt",
			CreatedBy:      "test-user",
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		err := suite.db.CreateSpecTask(suite.ctx, task)
		suite.Require().NoError(err)
	}

	for i := 0; i < 5; i++ {
		task := &types.SpecTask{
			ID:             "task-p2-" + system.GenerateUUID(),
			ProjectID:      project2.ID,
			Name:           "Project 2 Task " + string(rune('A'+i)),
			Type:           "feature",
			Priority:       types.SpecTaskPriorityMedium,
			Status:         types.TaskStatusDone,
			OriginalPrompt: "Prompt",
			CreatedBy:      "test-user",
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		err := suite.db.CreateSpecTask(suite.ctx, task)
		suite.Require().NoError(err)
	}

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       userID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 2)

	statsMap := make(map[string]types.ProjectStats)
	for _, p := range projects {
		statsMap[p.ID] = p.Stats
	}

	suite.Equal(3, statsMap[project1.ID].TotalTasks)
	suite.Equal(3, statsMap[project1.ID].BacklogTasks)
	suite.Equal(0, statsMap[project1.ID].CompletedTasks)

	suite.Equal(5, statsMap[project2.ID].TotalTasks)
	suite.Equal(5, statsMap[project2.ID].CompletedTasks)
	suite.Equal(0, statsMap[project2.ID].BacklogTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithoutStats() {
	project := &types.Project{
		ID:     "proj-nostats-" + system.GenerateUUID(),
		Name:   "Project without Stats",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	task := &types.SpecTask{
		ID:             "task-nostats-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Task",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusBacklog,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	err = suite.db.CreateSpecTask(suite.ctx, task)
	suite.Require().NoError(err)

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: false,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(0, projects[0].Stats.TotalTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_ErrorStatuses() {
	project := &types.Project{
		ID:     "proj-stats-errors-" + system.GenerateUUID(),
		Name:   "Project with Error Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	errorStatuses := []types.SpecTaskStatus{
		types.TaskStatusSpecFailed,
		types.TaskStatusImplementationFailed,
	}

	for i, status := range errorStatuses {
		task := &types.SpecTask{
			ID:             "task-error-" + system.GenerateUUID(),
			ProjectID:      project.ID,
			Name:           "Error Task " + string(rune('A'+i)),
			Type:           "feature",
			Priority:       types.SpecTaskPriorityMedium,
			Status:         status,
			OriginalPrompt: "Prompt",
			CreatedBy:      "test-user",
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}
		err := suite.db.CreateSpecTask(suite.ctx, task)
		suite.Require().NoError(err)
	}

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(2, projects[0].Stats.TotalTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
	suite.Equal(0, projects[0].Stats.InProgressTasks)
	suite.Equal(0, projects[0].Stats.BacklogTasks)
	suite.Equal(0, projects[0].Stats.PendingReviewTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_SpecApprovedStatus() {
	project := &types.Project{
		ID:     "proj-stats-approved-" + system.GenerateUUID(),
		Name:   "Project with Approved Tasks",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	task := &types.SpecTask{
		ID:             "task-approved-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Approved Task",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusSpecApproved,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	err = suite.db.CreateSpecTask(suite.ctx, task)
	suite.Require().NoError(err)

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(1, projects[0].Stats.TotalTasks)
	suite.Equal(0, projects[0].Stats.InProgressTasks)
	suite.Equal(0, projects[0].Stats.PendingReviewTasks)
	suite.Equal(0, projects[0].Stats.BacklogTasks)
	suite.Equal(0, projects[0].Stats.CompletedTasks)
}

func (suite *PostgresStoreTestSuite) TestListProjects_WithStats_ActiveAgentSessionsNotSet() {
	project := &types.Project{
		ID:     "proj-stats-sessions-" + system.GenerateUUID(),
		Name:   "Project for Session Test",
		UserID: "test-user-" + system.GenerateUUID(),
	}
	createdProject, err := suite.db.CreateProject(suite.ctx, project)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_ = suite.db.DeleteProject(context.Background(), createdProject.ID)
	})

	task := &types.SpecTask{
		ID:             "task-session-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Task with Session",
		Type:           "feature",
		Priority:       types.SpecTaskPriorityMedium,
		Status:         types.TaskStatusImplementation,
		OriginalPrompt: "Prompt",
		CreatedBy:      "test-user",
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	err = suite.db.CreateSpecTask(suite.ctx, task)
	suite.Require().NoError(err)

	projects, err := suite.db.ListProjects(suite.ctx, &ListProjectsQuery{
		UserID:       project.UserID,
		IncludeStats: true,
	})
	suite.Require().NoError(err)
	suite.Require().Len(projects, 1)

	suite.Equal(0, projects[0].Stats.ActiveAgentSessions)
}

// The batched count must agree with GetProjectsCount for every org, report
// nothing for empty or unknown orgs, and not count projects of orgs it was not
// asked about.
func (suite *PostgresStoreTestSuite) TestGetProjectCountsByOrganization_MatchesPerOrgCount() {
	suffix := system.GenerateID()
	orgs := map[string]int{
		"org_pc_a_" + suffix:     3,
		"org_pc_b_" + suffix:     1,
		"org_pc_empty_" + suffix: 0,
	}
	other := "org_pc_other_" + suffix
	var ids []string
	for orgID, n := range orgs {
		ids = append(ids, orgID)
		for i := 0; i < n; i++ {
			_, err := suite.db.CreateProject(suite.ctx, &types.Project{ID: "prj_pc_" + system.GenerateID(), Name: "p", OrganizationID: orgID})
			suite.Require().NoError(err)
		}
	}
	_, err := suite.db.CreateProject(suite.ctx, &types.Project{ID: "prj_pc_" + system.GenerateID(), Name: "p", OrganizationID: other})
	suite.Require().NoError(err)
	// A soft-deleted project is excluded, exactly as GetProjectsCount excludes it.
	deleted, err := suite.db.CreateProject(suite.ctx, &types.Project{ID: "prj_pc_" + system.GenerateID(), Name: "p", OrganizationID: "org_pc_a_" + suffix})
	suite.Require().NoError(err)
	suite.Require().NoError(suite.db.gdb.Delete(deleted).Error)
	suite.T().Cleanup(func() {
		suite.db.gdb.Unscoped().Where("organization_id IN ?", append(ids, other)).Delete(&types.Project{})
	})

	counts, err := suite.db.GetProjectCountsByOrganization(suite.ctx, append(ids, "org_pc_unknown_"+suffix))
	suite.Require().NoError(err)
	for _, orgID := range ids {
		want, err := suite.db.GetProjectsCount(suite.ctx, &GetProjectsCountQuery{OrganizationID: orgID})
		suite.Require().NoError(err)
		suite.Equal(want, counts[orgID], orgID)
	}
	suite.Equal(int64(3), counts["org_pc_a_"+suffix], "soft-deleted project not counted")
	suite.Len(counts, 2, "only orgs with projects are returned: %v", counts)
	suite.NotContains(counts, other)

	empty, err := suite.db.GetProjectCountsByOrganization(suite.ctx, nil)
	suite.Require().NoError(err)
	suite.Empty(empty)
}

func (suite *PostgresStoreTestSuite) TestListOrganizations_FiltersByIDs() {
	suffix := system.GenerateID()
	var ids []string
	for _, name := range []string{"a", "b", "deleted"} {
		id := "org_lid_" + name + "_" + suffix
		ids = append(ids, id)
		_, err := suite.db.CreateOrganization(suite.ctx, &types.Organization{ID: id, Name: id, Owner: "usr_lid_" + suffix})
		suite.Require().NoError(err)
	}
	suite.T().Cleanup(func() {
		suite.db.gdb.Unscoped().Where("id IN ?", ids).Delete(&types.Organization{})
	})
	suite.Require().NoError(suite.db.gdb.Where("id = ?", ids[2]).Delete(&types.Organization{}).Error)

	got, err := suite.db.ListOrganizations(suite.ctx, &ListOrganizationsQuery{IDs: append(ids, "org_lid_unknown_"+suffix)})
	suite.Require().NoError(err)
	var gotIDs []string
	for _, org := range got {
		gotIDs = append(gotIDs, org.ID)
	}
	suite.ElementsMatch(ids[:2], gotIDs, "soft-deleted and unknown orgs are excluded")

	none, err := suite.db.ListOrganizations(suite.ctx, &ListOrganizationsQuery{IDs: []string{}})
	suite.Require().NoError(err)
	suite.Empty(none, "an empty ID list matches nothing, not every org")
}
