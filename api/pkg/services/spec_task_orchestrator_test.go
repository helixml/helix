package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
)

func TestSpecTaskOrchestratorTestSuite(t *testing.T) {
	suite.Run(t, new(SpecTaskOrchestratorTestSuite))
}

type SpecTaskOrchestratorTestSuite struct {
	suite.Suite
	ctrl         *gomock.Controller
	store        *store.MockStore
	executor     *MockContainerExecutor
	gitService   *MockGitService
	orchestrator *SpecTaskOrchestrator
}

func (s *SpecTaskOrchestratorTestSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.executor = NewMockContainerExecutor(s.ctrl)
	s.gitService = NewMockGitService(s.ctrl)
	s.orchestrator = &SpecTaskOrchestrator{
		store:             s.store,
		containerExecutor: s.executor,
		gitService:        s.gitService,
		testMode:          true,
	}
}

func (s *SpecTaskOrchestratorTestSuite) TearDownTest() {
	s.ctrl.Finish()
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_StopsDesktop() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:                "task-123",
		PlanningSessionID: "session-456",
		Status:            types.TaskStatusDone,
	}

	s.executor.EXPECT().StopDesktop(ctx, "session-456").Return(nil)
	s.store.EXPECT().ReapWaitingInteractions(ctx, "session-456", types.InteractionStateInterrupted, "task marked done").Return(nil, nil)
	s.store.EXPECT().ListPromptHistoryBySession(ctx, "session-456").Return(nil, nil)

	err := s.orchestrator.handleDone(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestOrchestrationSubscriptionIncludesApprovalHandoffStatuses() {
	s.store.EXPECT().SubscribeForTasks(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, filter *store.SpecTaskSubscriptionFilter, _ func(*types.SpecTask) error) (pubsub.Subscription, error) {
			s.Contains(filter.Statuses, types.TaskStatusSpecApproved)
			s.Contains(filter.Statuses, types.TaskStatusImplementationQueued)
			return nil, fmt.Errorf("stop test loop")
		},
	)
	s.orchestrator.orchestrationInterval = time.Second
	s.orchestrator.wg.Add(1)
	s.orchestrator.orchestrationLoop(context.Background())
}

// Anything that would start a done task's agent again would reopen the task,
// undoing its completion: a turn left waiting (auto-wake) or a message queued
// before completion (queue delivery). A message sent afterwards is kept — that
// is a deliberate request to carry on.
func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_SettlesTheFinishedAgent() {
	ctx := context.Background()
	completedAt := time.Now()
	task := &types.SpecTask{
		ID:                "task-123",
		PlanningSessionID: "session-456",
		Status:            types.TaskStatusDone,
		CompletedAt:       &completedAt,
	}
	before, after := completedAt.Add(-time.Minute), completedAt.Add(time.Minute)

	s.executor.EXPECT().StopDesktop(ctx, "session-456").Return(nil)
	s.store.EXPECT().ReapWaitingInteractions(ctx, "session-456", types.InteractionStateInterrupted, "task marked done").Return(nil, nil)
	s.store.EXPECT().ListPromptHistoryBySession(ctx, "session-456").Return([]*types.PromptHistoryEntry{
		{ID: "queued-before", Status: "pending", CreatedAt: before},
		{ID: "retrying-before", Status: "failed", CreatedAt: before},
		{ID: "sent-before", Status: "sent", CreatedAt: before},
		{ID: "queued-after", Status: "pending", CreatedAt: after},
	}, nil)
	s.store.EXPECT().DeletePromptHistoryEntry(ctx, "queued-before").Return(nil)
	s.store.EXPECT().DeletePromptHistoryEntry(ctx, "retrying-before").Return(nil)

	s.Require().NoError(s.orchestrator.handleDone(ctx, task))
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_DoesNotCleanUpAConcurrentRestoredTask() {
	ctx := context.Background()
	stale := &types.SpecTask{
		ID:                "task-123",
		PlanningSessionID: "session-456",
		Status:            types.TaskStatusDone,
	}
	stored := *stale
	stored.Archived = true
	provider := &fakeProvider{}
	proposals := NewPRProposalService(s.store, provider, nil, "")
	s.orchestrator.SetPRProposals(proposals)

	restoreWriting := make(chan struct{})
	allowRestore := make(chan struct{})
	var restored types.SpecTask
	s.store.EXPECT().GetSpecTask(ctx, stale.ID).Return(&stored, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, task *types.SpecTask) error {
		restored = *task
		close(restoreWriting)
		<-allowRestore
		return nil
	})
	s.store.EXPECT().GetSpecTask(ctx, stale.ID).DoAndReturn(func(context.Context, string) (*types.SpecTask, error) {
		return &restored, nil
	})
	var stops atomic.Int32
	s.executor.EXPECT().StopDesktop(ctx, stale.PlanningSessionID).DoAndReturn(func(context.Context, string) error {
		stops.Add(1)
		return nil
	}).AnyTimes()
	s.store.EXPECT().ReapWaitingInteractions(ctx, stale.PlanningSessionID, types.InteractionStateInterrupted, "task marked done").Return(nil, nil).AnyTimes()
	s.store.EXPECT().ListPromptHistoryBySession(ctx, stale.PlanningSessionID).Return(nil, nil).AnyTimes()

	restoreDone := make(chan error, 1)
	go func() {
		_, _, err := proposals.UnarchiveForAgent(ctx, stale.ID)
		restoreDone <- err
	}()
	<-restoreWriting
	cleanupDone := make(chan error, 1)
	go func() { cleanupDone <- s.orchestrator.handleDone(ctx, stale) }()
	close(allowRestore)

	s.Require().NoError(<-restoreDone)
	s.Require().NoError(<-cleanupDone)
	s.Zero(stops.Load(), "a stale done event must not stop the restored task")
	s.Equal(types.TaskStatusImplementation, restored.Status)
	s.False(restored.Archived)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_SerializesCleanupWithRestore() {
	ctx := context.Background()
	stored := types.SpecTask{
		ID:                "task-123",
		PlanningSessionID: "session-456",
		Status:            types.TaskStatusDone,
	}

	var lockAttempts atomic.Int32
	var wrongLockKey atomic.Bool
	restoreAttempted := make(chan struct{})
	provider := &fakeProvider{onLockAttempt: func(key string) {
		if key != "task:"+stored.ID {
			wrongLockKey.Store(true)
		}
		if lockAttempts.Add(1) == 2 {
			close(restoreAttempted)
		}
	}}
	proposals := NewPRProposalService(s.store, provider, nil, "")
	s.orchestrator.SetPRProposals(proposals)

	var reads atomic.Int32
	s.store.EXPECT().GetSpecTask(ctx, stored.ID).Times(2).DoAndReturn(func(context.Context, string) (*types.SpecTask, error) {
		reads.Add(1)
		current := stored
		return &current, nil
	})
	cleanupStopping := make(chan struct{})
	releaseCleanup := make(chan struct{})
	var cleanupReleased atomic.Bool
	s.executor.EXPECT().StopDesktop(ctx, stored.PlanningSessionID).DoAndReturn(func(context.Context, string) error {
		close(cleanupStopping)
		<-releaseCleanup
		cleanupReleased.Store(true)
		return nil
	})
	s.store.EXPECT().ReapWaitingInteractions(ctx, stored.PlanningSessionID, types.InteractionStateInterrupted, "task marked done").Return(nil, nil)
	s.store.EXPECT().ListPromptHistoryBySession(ctx, stored.PlanningSessionID).Return(nil, nil)
	var restoredBeforeCleanup atomic.Bool
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(func(context.Context, *types.SpecTask) error {
		restoredBeforeCleanup.Store(!cleanupReleased.Load())
		return nil
	})

	cleanupDone := make(chan error, 1)
	go func() { cleanupDone <- s.orchestrator.handleDone(ctx, &stored) }()
	<-cleanupStopping
	if lockAttempts.Load() != 1 {
		close(releaseCleanup)
		s.Require().NoError(<-cleanupDone)
		s.Fail("completion cleanup did not acquire the task lifecycle lock")
		return
	}

	restoreDone := make(chan error, 1)
	go func() {
		_, _, err := proposals.UnarchiveForAgent(ctx, stored.ID)
		restoreDone <- err
	}()
	select {
	case <-restoreAttempted:
	case <-time.After(time.Second):
		close(releaseCleanup)
		s.Require().NoError(<-cleanupDone)
		s.Fail("restore did not attempt the shared task lifecycle lock")
		return
	}
	s.EqualValues(1, reads.Load(), "restore must not reload while completion cleanup holds its lifecycle lock")
	close(releaseCleanup)

	s.Require().NoError(<-cleanupDone)
	s.Require().NoError(<-restoreDone)
	s.False(restoredBeforeCleanup.Load(), "restore must not write until completion cleanup releases its lifecycle lock")
	s.False(wrongLockKey.Load())
	s.EqualValues(2, lockAttempts.Load())
	s.EqualValues(2, reads.Load())
}

func (s *SpecTaskOrchestratorTestSuite) TestPreparingTaskWaitsForAttachmentIngestion() {
	task := &types.SpecTask{
		ID:        "task-preparing",
		Status:    types.TaskStatusPreparing,
		UpdatedAt: time.Now(),
	}

	err := s.orchestrator.processTask(context.Background(), task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestStalePreparingTaskIsReconciledWithOwnedInputs() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:           "task-interrupted",
		Status:       types.TaskStatusPreparing,
		JustDoItMode: true,
		UpdatedAt:    time.Now().Add(-attachmentPreparationTimeout - time.Minute),
		Metadata:     map[string]interface{}{"source": "from-prompt"},
	}
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		task.ID,
		[]types.SpecTaskStatus{types.TaskStatusPreparing},
		types.TaskStatusImplementationFailed,
		gomock.Any(),
	).DoAndReturn(func(_ context.Context, _ string, _ []types.SpecTaskStatus, _ types.SpecTaskStatus, fields map[string]any) (bool, error) {
		metadata, ok := fields["metadata"].(map[string]interface{})
		s.Require().True(ok)
		s.Equal("from-prompt", metadata["source"])
		s.Contains(metadata["error"], "attachment ingestion was interrupted")
		return true, nil
	})

	err := s.orchestrator.processTask(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_KeepAliveSkipsStop() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:                "task-keep-alive",
		PlanningSessionID: "session-keep-alive",
		Status:            types.TaskStatusDone,
		KeepAlive:         true,
	}

	// No StopDesktop expectation — gomock will fail the test if it gets called.
	err := s.orchestrator.handleDone(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_EmptyPlanningSessionSkipsStop() {
	err := s.orchestrator.handleDone(context.Background(), &types.SpecTask{
		ID:     "task-without-session",
		Status: types.TaskStatusDone,
	})
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_AutoArchivesImmediately() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-completed",
		ProjectID: "project-123",
		Status:    types.TaskStatusDone,
	}
	latest := *task

	s.store.EXPECT().GetProject(ctx, task.ProjectID).Return(&types.Project{
		ID:                        task.ProjectID,
		AutoArchiveCompletedTasks: true,
	}, nil)
	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(&latest, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.SpecTask) error {
			s.True(updated.Archived)
			return nil
		},
	)

	err := s.orchestrator.processTask(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleDone_LeavesTaskVisibleWhenAutoArchiveDisabled() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-completed",
		ProjectID: "project-123",
		Status:    types.TaskStatusDone,
	}

	s.store.EXPECT().GetProject(ctx, task.ProjectID).Return(&types.Project{
		ID:                        task.ProjectID,
		AutoArchiveCompletedTasks: false,
	}, nil)

	err := s.orchestrator.processTask(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestStaleArchiveSweepArchivesOnlyInactiveTasks() {
	ctx := context.Background()
	now := time.Now()
	staleTask := &types.SpecTask{
		ID:        "task-stale",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
		CreatedAt: now.Add(-10 * 24 * time.Hour),
	}
	doneTask := &types.SpecTask{
		ID:        "task-done",
		ProjectID: staleTask.ProjectID,
		Status:    types.TaskStatusDone,
		CreatedAt: now.Add(-10 * 24 * time.Hour),
	}
	latest := *staleTask
	s.orchestrator.containerExecutor = nil

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		SortBy: "last_message",
	}).Return([]*types.SpecTask{staleTask, doneTask}, nil)
	// Neither task has an agent row beyond "not found", so both read as idle.
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, staleTask.ID).
		Return(nil, fmt.Errorf("wrapped: %w", store.ErrNotFound))
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, doneTask.ID).
		Return(nil, fmt.Errorf("wrapped: %w", store.ErrNotFound))
	s.store.EXPECT().GetProject(ctx, staleTask.ProjectID).Return(&types.Project{
		ID:                       staleTask.ProjectID,
		ArchiveStaleTasksEnabled: true,
		ArchiveStaleTasksDays:    6,
	}, nil)
	s.store.EXPECT().GetSpecTask(ctx, staleTask.ID).Return(&latest, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.SpecTask) error {
			s.Equal(staleTask.ID, updated.ID)
			s.True(updated.Archived)
			return nil
		},
	)

	s.orchestrator.staleArchiveSweep(ctx)
}

