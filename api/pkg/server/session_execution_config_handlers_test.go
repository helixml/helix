package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/gorilla/mux"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/model"
	"github.com/helixml/helix/api/pkg/openai"
	"github.com/helixml/helix/api/pkg/openai/manager"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/store/memorystore"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

type failCreateInteractionStore struct {
	store.Store
	resetCalled bool
}

func (s *failCreateInteractionStore) CreateInteraction(context.Context, *types.Interaction) (*types.Interaction, error) {
	return nil, errors.New("write failed")
}

func (s *failCreateInteractionStore) ResetCrashedPromptsForSession(context.Context, string) (int, error) {
	s.resetCalled = true
	return 0, nil
}

type configRecoveryStore struct {
	store.Store
	resetCount       int
	resetErr         error
	recoverErrors    []error
	getSessionErrors []error
	activationErrors []error
	updateErrors     []error
	drained          chan struct{}
}

func (s *configRecoveryStore) ResetCrashedPromptsForSession(context.Context, string) (int, error) {
	return s.resetCount, s.resetErr
}

func (s *configRecoveryStore) GetAnyPendingPrompt(context.Context, string) (*types.PromptHistoryEntry, error) {
	close(s.drained)
	return nil, nil
}

func (s *configRecoveryStore) RecoverFailedPrompt(ctx context.Context, sessionID, promptID, interactionID string) (bool, error) {
	if len(s.recoverErrors) > 0 {
		err := s.recoverErrors[0]
		s.recoverErrors = s.recoverErrors[1:]
		if err != nil {
			return false, err
		}
	}
	return s.Store.RecoverFailedPrompt(ctx, sessionID, promptID, interactionID)
}

func (s *configRecoveryStore) GetSession(ctx context.Context, sessionID string) (*types.Session, error) {
	if len(s.getSessionErrors) > 0 {
		err := s.getSessionErrors[0]
		s.getSessionErrors = s.getSessionErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	return s.Store.GetSession(ctx, sessionID)
}

func (s *configRecoveryStore) GetLatestActivationPromptHistoryEntry(ctx context.Context, sessionID string) (*types.PromptHistoryEntry, error) {
	if len(s.activationErrors) > 0 {
		err := s.activationErrors[0]
		s.activationErrors = s.activationErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	return s.Store.GetLatestActivationPromptHistoryEntry(ctx, sessionID)
}

func (s *configRecoveryStore) UpdateSession(ctx context.Context, session types.Session) (*types.Session, error) {
	if len(s.updateErrors) > 0 {
		err := s.updateErrors[0]
		s.updateErrors = s.updateErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	return s.Store.UpdateSession(ctx, session)
}

func seedCodingAgent(mem *memorystore.MemoryStore, id, provider, model string) {
	mem.SeedApp(&types.App{
		ID:        id,
		Owner:     "user_a",
		AgentKind: types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Name: id,
			Assistants: []types.AssistantConfig{{
				AgentType:               types.AgentTypeZedExternal,
				CodeAgentRuntime:        types.CodeAgentRuntimeZedAgent,
				GenerationModelProvider: provider,
				GenerationModel:         model,
			}},
		}},
	})
}

// newOrgChatSession is an org bot / project chat session: an external coding
// agent with no SpecTask behind it, so it owns its own configuration.
func newOrgChatSession(owner string) *types.Session {
	session := newTestParentSession(owner)
	session.Metadata.SpecTaskID = ""
	session.Metadata.SessionRole = "exploratory"
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeZedAgent
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeZedAgent.ZedAgentName()
	return session
}

func seedFailedOrgBotStartup(t *testing.T, mem *memorystore.MemoryStore, session *types.Session, promptStatus string) string {
	t.Helper()
	ctx := context.Background()
	promptID := "prompt_activation_chief"
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: promptID, SessionID: session.ID, UserID: session.Owner, Status: promptStatus,
	}))
	now := time.Now()
	for _, interaction := range []*types.Interaction{
		{ID: "int_failed", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: promptID, Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute),
			State: types.InteractionStateError, Error: "Agent startup failed: failed to fetch config: status 422: provider disabled"},
		{ID: "int_waiting", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: promptID, Created: now, Updated: now, State: types.InteractionStateWaiting},
	} {
		_, err := mem.CreateInteraction(ctx, interaction)
		require.NoError(t, err)
	}
	return promptID
}

func callGetSessionExecutionConfig(t *testing.T, srv *HelixAPIServer, user types.User, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+sessionID+"/execution-config", http.NoBody)
	req = mux.SetURLVars(req, map[string]string{"id": sessionID})
	req = req.WithContext(setRequestUser(req.Context(), user))
	rr := httptest.NewRecorder()
	srv.getSessionExecutionConfig(rr, req)
	return rr
}

