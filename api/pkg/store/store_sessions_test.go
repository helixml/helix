package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
)

func (suite *PostgresStoreTestSuite) TestPostgresStore_CreateSession() {
	// Create a sample session
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	// Call the CreateSession method
	createdSession, err := suite.db.CreateSession(context.Background(), session)

	// Assert that no error occurred
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	// Assert that the created session matches the original session
	suite.Equal(session, *createdSession)
}

func (suite *PostgresStoreTestSuite) TestListSessionsProjectScopeReturnsOnlyDirectChats() {
	ctx := context.Background()
	orgID := "org-project-chats-" + system.GenerateUUID()
	ownerID := "user-project-chats-" + system.GenerateUUID()
	project, err := suite.db.CreateProject(ctx, &types.Project{
		ID: system.GenerateUUID(), Name: "Project chats", UserID: ownerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	legacyPlanningSession := types.Session{
		ID: system.GenerateSessionID(), ProjectID: project.ID, OrganizationID: orgID,
		Owner: ownerID, OwnerType: types.OwnerTypeUser, Name: "Legacy planning session",
	}
	configuredTaskSession := types.Session{
		ID: system.GenerateSessionID(), ProjectID: project.ID, OrganizationID: orgID,
		Owner: ownerID, OwnerType: types.OwnerTypeUser, Name: "Configured task session",
		Metadata: types.SessionMetadata{SpecTaskID: system.GenerateUUID()},
	}
	directChat := types.Session{
		ID: system.GenerateSessionID(), ProjectID: project.ID, OrganizationID: orgID,
		Owner: ownerID, OwnerType: types.OwnerTypeUser, Name: "Direct chat",
	}
	for _, session := range []types.Session{legacyPlanningSession, configuredTaskSession, directChat} {
		_, err := suite.db.CreateSession(ctx, session)
		suite.Require().NoError(err)
	}
	suite.Require().NoError(suite.db.CreateSpecTask(ctx, &types.SpecTask{
		ID: system.GenerateUUID(), ProjectID: project.ID, AssigneeID: ownerID,
		Name: "Legacy linked task", PlanningSessionID: legacyPlanningSession.ID,
	}))
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(ctx, legacyPlanningSession.ID)
		_, _ = suite.db.DeleteSession(ctx, configuredTaskSession.ID)
		_, _ = suite.db.DeleteSession(ctx, directChat.ID)
		_ = suite.db.DeleteProject(ctx, project.ID)
	})

	projectChats, total, err := suite.db.ListSessions(ctx, ListSessionsQuery{
		OrganizationID: orgID, AnyOwner: true, ProjectID: project.ID, ProjectScope: "project",
	})
	suite.Require().NoError(err)
	suite.Equal(int64(1), total)
	suite.Require().Len(projectChats, 1)
	suite.Equal(directChat.ID, projectChats[0].ID)

	allProjectSessions, total, err := suite.db.ListSessions(ctx, ListSessionsQuery{
		OrganizationID: orgID, AnyOwner: true, ProjectID: project.ID,
	})
	suite.Require().NoError(err)
	suite.Equal(int64(3), total)
	allIDs := make(map[string]bool, len(allProjectSessions))
	for _, session := range allProjectSessions {
		allIDs[session.ID] = true
	}
	suite.True(allIDs[legacyPlanningSession.ID])
	suite.True(allIDs[configuredTaskSession.ID])
	suite.True(allIDs[directChat.ID])
}

