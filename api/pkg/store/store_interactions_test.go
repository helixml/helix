package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sashabaranov/go-openai"
	"gorm.io/datatypes"
)

func (suite *PostgresStoreTestSuite) TestListInteractionsOrdersByCreationTime() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-order-test", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	old := &types.Interaction{
		ID: "int_activation_ffff", SessionID: session.ID, UserID: session.Owner,
		Created: time.Now().Add(-time.Hour), State: types.InteractionStateError,
	}
	newer := &types.Interaction{
		ID: "int_01newer", SessionID: session.ID, UserID: session.Owner,
		Created: time.Now(), State: types.InteractionStateComplete,
	}
	suite.Require().NoError(suite.db.CreateInteractions(ctx, old, newer))

	ascending, _, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{SessionID: session.ID})
	suite.Require().NoError(err)
	suite.Require().Len(ascending, 2)
	suite.Equal([]string{old.ID, newer.ID}, []string{ascending[0].ID, ascending[1].ID})

	descending, _, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID, PerPage: 1, Order: "created DESC, id DESC",
	})
	suite.Require().NoError(err)
	suite.Require().Len(descending, 1)
	suite.Equal(newer.ID, descending[0].ID)
}

func (suite *PostgresStoreTestSuite) TestCreateInteractionsPersistsLongHistory() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-long-history", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	const interactionCount = 2274
	interactions := make([]*types.Interaction, 0, interactionCount)
	for i := range interactionCount {
		interactions = append(interactions, &types.Interaction{
			ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner,
			Created: time.Now(), State: types.InteractionStateComplete,
			PromptMessage: fmt.Sprintf("prompt-%d", i), ResponseMessage: fmt.Sprintf("response-%d", i),
		})
	}

	suite.Require().NoError(suite.db.CreateInteractions(ctx, interactions...))
	count, _, err := suite.db.GetInteractionsSummary(ctx, session.ID, 0)
	suite.Require().NoError(err)
	suite.Equal(int64(interactionCount), count)
	for _, idx := range []int{0, 999, 1000, interactionCount - 1} {
		stored, err := suite.db.GetInteraction(ctx, interactions[idx].ID)
		suite.Require().NoError(err)
		suite.Equal(fmt.Sprintf("prompt-%d", idx), stored.PromptMessage)
		suite.Equal(fmt.Sprintf("response-%d", idx), stored.ResponseMessage)
		interactions[idx].ResponseMessage = fmt.Sprintf("updated-%d", idx)
	}

	suite.Require().NoError(suite.db.CreateInteractions(ctx, interactions...))
	for _, idx := range []int{0, 999, 1000, interactionCount - 1} {
		stored, err := suite.db.GetInteraction(ctx, interactions[idx].ID)
		suite.Require().NoError(err)
		suite.Equal(fmt.Sprintf("prompt-%d", idx), stored.PromptMessage)
		suite.Equal(fmt.Sprintf("updated-%d", idx), stored.ResponseMessage)
	}
}

func (suite *PostgresStoreTestSuite) TestCreateInteractionsRollsBackFailedLaterBatch() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-batch-rollback", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	threadID := "thread-" + system.GenerateUUID()
	entryID := "entry-" + system.GenerateUUID()
	const prompt = "duplicate external agent entry"
	seed, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner,
		ExternalAgentUserThreadID: threadID, ExternalAgentUserEntryID: entryID,
		PromptMessage: prompt, ResponseMessage: "original response",
	})
	suite.Require().NoError(err)

	interactions := make([]*types.Interaction, 0, 1001)
	for range 1000 {
		interactions = append(interactions, &types.Interaction{
			ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner,
		})
	}
	interactions = append(interactions, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner,
		ExternalAgentUserThreadID: threadID, ExternalAgentUserEntryID: entryID,
		PromptMessage: prompt,
	})

	err = suite.db.CreateInteractions(ctx, interactions...)
	suite.Require().Error(err)
	var pgErr *pgconn.PgError
	suite.Require().ErrorAs(err, &pgErr)
	suite.Equal("23505", pgErr.Code)
	suite.Equal(externalAgentUserEntryIndex, pgErr.ConstraintName)
	count, _, err := suite.db.GetInteractionsSummary(ctx, session.ID, 0)
	suite.Require().NoError(err)
	suite.Equal(int64(1), count)
	stored, err := suite.db.GetInteraction(ctx, seed.ID)
	suite.Require().NoError(err)
	suite.Equal("original response", stored.ResponseMessage)
}

