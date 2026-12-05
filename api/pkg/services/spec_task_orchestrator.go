package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

//go:generate mockgen -source $GOFILE -destination spec_task_orchestrator_mocks.go -package $GOPACKAGE

// isDeletedProjectError returns true when a task references a deleted project.
// It must not match unrelated domain errors whose text happens to say "not found".
func isDeletedProjectError(err error) bool {
	return errors.Is(err, store.ErrNotFound)
}

// SpecTaskOrchestrator orchestrates SpecTasks through the complete workflow
// Pushes agents through design → approval → implementation
// Manages agent lifecycle and reuses sessions across Helix interactions
type specTaskWorkflowService interface {
	StartSpecGeneration(ctx context.Context, task *types.SpecTask)
	StartJustDoItMode(ctx context.Context, task *types.SpecTask)
	ApproveSpecs(ctx context.Context, task *types.SpecTask) error
}

type SpecTaskOrchestrator struct {
	store                 store.Store
	gitService            GitService
	specTaskService       specTaskWorkflowService
	containerExecutor     ContainerExecutor // Executor for external agent containers
	goldenBuildService    *GoldenBuildService
	attentionService      *AttentionService
	ciNotifier            CINotifier // Delivers ci_passed / ci_failed messages to running agents
	prProposals           *PRProposalService
	stopChan              chan struct{}
	wg                    sync.WaitGroup
	backlogProjectLocks   sync.Map // map[project_id]*sync.Mutex
	orchestrationInterval time.Duration
	prPollInterval        time.Duration // Scheduler tick interval for external PR status (default 30 seconds)
	prPollMu              sync.Mutex
	prPollLast            map[string]time.Time
	prPollInFlight        map[string]struct{}
	testMode              bool
}

const (
	recentPRPollingWindow   = 30 * time.Minute
	stalePRPollingWindow    = 24 * time.Hour
	recentPRPollingInterval = 30 * time.Second
	stalePRPollingInterval  = 5 * time.Minute
	oldPRPollingInterval    = time.Hour

	// staleArchiveSweepInterval controls how often inactive tasks are evaluated.
	// Completed-task archiving is event-driven in handleDone instead.
	staleArchiveSweepInterval = time.Hour
	// defaultArchiveStaleTasksDays is used when a project enabled stale
	// archiving without a configured day count.
	defaultArchiveStaleTasksDays = 6
	attachmentPreparationTimeout = types.SpecTaskInlineAttachmentIngestionTimeout + time.Minute
)

// ContainerExecutor defines the interface for container lifecycle management
type ContainerExecutor interface {
	StartDesktop(ctx context.Context, agent *types.DesktopAgent) (*types.DesktopAgentResponse, error)
	StopDesktop(ctx context.Context, sessionID string) error
	DestroyDesktop(ctx context.Context, sessionID, specTaskID string) error
	// GoldenBuildContainerRunning returns an error when the sandbox's Hydra
	// can't be reached, so callers can tell "gone" from "unknown".
	GoldenBuildContainerRunning(ctx context.Context, sandboxID, sessionID string) (bool, error)
	GetGoldenBuildResult(ctx context.Context, sandboxID, projectID string) (*hydra.GoldenBuildResult, error)
}

// GitService is the subset of GitRepositoryService that the orchestrator uses.
// Extracted so PR-poll logic can be unit-tested with a mocked git backend.
// *GitRepositoryService satisfies this interface in production.
type GitService interface {
	GetPullRequest(ctx context.Context, repoID, prID string) (*types.PullRequest, error)
	GetCIStatus(ctx context.Context, repoID, prID, headSHA string) (*types.CIStatus, error)
	ListPullRequests(ctx context.Context, repoID string) ([]*types.PullRequest, error)
}

// NewSpecTaskOrchestrator creates a new orchestrator
func NewSpecTaskOrchestrator(
	store store.Store,
	gitService GitService,
	specTaskService *SpecDrivenTaskService,
	containerExecutor ContainerExecutor, // Executor for external agent containers
) *SpecTaskOrchestrator {
	return &SpecTaskOrchestrator{
		store:                 store,
		gitService:            gitService,
		specTaskService:       specTaskService,
		containerExecutor:     containerExecutor,
		stopChan:              make(chan struct{}),
		orchestrationInterval: 10 * time.Second, // Check every 10 seconds
		prPollLast:            make(map[string]time.Time),
		prPollInFlight:        make(map[string]struct{}),
		testMode:              false,
	}
}

// SetPRProposals lets the PR poller retry approved proposals and keeps a task
// open while any of its proposals still expects a pull request.
func (o *SpecTaskOrchestrator) SetPRProposals(svc *PRProposalService) {
	o.prProposals = svc
}

// SetTestMode enables/disables test mode
func (o *SpecTaskOrchestrator) SetTestMode(enabled bool) {
	o.testMode = enabled
}

// SetGoldenBuildService sets the golden build service for triggering cache warm-ups on merge.
func (o *SpecTaskOrchestrator) SetGoldenBuildService(svc *GoldenBuildService) {
	o.goldenBuildService = svc
}

// SetAttentionService sets the attention service for emitting human-needed events.
func (o *SpecTaskOrchestrator) SetAttentionService(svc *AttentionService) {
	o.attentionService = svc
}

// SetCINotifier sets the notifier used to deliver CI result messages to a
// running agent. When nil, the orchestrator still tracks CI status on the
// task but skips agent-side messaging (human attention events still fire).
func (o *SpecTaskOrchestrator) SetCINotifier(n CINotifier) {
	o.ciNotifier = n
}

// Start begins the orchestration loop
func (o *SpecTaskOrchestrator) Start(ctx context.Context) error {
	log.Info().Msg("Starting SpecTask orchestrator")

	// Start main orchestration loop
	o.wg.Add(1)
	go o.orchestrationLoop(ctx)

	// Start the scheduler that checks which PR tasks are due for polling.
	o.wg.Add(1)
	go o.prPollLoop(ctx)

	// Start the hourly reconciler for stale-task archive automation.
	o.wg.Add(1)
	go o.staleArchiveLoop(ctx)

	return nil
}

// Run runs the orchestration loops until ctx is cancelled and they have
// returned.
func (o *SpecTaskOrchestrator) Run(ctx context.Context) {
	_ = o.Start(ctx)
	o.wg.Wait()
}

// Stop stops the orchestrator
func (o *SpecTaskOrchestrator) Stop() error {
	log.Info().Msg("Stopping SpecTask orchestrator")
	close(o.stopChan)
	o.wg.Wait()
	return nil
}

// orchestrationLoop is the main loop that processes tasks
func (o *SpecTaskOrchestrator) orchestrationLoop(ctx context.Context) {
	defer o.wg.Done()

	ticker := time.NewTicker(o.orchestrationInterval)
	defer ticker.Stop()

	// Individual task update channel
	taskCh := make(chan *types.SpecTask)

	subscription, err := o.store.SubscribeForTasks(ctx, &store.SpecTaskSubscriptionFilter{
		Statuses: []types.SpecTaskStatus{
			types.TaskStatusPreparing,
			types.TaskStatusBacklog,
			types.TaskStatusQueuedSpecGeneration,
			types.TaskStatusQueuedImplementation,
			types.TaskStatusDone, // For shutdown and immediate auto-archive
		},
	}, func(task *types.SpecTask) error {
		taskCh <- task
		return nil
	})
	if err != nil {
		log.Error().Err(err).Msg("failed to subscribe to tasks")
		return
	}
	defer func() {
		err := subscription.Unsubscribe()
		if err != nil {
			log.Error().Err(err).Msg("failed to unsubscribe from tasks")
		}
	}()

	// Subscribe to failure/PR status transitions to emit attention events.
	// This is separate from the main orchestration subscription because these
	// statuses don't need orchestration — they just need human notification.
	if o.attentionService != nil {
		attentionSub, err := o.store.SubscribeForTasks(ctx, &store.SpecTaskSubscriptionFilter{
			Statuses: []types.SpecTaskStatus{
				types.TaskStatusSpecFailed,
				types.TaskStatusImplementationFailed,
			},
		}, func(task *types.SpecTask) error {
			var eventType types.AttentionEventType
			switch task.Status {
			case types.TaskStatusSpecFailed:
				eventType = types.AttentionEventSpecFailed
			case types.TaskStatusImplementationFailed:
				eventType = types.AttentionEventImplementationFailed
			default:
				return nil
			}
			go func(t *types.SpecTask, et types.AttentionEventType) {
				_, emitErr := o.attentionService.EmitEvent(
					context.Background(),
					et,
					t,
					"", // no qualifier — one event per failure
					nil,
				)
				if emitErr != nil {
					log.Warn().Err(emitErr).
						Str("spec_task_id", t.ID).
						Str("event_type", string(et)).
						Msg("Failed to emit failure attention event")
				}
			}(task, eventType)
			return nil
		})
		if err != nil {
			log.Warn().Err(err).Msg("Failed to subscribe for attention events on failure statuses")
		} else {
			defer func() {
				if err := attentionSub.Unsubscribe(); err != nil {
					log.Warn().Err(err).Msg("Failed to unsubscribe attention event subscription")
				}
			}()
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-o.stopChan:
			return
		case <-ticker.C:
			o.processTasks(ctx)
		case task := <-taskCh:
			err := o.processTask(ctx, task)
			if err != nil {
				log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to process task")
			}
		}
	}
}