// An abandoned implementation task (no running agent, no activity) must be
// archived by the sweep; a live one, or one whose desktop is booting, must not. This is the accumulation the
// reaper could never clear, because implementation was exempt by status.
func (s *SpecTaskOrchestratorTestSuite) TestStaleArchiveSweep_ArchivesAbandonedImplementation() {
	ctx := context.Background()
	now := time.Now()
	projectID := "project-impl"

	abandoned := &types.SpecTask{
		ID:        "task-abandoned",
		ProjectID: projectID,
		Status:    types.TaskStatusImplementation,
		CreatedAt: now.Add(-30 * 24 * time.Hour),
	}
	running := &types.SpecTask{
		ID:        "task-running",
		ProjectID: projectID,
		Status:    types.TaskStatusImplementation,
		CreatedAt: now.Add(-30 * 24 * time.Hour),
	}
	booting := &types.SpecTask{
		ID:                "task-booting",
		ProjectID:         projectID,
		Status:            types.TaskStatusImplementation,
		CreatedAt:         now.Add(-30 * 24 * time.Hour),
		PlanningSessionID: "ses-booting",
	}
	latest := *abandoned
	s.orchestrator.containerExecutor = nil

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		SortBy: "last_message",
	}).Return([]*types.SpecTask{abandoned, running, booting}, nil)
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, abandoned.ID).
		Return(&types.SpecTaskExternalAgent{Status: "stopped"}, nil)
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, running.ID).
		Return(&types.SpecTaskExternalAgent{Status: "running"}, nil)
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, booting.ID).
		Return(nil, store.ErrNotFound)
	s.store.EXPECT().GetSession(ctx, booting.PlanningSessionID).
		Return(&types.Session{Metadata: types.SessionMetadata{ExternalAgentStatus: "starting"}}, nil)
	s.store.EXPECT().GetProject(ctx, projectID).Return(&types.Project{
		ID:                       projectID,
		ArchiveStaleTasksEnabled: true,
		ArchiveStaleTasksDays:    6,
	}, nil).Times(1)
	s.store.EXPECT().GetSpecTask(ctx, abandoned.ID).Return(&latest, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.SpecTask) error {
			s.Equal(abandoned.ID, updated.ID, "only the abandoned task is archived")
			s.True(updated.Archived)
			return nil
		},
	)

	s.orchestrator.staleArchiveSweep(ctx)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_SkipsWhenStaleEvent() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	latestTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedSpecGeneration,
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_RespectsPlanningLimit() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	latestTask := &types.SpecTask{
		ID:           "task-123",
		ProjectID:    "project-123",
		Status:       types.TaskStatusBacklog,
		JustDoItMode: false,
	}

	project := &types.Project{
		ID:                    "project-123",
		AutoStartBacklogTasks: true,
		Metadata: types.ProjectMetadata{
			BoardSettings: &types.BoardSettings{
				WIPLimits: types.WIPLimits{
					Planning: 1,
				},
			},
		},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		{ID: "task-existing", Status: types.TaskStatusSpecGeneration},
		latestTask,
	}, nil)

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

// Review capacity is now gated on the Review column's OWN limit
// (reviewCount >= reviewLimit), not the sum of planning+review. A Review column
// at its limit blocks backlog tasks from entering planning; one planning task in
// flight no longer counts against the review limit.
func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_SkipsWhenReviewColumnFull() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}
	latestTask := &types.SpecTask{
		ID:        eventTask.ID,
		ProjectID: eventTask.ProjectID,
		Status:    types.TaskStatusBacklog,
	}
	project := &types.Project{
		ID:                    eventTask.ProjectID,
		AutoStartBacklogTasks: true,
		Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
			WIPLimits: types.WIPLimits{Planning: 3, Review: 2},
		}},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	// Review column at its limit (2) → no review capacity → stay in backlog.
	// No UpdateSpecTask expectation: gomock fails if the task is progressed.
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		{ID: "review-1", Status: types.TaskStatusSpecReview},
		{ID: "review-2", Status: types.TaskStatusSpecRevision},
		latestTask,
	}, nil)

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
	s.Equal(types.TaskStatusBacklog, latestTask.Status)
}

// Regression for Problem 2: previously a single planning task + empty Review
// column tripped `planningCount+reviewCount >= reviewLimit` and wrongly blocked
// the backlog task. With the fix (independent limits) it must progress into
// queued_spec_generation.
func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_ProgressesWithPlanningInFlightAndReviewEmpty() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}
	latestTask := &types.SpecTask{
		ID:        eventTask.ID,
		ProjectID: eventTask.ProjectID,
		Status:    types.TaskStatusBacklog,
		CreatedBy: "creator",
	}
	project := &types.Project{
		ID:                    eventTask.ProjectID,
		AutoStartBacklogTasks: true,
		Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
			WIPLimits: types.WIPLimits{Planning: 3, Review: 2},
		}},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		{ID: "planning", Status: types.TaskStatusSpecGeneration},
		latestTask,
	}, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, task *types.SpecTask) error {
		s.Equal(types.TaskStatusQueuedSpecGeneration, task.Status)
		s.Equal("creator", task.AssigneeID)
		s.Equal("creator", task.PlanningStartedBy)
		return nil
	})

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_RespectsImplementationLimitForJustDoIt() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	latestTask := &types.SpecTask{
		ID:           "task-123",
		ProjectID:    "project-123",
		Status:       types.TaskStatusBacklog,
		JustDoItMode: true,
	}

	project := &types.Project{
		ID:                    "project-123",
		AutoStartBacklogTasks: true,
		Metadata: types.ProjectMetadata{
			BoardSettings: &types.BoardSettings{
				WIPLimits: types.WIPLimits{
					Implementation: 1,
				},
			},
		},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		{ID: "task-existing", Status: types.TaskStatusQueuedImplementation},
		latestTask,
	}, nil)

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_SkipsWhenDependencyNotDone() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	latestTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	project := &types.Project{
		ID:                    "project-123",
		AutoStartBacklogTasks: true,
	}

	latestTaskWithDependencies := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
		DependsOn: []types.SpecTask{
			{ID: "dep-1", Status: types.TaskStatusImplementation},
		},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		latestTaskWithDependencies,
	}, nil)

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_SkipsWhenDependencyNotFullyLoaded() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	latestTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	project := &types.Project{
		ID:                    "project-123",
		AutoStartBacklogTasks: true,
	}

	latestTaskWithDependencies := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
		DependsOn: []types.SpecTask{
			{ID: "dep-1"},
		},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		latestTaskWithDependencies,
	}, nil)

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleBacklog_ProgressesWhenDependencyArchived() {
	ctx := context.Background()
	eventTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	latestTask := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
	}

	project := &types.Project{
		ID:                    "project-123",
		AutoStartBacklogTasks: true,
	}

	latestTaskWithDependencies := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusBacklog,
		DependsOn: []types.SpecTask{
			{ID: "dep-1", Status: types.TaskStatusImplementation, Archived: true},
		},
	}

	s.store.EXPECT().GetSpecTask(ctx, eventTask.ID).Return(latestTask, nil)
	s.store.EXPECT().GetProject(ctx, eventTask.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     eventTask.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		latestTaskWithDependencies,
	}, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, task *types.SpecTask) error {
		s.Equal(types.TaskStatusQueuedSpecGeneration, task.Status)
		return nil
	})

	err := s.orchestrator.handleBacklog(ctx, eventTask)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleQueuedSpecGeneration_SkipsWhenDependencyNotDone() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-123",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedSpecGeneration,
		DependsOn: []types.SpecTask{
			{ID: "dep-1", Status: types.TaskStatusImplementation},
		},
	}

	err := s.orchestrator.handleQueuedSpecGeneration(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleQueuedSpecGeneration_RespectsReviewCapacity() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-queued",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedSpecGeneration,
	}
	project := &types.Project{
		ID: task.ProjectID,
		Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
			WIPLimits: types.WIPLimits{Planning: 3, Review: 2},
		}},
	}

	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
	s.store.EXPECT().GetProject(ctx, task.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{ProjectID: task.ProjectID}).Return([]*types.SpecTask{
		{ID: "review-1", Status: types.TaskStatusSpecReview},
		{ID: "review-2", Status: types.TaskStatusSpecReview},
		task,
	}, nil)

	err := s.orchestrator.handleQueuedSpecGeneration(ctx, task)
	s.Require().NoError(err)
	s.Equal(types.TaskStatusQueuedSpecGeneration, task.Status)
}