func (suite *PostgresStoreTestSuite) TestListSessionsFindsProviderRecoveryAcrossOrganizations() {
	ctx := context.Background()
	provider := "pe-" + system.GenerateUUID()
	session := types.Session{
		ID: system.GenerateSessionID(), Owner: "user_id", OwnerType: types.OwnerTypeUser,
		OrganizationID: "org-test", Created: time.Now(), Updated: time.Now(), ModelName: "external_agent",
		Metadata: types.SessionMetadata{Recovery: &types.ProviderRecovery{Provider: provider}},
	}
	_, err := suite.db.CreateSession(ctx, session)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	personal, _, err := suite.db.ListSessions(ctx, ListSessionsQuery{
		AnyOwner: true, IncludeExternalAgents: true, ProviderRecoveryProviders: []string{provider},
	})
	suite.Require().NoError(err)
	suite.Empty(personal)

	sessions, _, err := suite.db.ListSessions(ctx, ListSessionsQuery{
		AnyOwner: true, AnyOrganization: true, IncludeExternalAgents: true, ProviderRecoveryProviders: []string{provider},
	})
	suite.Require().NoError(err)
	suite.Require().Len(sessions, 1)
	suite.Equal(session.ID, sessions[0].ID)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_GetSession() {
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    "name" + system.GenerateUUID(),
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	// Call the CreateSession method to create the session
	_, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	// Call the GetSession method to retrieve the session
	retrievedSession, err := suite.db.GetSession(context.Background(), session.ID)

	// Assert that no error occurred
	suite.NoError(err)

	// Assert that the retrieved session matches the original session
	suite.Equal(session.ID, retrievedSession.ID)
	suite.Equal(session.Name, retrievedSession.Name)
}

func (suite *PostgresStoreTestSuite) TestProjectDeletionMakesLegacyPlanningSessionReapable() {
	ctx := context.Background()
	project := suite.createTestProject()
	task := &types.SpecTask{
		ID:             "task-" + system.GenerateUUID(),
		ProjectID:      project.ID,
		Name:           "Legacy planning session",
		Status:         types.TaskStatusBacklog,
		OriginalPrompt: "Test project cleanup",
		CreatedBy:      "test-user",
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	suite.Require().NoError(suite.db.CreateSpecTask(ctx, task))

	session := types.Session{
		ID:        system.GenerateSessionID(),
		Owner:     "test-user",
		ModelName: "external_agent",
		Created:   time.Now(),
		Updated:   time.Now(),
		Metadata: types.SessionMetadata{
			SpecTaskID:          task.ID,
			ExternalAgentStatus: "running",
		},
	}
	_, err := suite.db.CreateSession(ctx, session)
	suite.Require().NoError(err)

	live, err := suite.db.ListExternalAgentSessionIDs(ctx, time.Now().Add(time.Hour))
	suite.Require().NoError(err)
	suite.Contains(live, session.ID)

	_, err = suite.db.DeleteSession(ctx, session.ID)
	suite.Require().NoError(err)
	suite.Require().NoError(suite.db.DeleteSpecTask(ctx, task.ID))
	suite.Require().NoError(suite.db.DeleteProject(ctx, project.ID))

	live, err = suite.db.ListExternalAgentSessionIDs(ctx, time.Now().Add(time.Hour))
	suite.Require().NoError(err)
	suite.NotContains(live, session.ID)
}

// Only a desktop that is up or booting is active. A desktop stopped a moment
// ago is not, however recently its row changed: the reaper relies on that to
// keep a finished task's workspace for one grace period, not two.
func (suite *PostgresStoreTestSuite) TestListActiveDesktopSessionIDs() {
	ctx := context.Background()
	project := suite.createTestProject()

	ids := map[string]string{}
	for _, status := range []string{"running", "starting", "restarting", "stopped", "terminated_idle", ""} {
		session := types.Session{
			ID:        system.GenerateSessionID(),
			Owner:     "test-user",
			ModelName: "external_agent",
			ProjectID: project.ID,
			Created:   time.Now(),
			Updated:   time.Now(),
			Metadata:  types.SessionMetadata{ExternalAgentStatus: status},
		}
		_, err := suite.db.CreateSession(ctx, session)
		suite.Require().NoError(err)
		ids[status] = session.ID
	}
	// A running chat session that is not a desktop is never active.
	chat := types.Session{
		ID:        system.GenerateSessionID(),
		Owner:     "test-user",
		ModelName: "some-llm",
		Created:   time.Now(),
		Updated:   time.Now(),
		Metadata:  types.SessionMetadata{ExternalAgentStatus: "running"},
	}
	_, err := suite.db.CreateSession(ctx, chat)
	suite.Require().NoError(err)

	active, err := suite.db.ListActiveDesktopSessionIDs(ctx)
	suite.Require().NoError(err)
	for _, status := range []string{"running", "starting", "restarting"} {
		suite.Contains(active, ids[status], status)
	}
	for _, status := range []string{"stopped", "terminated_idle", ""} {
		suite.NotContains(active, ids[status], status)
	}
	suite.NotContains(active, chat.ID)

	// A deleted session, or any session of a deleted project, is not active.
	_, err = suite.db.DeleteSession(ctx, ids["starting"])
	suite.Require().NoError(err)
	active, err = suite.db.ListActiveDesktopSessionIDs(ctx)
	suite.Require().NoError(err)
	suite.NotContains(active, ids["starting"])
	suite.Contains(active, ids["running"])

	suite.Require().NoError(suite.db.DeleteProject(ctx, project.ID))
	active, err = suite.db.ListActiveDesktopSessionIDs(ctx)
	suite.Require().NoError(err)
	suite.NotContains(active, ids["running"])
	suite.NotContains(active, ids["restarting"])
}

func (suite *PostgresStoreTestSuite) TestClaimSessionAutoRestartHonorsGracePeriod() {
	ctx := context.Background()
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
		Metadata: types.SessionMetadata{
			ExternalAgentStatus: "running",
		},
	}
	_, err := suite.db.CreateSession(ctx, session)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(ctx, session.ID)
	})

	firstRestart := time.Now().UTC().Truncate(time.Microsecond)
	claimed, err := suite.db.ClaimSessionAutoRestart(ctx, session.ID, firstRestart, firstRestart.Add(-5*time.Minute))
	suite.Require().NoError(err)
	suite.True(claimed)

	claimed, err = suite.db.ClaimSessionAutoRestart(ctx, session.ID, firstRestart.Add(10*time.Second), firstRestart.Add(-5*time.Minute+10*time.Second))
	suite.Require().NoError(err)
	suite.False(claimed)

	claimed, err = suite.db.ClaimSessionAutoRestart(ctx, session.ID, firstRestart.Add(6*time.Minute), firstRestart.Add(time.Minute))
	suite.Require().NoError(err)
	suite.True(claimed)

	stored, err := suite.db.GetSession(ctx, session.ID)
	suite.Require().NoError(err)
	suite.Equal("running", stored.Metadata.ExternalAgentStatus)
	suite.WithinDuration(firstRestart.Add(6*time.Minute), stored.Metadata.LastAutoRestartAt, time.Microsecond)
}

