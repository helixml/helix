package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// desktopResumeReapStaleThreshold is how long a state=waiting interaction with
// no live WebSocket must have been idle before the queue-side liveness guard
// treats it as an orphan (agent gone) and reaps it so the desktop can resume.
// Sized above the auto-wake stuck threshold (180s) so a genuinely in-flight or
// mid-boot turn is never mistaken for a dead one.
const desktopResumeReapStaleThreshold = 3 * time.Minute

// isOrphanedWaitingInteraction reports whether `latest` (the newest interaction
// of `session`) is a state=waiting turn whose external agent has gone away and
// will therefore never complete — the case that deadlocks the prompt-queue
// busy-check and stops the desktop from resuming. Pure so it can be unit-tested
// exhaustively against every branch of the boot/live/orphan matrix.
//
// All must hold to classify as orphaned (any failing → treat as busy, defer):
//   - latest is state=waiting (nothing else can be actively streaming);
//   - no live WebSocket to the agent (wsLive=false) — a live turn keeps one;
//   - the sandbox is explicitly stopped; OR the thread is established and the
//     turn has been idle past desktopResumeReapStaleThreshold. A terminal
//     lifecycle state is authoritative even before first-thread creation, so a
//     new message can wake the sandbox immediately. Otherwise an empty
//     ZedThreadID and the staleness window protect a mid-boot first turn.
func isOrphanedWaitingInteraction(session *types.Session, latest *types.Interaction, wsLive bool, now time.Time) bool {
	if session == nil || latest == nil {
		return false
	}
	if latest.State != types.InteractionStateWaiting {
		return false
	}
	if wsLive {
		return false
	}
	if session.Metadata.ExternalAgentStatus == "stopped" || session.Metadata.ExternalAgentStatus == "terminated_idle" {
		return true
	}
	if session.Metadata.ZedThreadID == "" {
		return false
	}
	return now.Sub(latest.Updated) > desktopResumeReapStaleThreshold
}

// @Summary Sync the prompt delivery queue
// @Description Sync durable prompt delivery state from the frontend (union merge - no deletes)
// @Tags PromptQueue
// @Accept json
// @Produce json
// @Param request body types.PromptHistorySyncRequest true "Prompt queue entries to sync"
// @Success 200 {object} types.PromptHistorySyncResponse
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security ApiKeyAuth
// @Router /api/v1/prompt-history/sync [post]
func (apiServer *HelixAPIServer) syncPromptHistory(_ http.ResponseWriter, req *http.Request) (*types.PromptHistorySyncResponse, *system.HTTPError) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	var syncReq types.PromptHistorySyncRequest
	if err := json.NewDecoder(req.Body).Decode(&syncReq); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}

	// Validate required fields. A queue is scoped either to a spec task
	// (spec-task page) or to a session (org-chat / bot session with no spec task).
	if syncReq.SpecTaskID == "" && syncReq.SessionID == "" {
		return nil, system.NewHTTPError400("spec_task_id or session_id is required")
	}

	// The response carries every owner's rows for this task/session, so it needs
	// the list path's read access; entries are queued as turns into the scope's
	// session, which needs the access sending a message does.
	scopeAction := types.ActionGet
	if len(syncReq.Entries) > 0 {
		scopeAction = types.ActionUpdate
	}
	scope, httpErr := apiServer.authorizeUserToPromptQueue(ctx, user, syncReq.SpecTaskID, syncReq.SessionID, scopeAction)
	if httpErr != nil {
		return nil, httpErr
	}
	// And the write side: each entry names the session its prompt will be
	// dispatched to, which the scope check above does not cover.
	if httpErr := apiServer.authorizeSyncEntryTargets(ctx, user, syncReq.Entries, scope.sessionID); httpErr != nil {
		return nil, httpErr
	}
	// Entries that name no session fall back to the authorized one, so a created
	// row can never be left with an empty session_id (it would never dispatch).
	syncReq.SessionID = scope.sessionID
	syncReq.ProjectID = scope.projectID

	provenance, err := requestTurnProvenance(ctx, user)
	if err != nil {
		return nil, system.NewHTTPError403(err.Error())
	}
	response, err := apiServer.Store.SyncPromptHistory(ctx, user.ID, provenance, &syncReq)
	if err != nil {
		log.Error().Err(err).
			Str("user_id", user.ID).
			Str("spec_task_id", syncReq.SpecTaskID).
			Msg("Failed to sync prompt history")
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to sync prompt history: %v", err))
	}

	log.Info().
		Str("user_id", user.ID).
		Str("spec_task_id", syncReq.SpecTaskID).
		Int("synced", response.Synced).
		Int("existing", response.Existing).
		Int("total_entries", len(response.Entries)).
		Msg("Synced prompt history")

	if syncReq.SpecTaskID != "" {
		// Synchronously mark the canonical session as "starting" if it's idle and
		// has no live WebSocket. This closes the race that caused the
		// "Starting Desktop..." spinner to flicker off: the frontend's first
		// refetch after the optimistic cache write would otherwise overwrite
		// "starting" with the still-stale "stopped" backend row, because the
		// wake goroutine below has not yet had time to call StartDesktop and
		// have hydra write status=starting to the DB. See spec
		// design/tasks/002047_yet-again-sending-a/design.md.
		apiServer.markCanonicalSessionStartingForSync(ctx, syncReq.SpecTaskID)

		// Process pending prompts in the background — spec-task queue path
		// (resolves the canonical planning session + duplicate-session filter).
		go apiServer.processPendingPromptsForIdleSessions(context.Background(), syncReq.SpecTaskID)
	} else {
		// Session-scoped queue (org-chat / bot session): nudge the session poller
		// directly.
		go apiServer.processPendingPromptsForSession(context.Background(), syncReq.SessionID)
	}

	return response, nil
}

