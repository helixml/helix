package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/connman"
	"github.com/helixml/helix/api/pkg/controller"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/org/domain/orgchart"
	"github.com/helixml/helix/api/pkg/org/infrastructure/persistence/memory"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/sessionresources"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"
)

func TestLimitInteractionsIncludesNewestPendingTurn(t *testing.T) {
	interactions := []*types.Interaction{
		{ID: "int_1"},
		{ID: "int_2"},
		{ID: "int_3"},
		{ID: "int_pending", State: types.InteractionStateWaiting},
	}

	limited := limitInteractions(interactions, 2)
	require.Len(t, limited, 2)
	require.Equal(t, "int_3", limited[0].ID)
	require.Equal(t, "int_pending", limited[1].ID)
}

func TestStartChatSessionWritesOnlyChangedInteractions(t *testing.T) {
	tests := []struct {
		name           string
		messages       []*types.Message
		interactionID  string
		regenerate     bool
		expectedCount  int
		expectedPrompt string
		expectedGen    int
	}{
		{
			name: "single message appends only the new interaction",
			messages: []*types.Message{{
				Role: "user", Content: types.MessageContent{Parts: []any{"new prompt"}},
			}},
			expectedCount: 1, expectedPrompt: "new prompt",
		},
		{
			name:       "single message regeneration replaces history with one new interaction",
			regenerate: true,
			messages: []*types.Message{{
				Role: "user", Content: types.MessageContent{Parts: []any{"replacement prompt"}},
			}},
			expectedCount: 1, expectedPrompt: "replacement prompt", expectedGen: 1,
		},
		{
			name: "regeneration writes retained history and the new interaction",
			messages: []*types.Message{
				{ID: "int-old-1", Role: "user", Content: types.MessageContent{Parts: []any{"old prompt 1"}}},
				{ID: "int-old-1", Role: "assistant", Content: types.MessageContent{Parts: []any{"old response 1"}}},
				{Role: "user", Content: types.MessageContent{Parts: []any{"regenerated prompt"}}},
			},
			interactionID: "int-old-2", expectedCount: 2, expectedPrompt: "regenerated prompt", expectedGen: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			user := types.User{ID: "user-chat", Type: types.OwnerTypeUser, TokenType: types.TokenTypeSession}
			session := &types.Session{
				ID: "ses-chat", Owner: user.ID, OwnerType: user.Type,
				OrganizationID: "org-chat", Provider: "test", ModelName: "model",
			}
			history := []*types.Interaction{
				{ID: "int-old-1", SessionID: session.ID, UserID: user.ID, GenerationID: 0, PromptMessage: "old prompt 1", ResponseMessage: "old response 1"},
				{ID: "int-old-2", SessionID: session.ID, UserID: user.ID, GenerationID: 0, PromptMessage: "old prompt 2", ResponseMessage: "concurrent desktop response"},
				{ID: "int-old-3", SessionID: session.ID, UserID: user.ID, GenerationID: 0, PromptMessage: "old prompt 3", ResponseMessage: "old response 3"},
			}
			mockStore.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).Times(2)
			mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
				OrganizationID: session.OrganizationID, UserID: user.ID,
			}).Return(&types.OrganizationMembership{
				OrganizationID: session.OrganizationID, UserID: user.ID, Role: types.OrganizationRoleMember,
			}, nil)
			mockStore.EXPECT().ListInteractions(gomock.Any(), gomock.Any()).Return(history, int64(len(history)), nil)
			mockStore.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).Return(session, nil)
			writeErr := errors.New("stop after interaction write")
			mockStore.EXPECT().CreateInteractions(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, interactions ...*types.Interaction) error {
					require.Len(t, interactions, test.expectedCount)
					require.Equal(t, test.expectedPrompt, interactions[len(interactions)-1].PromptMessage)
					require.Equal(t, test.expectedGen, interactions[len(interactions)-1].GenerationID)
					if test.expectedCount > 1 {
						require.Equal(t, history[0].ID, interactions[0].ID)
						require.Equal(t, 1, interactions[0].GenerationID)
					} else {
						require.NotEqual(t, history[0].ID, interactions[0].ID)
						require.NotEqual(t, history[1].ID, interactions[0].ID)
						require.NotEqual(t, history[2].ID, interactions[0].ID)
						require.Equal(t, "concurrent desktop response", history[1].ResponseMessage)
						require.Equal(t, 0, history[1].GenerationID)
					}
					return writeErr
				},
			)
			server := &HelixAPIServer{
				Cfg: &config.ServerConfig{}, Store: mockStore,
				Controller: &controller.Controller{Options: controller.Options{Store: mockStore, PubSub: pubsub.NewNoop()}},
			}
			body, err := json.Marshal(types.SessionChatRequest{
				SessionID: session.ID, Type: types.SessionTypeText, SystemPrompt: "test system prompt", Messages: test.messages,
				InteractionID: test.interactionID, Regenerate: test.regenerate,
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/chat", bytes.NewReader(body))
			req = req.WithContext(setRequestUser(req.Context(), user))
			response := httptest.NewRecorder()

			server.startChatSessionHandler(response, req)

			require.Equal(t, http.StatusInternalServerError, response.Code)
			require.Contains(t, response.Body.String(), writeErr.Error())
		})
	}
}

func TestApplyCurrentAgentInfoToSummaryPreservesSessionCodeAgentConfig(t *testing.T) {
	summary := &types.SessionSummary{
		ModelName: "session-model",
		Metadata: types.SessionMetadata{
			CodeAgentRuntime: types.CodeAgentRuntimeZedAgent,
			ZedAgentName:     types.CodeAgentRuntimeZedAgent.ZedAgentName(),
			CodeAgentConfig: &types.CodeAgentExecutionConfig{
				Runtime: types.CodeAgentRuntimeZedAgent, Model: "session-model",
			},
		},
	}
	app := &types.App{Config: types.AppConfig{Helix: types.AppHelixConfig{Assistants: []types.AssistantConfig{{
		AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeOpenCode, Model: "app-model",
	}}}}}

	applyCurrentAgentInfoToSummary(summary, app)

	require.Equal(t, types.CodeAgentRuntimeZedAgent, summary.Metadata.CodeAgentRuntime)
	require.Equal(t, types.CodeAgentRuntimeZedAgent.ZedAgentName(), summary.Metadata.ZedAgentName)
	require.Equal(t, "session-model", summary.ModelName)
}