func (suite *PostgresStoreTestSuite) TestRestoreInteractionCreatedFromScheduledMigration() {
	ctx := context.Background()
	base := time.Date(2026, 10, 30, 13, 0, 0, 0, time.UTC)
	sessionID := system.GenerateSessionID()
	otherSessionID := system.GenerateSessionID()
	for _, id := range []string{sessionID, otherSessionID} {
		_, err := suite.db.CreateSession(ctx, types.Session{
			ID: id, Owner: "user-migration", Created: base, Updated: base,
		})
		suite.Require().NoError(err)
	}
	suite.T().Cleanup(func() {
		suite.db.gdb.Exec("DELETE FROM interactions WHERE session_id IN ?", []string{sessionID, otherSessionID})
		_, _ = suite.db.DeleteSession(ctx, sessionID)
		_, _ = suite.db.DeleteSession(ctx, otherSessionID)
	})
	ids := []string{
		"int_activation_" + system.GenerateUUID(),
		"int_01waiting_" + system.GenerateUUID(),
		"int_null_scheduled_" + system.GenerateUUID(),
		"int_correct_created_" + system.GenerateUUID(),
	}
	interactions := []*types.Interaction{
		{
			ID: ids[0], SessionID: sessionID, UserID: "user-migration",
			Created: base.Add(2 * time.Hour), Scheduled: base, State: types.InteractionStateError,
		},
		{
			ID: ids[1], SessionID: sessionID, UserID: "user-migration",
			Created: base.Add(time.Hour), Scheduled: base.Add(time.Hour), State: types.InteractionStateWaiting,
		},
		{
			ID: ids[2], SessionID: otherSessionID, UserID: "user-migration",
			Created: base.Add(3 * time.Hour), State: types.InteractionStateComplete,
		},
		{
			ID: ids[3], SessionID: otherSessionID, UserID: "user-migration",
			Created: base, Scheduled: base.Add(time.Hour), State: types.InteractionStateComplete,
		},
	}
	suite.Require().NoError(suite.db.CreateInteractions(ctx, interactions...))
	suite.Require().NoError(suite.db.gdb.Model(&types.Interaction{}).
		Where("id = ?", ids[2]).UpdateColumn("scheduled", nil).Error)

	migration, err := fs.ReadFile("migrations/0012_restore_interaction_created_from_scheduled.up.sql")
	suite.Require().NoError(err)
	suite.Require().NoError(suite.db.gdb.WithContext(ctx).Exec(string(migration)).Error)
	suite.Require().NoError(suite.db.gdb.WithContext(ctx).Exec(string(migration)).Error)

	ascending, _, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{SessionID: sessionID})
	suite.Require().NoError(err)
	suite.Require().Len(ascending, 2)
	suite.Equal([]string{ids[0], ids[1]}, []string{ascending[0].ID, ascending[1].ID})
	suite.True(base.Equal(ascending[0].Created))

	latest, _, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: sessionID, PerPage: 1, Order: "created DESC, id DESC",
	})
	suite.Require().NoError(err)
	suite.Require().Len(latest, 1)
	suite.Equal(ids[1], latest[0].ID)
	suite.Equal(types.InteractionStateWaiting, latest[0].State)

	for _, expected := range interactions[2:] {
		got, err := suite.db.GetInteraction(ctx, expected.ID)
		suite.Require().NoError(err)
		suite.True(expected.Created.Equal(got.Created))
	}
}