// The planning limit is now effective (Problem 2): with the Planning column at
// its limit, a queued task stays queued regardless of Review. Previously the
// summed formula meant the review reservation always tripped first and this
// limit was dead.
func (s *SpecTaskOrchestratorTestSuite) TestHandleQueuedSpecGeneration_RespectsPlanningLimit() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-queued",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedSpecGeneration,
	}
	project := &types.Project{
		ID: task.ProjectID,
		Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
			WIPLimits: types.WIPLimits{Planning: 2, Review: 2},
		}},
	}

	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
	s.store.EXPECT().GetProject(ctx, task.ProjectID).Return(project, nil)
	// 2 tasks generating specs == planning limit, empty Review → stay queued.
	// No UpdateSpecTask expectation: gomock fails if the task is progressed.
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{ProjectID: task.ProjectID}).Return([]*types.SpecTask{
		{ID: "gen-1", Status: types.TaskStatusSpecGeneration},
		{ID: "gen-2", Status: types.TaskStatusSpecGeneration},
		task,
	}, nil)

	err := s.orchestrator.handleQueuedSpecGeneration(ctx, task)
	s.Require().NoError(err)
	s.Equal(types.TaskStatusQueuedSpecGeneration, task.Status)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleQueuedImplementation_SkipsWhenDependencyNotDone() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-456",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedImplementation,
		DependsOn: []types.SpecTask{
			{ID: "dep-2", Status: types.TaskStatusSpecGeneration},
		},
	}

	err := s.orchestrator.handleQueuedImplementation(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleQueuedImplementation_RespectsImplementationLimit() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-queued",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedImplementation,
	}
	project := &types.Project{
		ID: task.ProjectID,
		Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
			WIPLimits: types.WIPLimits{Implementation: 1},
		}},
	}

	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
	s.store.EXPECT().GetProject(ctx, task.ProjectID).Return(project, nil)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     task.ProjectID,
		WithDependsOn: true,
	}).Return([]*types.SpecTask{
		{ID: "active", Status: types.TaskStatusImplementation},
		task,
	}, nil)

	err := s.orchestrator.handleQueuedImplementation(ctx, task)
	s.Require().NoError(err)
	s.Equal(types.TaskStatusQueuedImplementation, task.Status)
}

// An archived task that is still queued must not be started when a WIP slot
// frees up: archiving a queued task has no sandbox to stop, so starting it
// later leaks a running desktop nobody is looking at.
func (s *SpecTaskOrchestratorTestSuite) TestQueuedHandlers_SkipArchivedTasks() {
	ctx := context.Background()
	for _, tc := range []struct {
		status types.SpecTaskStatus
		handle func(context.Context, *types.SpecTask) error
	}{
		{types.TaskStatusQueuedImplementation, s.orchestrator.handleQueuedImplementation},
		{types.TaskStatusQueuedSpecGeneration, s.orchestrator.handleQueuedSpecGeneration},
		{types.TaskStatusBacklog, s.orchestrator.handleBacklog},
	} {
		task := &types.SpecTask{ID: "task-archived-" + string(tc.status), ProjectID: "project-123", Status: tc.status, Archived: true}
		s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)

		err := tc.handle(ctx, task)
		s.Require().NoError(err)
		s.Equal(tc.status, task.Status)
	}
}

type countingSpecTaskWorkflowService struct {
	justDoItStarts atomic.Int32
}

func (s *countingSpecTaskWorkflowService) StartSpecGeneration(context.Context, *types.SpecTask) {}

func (s *countingSpecTaskWorkflowService) StartJustDoItMode(context.Context, *types.SpecTask) {
	s.justDoItStarts.Add(1)
}

func (s *countingSpecTaskWorkflowService) ApproveSpecs(context.Context, *types.SpecTask) error {
	return nil
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleQueuedImplementation_ClaimsAcrossOrchestrators() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-jdi-race",
		ProjectID: "project-123",
		Status:    types.TaskStatusQueuedImplementation,
	}
	project := &types.Project{ID: task.ProjectID}
	workflow := &countingSpecTaskWorkflowService{}

	newTaskSnapshot := func() *types.SpecTask {
		copy := *task
		return &copy
	}

	s.store.EXPECT().GetSpecTask(ctx, task.ID).
		DoAndReturn(func(context.Context, string) (*types.SpecTask, error) {
			return newTaskSnapshot(), nil
		}).Times(2)
	s.store.EXPECT().GetProject(ctx, task.ProjectID).Return(project, nil).Times(2)
	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     task.ProjectID,
		WithDependsOn: true,
	}).DoAndReturn(func(context.Context, *types.SpecTaskFilters) ([]*types.SpecTask, error) {
		return []*types.SpecTask{newTaskSnapshot()}, nil
	}).Times(2)
	s.store.EXPECT().GetSystemSettings(ctx).Return(&types.SystemSettings{}, nil).Times(2)
	// An unlimited runner makes the sandbox-capacity gate a no-op, so this test
	// keeps exercising only the WIP-claim race.
	s.store.EXPECT().ListSandboxInstances(ctx).Return([]*types.SandboxInstance{
		{Status: "online", LastSeen: time.Now(), MaxSandboxes: -1},
	}, nil).AnyTimes()

	var claimAttempts atomic.Int32
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		task.ID,
		[]types.SpecTaskStatus{types.TaskStatusQueuedImplementation},
		types.TaskStatusImplementation,
		nil,
	).DoAndReturn(func(context.Context, string, []types.SpecTaskStatus, types.SpecTaskStatus, map[string]any) (bool, error) {
		return claimAttempts.Add(1) == 1, nil
	}).Times(2)

	first := &SpecTaskOrchestrator{store: s.store, specTaskService: workflow}
	second := &SpecTaskOrchestrator{store: s.store, specTaskService: workflow}

	var callers sync.WaitGroup
	errs := make(chan error, 2)
	for _, orchestrator := range []*SpecTaskOrchestrator{first, second} {
		callers.Add(1)
		go func(orchestrator *SpecTaskOrchestrator) {
			defer callers.Done()
			errs <- orchestrator.handleQueuedImplementation(ctx, newTaskSnapshot())
		}(orchestrator)
	}
	callers.Wait()
	close(errs)
	for err := range errs {
		s.Require().NoError(err)
	}
	first.wg.Wait()
	second.wg.Wait()

	s.Equal(int32(2), claimAttempts.Load())
	s.Equal(int32(1), workflow.justDoItStarts.Load())
}

// handleQueuedImplementation claims the WIP slot before launching the agent, so
// an API restart in that window leaves a task holding a slot it never used.
func (s *SpecTaskOrchestratorTestSuite) TestHandleImplementation_RequeuesStrandedReservation() {
	ctx := context.Background()
	stranded := time.Now().Add(-implementationLaunchGrace - time.Minute)
	task := &types.SpecTask{
		ID:              "task-stranded",
		ProjectID:       "project-123",
		Status:          types.TaskStatusImplementation,
		StatusUpdatedAt: &stranded,
	}

	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, updated *types.SpecTask) error {
			s.Equal(types.TaskStatusQueuedImplementation, updated.Status)
			return nil
		},
	)

	s.Require().NoError(s.orchestrator.handleImplementation(ctx, task))
}

// A task that actually launched owns its slot legitimately, however long it runs.
func (s *SpecTaskOrchestratorTestSuite) TestHandleImplementation_LeavesLaunchedTaskAlone() {
	ctx := context.Background()
	old := time.Now().Add(-24 * time.Hour)
	task := &types.SpecTask{
		ID:                "task-running",
		ProjectID:         "project-123",
		Status:            types.TaskStatusImplementation,
		StatusUpdatedAt:   &old,
		StartedAt:         &old,
		BranchName:        "feat/something",
		PlanningSessionID: "ses_123",
	}

	s.Require().NoError(s.orchestrator.handleImplementation(ctx, task))
	s.Equal(types.TaskStatusImplementation, task.Status)
}

// The grace period keeps the reclaim from racing a launch that is still writing.
func (s *SpecTaskOrchestratorTestSuite) TestHandleImplementation_WaitsOutTheLaunchGrace() {
	ctx := context.Background()
	justReserved := time.Now()
	task := &types.SpecTask{
		ID:              "task-launching",
		ProjectID:       "project-123",
		Status:          types.TaskStatusImplementation,
		StatusUpdatedAt: &justReserved,
	}

	s.Require().NoError(s.orchestrator.handleImplementation(ctx, task))
	s.Equal(types.TaskStatusImplementation, task.Status)
}

// Note: These are simplified unit tests focusing on testable functions
// Full integration tests with store/wolf mocking should be in integration test suite

func TestBuildPlanningPrompt_MultiRepo(t *testing.T) {
	ctrl := gomock.NewController(t)

	store := store.NewMockStore(ctrl)
	orchestrator := &SpecTaskOrchestrator{
		testMode: true,
		store:    store,
	}

	store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return([]*types.GitRepository{}, nil)

	// Task with multiple repositories
	task := &types.SpecTask{
		ID:             "spec_multi_repo",
		OriginalPrompt: "Add authentication feature with microservices architecture",
	}

	app := &types.App{
		Config: types.AppConfig{
			Helix: types.AppHelixConfig{
				Assistants: []types.AssistantConfig{{
					SystemPrompt: "You are a planning agent",
				}},
			},
		},
	}

	// Build prompt
	prompt := orchestrator.buildPlanningPrompt(task, app)

	// Verify prompt contains key elements
	assert.Contains(t, prompt, "Add authentication feature") // Original prompt
	assert.Contains(t, prompt, "helix-specs")                // Worktree setup
	assert.Contains(t, prompt, "requirements.md")            // Design doc files
	assert.Contains(t, prompt, "tasks.md")                   // Task list
	assert.Contains(t, prompt, "task-metadata.json")         // Metadata extraction

	// Note: Repo-specific git clone commands require a mock store with GetProjectRepositories
	// This test verifies basic prompt structure without repos
}