type AppendOrOverwriteSuite struct {
	suite.Suite
}

func TestAppendOrOverwriteSuite(t *testing.T) {
	suite.Run(t, new(AppendOrOverwriteSuite))
}

func TestSessionReasoningEffort(t *testing.T) {
	session := &types.Session{Metadata: types.SessionMetadata{ReasoningEffort: "low"}}

	require.NoError(t, validateReasoningEffort("medium"))
	// "none" is a real tier — agent settings offers it and llm_client.go maps it
	// to "reasoning disabled" — so the per-session field must accept it too.
	require.NoError(t, validateReasoningEffort(types.ReasoningEffortNone))
	require.NoError(t, validateReasoningEffort(""))
	require.Error(t, validateReasoningEffort("ultra"))
	require.Equal(t, "low", applySessionReasoningEffort(session, ""))
	require.Equal(t, "high", applySessionReasoningEffort(session, "high"))
	require.Equal(t, "high", session.Metadata.ReasoningEffort)
}

func (suite *AppendOrOverwriteSuite) TestAppendToEmptySession() {
	session := &types.Session{
		Interactions: []*types.Interaction{},
		GenerationID: 0,
	}

	req := &types.SessionChatRequest{
		InteractionTrigger: types.InteractionTriggerOrgHire,
		Messages: []*types.Message{
			{
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"Hello, how are you?",
					},
				},
			},
		},
	}

	session, err := appendOrOverwrite(session, req, testUserTurn)
	suite.NoError(err)

	suite.Equal(0, session.GenerationID)

	suite.Require().Len(session.Interactions, 1)
	suite.Equal("Hello, how are you?", session.Interactions[0].PromptMessage)
	suite.Equal(types.InteractionTriggerOrgHire, session.Interactions[0].Trigger)
	suite.Equal(types.InteractionStateWaiting, session.Interactions[0].State)
}

func (suite *AppendOrOverwriteSuite) TestAppendToNonEmptySession() {
	session := &types.Session{
		Interactions: []*types.Interaction{
			{
				ID:              "1",
				PromptMessage:   "user message",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant message",
			},
		},
	}

	req := &types.SessionChatRequest{
		Messages: []*types.Message{
			{
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"How are you?",
					},
				},
			},
		},
	}

	session, err := appendOrOverwrite(session, req, testUserTurn)
	suite.NoError(err)

	suite.Require().Len(session.Interactions, 2)
	suite.Equal("user message", session.Interactions[0].PromptMessage)
	suite.Equal("assistant message", session.Interactions[0].ResponseMessage)
	suite.Equal(types.InteractionStateComplete, session.Interactions[0].State)

	suite.Equal("How are you?", session.Interactions[1].PromptMessage)
	suite.Equal(types.InteractionStateWaiting, session.Interactions[1].State)
	suite.Equal("", session.Interactions[1].ResponseMessage)
}

func (suite *AppendOrOverwriteSuite) TestOverwriteSession_LastMessage() {
	session := &types.Session{
		Interactions: []*types.Interaction{
			{
				ID:              "1",
				PromptMessage:   "user message",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant message",
			},
		},
	}

	req := &types.SessionChatRequest{
		Regenerate: true, // Regenerate
		Messages: []*types.Message{
			{
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"new user message",
					},
				},
			},
		},
	}

	session, err := appendOrOverwrite(session, req, testUserTurn)
	suite.NoError(err)

	suite.Require().Len(session.Interactions, 1, "still expecting one interaction")

	suite.Equal("new user message", session.Interactions[0].PromptMessage)
	suite.Equal(types.InteractionStateWaiting, session.Interactions[0].State)
	suite.Equal("", session.Interactions[0].ResponseMessage)

}

func (suite *AppendOrOverwriteSuite) TestOverwriteSession_FirstMessage() {
	session := &types.Session{
		Interactions: []*types.Interaction{
			{
				ID:              "1",
				PromptMessage:   "user message 1",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant response 1",
			},
			{
				ID:              "2",
				PromptMessage:   "user message 2",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant response 2",
			},
		},
	}

	req := &types.SessionChatRequest{
		Regenerate:    true,
		InteractionID: "1",
		Messages: []*types.Message{
			{
				ID:   "1",
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"overwriting user message 1",
					},
				},
			},
		},
	}

	session, err := appendOrOverwrite(session, req, testUserTurn)
	suite.NoError(err)

	suite.Require().Len(session.Interactions, 1)
	suite.Equal("overwriting user message 1", session.Interactions[0].PromptMessage)
	suite.Equal(types.InteractionStateWaiting, session.Interactions[0].State)
	suite.Equal("", session.Interactions[0].ResponseMessage)

}

func (suite *AppendOrOverwriteSuite) TestOverwriteSession_MiddleMessage() {
	session := &types.Session{
		GenerationID: 1,
		Interactions: []*types.Interaction{
			{
				ID:              "1",
				PromptMessage:   "user message 1",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant response 1",
				GenerationID:    1,
			},
			{
				ID:              "2",
				PromptMessage:   "user message 2",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant response 2",
				GenerationID:    1,
			},
			{
				ID:              "3",
				PromptMessage:   "user message 3",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant response 3",
				GenerationID:    1,
			},
			{
				ID:              "4",
				PromptMessage:   "user message 4",
				State:           types.InteractionStateComplete,
				ResponseMessage: "assistant response 4",
				GenerationID:    1,
			},
		},
	}

	req := &types.SessionChatRequest{
		Regenerate:    true,
		InteractionID: "2",
		Messages: []*types.Message{
			{
				ID:   "1",
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"user message 1",
					},
				},
			},
			{
				ID:   "2",
				Role: "assistant",
				Content: types.MessageContent{
					Parts: []interface{}{
						"assistant response 1",
					},
				},
			},
			// Overwriting the third user message
			{
				ID:   "3",
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"regenerating from here",
					},
				},
			},
		},
	}

	session, err := appendOrOverwrite(session, req, testUserTurn)
	suite.NoError(err)

	// Should be 2 interactions:
	// First interaction is "user message 1" and "assistant response 1"
	// Second interaction is "overwriting user message 3"
	suite.Require().Len(session.Interactions, 2)

	// First interaction should be the new user message
	suite.Equal("user message 1", session.Interactions[0].PromptMessage)
	suite.Equal(types.InteractionStateComplete, session.Interactions[0].State)
	suite.Equal("assistant response 1", session.Interactions[0].ResponseMessage)

	suite.Equal("regenerating from here", session.Interactions[1].PromptMessage)
	suite.Equal(types.InteractionStateWaiting, session.Interactions[1].State)
	suite.Equal("", session.Interactions[1].ResponseMessage)

	// Check generation IDs
	suite.Equal(2, session.Interactions[0].GenerationID)
	suite.Equal(2, session.Interactions[1].GenerationID)
}

