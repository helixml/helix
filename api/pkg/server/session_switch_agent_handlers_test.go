package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/store/memorystore"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

type configAppliedInterleavingStore struct {
	*memorystore.MemoryStore
	newRecovery *types.ProviderRecovery
	interleaved bool
}

func (s *configAppliedInterleavingStore) GetSession(ctx context.Context, sessionID string) (*types.Session, error) {
	session, err := s.MemoryStore.GetSession(ctx, sessionID)
	if err == nil && !s.interleaved {
		s.interleaved = true
		if setErr := s.MemoryStore.SetSessionProviderRecovery(ctx, sessionID, s.newRecovery); setErr != nil {
			return nil, setErr
		}
	}
	return session, err
}

func callSwitchAgentHTTP(t *testing.T, srv *HelixAPIServer, user *types.User, sessionID string, body SwitchAgentRequest) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sessionID+"/switch-agent", bytes.NewReader(raw))
	req = mux.SetURLVars(req, map[string]string{"id": sessionID})
	req = req.WithContext(setRequestUser(req.Context(), *user))
	rr := httptest.NewRecorder()
	system.Wrapper(srv.switchAgent)(rr, req)
	return rr
}

func TestAgentConfigAppliedPreservesConcurrentRecoveryUpdate(t *testing.T) {
	srv, memory := newForkTestServer(t)
	ctx := context.Background()
	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	oldRecovery := &types.ProviderRecovery{PromptID: "prompt-old", InteractionID: "interaction-old"}
	newRecovery := &types.ProviderRecovery{PromptID: "prompt-new", InteractionID: "interaction-new"}
	session := newTestParentSession(user.ID)
	session.Metadata.Recovery = oldRecovery
	_, err := memory.CreateSession(ctx, *session)
	require.NoError(t, err)
	srv.Store = &configAppliedInterleavingStore{MemoryStore: memory, newRecovery: newRecovery}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+session.ID+"/agent-config-applied", nil)
	req = mux.SetURLVars(req, map[string]string{"id": session.ID})
	req = req.WithContext(setRequestUser(req.Context(), *user))
	response, httpErr := srv.agentConfigApplied(httptest.NewRecorder(), req)
	require.Nil(t, httpErr)
	require.Equal(t, "ok", response.Status)

	stored, err := memory.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, newRecovery, stored.Metadata.Recovery)
	require.False(t, stored.Metadata.AgentConfigAppliedAt.IsZero())
	require.True(t, stored.Metadata.AgentHandoffDeliveredAt.IsZero())
}