// markCanonicalSessionStartingForSync flips the canonical planning session's
// external_agent_status to "starting" when its desktop is genuinely idle (no
// live WebSocket connection to the external agent). No-op when the session is
// already "starting" / "running", or when a WS is alive (the existing socket
// will deliver the prompt without any boot). Failures are logged but never
// surfaced to the caller — the synchronous mark is a UX optimisation, not a
// correctness requirement; the async wake goroutine that fires next still
// works as before.
func (apiServer *HelixAPIServer) markCanonicalSessionStartingForSync(ctx context.Context, specTaskID string) {
	if specTaskID == "" {
		return
	}
	specTask, err := apiServer.Store.GetSpecTask(ctx, specTaskID)
	if err != nil || specTask == nil {
		log.Debug().Err(err).Str("spec_task_id", specTaskID).Msg("[PROMPT-SYNC] cannot resolve spec task for sync-time mark; skipping")
		return
	}
	sessionID := specTask.PlanningSessionID
	if sessionID == "" {
		return
	}
	if conn, connected := apiServer.externalAgentWSManager.getConnection(sessionID); connected && conn != nil {
		return
	}
	updated, err := apiServer.Store.MarkSessionStartingIfIdle(ctx, sessionID)
	if err != nil {
		log.Warn().Err(err).
			Str("spec_task_id", specTaskID).
			Str("session_id", sessionID).
			Msg("[PROMPT-SYNC] failed to mark session starting; spinner may flicker")
		return
	}
	if updated {
		log.Info().
			Str("spec_task_id", specTaskID).
			Str("session_id", sessionID).
			Msg("[PROMPT-SYNC] marked idle session as starting (no live WS)")
	} else {
		log.Debug().
			Str("spec_task_id", specTaskID).
			Str("session_id", sessionID).
			Msg("[PROMPT-SYNC] session already starting/running; no mark needed")
	}
}

// processPendingPromptsForIdleSessions checks the database for any pending prompts
// (both interrupt and queue) and processes them if the session is idle
// This handles prompts that may have been synced but never processed
func (apiServer *HelixAPIServer) processPendingPromptsForIdleSessions(ctx context.Context, specTaskID string) {
	if specTaskID == "" {
		return
	}

	log.Info().
		Str("spec_task_id", specTaskID).
		Msg("🔍 [QUEUE] Processing pending prompts for spec task")

	// Query the database for ALL pending prompts for this spec task
	entries, err := apiServer.Store.ListPromptHistoryBySpecTask(ctx, specTaskID)
	if err != nil {
		log.Error().Err(err).Str("spec_task_id", specTaskID).Msg("Failed to list prompt history for queue processing")
		return
	}

	// Determine the canonical planning session for this spec task.
	// We only deliver prompts to the session that is the authoritative planning session
	// (task.PlanningSessionID). If a duplicate orphan session was created by a race
	// condition (issue #10), we must not deliver prompts to it — that causes duplicate
	// message sends (issue #2) and confuses the agent (issue #9).
	var canonicalSessionID string
	if specTask, taskErr := apiServer.Store.GetSpecTask(ctx, specTaskID); taskErr == nil && specTask != nil {
		canonicalSessionID = specTask.PlanningSessionID
	}

	// Collect the distinct sessions that have pending prompts, honouring the
	// canonical-session filter (issue #10b): only the authoritative planning
	// session is driven; duplicate race sessions are skipped. If we couldn't
	// determine the canonical session, fall through to the old behaviour of
	// processing every session that has pending prompts.
	seen := make(map[string]bool)
	for _, entry := range entries {
		if entry.Status != "pending" && entry.Status != "failed" {
			continue
		}
		if entry.SessionID == "" {
			continue
		}
		if canonicalSessionID != "" && entry.SessionID != canonicalSessionID {
			log.Debug().
				Str("spec_task_id", specTaskID).
				Str("canonical_session_id", canonicalSessionID).
				Str("skipped_session_id", entry.SessionID).
				Msg("🔍 [QUEUE] Skipping prompt for non-canonical session (duplicate race session)")
			continue
		}
		if seen[entry.SessionID] {
			continue
		}
		seen[entry.SessionID] = true
		apiServer.processPendingPromptsForSession(ctx, entry.SessionID)
	}
}