// processTasks processes all active tasks
func (o *SpecTaskOrchestrator) processTasks(ctx context.Context) {
	// Periodic cleanup of expired attention events (dismissed > 7 days ago).
	// This runs on every orchestration tick but the query is cheap (indexed).
	if o.attentionService != nil {
		go func() {
			_, err := o.store.CleanupExpiredAttentionEvents(context.Background(), 7*24*time.Hour)
			if err != nil {
				log.Warn().Err(err).Msg("Failed to cleanup expired attention events")
			}
		}()
	}

	// Get all tasks (we'll filter active ones)
	tasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		WithDependsOn: true, // Validate dependencies before processing
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list tasks for orchestration")
		return
	}

	// Filter to only active tasks (PR polling is handled by a separate scheduler)
	activeStatuses := map[types.SpecTaskStatus]bool{
		types.TaskStatusPreparing:            true,
		types.TaskStatusBacklog:              true,
		types.TaskStatusQueuedSpecGeneration: true,
		types.TaskStatusQueuedImplementation: true,
		types.TaskStatusSpecGeneration:       true,
		types.TaskStatusSpecApproved:         true,
		types.TaskStatusSpecReview:           true,
		types.TaskStatusSpecRevision:         true,
		types.TaskStatusImplementationQueued: true,
		types.TaskStatusImplementation:       true,
	}

	// isDeletedProjectError matches any wrapped store.ErrNotFound — including
	// lookups of other entities (a project's deleted default repository, for
	// example) — so cache the real project-existence answer per tick and only
	// silence errors for tasks whose project is actually gone.
	missingProjects := make(map[string]bool)

	for _, task := range tasks {
		if !activeStatuses[task.Status] {
			continue
		}

		err := o.processTask(ctx, task)
		if err != nil {
			// Tasks with deleted projects can never progress — expected, don't
			// spam logs. Everything else (including not-found errors raised by
			// other lookups) is a real failure and must stay visible.
			if isDeletedProjectError(err) && o.projectMissing(ctx, task.ProjectID, missingProjects) {
				log.Trace().
					Err(err).
					Str("task_id", task.ID).
					Str("status", task.Status.String()).
					Msg("Task references deleted project - skipping")
			} else {
				log.Error().
					Err(err).
					Str("task_id", task.ID).
					Str("status", task.Status.String()).
					Msg("Failed to process task")
			}
		}
	}
}

// projectMissing reports whether the task's project row is really gone. The
// cache map is per orchestration tick: tasks sharing a project only pay one
// lookup, and stale answers never outlive the tick.
func (o *SpecTaskOrchestrator) projectMissing(ctx context.Context, projectID string, cache map[string]bool) bool {
	if missing, ok := cache[projectID]; ok {
		return missing
	}
	_, err := o.store.GetProject(ctx, projectID)
	missing := isDeletedProjectError(err)
	cache[projectID] = missing
	return missing
}

// processTask processes a single task through its workflow.
// NOTE TO LLMS: this function should be fast and non blocking, when handling a task avoid long processes
// as it will block the whole orchestration loop. It first needs to change task status and then
// start the goroutine if needed for long running commands.
func (o *SpecTaskOrchestrator) processTask(ctx context.Context, task *types.SpecTask) error {
	// State machine for task workflow
	switch task.Status {
	case types.TaskStatusPreparing:
		return o.handlePreparingTask(ctx, task)
	case types.TaskStatusBacklog:
		return o.handleBacklog(ctx, task)
	case types.TaskStatusQueuedSpecGeneration:
		return o.handleQueuedSpecGeneration(ctx, task)
	case types.TaskStatusQueuedImplementation:
		return o.handleQueuedImplementation(ctx, task)
	case types.TaskStatusSpecGeneration:
		return o.handleSpecGeneration(ctx, task)
	case types.TaskStatusSpecReview:
		return o.handleSpecReview(ctx, task)
	case types.TaskStatusSpecRevision:
		return o.handleSpecRevision(ctx, task)
	case types.TaskStatusSpecApproved:
		return o.handleSpecApproved(ctx, task)
	case types.TaskStatusImplementationQueued:
		return o.handleImplementationQueued(ctx, task)
	case types.TaskStatusImplementation:
		return o.handleImplementation(ctx, task)
	case types.TaskStatusPullRequest:
		return o.handlePullRequest(ctx, task)
	case types.TaskStatusDone:
		return o.handleDone(ctx, task)
	default:
		return nil
	}
}

// handlePreparingTask reconciles a request that died while ingesting inline
// attachments. The task row owns any partial blobs/metadata, and the conditional
// transition cannot overwrite a request that successfully published meanwhile.
func (o *SpecTaskOrchestrator) handlePreparingTask(ctx context.Context, task *types.SpecTask) error {
	lastUpdated := task.UpdatedAt
	if lastUpdated.IsZero() {
		lastUpdated = task.CreatedAt
	}
	if time.Since(lastUpdated) < attachmentPreparationTimeout {
		return nil
	}

	failureStatus := types.TaskStatusSpecFailed
	if task.JustDoItMode {
		failureStatus = types.TaskStatusImplementationFailed
	}
	metadata := make(map[string]interface{}, len(task.Metadata)+2)
	for key, value := range task.Metadata {
		metadata[key] = value
	}
	metadata["error"] = "inline attachment ingestion was interrupted before the task was published"
	metadata["error_timestamp"] = time.Now().Format(time.RFC3339)

	_, err := o.store.TransitionSpecTaskStatus(
		ctx,
		task.ID,
		[]types.SpecTaskStatus{types.TaskStatusPreparing},
		failureStatus,
		map[string]any{"metadata": metadata},
	)
	if err != nil {
		return fmt.Errorf("failed to reconcile interrupted attachment ingestion: %w", err)
	}
	return nil
}

// handleBacklog handles tasks in backlog state - creates external agent and starts planning
func (o *SpecTaskOrchestrator) handleBacklog(ctx context.Context, task *types.SpecTask) error {
	projectLock, err := o.getBacklogProjectLock(task.ProjectID)
	if err != nil {
		return err
	}
	projectLock.Lock()
	defer projectLock.Unlock()

	latestTask, err := o.store.GetSpecTask(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("failed to get latest task: %w", err)
	}

	// An archived task must never be started, however it is queued.
	if latestTask.Status != types.TaskStatusBacklog || latestTask.Archived {
		return nil
	}

	// Check if project has auto-start enabled
	project, err := o.store.GetProject(ctx, latestTask.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	if !project.AutoStartBacklogTasks {
		// Auto-start is disabled - don't process backlog tasks automatically
		log.Trace().
			Str("task_id", latestTask.ID).
			Str("project_id", latestTask.ProjectID).
			Msg("Skipping backlog task - auto-start is disabled for this project")
		return nil
	}

	allProjectTasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     latestTask.ProjectID,
		WithDependsOn: true,
	})
	if err != nil {
		log.Warn().
			Err(err).
			Str("task_id", latestTask.ID).
			Str("project_id", latestTask.ProjectID).
			Msg("Failed to list project tasks for WIP checks")
		return nil
	}

	var latestTaskWithDependencies *types.SpecTask
	for _, projectTask := range allProjectTasks {
		if projectTask.ID == latestTask.ID {
			latestTaskWithDependencies = projectTask
			break
		}
	}
	if latestTaskWithDependencies == nil {
		log.Info().
			Str("task_id", latestTask.ID).
			Str("project_id", latestTask.ProjectID).
			Msg("Skipping backlog task - unable to load task dependencies")
		return nil
	}

	if dependencyReady, blockingDependency := areBacklogDependenciesReady(latestTaskWithDependencies.DependsOn); !dependencyReady {
		log.Info().
			Str("task_id", latestTask.ID).
			Str("project_id", latestTask.ProjectID).
			Str("dependency_task_id", blockingDependency).
			Msg("Skipping backlog task - waiting for dependency task to be done or archived")
		return nil
	}

	implementationDefault := types.DefaultFreeImplementationTasks
	if latestTask.JustDoItMode {
		implementationDefault, err = ProjectImplementationWIPLimit(ctx, o.store, project)
		if err != nil {
			return fmt.Errorf("resolve implementation WIP limit: %w", err)
		}
	}
	planningLimit, reviewLimit, implementationLimit := getProjectWIPLimits(project, implementationDefault)
	planningCount := countTasksByStatus(allProjectTasks,
		types.TaskStatusQueuedSpecGeneration,
		types.TaskStatusSpecGeneration,
	)
	reviewCount := countTasksByStatus(allProjectTasks,
		types.TaskStatusSpecReview,
		types.TaskStatusSpecRevision,
		types.TaskStatusSpecApproved,
	)
	implementationCount := countTasksByStatus(allProjectTasks,
		types.TaskStatusQueuedImplementation,
		types.TaskStatusImplementationQueued,
		types.TaskStatusImplementation,
	)

	if latestTask.JustDoItMode {
		if implementationCount >= implementationLimit {
			log.Info().
				Str("task_id", latestTask.ID).
				Str("project_id", latestTask.ProjectID).
				Int("implementation_count", implementationCount).
				Int("wip_limit", implementationLimit).
				Msg("Skipping backlog task - implementation column at WIP limit")
			return nil
		}
	} else {
		if planningCount >= planningLimit {
			log.Info().
				Str("task_id", latestTask.ID).
				Str("project_id", latestTask.ProjectID).
				Int("planning_count", planningCount).
				Int("wip_limit", planningLimit).
				Msg("Skipping backlog task - planning column at WIP limit")
			return nil
		}
		if reviewCount >= reviewLimit {
			log.Info().
				Str("task_id", latestTask.ID).
				Str("project_id", latestTask.ProjectID).
				Int("planning_count", planningCount).
				Int("review_count", reviewCount).
				Int("wip_limit", reviewLimit).
				Msg("Skipping backlog task - no review capacity available")
			return nil
		}
	}

	log.Info().
		Str("task_id", latestTask.ID).
		Msg("Auto-starting SpecTask planning phase")

	// Delegate to the canonical StartSpecGeneration implementation
	// This ensures both explicit start and auto-start use the same code path
	// Auto-start doesn't have user browser context, so pass empty options
	// o.specTaskService.StartSpecGeneration(ctx, latestTask)
	now := time.Now()
	if latestTask.JustDoItMode {
		latestTask.Status = types.TaskStatusQueuedImplementation
	} else {
		latestTask.Status = types.TaskStatusQueuedSpecGeneration
	}
	// Project auto-start has no request actor. An explicit backlog assignee is
	// the intended operator; otherwise the creator is the user on whose behalf
	// the project starts the task.
	if latestTask.AssigneeID == "" {
		latestTask.AssigneeID = latestTask.CreatedBy
	}
	latestTask.PlanningStartedBy = latestTask.AssigneeID
	latestTask.StatusUpdatedAt = &now

	err = o.store.UpdateSpecTask(ctx, latestTask)
	if err != nil {
		return fmt.Errorf("failed to update task status: %w", err)
	}

	return nil
}