// switchAgentInPlace mutates the SAME session: repoints the agent, clears the
// Zed thread binding, sets AgentSwitchedAt, and seeds a fork_seed + Waiting
// handoff. No new session is created.
func TestSwitchAgentInPlace_MutatesSessionAndSeeds(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	mem.SeedApp(&types.App{ID: "app_target", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeQwenCode, Model: "qwen-test",
		}},
	}}})
	session := newTestParentSession("user_a")
	session.Metadata.ZedThreadID = "ctx_old_thread" // pretend a thread is open
	seedParentWithInteractions(t, mem, session, 2)
	srv.contextMappings[routeKey(session.ID, session.Metadata.ZedThreadID)] = session.ID
	srv.requestToSessionMapping["req_old"] = session.ID
	srv.requestToInteractionMapping["req_old"] = "int_old"
	srv.interactionDispatchClaims["int_old"] = dispatchClaim{requestID: "req_old", sessionID: session.ID}

	httpErr := srv.switchAgentInPlace(ctx, session, types.CodeAgentRuntimeQwenCode, "app_target", testUserTurn)
	require.Nil(t, httpErr)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)

	// Same session id — no fork.
	assert.Equal(t, session.ID, updated.ID, "switch must keep the same session id")
	// Agent repointed.
	assert.Equal(t, "app_target", updated.ParentApp)
	assert.Equal(t, types.CodeAgentRuntimeQwenCode, updated.Metadata.CodeAgentRuntime)
	assert.Equal(t, types.CodeAgentRuntimeQwenCode.ZedAgentName(), updated.Metadata.ZedAgentName)
	// Thread binding cleared so the next message opens a new thread.
	assert.Equal(t, "", updated.Metadata.ZedThreadID, "ZedThreadID must be cleared")
	_, oldThreadStillRoutable := srv.contextMappings[routeKey(session.ID, "ctx_old_thread")]
	assert.False(t, oldThreadStillRoutable, "the superseded ACP thread must no longer route events to this session")
	_, oldRequestStillRoutable := srv.requestToSessionMapping["req_old"]
	assert.False(t, oldRequestStillRoutable, "the superseded request must not be reused by the handoff")
	_, oldInteractionStillMapped := srv.requestToInteractionMapping["req_old"]
	assert.False(t, oldInteractionStillMapped, "the superseded request-to-interaction mapping must be removed")
	_, oldDispatchStillClaimed := srv.interactionDispatchClaims["int_old"]
	assert.False(t, oldDispatchStillClaimed, "the superseded dispatch claim must be removed")
	// Switch marker set so maybePrependTranscript fires.
	assert.False(t, updated.Metadata.AgentSwitchedAt.IsZero(), "AgentSwitchedAt must be set")
	// Not paused — the session stays live.
	assert.False(t, updated.Metadata.Paused, "in-place switch must not pause the session")

	// A fork_seed (transcript) and a Waiting handoff must exist on THIS session.
	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID:    session.ID,
		GenerationID: session.GenerationID,
		PerPage:      1000,
	})
	require.NoError(t, err)
	var seed, handoff *types.Interaction
	for _, in := range interactions {
		switch in.Trigger {
		case types.InteractionTriggerForkSeed:
			seed = in
		case types.InteractionTriggerForkHandoff:
			handoff = in
		}
	}
	require.NotNil(t, seed, "fork_seed interaction must be created")
	assert.NotEmpty(t, seed.ResponseMessage, "fork_seed must carry the serialized transcript")
	assert.Equal(t, types.TriggeredBySystemTurn(types.SystemTurnAgentSwitched, testUserTurn), seed.Provenance,
		"the switch marker names whoever asked for the switch")
	require.NotNil(t, handoff)
	assert.Equal(t, types.TriggeredBySystemTurn(types.SystemTurnAgentSwitchHandoff, testUserTurn), handoff.Provenance)
	require.NotNil(t, handoff, "handoff interaction must be created")
	assert.Equal(t, types.InteractionStateWaiting, handoff.State, "handoff must be Waiting so the reconnect resume path delivers it on reconnect")
}

// The phase handoff used to omit the planner transcript, which left the
// implementation agent starting blind. A genuine harness switch cannot keep the
// ACP thread, so the transcript is now carried into the new one.
func TestSwitchAgentInPlace_PhaseHandoffCarriesPlannerTranscript(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	mem.SeedApp(&types.App{ID: "app_target", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI, Model: "gpt-5.6-sol",
		}},
	}}})
	session := newTestParentSession("user_a")
	seedParentWithInteractions(t, mem, session, 2)

	httpErr := srv.switchAgentInPlaceForNextTurn(ctx, session, types.CodeAgentRuntimeCodexCLI, "app_target", agentSwitchOptions{
		createHandoff:      true,
		handoffPrompt:      "Implement the approved plan.",
		transitionLabel:    "Switching to implementation harness configuration",
		keepTranscriptEnds: true,
	})
	require.Nil(t, httpErr)

	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID, GenerationID: session.GenerationID, PerPage: 1000,
	})
	require.NoError(t, err)
	var seed, handoff *types.Interaction
	for _, interaction := range interactions {
		switch interaction.Trigger {
		case types.InteractionTriggerForkSeed:
			seed = interaction
		case types.InteractionTriggerForkHandoff:
			handoff = interaction
		}
	}
	require.NotNil(t, seed)
	assert.NotEmpty(t, seed.ResponseMessage, "the implementation agent must not start blind")
	assert.Contains(t, seed.ResponseMessage, "**User:**")
	assert.Equal(t, "Switching to implementation harness configuration", seed.PromptMessage)
	require.NotNil(t, handoff)
	assert.Equal(t, "Implement the approved plan.", handoff.PromptMessage)
}