// processPendingPromptsForSession drains any pending prompts for a single
// session: dispatch when idle, defer when busy. This is the session-scoped core
// shared by the spec-task poller (above) and the general enqueue path — the
// delivery unit is the session, not the spec task, so bots / general session
// sends get the exact busy-defer, thread-establishment boot barrier, and
// PR #2808 orphaned-waiting reap that make the queue reliable.
func (apiServer *HelixAPIServer) processPendingPromptsForSession(ctx context.Context, sessionID string) {
	if sessionID == "" {
		return
	}

	// Coarse "is there work, and of which kind" check for this session. The
	// actual claim/dispatch selectors (GetNext*Prompt) do the retry gating; here
	// we only need to know whether interrupt vs queue prompts are pending to pick
	// the drain function.
	entries, err := apiServer.Store.ListPromptHistoryBySession(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to list session prompts for queue processing")
		return
	}
	interruptCount := 0
	steerCount := 0
	queueCount := 0
	for _, entry := range entries {
		if entry.Status != "pending" && entry.Status != "failed" {
			continue
		}
		switch {
		case entry.Interrupt:
			interruptCount++
		case entry.Steer:
			steerCount++
		default:
			queueCount++
		}
	}
	if interruptCount == 0 && steerCount == 0 && queueCount == 0 {
		return
	}

	session, err := apiServer.Store.GetSession(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to get session for queue processing")
		return
	}
	if session == nil {
		return
	}

	// Load the MOST RECENT interaction so we can check if the session is busy.
	// DESC + PerPage 1 returns just the newest interaction instead of an old
	// complete turn from the first page of a long session.
	interactions, _, err := apiServer.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    sessionID,
		GenerationID: session.GenerationID,
		PerPage:      1,
		Order:        "created DESC, id DESC",
	})
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to list interactions for queue processing")
		return
	}

	// Session is idle iff there is no interaction, or the latest one is
	// not still Waiting for Zed. interactions[0] is the newest because of
	// the DESC order above.
	isIdle := true
	if len(interactions) > 0 && interactions[0].State == types.InteractionStateWaiting {
		isIdle = false
	}

	if isIdle {
		if interruptCount > 0 {
			log.Info().
				Str("session_id", sessionID).
				Int("interrupt_count", interruptCount).
				Msg("📤 [QUEUE] Session is idle with interrupt prompts, sending interrupt")
			apiServer.processInterruptPrompt(ctx, sessionID)
		} else {
			// Queue-mode messages when idle: use processPromptQueue for consistent semantics.
			// This ensures queue-mode messages always go through the same code path as
			// post-message_completed dispatch (Bug 2 fix).
			log.Info().
				Str("session_id", sessionID).
				Int("queue_count", queueCount).
				Msg("📤 [QUEUE] Session is idle with queue-mode prompts, dispatching via processPromptQueue")
			apiServer.processPromptQueue(ctx, sessionID)
		}
	} else if interruptCount > 0 {
		// THREAD-ESTABLISHMENT BARRIER: an interrupt cancels the agent's
		// current turn and injects a new message — that only makes sense once
		// the session's thread exists. During the agent boot race the session
		// can be "busy" (the very first message is an in-flight Waiting
		// interaction) while its thread is NOT yet established (ZedThreadID
		// empty, thread_created not received). Firing the interrupt now would
		// (a) cancel the just-delivered first turn before the agent processes
		// it and (b) dispatch with an empty acp_thread_id, forking a NEW thread
		// divorced from the first message — so the agent runs with no context.
		// Defer until the first message lands and thread_created sets
		// ZedThreadID; the prompt stays pending and the next poll retries,
		// then the interrupt fires into the SAME, established thread.
		// See design/2026-06-19-incident-interrupt-during-boot-context-loss.md.
		if session.Metadata.ZedThreadID == "" {
			log.Info().
				Str("session_id", sessionID).
				Int("interrupt_count", interruptCount).
				Msg("⏸️ [QUEUE] Busy but thread not established yet (no ZedThreadID) — deferring interrupt until first message lands and thread_created arrives")
		} else {
			// Session is busy but there are interrupt prompts - these should interrupt the agent
			log.Info().
				Str("session_id", sessionID).
				Int("interrupt_count", interruptCount).
				Msg("📤 [QUEUE] Session is busy but has interrupt prompts, sending interrupt")
			apiServer.processInterruptPrompt(ctx, sessionID)
		}
	} else {
		// Liveness guard for the busy branch. A Waiting latest interaction
		// normally means an agent is actively streaming a turn, so we defer
		// the queue until message_completed. BUT if the agent has gone away
		// (desktop idle-stopped / crashed / restarted) that completion never
		// arrives: the queue waits forever AND the desktop never resumes —
		// the exact deadlock behind the "didn't boot when I sent a message"
		// incident. The idle-checker reaps at stop time for the idle path;
		// this net covers every OTHER way the desktop dies (OOM, crash,
		// stack restart) where nothing reaped the dangling interaction.
		//
		// Reap ONLY when all three hold, so we never kill a live or mid-boot
		// turn:
		//   - no live WebSocket to the external agent (a live turn has one);
		//   - the sandbox explicitly reports a terminal state; OR its thread is
		//     established and the waiting interaction is stale beyond the reap
		//     threshold. A known-stopped sandbox can be resumed immediately, even
		//     if it died during first-thread creation. Ambiguous disconnects retain
		//     the boot barrier and grace period that protect an in-flight turn.
		latest := interactions[0]
		_, wsLive := apiServer.externalAgentWSManager.getConnection(sessionID)
		if isOrphanedWaitingInteraction(session, latest, wsLive, time.Now()) {
			reaped, reapErr := apiServer.Store.ReapWaitingInteractions(ctx, sessionID, types.InteractionStateInterrupted, "desktop stopped while turn in-flight; reaped so queue can resume")
			if reapErr != nil {
				log.Error().Err(reapErr).Str("session_id", sessionID).Msg("Failed to reap orphaned waiting interaction; queue still blocked")
			} else {
				log.Warn().
					Str("session_id", sessionID).
					Int("reaped_count", len(reaped)).
					Time("latest_waiting_updated", latest.Updated).
					Msg("♻️ [QUEUE] Reaped orphaned waiting interaction (no live agent) — dispatching queued prompt to resume desktop")
				for _, in := range reaped {
					apiServer.publishInteractionUpdateToFrontend(sessionID, session.Owner, in)
				}
				if interruptCount > 0 {
					apiServer.processInterruptPrompt(ctx, sessionID)
				} else {
					apiServer.processPromptQueue(ctx, sessionID)
				}
			}
		} else if steerCount > 0 && wsLive && canSteerMidTurn(session) {
			log.Info().
				Str("session_id", sessionID).
				Int("steer_count", steerCount).
				Msg("🧭 [QUEUE] Session is busy and the agent can steer, delivering steer prompt into the running turn")
			apiServer.processSteerPrompt(ctx, sessionID)
		} else {
			if wsLive && latest.PendingQuestion != nil {
				for _, entry := range entries {
					if (entry.Status != "pending" && entry.Status != "failed") || entry.Interrupt || !isChatReply(entry) {
						continue
					}
					if err := apiServer.cancelQuestionForChatReply(ctx, latest, entry); err != nil {
						log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to cancel the pending question for a queued chat message")
					}
					break
				}
			}
			log.Debug().
				Str("session_id", sessionID).
				Int("queue_count", queueCount).
				Msg("Session is busy (interaction waiting), queue prompts will be processed after message_completed")
		}
	}
}