func areBacklogDependenciesReady(dependencies []types.SpecTask) (bool, string) {
	for _, dependency := range dependencies {
		if dependency.ID == "" {
			return false, ""
		}
		if dependency.Archived {
			continue
		}
		if dependency.Status != types.TaskStatusDone {
			return false, dependency.ID
		}
	}

	return true, ""
}

func (o *SpecTaskOrchestrator) getBacklogProjectLock(projectID string) (*sync.Mutex, error) {
	if projectID == "" {
		return nil, fmt.Errorf("project_id is required")
	}

	lock, _ := o.backlogProjectLocks.LoadOrStore(projectID, &sync.Mutex{})
	return lock.(*sync.Mutex), nil
}

func getProjectWIPLimits(project *types.Project, implementationDefault int) (int, int, int) {
	planningLimit := 3
	reviewLimit := 2
	implementationLimit := implementationDefault

	if project.Metadata.BoardSettings != nil {
		if project.Metadata.BoardSettings.WIPLimits.Planning > 0 {
			planningLimit = project.Metadata.BoardSettings.WIPLimits.Planning
		}
		if project.Metadata.BoardSettings.WIPLimits.Review > 0 {
			reviewLimit = project.Metadata.BoardSettings.WIPLimits.Review
		}
		if project.Metadata.BoardSettings.WIPLimits.Implementation > 0 {
			implementationLimit = project.Metadata.BoardSettings.WIPLimits.Implementation
		}
	}

	return planningLimit, reviewLimit, implementationLimit
}

func ProjectImplementationWIPLimit(ctx context.Context, projectStore store.Store, project *types.Project) (int, error) {
	if project.Metadata.BoardSettings != nil && project.Metadata.BoardSettings.WIPLimits.Implementation > 0 {
		return project.Metadata.BoardSettings.WIPLimits.Implementation, nil
	}
	settings, err := projectStore.GetSystemSettings(ctx)
	if err != nil {
		return 0, err
	}
	if !settings.EnforceQuotas {
		return types.DefaultFreeImplementationTasks, nil
	}
	var wallet *types.Wallet
	if project.OrganizationID != "" {
		wallet, err = projectStore.GetWalletByOrg(ctx, project.OrganizationID)
	} else if project.UserID != "" {
		wallet, err = projectStore.GetWalletByUser(ctx, project.UserID)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, err
	}
	if wallet.UsesProQuotaTier() {
		return types.DefaultProImplementationTasks, nil
	}
	return types.DefaultFreeImplementationTasks, nil
}

func countTasksByStatus(tasks []*types.SpecTask, statuses ...types.SpecTaskStatus) int {
	statusMap := make(map[types.SpecTaskStatus]struct{}, len(statuses))
	for _, status := range statuses {
		statusMap[status] = struct{}{}
	}

	count := 0
	for _, task := range tasks {
		if _, ok := statusMap[task.Status]; ok {
			count++
		}
	}

	return count
}

// dependencyQueueReason returns "" if the task's dependencies are all ready,
// otherwise a human-readable reason naming the blocking dependency. projectTasks
// is used only to resolve the blocking task's display name.
func dependencyQueueReason(projectTasks []*types.SpecTask, task *types.SpecTask) string {
	ready, blockingID := areBacklogDependenciesReady(task.DependsOn)
	if ready {
		return ""
	}
	name := blockingID
	for _, t := range projectTasks {
		if t.ID == blockingID && t.Name != "" {
			name = t.Name
			break
		}
	}
	if name == "" {
		return "Waiting for a dependency task to finish."
	}
	return fmt.Sprintf("Waiting for dependency %q to finish.", name)
}

// PlanningQueueReason returns "" if the task could start planning (spec
// generation) right now, otherwise a human-readable reason why it is being held
// in queued_spec_generation. It is a pure function (no store access, no side
// effects) so the orchestrator gate and the read handlers share ONE source of
// truth for both the block decision and the message shown to the user.
//
// Semantics (each column limit is independent — see design note): a task is held
// when planning is full (planningCount >= planningLimit) OR review is already at
// its own limit (reviewCount >= reviewLimit). It is NOT gated on the sum of the
// two columns, which previously made planningLimit dead.
func PlanningQueueReason(project *types.Project, projectTasks []*types.SpecTask, task *types.SpecTask) string {
	if reason := dependencyQueueReason(projectTasks, task); reason != "" {
		return reason
	}

	planningLimit, reviewLimit, _ := getProjectWIPLimits(project, types.DefaultFreeImplementationTasks)
	planningCount := countTasksByStatus(projectTasks, types.TaskStatusSpecGeneration)
	reviewCount := countTasksByStatus(projectTasks,
		types.TaskStatusSpecReview,
		types.TaskStatusSpecRevision,
		types.TaskStatusSpecApproved,
	)

	if planningCount >= planningLimit {
		return fmt.Sprintf("Waiting for planning capacity — %s already generating specs (limit %d).",
			countPhrase(planningCount, "task"), planningLimit)
	}
	if reviewCount >= reviewLimit {
		return fmt.Sprintf("Waiting for review capacity — %s awaiting review (limit %d). Approve or clear reviews in the Review column to start planning.",
			countPhrase(reviewCount, "spec"), reviewLimit)
	}
	return ""
}

// ImplementationQueueReason returns "" if a queued_implementation task could
// start now, otherwise the reason. Explicit starts can enter the queue without
// passing through handleBacklog, so the queued-state gate must enforce the WIP
// limit as well as dependencies.
func ImplementationQueueReason(project *types.Project, projectTasks []*types.SpecTask, task *types.SpecTask, implementationDefault int) string {
	if reason := dependencyQueueReason(projectTasks, task); reason != "" {
		return reason
	}

	_, _, implementationLimit := getProjectWIPLimits(project, implementationDefault)
	implementationCount := countTasksByStatus(projectTasks,
		types.TaskStatusImplementationQueued,
		types.TaskStatusImplementation,
	)
	if implementationCount >= implementationLimit {
		return fmt.Sprintf("Waiting for implementation capacity — %s already being implemented (limit %d).",
			countPhrase(implementationCount, "task"), implementationLimit)
	}
	return ""
}

// sandboxAdmissionSettleWindow is how long a freshly promoted task's sandbox
// may take to appear in Runner heartbeats (ActiveSandboxes). Promotions inside
// this window are counted against the free-slot budget by the store-level
// admission check, so heartbeat lag cannot let promotions overshoot.
const sandboxAdmissionSettleWindow = 2 * time.Minute

// specTaskPlacement mirrors how HydraExecutor places a spec task's sandbox:
// both runtimes use the "ubuntu" image key, and only a headless-ubuntu task
// skips the display (render-capable host) requirement.
func specTaskPlacement(task *types.SpecTask) (versionKey string, requiresDisplay bool) {
	return "ubuntu", types.EffectiveSpecTaskSandboxRuntime(task.SandboxRuntime) != types.SandboxRuntimeHeadlessUbuntu
}

// sandboxCapacityBudget reports how many more sandboxes placement could start
// for task right now. It mirrors FindAvailableSandboxInstance, so the gate and
// placement cannot disagree:
//
//   - Only online, freshly heartbeating Runners that are EligibleForPlacement
//     for the task's image (render-capable when it needs a display) count.
//     Ineligible Runners no longer inflate capacity.
//   - In-use comes from each Runner's reported ActiveSandboxes, which counts
//     every live sandbox (planning desktops, implementation, any other
//     session), not only implementation rows.
//
// Only a RUNNER-CONFIRMED cap (MaxSandboxesFromRunner) is trusted. An
// unconfirmed cap is the API's HELIX_SANDBOX_MAX_DEV_CONTAINERS fallback, which
// can overstate (or, at its -1 default, wrongly claim unlimited) what the
// Runner enforces, so it neither adds capacity nor disables the gate.
//
// gated=false means do not gate (fail open): no eligible Runner has confirmed a
// finite cap, or one has confirmed unlimited capacity. Heartbeats lag
// promotions, so the caller pairs this budget with the store's atomic
// admission check (TransitionSpecTaskStatusWithinCapacity).
func (o *SpecTaskOrchestrator) sandboxCapacityBudget(ctx context.Context, task *types.SpecTask) (budget int, gated bool, err error) {
	instances, err := o.store.ListSandboxInstances(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("listing sandbox instances for capacity gate: %w", err)
	}

	versionKey, requiresDisplay := specTaskPlacement(task)
	staleThreshold := time.Now().Add(-config.DefaultSandboxDispatchStaleThreshold)
	free := 0
	confirmed := false
	for _, inst := range instances {
		if inst.Status != "online" || inst.LastSeen.Before(staleThreshold) {
			continue
		}
		if !inst.EligibleForPlacement(versionKey, requiresDisplay) {
			continue
		}
		if !inst.MaxSandboxesFromRunner {
			continue
		}
		if inst.MaxSandboxes <= 0 {
			// Runner-confirmed unlimited (AtCapacity never trips): no gate.
			return 0, false, nil
		}
		confirmed = true
		if slots := inst.MaxSandboxes - inst.ActiveSandboxes; slots > 0 {
			free += slots
		}
	}
	if !confirmed {
		return 0, false, nil
	}
	return free, true, nil
}

