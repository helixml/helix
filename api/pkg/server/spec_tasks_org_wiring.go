package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

// specTaskWorkflow adapts the HelixAPIServer's spec-task workflow code to
// the runtimehelix.SpecTaskWorkflow port. It reuses the exact canonical
// code the REST UI drives: SpecDrivenTaskService.ApproveSpecs for spec
// approval, and ensurePullRequestsForAllRepos for opening one PR per
// repo attached to the project. No spec-task logic is duplicated here.
type specTaskWorkflow struct {
	apiServer *HelixAPIServer
}

func (w specTaskWorkflow) ApproveSpecs(ctx context.Context, task *types.SpecTask) error {
	return w.apiServer.specDrivenTaskService.ApproveSpecs(ctx, task)
}

func (w specTaskWorkflow) EnsurePullRequests(ctx context.Context, task *types.SpecTask, primaryRepoID, userID string) error {
	return w.apiServer.ensurePullRequestsForAllRepos(ctx, task, primaryRepoID, userID)
}

// RequestChanges delivers the reviewer's comment to the task's agent as a
// revision instruction — the exact mechanism the REST design-review
// "request_changes" branch uses (BuildRevisionInstructionPrompt +
// enqueueSpecTaskAgentMessage, which steers). The status transition itself
// is already persisted by the runtime impl; this only carries the comment.
func (w specTaskWorkflow) RequestChanges(ctx context.Context, task *types.SpecTask, comment, userID string, provenance types.TurnProvenance) error {
	message := services.BuildRevisionInstructionPrompt(task, comment)
	return w.apiServer.enqueueSpecTaskAgentMessage(ctx, task, message, userID, provenance)
}

func (w specTaskWorkflow) SendAgentMessage(ctx context.Context, task *types.SpecTask, message string, interrupt bool, userID string, provenance types.TurnProvenance) (string, error) {
	return w.apiServer.enqueueAgentMessageAs(ctx, task.PlanningSessionID, message, steerUnlessInterrupt(interrupt), userID, task.ID, provenance)
}

func (w specTaskWorkflow) CompleteTask(ctx context.Context, task *types.SpecTask) error {
	_, err := w.apiServer.prProposals.CompleteTask(ctx, task.ID)
	return err
}

func (w specTaskWorkflow) StartAgent(ctx context.Context, task *types.SpecTask, userID string) error {
	user, session, err := w.loadActorAndSession(ctx, task, userID)
	if err != nil {
		return err
	}
	if w.apiServer.externalAgentExecutor == nil {
		return errors.New("external agent executor not available")
	}
	if _, err := w.apiServer.resumeSessionInternal(ctx, user, session); err != nil {
		return fmt.Errorf("resume session: %w", err)
	}
	return nil
}

func (w specTaskWorkflow) UnarchiveTask(ctx context.Context, task *types.SpecTask, userID string) (*types.SpecTask, error) {
	restored, wasArchived, err := w.apiServer.prProposals.UnarchiveForAgent(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	if wasArchived && w.apiServer.auditLogService != nil {
		userEmail := ""
		user, getErr := w.apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: userID})
		if getErr == nil && user != nil {
			userEmail = user.Email
		}
		w.apiServer.auditLogService.LogTaskUnarchived(ctx, restored, userID, userEmail)
	}
	return restored, nil
}

func (w specTaskWorkflow) StopAgent(ctx context.Context, task *types.SpecTask) error {
	if task.PlanningSessionID == "" || w.apiServer.externalAgentExecutor == nil {
		return nil
	}
	return w.apiServer.externalAgentExecutor.StopDesktop(ctx, task.PlanningSessionID)
}

func (w specTaskWorkflow) RestartAgent(ctx context.Context, task *types.SpecTask, userID string) (int, bool, error) {
	user, session, err := w.loadActorAndSession(ctx, task, userID)
	if err != nil {
		return 0, false, err
	}
	if w.apiServer.externalAgentExecutor == nil {
		return 0, false, errors.New("external agent executor not available")
	}
	resetThread := w.apiServer.threadIsWedged(ctx, session)
	threadReset := resetThread && session.Metadata.ZedThreadID != ""
	promptsReset, httpErr := w.apiServer.restartSessionContainer(ctx, user, session, resetThread)
	if httpErr != nil {
		return 0, false, fmt.Errorf("restart session: %w", httpErr)
	}
	return promptsReset, threadReset, nil
}

func (w specTaskWorkflow) loadActorAndSession(ctx context.Context, task *types.SpecTask, userID string) (*types.User, *types.Session, error) {
	user, err := w.apiServer.Store.GetUser(ctx, &store.GetUserQuery{ID: userID})
	if err != nil {
		return nil, nil, fmt.Errorf("get acting user: %w", err)
	}
	if user == nil {
		return nil, nil, fmt.Errorf("acting user %s not found", userID)
	}
	session, err := w.apiServer.Store.GetSession(ctx, task.PlanningSessionID)
	if err != nil {
		return nil, nil, fmt.Errorf("get planning session: %w", err)
	}
	if session == nil {
		return nil, nil, fmt.Errorf("planning session %s not found", task.PlanningSessionID)
	}
	return user, session, nil
}

// steerUnlessInterrupt is the delivery for a bot's message to a task's agent:
// steer by default, so the agent is not stopped; interrupt only when the bot
// explicitly asks for the current turn to be cancelled.
func steerUnlessInterrupt(interrupt bool) types.PromptDelivery {
	if interrupt {
		return types.PromptDeliveryInterrupt
	}
	return types.PromptDeliverySteer
}