func callUpdateSessionExecutionConfig(
	t *testing.T,
	srv *HelixAPIServer,
	user types.User,
	sessionID string,
	body types.SessionExecutionConfigUpdateRequest,
) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/"+sessionID+"/execution-config", bytes.NewReader(raw))
	req = mux.SetURLVars(req, map[string]string{"id": sessionID})
	req = req.WithContext(setRequestUser(req.Context(), user))
	rr := httptest.NewRecorder()
	srv.updateSessionExecutionConfig(rr, req)
	return rr
}

func TestGetSessionExecutionConfigReportsSessionOverrides(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.CodeAgentOverrides = &types.CodeAgentOverrides{
		ProviderRef:     "openai",
		Model:           "gpt-5",
		ReasoningEffort: "high",
	}
	seedParentWithInteractions(t, mem, session, 1)

	rr := callGetSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var config types.AgentExecutionConfig
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &config))
	assert.True(t, config.AgentAvailable)
	assert.Equal(t, "app_parent", config.AgentID)
	// The session's overrides win over the agent's own model selection.
	assert.Equal(t, "openai", config.ProviderRef)
	assert.Equal(t, "gpt-5", config.Model)
	assert.Equal(t, "high", config.ReasoningEffort)
	// ...and are echoed so the composer can round-trip an edit.
	require.NotNil(t, config.CodeAgentOverrides)
	assert.Equal(t, "gpt-5", config.CodeAgentOverrides.Model)
}

func TestGetSessionExecutionConfigReportsOwnedConfig(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.CodeAgentConfig = &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "anthropic",
		Model:          "claude-sonnet-4-7",
	}
	seedParentWithInteractions(t, mem, session, 1)

	rr := callGetSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var config types.AgentExecutionConfig
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &config))
	assert.Equal(t, "app_parent", config.AgentID)
	assert.Equal(t, types.CodeAgentRuntimeOpenCode, config.Runtime)
	require.NotNil(t, config.CodeAgentConfig)
	assert.Equal(t, "claude-sonnet-4-7", config.CodeAgentConfig.Model)
}

func TestUpdateSessionExecutionConfigPersistsCompleteConfigAndKeepsAgent(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.CodeAgentOverrides = &types.CodeAgentOverrides{ReasoningEffort: "low"}
	seedParentWithInteractions(t, mem, session, 1)

	config := &types.CodeAgentExecutionConfig{
		Runtime:         types.CodeAgentRuntimeOpenCode,
		CredentialType:  types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:     "anthropic",
		Model:           "claude-sonnet-4-7",
		ReasoningEffort: "high",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, "app_parent", updated.ParentApp, "the Helix Agent still owns instructions and tools")
	assert.Equal(t, config, updated.Metadata.CodeAgentConfig)
	assert.Nil(t, updated.Metadata.CodeAgentOverrides)
	assert.Equal(t, types.CodeAgentRuntimeOpenCode, updated.Metadata.CodeAgentRuntime)
}

func TestUpdateSessionExecutionConfigRepairsStaleRuntimeForIdenticalConfig(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	config := &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "anthropic",
		Model:          "claude-sonnet-4-7",
	}
	session := newOrgChatSession("user_a")
	session.Metadata.CodeAgentConfig = config
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeZedAgent
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeZedAgent.ZedAgentName()
	session.Metadata.ZedThreadID = "thread_from_zed"
	seedParentWithInteractions(t, mem, session, 1)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, types.CodeAgentRuntimeOpenCode, updated.Metadata.CodeAgentRuntime)
	assert.Equal(t, types.CodeAgentRuntimeOpenCode.ZedAgentName(), updated.Metadata.ZedAgentName)
	assert.Empty(t, updated.Metadata.ZedThreadID)
}