// countPhrase renders "1 task is" / "3 tasks are" with correct grammar.
func countPhrase(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s is", noun)
	}
	return fmt.Sprintf("%d %ss are", n, noun)
}

// handleQueuedSpecGeneration handles tasks in queued spec generation
func (o *SpecTaskOrchestrator) handleQueuedSpecGeneration(ctx context.Context, task *types.SpecTask) error {
	dependenciesReady, blockingDependency := areBacklogDependenciesReady(task.DependsOn)
	if !dependenciesReady {
		log.Info().
			Str("task_id", task.ID).
			Str("project_id", task.ProjectID).
			Str("dependency_task_id", blockingDependency).
			Msg("Skipping queued spec generation task - waiting for dependency task to be done or archived")
		return nil
	}

	projectLock, err := o.getBacklogProjectLock(task.ProjectID)
	if err != nil {
		return err
	}
	projectLock.Lock()
	defer projectLock.Unlock()

	latestTask, err := o.store.GetSpecTask(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("failed to get latest queued task: %w", err)
	}
	if latestTask.Status != types.TaskStatusQueuedSpecGeneration || latestTask.Archived {
		return nil
	}

	project, err := o.store.GetProject(ctx, latestTask.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to get project for planning WIP check: %w", err)
	}
	projectTasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{ProjectID: latestTask.ProjectID})
	if err != nil {
		return fmt.Errorf("failed to list project tasks for planning WIP check: %w", err)
	}

	if reason := PlanningQueueReason(project, projectTasks, latestTask); reason != "" {
		planningLimit, reviewLimit, _ := getProjectWIPLimits(project, types.DefaultFreeImplementationTasks)
		planningCount := countTasksByStatus(projectTasks, types.TaskStatusSpecGeneration)
		reviewCount := countTasksByStatus(projectTasks,
			types.TaskStatusSpecReview,
			types.TaskStatusSpecRevision,
			types.TaskStatusSpecApproved,
		)
		log.Info().
			Str("task_id", latestTask.ID).
			Str("project_id", latestTask.ProjectID).
			Int("planning_count", planningCount).
			Int("planning_limit", planningLimit).
			Int("review_count", reviewCount).
			Int("review_limit", reviewLimit).
			Str("queue_reason", reason).
			Msg("Leaving spec task queued - planning or review capacity is full")
		return nil
	}

	// Claim capacity before launching the goroutine. The status change is the
	// reservation observed by subsequent queued tasks under the project lock.
	now := time.Now()
	latestTask.Status = types.TaskStatusSpecGeneration
	latestTask.StatusUpdatedAt = &now
	latestTask.UpdatedAt = now
	if err := o.store.UpdateSpecTask(ctx, latestTask); err != nil {
		return fmt.Errorf("failed to reserve planning WIP slot: %w", err)
	}

	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		o.specTaskService.StartSpecGeneration(ctx, latestTask)
	}()

	return nil
}

// handleQueuedImplementation handles tasks in queued implementation
func (o *SpecTaskOrchestrator) handleQueuedImplementation(ctx context.Context, task *types.SpecTask) error {
	dependenciesReady, blockingDependency := areBacklogDependenciesReady(task.DependsOn)
	if !dependenciesReady {
		log.Info().
			Str("task_id", task.ID).
			Str("project_id", task.ProjectID).
			Str("dependency_task_id", blockingDependency).
			Msg("Skipping queued implementation task - waiting for dependency task to be done or archived")
		return nil
	}

	projectLock, err := o.getBacklogProjectLock(task.ProjectID)
	if err != nil {
		return err
	}
	projectLock.Lock()
	defer projectLock.Unlock()

	latestTask, err := o.store.GetSpecTask(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("failed to get latest queued task: %w", err)
	}
	if latestTask.Status != types.TaskStatusQueuedImplementation || latestTask.Archived {
		return nil
	}

	project, err := o.store.GetProject(ctx, latestTask.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to get project for implementation WIP check: %w", err)
	}
	projectTasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		ProjectID:     latestTask.ProjectID,
		WithDependsOn: true,
	})
	if err != nil {
		return fmt.Errorf("failed to list project tasks for implementation WIP check: %w", err)
	}

	for _, projectTask := range projectTasks {
		if projectTask.ID == latestTask.ID {
			latestTask.DependsOn = projectTask.DependsOn
			break
		}
	}
	implementationDefault, err := ProjectImplementationWIPLimit(ctx, o.store, project)
	if err != nil {
		return fmt.Errorf("resolve implementation WIP limit: %w", err)
	}
	if reason := ImplementationQueueReason(project, projectTasks, latestTask, implementationDefault); reason != "" {
		log.Info().
			Str("task_id", latestTask.ID).
			Str("project_id", latestTask.ProjectID).
			Str("queue_reason", reason).
			Msg("Leaving spec task queued - implementation capacity or dependency is blocked")
		return nil
	}

	// Gate on real sandbox capacity so we never promote a task placement cannot
	// start: when every eligible Runner's confirmed cap is used up, the task
	// stays queued and the orchestration loop retries it as capacity frees,
	// instead of starting it and failing with ErrAllSandboxHostsFull.
	budget, gated, err := o.sandboxCapacityBudget(ctx, latestTask)
	if err != nil {
		// Fail open: a transient capacity-query error must not wedge the queue.
		log.Warn().Err(err).
			Str("task_id", latestTask.ID).
			Msg("Sandbox capacity check failed; promoting without the capacity gate")
		gated = false
	}

	// Claim capacity before launching the goroutine. The claim must be durable:
	// projectLock only serializes one API process, while multiple replicas can
	// observe the same queued task concurrently. When gated, the capacity
	// decision happens inside the claim's transaction under a cluster-wide
	// advisory lock, so two replicas cannot both take the last free slot.
	now := time.Now()
	from := []types.SpecTaskStatus{types.TaskStatusQueuedImplementation}
	var claimed bool
	if gated {
		var full bool
		if budget > 0 {
			claimed, full, err = o.store.TransitionSpecTaskStatusWithinCapacity(
				ctx, latestTask.ID, from, types.TaskStatusImplementation,
				now.Add(-sandboxAdmissionSettleWindow), budget,
			)
		} else {
			full = true
		}
		if err == nil && full {
			log.Info().
				Str("task_id", latestTask.ID).
				Str("project_id", latestTask.ProjectID).
				Int("free_sandbox_slots", budget).
				Msg("Leaving spec task queued - sandbox capacity is full")
			return nil
		}
	} else {
		claimed, err = o.store.TransitionSpecTaskStatus(ctx, latestTask.ID, from, types.TaskStatusImplementation, nil)
	}
	if err != nil {
		return fmt.Errorf("failed to reserve implementation WIP slot: %w", err)
	}
	if !claimed {
		return nil
	}
	latestTask.Status = types.TaskStatusImplementation
	latestTask.StatusUpdatedAt = &now
	latestTask.UpdatedAt = now

	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		o.specTaskService.StartJustDoItMode(ctx, latestTask)
	}()

	return nil
}

// handleSpecGeneration handles tasks in spec generation
func (o *SpecTaskOrchestrator) handleSpecGeneration(ctx context.Context, task *types.SpecTask) error {
	// Check if spec generation session is complete
	// This would integrate with existing SpecDrivenTaskService
	// For now, we'll assume spec is ready when all spec documents exist

	// Check if task has spec documents (requirements, design, implementation plan)
	if task.RequirementsSpec != "" && task.TechnicalDesign != "" && task.ImplementationPlan != "" {
		// Spec is ready, move to review
		log.Info().
			Str("task_id", task.ID).
			Msg("Spec generation complete, moving to review")

		now := time.Now()
		task.Status = types.TaskStatusSpecReview
		task.StatusUpdatedAt = &now
		task.UpdatedAt = now
		// Ensure DesignDocsPushedAt is set so the "Approve Spec" button appears.
		// For cloned tasks, specs may already exist on the record without being "pushed".
		if task.DesignDocsPushedAt == nil {
			task.DesignDocsPushedAt = &now
		}

		if err := o.store.UpdateSpecTask(ctx, task); err != nil {
			return err
		}

		// The git-push path (git_http_server) emits specs_pushed via commit hash;
		// this orchestrator path also needs to notify. Use task ID as the
		// idempotency qualifier so repeated polls don't duplicate, and so a
		// race with the git-push path (which uses commit hash) still produces
		// at most one notification per situation.
		if o.attentionService != nil {
			go func(t *types.SpecTask) {
				_, err := o.attentionService.EmitEvent(
					context.Background(),
					types.AttentionEventSpecsPushed,
					t,
					t.ID,
					nil,
				)
				if err != nil {
					log.Warn().Err(err).
						Str("spec_task_id", t.ID).
						Msg("Failed to emit specs_pushed attention event from orchestrator")
				}
			}(task)
		}

		return nil
	}

	return nil
}

// handleSpecReview handles tasks in spec review
func (o *SpecTaskOrchestrator) handleSpecReview(ctx context.Context, task *types.SpecTask) error {
	// Waiting for human approval
	// This is handled via API endpoint, no automatic transition
	return nil
}