type ExternalAgentSessionSuite struct {
	suite.Suite
}

func TestExternalAgentSessionSuite(t *testing.T) {
	suite.Run(t, new(ExternalAgentSessionSuite))
}

func (suite *ExternalAgentSessionSuite) TestExternalAgentModelProcessing() {
	// Test that external_agent model is properly processed
	provider := "helix"
	modelName := "external_agent"
	sessionType := types.SessionTypeText

	processedModel, err := suite.processModelName(provider, modelName, sessionType)
	suite.NoError(err)
	suite.Equal("external_agent", processedModel)
}

func (suite *ExternalAgentSessionSuite) TestExternalAgentSessionRequest() {
	// Test session creation with external agent configuration
	req := &types.SessionChatRequest{
		Type:      types.SessionTypeText,
		Model:     "external_agent",
		AgentType: "zed_external",
		Messages: []*types.Message{
			{
				Role: "user",
				Content: types.MessageContent{
					Parts: []interface{}{
						"Hello from external agent test",
					},
				},
			},
		},
		ExternalAgentConfig: &types.ExternalAgentConfig{
			Resolution: "1080p",
		},
	}

	// Verify the request structure
	suite.Equal("external_agent", req.Model)
	suite.Equal("zed_external", req.AgentType)
	suite.Equal("1080p", req.ExternalAgentConfig.Resolution)
}

func (suite *ExternalAgentSessionSuite) TestExternalAgentSessionMetadata() {
	// Test that session metadata is properly set for external agents
	session := &types.Session{
		ID:           "test-session-id",
		Name:         "External Agent Test Session",
		Mode:         types.SessionModeInference,
		Type:         types.SessionTypeText,
		ModelName:    "external_agent",
		Interactions: []*types.Interaction{},
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
		},
	}

	suite.Equal("external_agent", session.ModelName)
	suite.Equal("zed_external", session.Metadata.AgentType)
	suite.Equal(types.SessionModeInference, session.Mode)
	suite.Equal(types.SessionTypeText, session.Type)
}

// Helper method to simulate model processing
func (suite *ExternalAgentSessionSuite) processModelName(provider, modelName string, sessionType types.SessionType) (string, error) {
	// Simulate the ProcessModelName function logic for external agents
	if provider == "helix" && modelName == "external_agent" && sessionType == types.SessionTypeText {
		return "external_agent", nil
	}
	return modelName, nil
}

// =============================================================================
// Session Authorization Tests
// =============================================================================

type SessionAuthzSuite struct {
	suite.Suite

	ctrl    *gomock.Controller
	store   *store.MockStore
	server  *HelixAPIServer
	authCtx context.Context

	userID string
	orgID  string
}

func TestSessionAuthzSuite(t *testing.T) {
	suite.Run(t, new(SessionAuthzSuite))
}

func (s *SessionAuthzSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.server = &HelixAPIServer{
		Cfg:              &config.ServerConfig{},
		Store:            s.store,
		sessionResources: sessionresources.New(s.T().TempDir(), "test"),
	}
	s.userID = "user_123"
	s.orgID = "org_123"
	s.authCtx = setRequestUser(context.Background(), types.User{
		ID: s.userID,
	})
}

// -----------------------------------------------------------------------------
// deleteSession tests
// -----------------------------------------------------------------------------

// 1. User is the session owner, no org
func (s *SessionAuthzSuite) TestDeleteSession_OwnerNoOrg() {
	session := &types.Session{
		ID:    "ses_123",
		Owner: s.userID,
	}
	s.server.externalAgentExecutor = external_agent.NewMockExecutor(s.ctrl)

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, session.ID).Return(nil)
	s.store.EXPECT().DeleteSession(gomock.Any(), session.ID).Return(session, nil)

	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.Equal(session.ID, result.ID)
}

func (s *SessionAuthzSuite) TestDeleteSession_ExternalAgentDestroysDesktop() {
	tests := []struct {
		name    string
		session *types.Session
	}{
		{
			name: "model name",
			session: &types.Session{
				ID:        "ses_external_model",
				Owner:     s.userID,
				ModelName: "external_agent",
			},
		},
		{
			name: "agent type",
			session: &types.Session{
				ID:    "ses_external_metadata",
				Owner: s.userID,
				Metadata: types.SessionMetadata{
					AgentType: string(types.AgentTypeZedExternal),
				},
			},
		},
	}

	for _, test := range tests {
		s.Run(test.name, func() {
			executor := external_agent.NewMockExecutor(s.ctrl)
			s.server.externalAgentExecutor = executor

			s.store.EXPECT().GetSession(gomock.Any(), test.session.ID).Return(test.session, nil)
			gomock.InOrder(
				executor.EXPECT().DestroyDesktop(gomock.Any(), test.session.ID, "").Return(nil),
				s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, test.session.ID).Return(nil),
				s.store.EXPECT().DeleteSession(gomock.Any(), test.session.ID).Return(test.session, nil),
			)

			req := httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/"+test.session.ID, http.NoBody)
			req = req.WithContext(s.authCtx)
			req = mux.SetURLVars(req, map[string]string{"id": test.session.ID})

			result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

			s.Nil(httpErr)
			s.Require().NotNil(result)
			s.Equal(test.session.ID, result.ID)
		})
	}
}