func (suite *PostgresStoreTestSuite) TestRestoreInteractionCreatedFromScheduledMigrationWithoutTable() {
	migration, err := fs.ReadFile("migrations/0012_restore_interaction_created_from_scheduled.up.sql")
	suite.Require().NoError(err)

	schema := "migration_" + strings.ReplaceAll(system.GenerateUUID(), "-", "")
	tx := suite.db.gdb.Begin()
	suite.Require().NoError(tx.Error)
	defer tx.Rollback()
	suite.Require().NoError(tx.Exec("CREATE SCHEMA " + schema).Error)
	suite.Require().NoError(tx.Exec("SET LOCAL search_path TO " + schema).Error)
	suite.Require().NoError(tx.Exec(string(migration)).Error)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_InteractionQuestionLifecycle() {
	ctx := context.Background()
	userID := "user-question-test"
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: userID, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	question := &types.PendingQuestion{
		RequestID: "question-1", ThreadID: "thread-1", TurnRequestID: "turn-1", Source: "elicitation",
		Questions: []types.UserQuestion{{ID: "choice", Question: "Choose one"}},
	}

	updated, changed, err := suite.db.SetInteractionPendingQuestion(ctx, interaction.ID, 1, question)
	suite.Require().NoError(err)
	suite.True(changed)
	suite.Require().NotNil(updated.PendingQuestion)

	interaction.ResponseMessage = "still working"
	_, err = suite.db.UpdateInteraction(ctx, interaction)
	suite.Require().NoError(err)
	updated, err = suite.db.GetInteraction(ctx, interaction.ID)
	suite.Require().NoError(err)
	suite.Require().NotNil(updated.PendingQuestion)

	updated, changed, err = suite.db.ResolveInteractionPendingQuestion(
		ctx, interaction.ID, 1, question.RequestID, "answered", map[string]string{"choice": "A"},
		func(sub *types.QuestionSubmission) types.TurnProvenance {
			return sub.Answerer("question-1", "", "answered")
		},
	)
	suite.Require().NoError(err)
	suite.True(changed)
	suite.Nil(updated.PendingQuestion)
	suite.Require().Len(updated.QuestionHistory, 1)
	suite.Equal("A", updated.QuestionHistory[0].Answers["choice"])
	suite.Equal(types.TurnOriginExternalAgent, updated.QuestionHistory[0].AnsweredBy.Origin)

	updated, changed, err = suite.db.SetInteractionPendingQuestion(ctx, interaction.ID, 1, question)
	suite.Require().NoError(err)
	suite.False(changed)
	suite.Nil(updated.PendingQuestion)
	suite.Len(updated.QuestionHistory, 1)

	_, _, err = suite.db.SetInteractionPendingQuestion(ctx, "missing-interaction", 1, question)
	suite.ErrorIs(err, ErrNotFound)
	_, _, err = suite.db.ResolveInteractionPendingQuestion(ctx, "missing-interaction", 1, question.RequestID, "cancelled", nil, func(sub *types.QuestionSubmission) types.TurnProvenance {
		return sub.Answerer("question-1", "", "answered")
	})
	suite.ErrorIs(err, ErrNotFound)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ReapSettlesPendingQuestion() {
	ctx := context.Background()
	userID := "user-reap-question-test"
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: userID, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	_, changed, err := suite.db.SetInteractionPendingQuestion(ctx, interaction.ID, interaction.GenerationID, &types.PendingQuestion{
		RequestID: "question-reap", ThreadID: "thread-reap", TurnRequestID: "turn-reap", Source: "elicitation",
		Questions: []types.UserQuestion{{ID: "choice", Question: "Choose one"}},
	})
	suite.Require().NoError(err)
	// An API cancel still in flight must not be credited when Helix reaps.
	recorded, err := suite.db.RecordInteractionQuestionSubmission(ctx, interaction.ID, interaction.GenerationID, "question-reap", types.QuestionSubmission{
		ID: "s-reap", Outcome: "cancelled", By: types.TurnProvenance{Origin: types.TurnOriginAPI, APIKeyOwner: userID},
	})
	suite.Require().NoError(err)
	suite.Require().True(recorded)
	suite.True(changed)

	reaped, err := suite.db.ReapWaitingInteractions(ctx, session.ID, types.InteractionStateInterrupted, "test reap")
	suite.Require().NoError(err)
	suite.Require().Len(reaped, 1)
	suite.Nil(reaped[0].PendingQuestion)
	suite.Require().Len(reaped[0].QuestionHistory, 1)
	suite.Equal("cancelled", reaped[0].QuestionHistory[0].Outcome)
	suite.Equal(types.SystemTurn(types.SystemTurnQuestionSettled), reaped[0].QuestionHistory[0].AnsweredBy)

	updated, err := suite.db.GetInteraction(ctx, interaction.ID)
	suite.Require().NoError(err)
	suite.Equal(types.InteractionStateInterrupted, updated.State)
	suite.Nil(updated.PendingQuestion)
	suite.Require().Len(updated.QuestionHistory, 1)
	suite.Equal("question-reap", updated.QuestionHistory[0].RequestID)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_GetInteractionsSummary() {
	userID := "user-summary-test"
	ctx := context.Background()

	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   userID,
		Created: time.Now(),
		Updated: time.Now(),
	}
	createdSession, err := suite.db.CreateSession(ctx, session)
	suite.NoError(err)
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(ctx, createdSession.ID)
	})

	// Empty session — should return 0 count and zero time
	count, maxUpdated, err := suite.db.GetInteractionsSummary(ctx, session.ID, 0)
	suite.NoError(err)
	suite.Equal(int64(0), count)
	suite.True(maxUpdated.IsZero(), "maxUpdated should be zero for empty session")

	// Add first interaction
	t1 := time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC)
	i1 := &types.Interaction{
		ID:            system.GenerateInteractionID(),
		SessionID:     session.ID,
		GenerationID:  1,
		UserID:        userID,
		Created:       t1,
		Updated:       t1,
		PromptMessage: "first message",
	}
	_, err = suite.db.CreateInteraction(ctx, i1)
	suite.NoError(err)

	count, maxUpdated, err = suite.db.GetInteractionsSummary(ctx, session.ID, 1)
	suite.NoError(err)
	suite.Equal(int64(1), count)
	suite.Equal(t1.UTC(), maxUpdated.UTC())

	// Add second interaction with a later timestamp
	t2 := time.Date(2026, 3, 31, 11, 0, 0, 0, time.UTC)
	i2 := &types.Interaction{
		ID:            system.GenerateInteractionID(),
		SessionID:     session.ID,
		GenerationID:  1,
		UserID:        userID,
		Created:       t2,
		Updated:       t2,
		PromptMessage: "second message",
	}
	_, err = suite.db.CreateInteraction(ctx, i2)
	suite.NoError(err)

	count, maxUpdated, err = suite.db.GetInteractionsSummary(ctx, session.ID, 1)
	suite.NoError(err)
	suite.Equal(int64(2), count)
	suite.Equal(t2.UTC(), maxUpdated.UTC())

	// Update the first interaction — maxUpdated should change
	t3 := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	i1.Updated = t3
	i1.ResponseMessage = "response"
	_, err = suite.db.UpdateInteraction(ctx, i1)
	suite.NoError(err)

	count, maxUpdated, err = suite.db.GetInteractionsSummary(ctx, session.ID, 1)
	suite.NoError(err)
	suite.Equal(int64(2), count, "count should not change on update")
	suite.Equal(t3.UTC(), maxUpdated.UTC(), "maxUpdated should reflect the updated interaction")

	// Different generation ID — should only see interactions for that generation
	t4 := time.Date(2026, 3, 31, 13, 0, 0, 0, time.UTC)
	i3 := &types.Interaction{
		ID:            system.GenerateInteractionID(),
		SessionID:     session.ID,
		GenerationID:  2,
		UserID:        userID,
		Created:       t4,
		Updated:       t4,
		PromptMessage: "regenerated message",
	}
	_, err = suite.db.CreateInteraction(ctx, i3)
	suite.NoError(err)

	count, maxUpdated, err = suite.db.GetInteractionsSummary(ctx, session.ID, 2)
	suite.NoError(err)
	suite.Equal(int64(1), count, "generation 2 should have only 1 interaction")
	suite.Equal(t4.UTC(), maxUpdated.UTC())

	// Generation 1 should still have 2
	count, _, err = suite.db.GetInteractionsSummary(ctx, session.ID, 1)
	suite.NoError(err)
	suite.Equal(int64(2), count, "generation 1 should still have 2 interactions")

	// Generation 0 (no filter) should see all 3
	count, maxUpdated, err = suite.db.GetInteractionsSummary(ctx, session.ID, 0)
	suite.NoError(err)
	suite.Equal(int64(3), count, "generation 0 should see all interactions")
	suite.Equal(t4.UTC(), maxUpdated.UTC(), "maxUpdated should be the latest across all generations")

	// Stability: calling GetInteractionsSummary repeatedly without changes must
	// return identical values. This is what the ETag is derived from — any jitter
	// (e.g., timestamp precision loss) would cause spurious cache misses.
	for i := 0; i < 5; i++ {
		c, mu, err := suite.db.GetInteractionsSummary(ctx, session.ID, 1)
		suite.NoError(err)
		suite.Equal(int64(2), c, "count must be stable across calls (iteration %d)", i)
		suite.Equal(t3.UTC(), mu.UTC(), "maxUpdated must be stable across calls (iteration %d)", i)
	}
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_GetLatestInteractionsForSessionsUsesUpdated() {
	ctx := context.Background()
	userID := "user-latest-interaction-test"
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: userID, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	base := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	waiting := &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateWaiting,
		Created: base.Add(time.Minute), Updated: base.Add(3 * time.Minute), PromptMessage: "user prompt",
	}
	copiedHire := &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateComplete, Trigger: "org_hire",
		Created: base.Add(2 * time.Minute), Updated: base, PromptMessage: "copied hire prompt",
	}
	_, err = suite.db.CreateInteraction(ctx, waiting)
	suite.Require().NoError(err)
	_, err = suite.db.CreateInteraction(ctx, copiedHire)
	suite.Require().NoError(err)

	latest, err := suite.db.GetLatestInteractionsForSessions(ctx, []string{session.ID})
	suite.Require().NoError(err)
	suite.Require().Contains(latest, session.ID)
	suite.Equal(types.InteractionStateWaiting, latest[session.ID].State)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_Interactions() {
	userID := "user-id-1"
	// Create a sample session
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   userID,
		Created: time.Now(),
		Updated: time.Now(),
	}

	// Call the CreateSession method
	createdSession, err := suite.db.CreateSession(context.Background(), session)

	// Assert that no error occurred
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), createdSession.ID)
	})

	// Create interaction for the session
	interaction := types.Interaction{
		ID:            system.GenerateInteractionID(),
		SessionID:     session.ID,
		GenerationID:  1,
		UserID:        userID,
		State:         types.InteractionStateWaiting,
		PromptMessage: "hello",
		PromptMessageContent: types.MessageContent{
			ContentType: types.MessageContentTypeText,
			Parts: []any{
				"hello",
			},
		},
		ToolCalls: []openai.ToolCall{
			{
				ID: "1",
			},
		},
		ResponseMessage: "",
		Usage: types.Usage{
			PromptTokens:     10,
			CompletionTokens: 20,
			TotalTokens:      30,
			DurationMs:       1000,
		},
	}

	// Call the CreateInteraction method
	createdInteraction, err := suite.db.CreateInteraction(context.Background(), &interaction)
	// Assert that no error occurred
	suite.NoError(err)
	// Assert that the created interaction matches the original interaction
	suite.Equal(interaction, *createdInteraction)

	// Update interaction
	interaction.ResponseMessage = "foobar2"
	_, err = suite.db.UpdateInteraction(context.Background(), &interaction)
	suite.NoError(err)

	// Get it
	gotInteraction, err := suite.db.GetInteraction(context.Background(), createdInteraction.ID)
	suite.NoError(err)
	suite.Equal("foobar2", gotInteraction.ResponseMessage)

	// List
	interactions, total, err := suite.db.ListInteractions(context.Background(), &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: 1,
	})
	suite.NoError(err)
	suite.Equal(1, int(total))
	suite.Equal(createdInteraction.ID, interactions[0].ID)

	transitioned, err := suite.db.MarkInteractionCompleteIfWaiting(context.Background(), interaction.ID, interaction.GenerationID)
	suite.NoError(err)
	suite.True(transitioned)
	transitioned, err = suite.db.MarkInteractionErrorIfWaiting(context.Background(), interaction.ID, interaction.GenerationID, "must not overwrite")
	suite.NoError(err)
	suite.False(transitioned)
	gotInteraction, err = suite.db.GetInteraction(context.Background(), interaction.ID)
	suite.NoError(err)
	suite.Equal(types.InteractionStateComplete, gotInteraction.State)
	suite.Equal("foobar2", gotInteraction.ResponseMessage)

	waiting := &types.Interaction{
		ID:           system.GenerateInteractionID(),
		SessionID:    session.ID,
		GenerationID: 1,
		UserID:       userID,
		State:        types.InteractionStateWaiting,
	}
	_, err = suite.db.CreateInteraction(context.Background(), waiting)
	suite.NoError(err)
	transitioned, err = suite.db.MarkInteractionErrorIfWaiting(context.Background(), waiting.ID, waiting.GenerationID, "agent unresponsive")
	suite.NoError(err)
	suite.True(transitioned)
	gotInteraction, err = suite.db.GetInteraction(context.Background(), waiting.ID)
	suite.NoError(err)
	suite.Equal(types.InteractionStateError, gotInteraction.State)
	suite.Equal("agent unresponsive", gotInteraction.Error)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ListInteractionsFiltersStateBeforeLimit() {
	ctx := context.Background()
	userID := "user-state-filter-test"
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: userID, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	_, err = suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateComplete,
	})
	suite.Require().NoError(err)
	waiting, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)

	interactions, total, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: 1,
		PerPage:      1,
		State:        types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	suite.Equal(int64(1), total)
	suite.Require().Len(interactions, 1)
	suite.Equal(waiting.ID, interactions[0].ID)
}