// handleSpecRevision handles tasks needing spec revision
func (o *SpecTaskOrchestrator) handleSpecRevision(ctx context.Context, task *types.SpecTask) error {
	// Similar to spec generation, regenerate specs based on feedback
	// For now, move back to spec generation
	now := time.Now()
	task.Status = types.TaskStatusSpecGeneration
	task.StatusUpdatedAt = &now
	task.UpdatedAt = now

	return o.store.UpdateSpecTask(ctx, task)
}

// handleImplementationQueued re-drives the durable planning→implementation
// handoff marker. ApproveSpecs only commits implementation after the Waiting
// handoff exists, so retries are safe after API restarts or transient failures.
func (o *SpecTaskOrchestrator) handleImplementationQueued(ctx context.Context, task *types.SpecTask) error {
	log.Info().
		Str("task_id", task.ID).
		Msg("Retrying pending implementation handoff")
	err := o.specTaskService.ApproveSpecs(ctx, task)
	if err != nil {
		// The claim already moved this task to implementation_queued, so a
		// permanent misconfiguration discovered on retry (e.g. the default
		// repository was deleted between the claim and now) can never succeed
		// here either. Fail the task instead of re-driving it every tick.
		if IsPermanentApprovalConfigError(err) {
			return o.failApprovalHandoff(ctx, task, err)
		}
		return err
	}
	return nil
}

// NOTE: Implementation prompts are now handled by agent_instruction_service.go:SendApprovalInstruction
// That function sends the actual implementation instructions when specs are approved.

// implementationLaunchGrace bounds how long a task may sit in implementation
// having claimed a WIP slot but with nothing to show for it. Both paths into
// implementation (handleQueuedImplementation → StartJustDoItMode, and
// ApproveSpecs) persist a branch name and StartedAt within seconds, so anything
// still bare after this window is a reservation whose launch never happened.
const implementationLaunchGrace = 5 * time.Minute

// reclaimStrandedImplementation returns a task to the queue when it holds an
// implementation WIP slot it never used.
//
// handleQueuedImplementation claims the slot by persisting implementation BEFORE
// spawning StartJustDoItMode, which closes the double-claim race but means an API
// restart in that window strands the task: nothing reconciles implementation, so
// the slot is held forever and the task never runs. Returning it to
// queued_implementation lets the next tick retry it.
func (o *SpecTaskOrchestrator) reclaimStrandedImplementation(ctx context.Context, task *types.SpecTask) (bool, error) {
	launched := task.BranchName != "" ||
		task.StartedAt != nil ||
		task.PlanningSessionID != "" ||
		task.ExternalAgentID != ""
	if launched {
		return false, nil
	}
	if task.StatusUpdatedAt == nil || time.Since(*task.StatusUpdatedAt) < implementationLaunchGrace {
		return false, nil
	}

	projectLock, err := o.getBacklogProjectLock(task.ProjectID)
	if err != nil {
		return false, err
	}
	projectLock.Lock()
	defer projectLock.Unlock()

	// Re-read under the lock: a launch may have landed since the status snapshot.
	latestTask, err := o.store.GetSpecTask(ctx, task.ID)
	if err != nil {
		return false, fmt.Errorf("failed to get latest implementation task: %w", err)
	}
	if latestTask.Status != types.TaskStatusImplementation ||
		latestTask.BranchName != "" ||
		latestTask.StartedAt != nil ||
		latestTask.PlanningSessionID != "" ||
		latestTask.ExternalAgentID != "" {
		return false, nil
	}

	now := time.Now()
	latestTask.Status = types.TaskStatusQueuedImplementation
	latestTask.StatusUpdatedAt = &now
	latestTask.UpdatedAt = now
	if err := o.store.UpdateSpecTask(ctx, latestTask); err != nil {
		return false, fmt.Errorf("failed to requeue stranded implementation task: %w", err)
	}

	log.Warn().
		Str("task_id", latestTask.ID).
		Str("project_id", latestTask.ProjectID).
		Msg("Requeued spec task that reserved an implementation slot but never launched")
	return true, nil
}

// handleImplementation handles tasks in implementation
func (o *SpecTaskOrchestrator) handleImplementation(ctx context.Context, task *types.SpecTask) error {
	if requeued, err := o.reclaimStrandedImplementation(ctx, task); err != nil {
		return err
	} else if requeued {
		return nil
	}

	// Planning and implementation reuse the same sandbox and Helix session. The
	// approval handoff has already switched the ACP thread when configurations
	// differ, so only verify that the external agent is still active here.

	// Check if external agent exists and is running
	if task.ExternalAgentID != "" {
		externalAgent, err := o.store.GetSpecTaskExternalAgent(ctx, task.ID)
		if err == nil && externalAgent.Status == "running" {
			// Agent is running, update activity timestamp
			externalAgent.LastActivity = time.Now()
			o.store.UpdateSpecTaskExternalAgent(ctx, externalAgent)
			return nil
		}
	}

	// Task not tracked - this is OK for new reuse-agent pattern
	// Implementation progress is tracked via shell scripts in the sandbox
	return nil
}

func (o *SpecTaskOrchestrator) handleSpecApproved(ctx context.Context, task *types.SpecTask) error {
	log.Info().
		Str("task_id", task.ID).
		Msg("Processing approved spec")

	// Task is approved, move to implementation
	err := o.specTaskService.ApproveSpecs(ctx, task)
	if err != nil {
		// Permanent misconfiguration (no code-agent config, dangling default
		// repository, missing default branch, no planning session) can never be
		// fixed by retrying every tick. Before this, such tasks retried forever —
		// invisibly, because the deleted-repo case wraps store.ErrNotFound and
		// isDeletedProjectError swallowed it as a deleted-project skip (one
		// prod task retried every 10s for seven months). Fail the task with the
		// reason so it leaves the active set and the owner gets the failure
		// event; implementation_failed is terminal, so the task is recreated
		// after the project configuration is fixed.
		if IsPermanentApprovalConfigError(err) {
			return o.failApprovalHandoff(ctx, task, err)
		}
		return fmt.Errorf("failed to approve specs: %w", err)
	}
	return nil
}

// failApprovalHandoff moves a spec_approved or implementation_queued task to
// implementation_failed with the handoff cause in metadata, so the orchestrator
// stops re-driving it every tick and the failure is visible to the owner
// (status + attention event). implementation_failed is terminal — after fixing
// the project configuration the task must be recreated.
func (o *SpecTaskOrchestrator) failApprovalHandoff(ctx context.Context, task *types.SpecTask, cause error) error {
	metadata := make(map[string]interface{}, len(task.Metadata)+2)
	for key, value := range task.Metadata {
		metadata[key] = value
	}
	metadata["error"] = fmt.Sprintf("implementation handoff failed: %s", cause)
	metadata["error_timestamp"] = time.Now().Format(time.RFC3339)

	transitioned, err := o.store.TransitionSpecTaskStatus(
		ctx,
		task.ID,
		// implementation_queued is included because permanent conditions can
		// also be discovered on handoff retries, after the claim already moved
		// the task out of spec_approved.
		[]types.SpecTaskStatus{types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued},
		types.TaskStatusImplementationFailed,
		map[string]any{"metadata": metadata},
	)
	if err != nil {
		// Surface as a normal processing error; next tick retries the failover.
		return fmt.Errorf("failed to record stuck approval handoff failure: %w", err)
	}
	if !transitioned {
		// A concurrent transition moved the task on — nothing to do.
		return nil
	}

	log.Error().
		Err(cause).
		Str("task_id", task.ID).
		Str("project_id", task.ProjectID).
		Msg("Failed spec-approved task: implementation handoff can never succeed (fix the project configuration, then recreate the task)")
	return nil
}

// handlePullRequest polls external repo for PR merge status
// Called from the dedicated PR polling scheduler.
func (o *SpecTaskOrchestrator) handlePullRequest(ctx context.Context, task *types.SpecTask) error {
	// PRs are opened only from approved proposals. Retry any that are still
	// waiting (backstop for a missed push hook) and re-attach opened PRs a
	// concurrent task write may have dropped, then work on the fresh row.
	if o.prProposals != nil {
		o.prProposals.Reconcile(ctx, task.ID)
		if fresh, err := o.store.GetSpecTask(ctx, task.ID); err == nil {
			task = fresh
		}
	}

	return o.processExternalPullRequestStatus(ctx, task)
}

func (o *SpecTaskOrchestrator) processExternalPullRequestStatus(ctx context.Context, task *types.SpecTask) error {
	// Refresh each tracked PR's state for display. Merges never complete the
	// task — the agent asks to (mark_task_complete) — but the agent is told
	// when a PR merges or closes so it can follow up or finish.
	updated := false
	var settled []types.RepoPR
	anyMerged := false

	for i, repoPR := range task.RepoPullRequests {
		if repoPR.PRID == "" {
			continue
		}
		pr, err := o.gitService.GetPullRequest(ctx, repoPR.RepositoryID, repoPR.PRID)
		if err != nil {
			log.Warn().
				Err(err).
				Str("task_id", task.ID).
				Str("repo_id", repoPR.RepositoryID).
				Str("pr_id", repoPR.PRID).
				Msg("Failed to get pull request status, skipping")
			continue
		}

		// Update state in RepoPullRequests
		newState := string(pr.State)
		if task.RepoPullRequests[i].PRState != newState {
			task.RepoPullRequests[i].PRState = newState
			updated = true
			if pr.State == types.PullRequestStateMerged || pr.State == types.PullRequestStateClosed {
				settled = append(settled, task.RepoPullRequests[i])
				anyMerged = anyMerged || pr.State == types.PullRequestStateMerged
			}
		}
		if pr.Number > 0 && task.RepoPullRequests[i].PRNumber != pr.Number {
			task.RepoPullRequests[i].PRNumber = pr.Number
			updated = true
		}
		if pr.URL != "" && task.RepoPullRequests[i].PRURL != pr.URL {
			task.RepoPullRequests[i].PRURL = pr.URL
			updated = true
		}

		// CI status: poll the provider for the PR's head SHA, fire
		// transition notifications, persist if anything changed.
		if o.pollCIStatusForPR(ctx, task, &task.RepoPullRequests[i], pr) {
			updated = true
		}

		if pr.State == types.PullRequestStateUnknown {
			log.Warn().
				Str("task_id", task.ID).
				Str("repo_id", repoPR.RepositoryID).
				Str("pr_id", repoPR.PRID).
				Msg("PR state unknown, skipping")
		}
	}

	if !updated {
		return nil
	}
	task.UpdatedAt = time.Now()
	if err := o.store.UpdateSpecTask(ctx, task); err != nil {
		return err
	}

	// Refresh the golden Docker cache from the newly merged code.
	if anyMerged && o.goldenBuildService != nil && task.ProjectID != "" {
		if project, err := o.store.GetProject(ctx, task.ProjectID); err == nil && project != nil {
			o.goldenBuildService.TriggerGoldenBuild(ctx, project)
		}
	}
	if o.prProposals != nil {
		for _, pr := range settled {
			o.prProposals.NotifyPRSettled(ctx, task, pr)
		}
	}
	return nil
}