// Deleting a session deletes its sandbox resource history and keeps late
// samples from bringing it back.
func (s *SessionAuthzSuite) TestDeleteSession_RemovesResourceHistory() {
	session := &types.Session{ID: "ses_123", Owner: s.userID}
	now := time.Now()
	for _, id := range []string{session.ID, "ses_other"} {
		s.server.sessionResources.Record([]types.SessionResourceSample{{SessionID: id, Timestamp: now.UnixMilli()}})
	}
	s.Require().NoError(s.server.sessionResources.Flush(now))

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, session.ID).Return(nil)
	s.store.EXPECT().DeleteSession(gomock.Any(), session.ID).Return(session, nil)
	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = mux.SetURLVars(req.WithContext(s.authCtx), map[string]string{"id": session.ID})
	_, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)
	s.Require().Nil(httpErr)

	s.server.sessionResources.Record([]types.SessionResourceSample{{SessionID: session.ID, Timestamp: now.UnixMilli() + 1}})
	s.Require().NoError(s.server.sessionResources.Flush(now))
	read := func(id string) int {
		got, err := s.server.sessionResources.Read(id, now.Add(-time.Hour), now.Add(time.Hour))
		s.Require().NoError(err)
		return len(got)
	}
	s.Zero(read(session.ID), "deleted session's history left behind or recreated")
	s.Equal(1, read("ses_other"))
}

func (s *SessionAuthzSuite) TestDeleteSession_DesktopDestroyFailureDoesNotDeleteSession() {
	session := &types.Session{
		ID:        "ses_external",
		Owner:     s.userID,
		ModelName: "external_agent",
	}
	executor := external_agent.NewMockExecutor(s.ctrl)
	s.server.externalAgentExecutor = executor

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	executor.EXPECT().DestroyDesktop(gomock.Any(), session.ID, "").Return(errors.New("hydra failed"))

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/"+session.ID, http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(result)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusInternalServerError, httpErr.StatusCode)
}

func (s *SessionAuthzSuite) TestDeleteSession_DisconnectedDesktopIsLeftToReaper() {
	session := &types.Session{
		ID:        "ses_external",
		Owner:     s.userID,
		ModelName: "external_agent",
	}
	executor := external_agent.NewMockExecutor(s.ctrl)
	s.server.externalAgentExecutor = executor

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	gomock.InOrder(
		executor.EXPECT().DestroyDesktop(gomock.Any(), session.ID, "").Return(fmt.Errorf("dial hydra: %w", connman.ErrNoConnection)),
		s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, session.ID).Return(nil),
		s.store.EXPECT().DeleteSession(gomock.Any(), session.ID).Return(session, nil),
	)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/"+session.ID, http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.Equal(session.ID, result.ID)
}

// 2. User is the session owner in an org
func (s *SessionAuthzSuite) TestDeleteSession_OwnerInOrg() {
	session := &types.Session{
		ID:             "ses_123",
		Owner:          s.userID,
		OrganizationID: s.orgID,
	}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, session.ID).Return(nil)
	s.store.EXPECT().DeleteSession(gomock.Any(), session.ID).Return(session, nil)

	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.Equal(session.ID, result.ID)
}

// 3. User is not the session owner but is the org owner
func (s *SessionAuthzSuite) TestDeleteSession_OrgOwnerNotSessionOwner() {
	session := &types.Session{
		ID:             "ses_123",
		Owner:          "other_user",
		OrganizationID: s.orgID,
	}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleOwner,
	}, nil)
	s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, session.ID).Return(nil)
	s.store.EXPECT().DeleteSession(gomock.Any(), session.ID).Return(session, nil)

	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.Equal(session.ID, result.ID)
}

// 4. User is an org member, not the session owner, NOT authorized to the project
func (s *SessionAuthzSuite) TestDeleteSession_OrgMemberNotAuthorizedToProject() {
	session := &types.Session{
		ID:             "ses_123",
		Owner:          "other_user",
		OrganizationID: s.orgID,
		ProjectID:      "proj_123",
		ModelName:      "external_agent",
	}
	executor := external_agent.NewMockExecutor(s.ctrl)
	s.server.externalAgentExecutor = executor

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil).Times(2)
	s.store.EXPECT().GetProject(gomock.Any(), session.ProjectID).Return(&types.Project{
		ID:             session.ProjectID,
		OrganizationID: s.orgID,
		UserID:         "other_user",
	}, nil)
	// No teams
	s.store.EXPECT().ListTeams(gomock.Any(), &store.ListTeamsQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return([]*types.Team{}, nil)
	// No access grants
	s.store.EXPECT().ListAccessGrants(gomock.Any(), &store.ListAccessGrantsQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		ResourceID:     session.ProjectID,
	}).Return([]*types.AccessGrant{}, nil)

	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(result)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusForbidden, httpErr.StatusCode)
}

// 5. User is an org member, not the session owner, authorized to the project
func (s *SessionAuthzSuite) TestDeleteSession_OrgMemberAuthorizedToProject() {
	session := &types.Session{
		ID:             "ses_123",
		Owner:          "other_user",
		OrganizationID: s.orgID,
		ProjectID:      "proj_123",
	}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil).Times(2)
	s.store.EXPECT().GetProject(gomock.Any(), session.ProjectID).Return(&types.Project{
		ID:             session.ProjectID,
		OrganizationID: s.orgID,
		UserID:         "other_user",
	}, nil)
	// No teams
	s.store.EXPECT().ListTeams(gomock.Any(), &store.ListTeamsQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return([]*types.Team{}, nil)
	// Has access grant to the project
	s.store.EXPECT().ListAccessGrants(gomock.Any(), &store.ListAccessGrantsQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		ResourceID:     session.ProjectID,
	}).Return([]*types.AccessGrant{
		{
			Roles: []types.Role{
				{
					Config: types.Config{
						Rules: []types.Rule{
							{
								Resources: []types.Resource{types.ResourceProject},
								Actions:   []types.Action{types.ActionDelete},
							},
						},
					},
				},
			},
		},
	}, nil)
	s.store.EXPECT().DeleteVHostRoutesByTarget(gomock.Any(), types.VHostTargetSandboxPreview, session.ID).Return(nil)
	s.store.EXPECT().DeleteSession(gomock.Any(), session.ID).Return(session, nil)

	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.Equal(session.ID, result.ID)
}