func (suite *PostgresStoreTestSuite) TestListInteractionsFiltersPromptBeforeLimit() {
	ctx := context.Background()
	now := time.Now()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-prompt-filter", Created: now, Updated: now,
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	failedAttempt := &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner,
		PromptID: "prompt-filter", Created: now.Add(-time.Minute), State: types.InteractionStateError,
	}
	switchSeed := &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner,
		Trigger: types.InteractionTriggerForkSeed, Created: now, State: types.InteractionStateComplete,
	}
	suite.Require().NoError(suite.db.CreateInteractions(ctx, failedAttempt, switchSeed))

	interactions, total, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID, PromptID: failedAttempt.PromptID, PerPage: 1, Order: "created DESC, id DESC",
	})
	suite.Require().NoError(err)
	suite.Equal(int64(1), total)
	suite.Require().Len(interactions, 1)
	suite.Equal(failedAttempt.ID, interactions[0].ID)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ListInteractionsFiltersCompletedSuccessfully() {
	ctx := context.Background()
	userID := "user-success-filter-test"
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: userID, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
	now := time.Now()
	for _, interaction := range []*types.Interaction{
		{ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID, GenerationID: 1, State: types.InteractionStateComplete, Created: now, Completed: now.Add(time.Second)},
		{ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID, State: types.InteractionStateComplete, Created: now.Add(time.Minute)},
		{ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID, State: types.InteractionStateError, Created: now.Add(2 * time.Minute), Completed: now.Add(3 * time.Minute), Error: "failed"},
		{ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID, State: types.InteractionStateComplete, Created: now.Add(4 * time.Minute), Completed: now.Add(5 * time.Minute), Error: "failed"},
	} {
		_, err = suite.db.CreateInteraction(ctx, interaction)
		suite.Require().NoError(err)
	}

	interactions, total, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID, GenerationID: -1, PerPage: 1,
		CompletedSuccessfully: true, Order: "created DESC, id DESC",
	})
	suite.Require().NoError(err)
	suite.Equal(int64(1), total)
	suite.Require().Len(interactions, 1)
	suite.Equal(now.Unix(), interactions[0].Created.Unix())
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ListInteractionsFiltersPendingQuestionsBeforeLimit() {
	ctx := context.Background()
	userID := "user-pending-question-filter-test"
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: userID, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	for i := 0; i < 6; i++ {
		_, err = suite.db.CreateInteraction(ctx, &types.Interaction{
			ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
			GenerationID: 1, State: types.InteractionStateComplete,
		})
		suite.Require().NoError(err)
	}
	_, err = suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	pending, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: userID,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	_, changed, err := suite.db.SetInteractionPendingQuestion(ctx, pending.ID, 1, &types.PendingQuestion{
		RequestID: "question-1", Questions: []types.UserQuestion{{ID: "choice", Question: "Choose one"}},
	})
	suite.Require().NoError(err)
	suite.True(changed)

	interactions, total, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID, GenerationID: 1, PerPage: 1, HasPendingQuestion: true,
	})
	suite.Require().NoError(err)
	suite.Equal(int64(1), total)
	suite.Require().Len(interactions, 1)
	suite.Equal(pending.ID, interactions[0].ID)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ListStuckWaitingInteractionsIncludesStoppedPartialTurns() {
	ctx := context.Background()
	now := time.Now()
	owner := "user-stuck-partial-test"
	createSession := func(agentType, status string) *types.Session {
		session, err := suite.db.CreateSession(ctx, types.Session{
			ID: system.GenerateSessionID(), Owner: owner, Created: now, Updated: now,
			Metadata: types.SessionMetadata{AgentType: agentType, ExternalAgentStatus: status},
		})
		suite.Require().NoError(err)
		suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
		return session
	}
	stopped := createSession("zed_external", "stopped")
	running := createSession("zed_external", "running")
	regular := createSession("helix", "stopped")
	archived := createSession("zed_external", "stopped")
	archived.Archived = true
	_, err := suite.db.UpdateSession(ctx, *archived)
	suite.Require().NoError(err)
	deleted := createSession("zed_external", "stopped")
	createInteraction := func(sessionID string, state types.InteractionState, updated time.Time, response string, entries datatypes.JSON) *types.Interaction {
		interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
			ID: system.GenerateInteractionID(), SessionID: sessionID, UserID: owner,
			GenerationID: 1, State: state, Created: updated, Updated: updated,
			ResponseMessage: response, ResponseEntries: entries,
		})
		suite.Require().NoError(err)
		return interaction
	}

	createInteraction(deleted.ID, types.InteractionStateWaiting, now.Add(-22*time.Minute), "deleted partial", nil)
	_, err = suite.db.DeleteSession(ctx, deleted.ID)
	suite.Require().NoError(err)
	createInteraction(archived.ID, types.InteractionStateWaiting, now.Add(-21*time.Minute), "archived partial", nil)
	createInteraction(running.ID, types.InteractionStateWaiting, now.Add(-20*time.Minute), "healthy partial", nil)
	createInteraction(stopped.ID, types.InteractionStateComplete, now.Add(-19*time.Minute), "done", nil)
	createInteraction(regular.ID, types.InteractionStateWaiting, now.Add(-18*time.Minute), "not external", nil)
	partialEntries := createInteraction(stopped.ID, types.InteractionStateWaiting, now.Add(-10*time.Minute), "", datatypes.JSON(`[{"type":"tool_call"}]`))
	partialText := createInteraction(stopped.ID, types.InteractionStateWaiting, now.Add(-9*time.Minute), "partial output", nil)
	createInteraction(stopped.ID, types.InteractionStateWaiting, now.Add(-time.Minute), "recent output", nil)

	stuck, err := suite.db.ListStuckWaitingInteractions(ctx, now.Add(-3*time.Minute), 2)
	suite.Require().NoError(err)
	suite.Require().Len(stuck, 2)
	suite.Equal(partialEntries.ID, stuck[0].ID)
	suite.Equal(partialText.ID, stuck[1].ID)

	transitioned, err := suite.db.MarkStaleInteractionErrorIfWaiting(ctx, partialText.ID, partialText.GenerationID, stuck[1].Updated, "agent stopped")
	suite.Require().NoError(err)
	suite.True(transitioned)
	settled, err := suite.db.GetInteraction(ctx, partialText.ID)
	suite.Require().NoError(err)
	suite.Equal(types.InteractionStateError, settled.State)
	suite.Equal("partial output", settled.ResponseMessage)

	observedUpdated := stuck[0].Updated
	suite.Require().NoError(suite.db.UpdateInteractionStreamingFields(
		ctx, partialEntries.ID, partialEntries.GenerationID, "resumed output", datatypes.JSON(`[{"type":"text","content":"resumed"}]`), 0, "msg-2",
	))
	transitioned, err = suite.db.MarkStaleInteractionErrorIfWaiting(ctx, partialEntries.ID, partialEntries.GenerationID, observedUpdated, "must not overwrite resumed stream")
	suite.Require().NoError(err)
	suite.False(transitioned)
	resumed, err := suite.db.GetInteraction(ctx, partialEntries.ID)
	suite.Require().NoError(err)
	suite.Equal(types.InteractionStateWaiting, resumed.State)
	suite.Equal("resumed output", resumed.ResponseMessage)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ClearSessionInteractions() {
	userID := "user-clear-test"
	ctx := context.Background()

	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   userID,
		Created: time.Now(),
		Updated: time.Now(),
	}
	createdSession, err := suite.db.CreateSession(ctx, session)
	suite.NoError(err)
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(ctx, createdSession.ID)
	})

	// Clearing an already-empty session is a no-op and returns success.
	err = suite.db.ClearSessionInteractions(ctx, session.ID)
	suite.NoError(err)

	// Seed N interactions.
	const n = 3
	for i := 0; i < n; i++ {
		_, err = suite.db.CreateInteraction(ctx, &types.Interaction{
			ID:            system.GenerateInteractionID(),
			SessionID:     session.ID,
			GenerationID:  1,
			UserID:        userID,
			Created:       time.Now(),
			Updated:       time.Now(),
			PromptMessage: "msg",
		})
		suite.NoError(err)
	}

	_, total, err := suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: 1,
	})
	suite.NoError(err)
	suite.Equal(n, int(total), "should have seeded N interactions")

	// The session's prompts outlive a clear: the bot chat reads them to tell a
	// bot that has had work apart from a new one.
	prompt := &types.PromptHistoryEntry{
		ID:        system.GeneratePromptHistoryID(),
		UserID:    userID,
		SessionID: session.ID,
		Content:   "msg",
		Status:    "sent",
	}
	suite.Require().NoError(suite.db.CreatePromptHistoryEntry(ctx, prompt))

	// Clear them.
	err = suite.db.ClearSessionInteractions(ctx, session.ID)
	suite.NoError(err)

	// Zero interactions remain.
	_, total, err = suite.db.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: 1,
	})
	suite.NoError(err)
	suite.Equal(0, int(total), "all interactions should be cleared")

	// Session row is preserved.
	gotSession, err := suite.db.GetSession(ctx, session.ID)
	suite.NoError(err)
	suite.Equal(session.ID, gotSession.ID)

	prompts, err := suite.db.ListPromptHistory(ctx, &types.PromptHistoryListRequest{SessionID: session.ID})
	suite.Require().NoError(err)
	suite.Require().Len(prompts.Entries, 1, "clearing must keep the session's prompt history")
	suite.Equal(prompt.ID, prompts.Entries[0].ID)

	// Idempotent: clearing again succeeds.
	err = suite.db.ClearSessionInteractions(ctx, session.ID)
	suite.NoError(err)
}