// prPollLoop runs the PR scheduler at the fastest polling cadence. Individual
// tasks are skipped until their age-based interval has elapsed.
func (o *SpecTaskOrchestrator) prPollLoop(ctx context.Context) {
	defer o.wg.Done()

	// Tests can override the scheduler tick independently of task intervals.
	interval := o.prPollInterval
	if interval == 0 {
		interval = recentPRPollingInterval
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	log.Info().Dur("interval", interval).Msg("Starting PR poll loop")

	for {
		select {
		case <-ctx.Done():
			return
		case <-o.stopChan:
			return
		case <-ticker.C:
			o.pollPullRequests(ctx)
			o.detectExternalPRActivity(ctx)
		}
	}
}

// pollPullRequests checks all tasks in pull_request status for merge status
func (o *SpecTaskOrchestrator) pollPullRequests(ctx context.Context) {
	tasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		Status: types.TaskStatusPullRequest,
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list PR tasks for polling")
		return
	}

	now := time.Now()
	activeTaskIDs := make(map[string]struct{}, len(tasks))
	for _, task := range tasks {
		activeTaskIDs[task.ID] = struct{}{}
		polled, err := o.pollPullRequestTask(ctx, task, pullRequestPollingInterval(task, now), now)
		if !polled {
			continue
		}
		if err != nil {
			// Tasks with deleted projects are expected - don't spam logs
			if isDeletedProjectError(err) {
				log.Trace().
					Err(err).
					Str("task_id", task.ID).
					Msg("PR task references deleted project - skipping")
			} else {
				log.Error().
					Err(err).
					Str("task_id", task.ID).
					Msg("Failed to poll PR status")
			}
		}
	}
	o.forgetInactivePRPolls(activeTaskIDs)
}

// RefreshPullRequestStatus performs the same synchronization as the background
// scheduler for a task actively viewed in the UI. Calls are coalesced with
// background work and other viewers to at most one poll every 30 seconds.
func (o *SpecTaskOrchestrator) RefreshPullRequestStatus(ctx context.Context, taskID string) error {
	task, err := o.store.GetSpecTask(ctx, taskID)
	if err != nil {
		return fmt.Errorf("get spec task: %w", err)
	}
	if task.Status != types.TaskStatusPullRequest {
		return nil
	}
	_, err = o.pollPullRequestTask(ctx, task, recentPRPollingInterval, time.Now())
	return err
}

func pullRequestPollingInterval(task *types.SpecTask, now time.Time) time.Duration {
	startedAt := task.CreatedAt
	if task.StatusUpdatedAt != nil && !task.StatusUpdatedAt.IsZero() {
		startedAt = *task.StatusUpdatedAt
	}
	if startedAt.IsZero() || startedAt.After(now) {
		return recentPRPollingInterval
	}

	age := now.Sub(startedAt)
	switch {
	case age >= stalePRPollingWindow:
		return oldPRPollingInterval
	case age >= recentPRPollingWindow:
		return stalePRPollingInterval
	default:
		return recentPRPollingInterval
	}
}

func (o *SpecTaskOrchestrator) pollPullRequestTask(
	ctx context.Context,
	task *types.SpecTask,
	interval time.Duration,
	now time.Time,
) (bool, error) {
	if !o.beginPRPoll(task.ID, interval, now) {
		return false, nil
	}
	defer o.finishPRPoll(task.ID)
	return true, o.handlePullRequest(ctx, task)
}

func (o *SpecTaskOrchestrator) beginPRPoll(taskID string, interval time.Duration, now time.Time) bool {
	o.prPollMu.Lock()
	defer o.prPollMu.Unlock()
	if o.prPollLast == nil {
		o.prPollLast = make(map[string]time.Time)
	}
	if o.prPollInFlight == nil {
		o.prPollInFlight = make(map[string]struct{})
	}
	if _, ok := o.prPollInFlight[taskID]; ok {
		return false
	}
	if last, ok := o.prPollLast[taskID]; ok && now.Sub(last) < interval {
		return false
	}
	o.prPollLast[taskID] = now
	o.prPollInFlight[taskID] = struct{}{}
	return true
}

func (o *SpecTaskOrchestrator) finishPRPoll(taskID string) {
	o.prPollMu.Lock()
	defer o.prPollMu.Unlock()
	delete(o.prPollInFlight, taskID)
}

func (o *SpecTaskOrchestrator) forgetInactivePRPolls(activeTaskIDs map[string]struct{}) {
	o.prPollMu.Lock()
	defer o.prPollMu.Unlock()
	for taskID := range o.prPollLast {
		if _, active := activeTaskIDs[taskID]; active {
			continue
		}
		if _, polling := o.prPollInFlight[taskID]; !polling {
			delete(o.prPollLast, taskID)
		}
	}
}

// detectExternalPRActivity checks tasks in spec_review or implementation status for:
// 1. Externally-opened PRs that should move the task to pull_request status
// 2. Branches that have been merged to main, moving the task to done status
// This handles cases where PRs are created/merged outside the normal Helix workflow.
func (o *SpecTaskOrchestrator) detectExternalPRActivity(ctx context.Context) {
	// Get tasks in spec_review or implementation status that have a branch but no PR tracked
	statuses := []types.SpecTaskStatus{
		types.TaskStatusSpecReview,
		types.TaskStatusImplementation,
	}

	var tasksToCheck []*types.SpecTask
	for _, status := range statuses {
		tasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
			Status: status,
		})
		if err != nil {
			log.Error().Err(err).Str("status", string(status)).Msg("Failed to list tasks for external PR detection")
			continue
		}
		tasksToCheck = append(tasksToCheck, tasks...)
	}

	// Filter to tasks with a branch but no PRs tracked
	var eligibleTasks []*types.SpecTask
	for _, task := range tasksToCheck {
		if task.BranchName != "" && !task.HasAnyPR() {
			eligibleTasks = append(eligibleTasks, task)
		}
	}

	if len(eligibleTasks) == 0 {
		return
	}

	// Rate limit: process max 10 tasks per poll cycle
	maxTasks := 10
	if len(eligibleTasks) > maxTasks {
		log.Debug().Int("total", len(eligibleTasks)).Int("processing", maxTasks).Msg("Rate limiting external PR detection")
		eligibleTasks = eligibleTasks[:maxTasks]
	}

	log.Debug().Int("count", len(eligibleTasks)).Msg("Checking tasks for external PR activity")

	// prsByRepo memoizes ListPullRequests results across this poll cycle so
	// that N tasks all referencing the same upstream repo (e.g. helixml/helix)
	// hit the GitHub API once per repo, not once per task. Combined with the
	// service-level cache this keeps us well under the 5000 req/hr quota.
	prsByRepo := make(map[string][]*types.PullRequest)
	for _, task := range eligibleTasks {
		err := o.checkTaskForExternalPRActivity(ctx, task, prsByRepo)
		if err != nil {
			// Don't spam logs for deleted projects
			if isDeletedProjectError(err) {
				log.Trace().
					Err(err).
					Str("task_id", task.ID).
					Msg("Task references deleted project - skipping external PR check")
			} else {
				log.Warn().
					Err(err).
					Str("task_id", task.ID).
					Msg("Failed to check task for external PR activity")
			}
		}
	}
}