// 6. User is not a member of the org and not the session owner
func (s *SessionAuthzSuite) TestDeleteSession_NotOrgMemberNotSessionOwner() {
	session := &types.Session{
		ID:             "ses_123",
		Owner:          "other_user",
		OrganizationID: s.orgID,
	}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(nil, fmt.Errorf("not found"))

	req := httptest.NewRequest("DELETE", "/api/v1/sessions/ses_123", http.NoBody)
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.deleteSession(httptest.NewRecorder(), req)

	s.Nil(result)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusForbidden, httpErr.StatusCode)
}

func (s *SessionAuthzSuite) TestUpdateSession_NameOnlyPreservesProviderAndModel() {
	session := &types.Session{
		ID:        "ses_123",
		Owner:     s.userID,
		Name:      "Original name",
		Provider:  "openai",
		ModelName: "gpt-5",
	}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated types.Session) (*types.Session, error) {
			s.Equal("Renamed session", updated.Name)
			s.Equal("openai", updated.Provider)
			s.Equal("gpt-5", updated.ModelName)
			return &updated, nil
		},
	)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/sessions/"+session.ID, strings.NewReader(`{"name":"Renamed session"}`))
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.updateSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.Equal("Renamed session", result.Name)
	s.Equal("openai", result.Provider)
	s.Equal("gpt-5", result.ModelName)
}

func (s *SessionAuthzSuite) TestArchiveSession_Owner() {
	session := &types.Session{
		ID:    "ses_123",
		Owner: s.userID,
	}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated types.Session) (*types.Session, error) {
			s.True(updated.Archived)
			return &updated, nil
		},
	)

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/ses_123/archive", strings.NewReader(`{"archived":true}`))
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.archiveSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.True(result.Archived)
}

func (s *SessionAuthzSuite) TestArchiveSession_ExternalAgentStopsDesktop() {
	session := &types.Session{
		ID:    "ses_external",
		Owner: s.userID,
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
		},
	}
	executor := external_agent.NewMockExecutor(s.ctrl)
	s.server.externalAgentExecutor = executor

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated types.Session) (*types.Session, error) {
			s.True(updated.Archived)
			return &updated, nil
		},
	)

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/"+session.ID+"/archive", strings.NewReader(`{"archived":true}`))
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.archiveSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.True(result.Archived)
}

func (s *SessionAuthzSuite) TestArchiveSession_StopFailureDoesNotArchive() {
	session := &types.Session{
		ID:    "ses_external",
		Owner: s.userID,
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
		},
	}
	executor := external_agent.NewMockExecutor(s.ctrl)
	s.server.externalAgentExecutor = executor

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(errors.New("hydra disconnected"))

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/"+session.ID+"/archive", strings.NewReader(`{"archived":true}`))
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.archiveSession(httptest.NewRecorder(), req)

	s.Nil(result)
	s.Require().NotNil(httpErr)
	s.Equal(http.StatusInternalServerError, httpErr.StatusCode)
	s.False(session.Archived)
}

func (s *SessionAuthzSuite) TestArchiveSession_OrgAgentDoesNotStopSharedSandbox() {
	session := &types.Session{
		ID:             "ses_org_agent",
		Owner:          s.userID,
		OrganizationID: s.orgID,
		ParentApp:      "app_org_agent",
		Metadata: types.SessionMetadata{
			AgentType: "zed_external",
		},
	}
	executor := external_agent.NewMockExecutor(s.ctrl)
	s.server.externalAgentExecutor = executor
	orgStore := memory.New()
	s.Require().NoError(orgStore.Nodes.Create(context.Background(), orgchart.Node{
		ID:             "worker",
		OrganizationID: s.orgID,
		AgentID:        session.ParentApp,
	}))
	s.server.helixOrg = &helixOrgHandlers{store: orgStore}

	s.store.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().UpdateSession(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, updated types.Session) (*types.Session, error) {
			s.True(updated.Archived)
			return &updated, nil
		},
	)

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/"+session.ID+"/archive", strings.NewReader(`{"archived":true}`))
	req = req.WithContext(s.authCtx)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})

	result, httpErr := s.server.archiveSession(httptest.NewRecorder(), req)

	s.Nil(httpErr)
	s.Require().NotNil(result)
	s.True(result.Archived)
}

// -----------------------------------------------------------------------------
// listSessions tests
// -----------------------------------------------------------------------------

// Helper to assert listSessions error is an HTTPError with expected status code
func assertHTTPError(s *SessionAuthzSuite, err error, expectedStatus int) {
	s.Require().Error(err)
	httpErr, ok := err.(*system.HTTPError)
	s.Require().True(ok, "expected *system.HTTPError, got %T", err)
	s.Equal(expectedStatus, httpErr.StatusCode)
}

// 1. User lists personal sessions (no org)
func (s *SessionAuthzSuite) TestListSessions_OwnerNoOrg() {
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
	}).Return([]*types.Session{
		{ID: "ses_1", Owner: s.userID, Name: "test"},
	}, int64(1), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions", http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
	s.Equal(int64(1), result.TotalCount)
}

func (s *SessionAuthzSuite) TestListSessions_UsesCurrentAgentRuntimeAndModel() {
	session := &types.Session{
		ID:        "ses_org_agent",
		Owner:     s.userID,
		ParentApp: "app_org_agent",
		ModelName: "llama3:instruct",
		Metadata: types.SessionMetadata{
			AgentType:        string(types.AgentTypeZedExternal),
			CodeAgentRuntime: types.CodeAgentRuntimeZedAgent,
		},
	}
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
	}).Return([]*types.Session{session}, int64(1), nil)
	s.store.EXPECT().GetApp(gomock.Any(), session.ParentApp).Return(&types.App{
		ID: session.ParentApp,
		Config: types.AppConfig{Helix: types.AppHelixConfig{Assistants: []types.AssistantConfig{{
			AgentType:               types.AgentTypeZedExternal,
			CodeAgentRuntime:        types.CodeAgentRuntimeCodexCLI,
			CodeAgentCredentialType: types.CodeAgentCredentialTypeSubscription,
			Model:                   "gpt-5.6-luna",
		}}}},
	}, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", http.NoBody).WithContext(s.authCtx)
	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().Len(result.Sessions, 1)
	s.Equal(types.CodeAgentRuntimeCodexCLI, result.Sessions[0].Metadata.CodeAgentRuntime)
	s.Equal("gpt-5.6-luna", result.Sessions[0].ModelName)
}