func TestSwitchAgentInPlace_ImplementationHandoffRunsWithSameRuntime(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	session := newTestParentSession("user_a")
	seedParentWithInteractions(t, mem, session, 1)

	httpErr := srv.switchAgentInPlaceForNextTurn(ctx, session, types.CodeAgentRuntimeClaudeCode, "app_parent", agentSwitchOptions{
		createHandoff:      true,
		handoffPrompt:      "Implement the approved plan.",
		transitionLabel:    "Switching to implementation harness configuration",
		keepTranscriptEnds: true,
	})
	require.Nil(t, httpErr)

	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{
		SessionID: session.ID, GenerationID: session.GenerationID, PerPage: 1000,
	})
	require.NoError(t, err)
	var seed, handoff *types.Interaction
	for _, interaction := range interactions {
		switch interaction.Trigger {
		case types.InteractionTriggerForkSeed:
			seed = interaction
		case types.InteractionTriggerForkHandoff:
			handoff = interaction
		}
	}
	require.NotNil(t, seed, "the phase boundary needs a visible marker even when the runtime is unchanged")
	assert.Equal(t, "Switching to implementation harness configuration", seed.PromptMessage)
	require.NotNil(t, handoff, "the implementation phase must start on a clean thread")
}

func TestSessionUsesAgentRuntime_RejectsStaleAgentName(t *testing.T) {
	session := newTestParentSession("user_a")
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeCodexCLI
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeClaudeCode.ZedAgentName()

	assert.False(t, sessionUsesAgentRuntime(session, types.CodeAgentRuntimeCodexCLI),
		"a session bound to claude-acp must not be treated as already switched to codex")

	session.Metadata.ZedAgentName = types.CodeAgentRuntimeCodexCLI.ZedAgentName()
	assert.True(t, sessionUsesAgentRuntime(session, types.CodeAgentRuntimeCodexCLI))
}

func TestSessionUsesAgentRuntime_AcceptsNativeAgentName(t *testing.T) {
	session := newTestParentSession("user_a")
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeZedAgent
	session.Metadata.ZedAgentName = "zed-agent"

	assert.True(t, sessionUsesAgentRuntime(session, types.CodeAgentRuntimeZedAgent))

	session.Metadata.ZedAgentName = ""
	assert.True(t, sessionUsesAgentRuntime(session, types.CodeAgentRuntimeZedAgent),
		"legacy native sessions must keep their existing thread")
}

func TestSwitchAgent_RepairsStaleAgentNameForCurrentApp(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

	mem.SeedApp(&types.App{ID: "app_target", Owner: "user_a", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
		}},
	}}})
	session := newTestParentSession(user.ID)
	session.ParentApp = "app_target"
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeCodexCLI
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeClaudeCode.ZedAgentName()
	session.Metadata.ZedThreadID = "thread_from_claude"
	seedParentWithInteractions(t, mem, session, 1)

	rr := callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_target"})
	require.Equal(t, http.StatusOK, rr.Code, "body: %s", rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, types.CodeAgentRuntimeCodexCLI.ZedAgentName(), updated.Metadata.ZedAgentName)
	assert.Empty(t, updated.Metadata.ZedThreadID)
}

func TestSwitchAgentWhileStoppedRecordsChangeWithoutHandoff(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctrl := gomock.NewController(t)
	executor := external_agent.NewMockExecutor(ctrl)
	srv.externalAgentExecutor = executor
	ctx := context.Background()
	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")

	mem.SeedApp(&types.App{ID: "app_target", Owner: "user_a", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
		}},
	}}})
	session := newTestParentSession(user.ID)
	session.Metadata.ExternalAgentStatus = "stopped"
	session.Metadata.ZedThreadID = "thread_before_stop"
	seedParentWithInteractions(t, mem, session, 1)
	executor.EXPECT().HasRunningContainer(gomock.Any(), session.ID).Return(false)

	rr := callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_target"})
	require.Equal(t, http.StatusOK, rr.Code, "body: %s", rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, "stopped", updated.Metadata.ExternalAgentStatus)
	assert.Equal(t, "app_target", updated.ParentApp)
	assert.Equal(t, types.CodeAgentRuntimeCodexCLI, updated.Metadata.CodeAgentRuntime)
	assert.Empty(t, updated.Metadata.ZedThreadID)

	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{SessionID: session.ID})
	require.NoError(t, err)
	var seedCount, handoffCount, waitingCount int
	for _, interaction := range interactions {
		switch interaction.Trigger {
		case types.InteractionTriggerForkSeed:
			seedCount++
		case types.InteractionTriggerForkHandoff:
			handoffCount++
		}
		if interaction.State == types.InteractionStateWaiting {
			waitingCount++
		}
	}
	assert.Equal(t, 1, seedCount)
	assert.Zero(t, handoffCount)
	assert.Zero(t, waitingCount)
}