// checkTaskForExternalPRActivity checks a single task for external PR activity.
// prsByRepo is a per-cycle memo: callers should pass the same map across all
// tasks in a poll cycle so PR lists for a given repo are fetched at most once.
func (o *SpecTaskOrchestrator) checkTaskForExternalPRActivity(ctx context.Context, task *types.SpecTask, prsByRepo map[string][]*types.PullRequest) error {
	project, err := o.store.GetProject(ctx, task.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Check ALL project repos for PR activity, not just the default.
	// Tasks may only have PRs in secondary repos (e.g., Zed repo).
	allRepos, err := o.store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{
		ProjectID: project.ID,
	})
	if err != nil {
		return fmt.Errorf("failed to list project repositories: %w", err)
	}

	branchRef := "refs/heads/" + task.BranchName

	for _, repo := range allRepos {
		if !repo.IsExternal || repo.ExternalURL == "" {
			continue
		}

		// Reuse the per-cycle memo if we've already listed this repo's PRs
		// for an earlier task in this batch.
		prs, cached := prsByRepo[repo.ID]
		if !cached {
			prs, err = o.gitService.ListPullRequests(ctx, repo.ID)
			if err != nil {
				log.Debug().Err(err).Str("repo_id", repo.ID).Msg("Failed to list PRs, skipping repo")
				// Memoize the empty result too so a failing repo is only
				// attempted once per cycle.
				prsByRepo[repo.ID] = nil
				continue
			}
			prsByRepo[repo.ID] = prs
		}

		for _, pr := range prs {
			branchMatches := pr.SourceBranch == branchRef || pr.SourceBranch == task.BranchName

			// Track a PR someone opened (or already merged) from the task
			// branch outside Helix. A merge does not complete the task; the
			// agent is told about it and decides.
			if (pr.State == types.PullRequestStateOpen || pr.State == types.PullRequestStateMerged) && branchMatches {
				log.Info().
					Str("task_id", task.ID).
					Str("pr_id", pr.ID).
					Str("pr_title", pr.Title).
					Str("branch", task.BranchName).
					Str("repo_name", repo.Name).
					Msg("Detected externally-opened PR, moving task to pull_request status")

				task.RepoPullRequests = append(task.RepoPullRequests, types.RepoPR{
					RepositoryID:   repo.ID,
					RepositoryName: repo.Name,
					PRID:           pr.ID,
					PRNumber:       pr.Number,
					PRURL:          pr.URL,
					PRState:        string(pr.State),
				})
				now := time.Now()
				task.Status = types.TaskStatusPullRequest
				task.StatusUpdatedAt = &now
				task.UpdatedAt = now
				if err := o.store.UpdateSpecTask(ctx, task); err != nil {
					return err
				}

				if pr.State == types.PullRequestStateMerged {
					if o.prProposals != nil {
						o.prProposals.NotifyPRSettled(ctx, task, task.RepoPullRequests[len(task.RepoPullRequests)-1])
					}
					return nil
				}
				if o.attentionService != nil {
					go func(t *types.SpecTask, prID string, prURL string) {
						_, emitErr := o.attentionService.EmitEvent(
							context.Background(),
							types.AttentionEventPRReady,
							t,
							prID,
							map[string]interface{}{
								"pr_id":  prID,
								"pr_url": prURL,
							},
						)
						if emitErr != nil {
							log.Warn().Err(emitErr).
								Str("spec_task_id", t.ID).
								Msg("Failed to emit pr_ready attention event")
						}
					}(task, pr.ID, pr.URL)
				}
				return nil
			}

		}
	}

	return nil
}

// buildPlanningPrompt builds the system prompt for planning phase with complete git workflow
func (o *SpecTaskOrchestrator) buildPlanningPrompt(task *types.SpecTask, app *types.App) string {
	basePrompt := ""
	if len(app.Config.Helix.Assistants) > 0 {
		basePrompt = app.Config.Helix.Assistants[0].SystemPrompt
	}

	// Get repositories from parent project - repos are now managed at project level
	projectRepos, err := o.store.ListGitRepositories(context.Background(), &types.ListGitRepositoriesRequest{
		ProjectID: task.ProjectID,
	})
	if err != nil {
		log.Warn().Err(err).Str("project_id", task.ProjectID).Msg("Failed to get project repositories for planning prompt")
		projectRepos = nil
	}

	// Note which repositories are available (already cloned by API server)
	repoInstructions := ""
	if len(projectRepos) > 0 {
		repoInstructions = "\n**Available Repositories (already cloned):**\n\n"
		for _, repo := range projectRepos {
			repoInstructions += fmt.Sprintf("- `%s` at `/home/retro/work/%s`\n", repo.Name, repo.Name)
		}
		repoInstructions += "\n"
	}

	// Use DesignDocPath if set (new human-readable format), fall back to task ID
	taskDirName := task.DesignDocPath
	if taskDirName == "" {
		taskDirName = task.ID // Backwards compatibility for old tasks
	}

	// Build planning prompt using string builder to avoid nested backticks
	var promptBuilder strings.Builder
	promptBuilder.WriteString(basePrompt)
	promptBuilder.WriteString("\n\n## Task: Generate Specifications from User Request\n\n")
	promptBuilder.WriteString("You are running in a full external agent session with Zed editor and git access.\n\n")
	promptBuilder.WriteString("The user has provided the following task description:\n\n")
	promptBuilder.WriteString("---\n")
	promptBuilder.WriteString(task.OriginalPrompt)
	promptBuilder.WriteString("\n---\n\n")
	promptBuilder.WriteString(repoInstructions)
	promptBuilder.WriteString("**Your job is to:**\n\n")
	promptBuilder.WriteString("1. Analyze the existing codebase in the primary repository and other attached repositories\n")
	promptBuilder.WriteString("2. Create design documents based on the user request and current codebase\n")
	promptBuilder.WriteString("3. Commit and then push the design docs to the upstream repository\n\n")
	promptBuilder.WriteString("**Step 1: Analyze the existing codebase**\n\n")
	promptBuilder.WriteString("Read the application source code from the primary repository and any other relevant repositories.\n")
	promptBuilder.WriteString("Understand the current architecture, patterns, and conventions before designing new features.\n\n")
	promptBuilder.WriteString("**Step 2: Navigate to the design docs directory**\n\n")
	promptBuilder.WriteString("The helix-specs git worktree is already set up at:\n")
	promptBuilder.WriteString("`/home/retro/work/helix-specs`\n\n")
	promptBuilder.WriteString("Create a dated task directory and navigate to it:\n\n")
	promptBuilder.WriteString("```bash\n")
	promptBuilder.WriteString("cd /home/retro/work/helix-specs/tasks\n")
	promptBuilder.WriteString(fmt.Sprintf("mkdir -p %s\n", taskDirName))
	promptBuilder.WriteString(fmt.Sprintf("cd %s\n", taskDirName))
	promptBuilder.WriteString("```\n\n")
	promptBuilder.WriteString("**Step 3: Create design documents**\n\n")
	promptBuilder.WriteString("Write these markdown files in `/home/retro/work/helix-specs/tasks/` (the current directory):\n\n")
	promptBuilder.WriteString("1. **requirements.md** - User stories + EARS acceptance criteria\n")
	promptBuilder.WriteString("2. **design.md** - Architecture, diagrams, data models\n")
	promptBuilder.WriteString("3. **tasks.md** - Implementation tasks with [ ]/[~]/[x] markers\n")
	promptBuilder.WriteString("4. **task-metadata.json** - {\"name\": \"...\", \"description\": \"...\", \"type\": \"feature|bug|refactor\"}\n\n")
	promptBuilder.WriteString("**Step 4: Commit and then push to upstream repository**\n\n")
	promptBuilder.WriteString("This is **CRITICAL** - you must commit and then push to get design docs back to Helix:\n\n")
	promptBuilder.WriteString("```bash\n")
	promptBuilder.WriteString("git add .\n")
	promptBuilder.WriteString(fmt.Sprintf("if ! git diff --cached --quiet; then git commit -m \"Add design docs for %s\"; fi\n", task.Name))
	promptBuilder.WriteString("git fetch origin helix-specs\n")
	promptBuilder.WriteString("git rebase origin/helix-specs\n")
	promptBuilder.WriteString("git push origin helix-specs\n")
	promptBuilder.WriteString("```\n\n")
	promptBuilder.WriteString("The helix-specs branch is **forward-only** (never rolled back).\n")
	promptBuilder.WriteString("Pushing to upstream is how the Helix UI retrieves your design docs to display to the user.\n\n")
	promptBuilder.WriteString("**All work persists in `/home/retro/work/` across sessions.**")

	return promptBuilder.String()
}

func (o *SpecTaskOrchestrator) handleDone(ctx context.Context, task *types.SpecTask) error {
	if o.prProposals != nil && o.prProposals.git != nil {
		return o.prProposals.git.WithRepoLock("task:"+task.ID, func() error {
			latest, err := o.store.GetSpecTask(ctx, task.ID)
			if err != nil {
				return fmt.Errorf("failed to reload completed task: %w", err)
			}
			if latest.Archived || latest.Status != types.TaskStatusDone {
				return nil
			}
			return o.cleanupDone(ctx, latest)
		})
	}
	return o.cleanupDone(ctx, task)
}

func (o *SpecTaskOrchestrator) cleanupDone(ctx context.Context, task *types.SpecTask) error {
	if task.Archived {
		return nil
	}

	var stopErr error
	if task.KeepAlive {
		log.Info().
			Str("task_id", task.ID).
			Msg("Task in done status but keep_alive is set - leaving desktop running")
	} else if task.PlanningSessionID != "" {
		if err := o.containerExecutor.StopDesktop(ctx, task.PlanningSessionID); err != nil {
			stopErr = fmt.Errorf("failed to stop desktop: %w", err)
		} else {
			log.Info().
				Str("task_id", task.ID).
				Msg("Task in done status - stopping desktop")
		}
		if err := o.settleFinishedAgent(ctx, task); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
	}

	if err := o.archiveCompletedTask(ctx, task); err != nil {
		return err
	}
	return stopErr
}

// settleFinishedAgent leaves nothing that would start a done task's agent
// again: a turn still waiting reads to auto-wake as an agent that never
// connected, and the prompt queue resumes the desktop to deliver anything
// undelivered. Starting the agent reopens the task, so either would undo the
// completion. Messages sent after completion are kept: sending one is a
// deliberate request to carry on.
func (o *SpecTaskOrchestrator) settleFinishedAgent(ctx context.Context, task *types.SpecTask) error {
	if _, err := o.store.ReapWaitingInteractions(ctx, task.PlanningSessionID, types.InteractionStateInterrupted, "task marked done"); err != nil {
		return fmt.Errorf("reap waiting interactions: %w", err)
	}
	entries, err := o.store.ListPromptHistoryBySession(ctx, task.PlanningSessionID)
	if err != nil {
		return fmt.Errorf("list queued prompts: %w", err)
	}
	for _, entry := range entries {
		undelivered := entry.Status == "pending" || entry.Status == "failed"
		if !undelivered || entry.DeletedAt != nil || (task.CompletedAt != nil && entry.CreatedAt.After(*task.CompletedAt)) {
			continue
		}
		if err := o.store.DeletePromptHistoryEntry(ctx, entry.ID); err != nil {
			return fmt.Errorf("drop queued prompt %s: %w", entry.ID, err)
		}
	}
	return nil
}