func (s *SessionAuthzSuite) TestListSessions_IncludeExternalAgents() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:                 s.userID,
		OrganizationID:        s.orgID,
		Page:                  0,
		PerPage:               50,
		IncludeExternalAgents: true,
		ExcludeArchived:       true,
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&include_external_agents=true", http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
}

func (s *SessionAuthzSuite) TestListSessions_ProjectChatScope() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:                 s.userID,
		OrganizationID:        s.orgID,
		Page:                  0,
		PerPage:               7,
		ProjectID:             "prj_123",
		ProjectScope:          "project",
		SortBy:                "updated",
		IncludeExternalAgents: true,
		ExcludeArchived:       true,
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/sessions?org_id="+s.orgID+"&project_id=prj_123&project_scope=project&sort=updated&page_size=7&include_external_agents=true",
		http.NoBody,
	)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
}

// Archiving is only reversible if the archived rows can be listed back.
func (s *SessionAuthzSuite) TestListSessions_ArchivedOnly() {
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: false,
		ArchivedOnly:    true,
	}).Return([]*types.Session{
		{ID: "ses_archived", Owner: s.userID, Archived: true},
	}, int64(1), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?archived=true", http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
	s.Require().Len(result.Sessions, 1)
	s.True(result.Sessions[0].Archived)
}

// 2. User is owner and org member, lists org sessions
func (s *SessionAuthzSuite) TestListSessions_OwnerInOrg() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		OrganizationID:  s.orgID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
	}).Return([]*types.Session{
		{ID: "ses_1", Owner: s.userID, OrganizationID: s.orgID, Name: "org session"},
	}, int64(1), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID, http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
	s.Equal(int64(1), result.TotalCount)
}

// 3. User is the org owner, lists org sessions
func (s *SessionAuthzSuite) TestListSessions_OrgOwner() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleOwner,
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		OrganizationID:  s.orgID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID, http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
}

// 4. User is org member (not owner) - listing only requires org membership, so this succeeds.
// Per-session project-level RBAC is enforced on get/delete/update, not on list.
func (s *SessionAuthzSuite) TestListSessions_OrgMemberCanList() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           types.OrganizationRoleMember,
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		OrganizationID:  s.orgID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID, http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().NotNil(result)
}

// 6. User is not a member of the org
func (s *SessionAuthzSuite) TestListSessions_NotOrgMemberDenied() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(nil, store.ErrNotFound)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID, http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	// A non-member gets the same 404 as for an org that does not exist.
	s.Nil(result)
	assertHTTPError(s, err, http.StatusNotFound)
}

// -----------------------------------------------------------------------------
// validateSessionProviderRef tests — the fence that stops a previously-selected
// pe_… ID from leaking across an org switch on session create/update.
// -----------------------------------------------------------------------------

type SessionProviderRefValidationSuite struct {
	suite.Suite

	ctrl   *gomock.Controller
	store  *store.MockStore
	server *HelixAPIServer

	userID string
	orgID  string
}

func TestSessionProviderRefValidationSuite(t *testing.T) {
	suite.Run(t, new(SessionProviderRefValidationSuite))
}

func (s *SessionProviderRefValidationSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.server = &HelixAPIServer{
		Cfg:              &config.ServerConfig{},
		Store:            s.store,
		sessionResources: sessionresources.New(s.T().TempDir(), "test"),
	}
	s.userID = "user_123"
	s.orgID = "org_session"
}

func (s *SessionProviderRefValidationSuite) TestEmptyRef_NoLookup() {
	// No DB call should happen for the empty-string case.
	err := s.server.validateSessionProviderRef(context.Background(), "", s.orgID, s.userID)
	s.NoError(err)
}

func (s *SessionProviderRefValidationSuite) TestNonPeRef_NoLookup() {
	// Env-baked global names (e.g. "openai") are accepted without a DB roundtrip;
	// runtime resolves them on the inference path.
	err := s.server.validateSessionProviderRef(context.Background(), "openai", s.orgID, s.userID)
	s.NoError(err)
}

func (s *SessionProviderRefValidationSuite) TestPeRef_GlobalEndpoint_OK() {
	peID := system.ProviderEndpointPrefix + "01abc"
	s.store.EXPECT().GetProviderEndpoint(gomock.Any(), &store.GetProviderEndpointsQuery{ID: peID}).
		Return(&types.ProviderEndpoint{
			ID:           peID,
			Owner:        "someone_else",
			EndpointType: types.ProviderEndpointTypeGlobal,
		}, nil)

	err := s.server.validateSessionProviderRef(context.Background(), peID, s.orgID, s.userID)
	s.NoError(err)
}

func (s *SessionProviderRefValidationSuite) TestPeRef_OwnedByOrg_OK() {
	peID := system.ProviderEndpointPrefix + "01abc"
	s.store.EXPECT().GetProviderEndpoint(gomock.Any(), &store.GetProviderEndpointsQuery{ID: peID}).
		Return(&types.ProviderEndpoint{
			ID:           peID,
			Owner:        s.orgID,
			EndpointType: types.ProviderEndpointTypeUser,
		}, nil)

	err := s.server.validateSessionProviderRef(context.Background(), peID, s.orgID, s.userID)
	s.NoError(err)
}

func (s *SessionProviderRefValidationSuite) TestPeRef_OwnedByUser_OK() {
	peID := system.ProviderEndpointPrefix + "01abc"
	s.store.EXPECT().GetProviderEndpoint(gomock.Any(), &store.GetProviderEndpointsQuery{ID: peID}).
		Return(&types.ProviderEndpoint{
			ID:           peID,
			Owner:        s.userID,
			EndpointType: types.ProviderEndpointTypeUser,
		}, nil)

	// Org-less personal session — userID match is enough.
	err := s.server.validateSessionProviderRef(context.Background(), peID, "", s.userID)
	s.NoError(err)
}

