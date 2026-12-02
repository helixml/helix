package server

import (
	"context"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
)

// PromptHistoryHandlersSuite tests processPendingPromptsForIdleSessions and related helpers.
type PromptHistoryHandlersSuite struct {
	suite.Suite
	ctrl   *gomock.Controller
	store  *store.MockStore
	server *HelixAPIServer
}

func TestPromptHistoryHandlersSuite(t *testing.T) {
	suite.Run(t, new(PromptHistoryHandlersSuite))
}

func (s *PromptHistoryHandlersSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)

	s.server = &HelixAPIServer{
		Cfg: &config.ServerConfig{
			WebServer: config.WebServer{
				URL:         "http://localhost:0",
				Host:        "localhost",
				Port:        0,
				RunnerToken: "test-runner-token",
			},
		},
		Store:  s.store,
		pubsub: pubsub.NewNoop(),
		Controller: &controller.Controller{
			Options: controller.Options{
				Store:  s.store,
				PubSub: pubsub.NewNoop(),
			},
		},
		externalAgentWSManager:      NewExternalAgentWSManager(),
		externalAgentRunnerManager:  NewExternalAgentRunnerManager(),
		contextMappings:             make(map[threadRouteKey]string),
		requestToSessionMapping:     make(map[string]string),
		requestToInteractionMapping: make(map[string]string),
		pendingCancelChannels:       make(map[string]chan string),
		externalAgentSessionMapping: make(map[string]string),
		sessionCommentTimeout:       make(map[string]*time.Timer),
		requestToCommenterMapping:   make(map[string]string),
		streamingContexts:           make(map[string]*streamingContext),
		streamingRateLimiter:        make(map[string]time.Time),
	}
}

func (s *PromptHistoryHandlersSuite) TearDownTest() {
	s.ctrl.Finish()
}

// TestProcessPendingPromptsForIdleSessions_IdleSession_QueueOnly verifies Bug 2 fix:
// When a session is idle and only queue-mode (interrupt=false) prompts are pending,
// processPendingPromptsForIdleSessions must dispatch via processPromptQueue
// (which calls GetNextPendingPrompt), NOT via processAnyPendingPrompt
// (which calls GetAnyPendingPrompt).
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForIdleSessions_IdleSession_QueueOnly() {
	sessionID := "ses_queue_only"

	// One pending queue-mode prompt for the session
	pendingEntry := &types.PromptHistoryEntry{
		ID:        "prompt-q1",
		SessionID: sessionID,
		Status:    "pending",
		Interrupt: false, // queue-mode
		Content:   "queue message",
	}

	// ListPromptHistoryBySpecTask returns the pending entry
	s.store.EXPECT().
		ListPromptHistoryBySpecTask(gomock.Any(), "task-123").
		Return([]*types.PromptHistoryEntry{pendingEntry}, nil)

	// GetSpecTask is called to determine the canonical planning session (fix #10b)
	s.store.EXPECT().
		GetSpecTask(gomock.Any(), "task-123").
		Return(&types.SpecTask{ID: "task-123", PlanningSessionID: sessionID}, nil)

	// The session-scoped processor re-lists the session's prompts to decide
	// interrupt vs queue.
	s.store.EXPECT().
		ListPromptHistoryBySession(gomock.Any(), sessionID).
		Return([]*types.PromptHistoryEntry{pendingEntry}, nil).AnyTimes()

	// GetSession for the session (used to load session + check interactions)
	session := &types.Session{
		ID:           sessionID,
		Owner:        "user-1",
		GenerationID: 0,
	}
	// GetSession + ListInteractions called by both processPendingPromptsForSession
	// (to check if session is idle) AND processPromptQueue (to check if session is busy)
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).Return(session, nil).AnyTimes()
	s.store.EXPECT().
		ListInteractions(gomock.Any(), gomock.Any()).
		Return([]*types.Interaction{}, int64(0), nil).AnyTimes()

	// processPromptQueue calls GetNextPendingPrompt — return nil to stop further processing
	s.store.EXPECT().
		GetNextPendingPrompt(gomock.Any(), sessionID).
		Return(nil, nil)

	// GetAnyPendingPrompt must NOT be called (gomock enforces this: any unexpected call fails)

	s.server.processPendingPromptsForIdleSessions(context.Background(), "task-123")
}

