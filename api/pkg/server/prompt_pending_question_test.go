package server

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/helixml/helix/api/pkg/store/memorystore"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// blockOnQuestion puts a pending question on the session's running turn.
func blockOnQuestion(t *testing.T, mem *memorystore.MemoryStore, sessionID string) *types.Interaction {
	t.Helper()
	ctx := context.Background()
	session, err := mem.GetSession(ctx, sessionID)
	require.NoError(t, err)
	running, err := mem.CreateInteraction(ctx, &types.Interaction{
		ID:            "int_asking_" + randSuffix(),
		SessionID:     sessionID,
		GenerationID:  session.GenerationID,
		State:         types.InteractionStateWaiting,
		PromptMessage: "do the task",
		Created:       time.Now().Add(-time.Minute),
		Updated:       time.Now(),
	})
	require.NoError(t, err)
	_, changed, err := mem.SetInteractionPendingQuestion(ctx, running.ID, running.GenerationID, &types.PendingQuestion{
		RequestID:     "elicitation:thread_steer:q1",
		ThreadID:      "thread_steer",
		TurnRequestID: running.ID,
		Source:        "elicitation",
		Questions:     []types.UserQuestion{{ID: "question_0", Question: "Which path?"}},
		AskedAt:       time.Now(),
	})
	require.NoError(t, err)
	require.True(t, changed)
	return running
}

func enqueueChatPrompt(t *testing.T, srv *HelixAPIServer, sessionID string, steer bool, provenance types.TurnProvenance) string {
	t.Helper()
	ctx := context.Background()
	session, err := srv.Store.GetSession(ctx, sessionID)
	require.NoError(t, err)
	entry := &types.PromptHistoryEntry{
		ID:         system.GeneratePromptHistoryID(),
		UserID:     session.Owner,
		SessionID:  sessionID,
		Content:    "here is my reply in the chat",
		Status:     "pending",
		Steer:      steer,
		Provenance: provenance,
	}
	require.NoError(t, srv.Store.CreatePromptHistoryEntry(ctx, entry))
	srv.processPendingPromptsForSession(ctx, sessionID)
	return entry.ID
}

func nextCommand(t *testing.T, conn *ExternalAgentWSConnection) types.ExternalAgentCommand {
	t.Helper()
	select {
	case cmd := <-conn.SendChan:
		return cmd
	case <-time.After(2 * time.Second):
		t.Fatal("no command was sent to the agent")
		return types.ExternalAgentCommand{}
	}
}

// A chat message sent while the agent waits on a question cancels the
// question in the agent (credited to the sender) before the message goes in,
// so the agent is unblocked and receives the message.
func TestChatSteerCancelsPendingQuestionBeforeDelivery(t *testing.T) {
	srv, mem, conn, sessionID := steerTestSession(t, false)
	running := blockOnQuestion(t, mem, sessionID)
	sender := types.TurnProvenance{Origin: types.TurnOriginUser, UserID: "usr_steer"}

	promptID := enqueueChatPrompt(t, srv, sessionID, true, sender)

	cancel := nextCommand(t, conn)
	require.Equal(t, "cancel_question", cancel.Type)
	require.Equal(t, "elicitation:thread_steer:q1", cancel.Data["request_id"])
	steer := nextCommand(t, conn)
	require.Equal(t, "chat_message", steer.Type)
	require.Equal(t, true, steer.Data["steer"])
	require.True(t, steerInteraction(t, mem, promptID).Steered)

	updated, err := mem.GetInteraction(context.Background(), running.ID)
	require.NoError(t, err)
	submission := updated.SubmissionFor("elicitation:thread_steer:q1")
	require.NotNil(t, submission, "the cancel must be recorded so the agent's echo is credited to the sender")
	require.Equal(t, "cancelled", submission.Outcome)
	require.Equal(t, sender, submission.By)
}

// A queued (non-steer) message waits for the turn to end, which never happens
// while the agent is blocked on a question; the question is cancelled so the
// turn can end and the message follows.
func TestChatQueuedMessageCancelsPendingQuestion(t *testing.T) {
	srv, mem, conn, sessionID := steerTestSession(t, false)
	blockOnQuestion(t, mem, sessionID)

	enqueueChatPrompt(t, srv, sessionID, false, types.TurnProvenance{Origin: types.TurnOriginUser, UserID: "usr_steer"})

	cancel := nextCommand(t, conn)
	require.Equal(t, "cancel_question", cancel.Type)
	select {
	case cmd := <-conn.SendChan:
		t.Fatalf("a queued message must wait for the turn to end, got %q", cmd.Type)
	case <-time.After(200 * time.Millisecond):
	}
}

// Helix's own system turns (CI status, PR outcomes) are not a reply to the
// question and must not cancel it.
func TestSystemPromptDoesNotCancelPendingQuestion(t *testing.T) {
	srv, mem, conn, sessionID := steerTestSession(t, false)
	running := blockOnQuestion(t, mem, sessionID)

	enqueueChatPrompt(t, srv, sessionID, true, testHarnessTurn)

	cmd := nextCommand(t, conn)
	require.Equal(t, "chat_message", cmd.Type)
	updated, err := mem.GetInteraction(context.Background(), running.ID)
	require.NoError(t, err)
	require.Nil(t, updated.SubmissionFor("elicitation:thread_steer:q1"))
}