func (s *SessionProviderRefValidationSuite) TestPeRef_CrossOrg_Rejected() {
	// Reproduces the prime bug: a pe_… ID from a previously-active org leaks
	// into a session being created in a different org. We must reject before
	// the row is persisted, not let inference fail later with a cryptic
	// "no client found" error.
	peID := system.ProviderEndpointPrefix + "01ola"
	s.store.EXPECT().GetProviderEndpoint(gomock.Any(), &store.GetProviderEndpointsQuery{ID: peID}).
		Return(&types.ProviderEndpoint{
			ID:           peID,
			Owner:        "org_ola",
			EndpointType: types.ProviderEndpointTypeUser,
		}, nil)

	err := s.server.validateSessionProviderRef(context.Background(), peID, "org_mola", s.userID)
	s.Require().Error(err)
	s.Contains(err.Error(), "not visible")
	s.Contains(err.Error(), peID)
}

func (s *SessionProviderRefValidationSuite) TestPeRef_NotFound_Rejected() {
	peID := system.ProviderEndpointPrefix + "01missing"
	s.store.EXPECT().GetProviderEndpoint(gomock.Any(), &store.GetProviderEndpointsQuery{ID: peID}).
		Return(nil, store.ErrNotFound)

	err := s.server.validateSessionProviderRef(context.Background(), peID, s.orgID, s.userID)
	s.Require().Error(err)
	s.Contains(err.Error(), "not found")
}

// -----------------------------------------------------------------------------
// listSessions?owner_id= — another member's sessions
// -----------------------------------------------------------------------------

func (s *SessionAuthzSuite) expectOrgLookupAndMembership(role types.OrganizationRole) {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{
		ID: s.orgID,
	}).Return(&types.Organization{ID: s.orgID}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         s.userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: s.orgID,
		UserID:         s.userID,
		Role:           role,
	}, nil).AnyTimes() // re-read per project by authorizeUserToProject
}

// A plain member only sees a colleague's sessions through projects they can
// read themselves: their own project and an org-members-access project, but
// not a private project owned by someone else.
func (s *SessionAuthzSuite) TestListSessions_OwnerID_MemberRestrictedToVisibleProjects() {
	colleagueID := "user_colleague"
	s.expectOrgLookupAndMembership(types.OrganizationRoleMember)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         colleagueID,
	}).Return(&types.OrganizationMembership{OrganizationID: s.orgID, UserID: colleagueID}, nil)
	s.store.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{
		OrganizationID: s.orgID,
	}).Return([]*types.Project{
		{ID: "prj_mine", OrganizationID: s.orgID, UserID: s.userID},
		{ID: "prj_shared", OrganizationID: s.orgID, UserID: colleagueID, Metadata: types.ProjectMetadata{OrgMembersAccess: true}},
		{ID: "prj_private", OrganizationID: s.orgID, UserID: colleagueID},
	}, nil)
	// prj_private falls through to RBAC, which finds no teams or grants.
	s.store.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return([]*types.Team{}, nil)
	s.store.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return([]*types.AccessGrant{}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:              colleagueID,
		OwnerType:          types.OwnerTypeUser,
		OrganizationID:     s.orgID,
		Page:               0,
		PerPage:            50,
		ExcludeArchived:    true,
		RestrictToProjects: true,
		ProjectIDs:         []string{"prj_mine", "prj_shared"},
	}).Return([]*types.Session{{ID: "ses_theirs", Owner: colleagueID}}, int64(1), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&owner_id="+colleagueID, http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.NoError(err)
	s.Require().Len(result.Sessions, 1)
	s.Equal("ses_theirs", result.Sessions[0].SessionID)
	s.Equal(colleagueID, result.Sessions[0].Owner)
}

// An org owner sees a colleague's work in every project, but still only
// project work: chats outside any project are personal.
func (s *SessionAuthzSuite) TestListSessions_OwnerID_OrgOwnerBoundedToAllProjects() {
	colleagueID := "user_colleague"
	s.expectOrgLookupAndMembership(types.OrganizationRoleOwner)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         colleagueID,
	}).Return(&types.OrganizationMembership{OrganizationID: s.orgID, UserID: colleagueID}, nil)
	s.store.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{
		OrganizationID: s.orgID,
	}).Return([]*types.Project{
		{ID: "prj_a", OrganizationID: s.orgID, UserID: colleagueID},
		{ID: "prj_b", OrganizationID: s.orgID, UserID: "user_other"},
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:              colleagueID,
		OwnerType:          types.OwnerTypeUser,
		OrganizationID:     s.orgID,
		Page:               0,
		PerPage:            50,
		ExcludeArchived:    true,
		RestrictToProjects: true,
		ProjectIDs:         []string{"prj_a", "prj_b"},
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&owner_id="+colleagueID, http.NoBody)
	req = req.WithContext(s.authCtx)

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	s.NoError(err)
}

// A sandbox's session key belongs to an org owner but is scoped to one
// project; through it the agent must not reach a colleague's other work.
func (s *SessionAuthzSuite) TestListSessions_OwnerID_ProjectScopedKeyStaysInItsProject() {
	colleagueID := "user_colleague"
	s.expectOrgLookupAndMembership(types.OrganizationRoleOwner)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         colleagueID,
	}).Return(&types.OrganizationMembership{OrganizationID: s.orgID, UserID: colleagueID}, nil)
	s.store.EXPECT().ListProjects(gomock.Any(), &store.ListProjectsQuery{
		OrganizationID: s.orgID,
	}).Return([]*types.Project{
		{ID: "prj_a", OrganizationID: s.orgID, UserID: colleagueID},
		{ID: "prj_b", OrganizationID: s.orgID, UserID: "user_other"},
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:              colleagueID,
		OwnerType:          types.OwnerTypeUser,
		OrganizationID:     s.orgID,
		Page:               0,
		PerPage:            50,
		ExcludeArchived:    true,
		RestrictToProjects: true,
		ProjectIDs:         []string{"prj_b"},
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&owner_id="+colleagueID, http.NoBody)
	req = req.WithContext(setRequestUser(context.Background(), types.User{ID: s.userID, ProjectID: "prj_b"}))

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	s.NoError(err)
}

func (s *SessionAuthzSuite) TestListSessions_OwnerID_NotAMember() {
	s.expectOrgLookupAndMembership(types.OrganizationRoleOwner)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: s.orgID,
		UserID:         "user_stranger",
	}).Return(nil, store.ErrNotFound)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&owner_id=user_stranger", http.NoBody)
	req = req.WithContext(s.authCtx)

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	assertHTTPError(s, err, http.StatusNotFound)
}