func (suite *PostgresStoreTestSuite) TestExternalAgentInteractionLifecycleSurvivesAPIRestart() {
	ctx := context.Background()
	owner := "external-lifecycle-test"
	externalSession, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: owner, Created: time.Now(), Updated: time.Now(),
		Metadata: types.SessionMetadata{AgentType: "zed_external"},
	})
	suite.Require().NoError(err)
	internalSession, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: owner, Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(ctx, externalSession.ID)
		_, _ = suite.db.DeleteSession(ctx, internalSession.ID)
	})

	external, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: externalSession.ID, UserID: owner,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	internal, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: internalSession.ID, UserID: owner,
		GenerationID: 1, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)

	bound, err := suite.db.BindInteractionExternalAgentRequest(ctx, external.ID, external.GenerationID, "req-durable")
	suite.NoError(err)
	suite.True(bound)
	dispatched, err := suite.db.MarkInteractionExternalAgentDispatched(ctx, external.ID, external.GenerationID, "req-durable")
	suite.NoError(err)
	suite.True(dispatched)

	byRequest, err := suite.db.GetInteractionByExternalAgentRequestID(ctx, "req-durable")
	suite.NoError(err)
	suite.Equal(external.ID, byRequest.ID)
	suite.NotNil(byRequest.ExternalAgentDispatchedAt)

	suite.NoError(suite.db.ResetRunningInteractions(ctx))
	externalAfterRestart, err := suite.db.GetInteraction(ctx, external.ID)
	suite.NoError(err)
	suite.Equal(types.InteractionStateWaiting, externalAfterRestart.State,
		"an API restart must not terminate a runtime that lives in Zed")
	internalAfterRestart, err := suite.db.GetInteraction(ctx, internal.ID)
	suite.NoError(err)
	suite.Equal(types.InteractionStateError, internalAfterRestart.State)

	requested, err := suite.db.RequestInteractionCancellationIfWaiting(ctx, external.ID, external.GenerationID)
	suite.NoError(err)
	suite.True(requested)
	interrupted, err := suite.db.MarkInteractionInterruptedIfWaiting(ctx, external.ID, external.GenerationID)
	suite.NoError(err)
	suite.True(interrupted)
	final, err := suite.db.GetInteraction(ctx, external.ID)
	suite.NoError(err)
	suite.Equal(types.InteractionStateInterrupted, final.State)
	suite.NotNil(final.ExternalAgentCancelRequestedAt)
}