// authorizeUserToPromptQueue checks that user may perform action on the prompt
// queue identified by specTaskID (preferred) or sessionID.
//
// This is load-bearing. The queue read path used to be scoped by user_id, which
// doubled as its authorization: you could only ever see your own rows. That made
// a teammate's or a bot's queued prompts invisible even though they were about to
// run on the session you are looking at — the queue lied about the agent's state.
// The rows are now returned for the whole task/session, so the check that used to
// be implicit has to be made explicitly here, or knowing a spec_task_id would be
// enough to read someone else's queue.
// Returns the authorized scope: its session is the sync path's default target
// for entries that carry no session of their own.
func (apiServer *HelixAPIServer) authorizeUserToPromptQueue(ctx context.Context, user *types.User, specTaskID, sessionID string, action types.Action) (promptQueueScope, *system.HTTPError) {
	if specTaskID != "" {
		specTask, err := apiServer.Store.GetSpecTask(ctx, specTaskID)
		if err != nil {
			return promptQueueScope{}, system.NewHTTPError404("spec task not found")
		}
		if err := enforceKeyTaskScope(user, specTask.ID); err != nil {
			return promptQueueScope{}, system.NewHTTPError404("spec task not found")
		}
		project, err := apiServer.Store.GetProject(ctx, specTask.ProjectID)
		if err != nil {
			return promptQueueScope{}, system.NewHTTPError404("project not found")
		}
		// Same rule as a session of the project, so a caller gets the same answer
		// whether the queue is named by its task or by its session.
		if err := apiServer.authorizeUserToProject(ctx, user, project, projectSessionAction(project, action)); err != nil {
			return promptQueueScope{}, system.NewHTTPError403(err.Error())
		}
		return promptQueueScope{sessionID: specTask.PlanningSessionID, projectID: project.ID}, nil
	}

	session, err := apiServer.Store.GetSession(ctx, sessionID)
	if err != nil || session == nil {
		return promptQueueScope{}, system.NewHTTPError404("session not found")
	}
	if err := apiServer.authorizeUserToSession(ctx, user, session, action); err != nil {
		return promptQueueScope{}, system.NewHTTPError403(err.Error())
	}
	return promptQueueScope{sessionID: session.ID, projectID: session.ProjectID}, nil
}

// promptQueueScope is what authorizeUserToPromptQueue authorized.
type promptQueueScope struct {
	sessionID string
	projectID string
}

// authorizeSyncEntryTargets checks that the caller may send to every session the
// synced entries name.
//
// The read scope is NOT sufficient authorization for the write side. A created
// row's session_id is what the queue drain dispatches to, and it arrives from the
// client per entry — so without this check any authenticated user could sync an
// entry naming someone else's session and have their content delivered into that
// agent's turn. Validating the scope's spec_task_id/session_id alone does not
// cover it, because the entry carries its own session.
//
// Each distinct target is authorized individually rather than being forced to
// equal the scope's session: a spec-task view legitimately drives more than one
// session (a desktop tab can host the project's exploratory session, with its own
// composer), so collapsing them all onto the planning session would silently drop
// those prompts. ActionUpdate, not ActionGet — this results in a message being
// delivered to that session's agent.
func (apiServer *HelixAPIServer) authorizeSyncEntryTargets(ctx context.Context, user *types.User, entries []types.PromptHistoryEntrySync, authorizedSessionID string) *system.HTTPError {
	checked := make(map[string]struct{}, 1)
	for _, entry := range entries {
		if entry.SessionID == "" || entry.SessionID == authorizedSessionID {
			continue
		}
		if _, done := checked[entry.SessionID]; done {
			continue
		}
		checked[entry.SessionID] = struct{}{}

		session, err := apiServer.Store.GetSession(ctx, entry.SessionID)
		if err != nil || session == nil {
			return system.NewHTTPError404(fmt.Sprintf("session %s not found", entry.SessionID))
		}
		if err := apiServer.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
			return system.NewHTTPError403(err.Error())
		}
	}
	return nil
}

// enqueueAgentMessage is the single entry point for every message Helix sends
// to an agent on its own initiative (notifications, review feedback, handoffs).
// It always steers: the message reaches a busy agent at its next step without
// cancelling its turn, and waits for the turn to end when the agent cannot
// steer. Audit agent-bound messages here. The only other senders are
// enqueueAgentMessageAs (callers that choose a mode), RunExternalAgent
// (blocking trigger/chat path, sends steer) and org activations
// (helix_org_inproc.go, idempotent rows with Steer set).
//
// It inserts a pending prompt_history_entries row and nudges the
// session-scoped poller — the mechanism the frontend uses via
// syncPromptHistory. notifyUserID, when non-empty, is the user the response is
// streamed to (design-review commenter). specTaskID is optional. Returns the
// prompt-history entry ID so callers can correlate the response.
func (apiServer *HelixAPIServer) enqueueAgentMessage(ctx context.Context, sessionID, message, notifyUserID, specTaskID string, provenance types.TurnProvenance) (string, error) {
	return apiServer.enqueueAgentMessageAs(ctx, sessionID, message, types.PromptDeliverySteer, notifyUserID, specTaskID, provenance)
}

// enqueueAgentMessageAs is enqueueAgentMessage for callers that choose the
// delivery themselves: the session-messages API and an org bot messaging a
// task's agent. Queue defers until idle; interrupt cancels the current turn
// (respecting the boot barrier).
func (apiServer *HelixAPIServer) enqueueAgentMessageAs(ctx context.Context, sessionID, message string, delivery types.PromptDelivery, notifyUserID, specTaskID string, provenance types.TurnProvenance) (string, error) {
	promptID, err := apiServer.persistQueuedPrompt(ctx, sessionID, message, delivery, notifyUserID, specTaskID, provenance)
	if err != nil {
		return "", err
	}
	apiServer.nudgeSessionQueue(sessionID)
	return promptID, nil
}

// resolveSpecTaskIDForSession returns the id of the spec task that owns sessionID
// via its planning_session_id, or "" when the session is a plain (non-spec-task)
// session such as an org-chat or bot session — an empty spec_task_id is legitimate
// there. Archived tasks count: their queue must still render.
//
// This exists because the prompt-queue UI queries by spec_task_id. A row written
// with an empty one is invisible even though it is correctly queued and will be
// dispatched — see design/tasks/003021_queued-agent-messages.
func (apiServer *HelixAPIServer) resolveSpecTaskIDForSession(ctx context.Context, sessionID string) (string, error) {
	tasks, err := apiServer.Store.ListSpecTasks(ctx, &types.SpecTaskFilters{
		PlanningSessionID: sessionID,
		IncludeArchived:   true,
		Limit:             2,
	})
	if err != nil {
		return "", fmt.Errorf("failed to resolve spec task for session %s: %w", sessionID, err)
	}
	if len(tasks) == 0 {
		return "", nil
	}
	if len(tasks) > 1 {
		log.Warn().
			Str("session_id", sessionID).
			Int("match_count", len(tasks)).
			Str("chosen_spec_task_id", tasks[0].ID).
			Msg("Session is the planning session of more than one spec task; stamping the first")
	}
	return tasks[0].ID, nil
}