// TestProcessPendingPromptsForIdleSessions_IdleSession_InterruptOnly verifies that
// interrupt-mode messages are dispatched via processInterruptPrompt when idle.
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForIdleSessions_IdleSession_InterruptOnly() {
	sessionID := "ses_interrupt_only"

	pendingEntry := &types.PromptHistoryEntry{
		ID:        "prompt-i1",
		SessionID: sessionID,
		Status:    "pending",
		Interrupt: true, // interrupt-mode
		Content:   "interrupt message",
	}

	s.store.EXPECT().
		ListPromptHistoryBySpecTask(gomock.Any(), "task-456").
		Return([]*types.PromptHistoryEntry{pendingEntry}, nil)

	// GetSpecTask is called to determine the canonical planning session (fix #10b)
	s.store.EXPECT().
		GetSpecTask(gomock.Any(), "task-456").
		Return(&types.SpecTask{ID: "task-456", PlanningSessionID: sessionID}, nil)

	s.store.EXPECT().
		ListPromptHistoryBySession(gomock.Any(), sessionID).
		Return([]*types.PromptHistoryEntry{pendingEntry}, nil)

	session := &types.Session{
		ID:           sessionID,
		Owner:        "user-1",
		GenerationID: 0,
	}
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).Return(session, nil)

	// ListInteractions returns empty → session is idle
	s.store.EXPECT().
		ListInteractions(gomock.Any(), gomock.Any()).
		Return([]*types.Interaction{}, int64(0), nil)

	// processInterruptPrompt calls GetNextInterruptPrompt — return nil to stop
	s.store.EXPECT().
		GetNextInterruptPrompt(gomock.Any(), sessionID).
		Return(nil, nil)

	s.server.processPendingPromptsForIdleSessions(context.Background(), "task-456")
}

// TestProcessPendingPromptsForIdleSessions_BusySession_QueueOnly verifies that
// queue-mode messages are NOT dispatched when the session is busy (has a Waiting interaction).
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForIdleSessions_BusySession_QueueOnly() {
	sessionID := "ses_busy_queue"

	pendingEntry := &types.PromptHistoryEntry{
		ID:        "prompt-bq1",
		SessionID: sessionID,
		Status:    "pending",
		Interrupt: false,
		Content:   "queued while busy",
	}

	s.store.EXPECT().
		ListPromptHistoryBySpecTask(gomock.Any(), "task-789").
		Return([]*types.PromptHistoryEntry{pendingEntry}, nil)

	// GetSpecTask is called to determine the canonical planning session (fix #10b)
	s.store.EXPECT().
		GetSpecTask(gomock.Any(), "task-789").
		Return(&types.SpecTask{ID: "task-789", PlanningSessionID: sessionID}, nil)

	s.store.EXPECT().
		ListPromptHistoryBySession(gomock.Any(), sessionID).
		Return([]*types.PromptHistoryEntry{pendingEntry}, nil)

	session := &types.Session{
		ID:           sessionID,
		Owner:        "user-1",
		GenerationID: 0,
	}
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).Return(session, nil)

	// ListInteractions returns a Waiting interaction → session is busy
	waitingInteraction := &types.Interaction{
		ID:        "int-busy",
		SessionID: sessionID,
		State:     types.InteractionStateWaiting,
	}
	s.store.EXPECT().
		ListInteractions(gomock.Any(), gomock.Any()).
		Return([]*types.Interaction{waitingInteraction}, int64(1), nil)

	// Neither GetNextPendingPrompt nor GetAnyPendingPrompt should be called
	// (gomock enforces this automatically — any unexpected call fails the test)

	s.server.processPendingPromptsForIdleSessions(context.Background(), "task-789")
}

// TestPersistQueuedPrompt_CreatesRowWithFields verifies the enqueue primitive
// writes a pending row keyed on the session with the right interrupt / notify /
// spec-task / owner fields, and returns the generated prompt id.
func (s *PromptHistoryHandlersSuite) TestPersistQueuedPrompt_CreatesRowWithFields() {
	sessionID := "ses_enq"
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).
		Return(&types.Session{ID: sessionID, Owner: "user-9", ProjectID: "prj_1"}, nil)

	var captured *types.PromptHistoryEntry
	s.store.EXPECT().
		CreatePromptHistoryEntry(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, e *types.PromptHistoryEntry) error {
			captured = e
			return nil
		})

	promptID, err := s.server.persistQueuedPrompt(context.Background(), sessionID, "hello agent", types.PromptDeliveryInterrupt, "commenter-1", "spt_1", testHarnessTurn)
	s.Require().NoError(err)
	s.Require().NotEmpty(promptID)
	s.Require().NotNil(captured)
	s.Equal(promptID, captured.ID)
	s.Equal(sessionID, captured.SessionID)
	s.Equal("user-9", captured.UserID)
	s.Equal("spt_1", captured.SpecTaskID)
	s.Equal("commenter-1", captured.NotifyUserID)
	s.True(captured.Interrupt)
	s.Equal("pending", captured.Status)
}