func (suite *PostgresStoreTestSuite) TestAppendInteractionThreadReseedKeepsEveryRecord() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-reseed-test", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
	interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner, PromptMessage: "keep going",
		ResponseMessage: "partial", State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)

	for _, length := range []int{10, 20} {
		suite.Require().NoError(suite.db.AppendInteractionThreadReseed(ctx, interaction.ID, interaction.GenerationID, types.ThreadReseed{
			At: time.Now(), Reason: types.ThreadReseedAgentCannotLoadSession, AgentName: "dsh",
			PreambleSHA256: "abc", PreambleLength: length, Provenance: types.SystemTurn(types.SystemTurnThreadReseed),
		}))
	}

	got, err := suite.db.GetInteraction(ctx, interaction.ID)
	suite.Require().NoError(err)
	suite.Require().Len(got.ThreadReseeds, 2)
	suite.Equal(10, got.ThreadReseeds[0].PreambleLength)
	suite.Equal(20, got.ThreadReseeds[1].PreambleLength)
	suite.Equal(types.SystemTurnThreadReseed, got.ThreadReseeds[1].Provenance.SystemKind)
	suite.Equal("partial", got.ResponseMessage, "the append must not touch other columns")

	suite.ErrorIs(suite.db.AppendInteractionThreadReseed(ctx, "int_missing", 0, types.ThreadReseed{}), ErrNotFound)
}