// persistQueuedPrompt inserts the pending prompt row synchronously and returns
// its id, WITHOUT nudging the poller. Callers that must persist a link to the
// prompt before dispatch runs (the design-review comment path stores
// comment.PromptID so the dispatch-time backfill can find it) use this + an
// explicit nudgeSessionQueue once their link is saved, closing the race where
// the async poller could dispatch before the link exists.
func (apiServer *HelixAPIServer) persistQueuedPrompt(ctx context.Context, sessionID, message string, delivery types.PromptDelivery, notifyUserID, specTaskID string, provenance types.TurnProvenance) (string, error) {
	if err := provenance.Validate(); err != nil {
		return "", fmt.Errorf("enqueueAgentMessage: %w", err)
	}
	if sessionID == "" {
		return "", fmt.Errorf("enqueueAgentMessage: sessionID is required")
	}
	if message == "" {
		return "", fmt.Errorf("enqueueAgentMessage: message is required")
	}
	interrupt, steer, err := delivery.Flags()
	if err != nil {
		return "", fmt.Errorf("enqueueAgentMessage: %w", err)
	}

	session, err := apiServer.Store.GetSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("failed to get session %s: %w", sessionID, err)
	}
	if session == nil {
		return "", fmt.Errorf("session %s not found", sessionID)
	}

	// Callers that already know their spec task pass it explicitly. The generic
	// session-messages API (the HelixOS path) cannot, so resolve it here — a row
	// with an empty spec_task_id is invisible in the queue UI.
	if specTaskID == "" {
		specTaskID, err = apiServer.resolveSpecTaskIDForSession(ctx, sessionID)
		if err != nil {
			return "", err
		}
	}

	entry := &types.PromptHistoryEntry{
		ID:           system.GeneratePromptHistoryID(),
		UserID:       session.Owner,
		ProjectID:    session.ProjectID, // best-effort; not required for delivery
		SpecTaskID:   specTaskID,
		SessionID:    sessionID,
		Content:      message,
		Status:       "pending",
		Interrupt:    interrupt,
		Steer:        steer,
		NotifyUserID: notifyUserID,
		Provenance:   provenance,
	}
	if err := apiServer.Store.CreatePromptHistoryEntry(ctx, entry); err != nil {
		return "", fmt.Errorf("failed to enqueue agent message: %w", err)
	}

	log.Info().
		Str("session_id", sessionID).
		Str("prompt_id", entry.ID).
		Str("delivery", string(delivery)).
		Str("spec_task_id", specTaskID).
		Msg("✉️  [QUEUE] Enqueued agent message")

	return entry.ID, nil
}

// nudgeSessionQueue asks the session-scoped poller to drain now, in the
// background. It dispatches when idle (or cancels-then-sends for interrupts).
// Detached context so it survives the caller's request context being cancelled.
func (apiServer *HelixAPIServer) nudgeSessionQueue(sessionID string) {
	go apiServer.processPendingPromptsForSession(context.Background(), sessionID)
}

// canSteerMidTurn reports whether a steer prompt may be delivered into the
// session's running turn. Without the agent's steering capability a steer
// waits for message_completed exactly like a queued prompt. The thread must
// exist for the same boot-race reason as interrupts: a message dispatched with
// an empty acp_thread_id forks a second thread.
func canSteerMidTurn(session *types.Session) bool {
	return session.Metadata.AgentSteeringSupported && session.Metadata.ZedThreadID != ""
}

// processSteerPrompt delivers the next steer prompt into the running turn.
// Unlike an interrupt nothing is cancelled: Zed injects the message and splits
// the turn, completing the steered-from interaction at that point.
func (apiServer *HelixAPIServer) processSteerPrompt(ctx context.Context, sessionID string) {
	defer apiServer.lockPromptDrain(sessionID)()

	nextPrompt, err := apiServer.Store.GetNextSteerPrompt(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to get next steer prompt")
		return
	}
	if nextPrompt == nil {
		return
	}

	log.Info().
		Str("session_id", sessionID).
		Str("prompt_id", nextPrompt.ID).
		Str("content_preview", truncateString(nextPrompt.Content, 50)).
		Msg("🧭 [STEER] Processing steer prompt")

	if err := apiServer.sendQueuedPromptToSession(ctx, sessionID, nextPrompt); err != nil {
		apiServer.requeueUndispatchedPrompt(ctx, sessionID, nextPrompt, err)
		return
	}
}

// processInterruptPrompt processes ONLY interrupt prompts (interrupt=true)
// Used when the session is busy but user sent an interrupt message
func (apiServer *HelixAPIServer) processInterruptPrompt(ctx context.Context, sessionID string) {
	// Serialise drains for this session — see lockPromptDrain. Held across
	// cancel → send so two rapid interrupts can't cancel + dispatch concurrently
	// and reorder; the second interrupt cancels the first's freshly-started turn.
	defer apiServer.lockPromptDrain(sessionID)()

	// Get the next interrupt prompt for this session
	nextPrompt, err := apiServer.Store.GetNextInterruptPrompt(ctx, sessionID)
	if err != nil {
		log.Error().Err(err).Str("session_id", sessionID).Msg("Failed to get next interrupt prompt")
		return
	}

	if nextPrompt == nil {
		log.Debug().Str("session_id", sessionID).Msg("No pending interrupt prompts")
		return
	}

	isRetry := nextPrompt.Status == "failed"
	log.Info().
		Str("session_id", sessionID).
		Str("prompt_id", nextPrompt.ID).
		Str("content_preview", truncateString(nextPrompt.Content, 50)).
		Bool("is_retry", isRetry).
		Msg("📤 [INTERRUPT] Processing interrupt prompt")

	// GetNextInterruptPrompt already atomically claimed this prompt (set status='sending').
	// No additional ClaimPromptForSending call needed — that would fail because
	// the status is already 'sending', causing every interrupt to be silently dropped.

	// Cancel the current turn in Zed before sending the interrupt message.
	// Find the current waiting interaction's request_id and send cancel_current_turn.
	if err := apiServer.cancelCurrentTurnIfActive(ctx, sessionID); err != nil {
		log.Warn().Err(err).
			Str("session_id", sessionID).
			Str("prompt_id", nextPrompt.ID).
			Msg("[INTERRUPT] Current turn cancellation is not confirmed; deferring interrupt prompt")
		// An unacknowledged cancellation is a defer, not a failure — the log line
		// says so. Routing it through the shared classifier keeps it off the retry
		// budget; a genuine cancel error is still recorded as failed.
		apiServer.requeueUndispatchedPrompt(ctx, sessionID, nextPrompt, err)
		return
	}

	// Send the prompt to the session (creates interaction and sends to agent)
	//
	// Interrupts are exempt from the busy check, so a defer here means the
	// BOOT-RACE exception fired (ZedThreadID not yet set). That is also not a
	// failure — the interrupt is redelivered into the same thread once the thread
	// exists — so it must not burn the retry budget either.
	if err := apiServer.sendQueuedPromptToSession(ctx, sessionID, nextPrompt); err != nil {
		apiServer.requeueUndispatchedPrompt(ctx, sessionID, nextPrompt, err)
		return
	}

	log.Info().
		Str("session_id", sessionID).
		Str("prompt_id", nextPrompt.ID).
		Msg("✅ [INTERRUPT] Successfully sent interrupt prompt to session")
}