func TestCodeAgentConfigValidationDiscoversSelectedProviderOnColdCache(t *testing.T) {
	tests := []struct {
		name           string
		configured     []string
		discovered     []types.OpenAIModel
		discoveryErr   error
		model          string
		wantValidation bool
	}{
		{
			name:           "rejects configured qwen absent from successful discovery",
			configured:     []string{"glm-5.3-flash", "qwen3.8-flash-next"},
			discovered:     []types.OpenAIModel{{ID: "glm-5.3-flash", Enabled: true}},
			model:          "qwen3.8-flash-next",
			wantValidation: false,
		},
		{
			name:           "admits discovered model",
			configured:     []string{"glm-5.3-flash", "qwen3.8-flash-next"},
			discovered:     []types.OpenAIModel{{ID: "glm-5.3-flash", Enabled: true}},
			model:          "bunker/glm-5.3-flash",
			wantValidation: true,
		},
		{
			name:           "admits static model when discovery unsupported",
			configured:     []string{"glm-5.3-flash"},
			discoveryErr:   errors.New("404 not found"),
			model:          "glm-5.3-flash",
			wantValidation: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, mem := newForkTestServer(t)
			ctrl := gomock.NewController(t)
			providerManager := manager.NewMockProviderManager(ctrl)
			providerClient := openai.NewMockClient(ctrl)
			modelInfoProvider := model.NewMockModelInfoProvider(ctrl)
			cache, err := ristretto.NewCache(&ristretto.Config[string, string]{NumCounters: 1e3, MaxCost: 1 << 20, BufferItems: 64})
			require.NoError(t, err)
			defer cache.Close()
			srv.providerManager = providerManager
			srv.modelInfoProvider = modelInfoProvider
			srv.cache = cache

			endpoint := &types.ProviderEndpoint{
				ID: "pe_bunker", Name: "bunker", Owner: "user_a", BaseURL: "https://bunker.local", Models: tt.configured,
			}
			providerManager.EXPECT().ListProviderEndpoints(gomock.Any(), "user_a").Return([]*types.ProviderEndpoint{endpoint}, nil)
			providerManager.EXPECT().GetClient(gomock.Any(), gomock.Any()).Return(providerClient, nil)
			providerClient.EXPECT().ListModels(gomock.Any()).Return(tt.discovered, tt.discoveryErr)
			modelInfoProvider.EXPECT().GetModelInfo(gomock.Any(), gomock.Any()).Return(nil, errors.New("not found")).AnyTimes()

			config := &types.CodeAgentExecutionConfig{
				Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
				ProviderRef: endpoint.ID, Model: tt.model,
			}
			if tt.wantValidation {
				require.NoError(t, srv.validateCodeAgentExecutionConfig(context.Background(), config, "user_a", "user_a", ""))
				return
			}

			seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
			session := newOrgChatSession("user_a")
			seedParentWithInteractions(t, mem, session, 1)
			waiting, err := mem.CreateInteraction(context.Background(), &types.Interaction{
				SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
				State: types.InteractionStateWaiting,
			})
			require.NoError(t, err)

			rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
				types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})

			require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
			require.Contains(t, rr.Body.String(), "not currently available")
			unchanged, err := mem.GetInteraction(context.Background(), waiting.ID)
			require.NoError(t, err)
			require.Equal(t, types.InteractionStateWaiting, unchanged.State)
			stored, err := mem.GetSession(context.Background(), session.ID)
			require.NoError(t, err)
			require.Nil(t, stored.Metadata.CodeAgentConfig)
		})
	}
}

func TestUpdateSessionExecutionConfigRetriesCrashedPrompts(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	seedParentWithInteractions(t, mem, session, 1)
	recovery := &configRecoveryStore{Store: mem, resetCount: 1, drained: make(chan struct{})}
	srv.Store = recovery

	config := &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "anthropic",
		Model:          "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("crashed prompt queue was not retried")
	}
}

func TestUpdateSessionExecutionConfigNudgesResetPromptWhenLaterRecoveryFails(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.AutoRestartOnCrash = true
	config := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	session.Metadata.CodeAgentConfig = config
	seedParentWithInteractions(t, mem, session, 1)
	recovery := &configRecoveryStore{
		Store: mem, resetCount: 1,
		activationErrors: []error{errors.New("database unavailable")},
		drained:          make(chan struct{}),
	}
	srv.Store = recovery

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "database unavailable")
	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("reset prompt queue was not nudged after later recovery failed")
	}
}

func TestUpdateSessionExecutionConfigRetriesProviderFailedActivation(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "promoter"
	session.Metadata.AutoRestartOnCrash = true
	session.Metadata.Recovery = &types.ProviderRecovery{PromptID: "prompt_activation_promoter", InteractionID: "int_promoter"}
	seedParentWithInteractions(t, mem, session, 1)
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: "prompt_activation_promoter", SessionID: session.ID, UserID: session.Owner, Status: "sent",
	}))
	_, err := mem.CreateInteraction(ctx, &types.Interaction{
		ID: "int_promoter", SessionID: session.ID, UserID: session.Owner, PromptID: "prompt_activation_promoter",
		State: types.InteractionStateError,
		Error: `agent turn aborted: Internal error: Internal Server Error: Post "https://node06.lukemarsden.net/v1/chat/completions": dial tcp 212.82.90.212:443: i/o timeout: { "service": "session", "errorName": "APIError" }`,
	})
	require.NoError(t, err)
	recovery := &configRecoveryStore{Store: mem, drained: make(chan struct{})}
	srv.Store = recovery

	config := &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "anthropic",
		Model:          "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("provider-failed activation queue was not retried")
	}
	prompt, err := mem.GetPromptHistoryEntry(ctx, "prompt_activation_promoter")
	require.NoError(t, err)
	require.Equal(t, "pending", prompt.Status)
	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Nil(t, updated.Metadata.Recovery)
}