func (suite *PostgresStoreTestSuite) TestGetInteractionByExternalAgentUserEntryIsThreadScoped() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-entry-test", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
	interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner, PromptMessage: "hello",
		ExternalAgentUserThreadID: "thread-a", ExternalAgentUserEntryID: "3",
	})
	suite.Require().NoError(err)

	got, err := suite.db.GetInteractionByExternalAgentUserEntry(ctx, session.ID, 0, "thread-a", "3")
	suite.Require().NoError(err)
	suite.Equal(interaction.ID, got.ID)

	for _, miss := range []struct {
		session string
		gen     int
		thread  string
	}{{"ses_other", 0, "thread-a"}, {session.ID, 1, "thread-a"}, {session.ID, 0, "thread-b"}} {
		_, err = suite.db.GetInteractionByExternalAgentUserEntry(ctx, miss.session, miss.gen, miss.thread, "3")
		suite.ErrorIs(err, ErrNotFound, "%+v", miss)
	}
}

func (suite *PostgresStoreTestSuite) TestQuestionSubmissionIsCompareAndSetAndAttributedByNonce() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-answerer-test", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
	interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	question := &types.PendingQuestion{RequestID: "q-1", ThreadID: "t", TurnRequestID: "r", Source: "elicitation",
		Questions: []types.UserQuestion{{ID: "deploy", Question: "Where?"}}}
	_, changed, err := suite.db.SetInteractionPendingQuestion(ctx, interaction.ID, 0, question)
	suite.Require().NoError(err)
	suite.Require().True(changed)

	recorded, err := suite.db.RecordInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-other", types.QuestionSubmission{ID: "s-0"})
	suite.Require().NoError(err)
	suite.False(recorded, "a submission for another question is not recorded")

	by := types.TurnProvenance{Origin: types.TurnOriginUser, UserID: session.Owner}
	first := types.QuestionSubmission{ID: "s-1", Outcome: "answered", Answers: map[string]string{"deploy": "free text"}, By: by, SubmittedAt: time.Now()}
	recorded, err = suite.db.RecordInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-1", first)
	suite.Require().NoError(err)
	suite.True(recorded)
	recorded, err = suite.db.RecordInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-1", types.QuestionSubmission{ID: "s-2"})
	suite.Require().NoError(err)
	suite.False(recorded, "a second writer cannot replace a submission in flight")

	// Clearing with another nonce is a no-op; with its own nonce it clears.
	suite.Require().NoError(suite.db.ClearInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-1", "s-2"))
	reloaded, err := suite.db.GetInteraction(ctx, interaction.ID)
	suite.Require().NoError(err)
	suite.Require().NotNil(reloaded.QuestionSubmission)
	suite.Equal("q-1", reloaded.QuestionSubmission.RequestID)
	suite.Require().NoError(suite.db.ClearInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-1", "s-1"))
	reloaded, err = suite.db.GetInteraction(ctx, interaction.ID)
	suite.Require().NoError(err)
	suite.Nil(reloaded.QuestionSubmission)

	recorded, err = suite.db.RecordInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-1", first)
	suite.Require().NoError(err)
	suite.True(recorded)
	updated, changed, err := suite.db.ResolveInteractionPendingQuestion(ctx, interaction.ID, 0, "q-1", "answered",
		map[string]string{"deploy": "free text"}, func(sub *types.QuestionSubmission) types.TurnProvenance {
			return sub.Answerer("q-1", "s-1", "answered")
		})
	suite.Require().NoError(err)
	suite.Require().True(changed)
	suite.Equal(by, updated.QuestionHistory[0].AnsweredBy)

	reloaded, err = suite.db.GetInteraction(ctx, interaction.ID)
	suite.Require().NoError(err)
	suite.Require().Len(reloaded.QuestionHistory, 1)
	suite.Equal(by, reloaded.QuestionHistory[0].AnsweredBy)
	suite.Nil(reloaded.QuestionSubmission, "resolution drops the submission")
}

// Every Waiting→terminal transition settles an open question in the same
// statement, so an errored or interrupted turn never keeps an unanswerable
// question.
func (suite *PostgresStoreTestSuite) TestTerminalTransitionsSettlePendingQuestion() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-settle", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	transitions := map[string]func(i *types.Interaction) (bool, error){
		"error": func(i *types.Interaction) (bool, error) {
			return suite.db.MarkInteractionErrorIfWaiting(ctx, i.ID, 0, "startup failed")
		},
		"stale error": func(i *types.Interaction) (bool, error) {
			return suite.db.MarkStaleInteractionErrorIfWaiting(ctx, i.ID, 0, i.Updated, "stopped")
		},
		"interrupted": func(i *types.Interaction) (bool, error) {
			return suite.db.MarkInteractionInterruptedIfWaiting(ctx, i.ID, 0)
		},
		"complete": func(i *types.Interaction) (bool, error) {
			return suite.db.MarkInteractionCompleteIfWaiting(ctx, i.ID, 0)
		},
	}
	for name, transition := range transitions {
		interaction, err := suite.db.CreateInteraction(ctx, &types.Interaction{
			ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner, State: types.InteractionStateWaiting,
		})
		suite.Require().NoError(err)
		_, changed, err := suite.db.SetInteractionPendingQuestion(ctx, interaction.ID, 0, &types.PendingQuestion{
			RequestID: "q-" + name, ThreadID: "t", TurnRequestID: "r", Source: "permission",
			Questions: []types.UserQuestion{{ID: "allow", Question: "Allow?"}},
		})
		suite.Require().NoError(err)
		suite.Require().True(changed)
		_, err = suite.db.RecordInteractionQuestionSubmission(ctx, interaction.ID, 0, "q-"+name, types.QuestionSubmission{
			ID: "s", Outcome: "cancelled", By: types.TurnProvenance{Origin: types.TurnOriginAPI},
		})
		suite.Require().NoError(err)
		observed, err := suite.db.GetInteraction(ctx, interaction.ID)
		suite.Require().NoError(err)

		transitioned, err := transition(observed)
		suite.Require().NoError(err, name)
		suite.Require().True(transitioned, name)

		got, err := suite.db.GetInteraction(ctx, interaction.ID)
		suite.Require().NoError(err)
		suite.Nil(got.PendingQuestion, name)
		suite.Nil(got.QuestionSubmission, name)
		suite.Require().Len(got.QuestionHistory, 1, name)
		suite.Equal("q-"+name, got.QuestionHistory[0].RequestID, name)
		suite.Equal("cancelled", got.QuestionHistory[0].Outcome, name)
		suite.Equal(types.SystemTurn(types.SystemTurnQuestionSettled), got.QuestionHistory[0].AnsweredBy, name)
	}
}

func (suite *PostgresStoreTestSuite) TestUpdateInteractionKeepsThreadReseeds() {
	ctx := context.Background()
	session, err := suite.db.CreateSession(ctx, types.Session{
		ID: system.GenerateSessionID(), Owner: "user-reseed-omit", Created: time.Now(), Updated: time.Now(),
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
	stale, err := suite.db.CreateInteraction(ctx, &types.Interaction{
		ID: system.GenerateInteractionID(), SessionID: session.ID, UserID: session.Owner, State: types.InteractionStateWaiting,
	})
	suite.Require().NoError(err)
	suite.Require().NoError(suite.db.AppendInteractionThreadReseed(ctx, stale.ID, 0, types.ThreadReseed{PreambleLength: 7}))

	// A full-row save from a snapshot taken before the reseed.
	stale.ResponseMessage = "streamed"
	_, err = suite.db.UpdateInteraction(ctx, stale)
	suite.Require().NoError(err)

	got, err := suite.db.GetInteraction(ctx, stale.ID)
	suite.Require().NoError(err)
	suite.Equal("streamed", got.ResponseMessage)
	suite.Require().Len(got.ThreadReseeds, 1, "a stale full-row save must not erase reseed records")
}