// TestPersistQueuedPrompt_RequiresSession verifies the enqueue primitive rejects
// an empty session id rather than silently dropping the message.
func (s *PromptHistoryHandlersSuite) TestPersistQueuedPrompt_RequiresSession() {
	_, err := s.server.persistQueuedPrompt(context.Background(), "", "msg", types.PromptDeliveryQueue, "", "", testHarnessTurn)
	s.Require().Error(err)
}

// TestProcessPendingPromptsForSession_BusyInterrupt_ThreadNotEstablished_Defers
// verifies the thread-establishment boot barrier: an interrupt for a busy
// session whose Zed thread does not yet exist is deferred (no dispatch), so it
// can't fork a divorced thread.
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForSession_BusyInterrupt_ThreadNotEstablished_Defers() {
	sessionID := "ses_boot_interrupt"
	entry := &types.PromptHistoryEntry{ID: "p1", SessionID: sessionID, Status: "pending", Interrupt: true}
	s.store.EXPECT().ListPromptHistoryBySession(gomock.Any(), sessionID).
		Return([]*types.PromptHistoryEntry{entry}, nil)
	// Session busy (waiting), no ZedThreadID → boot barrier defers.
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).
		Return(&types.Session{ID: sessionID}, nil)
	s.store.EXPECT().ListInteractions(gomock.Any(), gomock.Any()).
		Return([]*types.Interaction{{ID: "int1", State: types.InteractionStateWaiting}}, int64(1), nil)
	// GetNextInterruptPrompt must NOT be called (deferred). gomock enforces.
	s.server.processPendingPromptsForSession(context.Background(), sessionID)
}

// TestProcessPendingPromptsForSession_BusyInterrupt_ThreadEstablished_Interrupts
// verifies that once the thread exists, a busy-session interrupt is dispatched
// via processInterruptPrompt (cancel-then-send).
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForSession_BusyInterrupt_ThreadEstablished_Interrupts() {
	sessionID := "ses_est_interrupt"
	entry := &types.PromptHistoryEntry{ID: "p1", SessionID: sessionID, Status: "pending", Interrupt: true}
	s.store.EXPECT().ListPromptHistoryBySession(gomock.Any(), sessionID).
		Return([]*types.PromptHistoryEntry{entry}, nil)
	session := &types.Session{ID: sessionID}
	session.Metadata.ZedThreadID = "thread-abc" // established
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).Return(session, nil).AnyTimes()
	s.store.EXPECT().ListInteractions(gomock.Any(), gomock.Any()).
		Return([]*types.Interaction{{ID: "int1", State: types.InteractionStateWaiting}}, int64(1), nil)
	// Busy + established → processInterruptPrompt runs; GetNextInterruptPrompt
	// returning nil stops it cleanly. Its being CALLED proves we didn't defer.
	s.store.EXPECT().GetNextInterruptPrompt(gomock.Any(), sessionID).Return(nil, nil)
	s.server.processPendingPromptsForSession(context.Background(), sessionID)
}

func (s *PromptHistoryHandlersSuite) TestIsOrphanedWaitingInteraction_StoppedSandboxReapsImmediately() {
	now := time.Now()
	session := &types.Session{ID: "ses_stopped"}
	session.Metadata.ExternalAgentStatus = "stopped"
	latest := &types.Interaction{
		ID:      "int_recent",
		State:   types.InteractionStateWaiting,
		Updated: now.Add(-time.Second),
	}

	s.True(isOrphanedWaitingInteraction(session, latest, false, now),
		"an explicitly stopped sandbox cannot finish its waiting turn and should be reaped immediately, including during first-thread creation")
}

func (s *PromptHistoryHandlersSuite) TestIsOrphanedWaitingInteraction_TerminatedIdleReapsImmediately() {
	now := time.Now()
	session := &types.Session{ID: "ses_idle_reaped"}
	session.Metadata.ZedThreadID = "thread-established"
	session.Metadata.ExternalAgentStatus = "terminated_idle"
	latest := &types.Interaction{
		ID:      "int_recent",
		State:   types.InteractionStateWaiting,
		Updated: now.Add(-time.Second),
	}

	s.True(isOrphanedWaitingInteraction(session, latest, false, now))
}