func TestBuildPlanningPrompt_NoRepos(t *testing.T) {
	ctrl := gomock.NewController(t)

	store := store.NewMockStore(ctrl)
	orchestrator := &SpecTaskOrchestrator{
		testMode: true,
		store:    store,
	}

	store.EXPECT().ListGitRepositories(gomock.Any(), gomock.Any()).Return([]*types.GitRepository{}, nil)

	task := &types.SpecTask{
		ID:             "spec_no_repo",
		OriginalPrompt: "Add dark mode toggle",
	}

	app := &types.App{
		Config: types.AppConfig{
			Helix: types.AppHelixConfig{
				Assistants: []types.AssistantConfig{{
					SystemPrompt: "Planning agent",
				}},
			},
		},
	}

	prompt := orchestrator.buildPlanningPrompt(task, app)

	// Should still generate valid prompt
	assert.Contains(t, prompt, "Add dark mode toggle")
	assert.Contains(t, prompt, "helix-specs")
	assert.Contains(t, prompt, "requirements.md")
}

// TestPlanningQueueReason is the table-driven test for the extracted pure gate
// function. It is the single source of truth shared by the orchestrator and the
// read handlers, so it must cover every block cause and the not-blocked case.
func TestPlanningQueueReason(t *testing.T) {
	proj := func(planning, review int) *types.Project {
		return &types.Project{Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
			WIPLimits: types.WIPLimits{Planning: planning, Review: review},
		}}}
	}
	queued := &types.SpecTask{ID: "t1", ProjectID: "p1", Status: types.TaskStatusQueuedSpecGeneration}

	tests := []struct {
		name         string
		project      *types.Project
		projectTasks []*types.SpecTask
		task         *types.SpecTask
		wantEmpty    bool
		wantContains string
	}{
		{
			name:    "not blocked - capacity available",
			project: proj(3, 2),
			projectTasks: []*types.SpecTask{
				{ID: "a", Status: types.TaskStatusSpecGeneration},
				{ID: "b", Status: types.TaskStatusSpecReview},
				queued,
			},
			task:      queued,
			wantEmpty: true,
		},
		{
			name:    "planning full",
			project: proj(3, 2),
			projectTasks: []*types.SpecTask{
				{ID: "a", Status: types.TaskStatusSpecGeneration},
				{ID: "b", Status: types.TaskStatusSpecGeneration},
				{ID: "c", Status: types.TaskStatusSpecGeneration},
				queued,
			},
			task:         queued,
			wantContains: "planning capacity",
		},
		{
			name:    "review full",
			project: proj(3, 2),
			projectTasks: []*types.SpecTask{
				{ID: "r1", Status: types.TaskStatusSpecReview},
				{ID: "r2", Status: types.TaskStatusSpecRevision},
				queued,
			},
			task:         queued,
			wantContains: "review capacity",
		},
		{
			name:    "dependency blocked names the blocking task",
			project: proj(3, 2),
			projectTasks: []*types.SpecTask{
				{ID: "dep-1", Name: "Login flow", Status: types.TaskStatusImplementation},
			},
			task: &types.SpecTask{ID: "t2", ProjectID: "p1", Status: types.TaskStatusQueuedSpecGeneration,
				DependsOn: []types.SpecTask{{ID: "dep-1", Status: types.TaskStatusImplementation}}},
			wantContains: "Login flow",
		},
		{
			// Problem 2 regression: 2 planning (< limit 3) + empty Review must NOT
			// block. The old summed formula (planningCount+reviewCount >= reviewLimit)
			// blocked here because 2 >= 2.
			name:    "planning limit no longer dead",
			project: proj(3, 2),
			projectTasks: []*types.SpecTask{
				{ID: "a", Status: types.TaskStatusSpecGeneration},
				{ID: "b", Status: types.TaskStatusSpecGeneration},
				queued,
			},
			task:      queued,
			wantEmpty: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := PlanningQueueReason(tt.project, tt.projectTasks, tt.task)
			if tt.wantEmpty {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tt.wantContains)
			}
		})
	}
}

func TestImplementationQueueReason(t *testing.T) {
	project := &types.Project{Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
		WIPLimits: types.WIPLimits{Implementation: 2},
	}}}
	queued := &types.SpecTask{ID: "t1", ProjectID: "p1", Status: types.TaskStatusQueuedImplementation}

	tests := []struct {
		name         string
		projectTasks []*types.SpecTask
		task         *types.SpecTask
		wantEmpty    bool
		wantContains string
	}{
		{
			name: "capacity available",
			projectTasks: []*types.SpecTask{
				{ID: "a", Status: types.TaskStatusImplementation},
				queued,
			},
			task:      queued,
			wantEmpty: true,
		},
		{
			name: "implementation full",
			projectTasks: []*types.SpecTask{
				{ID: "a", Status: types.TaskStatusImplementation},
				{ID: "b", Status: types.TaskStatusImplementationQueued},
				queued,
			},
			task:         queued,
			wantContains: "implementation capacity",
		},
		{
			name: "dependency blocked",
			projectTasks: []*types.SpecTask{
				{ID: "dep-1", Name: "API migration", Status: types.TaskStatusImplementation},
			},
			task: &types.SpecTask{
				ID: "t2", ProjectID: "p1", Status: types.TaskStatusQueuedImplementation,
				DependsOn: []types.SpecTask{{ID: "dep-1", Status: types.TaskStatusImplementation}},
			},
			wantContains: "API migration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ImplementationQueueReason(project, tt.projectTasks, tt.task, types.DefaultFreeImplementationTasks)
			if tt.wantEmpty {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tt.wantContains)
			}
		})
	}
}

func TestImplementationQueueReasonUsesPlanDefaultAndProjectOverride(t *testing.T) {
	queued := &types.SpecTask{ID: "queued", Status: types.TaskStatusQueuedImplementation}
	tasks := make([]*types.SpecTask, 29)
	for i := range tasks {
		tasks[i] = &types.SpecTask{Status: types.TaskStatusImplementation}
	}

	assert.Empty(t, ImplementationQueueReason(&types.Project{}, tasks, queued, types.DefaultProImplementationTasks))
	tasks = append(tasks, &types.SpecTask{Status: types.TaskStatusImplementation})
	assert.Contains(t, ImplementationQueueReason(&types.Project{}, tasks, queued, types.DefaultProImplementationTasks), "limit 30")

	project := &types.Project{Metadata: types.ProjectMetadata{BoardSettings: &types.BoardSettings{
		WIPLimits: types.WIPLimits{Implementation: 5},
	}}}
	assert.Contains(t, ImplementationQueueReason(project, tasks[:5], queued, types.DefaultProImplementationTasks), "limit 5")
}

func TestProjectImplementationWIPLimit(t *testing.T) {
	t.Run("pro", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		projectStore := store.NewMockStore(ctrl)
		ctx := context.Background()
		project := &types.Project{OrganizationID: "org_1"}

		projectStore.EXPECT().GetSystemSettings(ctx).Return(&types.SystemSettings{EnforceQuotas: true}, nil)
		projectStore.EXPECT().GetWalletByOrg(ctx, "org_1").Return(&types.Wallet{PlanOverride: types.PlanOverridePro}, nil)
		limit, err := ProjectImplementationWIPLimit(ctx, projectStore, project)
		require.NoError(t, err)
		assert.Equal(t, types.DefaultProImplementationTasks, limit)
	})

	t.Run("quotas disabled", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		projectStore := store.NewMockStore(ctrl)
		ctx := context.Background()

		projectStore.EXPECT().GetSystemSettings(ctx).Return(&types.SystemSettings{}, nil)
		limit, err := ProjectImplementationWIPLimit(ctx, projectStore, &types.Project{OrganizationID: "org_1"})
		require.NoError(t, err)
		assert.Equal(t, types.DefaultFreeImplementationTasks, limit)
	})
}

func TestProImplementationLimitAtOrchestratorBoundaries(t *testing.T) {
	for _, count := range []int{29, 30} {
		t.Run(fmt.Sprintf("backlog_%d", count), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			projectStore := store.NewMockStore(ctrl)
			orchestrator := &SpecTaskOrchestrator{store: projectStore}
			ctx := context.Background()
			task := &types.SpecTask{ID: "task", ProjectID: "project", Status: types.TaskStatusBacklog, JustDoItMode: true}
			project := &types.Project{ID: "project", OrganizationID: "org", AutoStartBacklogTasks: true}
			tasks := make([]*types.SpecTask, count, count+1)
			for i := range tasks {
				tasks[i] = &types.SpecTask{Status: types.TaskStatusImplementation}
			}
			tasks = append(tasks, task)

			projectStore.EXPECT().GetSystemSettings(ctx).Return(&types.SystemSettings{EnforceQuotas: true}, nil)
			projectStore.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
			projectStore.EXPECT().GetProject(ctx, project.ID).Return(project, nil)
			projectStore.EXPECT().ListSpecTasks(ctx, gomock.Any()).Return(tasks, nil)
			projectStore.EXPECT().GetWalletByOrg(ctx, "org").Return(&types.Wallet{PlanOverride: types.PlanOverridePro}, nil)
			if count == 29 {
				projectStore.EXPECT().UpdateSpecTask(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, got *types.SpecTask) error {
					assert.Equal(t, types.TaskStatusQueuedImplementation, got.Status)
					return nil
				})
			}
			require.NoError(t, orchestrator.handleBacklog(ctx, task))
		})

		t.Run(fmt.Sprintf("queued_%d", count), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			projectStore := store.NewMockStore(ctrl)
			workflow := &countingSpecTaskWorkflowService{}
			orchestrator := &SpecTaskOrchestrator{store: projectStore, specTaskService: workflow}
			ctx := context.Background()
			task := &types.SpecTask{ID: "task", ProjectID: "project", Status: types.TaskStatusQueuedImplementation}
			project := &types.Project{ID: "project", OrganizationID: "org"}
			tasks := make([]*types.SpecTask, count, count+1)
			for i := range tasks {
				tasks[i] = &types.SpecTask{Status: types.TaskStatusImplementation}
			}
			tasks = append(tasks, task)

			projectStore.EXPECT().GetSystemSettings(ctx).Return(&types.SystemSettings{EnforceQuotas: true}, nil)
			projectStore.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
			projectStore.EXPECT().GetProject(ctx, project.ID).Return(project, nil)
			projectStore.EXPECT().ListSpecTasks(ctx, gomock.Any()).Return(tasks, nil)
			projectStore.EXPECT().GetWalletByOrg(ctx, "org").Return(&types.Wallet{PlanOverride: types.PlanOverridePro}, nil)
			if count == 29 {
				// Under the plan limit, promotion reaches the sandbox-capacity
				// gate. No runner reports a confirmed cap, so it fails open and
				// this test stays focused on the Pro implementation limit.
				projectStore.EXPECT().ListSandboxInstances(ctx).Return(nil, nil)
				projectStore.EXPECT().TransitionSpecTaskStatus(ctx, task.ID, []types.SpecTaskStatus{types.TaskStatusQueuedImplementation}, types.TaskStatusImplementation, nil).Return(true, nil)
			}
			require.NoError(t, orchestrator.handleQueuedImplementation(ctx, task))
			orchestrator.wg.Wait()
			expectedStarts := int32(0)
			if count == 29 {
				expectedStarts = 1
			}
			assert.Equal(t, expectedStarts, workflow.justDoItStarts.Load())
		})
	}
}