func TestUpdateSessionExecutionConfigRecoversDisconnectedOrgBotStartupFailure(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.AutoRestartOnCrash = true
	session.Metadata.ExternalAgentStatus = "running"
	target := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	session.Metadata.CodeAgentConfig = target
	session.Metadata.CodeAgentRuntime = target.Runtime
	session.Metadata.ZedAgentName = target.Runtime.ZedAgentName()
	seedParentWithInteractions(t, mem, session, 1)
	promptID := "prompt_activation_chief"
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: promptID, SessionID: session.ID, UserID: session.Owner, Status: "sending",
	}))
	now := time.Now()
	_, err := mem.CreateInteraction(ctx, &types.Interaction{
		ID: "int_startup_failed", SessionID: session.ID, UserID: session.Owner,
		GenerationID: session.GenerationID, PromptID: promptID,
		Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute),
		State: types.InteractionStateError,
		Error: `Agent startup failed: failed to fetch config: status 422: provider "pe_old" is not enabled for coding-agent runtime "opencode" in this organization`,
	})
	require.NoError(t, err)
	waiting, err := mem.CreateInteraction(ctx, &types.Interaction{
		ID: "int_startup_retry", SessionID: session.ID, UserID: session.Owner,
		GenerationID: session.GenerationID, PromptID: promptID,
		Created: now, Updated: now, State: types.InteractionStateWaiting,
	})
	require.NoError(t, err)
	recovery := &configRecoveryStore{Store: mem, drained: make(chan struct{})}
	srv.Store = recovery

	gomock.InOrder(
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).DoAndReturn(func(ctx context.Context, sessionID string) error {
			stopped, err := mem.GetSession(ctx, sessionID)
			require.NoError(t, err)
			stopped.Metadata.ExternalAgentStatus = "stopped"
			stopped.Metadata.PausedScreenshotPath = "/data/screenshots/chief.png"
			_, err = mem.UpdateSession(ctx, *stopped)
			return err
		}),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
	)
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: target})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var response types.SessionExecutionConfigUpdateResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
	assert.False(t, response.AgentThreadRestarted)
	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, session.ID, updated.ID)
	require.Equal(t, target, updated.Metadata.CodeAgentConfig)
	require.Equal(t, "stopped", updated.Metadata.ExternalAgentStatus)
	require.Equal(t, "/data/screenshots/chief.png", updated.Metadata.PausedScreenshotPath)
	settled, err := mem.GetInteraction(ctx, waiting.ID)
	require.NoError(t, err)
	require.Equal(t, types.InteractionStateError, settled.State)
	require.Equal(t, externalAgentStoppedTurnError, settled.Error)
	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("recovered activation prompt queue was not retried")
	}
	prompt, err := mem.GetPromptHistoryEntry(ctx, promptID)
	require.NoError(t, err)
	require.Equal(t, "pending", prompt.Status)
}

func TestUpdateSessionExecutionConfigDoesNotSaveWhenFailedDesktopCannotStop(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.ExternalAgentStatus = "running"
	oldConfig := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "pe_old", Model: "glm-old",
	}
	session.Metadata.CodeAgentConfig = oldConfig
	seedParentWithInteractions(t, mem, session, 1)
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: "prompt_activation_chief", SessionID: session.ID, UserID: session.Owner, Status: "sending",
	}))
	now := time.Now()
	for _, interaction := range []*types.Interaction{
		{ID: "int_failed", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: "prompt_activation_chief", Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute),
			State: types.InteractionStateError, Error: "Agent startup failed: failed to fetch config: status 422: provider disabled"},
		{ID: "int_waiting", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: "prompt_activation_chief", Created: now, Updated: now, State: types.InteractionStateWaiting},
	} {
		_, err := mem.CreateInteraction(ctx, interaction)
		require.NoError(t, err)
	}
	gomock.InOrder(
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(errors.New("hydra disconnected")),
	)
	target := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: target})
	require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, oldConfig, updated.Metadata.CodeAgentConfig)
	stillWaiting, err := mem.GetInteraction(ctx, "int_waiting")
	require.NoError(t, err)
	require.Equal(t, types.InteractionStateWaiting, stillWaiting.State)
}

func TestUpdateSessionExecutionConfigRecoversStoppedStartupPromptWhenConfigSaveFails(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.ExternalAgentStatus = "running"
	oldConfig := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "pe_old", Model: "glm-old",
	}
	session.Metadata.CodeAgentConfig = oldConfig
	seedParentWithInteractions(t, mem, session, 1)
	promptID := seedFailedOrgBotStartup(t, mem, session, "sending")
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: "prompt_unaffected", SessionID: session.ID, UserID: session.Owner, Status: "sent",
	}))
	srv.Store = &configRecoveryStore{Store: mem, updateErrors: []error{errors.New("write failed")}}
	gomock.InOrder(
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(nil),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
	)
	target := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: target})
	require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "failed to save code-agent config: write failed")

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, oldConfig, updated.Metadata.CodeAgentConfig)
	recovered, err := mem.GetPromptHistoryEntry(ctx, promptID)
	require.NoError(t, err)
	require.Equal(t, "pending", recovered.Status)
	unaffected, err := mem.GetPromptHistoryEntry(ctx, "prompt_unaffected")
	require.NoError(t, err)
	require.Equal(t, "sent", unaffected.Status)
}