func (suite *PostgresStoreTestSuite) TestRecordSessionAgentConfigAppliedPreservesConcurrentRecovery() {
	ctx := context.Background()
	session := types.Session{
		ID: system.GenerateSessionID(), Owner: "user_id", Created: time.Now(), Updated: time.Now(),
		Metadata: types.SessionMetadata{
			ExternalAgentStatus: "running",
			Recovery:            &types.ProviderRecovery{PromptID: "prompt-old", InteractionID: "interaction-old"},
		},
	}
	_, err := suite.db.CreateSession(ctx, session)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	cleared, err := suite.db.ClearSessionProviderRecovery(ctx, session.ID, "prompt-old", "interaction-old")
	suite.Require().NoError(err)
	suite.True(cleared)
	newRecovery := &types.ProviderRecovery{PromptID: "prompt-new", InteractionID: "interaction-new"}
	suite.Require().NoError(suite.db.SetSessionProviderRecovery(ctx, session.ID, newRecovery))

	appliedAt := time.Now().UTC().Truncate(time.Microsecond)
	suite.Require().NoError(suite.db.RecordSessionAgentConfigApplied(ctx, session.ID, appliedAt, true))
	stored, err := suite.db.GetSession(ctx, session.ID)
	suite.Require().NoError(err)
	suite.Require().NotNil(stored.Metadata.Recovery)
	suite.Equal(newRecovery.PromptID, stored.Metadata.Recovery.PromptID)
	suite.Equal(newRecovery.InteractionID, stored.Metadata.Recovery.InteractionID)
	suite.Equal("running", stored.Metadata.ExternalAgentStatus)
	suite.WithinDuration(appliedAt, stored.Metadata.AgentConfigAppliedAt, time.Microsecond)
	suite.WithinDuration(appliedAt, stored.Metadata.AgentHandoffDeliveredAt, time.Microsecond)

	secondAppliedAt := appliedAt.Add(time.Second)
	suite.Require().NoError(suite.db.RecordSessionAgentConfigApplied(ctx, session.ID, secondAppliedAt, false))
	stored, err = suite.db.GetSession(ctx, session.ID)
	suite.Require().NoError(err)
	suite.WithinDuration(secondAppliedAt, stored.Metadata.AgentConfigAppliedAt, time.Microsecond)
	suite.WithinDuration(appliedAt, stored.Metadata.AgentHandoffDeliveredAt, time.Microsecond)
}