func TestSwitchAgent_RejectsOrgAgentForCodingSession(t *testing.T) {
	srv, mem := newForkTestServer(t)
	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

	mem.SeedApp(&types.App{ID: "app_org", Owner: "user_a", AgentKind: types.AgentKindOrg, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
		}},
	}}})
	session := newTestParentSession(user.ID)
	seedParentWithInteractions(t, mem, session, 1)

	rr := callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_org"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, rr.Body.String(), types.AgentKindCoding)
}

func TestReconcileSessionAgentWithApp_RepairsBeforeUserTurn(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()

	mem.SeedApp(&types.App{ID: "app_codex", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			ID: "0", AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
		}},
	}}})
	session := newTestParentSession("user_a")
	session.ParentApp = "app_codex"
	session.Metadata.AssistantID = "0"
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeClaudeCode
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeClaudeCode.ZedAgentName()
	session.Metadata.ZedThreadID = "thread_from_claude"
	seedParentWithInteractions(t, mem, session, 1)

	httpErr := srv.reconcileSessionAgentWithApp(ctx, session, testUserTurn)
	require.Nil(t, httpErr)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, types.CodeAgentRuntimeCodexCLI, updated.Metadata.CodeAgentRuntime)
	assert.Equal(t, types.CodeAgentRuntimeCodexCLI.ZedAgentName(), updated.Metadata.ZedAgentName)
	assert.Empty(t, updated.Metadata.ZedThreadID)
	assert.False(t, updated.Metadata.AgentSwitchedAt.IsZero())

	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{SessionID: session.ID})
	require.NoError(t, err)
	var seedCount, handoffCount int
	for _, interaction := range interactions {
		switch interaction.Trigger {
		case types.InteractionTriggerForkSeed:
			seedCount++
		case types.InteractionTriggerForkHandoff:
			handoffCount++
		}
	}
	assert.Equal(t, 1, seedCount)
	assert.Zero(t, handoffCount, "the real user turn replaces the synthetic handoff during reconciliation")
	assert.Contains(t, srv.maybePrependTranscript(ctx, updated, "next user turn"), "next user turn")
}

func TestReconcileSessionAgentWithAppUsesSessionCodeAgentConfig(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	session := newTestParentSession("user_a")
	session.ParentApp = ""
	session.Metadata.CodeAgentConfig = &types.CodeAgentExecutionConfig{Runtime: types.CodeAgentRuntimeZedAgent}
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeOpenCode
	session.Metadata.ZedAgentName = types.CodeAgentRuntimeOpenCode.ZedAgentName()
	session.Metadata.ZedThreadID = "thread_from_opencode"
	seedParentWithInteractions(t, mem, session, 1)

	httpErr := srv.reconcileSessionAgentWithApp(ctx, session, testUserTurn)
	require.Nil(t, httpErr)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, types.CodeAgentRuntimeZedAgent, updated.Metadata.CodeAgentRuntime)
	assert.Equal(t, types.CodeAgentRuntimeZedAgent.ZedAgentName(), updated.Metadata.ZedAgentName)
	assert.Empty(t, updated.Metadata.ZedThreadID)
	assert.Equal(t, types.CodeAgentRuntimeZedAgent.ZedAgentName(), srv.getAgentNameForSession(ctx, updated))
	assert.Contains(t, srv.maybePrependTranscript(ctx, updated, "next user turn"), "next user turn")

	httpErr = srv.reconcileSessionAgentWithApp(ctx, updated, testUserTurn)
	require.Nil(t, httpErr)
	interactions, _, err := mem.ListInteractions(ctx, &types.ListInteractionsQuery{SessionID: session.ID})
	require.NoError(t, err)
	seedCount := 0
	for _, interaction := range interactions {
		if interaction.Trigger == types.InteractionTriggerForkSeed {
			seedCount++
		}
	}
	assert.Equal(t, 1, seedCount)
}

// maybePrependTranscript must seed the new thread on an in-place switch (where
// ParentSessionID is empty but AgentSwitchedAt is set).
func TestMaybePrependTranscript_PrependsAfterInPlaceSwitch(t *testing.T) {
	srv, mem := newForkTestServer(t)
	ctx := context.Background()
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	mem.SeedApp(&types.App{ID: "app_target", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeQwenCode,
		}},
	}}})
	session := newTestParentSession("user_a")
	session.Metadata.ZedThreadID = "ctx_old_thread"
	seedParentWithInteractions(t, mem, session, 2)

	httpErr := srv.switchAgentInPlace(ctx, session, types.CodeAgentRuntimeQwenCode, "app_target", testUserTurn)
	require.Nil(t, httpErr)

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, "", updated.Metadata.ZedThreadID)

	got := srv.maybePrependTranscript(ctx, updated, "continue please")
	assert.NotEqual(t, "continue please", got, "transcript should be prepended after a switch")
	assert.Contains(t, got, "continue please", "the user message must still be present")
}