func TestSanitizeForBranchName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"Add User Authentication", "add-user-authentication"},
		{"Fix: API Bug", "fix-api-bug"},
		{"Refactor Payment_System", "refactor-paymentsystem"}, // Underscores removed
		{"Add Dark Mode (UI)", "add-dark-mode-ui"},
		{"Feature #123: New Dashboard", "feature-123-new-dashboard"},
		{"UPPERCASE TEXT", "uppercase-text"},
		{"Multiple   Spaces", "multiple-spaces"},
		{"Special!@#$%Characters", "specialcharacters"},
		{"Task with\nnewline", "task-with-newline"},                         // Newlines become hyphens
		{"Task with\ttab", "task-with-tab"},                                 // Tabs become hyphens
		{"Connect to Azure DevOps\n^ in dialog", "connect-to-azure-devops"}, // Regression test
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := sanitizeForBranchName(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleSpecApproved_SelfHealsNilSpecApproval() {
	ctx := context.Background()
	approvedAt := time.Now()

	// Simulate the broken state: spec_approved status but SpecApproval is nil
	task := &types.SpecTask{
		ID:              "task-stuck",
		ProjectID:       "project-1",
		Status:          types.TaskStatusSpecApproved,
		SpecApprovedBy:  "user-1",
		SpecApprovedAt:  &approvedAt,
		SpecApproval:    nil,
		TaskNumber:      42,
		Name:            "stuck-task",
		CodeAgentConfig: testSpecTaskCodeAgentConfig(),
	}

	// Set up the specTaskService on the orchestrator
	service := NewSpecDrivenTaskService(
		s.store, nil, "test-helix-agent", []string{"test-zed-agent"},
		nil, nil, nil, nil, NewDisabledKoditService(),
	)
	service.SetTestMode(true)
	s.orchestrator.specTaskService = service

	// ApproveSpecs re-reads the task from store
	s.store.EXPECT().GetSpecTask(ctx, "task-stuck").Return(task, nil)
	s.store.EXPECT().GetProject(ctx, "project-1").Return(&types.Project{
		ID:            "project-1",
		DefaultRepoID: "repo-1",
	}, nil)
	s.store.EXPECT().GetGitRepository(ctx, "repo-1").Return(&types.GitRepository{
		ID:            "repo-1",
		DefaultBranch: "main",
	}, nil)
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		"task-stuck",
		gomock.Any(),
		types.TaskStatusImplementationQueued,
		gomock.Any(),
	).Return(true, nil)
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx, "task-stuck", gomock.Any(), types.TaskStatusImplementation, gomock.Any(),
	).Return(true, nil)

	err := s.orchestrator.handleSpecApproved(ctx, task)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestIsDeletedProjectError() {
	assert.True(s.T(), isDeletedProjectError(store.ErrNotFound))
	assert.True(s.T(), isDeletedProjectError(fmt.Errorf("failed to get project: %w", store.ErrNotFound)))

	// Text alone must not classify an unrelated error as a deleted project.
	assert.False(s.T(), isDeletedProjectError(fmt.Errorf("record not found")))
	assert.False(s.T(), isDeletedProjectError(fmt.Errorf("spec approval not found")))
	assert.False(s.T(), isDeletedProjectError(fmt.Errorf("failed to approve specs: spec approval not found")))
	assert.False(s.T(), isDeletedProjectError(fmt.Errorf("default repository not set for project")))
	assert.False(s.T(), isDeletedProjectError(fmt.Errorf("branch not found")))
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessTask_PermanentApprovalConfigErrorFailsTask() {
	ctx := context.Background()

	// Verify processTask dispatches to handleSpecApproved
	task := &types.SpecTask{
		ID:              "task-test",
		ProjectID:       "project-1",
		Status:          types.TaskStatusSpecApproved,
		TaskNumber:      99,
		Name:            "test-task",
		CodeAgentConfig: testSpecTaskCodeAgentConfig(),
	}

	service := NewSpecDrivenTaskService(
		s.store, nil, "test-helix-agent", []string{},
		nil, nil, nil, nil, NewDisabledKoditService(),
	)
	service.SetTestMode(true)
	s.orchestrator.specTaskService = service

	// GetSpecTask returns a task where ApproveSpecs will hit GetProject and fail
	s.store.EXPECT().GetSpecTask(ctx, "task-test").Return(task, nil)
	s.store.EXPECT().GetProject(ctx, "project-1").Return(&types.Project{
		ID:            "project-1",
		DefaultRepoID: "",
	}, nil)

	// A permanent handoff misconfiguration now fails the task instead of
	// returning an error the orchestrator would re-drive every 10s tick.
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		"task-test",
		[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
		types.TaskStatusImplementationFailed,
		gomock.Any(),
	).DoAndReturn(func(_ context.Context, _ string, _ []types.SpecTaskStatus, _ types.SpecTaskStatus, extra map[string]any) (bool, error) {
		meta, ok := extra["metadata"].(map[string]interface{})
		s.Require().True(ok, "metadata field must be set on the failed task")
		assert.Contains(s.T(), fmt.Sprint(meta["error"]), "default repository not set")
		assert.NotEmpty(s.T(), fmt.Sprint(meta["error_timestamp"]))
		return true, nil
	})

	err := s.orchestrator.processTask(ctx, task)
	s.Require().NoError(err, "permanent misconfiguration fails the task, not the tick")
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessTask_TransientApprovalErrorStillSurfaces() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:              "task-transient",
		ProjectID:       "project-1",
		Status:          types.TaskStatusSpecApproved,
		TaskNumber:      7,
		Name:            "transient-task",
		CodeAgentConfig: testSpecTaskCodeAgentConfig(),
	}

	service := NewSpecDrivenTaskService(
		s.store, nil, "test-helix-agent", []string{},
		nil, nil, nil, nil, NewDisabledKoditService(),
	)
	service.SetTestMode(true)
	s.orchestrator.specTaskService = service

	s.store.EXPECT().GetSpecTask(ctx, "task-transient").Return(task, nil)
	// A non-not-found store error is transient: the handoff must keep
	// retrying (error surfaces) and the task must NOT be failed.
	s.store.EXPECT().GetProject(ctx, "project-1").Return(nil, fmt.Errorf("connection refused"))
	s.store.EXPECT().RecordSpecTaskApprovalRetry(
		ctx, task.ID, gomock.Any(),
	).DoAndReturn(func(_ context.Context, _ string, message string) error {
		assert.Contains(s.T(), message, "connection refused")
		return nil
	})

	err := s.orchestrator.processTask(ctx, task)
	s.Require().Error(err)
	assert.Contains(s.T(), err.Error(), "connection refused")
	assert.False(s.T(), IsPermanentApprovalError(err))
}

func (s *SpecTaskOrchestratorTestSuite) TestFailApprovalHandoff_NoOpWhenAlreadyMovedOn() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-raced",
		ProjectID: "project-1",
		Status:    types.TaskStatusSpecApproved,
	}

	// A concurrent transition already claimed the task.
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		"task-raced",
		[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
		types.TaskStatusImplementationFailed,
		gomock.Any(),
	).Return(false, nil)

	err := s.orchestrator.failApprovalHandoff(ctx, task, ErrApprovalDefaultRepoNotFound)
	s.Require().NoError(err)
}

func (s *SpecTaskOrchestratorTestSuite) TestIsPermanentApprovalError_MatchesWrapped() {
	assert.True(s.T(), IsPermanentApprovalError(ErrApprovalNoCodeAgentConfig))
	assert.True(s.T(), IsPermanentApprovalError(ErrApprovalNoPlanningSession))
	// The deleted-repo case wraps the sentinel with the repo id.
	assert.True(s.T(), IsPermanentApprovalError(
		fmt.Errorf("%w: code-kodit-1771951977", ErrApprovalDefaultRepoNotFound),
	))
	assert.True(s.T(), IsPermanentApprovalError(
		fmt.Errorf("failed to approve specs: %w", ErrApprovalNoDefaultBranch),
	))
	assert.True(s.T(), IsPermanentApprovalError(
		fmt.Errorf("task implementation authorization failed: %w", ErrTaskExecutionUnauthorized),
	))

	assert.False(s.T(), IsPermanentApprovalError(store.ErrNotFound))
	assert.False(s.T(), IsPermanentApprovalError(fmt.Errorf("some transient failure")))
	assert.False(s.T(), IsPermanentApprovalError(nil))
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleSpecApproved_ExecutionDenialFailsTask() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:        "task-revoked-access",
		ProjectID: "project-1",
		Status:    types.TaskStatusSpecApproved,
	}
	s.orchestrator.specTaskService = &stubApprovalWorkflowService{
		err: fmt.Errorf("task implementation authorization failed: %w", ErrTaskExecutionUnauthorized),
	}
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		task.ID,
		[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
		types.TaskStatusImplementationFailed,
		gomock.Any(),
	).DoAndReturn(func(_ context.Context, _ string, _ []types.SpecTaskStatus, _ types.SpecTaskStatus, extra map[string]any) (bool, error) {
		metadata := extra["metadata"].(map[string]interface{})
		assert.Contains(s.T(), fmt.Sprint(metadata["error"]), "no longer has project access")
		return true, nil
	})

	s.Require().NoError(s.orchestrator.handleSpecApproved(ctx, task))
}