func (o *SpecTaskOrchestrator) archiveCompletedTask(ctx context.Context, task *types.SpecTask) error {
	if task.ProjectID == "" {
		return nil
	}

	project, err := o.store.GetProject(ctx, task.ProjectID)
	if err != nil {
		return fmt.Errorf("failed to get project for completed-task archive automation: %w", err)
	}
	if !project.AutoArchiveCompletedTasks {
		return nil
	}

	latest, err := o.store.GetSpecTask(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("failed to reload completed task for archive automation: %w", err)
	}
	if latest.Archived || latest.Status != types.TaskStatusDone {
		return nil
	}

	latest.Archived = true
	if err := o.store.UpdateSpecTask(ctx, latest); err != nil {
		return fmt.Errorf("failed to auto-archive completed task: %w", err)
	}

	log.Info().
		Str("task_id", latest.ID).
		Str("project_id", latest.ProjectID).
		Msg("Auto-archived completed task")
	return nil
}

// staleArchiveLoop reconciles stale-task automation once per hour.
func (o *SpecTaskOrchestrator) staleArchiveLoop(ctx context.Context) {
	defer o.wg.Done()

	ticker := time.NewTicker(staleArchiveSweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-o.stopChan:
			return
		case <-ticker.C:
			o.staleArchiveSweep(ctx)
		}
	}
}

// staleArchiveSweep evaluates non-archived tasks against their project's
// inactivity policy and archives the ones that qualify.
func (o *SpecTaskOrchestrator) staleArchiveSweep(ctx context.Context) {
	// SortBy "last_message" makes the store compute LastMessageAt per task
	// (COALESCE'd to created_at when the task has no session interactions) —
	// exactly the idle signal the stale check needs. Default filtering
	// excludes already-archived tasks.
	tasks, err := o.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		SortBy: "last_message",
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list tasks for archive sweep")
		return
	}
	if len(tasks) == 0 {
		return
	}

	now := time.Now()
	projectCache := make(map[string]*types.Project)

	for _, task := range tasks {
		project, cached := projectCache[task.ProjectID]
		if !cached {
			project, err = o.store.GetProject(ctx, task.ProjectID)
			if err != nil {
				if !isDeletedProjectError(err) {
					log.Warn().Err(err).
						Str("task_id", task.ID).
						Str("project_id", task.ProjectID).
						Msg("Failed to load project during archive sweep")
				}
				projectCache[task.ProjectID] = nil
				continue
			}
			projectCache[task.ProjectID] = project
		}
		if project == nil {
			continue
		}

		// Busy tasks are protected before the staleness check: an agent that
		// is still working means the work is not abandoned, whatever the
		// task's own timestamps say.
		if o.taskIsBusy(ctx, task) {
			continue
		}

		if !shouldArchiveStaleTask(project, task, now) {
			continue
		}

		archive := func() error {
			// Reload and re-check under the lifecycle lock, so restore cannot
			// race the agent stop and archive write.
			latest, err := o.store.GetSpecTask(ctx, task.ID)
			if err != nil {
				log.Warn().Err(err).
					Str("task_id", task.ID).
					Msg("Failed to reload task during archive sweep")
				return nil
			}
			if latest.Archived || !shouldArchiveStaleTask(project, latest, now) {
				return nil
			}

			o.stopTaskAgentsBeforeArchive(ctx, latest)

			latest.Archived = true
			if err := o.store.UpdateSpecTask(ctx, latest); err != nil {
				log.Warn().Err(err).
					Str("task_id", task.ID).
					Msg("Failed to archive task during archive sweep")
				return nil
			}

			log.Info().
				Str("task_id", task.ID).
				Str("project_id", task.ProjectID).
				Str("status", latest.Status.String()).
				Msg("Auto-archived stale task")
			return nil
		}
		if o.prProposals != nil && o.prProposals.git != nil {
			if err := o.prProposals.git.WithRepoLock("task:"+task.ID, archive); err != nil {
				log.Warn().Err(err).
					Str("task_id", task.ID).
					Msg("Failed to lock task during archive sweep")
			}
		} else {
			_ = archive()
		}
	}
}

// shouldArchiveStaleTask reports whether an inactive task is old enough to be
// archived by the hourly stale-task cleanup.
//
// Callers must already have established that the task is not busy; that
// requires store lookups, so it is done by the sweep (see taskIsBusy) and not
// by this pure predicate.
func shouldArchiveStaleTask(project *types.Project, task *types.SpecTask, now time.Time) bool {
	if !project.ArchiveStaleTasksEnabled {
		return false
	}

	// These statuses are waiting on a machine step the orchestrator will drive
	// to completion on its own: a queued spec or implementation run, a PR
	// awaiting CI/merge, or an already-done task (handled by the event-driven
	// completed-task automation). Archiving them would pull the rug out from
	// under that work.
	//
	// implementation is deliberately absent. A task left in implementation with
	// no running agent and no recent activity is abandoned — typically a
	// spec-task swarm lane whose agent exited without closing the task out —
	// and no machine step will ever finish it. taskIsBusy protects a live run;
	// this predicate only ever sees tasks the caller already found idle.
	switch task.Status {
	case types.TaskStatusSpecGeneration,
		types.TaskStatusImplementationQueued,
		types.TaskStatusPullRequest,
		types.TaskStatusDone:
		return false
	}

	return taskIdleSince(project, task, now)
}

// taskIdleSince reports whether the task has had no activity — a message, a
// status change, or creation — within the project's stale window.
func taskIdleSince(project *types.Project, task *types.SpecTask, now time.Time) bool {
	staleDays := project.ArchiveStaleTasksDays
	if staleDays < 1 {
		staleDays = defaultArchiveStaleTasksDays
	}
	idleSince := now.Add(-time.Duration(staleDays) * 24 * time.Hour)

	lastActivity := task.CreatedAt
	if task.LastMessageAt != nil && task.LastMessageAt.After(lastActivity) {
		lastActivity = *task.LastMessageAt
	}
	if task.StatusUpdatedAt != nil && task.StatusUpdatedAt.After(lastActivity) {
		lastActivity = *task.StatusUpdatedAt
	}
	return lastActivity.Before(idleSince)
}

// taskIsBusy reports whether the task has work in flight that must not be
// archived out from under it, whatever its own timestamps say.
//
// "Busy" means a machine is working or about to: an external agent or planning
// session desktop in any state other than a known-idle one. Starting and
// restarting desktops count as busy so a task resumed just before the sweep is
// not archived while its agent boots.
//
// A lookup failure is treated as busy. Declining to archive is always the safe
// direction, and the next sweep retries.
func (o *SpecTaskOrchestrator) taskIsBusy(ctx context.Context, task *types.SpecTask) bool {
	if o.store == nil {
		return true
	}

	externalAgent, err := o.store.GetSpecTaskExternalAgent(ctx, task.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Warn().Err(err).
				Str("task_id", task.ID).
				Msg("Stale-task sweep: cannot determine agent state; treating task as busy")
			return true
		}
	} else if externalAgent != nil && !agentStatusIdle(externalAgent.Status) {
		return true
	}

	if task.PlanningSessionID == "" {
		return false
	}

	session, err := o.store.GetSession(ctx, task.PlanningSessionID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Warn().Err(err).
				Str("task_id", task.ID).
				Str("session_id", task.PlanningSessionID).
				Msg("Stale-task sweep: cannot determine session state; treating task as busy")
			return true
		}
		return false
	}
	if session == nil {
		return false
	}

	return !agentStatusIdle(session.Metadata.ExternalAgentStatus)
}

// agentStatusIdle reports whether an external agent status means no desktop is
// running or coming up. Unknown statuses read as not idle.
func agentStatusIdle(status string) bool {
	switch status {
	case "", "stopped", "terminated", "terminated_idle":
		return true
	}
	return false
}

// stopTaskAgentsBeforeArchive mirrors the manual archive handler: any running
// agent for the task is stopped before the task disappears from the board.
func (o *SpecTaskOrchestrator) stopTaskAgentsBeforeArchive(ctx context.Context, task *types.SpecTask) {
	if o.containerExecutor == nil {
		return
	}

	if task.PlanningSessionID != "" {
		session, err := o.store.GetSession(ctx, task.PlanningSessionID)
		if err == nil && session.Metadata.AgentType == "zed_external" {
			if err := o.containerExecutor.StopDesktop(ctx, task.PlanningSessionID); err != nil {
				log.Warn().Err(err).
					Str("task_id", task.ID).
					Str("session_id", task.PlanningSessionID).
					Msg("Failed to stop agent session when auto-archiving (continuing anyway)")
			}
		}
	}

	externalAgent, err := o.store.GetSpecTaskExternalAgent(ctx, task.ID)
	if err == nil && externalAgent != nil && externalAgent.Status == "running" {
		if err := o.containerExecutor.StopDesktop(ctx, externalAgent.ID); err != nil {
			log.Warn().Err(err).
				Str("task_id", task.ID).
				Str("agent_id", externalAgent.ID).
				Msg("Failed to stop external agent when auto-archiving (continuing anyway)")
		} else {
			externalAgent.Status = "stopped"
			_ = o.store.UpdateSpecTaskExternalAgent(ctx, externalAgent)
		}
	}
}