func (s *PromptHistoryHandlersSuite) TestIsOrphanedWaitingInteraction_AmbiguousDisconnectKeepsGracePeriod() {
	now := time.Now()
	session := &types.Session{ID: "ses_disconnected"}
	session.Metadata.ZedThreadID = "thread-established"
	session.Metadata.ExternalAgentStatus = "running"
	latest := &types.Interaction{
		ID:      "int_recent",
		State:   types.InteractionStateWaiting,
		Updated: now.Add(-time.Second),
	}

	s.False(isOrphanedWaitingInteraction(session, latest, false, now),
		"a transient disconnect from a nominally running sandbox must retain the stale-turn grace period")
}

func (s *PromptHistoryHandlersSuite) TestIsOrphanedWaitingInteraction_LiveWSNeverReapsStoppedStatus() {
	now := time.Now()
	session := &types.Session{ID: "ses_live"}
	session.Metadata.ZedThreadID = "thread-established"
	session.Metadata.ExternalAgentStatus = "stopped"
	latest := &types.Interaction{
		ID:      "int_old",
		State:   types.InteractionStateWaiting,
		Updated: now.Add(-time.Hour),
	}

	s.False(isOrphanedWaitingInteraction(session, latest, true, now),
		"a live websocket remains authoritative over stale lifecycle metadata")
}

// TestMarkCanonicalSessionStartingForSync_NoWS_MarksStarting verifies that
// when a chat is sent to a session whose desktop has no live WebSocket,
// syncPromptHistory's helper flips external_agent_status to "starting"
// synchronously before the wake goroutine fires — so the frontend's first
// refetch returns a row that agrees with the optimistic cache write.
// Spec: design/tasks/002047_yet-again-sending-a/.
func (s *PromptHistoryHandlersSuite) TestMarkCanonicalSessionStartingForSync_NoWS_MarksStarting() {
	sessionID := "ses_no_ws"
	specTaskID := "spt_idle"

	s.store.EXPECT().
		GetSpecTask(gomock.Any(), specTaskID).
		Return(&types.SpecTask{ID: specTaskID, PlanningSessionID: sessionID}, nil)

	// No WS registered for this session — manager returns (nil, false).
	// MarkSessionStartingIfIdle must then be called and return true (row was idle).
	s.store.EXPECT().
		MarkSessionStartingIfIdle(gomock.Any(), sessionID).
		Return(true, nil).Times(1)

	s.server.markCanonicalSessionStartingForSync(context.Background(), specTaskID)
}

// TestMarkCanonicalSessionStartingForSync_LiveWS_SkipsMark verifies that
// when a WS is already live the helper does not touch the row — the
// existing socket will deliver the prompt without any boot.
func (s *PromptHistoryHandlersSuite) TestMarkCanonicalSessionStartingForSync_LiveWS_SkipsMark() {
	sessionID := "ses_live_ws"
	specTaskID := "spt_live"

	s.store.EXPECT().
		GetSpecTask(gomock.Any(), specTaskID).
		Return(&types.SpecTask{ID: specTaskID, PlanningSessionID: sessionID}, nil)

	// Register a live WS for the session. Pass a non-nil placeholder
	// connection so the registration sticks.
	s.server.externalAgentWSManager.registerConnection(sessionID, &ExternalAgentWSConnection{})

	// MarkSessionStartingIfIdle must NOT be called — gomock enforces.
	s.server.markCanonicalSessionStartingForSync(context.Background(), specTaskID)
}

// TestMarkCanonicalSessionStartingForSync_NoPlanningSession_NoOp verifies that
// the helper bails cleanly when the spec task has no planning session yet
// (typical right after creation, before the planning session is wired up).
func (s *PromptHistoryHandlersSuite) TestMarkCanonicalSessionStartingForSync_NoPlanningSession_NoOp() {
	specTaskID := "spt_no_planning"

	s.store.EXPECT().
		GetSpecTask(gomock.Any(), specTaskID).
		Return(&types.SpecTask{ID: specTaskID, PlanningSessionID: ""}, nil)

	// MarkSessionStartingIfIdle must NOT be called.
	s.server.markCanonicalSessionStartingForSync(context.Background(), specTaskID)
}