// cancelCurrentTurnIfActive finds the current waiting interaction for a session
// and sends cancel_current_turn to Zed. It waits up to 3 seconds for acknowledgement.
func (apiServer *HelixAPIServer) cancelCurrentTurnIfActive(ctx context.Context, sessionID string) error {
	status, err := apiServer.cancelActiveTurn(ctx, sessionID)
	if err != nil {
		return err
	}
	if status == "pending" {
		// Defer-class, not a failure: the agent has not acknowledged the cancel
		// yet, so nothing was dispatched and the prompt is redelivered when the
		// ack arrives (handleCancellationAck fires processAnyPendingPrompt).
		// Wrapped so the queue paths don't charge it to the retry budget.
		return fmt.Errorf("external agent cancellation is pending acknowledgement: %w", ErrPromptBusyDeferred)
	}

	if status != "noop" {
		log.Info().
			Str("session_id", sessionID).
			Str("status", status).
			Msg("[INTERRUPT] Turn cancelled successfully")
	}
	return nil
}

// cancelActiveTurn interrupts a queued turn before dispatch, or waits for the
// external agent to acknowledge cancellation of an active turn. A noop means
// there is no waiting turn.
func (apiServer *HelixAPIServer) cancelActiveTurn(ctx context.Context, sessionID string) (string, error) {
	defer apiServer.lockCancelTurn(sessionID)()

	session, err := apiServer.Store.GetSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("get session for cancel: %w", err)
	}
	interactions, _, err := apiServer.Store.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: sessionID, GenerationID: session.GenerationID, PerPage: 1000, Order: "created DESC, id DESC",
	})
	if err != nil {
		return "", fmt.Errorf("list interactions for cancel: %w", err)
	}

	var cancelErrors []error
	hadCancelled := false
	hadPending := false
	// Cancel requests known to be dispatched first. Zed serializes turns on a
	// thread; once the active request is cancelled, an already-accepted queued
	// request may immediately become active. Sending its cancellation afterward
	// catches that transition instead of accepting a premature noop.
	for phase := 0; phase < 2; phase++ {
		for _, interaction := range interactions {
			if interaction.State != types.InteractionStateWaiting {
				continue
			}
			isDispatched := interaction.ExternalAgentDispatchedAt != nil
			if (phase == 0) != isDispatched {
				continue
			}
			status, cancelErr := apiServer.cancelWaitingInteraction(ctx, session, interaction)
			if cancelErr != nil {
				cancelErrors = append(cancelErrors, fmt.Errorf("cancel interaction %s: %w", interaction.ID, cancelErr))
				continue
			}
			switch status {
			case "cancelled":
				hadCancelled = true
			case "pending":
				hadPending = true
			}
		}
	}
	if len(cancelErrors) > 0 {
		return "", errors.Join(cancelErrors...)
	}
	if hadPending {
		return "pending", nil
	}
	if hadCancelled {
		return "cancelled", nil
	}
	return "noop", nil
}

func (apiServer *HelixAPIServer) cancelWaitingInteraction(ctx context.Context, session *types.Session, waiting *types.Interaction) (string, error) {
	apiServer.contextMappingsMutex.Lock()
	current, err := apiServer.Store.GetInteraction(ctx, waiting.ID)
	if err != nil {
		apiServer.contextMappingsMutex.Unlock()
		return "", fmt.Errorf("reload waiting interaction for cancel: %w", err)
	}
	if current.State != types.InteractionStateWaiting {
		apiServer.contextMappingsMutex.Unlock()
		return "noop", nil
	}

	requestID := current.ExternalAgentRequestID
	requestRecoveredFromMemory := false
	if requestID == "" {
		for candidate, interactionID := range apiServer.requestToInteractionMapping {
			if interactionID == current.ID {
				requestID = candidate
				requestRecoveredFromMemory = true
				break
			}
		}
	}
	if requestID == "" {
		// Recovery and pickup use the interaction ID as their deterministic request
		// ID. Persist that candidate before cancellation. If the command truly never
		// reached Zed, the runtime returns noop; if it is queued inside Zed, ordering
		// cancellation after the active request allows it to be stopped as it starts.
		requestID = current.ID
		bound, bindErr := apiServer.Store.BindInteractionExternalAgentRequest(ctx, current.ID, current.GenerationID, requestID)
		if bindErr != nil || !bound {
			apiServer.contextMappingsMutex.Unlock()
			if bindErr != nil {
				return "", fmt.Errorf("persist cancellation request mapping: %w", bindErr)
			}
			return "noop", nil
		}
		current.ExternalAgentRequestID = requestID
	}
	if requestRecoveredFromMemory {
		// A live process created before the durable dispatch fields were deployed
		// can still know the request ID through its routing cache. Absence of the
		// new timestamp is ambiguous in that case, so conservatively record the
		// turn as dispatched and require an agent acknowledgement.
		updated, markErr := apiServer.Store.MarkInteractionExternalAgentDispatched(ctx, current.ID, current.GenerationID, requestID)
		if markErr != nil || !updated {
			apiServer.contextMappingsMutex.Unlock()
			if markErr != nil {
				return "", fmt.Errorf("persist recovered external-agent dispatch: %w", markErr)
			}
			return "noop", nil
		}
		now := time.Now()
		current.ExternalAgentRequestID = requestID
		current.ExternalAgentDispatchedAt = &now
	}
	if requestID != "" {
		if session.Metadata.ZedThreadID == "" {
			apiServer.requestToSessionMapping[requestID] = session.ID
		}
		apiServer.requestToInteractionMapping[requestID] = current.ID
	}

	if requestID != "" && apiServer.externalAgentWSManager.cancelQueuedChatMessage(session.ID, requestID) {
		status, cancelErr := apiServer.interruptWaitingInteraction(ctx, session, current)
		apiServer.contextMappingsMutex.Unlock()
		return status, cancelErr
	}
	requested, err := apiServer.Store.RequestInteractionCancellationIfWaiting(ctx, current.ID, current.GenerationID)
	apiServer.contextMappingsMutex.Unlock()
	if err != nil {
		return "", fmt.Errorf("persist cancellation intent: %w", err)
	}
	if !requested {
		return "noop", nil
	}
	log.Info().
		Str("session_id", session.ID).
		Str("request_id", requestID).
		Msg("[INTERRUPT] Cancelling active turn before sending interrupt")

	status, err := apiServer.sendCancelToExternalAgent(session.ID, requestID, 3*time.Second)
	if err != nil {
		log.Warn().Err(err).
			Str("session_id", session.ID).
			Str("interaction_id", current.ID).
			Str("request_id", requestID).
			Msg("[INTERRUPT] Cancellation is durable but not yet acknowledged")
		go apiServer.retryPendingExternalAgentCancellation(session.ID, current.ID, requestID)
		return "pending", nil
	}

	return status, nil
}