func TestUpdateSessionExecutionConfigRecoversStoppedStartupPromptWhenThreadSwitchFails(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.ExternalAgentStatus = "running"
	oldConfig := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "pe_old", Model: "glm-old",
	}
	session.Metadata.CodeAgentConfig = oldConfig
	seedParentWithInteractions(t, mem, session, 1)
	promptID := seedFailedOrgBotStartup(t, mem, session, "sent")
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: "prompt_unaffected", SessionID: session.ID, UserID: session.Owner, Status: "sending",
	}))
	srv.Store = &failCreateInteractionStore{Store: mem}
	gomock.InOrder(
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(nil),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
	)
	target := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: target})
	require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "write failed")

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, oldConfig, updated.Metadata.CodeAgentConfig)
	recovered, err := mem.GetPromptHistoryEntry(ctx, promptID)
	require.NoError(t, err)
	require.Equal(t, "pending", recovered.Status)
	unaffected, err := mem.GetPromptHistoryEntry(ctx, "prompt_unaffected")
	require.NoError(t, err)
	require.Equal(t, "sending", unaffected.Status)
}

func TestUpdateSessionExecutionConfigRetriesStartupPromptRecoveryWithoutAnotherSwitch(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.ExternalAgentStatus = "running"
	session.Metadata.CodeAgentConfig = &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "pe_old", Model: "glm-old",
	}
	seedParentWithInteractions(t, mem, session, 1)
	promptID := "prompt_activation_chief"
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: promptID, SessionID: session.ID, UserID: session.Owner, Status: "sending",
	}))
	now := time.Now()
	for _, interaction := range []*types.Interaction{
		{ID: "int_failed", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: promptID, Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute),
			State: types.InteractionStateError, Error: "Agent startup failed: failed to fetch config: status 422: provider disabled"},
		{ID: "int_waiting", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: promptID, Created: now, Updated: now, State: types.InteractionStateWaiting},
	} {
		_, err := mem.CreateInteraction(ctx, interaction)
		require.NoError(t, err)
	}
	recovery := &configRecoveryStore{
		Store: mem, recoverErrors: []error{errors.New("database unavailable")}, drained: make(chan struct{}),
	}
	srv.Store = recovery
	gomock.InOrder(
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(nil),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
	)
	target := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	request := types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: target}
	first := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID, request)
	require.Equal(t, http.StatusInternalServerError, first.Code, first.Body.String())
	for i, id := range []string{"int_extra_seed_1", "int_extra_seed_2"} {
		_, err := mem.CreateInteraction(ctx, &types.Interaction{
			ID: id, SessionID: session.ID, UserID: session.Owner,
			GenerationID: session.GenerationID, Trigger: types.InteractionTriggerForkSeed,
			Created: time.Now().Add(time.Duration(i) * time.Millisecond), Updated: time.Now(),
			State: types.InteractionStateComplete,
		})
		require.NoError(t, err)
	}

	second := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID, request)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("startup prompt queue was not retried after transient recovery failure")
	}
	prompt, err := mem.GetPromptHistoryEntry(ctx, promptID)
	require.NoError(t, err)
	require.Equal(t, "pending", prompt.Status)
}

func TestUpdateSessionExecutionConfigRetriesOfflineAfterPostStopReloadFailure(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	session.Metadata.ExternalAgentStatus = "running"
	oldConfig := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "pe_old", Model: "glm-old",
	}
	session.Metadata.CodeAgentConfig = oldConfig
	seedParentWithInteractions(t, mem, session, 1)
	promptID := "prompt_activation_chief"
	require.NoError(t, mem.CreatePromptHistoryEntry(ctx, &types.PromptHistoryEntry{
		ID: promptID, SessionID: session.ID, UserID: session.Owner, Status: "sending",
	}))
	now := time.Now()
	for _, interaction := range []*types.Interaction{
		{ID: "int_failed", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: promptID, Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute),
			State: types.InteractionStateError, Error: "Agent startup failed: failed to fetch config: status 422: provider disabled"},
		{ID: "int_waiting", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: promptID, Created: now, Updated: now, State: types.InteractionStateWaiting},
	} {
		_, err := mem.CreateInteraction(ctx, interaction)
		require.NoError(t, err)
	}
	recovery := &configRecoveryStore{
		Store: mem,
		getSessionErrors: []error{
			nil,
			errors.New("database unavailable"),
		},
		drained: make(chan struct{}),
	}
	srv.Store = recovery
	gomock.InOrder(
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(nil),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
		executor.EXPECT().StopDesktop(gomock.Any(), session.ID).Return(nil),
		executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false),
	)
	target := &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeOpenCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef: "anthropic", Model: "claude-sonnet-4-7",
	}
	request := types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: target}
	first := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID, request)
	require.Equal(t, http.StatusConflict, first.Code, first.Body.String())
	unchanged, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, oldConfig, unchanged.Metadata.CodeAgentConfig)

	second := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID, request)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("offline startup prompt queue was not retried")
	}
	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, target, updated.Metadata.CodeAgentConfig)
}