// TestMarkCanonicalSessionStartingForSync_AlreadyStarting_NoUpdate verifies that
// the helper still calls MarkSessionStartingIfIdle (which is a no-op at the
// DB level because of its WHERE guard) and logs the no-update outcome.
func (s *PromptHistoryHandlersSuite) TestMarkCanonicalSessionStartingForSync_AlreadyStarting_NoUpdate() {
	sessionID := "ses_already_starting"
	specTaskID := "spt_already"

	s.store.EXPECT().
		GetSpecTask(gomock.Any(), specTaskID).
		Return(&types.SpecTask{ID: specTaskID, PlanningSessionID: sessionID}, nil)

	// Helper falls into the no-update branch when the WHERE guard skipped
	// the row.
	s.store.EXPECT().
		MarkSessionStartingIfIdle(gomock.Any(), sessionID).
		Return(false, nil).Times(1)

	s.server.markCanonicalSessionStartingForSync(context.Background(), specTaskID)
}

func (s *PromptHistoryHandlersSuite) expectBusySteerSession(sessionID string, steeringSupported bool) {
	entry := &types.PromptHistoryEntry{ID: "p-steer", SessionID: sessionID, Status: "pending", Steer: true}
	s.store.EXPECT().ListPromptHistoryBySession(gomock.Any(), sessionID).
		Return([]*types.PromptHistoryEntry{entry}, nil)
	session := &types.Session{ID: sessionID}
	session.Metadata.ZedThreadID = "thread-steer"
	session.Metadata.AgentSteeringSupported = steeringSupported
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).Return(session, nil).AnyTimes()
	s.store.EXPECT().ListInteractions(gomock.Any(), gomock.Any()).
		Return([]*types.Interaction{{ID: "int1", State: types.InteractionStateWaiting, Updated: time.Now()}}, int64(1), nil)
}

// A steer for a busy session whose agent can steer is delivered into the
// running turn: processSteerPrompt claims it. Nothing is cancelled.
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForSession_BusySteer_Supported_DeliversMidTurn() {
	sessionID := "ses_steer_ok"
	s.expectBusySteerSession(sessionID, true)
	s.server.externalAgentWSManager.registerConnection(sessionID, &ExternalAgentWSConnection{
		SessionID: sessionID,
		SendChan:  make(chan types.ExternalAgentCommand, 1),
	})
	s.store.EXPECT().GetNextSteerPrompt(gomock.Any(), sessionID).Return(nil, nil)
	s.server.processPendingPromptsForSession(context.Background(), sessionID)
}

// Without the agent's steering capability a steer waits for the turn to end,
// exactly like a queued prompt: GetNextSteerPrompt must not be called.
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForSession_BusySteer_Unsupported_WaitsForTurn() {
	sessionID := "ses_steer_unsupported"
	s.expectBusySteerSession(sessionID, false)
	s.server.externalAgentWSManager.registerConnection(sessionID, &ExternalAgentWSConnection{
		SessionID: sessionID,
		SendChan:  make(chan types.ExternalAgentCommand, 1),
	})
	s.server.processPendingPromptsForSession(context.Background(), sessionID)
}

// With no live agent connection there is no running turn to steer into.
func (s *PromptHistoryHandlersSuite) TestProcessPendingPromptsForSession_BusySteer_NoConnection_Waits() {
	sessionID := "ses_steer_nows"
	s.expectBusySteerSession(sessionID, true)
	s.server.processPendingPromptsForSession(context.Background(), sessionID)
}

func (s *PromptHistoryHandlersSuite) TestHandleAgentCapabilities_RecordsSteeringOnSession() {
	sessionID := "ses_caps"
	s.server.contextMappings[routeKey("agent-ses", "thread-caps")] = sessionID
	s.store.EXPECT().GetSession(gomock.Any(), sessionID).Return(&types.Session{ID: sessionID}, nil)
	var recorded types.SessionMetadata
	s.store.EXPECT().UpdateSessionMetadata(gomock.Any(), sessionID, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, metadata types.SessionMetadata) error {
			recorded = metadata
			return nil
		})

	// Becoming steerable re-runs the queue for the session.
	nudged := make(chan struct{})
	s.store.EXPECT().ListPromptHistoryBySession(gomock.Any(), sessionID).
		DoAndReturn(func(context.Context, string) ([]*types.PromptHistoryEntry, error) {
			close(nudged)
			return nil, nil
		})

	err := s.server.handleAgentCapabilities("agent-ses", &types.SyncMessage{Data: map[string]interface{}{
		"acp_thread_id":      "thread-caps",
		"steering_supported": true,
	}})
	s.Require().NoError(err)
	s.True(recorded.AgentSteeringSupported)
	select {
	case <-nudged:
	case <-time.After(2 * time.Second):
		s.Fail("the pending-prompt queue was not re-run")
	}
}