func (apiServer *HelixAPIServer) lockCancelTurn(sessionID string) func() {
	muIface, _ := apiServer.cancelTurnMutexes.LoadOrStore(sessionID, &sync.Mutex{})
	mu := muIface.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (apiServer *HelixAPIServer) interruptWaitingInteraction(ctx context.Context, session *types.Session, interaction *types.Interaction) (string, error) {
	interrupted, err := apiServer.Store.MarkInteractionInterruptedIfWaiting(ctx, interaction.ID, interaction.GenerationID)
	if err != nil {
		return "", fmt.Errorf("interrupt queued interaction: %w", err)
	}
	if !interrupted {
		return "noop", nil
	}
	current, err := apiServer.Store.GetInteraction(ctx, interaction.ID)
	if err != nil {
		return "", fmt.Errorf("reload interrupted interaction: %w", err)
	}
	if err := apiServer.publishInteractionUpdateToFrontend(session.ID, session.Owner, current); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Str("interaction_id", current.ID).
			Msg("Failed to publish queued turn cancellation")
	}
	log.Info().Str("session_id", session.ID).Str("interaction_id", current.ID).
		Msg("[INTERRUPT] Cancelled queued turn before external-agent dispatch")
	return "cancelled", nil
}

// @Summary List the prompt delivery queue
// @Description Get durable prompt delivery state for the current user
// @Tags PromptQueue
// @Accept json
// @Produce json
// @Param spec_task_id query string false "Spec Task ID (required unless session_id is given)"
// @Param session_id query string false "Session ID for session-scoped queues (required unless spec_task_id is given)"
// @Param project_id query string false "Project ID (optional filter)"
// @Param session_id query string false "Session ID (optional filter)"
// @Param since query int false "Only entries after this timestamp (Unix milliseconds)"
// @Param limit query int false "Max entries to return (default 100)"
// @Success 200 {object} types.PromptHistoryListResponse
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security ApiKeyAuth
// @Router /api/v1/prompt-history [get]
func (apiServer *HelixAPIServer) listPromptHistory(_ http.ResponseWriter, req *http.Request) (*types.PromptHistoryListResponse, *system.HTTPError) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	// Parse query parameters. A queue is scoped either to a spec task
	// (spec-task page) or to a session (org-chat / bot session with no spec task).
	query := req.URL.Query()
	specTaskID := query.Get("spec_task_id")
	sessionID := query.Get("session_id")
	if specTaskID == "" && sessionID == "" {
		return nil, system.NewHTTPError400("spec_task_id or session_id is required")
	}

	if _, httpErr := apiServer.authorizeUserToPromptQueue(ctx, user, specTaskID, sessionID, types.ActionGet); httpErr != nil {
		return nil, httpErr
	}

	listReq := &types.PromptHistoryListRequest{
		SpecTaskID: specTaskID,
		ProjectID:  query.Get("project_id"),
		SessionID:  sessionID,
	}

	// Parse since (Unix ms)
	if sinceStr := query.Get("since"); sinceStr != "" {
		since, err := strconv.ParseInt(sinceStr, 10, 64)
		if err == nil {
			listReq.Since = since
		}
	}

	// Parse limit
	if limitStr := query.Get("limit"); limitStr != "" {
		limit, err := strconv.Atoi(limitStr)
		if err == nil {
			listReq.Limit = limit
		}
	}

	response, err := apiServer.Store.ListPromptHistory(ctx, listReq)
	if err != nil {
		log.Error().Err(err).
			Str("user_id", user.ID).
			Str("spec_task_id", specTaskID).
			Msg("Failed to list prompt history")
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to list prompt history: %v", err))
	}

	// Process pending prompts in the background on EVERY list call (the frontend
	// polls every 2s while there are pending messages) to catch prompts synced
	// but not yet processed. Nudge the matching poller for the queue's scope.
	if specTaskID != "" {
		go apiServer.processPendingPromptsForIdleSessions(context.Background(), specTaskID)
	} else {
		go apiServer.processPendingPromptsForSession(context.Background(), sessionID)
	}

	return response, nil
}