func (suite *PostgresStoreTestSuite) TestClearSessionProviderRecoveryMatchesLegacyMissingInteractionID() {
	ctx := context.Background()
	session := types.Session{
		ID: system.GenerateSessionID(), Owner: "user_id", Created: time.Now(), Updated: time.Now(),
	}
	_, err := suite.db.CreateSession(ctx, session)
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })

	legacy := `{"provider_recovery":{"prompt_id":"prompt-old"}}`
	suite.Require().NoError(suite.db.gdb.WithContext(ctx).Model(&types.Session{}).Where("id = ?", session.ID).
		Update("config", gorm.Expr("config || ?::jsonb", legacy)).Error)

	cleared, err := suite.db.ClearSessionProviderRecovery(ctx, session.ID, "prompt-old", "")
	suite.Require().NoError(err)
	suite.True(cleared)

	newer := &types.ProviderRecovery{PromptID: "prompt-new", InteractionID: "interaction-new"}
	suite.Require().NoError(suite.db.SetSessionProviderRecovery(ctx, session.ID, newer))
	cleared, err = suite.db.ClearSessionProviderRecovery(ctx, session.ID, "prompt-new", "")
	suite.Require().NoError(err)
	suite.False(cleared)
	stored, err := suite.db.GetSession(ctx, session.ID)
	suite.Require().NoError(err)
	suite.Require().NotNil(stored.Metadata.Recovery)
	suite.Equal(newer.InteractionID, stored.Metadata.Recovery.InteractionID)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_UpdateSession() {

	// Create a sample session
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   "user_id",
		Name:    "name",
		Created: time.Now(),
		Updated: time.Now(),
	}

	// Call the CreateSession method to create the session
	_, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	// Update the session
	session.Name = "new_name"

	// Call the UpdateSession method to update the session
	updatedSession, err := suite.db.UpdateSession(context.Background(), session)

	// Assert that no error occurred
	suite.NoError(err)

	// Assert that the updated session matches the modified session
	suite.Equal("new_name", updatedSession.Name)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_ListSessions_SortByLastMessageBeforeLimit() {
	owner := "last-message-owner-" + system.GenerateUUID()
	now := time.Now().UTC().Truncate(time.Microsecond)
	oldMessageAt := now.Add(-2 * time.Hour)
	newMessageAt := now.Add(-time.Hour)

	oldMessageSession := types.Session{
		ID:        system.GenerateSessionID(),
		Name:      "Recent metadata, old message",
		Owner:     owner,
		OwnerType: types.OwnerTypeUser,
		Created:   now.Add(-4 * time.Hour),
		Updated:   now,
	}
	newMessageSession := types.Session{
		ID:        system.GenerateSessionID(),
		Name:      "Old metadata, new message",
		Owner:     owner,
		OwnerType: types.OwnerTypeUser,
		Created:   now.Add(-3 * time.Hour),
		Updated:   now.Add(-3 * time.Hour),
	}
	for _, session := range []types.Session{oldMessageSession, newMessageSession} {
		_, err := suite.db.CreateSession(suite.ctx, session)
		suite.Require().NoError(err)
		suite.T().Cleanup(func() {
			_, _ = suite.db.DeleteSession(context.Background(), session.ID)
		})
	}
	for _, interaction := range []*types.Interaction{
		{ID: system.GenerateInteractionID(), SessionID: oldMessageSession.ID, UserID: owner, Created: oldMessageAt},
		{ID: system.GenerateInteractionID(), SessionID: newMessageSession.ID, UserID: owner, Created: newMessageAt},
	} {
		_, err := suite.db.CreateInteraction(suite.ctx, interaction)
		suite.Require().NoError(err)
	}

	sessions, total, err := suite.db.ListSessions(suite.ctx, ListSessionsQuery{
		Owner:     owner,
		OwnerType: types.OwnerTypeUser,
		SortBy:    "last_message",
		PerPage:   1,
	})
	suite.Require().NoError(err)
	suite.Equal(int64(2), total)
	suite.Require().Len(sessions, 1)
	suite.Equal(newMessageSession.ID, sessions[0].ID)
	suite.Require().NotNil(sessions[0].LastMessageAt)
	suite.WithinDuration(newMessageAt, *sessions[0].LastMessageAt, time.Microsecond)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_DeleteSession() {
	// Create a sample session
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	// Call the CreateSession method to create the session
	_, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	// Call the DeleteSession method to delete the session
	deletedSession, err := suite.db.DeleteSession(context.Background(), session.ID)

	// Assert that no error occurred
	suite.NoError(err)

	// Assert that the deleted session matches the original session
	suite.Equal(session.ID, deletedSession.ID)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_GetSessionsPagination() {
	// Create 100 sessions with sequential names
	const totalSessions = 100
	sessionIDs := make([]string, totalSessions)

	for i := 1; i <= totalSessions; i++ {
		session := types.Session{
			ID:        system.GenerateSessionID(),
			Name:      fmt.Sprintf("session-%d", i),
			Owner:     "user_id",
			OwnerType: types.OwnerTypeUser,
			Created:   time.Now(),
			Updated:   time.Now(),
		}

		createdSession, err := suite.db.CreateSession(context.Background(), session)
		suite.NoError(err)
		sessionIDs[i-1] = createdSession.ID
	}

	// Cleanup all created sessions
	suite.T().Cleanup(func() {
		for _, id := range sessionIDs {
			_, _ = suite.db.DeleteSession(context.Background(), id)
		}
	})

	// Test pagination with different page sizes
	testCases := []struct {
		name     string
		page     int
		perPage  int
		expected int
	}{
		{"first page with 10 items", 1, 10, 10},
		{"second page with 10 items", 2, 10, 10},
		{"last page with 10 items", 10, 10, 10},
		{"page with 25 items", 1, 25, 25},
		{"page with 50 items", 1, 50, 50},
		{"page with 100 items", 1, 100, 100},
		{"page beyond available data", 15, 10, 0},
		{"page with 0 per page (should return all)", 1, 0, totalSessions},
	}

	for _, tc := range testCases {
		suite.Run(tc.name, func() {
			query := ListSessionsQuery{
				Owner:     "user_id",
				OwnerType: types.OwnerTypeUser,
				Page:      tc.page,
				PerPage:   tc.perPage,
			}

			sessions, totalCount, err := suite.db.ListSessions(context.Background(), query)
			suite.NoError(err)

			suite.Equal(totalCount, int64(totalSessions))

			if tc.page == 1 && tc.perPage == 0 {
				// When perPage is 0, it should return all sessions
				suite.Equal(totalSessions, len(sessions))
			} else if tc.page > (totalSessions/tc.perPage)+1 {
				// Page beyond available data should return empty
				suite.Equal(0, len(sessions))
			} else {
				// Regular pagination
				suite.Equal(tc.expected, len(sessions))
			}

			// Verify sessions are ordered by created DESC (newest first)
			if len(sessions) > 1 {
				for i := 0; i < len(sessions)-1; i++ {
					suite.True(sessions[i].Created.After(sessions[i+1].Created) || sessions[i].Created.Equal(sessions[i+1].Created))
				}
			}
		})
	}
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_CreateSession_TruncatesLongName() {
	longName := strings.Repeat("a", 500)
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    longName,
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	created, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	suite.Equal(255, len([]rune(created.Name)))
	suite.Equal(strings.Repeat("a", 255), created.Name)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_CreateSession_TruncatesMultibyteChars() {
	// Use CJK characters (3 bytes each in UTF-8) to verify rune-aware truncation
	longName := strings.Repeat("漢", 300)
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    longName,
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	created, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	suite.Equal(255, len([]rune(created.Name)))
	suite.Equal(strings.Repeat("漢", 255), created.Name)
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_UpdateSession_TruncatesLongName() {
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    "short",
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	_, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	session.Name = strings.Repeat("b", 500)
	updated, err := suite.db.UpdateSession(context.Background(), session)
	suite.NoError(err)

	suite.Equal(255, len([]rune(updated.Name)))
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_UpdateSessionName_TruncatesLongName() {
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    "short",
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	_, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	longName := strings.Repeat("c", 500)
	err = suite.db.UpdateSessionName(context.Background(), session.ID, longName)
	suite.NoError(err)

	retrieved, err := suite.db.GetSession(context.Background(), session.ID)
	suite.NoError(err)
	suite.Equal(255, len([]rune(retrieved.Name)))
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_UpdateSessionMeta_TruncatesLongName() {
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    "short",
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	_, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	longName := strings.Repeat("d", 500)
	updated, err := suite.db.UpdateSessionMeta(context.Background(), types.SessionMetaUpdate{
		ID:   session.ID,
		Name: longName,
	})
	suite.NoError(err)
	suite.Equal(255, len([]rune(updated.Name)))
}

func (suite *PostgresStoreTestSuite) TestPostgresStore_SessionName_PreservesExactly255() {
	// Names at exactly 255 chars should not be modified
	exactName := strings.Repeat("e", 255)
	session := types.Session{
		ID:      system.GenerateSessionID(),
		Name:    exactName,
		Owner:   "user_id",
		Created: time.Now(),
		Updated: time.Now(),
	}

	created, err := suite.db.CreateSession(context.Background(), session)
	suite.NoError(err)

	suite.T().Cleanup(func() {
		_, _ = suite.db.DeleteSession(context.Background(), session.ID)
	})

	suite.Equal(exactName, created.Name)
}

// Org deletion lists every member's desktop sessions in the org. Without
// AnyOwner the query also filters on an empty owner and matches nothing.
func (suite *PostgresStoreTestSuite) TestListSessionsByOrganizationNeedsAnyOwner() {
	ctx := context.Background()
	orgID := "org-" + system.GenerateUUID()
	for _, owner := range []string{"user_a", "user_b"} {
		session := types.Session{
			ID: system.GenerateSessionID(), Owner: owner, OwnerType: types.OwnerTypeUser,
			OrganizationID: orgID, Created: time.Now(), Updated: time.Now(), ModelName: "external_agent",
		}
		_, err := suite.db.CreateSession(ctx, session)
		suite.Require().NoError(err)
		suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, session.ID) })
	}

	none, _, err := suite.db.ListSessions(ctx, ListSessionsQuery{OrganizationID: orgID, IncludeExternalAgents: true})
	suite.Require().NoError(err)
	suite.Empty(none)

	all, _, err := suite.db.ListSessions(ctx, ListSessionsQuery{OrganizationID: orgID, AnyOwner: true, IncludeExternalAgents: true})
	suite.Require().NoError(err)
	suite.Len(all, 2)
}

// external_agent_id narrows a listing to one agent connection's sessions and
// never widens the caller's scope: another tenant naming the same connection
// id sees nothing.
func (suite *PostgresStoreTestSuite) TestListSessionsByExternalAgentIDStaysInCallerScope() {
	ctx := context.Background()
	connection := system.GenerateSessionID()
	ownerA, ownerB := "user-a-"+system.GenerateUUID(), "user-b-"+system.GenerateUUID()
	orgA, orgB := "org-a-"+system.GenerateUUID(), "org-b-"+system.GenerateUUID()
	child := types.Session{
		ID: system.GenerateSessionID(), Owner: ownerA, OwnerType: types.OwnerTypeUser, OrganizationID: orgA,
		ModelName: "external_agent", Created: time.Now(), Updated: time.Now(),
		Metadata: types.SessionMetadata{ExternalAgentID: connection},
	}
	other := types.Session{
		ID: system.GenerateSessionID(), Owner: ownerA, OwnerType: types.OwnerTypeUser, OrganizationID: orgA,
		ModelName: "external_agent", Created: time.Now(), Updated: time.Now(),
		Metadata: types.SessionMetadata{ExternalAgentID: system.GenerateSessionID()},
	}
	for _, session := range []types.Session{child, other} {
		_, err := suite.db.CreateSession(ctx, session)
		suite.Require().NoError(err)
		id := session.ID
		suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, id) })
	}

	own, _, err := suite.db.ListSessions(ctx, ListSessionsQuery{
		Owner: ownerA, OwnerType: types.OwnerTypeUser, OrganizationID: orgA,
		IncludeExternalAgents: true, ExternalAgentID: connection,
	})
	suite.Require().NoError(err)
	suite.Require().Len(own, 1)
	suite.Equal(child.ID, own[0].ID)

	for _, q := range []ListSessionsQuery{
		{Owner: ownerB, OwnerType: types.OwnerTypeUser, OrganizationID: orgB, IncludeExternalAgents: true, ExternalAgentID: connection},
		{Owner: ownerB, OwnerType: types.OwnerTypeUser, OrganizationID: orgA, IncludeExternalAgents: true, ExternalAgentID: connection},
	} {
		foreign, _, err := suite.db.ListSessions(ctx, q)
		suite.Require().NoError(err)
		suite.Empty(foreign)
	}
}

// The backfill records a child's connection only from its own parent session
// in the same task. After a fork, backlog reset or launch retry the task's
// planning session is a newer session (possibly another user's lane); older
// top-level sessions must never be recorded on it.
func (suite *PostgresStoreTestSuite) TestBackfillSessionAgentConnectionsUsesOwnParentOnly() {
	ctx := context.Background()
	oldPlanning, newPlanning, child, crossTaskChild, recorded := system.GenerateSessionID(), system.GenerateSessionID(), system.GenerateSessionID(), system.GenerateSessionID(), system.GenerateSessionID()
	// The task was reset/forked: planning_session_id now names newPlanning.
	task := &types.SpecTask{ID: "spt_" + system.GenerateUUID(), ProjectID: "prj-backfill", Name: "backfill", PlanningSessionID: newPlanning}
	other := &types.SpecTask{ID: "spt_" + system.GenerateUUID(), ProjectID: "prj-backfill", Name: "other"}
	for _, t := range []*types.SpecTask{task, other} {
		suite.Require().NoError(suite.db.CreateSpecTask(ctx, t))
		id := t.ID
		suite.T().Cleanup(func() { _ = suite.db.DeleteSpecTask(ctx, id) })
	}
	for _, session := range []types.Session{
		{ID: oldPlanning, Owner: "user-a", Metadata: types.SessionMetadata{SpecTaskID: task.ID, ZedThreadID: "t-old"}},
		{ID: newPlanning, Owner: "user-b", Metadata: types.SessionMetadata{SpecTaskID: task.ID, ZedThreadID: "t-new"}},
		{ID: child, Owner: "user-a", ParentSession: oldPlanning, Metadata: types.SessionMetadata{SpecTaskID: task.ID, ZedThreadID: "t-child"}},
		{ID: crossTaskChild, Owner: "user-a", ParentSession: oldPlanning, Metadata: types.SessionMetadata{SpecTaskID: other.ID, ZedThreadID: "t-x"}},
		{ID: recorded, Owner: "user-a", ParentSession: oldPlanning, Metadata: types.SessionMetadata{SpecTaskID: task.ID, ZedThreadID: "t-rec", ExternalAgentID: "ses_kept"}},
	} {
		session.OwnerType, session.Created, session.Updated = types.OwnerTypeUser, time.Now(), time.Now()
		_, err := suite.db.CreateSession(ctx, session)
		suite.Require().NoError(err)
		id := session.ID
		suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(ctx, id) })
	}

	for range 2 { // idempotent, and re-runs on every start
		suite.Require().NoError(suite.db.backfillSessionAgentConnections(ctx))
	}

	expect := map[string]string{
		oldPlanning:    "", // top-level: never recorded on the new lane
		newPlanning:    "",
		child:          oldPlanning,
		crossTaskChild: "",
		recorded:       "ses_kept",
	}
	for id, want := range expect {
		got, err := suite.db.GetSession(ctx, id)
		suite.Require().NoError(err)
		suite.Equal(want, got.Metadata.ExternalAgentID, id)
	}
}