func TestFailedOrgBotStartupTurnRequiresExactDisconnected422Retry(t *testing.T) {
	srv, mem := newForkTestServer(t)
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	seedParentWithInteractions(t, mem, session, 1)
	now := time.Now()
	_, err := mem.CreateInteraction(context.Background(), &types.Interaction{
		ID: "int_healthy", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
		PromptID: "prompt_healthy", Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute), State: types.InteractionStateComplete,
	})
	require.NoError(t, err)
	_, err = mem.CreateInteraction(context.Background(), &types.Interaction{
		ID: "int_waiting", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
		PromptID: "prompt_healthy", Created: now, Updated: now, State: types.InteractionStateWaiting,
	})
	require.NoError(t, err)

	recovery, err := srv.failedOrgBotStartupTurn(context.Background(), session)
	require.NoError(t, err)
	require.Nil(t, recovery)
}

func TestFailedOrgBotStartupTurnRejectsMoreThanOneWaitingTurn(t *testing.T) {
	srv, mem := newForkTestServer(t)
	session := newOrgChatSession("user_a")
	session.Metadata.OrgWorkerID = "chief-of-staff"
	seedParentWithInteractions(t, mem, session, 1)
	now := time.Now()
	for _, interaction := range []*types.Interaction{
		{ID: "int_failed", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: "prompt_activation_chief", Created: now.Add(-time.Minute), Updated: now.Add(-time.Minute),
			State: types.InteractionStateError, Error: "Agent startup failed: failed to fetch config: status 422: provider disabled"},
		{ID: "int_waiting_same_prompt", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: "prompt_activation_chief", Created: now, Updated: now, State: types.InteractionStateWaiting},
		{ID: "int_other_waiting", SessionID: session.ID, UserID: session.Owner, GenerationID: session.GenerationID,
			PromptID: "prompt_other", Created: now.Add(-2 * time.Minute), Updated: now.Add(-2 * time.Minute), State: types.InteractionStateWaiting},
	} {
		_, err := mem.CreateInteraction(context.Background(), interaction)
		require.NoError(t, err)
	}

	recovery, err := srv.failedOrgBotStartupTurn(context.Background(), session)
	require.NoError(t, err)
	require.Nil(t, recovery)
}

func TestUpdateSessionExecutionConfigCanRetryPromptResetWithoutAnotherSwitch(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	seedParentWithInteractions(t, mem, session, 1)
	recovery := &configRecoveryStore{Store: mem, resetErr: errors.New("database unavailable"), drained: make(chan struct{})}
	srv.Store = recovery

	config := &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "anthropic",
		Model:          "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "failed to reset crashed prompts")

	recovery.resetErr = nil
	recovery.resetCount = 1
	rr = callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	select {
	case <-recovery.drained:
	case <-time.After(time.Second):
		t.Fatal("crashed prompt queue was not retried")
	}
}

func TestUpdateSessionExecutionConfigRestoresWorkingSessionWhenSwitchFails(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.ZedThreadID = "ctx_working_thread"
	seedParentWithInteractions(t, mem, session, 1)
	failingStore := &failCreateInteractionStore{Store: mem}
	srv.Store = failingStore

	config := &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "anthropic",
		Model:          "claude-sonnet-4-7",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: config})
	require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Nil(t, updated.Metadata.CodeAgentConfig)
	assert.Equal(t, types.CodeAgentRuntimeZedAgent, updated.Metadata.CodeAgentRuntime)
	assert.Equal(t, types.CodeAgentRuntimeZedAgent.ZedAgentName(), updated.Metadata.ZedAgentName)
	assert.Equal(t, "ctx_working_thread", updated.Metadata.ZedThreadID)
	assert.False(t, failingStore.resetCalled, "a failed switch must leave crashed prompts parked")
}