func (s *SpecTaskOrchestratorTestSuite) TestProjectMissing_CachesPerSweep() {
	ctx := context.Background()
	cache := make(map[string]bool)

	// One miss — the store is consulted exactly once for a repeated project.
	s.store.EXPECT().GetProject(ctx, "project-1").Return(nil, store.ErrNotFound).Times(1)

	assert.True(s.T(), s.orchestrator.projectMissing(ctx, "project-1", cache))
	assert.True(s.T(), s.orchestrator.projectMissing(ctx, "project-1", cache), "cached answer")
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessTasks_NotFoundOnLiveProjectIsNotSilenced() {
	ctx := context.Background()

	// Reproduces the prod incident shape: ApproveSpecs fails with a wrapped
	// ErrNotFound (default repo deleted) while the project itself is alive.
	// The sweep must consult the project and treat the error as a real
	// failure (Error log) rather than a deleted-project skip.
	task := &types.SpecTask{
		ID:        "task-kodit",
		ProjectID: "project-1",
		Status:    types.TaskStatusSpecApproved,
		Name:      "kodit-task",
	}

	s.orchestrator.specTaskService = &stubApprovalWorkflowService{
		err: fmt.Errorf("failed to get default repository: %w", store.ErrNotFound),
	}

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{WithDependsOn: true}).
		Return([]*types.SpecTask{task}, nil)
	s.store.EXPECT().RecordSpecTaskApprovalRetry(ctx, task.ID, gomock.Any()).Return(nil)
	// Once for the error verification — the project exists, so this is a real
	// failure on a live project, not an orphan.
	s.store.EXPECT().GetProject(ctx, "project-1").Return(&types.Project{ID: "project-1"}, nil).Times(1)

	s.orchestrator.processTasks(ctx)
	// No transition expectations: a non-permanent error must not fail the task.
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessTasks_TrueOrphanStaysSilent() {
	ctx := context.Background()

	task := &types.SpecTask{
		ID:        "task-orphan",
		ProjectID: "project-gone",
		Status:    types.TaskStatusSpecApproved,
		Name:      "orphan-task",
	}

	s.orchestrator.specTaskService = &stubApprovalWorkflowService{
		err: fmt.Errorf("failed to get project: %w", store.ErrNotFound),
	}

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{WithDependsOn: true}).
		Return([]*types.SpecTask{task}, nil)
	s.store.EXPECT().RecordSpecTaskApprovalRetry(ctx, task.ID, gomock.Any()).Return(nil)
	s.store.EXPECT().GetProject(ctx, "project-gone").Return(nil, store.ErrNotFound).Times(1)

	s.orchestrator.processTasks(ctx)
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleImplementationQueued_ExecutionDenialFailsTask() {
	ctx := context.Background()

	// The claim already moved this task to implementation_queued; a permanent
	// error on retry must fail it from there, not re-drive it every tick.
	task := &types.SpecTask{
		ID:        "task-iq",
		ProjectID: "project-1",
		Status:    types.TaskStatusImplementationQueued,
	}

	s.orchestrator.specTaskService = &stubApprovalWorkflowService{
		err: fmt.Errorf("task implementation authorization failed: %w", ErrTaskExecutionUnauthorized),
	}

	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		"task-iq",
		[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
		types.TaskStatusImplementationFailed,
		gomock.Any(),
	).DoAndReturn(func(_ context.Context, _ string, _ []types.SpecTaskStatus, _ types.SpecTaskStatus, extra map[string]any) (bool, error) {
		metadata := extra["metadata"].(map[string]interface{})
		assert.Contains(s.T(), fmt.Sprint(metadata["error"]), "no longer has project access")
		return true, nil
	})

	s.Require().NoError(s.orchestrator.handleImplementationQueued(ctx, task))
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleImplementationQueued_RecordsTransientRetry() {
	ctx := context.Background()
	task := &types.SpecTask{ID: "task-iq-transient", Status: types.TaskStatusImplementationQueued}
	s.orchestrator.specTaskService = &stubApprovalWorkflowService{err: fmt.Errorf("database unavailable")}
	s.store.EXPECT().RecordSpecTaskApprovalRetry(ctx, task.ID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ string, message string) error {
			assert.Contains(s.T(), message, "database unavailable")
			return nil
		},
	)

	err := s.orchestrator.handleImplementationQueued(ctx, task)
	s.Require().EqualError(err, "database unavailable")
}

func (s *SpecTaskOrchestratorTestSuite) TestHandleImplementationQueued_ReturnsApprovalAndRetryWriteErrors() {
	ctx := context.Background()
	approvalErr := errors.New("database unavailable")
	recordErr := errors.New("metadata write unavailable")
	task := &types.SpecTask{ID: "task-iq-record-failed", Status: types.TaskStatusImplementationQueued}
	s.orchestrator.specTaskService = &stubApprovalWorkflowService{err: approvalErr}
	s.store.EXPECT().RecordSpecTaskApprovalRetry(ctx, task.ID, gomock.Any()).Return(recordErr)

	err := s.orchestrator.handleImplementationQueued(ctx, task)
	s.Require().ErrorIs(err, approvalErr)
	s.Require().ErrorIs(err, recordErr)
}

func (s *SpecTaskOrchestratorTestSuite) TestMissingPlanningSessionFailsApprovalHandoffFromEveryRetryState() {
	tests := []struct {
		name   string
		status types.SpecTaskStatus
		handle func(context.Context, *types.SpecTask) error
	}{
		{
			name:   "spec approved",
			status: types.TaskStatusSpecApproved,
			handle: s.orchestrator.handleSpecApproved,
		},
		{
			name:   "implementation queued",
			status: types.TaskStatusImplementationQueued,
			handle: s.orchestrator.handleImplementationQueued,
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			ctx := context.Background()
			task := &types.SpecTask{
				ID:        "task-missing-session-" + string(tt.status),
				ProjectID: "project-1",
				Status:    tt.status,
			}
			s.orchestrator.specTaskService = &stubApprovalWorkflowService{
				err: fmt.Errorf("%w: planning session ses_deleted not found", ErrApprovalNoPlanningSession),
			}
			s.store.EXPECT().TransitionSpecTaskStatus(
				ctx,
				task.ID,
				[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
				types.TaskStatusImplementationFailed,
				gomock.Any(),
			).DoAndReturn(func(_ context.Context, _ string, _ []types.SpecTaskStatus, _ types.SpecTaskStatus, extra map[string]any) (bool, error) {
				metadata := extra["metadata"].(map[string]interface{})
				assert.Contains(s.T(), fmt.Sprint(metadata["error"]), "ses_deleted")
				return true, nil
			})

			s.Require().NoError(tt.handle(ctx, task))
		})
	}
}

func (s *SpecTaskOrchestratorTestSuite) TestApproveSpecs_MissingPlanningSessionFailsBeforeClaim() {
	ctx := context.Background()

	// A task with no planning session must fail BEFORE the claim moves it to
	// implementation_queued: after the claim the failure transition can never
	// match (from implementation_queued it would retry forever instead).
	task := &types.SpecTask{
		ID:                "task-noplanning",
		ProjectID:         "project-1",
		Status:            types.TaskStatusSpecApproved,
		TaskNumber:        11,
		Name:              "noplanning-task",
		CodeAgentConfig:   testSpecTaskCodeAgentConfig(),
		PlanningSessionID: "", // the permanent condition
	}

	service := NewSpecDrivenTaskService(
		s.store, nil, "test-helix-agent", []string{},
		nil, nil, nil, nil, NewDisabledKoditService(),
	)
	// NOT test mode: the planning-session validation must run.
	s.orchestrator.specTaskService = service

	s.store.EXPECT().GetSpecTask(ctx, "task-noplanning").Return(task, nil)
	// The only transition: the terminal failure, from spec_approved.
	s.store.EXPECT().TransitionSpecTaskStatus(
		ctx,
		"task-noplanning",
		[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
		types.TaskStatusImplementationFailed,
		gomock.Any(),
	).Return(true, nil)

	err := s.orchestrator.handleSpecApproved(ctx, task)
	s.Require().NoError(err, "missing planning session fails the task before the claim")
}

// stubApprovalWorkflowService injects an ApproveSpecs result without the real
// service's store round-trips.
type stubApprovalWorkflowService struct {
	err error
}

func (s *stubApprovalWorkflowService) StartSpecGeneration(context.Context, *types.SpecTask) {}
func (s *stubApprovalWorkflowService) StartJustDoItMode(context.Context, *types.SpecTask)   {}
func (s *stubApprovalWorkflowService) ApproveSpecs(context.Context, *types.SpecTask) error {
	return s.err
}

// makePullRequestTask returns a task in pull_request status with the given
// number of tracked PRs.
func makePullRequestTask(prCount int) *types.SpecTask {
	prs := make([]types.RepoPR, prCount)
	for i := 0; i < prCount; i++ {
		prs[i] = types.RepoPR{
			RepositoryID: fmt.Sprintf("repo-%d", i+1),
			PRID:         fmt.Sprintf("%d", i+1),
			PRNumber:     i + 1,
			PRState:      "open",
		}
	}
	return &types.SpecTask{
		ID:               "task-pr-1",
		Status:           types.TaskStatusPullRequest,
		RepoPullRequests: prs,
	}
}

func TestPullRequestPollingInterval(t *testing.T) {
	now := time.Date(2026, time.August, 26, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		age  time.Duration
		want time.Duration
	}{
		{name: "new task", age: 29 * time.Minute, want: 30 * time.Second},
		{name: "thirty minutes old", age: 30 * time.Minute, want: 5 * time.Minute},
		{name: "same day", age: 23*time.Hour + 59*time.Minute, want: 5 * time.Minute},
		{name: "one day old", age: 24 * time.Hour, want: time.Hour},
		{name: "older task", age: 7 * 24 * time.Hour, want: time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			startedAt := now.Add(-tt.age)
			task := &types.SpecTask{StatusUpdatedAt: &startedAt}
			assert.Equal(t, tt.want, pullRequestPollingInterval(task, now))
		})
	}
}

func (s *SpecTaskOrchestratorTestSuite) TestPollPullRequestsUsesAgeBasedIntervals() {
	ctx := context.Background()
	now := time.Now()
	recentStarted := now.Add(-10 * time.Minute)
	staleStarted := now.Add(-2 * time.Hour)
	oldStarted := now.Add(-48 * time.Hour)
	recent := makePullRequestTask(1)
	recent.ID = "recent"
	recent.StatusUpdatedAt = &recentStarted
	stale := makePullRequestTask(1)
	stale.ID = "stale"
	stale.StatusUpdatedAt = &staleStarted
	old := makePullRequestTask(1)
	old.ID = "old"
	old.StatusUpdatedAt = &oldStarted

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		Status: types.TaskStatusPullRequest,
	}).Return([]*types.SpecTask{recent, stale, old}, nil)
	s.gitService.EXPECT().GetPullRequest(ctx, "repo-1", "1").Return(nil, fmt.Errorf("upstream unavailable"))
	s.orchestrator.prPollLast = map[string]time.Time{
		"recent": now.Add(-time.Minute),
		"stale":  now.Add(-time.Minute),
		"old":    now.Add(-time.Minute),
	}

	s.orchestrator.pollPullRequests(ctx)

	assert.WithinDuration(s.T(), now, s.orchestrator.prPollLast["recent"], time.Second)
	assert.WithinDuration(s.T(), now.Add(-time.Minute), s.orchestrator.prPollLast["stale"], time.Second)
	assert.WithinDuration(s.T(), now.Add(-time.Minute), s.orchestrator.prPollLast["old"], time.Second)
}