// @Summary Remove a prompt from the delivery queue
// @Description Soft-deletes a prompt delivery entry so it is removed from the queue and no longer synced to clients
// @Tags PromptQueue
// @Produce json
// @Param id path string true "Prompt ID"
// @Success 200 {object} map[string]bool
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security ApiKeyAuth
// @Router /api/v1/prompt-history/{id} [delete]
func (apiServer *HelixAPIServer) deletePromptHistoryEntry(_ http.ResponseWriter, req *http.Request) (map[string]bool, *system.HTTPError) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}

	promptID := mux.Vars(req)["id"]
	if promptID == "" {
		return nil, system.NewHTTPError400("prompt id is required")
	}

	prompt, err := apiServer.Store.GetPromptHistoryEntry(ctx, promptID)
	if err != nil {
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to get prompt: %v", err))
	}
	if prompt == nil {
		return nil, system.NewHTTPError404("prompt not found")
	}
	// The row's own queue, not just its author: lanes share one owner.
	if _, httpErr := apiServer.authorizeUserToPromptQueue(ctx, user, prompt.SpecTaskID, prompt.SessionID, types.ActionUpdate); httpErr != nil {
		return nil, httpErr
	}
	if prompt.UserID != user.ID {
		return nil, system.NewHTTPError403("you don't have permission to delete this prompt")
	}

	if err := apiServer.Store.DeletePromptHistoryEntry(ctx, promptID); err != nil {
		log.Error().Err(err).Str("prompt_id", promptID).Msg("Failed to delete prompt history entry")
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to delete prompt: %v", err))
	}

	log.Info().Str("prompt_id", promptID).Str("user_id", user.ID).Msg("Deleted prompt history entry")
	return map[string]bool{"deleted": true}, nil
}

// @Summary Unified search across Helix entities
// @Description Search across projects, tasks, sessions, and code
// @Tags Search
// @Accept json
// @Produce json
// @Param q query string true "Search query"
// @Param types query []string false "Entity types to search: projects, tasks, sessions, code"
// @Param limit query int false "Max results per type (default 10)"
// @Param org_id query string false "Filter by organization ID"
// @Success 200 {object} types.UnifiedSearchResponse
// @Failure 400 {object} system.HTTPError
// @Failure 401 {object} system.HTTPError
// @Failure 500 {object} system.HTTPError
// @Security ApiKeyAuth
// @Router /api/v1/search [get]
func (apiServer *HelixAPIServer) unifiedSearch(_ http.ResponseWriter, req *http.Request) (*types.UnifiedSearchResponse, *system.HTTPError) {
	ctx := req.Context()
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("user not found")
	}
	// The search spans everything its owner has, across organizations and
	// projects; an org-, project- or session-scoped key would read past its
	// scope.
	if isScopedAPIKeyCaller(user) {
		return nil, system.NewHTTPError403("search is not available to scoped API keys")
	}

	query := req.URL.Query()
	searchQuery := query.Get("q")
	if searchQuery == "" {
		return nil, system.NewHTTPError400("search query 'q' is required")
	}

	searchReq := &types.UnifiedSearchRequest{
		Query: searchQuery,
		Types: query["types"],
		OrgID: query.Get("org_id"),
	}

	// Parse limit
	limit := 10
	if limitStr := query.Get("limit"); limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
			limit = l
			searchReq.Limit = l
		}
	}

	// Check if code search is requested
	searchCode := false
	if len(searchReq.Types) == 0 {
		// Default includes code
		searchCode = true
	} else {
		for _, t := range searchReq.Types {
			if t == "code" {
				searchCode = true
				break
			}
		}
	}

	response, err := apiServer.Store.UnifiedSearch(ctx, user.ID, searchReq)
	if err != nil {
		log.Error().Err(err).
			Str("user_id", user.ID).
			Str("query", searchQuery).
			Msg("Failed to perform unified search")
		return nil, system.NewHTTPError500(fmt.Sprintf("failed to search: %v", err))
	}

	// Add Kodit code search results if requested and service is available
	if searchCode && apiServer.koditService != nil && apiServer.koditService.IsEnabled() {
		codeResults := apiServer.searchCodeAcrossRepositories(ctx, user, searchQuery, limit)
		response.Results = append(response.Results, codeResults...)
		response.Total = len(response.Results)
	}

	return response, nil
}

// searchCodeAcrossRepositories searches code snippets across the Kodit-enabled
// repositories the user owns and may still read through the REST API (owning
// a repository of an organization the user has left is not enough), so the
// search never reaches further than the repository endpoints would.
func (apiServer *HelixAPIServer) searchCodeAcrossRepositories(ctx context.Context, user *types.User, query string, limit int) []types.UnifiedSearchResult {
	results := make([]types.UnifiedSearchResult, 0)

	repos, err := apiServer.Store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{
		OwnerID: user.ID,
	})
	if err != nil {
		log.Error().Err(err).Str("user_id", user.ID).Msg("Failed to list repositories for code search")
		return results
	}

	// Search each Kodit-enabled repository
	for _, repo := range repos {
		if !repo.KoditIndexing {
			continue
		}
		if apiServer.authorizeUserToRepository(ctx, user, repo, types.ActionGet) != nil {
			continue
		}

		// Get kodit_repo_id from metadata
		koditRepoID := extractKoditRepoID(repo.Metadata)
		if koditRepoID == 0 {
			continue
		}

		// Search snippets in this repository
		snippets, err := apiServer.koditService.SearchSnippets(ctx, koditRepoID, query, limit)
		if err != nil {
			log.Debug().Err(err).
				Str("repo_id", repo.ID).
				Int64("kodit_repo_id", koditRepoID).
				Msg("Failed to search snippets in repository")
			continue
		}

		// Convert snippets to unified search results
		for _, snippet := range snippets {
			results = append(results, types.UnifiedSearchResult{
				Type:        "code",
				ID:          strconv.FormatInt(snippet.ID(), 10),
				Title:       truncateString(snippet.Content(), 60),
				Description: truncateString(snippet.Content(), 150),
				URL:         "/repositories/" + repo.ID,
				Icon:        "code",
				Metadata: map[string]string{
					"repoId":   repo.ID,
					"repoName": repo.Name,
					"language": snippet.Language(),
				},
			})
		}

		// Limit total code results
		if len(results) >= limit {
			results = results[:limit]
			break
		}
	}

	return results
}