// A SpecTask session reports its TASK's configuration, not the session row's:
// the task is the single source of truth for the sessions it drives.
func TestGetSessionExecutionConfigPrefersSpecTask(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	seedCodingAgent(mem, "app_task", "anthropic", "claude-sonnet-4-7")
	session := newTestParentSession("user_a")
	session.Metadata.SpecTaskID = "task_test"
	seedParentWithInteractions(t, mem, session, 1)
	taskConfig := &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeClaudeCode,
		CredentialType: types.CodeAgentCredentialTypeSubscription,
		Model:          "claude-haiku-4-5",
	}
	mem.SeedSpecTask(&types.SpecTask{
		ID:                session.Metadata.SpecTaskID,
		PlanningSessionID: session.ID,
		CodeAgentConfig:   taskConfig,
	})

	rr := callGetSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var config types.AgentExecutionConfig
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &config))
	assert.Empty(t, config.AgentID)
	assert.Equal(t, "claude-haiku-4-5", config.Model)
	require.Equal(t, taskConfig, config.CodeAgentConfig)
}

func TestUpdateSessionExecutionConfigPersistsOverridesAndRestartsThread(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.ZedThreadID = "ctx_old_thread"
	seedParentWithInteractions(t, mem, session, 2)
	executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(true)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentOverrides: &types.CodeAgentOverrides{
				ProviderRef:     "anthropic",
				Model:           "claude-sonnet-4-7",
				ReasoningEffort: "low",
			},
		})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var response types.SessionExecutionConfigUpdateResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
	assert.True(t, response.AgentThreadRestarted)
	assert.Empty(t, response.SpecTaskID)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated.Metadata.CodeAgentOverrides)
	assert.Equal(t, "claude-sonnet-4-7", updated.Metadata.CodeAgentOverrides.Model)
	assert.Equal(t, "low", updated.Metadata.CodeAgentOverrides.ReasoningEffort)
	// The next turn must open a NEW Zed thread on the new configuration.
	assert.Empty(t, updated.Metadata.ZedThreadID)
	assert.False(t, updated.Metadata.AgentSwitchedAt.IsZero())
}

func TestUpdateSessionExecutionConfigWhileStoppedStaysIdleAndSeedsNextTurn(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.ZedThreadID = "ctx_stopped_thread"
	session.Metadata.ExternalAgentStatus = "stopped"
	seedParentWithInteractions(t, mem, session, 2)
	staleHandoff, err := mem.CreateInteraction(ctx, &types.Interaction{
		Created:       time.Now(),
		Updated:       time.Now(),
		SessionID:     session.ID,
		UserID:        session.Owner,
		GenerationID:  session.GenerationID,
		Mode:          types.SessionModeInference,
		Trigger:       types.InteractionTriggerForkHandoff,
		State:         types.InteractionStateWaiting,
		PromptMessage: "stale offline handoff",
	})
	require.NoError(t, err)
	executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentOverrides: &types.CodeAgentOverrides{
				ProviderRef: "anthropic",
				Model:       "claude-sonnet-4-7",
			},
		})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var response types.SessionExecutionConfigUpdateResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
	assert.False(t, response.AgentThreadRestarted, "a stopped sandbox must not report a live thread restart")

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, "stopped", updated.Metadata.ExternalAgentStatus)
	assert.Empty(t, updated.Metadata.ZedThreadID)
	assert.False(t, updated.Metadata.AgentSwitchedAt.IsZero())
	require.NotNil(t, updated.Metadata.CodeAgentOverrides)
	assert.Equal(t, "claude-sonnet-4-7", updated.Metadata.CodeAgentOverrides.Model)

	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID,
		PerPage:   100,
	})
	require.NoError(t, err)
	var seedCount, waitingCount int
	for _, interaction := range interactions {
		if interaction.Trigger == types.InteractionTriggerForkSeed {
			seedCount++
		}
		if interaction.State == types.InteractionStateWaiting {
			waitingCount++
		}
	}
	assert.Equal(t, 1, seedCount, "the next started thread needs one transcript seed")
	assert.Zero(t, waitingCount, "offline model changes must not make the chat look active")

	interrupted, err := mem.GetInteraction(ctx, staleHandoff.ID)
	require.NoError(t, err)
	assert.Equal(t, types.InteractionStateInterrupted, interrupted.State)
	seededPrompt := srv.maybePrependTranscript(ctx, updated, "first message after start")
	assert.Contains(t, seededPrompt, "agent reply 1")
	assert.Contains(t, seededPrompt, "first message after start")
}