func (s *SpecTaskOrchestratorTestSuite) TestForegroundRefreshCoalescesWithBackgroundPoll() {
	ctx := context.Background()
	task := makePullRequestTask(1)
	startedAt := time.Now().Add(-48 * time.Hour)
	task.StatusUpdatedAt = &startedAt
	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil).Times(2)
	pollStarted := make(chan struct{})
	finishPoll := make(chan struct{})
	s.gitService.EXPECT().GetPullRequest(ctx, "repo-1", "1").DoAndReturn(
		func(context.Context, string, string) (*types.PullRequest, error) {
			close(pollStarted)
			<-finishPoll
			return nil, fmt.Errorf("upstream unavailable")
		},
	)

	backgroundResult := make(chan error, 1)
	go func() {
		_, err := s.orchestrator.pollPullRequestTask(
			ctx,
			task,
			pullRequestPollingInterval(task, time.Now()),
			time.Now(),
		)
		backgroundResult <- err
	}()
	select {
	case <-pollStarted:
	case <-time.After(time.Second):
		s.FailNow("background poll did not start")
	}

	// The viewer request is coalesced while the scheduler's poll is in flight.
	s.Require().NoError(s.orchestrator.RefreshPullRequestStatus(ctx, task.ID))
	close(finishPoll)
	s.Require().NoError(<-backgroundResult)

	// The completed poll also throttles another immediate foreground refresh.
	s.Require().NoError(s.orchestrator.RefreshPullRequestStatus(ctx, task.ID))
}

func (s *SpecTaskOrchestratorTestSuite) TestForegroundRefreshOverridesAgeBasedInterval() {
	ctx := context.Background()
	task := makePullRequestTask(1)
	startedAt := time.Now().Add(-48 * time.Hour)
	task.StatusUpdatedAt = &startedAt
	s.Require().True(s.orchestrator.beginPRPoll(task.ID, time.Minute, time.Now().Add(-5*time.Minute)))
	s.orchestrator.finishPRPoll(task.ID)
	s.store.EXPECT().GetSpecTask(ctx, task.ID).Return(task, nil)
	s.gitService.EXPECT().GetPullRequest(ctx, "repo-1", "1").Return(nil, fmt.Errorf("upstream unavailable"))

	s.Require().NoError(s.orchestrator.RefreshPullRequestStatus(ctx, task.ID))
}

// Regression test for the pod-restart-triggered "wrongly merged" bug.
// Before the fix, if GetPullRequest returned an error for every tracked PR
// in a single poll cycle, the `allMerged` flag stayed at its `true` default
// and the task was incorrectly transitioned to TaskStatusDone with
// MergedToMain=true. Customer-visible as tasks moving from the Pull Request
// kanban column to Merged after Helm upgrades / GitLab transient errors.
func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_AllErrors_StaysInPullRequest() {
	ctx := context.Background()
	task := makePullRequestTask(2)

	gitErr := fmt.Errorf("simulated gitlab 502")
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(nil, gitErr)
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-2", "2").
		Return(nil, gitErr)

	// No UpdateSpecTask expectation — gomock will fail the test if the
	// function tries to persist a transition.
	err := s.orchestrator.processExternalPullRequestStatus(ctx, task)
	s.Require().NoError(err)

	assert.Equal(s.T(), types.TaskStatusPullRequest, task.Status,
		"task must stay in pull_request when every GetPullRequest errors")
	assert.False(s.T(), task.MergedToMain, "MergedToMain must not be set on error")
	assert.Nil(s.T(), task.MergedAt, "MergedAt must not be set on error")
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_PendingFollowUpStaysInPullRequest() {
	ctx := context.Background()
	task := makePullRequestTask(2)
	task.RepoPullRequests[0].PRState = "merged"
	task.RepoPullRequests[1].PRID = ""
	task.RepoPullRequests[1].PRState = "unknown"
	s.gitService.EXPECT().GetPullRequest(ctx, "repo-1", "1").Return(&types.PullRequest{State: types.PullRequestStateMerged}, nil)

	s.Require().NoError(s.orchestrator.processExternalPullRequestStatus(ctx, task))
	s.Equal(types.TaskStatusPullRequest, task.Status)
	s.False(task.MergedToMain)
}

// Merged PRs never complete a task: the agent may have follow-up work, so it
// is told about each merge and asks to finish with mark_task_complete.
func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_AllMerged_StaysOpenAndTellsAgent() {
	ctx := context.Background()
	task := makePullRequestTask(2)

	var messages []string
	prs := NewPRProposalService(s.store, nil, nil, "")
	prs.SetMessageEnqueuer(func(_ context.Context, _ *types.SpecTask, message string, _ string, _ types.TurnProvenance) error {
		messages = append(messages, message)
		return nil
	})
	s.orchestrator.SetPRProposals(prs)

	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{State: types.PullRequestStateMerged}, nil)
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-2", "2").
		Return(&types.PullRequest{State: types.PullRequestStateMerged}, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).Return(nil)

	s.Require().NoError(s.orchestrator.processExternalPullRequestStatus(ctx, task))

	s.Equal(types.TaskStatusPullRequest, task.Status)
	s.Nil(task.CompletedAt)
	s.Require().Len(messages, 2)
	s.Contains(messages[0], "pull request #1 was merged")
	s.Contains(messages[1], "pull request #2 was merged")
	s.Contains(messages[1], "mark_task_complete")

	// Unchanged states on the next poll say nothing new.
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{State: types.PullRequestStateMerged}, nil)
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-2", "2").
		Return(&types.PullRequest{State: types.PullRequestStateMerged}, nil)
	s.Require().NoError(s.orchestrator.processExternalPullRequestStatus(ctx, task))
	s.Len(messages, 2)
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_BackfillsPRMetadata() {
	ctx := context.Background()
	task := makePullRequestTask(2)
	task.RepoPullRequests[1].PRNumber = 0
	task.RepoPullRequests[1].PRURL = ""

	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{Number: 1, State: types.PullRequestStateOpen}, nil)
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-2", "2").
		Return(&types.PullRequest{
			Number: 42,
			URL:    "https://github.com/helixml/helix/pull/42",
			State:  types.PullRequestStateMerged,
		}, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, task).Return(nil)

	err := s.orchestrator.processExternalPullRequestStatus(ctx, task)
	s.Require().NoError(err)

	assert.Equal(s.T(), 42, task.RepoPullRequests[1].PRNumber)
	assert.Equal(s.T(), "https://github.com/helixml/helix/pull/42", task.RepoPullRequests[1].PRURL)
	assert.Equal(s.T(), "merged", task.RepoPullRequests[1].PRState)
	assert.Equal(s.T(), types.TaskStatusPullRequest, task.Status)
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_TerminalCISkipsUnchangedHeadAndPollsNewHead() {
	ctx := context.Background()
	task := makePullRequestTask(1)
	task.RepoPullRequests[0].CIStatus = CIStatusNone
	task.RepoPullRequests[0].CIHeadSHA = "sha-1"

	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{State: types.PullRequestStateOpen, HeadSHA: "sha-1", BaseSHA: "base-sha"}, nil)
	s.gitService.EXPECT().
		GetCIStatus(ctx, "repo-1", "1", "sha-1").
		Return(&types.CIStatus{State: CIStatusPassed}, nil)
	s.gitService.EXPECT().
		GetCIStatus(ctx, "repo-1", "1", "base-sha").
		Return(&types.CIStatus{State: CIStatusPassed}, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, task).Return(nil)
	s.Require().NoError(s.orchestrator.processExternalPullRequestStatus(ctx, task))
	s.Equal("base-sha", task.RepoPullRequests[0].CIBaseSHA)
	s.Equal(CIStatusPassed, task.RepoPullRequests[0].CIBaseStatus)

	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{State: types.PullRequestStateOpen, HeadSHA: "sha-1", BaseSHA: "base-sha"}, nil)
	s.Require().NoError(s.orchestrator.processExternalPullRequestStatus(ctx, task))

	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{State: types.PullRequestStateOpen, HeadSHA: "sha-2", BaseSHA: "base-sha"}, nil)
	s.gitService.EXPECT().
		GetCIStatus(ctx, "repo-1", "1", "sha-2").
		Return(&types.CIStatus{State: CIStatusRunning}, nil)
	s.store.EXPECT().UpdateSpecTask(ctx, task).Return(nil)

	s.Require().NoError(s.orchestrator.processExternalPullRequestStatus(ctx, task))
	s.Equal("sha-2", task.RepoPullRequests[0].CIHeadSHA)
	s.Equal(CIStatusRunning, task.RepoPullRequests[0].CIStatus)
}

func (s *SpecTaskOrchestratorTestSuite) TestCheckTaskForExternalPRActivity_NoPRDoesNotTreatBranchAsMerged() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:         "task-new-branch",
		ProjectID:  "project-1",
		BranchName: "feature/new-task",
		Status:     types.TaskStatusImplementation,
	}

	s.store.EXPECT().GetProject(ctx, "project-1").Return(&types.Project{
		ID:            "project-1",
		DefaultRepoID: "repo-1",
	}, nil)
	s.store.EXPECT().ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{
		ProjectID: "project-1",
	}).Return([]*types.GitRepository{{
		ID:          "repo-1",
		IsExternal:  true,
		ExternalURL: "https://github.com/helixml/helix",
	}}, nil)
	s.gitService.EXPECT().ListPullRequests(ctx, "repo-1").Return(nil, nil)

	err := s.orchestrator.checkTaskForExternalPRActivity(ctx, task, map[string][]*types.PullRequest{})
	s.Require().NoError(err)
	s.Equal(types.TaskStatusImplementation, task.Status)
	s.False(task.MergedToMain)
}