func TestSwitchAgentHTTPRejectsAppForSpecTask(t *testing.T) {
	srv, mem := newForkTestServer(t)
	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

	mem.SeedApp(&types.App{ID: "app_opus", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Name: "Opus",
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeClaudeCode, Model: "claude-opus-4-5",
		}},
	}}})
	mem.SeedApp(&types.App{ID: "app_sonnet", AgentKind: types.AgentKindCoding, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Name: "Sonnet",
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: types.CodeAgentRuntimeClaudeCode, Model: "claude-sonnet-4-5",
		}},
	}}})

	session := newTestParentSession("user_a")
	session.ParentApp = "app_opus"
	session.Metadata.SpecTaskID = "spt_test"
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeClaudeCode
	seedParentWithInteractions(t, mem, session, 1)
	mem.SeedProject(&types.Project{ID: session.ProjectID, UserID: user.ID})
	mem.SeedSpecTask(&types.SpecTask{
		ID: "spt_test", ProjectID: session.ProjectID, PlanningSessionID: session.ID,
		CodeAgentConfig: &types.CodeAgentExecutionConfig{
			Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeSubscription,
			Model: "claude-opus-4-7",
		},
	})

	rr := callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_sonnet"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), "code_agent_config")
}

func TestSwitchAgentHTTPToAntigravityInOrg(t *testing.T) {
	srv, mem := newForkTestServer(t)
	hStore := &harnessPolicyStore{
		MemoryStore: mem,
		policies:    map[types.CodeAgentRuntime]*types.OrgCodeAgentHarness{},
	}
	srv.Store = hStore
	ctx := context.Background()
	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

	mem.SeedApp(&types.App{
		ID:             "app_claude",
		OrganizationID: harnessPolicyOrgID,
		AgentKind:      types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Name: "Claude",
			Assistants: []types.AssistantConfig{{
				AgentType:        types.AgentTypeZedExternal,
				CodeAgentRuntime: types.CodeAgentRuntimeClaudeCode,
				Model:            "claude-opus-5-5",
			}},
		}},
	})
	mem.SeedApp(&types.App{
		ID:             "app_antigravity",
		Owner:          "user_a",
		OrganizationID: harnessPolicyOrgID,
		AgentKind:      types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Name: "Antigravity",
			Assistants: []types.AssistantConfig{{
				AgentType:               types.AgentTypeZedExternal,
				CodeAgentRuntime:        types.CodeAgentRuntimeAntigravityCLI,
				CodeAgentCredentialType: types.CodeAgentCredentialTypeSubscription,
				Model:                   "gemini-4-neon",
			}},
		}},
	})

	session := newTestParentSession(user.ID)
	session.OrganizationID = harnessPolicyOrgID
	session.ParentApp = "app_claude"
	session.Metadata.CodeAgentRuntime = types.CodeAgentRuntimeClaudeCode
	seedParentWithInteractions(t, mem, session, 1)

	// When Antigravity subscription is disabled on the org, switching is rejected.
	hStore.policies[types.CodeAgentRuntimeAntigravityCLI] = &types.OrgCodeAgentHarness{
		OrganizationID:      harnessPolicyOrgID,
		Runtime:             types.CodeAgentRuntimeAntigravityCLI,
		Enabled:             true,
		SubscriptionEnabled: boolPointer(false),
	}
	rr := callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_antigravity"})
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	assert.Contains(t, rr.Body.String(), "subscription credentials are not enabled")

	// When Antigravity subscription is enabled on the org, switching succeeds.
	hStore.policies[types.CodeAgentRuntimeAntigravityCLI] = &types.OrgCodeAgentHarness{
		OrganizationID:      harnessPolicyOrgID,
		Runtime:             types.CodeAgentRuntimeAntigravityCLI,
		Enabled:             true,
		SubscriptionEnabled: boolPointer(true),
	}
	rr = callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_antigravity"})
	require.Equal(t, http.StatusOK, rr.Code, "body: %s", rr.Body.String())

	updated, err := mem.GetSession(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, "app_antigravity", updated.ParentApp)
	assert.Equal(t, types.CodeAgentRuntimeAntigravityCLI, updated.Metadata.CodeAgentRuntime)
}