// Switching models while the first turn is still running interrupts that turn.
// The new agent must still receive the request and the partial work; before the
// fix the seed was empty and the new agent started with no context.
func TestUpdateSessionExecutionConfigCarriesInterruptedTurnIntoSeed(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.ZedThreadID = "ctx_glm_thread"
	session.Metadata.ExternalAgentStatus = "stopped"
	seedParentWithInteractions(t, mem, session, 0)
	_, err := mem.CreateInteraction(ctx, &types.Interaction{
		Created:         time.Now(),
		Updated:         time.Now(),
		SessionID:       session.ID,
		UserID:          session.Owner,
		GenerationID:    session.GenerationID,
		Mode:            types.SessionModeInference,
		State:           types.InteractionStateInterrupted,
		PromptMessage:   "PLANNING INSTRUCTIONS",
		ResponseMessage: "GLM PARTIAL WORK",
	})
	require.NoError(t, err)
	executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentOverrides: &types.CodeAgentOverrides{ProviderRef: "anthropic", Model: "claude-sonnet-4-7"},
		})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	firstMessage := srv.maybePrependTranscript(ctx, updated, "Keep going.")
	assert.Contains(t, firstMessage, "PLANNING INSTRUCTIONS")
	assert.Contains(t, firstMessage, "GLM PARTIAL WORK")
	assert.Contains(t, firstMessage, "[This turn was interrupted before it finished.]")
	assert.True(t, strings.HasSuffix(firstMessage, "Keep going."))
}

// The session endpoint is the generic one: a SpecTask session writes through to
// its task so the two surfaces cannot drift apart.
func TestUpdateSessionExecutionConfigWritesThroughToSpecTask(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newTestParentSession("user_a")
	session.Metadata.SpecTaskID = "task_test"
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeZedAgent
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeZedAgent.ZedAgentName()
	seedParentWithInteractions(t, mem, session, 1)
	mem.SeedProject(&types.Project{ID: session.ProjectID, UserID: session.Owner})
	mem.SeedSpecTask(&types.SpecTask{
		ID:                session.Metadata.SpecTaskID,
		ProjectID:         session.ProjectID,
		PlanningSessionID: session.ID,
		Status:            types.TaskStatusImplementation,
		CodeAgentConfig: &types.CodeAgentExecutionConfig{
			Runtime:        types.CodeAgentRuntimeZedAgent,
			CredentialType: types.CodeAgentCredentialTypeSubscription,
			Model:          "claude-opus-4-7",
		},
	})

	updatedConfig := &types.CodeAgentExecutionConfig{
		Runtime:         types.CodeAgentRuntimeClaudeCode,
		CredentialType:  types.CodeAgentCredentialTypeSubscription,
		Model:           "claude-sonnet-4-7",
		ReasoningEffort: "high",
	}
	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentConfig: updatedConfig,
		})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var response types.SessionExecutionConfigUpdateResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
	assert.Equal(t, session.Metadata.SpecTaskID, response.SpecTaskID)

	task, err := mem.GetSpecTask(ctx, session.Metadata.SpecTaskID)
	require.NoError(t, err)
	assert.Equal(t, updatedConfig, task.CodeAgentConfig)
	assert.Empty(t, task.HelixAppID)
	assert.Nil(t, task.CodeAgentOverrides)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Empty(t, updated.ParentApp)
	assert.Nil(t, updated.Metadata.CodeAgentOverrides, "task-driven sessions must not carry competing overrides")
}

func TestUpdateSessionExecutionConfigRejectsNonCodingSession(t *testing.T) {
	srv, mem := newForkTestServer(t)
	session := newOrgChatSession("user_a")
	session.Metadata.AgentType = "helix"
	seedParentWithInteractions(t, mem, session, 1)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentOverrides: &types.CodeAgentOverrides{Model: "gpt-5"},
		})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "external coding agent")
}

func TestUpdateSessionExecutionConfigRejectsUnsupportedReasoningEffort(t *testing.T) {
	srv, mem := newForkTestServer(t)
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	seedParentWithInteractions(t, mem, session, 1)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentOverrides: &types.CodeAgentOverrides{ReasoningEffort: "turbo"},
		})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "unsupported reasoning effort")
}

// A no-op PATCH must not restart the agent thread — re-opening the picker and
// re-selecting the current model should cost nothing.
func TestUpdateSessionExecutionConfigNoOpDoesNotRestartThread(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newOrgChatSession("user_a")
	session.Metadata.ZedThreadID = "ctx_old_thread"
	session.Metadata.CodeAgentOverrides = &types.CodeAgentOverrides{
		ProviderRef: "anthropic",
		Model:       "claude-sonnet-4-7",
	}
	seedParentWithInteractions(t, mem, session, 1)

	rr := callUpdateSessionExecutionConfig(t, srv, types.User{ID: "user_a", TokenType: types.TokenTypeOIDC}, session.ID,
		types.SessionExecutionConfigUpdateRequest{
			CodeAgentOverrides: &types.CodeAgentOverrides{
				ProviderRef: "anthropic",
				Model:       "claude-sonnet-4-7",
			},
		})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var response types.SessionExecutionConfigUpdateResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
	assert.False(t, response.AgentThreadRestarted)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, "ctx_old_thread", updated.Metadata.ZedThreadID, "a no-op must leave the live thread alone")
}