func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_NoTrackedPR_StaysInPullRequest() {
	ctx := context.Background()
	task := &types.SpecTask{
		ID:         "task-no-pr",
		ProjectID:  "proj-1",
		BranchName: "feature/empty",
		Status:     types.TaskStatusPullRequest,
	}

	err := s.orchestrator.processExternalPullRequestStatus(ctx, task)
	s.Require().NoError(err)

	assert.Equal(s.T(), types.TaskStatusPullRequest, task.Status)
	assert.False(s.T(), task.MergedToMain)
}

// Sanity: when one PR is merged but the other errors, we cannot conclude
// "all merged" — task must stay in pull_request until we can re-confirm.
// This is the case where the fix genuinely differs from the pre-fix bug.
func (s *SpecTaskOrchestratorTestSuite) TestProcessExternalPullRequestStatus_MergedPlusError_StaysInPullRequest() {
	ctx := context.Background()
	task := makePullRequestTask(2)

	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-1", "1").
		Return(&types.PullRequest{State: types.PullRequestStateMerged}, nil)
	s.gitService.EXPECT().
		GetPullRequest(ctx, "repo-2", "2").
		Return(nil, fmt.Errorf("simulated gitlab 502"))

	// Persisted because one PR's state flipped from "open" to "merged"
	// in task.RepoPullRequests. But task.Status must stay pull_request.
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).Return(nil)

	err := s.orchestrator.processExternalPullRequestStatus(ctx, task)
	s.Require().NoError(err)

	assert.Equal(s.T(), types.TaskStatusPullRequest, task.Status,
		"task must stay in pull_request when at least one PR errors")
	assert.False(s.T(), task.MergedToMain)
}

func TestShouldArchiveStaleTask(t *testing.T) {
	assert.Equal(t, time.Hour, staleArchiveSweepInterval)

	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time {
		t := now.Add(-d)
		return &t
	}
	proj := func(enabled bool, staleDays int) *types.Project {
		return &types.Project{
			ArchiveStaleTasksEnabled: enabled,
			ArchiveStaleTasksDays:    staleDays,
		}
	}

	tests := []struct {
		name string
		proj *types.Project
		task *types.SpecTask
		want bool
	}{
		{
			name: "stale archiving disabled leaves idle backlog",
			proj: proj(false, 6),
			task: &types.SpecTask{Status: types.TaskStatusBacklog, CreatedAt: now.Add(-30 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "idle backlog past stale window archives",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusBacklog, CreatedAt: now.Add(-10 * 24 * time.Hour)},
			want: true,
		},
		{
			name: "recent backlog stays",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusBacklog, CreatedAt: now.Add(-3 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "recent message resets stale clock",
			proj: proj(true, 6),
			task: &types.SpecTask{
				Status:        types.TaskStatusSpecReview,
				CreatedAt:     now.Add(-30 * 24 * time.Hour),
				LastMessageAt: ago(24 * time.Hour),
			},
			want: false,
		},
		{
			name: "status update resets stale clock",
			proj: proj(true, 6),
			task: &types.SpecTask{
				Status:          types.TaskStatusSpecReview,
				CreatedAt:       now.Add(-30 * 24 * time.Hour),
				StatusUpdatedAt: ago(2 * 24 * time.Hour),
			},
			want: false,
		},
		{
			// A live implementation run is protected by taskIsBusy before this
			// predicate runs, not by the predicate itself.
			name: "abandoned implementation task past stale window archives",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusImplementation, CreatedAt: now.Add(-30 * 24 * time.Hour)},
			want: true,
		},
		{
			name: "recent implementation task stays",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusImplementation, CreatedAt: now.Add(-2 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "recent message keeps an implementation task",
			proj: proj(true, 6),
			task: &types.SpecTask{
				Status:        types.TaskStatusImplementation,
				CreatedAt:     now.Add(-30 * 24 * time.Hour),
				LastMessageAt: ago(24 * time.Hour),
			},
			want: false,
		},
		{
			name: "queued implementation is waiting on the orchestrator",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusImplementationQueued, CreatedAt: now.Add(-30 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "spec generation is waiting on the orchestrator",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusSpecGeneration, CreatedAt: now.Add(-30 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "open pull request never stale",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusPullRequest, CreatedAt: now.Add(-30 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "completed task is handled by event automation",
			proj: proj(true, 6),
			task: &types.SpecTask{Status: types.TaskStatusDone, CreatedAt: now.Add(-30 * 24 * time.Hour)},
			want: false,
		},
		{
			name: "zero day count falls back to default of six",
			proj: proj(true, 0),
			task: &types.SpecTask{Status: types.TaskStatusBacklog, CreatedAt: now.Add(-8 * 24 * time.Hour)},
			want: true,
		},
		{
			name: "zero day count default does not archive seven-day-old idle with recent message",
			proj: proj(true, 0),
			task: &types.SpecTask{
				Status:        types.TaskStatusBacklog,
				CreatedAt:     now.Add(-8 * 24 * time.Hour),
				LastMessageAt: ago(5 * 24 * time.Hour),
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, shouldArchiveStaleTask(tc.proj, tc.task, now))
		})
	}
}

// A task that picked up activity after the sweep listed it must not be
// archived on the strength of the stale listing.
func (s *SpecTaskOrchestratorTestSuite) TestStaleArchiveSweep_SkipsTaskActiveSinceListing() {
	ctx := context.Background()
	now := time.Now()
	projectID := "project-race"

	listed := &types.SpecTask{
		ID:        "task-race",
		ProjectID: projectID,
		Status:    types.TaskStatusImplementation,
		CreatedAt: now.Add(-30 * 24 * time.Hour),
	}
	touched := now
	latest := *listed
	latest.StatusUpdatedAt = &touched
	s.orchestrator.containerExecutor = nil

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{
		SortBy: "last_message",
	}).Return([]*types.SpecTask{listed}, nil)
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, listed.ID).Return(nil, store.ErrNotFound)
	s.store.EXPECT().GetProject(ctx, projectID).Return(&types.Project{
		ID:                       projectID,
		ArchiveStaleTasksEnabled: true,
		ArchiveStaleTasksDays:    6,
	}, nil)
	s.store.EXPECT().GetSpecTask(ctx, listed.ID).Return(&latest, nil)
	s.store.EXPECT().UpdateSpecTask(gomock.Any(), gomock.Any()).Times(0)

	s.orchestrator.staleArchiveSweep(ctx)
}

func (s *SpecTaskOrchestratorTestSuite) TestStaleArchiveSweep_SerializesWithUnarchive() {
	ctx := context.Background()
	now := time.Now()
	listed := &types.SpecTask{
		ID:                "task-race",
		ProjectID:         "project-race",
		PlanningSessionID: "session-race",
		Status:            types.TaskStatusBacklog,
		CreatedAt:         now.Add(-30 * 24 * time.Hour),
	}
	current := *listed

	var lockAttempts atomic.Int32
	var wrongLockKey atomic.Bool
	restoreAttempted := make(chan struct{})
	provider := &fakeProvider{onLockAttempt: func(key string) {
		if key != "task:"+listed.ID {
			wrongLockKey.Store(true)
		}
		if lockAttempts.Add(1) == 2 {
			close(restoreAttempted)
		}
	}}
	proposals := NewPRProposalService(s.store, provider, nil, "")
	s.orchestrator.SetPRProposals(proposals)

	s.store.EXPECT().ListSpecTasks(ctx, &types.SpecTaskFilters{SortBy: "last_message"}).Return([]*types.SpecTask{listed}, nil)
	s.store.EXPECT().GetProject(ctx, listed.ProjectID).Return(&types.Project{
		ID:                       listed.ProjectID,
		ArchiveStaleTasksEnabled: true,
		ArchiveStaleTasksDays:    6,
	}, nil)
	s.store.EXPECT().GetSpecTaskExternalAgent(ctx, listed.ID).Return(nil, store.ErrNotFound).Times(2)
	s.store.EXPECT().GetSession(ctx, listed.PlanningSessionID).Return(&types.Session{
		Metadata: types.SessionMetadata{AgentType: "zed_external", ExternalAgentStatus: "stopped"},
	}, nil).Times(2)

	var stateMu sync.Mutex
	var reads atomic.Int32
	s.store.EXPECT().GetSpecTask(ctx, listed.ID).Times(2).DoAndReturn(func(context.Context, string) (*types.SpecTask, error) {
		reads.Add(1)
		stateMu.Lock()
		defer stateMu.Unlock()
		copy := current
		return &copy, nil
	})
	var writes []bool
	s.store.EXPECT().UpdateSpecTask(ctx, gomock.Any()).Times(2).DoAndReturn(func(_ context.Context, task *types.SpecTask) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		current = *task
		writes = append(writes, task.Archived)
		return nil
	})

	stopEntered := make(chan struct{})
	releaseStop := make(chan struct{})
	s.executor.EXPECT().StopDesktop(ctx, listed.PlanningSessionID).DoAndReturn(func(context.Context, string) error {
		close(stopEntered)
		<-releaseStop
		return nil
	})

	sweepDone := make(chan struct{})
	go func() {
		s.orchestrator.staleArchiveSweep(ctx)
		close(sweepDone)
	}()
	select {
	case <-stopEntered:
	case <-time.After(time.Second):
		s.T().Fatal("archive sweep did not reach agent stop")
	}
	if lockAttempts.Load() != 1 {
		close(releaseStop)
		<-sweepDone
		s.Fail("archive sweep did not acquire the task lifecycle lock")
		return
	}

	restoreDone := make(chan error, 1)
	go func() {
		_, _, err := proposals.UnarchiveForAgent(ctx, listed.ID)
		restoreDone <- err
	}()
	select {
	case <-restoreAttempted:
	case <-time.After(time.Second):
		close(releaseStop)
		<-sweepDone
		s.Fail("unarchive did not attempt the shared task lifecycle lock")
		return
	}
	s.EqualValues(1, reads.Load(), "unarchive must not reload while the archive sweep holds the lifecycle lock")
	close(releaseStop)

	select {
	case <-sweepDone:
	case <-time.After(time.Second):
		s.T().Fatal("archive sweep did not complete")
	}
	select {
	case err := <-restoreDone:
		s.Require().NoError(err)
	case <-time.After(time.Second):
		s.T().Fatal("unarchive did not complete")
	}

	stateMu.Lock()
	defer stateMu.Unlock()
	s.False(current.Archived)
	s.Equal([]bool{true, false}, writes)
	s.False(wrongLockKey.Load())
	s.EqualValues(2, lockAttempts.Load())
	s.EqualValues(2, reads.Load())
}