func (s *SessionAuthzSuite) TestListSessions_OwnerID_RequiresOrg() {
	req := httptest.NewRequest("GET", "/api/v1/sessions?owner_id=user_colleague", http.NoBody)
	req = req.WithContext(s.authCtx)

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	assertHTTPError(s, err, http.StatusBadRequest)
}

// owner_id equal to the caller is the ordinary personal listing.
func (s *SessionAuthzSuite) TestListSessions_OwnerID_SelfIsPlainListing() {
	s.expectOrgLookupAndMembership(types.OrganizationRoleMember)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		OrganizationID:  s.orgID,
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&owner_id="+s.userID, http.NoBody)
	req = req.WithContext(s.authCtx)

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	s.NoError(err)
}

// -----------------------------------------------------------------------------
// listSessions?all_members=true — every member's chats in one project
// -----------------------------------------------------------------------------

func (s *SessionAuthzSuite) TestListSessions_AllMembers_ProjectAccessDropsOwnerFilter() {
	s.expectOrgLookupAndMembership(types.OrganizationRoleMember)
	s.store.EXPECT().GetProject(gomock.Any(), "prj_shared").Return(&types.Project{
		ID:             "prj_shared",
		OrganizationID: s.orgID,
		UserID:         "user_other",
		Metadata:       types.ProjectMetadata{OrgMembersAccess: true},
	}, nil)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:           s.userID,
		OrganizationID:  s.orgID,
		ProjectID:       "prj_shared",
		ProjectScope:    "project",
		Page:            0,
		PerPage:         50,
		ExcludeArchived: true,
		AnyOwner:        true,
	}).Return([]*types.Session{{ID: "ses_theirs", Owner: "user_other"}}, int64(1), nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&project_id=prj_shared&project_scope=project&all_members=true", http.NoBody)
	req = req.WithContext(s.authCtx)

	result, err := s.server.listSessions(httptest.NewRecorder(), req)
	s.NoError(err)
	s.Require().Len(result.Sessions, 1)
	s.Equal("user_other", result.Sessions[0].Owner)
}

func (s *SessionAuthzSuite) TestListSessions_AllMembers_RequiresProjectScope() {
	s.expectOrgLookupAndMembership(types.OrganizationRoleMember)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&all_members=true", http.NoBody)
	req = req.WithContext(s.authCtx)

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	assertHTTPError(s, err, http.StatusBadRequest)
}

func (s *SessionAuthzSuite) TestListSessions_AllMembers_DeniedWithoutProjectAccess() {
	s.expectOrgLookupAndMembership(types.OrganizationRoleMember)
	s.store.EXPECT().GetProject(gomock.Any(), "prj_private").Return(&types.Project{
		ID:             "prj_private",
		OrganizationID: s.orgID,
		UserID:         "user_other",
	}, nil)
	s.store.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return([]*types.Team{}, nil)
	s.store.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return([]*types.AccessGrant{}, nil)

	req := httptest.NewRequest("GET", "/api/v1/sessions?org_id="+s.orgID+"&project_id=prj_private&project_scope=project&all_members=true", http.NoBody)
	req = req.WithContext(s.authCtx)

	_, err := s.server.listSessions(httptest.NewRecorder(), req)
	assertHTTPError(s, err, http.StatusForbidden)
}

// ?external_agent_id= narrows the caller's own scope to one agent connection
// and the summaries carry the connection id back.
func (s *SessionAuthzSuite) TestListSessions_ExternalAgentIDFilter() {
	s.expectOrgLookupAndMembership(types.OrganizationRoleMember)
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:                 s.userID,
		OrganizationID:        s.orgID,
		PerPage:               50,
		IncludeExternalAgents: true,
		ExternalAgentID:       "ses_conn",
		ExcludeArchived:       true,
	}).Return([]*types.Session{{
		ID: "ses_child", Owner: s.userID, OrganizationID: s.orgID,
		Metadata: types.SessionMetadata{ExternalAgentID: "ses_conn"},
	}}, int64(1), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?org_id="+s.orgID+"&external_agent_id=ses_conn", http.NoBody).WithContext(s.authCtx)
	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.Require().NoError(err)
	s.Require().Len(result.Sessions, 1)
	s.Equal("ses_conn", result.Sessions[0].Metadata.ExternalAgentID)
}

// Tenant B naming tenant A's org to enumerate A's sessions by connection id
// is refused before the store is queried (no ListSessions expectation).
func (s *SessionAuthzSuite) TestListSessions_ExternalAgentIDCannotReachAnotherOrg() {
	s.store.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_a"}).
		Return(&types.Organization{ID: "org_a"}, nil)
	s.store.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: "org_a", UserID: s.userID,
	}).Return(nil, store.ErrNotFound)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?org_id=org_a&external_agent_id=ses_conn_a", http.NoBody).WithContext(s.authCtx)
	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.Nil(result)
	assertHTTPError(s, err, http.StatusNotFound)
}

// Without an org the filter still runs inside the caller's personal scope:
// the owner clause stays, so another user's connection id matches nothing.
func (s *SessionAuthzSuite) TestListSessions_ExternalAgentIDKeepsOwnerScope() {
	s.store.EXPECT().ListSessions(gomock.Any(), store.ListSessionsQuery{
		Owner:                 s.userID,
		PerPage:               50,
		IncludeExternalAgents: true,
		ExternalAgentID:       "ses_someone_elses",
		ExcludeArchived:       true,
	}).Return([]*types.Session{}, int64(0), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions?external_agent_id=ses_someone_elses", http.NoBody).WithContext(s.authCtx)
	result, err := s.server.listSessions(httptest.NewRecorder(), req)

	s.Require().NoError(err)
	s.Empty(result.Sessions)
}

// Session get returns the full session, whose config carries the connection id.
func TestSessionJSONCarriesExternalAgentID(t *testing.T) {
	raw, err := json.Marshal(types.Session{ID: "ses_child", Metadata: types.SessionMetadata{ExternalAgentID: "ses_conn"}})
	require.NoError(t, err)
	var decoded struct {
		Config struct {
			ExternalAgentID string `json:"external_agent_id"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, "ses_conn", decoded.Config.ExternalAgentID)
}
