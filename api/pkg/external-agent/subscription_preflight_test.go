package external_agent

import (
	"context"
	"errors"
	"testing"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func subscriptionSession() *types.Session {
	return &types.Session{
		ID:             "ses_x",
		Owner:          "usr_no_sub",
		OrganizationID: "org_1",
		ParentApp:      "app_1",
	}
}

func appWithRuntime(runtime types.CodeAgentRuntime, credType types.CodeAgentCredentialType) *types.App {
	return &types.App{
		ID: "app_1",
		Config: types.AppConfig{
			Helix: types.AppHelixConfig{
				Assistants: []types.AssistantConfig{
					// A non-zed_external assistant first, to prove selection
					// matches buildCodeAgentConfig (first zed_external wins).
					{Name: "other"},
					{
						Name:                    "agent",
						AgentType:               types.AgentTypeZedExternal,
						CodeAgentRuntime:        runtime,
						CodeAgentCredentialType: credType,
					},
				},
			},
		},
	}
}

// A codex_cli agent in subscription mode with no reachable ChatGPT subscription
// must be rejected before the container boots — otherwise settings-sync never
// registers codex-acp and Zed hangs forever trying to create a thread.
func TestVerifySubscriptionCredentials_CodexMissing(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(subscriptionSession(), nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeCodexCLI, types.CodeAgentCredentialTypeSubscription), nil)
	mockStore.EXPECT().GetEffectiveCodexSubscription(gomock.Any(), "usr_no_sub", "org_1").
		Return(nil, store.ErrNotFound)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ChatGPT subscription")
	assert.Contains(t, err.Error(), "usr_no_sub")
}

func TestVerifySubscriptionCredentials_CodexActive(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(subscriptionSession(), nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeCodexCLI, types.CodeAgentCredentialTypeSubscription), nil)
	mockStore.EXPECT().GetEffectiveCodexSubscription(gomock.Any(), "usr_no_sub", "org_1").
		Return(&types.CodexSubscription{Status: "active"}, nil)

	assert.NoError(t, h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"}))
}

func TestVerifySubscriptionCredentials_AntigravityMissing(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(subscriptionSession(), nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeAntigravityCLI, types.CodeAgentCredentialTypeSubscription), nil)
	mockStore.EXPECT().GetEffectiveAntigravitySubscription(gomock.Any(), "usr_no_sub", "org_1").
		Return(nil, store.ErrNotFound)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"})
	var missing *types.MissingSubscriptionError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, types.SubscriptionProviderAntigravity, missing.Provider)
	assert.Contains(t, err.Error(), "Google subscription")
}

func TestVerifySubscriptionCredentials_AntigravityActive(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(subscriptionSession(), nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeAntigravityCLI, types.CodeAgentCredentialTypeSubscription), nil)
	mockStore.EXPECT().GetEffectiveAntigravitySubscription(gomock.Any(), "usr_no_sub", "org_1").
		Return(&types.AntigravitySubscription{Status: "active"}, nil)

	assert.NoError(t, h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"}))
}

func TestVerifySubscriptionCredentials_ClaudeMissing(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	session := subscriptionSession()
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(session, nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeClaudeCode, types.CodeAgentCredentialTypeSubscription), nil)
	mockStore.EXPECT().GetSessionClaudeSubscription(gomock.Any(), session).Return(nil, store.ErrNotFound)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Claude subscription")
}

// API-key agents never touch subscriptions, so no lookup should happen.
func TestVerifySubscriptionCredentials_APIKeyRuntimeSkipped(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(subscriptionSession(), nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeCodexCLI, types.CodeAgentCredentialTypeAPIKey), nil)

	assert.NoError(t, h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"}))
}

func TestVerifySubscriptionCredentials_BotInstanceRejectedEvenWhenActive(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)
	session := subscriptionSession()
	session.Metadata.SessionRole = types.SessionRoleOrgBotInstance

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(session, nil)
	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").
		Return(appWithRuntime(types.CodeAgentRuntimeClaudeCode, types.CodeAgentCredentialTypeSubscription), nil)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"})
	require.ErrorContains(t, err, "do not support subscription credentials")
}

// The Codex/Claude login desktops are started precisely to obtain a
// subscription, and have no parent app — they must never be gated.
func TestVerifySubscriptionCredentials_LoginDesktopSkipped(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSession(gomock.Any(), "ses_login").
		Return(&types.Session{ID: "ses_login", Owner: "usr_no_sub"}, nil)

	assert.NoError(t, h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_login"}))
}

func TestVerifySubscriptionCredentials_ParentlessOrgWorkerClaude(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sub     *types.ClaudeSubscription
		subErr  error
		wantErr bool
	}{
		{name: "missing", subErr: store.ErrNotFound, wantErr: true},
		{name: "active", sub: &types.ClaudeSubscription{Status: "active"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			h := newTestExecutor(mockStore)
			session := &types.Session{
				ID: "ses_org", Owner: "usr_member", OrganizationID: "org_1",
				Metadata: types.SessionMetadata{
					OrgWorkerID: "chief-of-staff",
					CodeAgentConfig: &types.CodeAgentExecutionConfig{
						Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeSubscription,
					},
				},
			}
			mockStore.EXPECT().GetSession(gomock.Any(), "ses_org").Return(session, nil)
			mockStore.EXPECT().GetSessionClaudeSubscription(gomock.Any(), session).Return(tc.sub, tc.subErr)

			err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_org"})
			if tc.wantErr {
				require.ErrorContains(t, err, "Claude subscription")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestVerifySubscriptionCredentials_ParentlessOrgWorkerAPIKeySkipped(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)
	session := &types.Session{
		ID: "ses_org", Owner: "usr_member", OrganizationID: "org_1",
		Metadata: types.SessionMetadata{
			OrgWorkerID: "chief-of-staff",
			CodeAgentConfig: &types.CodeAgentExecutionConfig{
				Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
			},
		},
	}
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_org").Return(session, nil)

	require.NoError(t, h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_org"}))
}

func TestVerifySubscriptionCredentials_SessionConfigPrecedesParentApp(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)
	session := subscriptionSession()
	session.Metadata.CodeAgentConfig = &types.CodeAgentExecutionConfig{
		Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeSubscription,
	}
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_x").Return(session, nil)
	mockStore.EXPECT().GetSessionClaudeSubscription(gomock.Any(), session).Return(nil, store.ErrNotFound)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_x"})
	require.ErrorContains(t, err, "Claude subscription")
}

func TestVerifySubscriptionCredentials_ParentlessSpecTaskMissingClaude(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)
	session := &types.Session{
		ID: "ses_spec", Owner: "usr_member", OrganizationID: "org_1",
		Metadata: types.SessionMetadata{
			SpecTaskID: "spt_1",
			CodeAgentConfig: &types.CodeAgentExecutionConfig{
				Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeAPIKey,
			},
		},
	}
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_spec").Return(session, nil)
	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{
		ID: "spt_1",
		CodeAgentConfig: &types.CodeAgentExecutionConfig{
			Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeSubscription,
		},
	}, nil)
	mockStore.EXPECT().GetSessionClaudeSubscription(gomock.Any(), session).Return(nil, store.ErrNotFound)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_spec"})
	require.ErrorContains(t, err, "Claude subscription")
}

// The browser has to decide which provider login to offer. Pattern-matching the
// prose would break the moment the wording changes, so the error carries the
// provider structurally.
func TestVerifySubscriptionCredentials_ErrorIdentifiesProvider(t *testing.T) {
	for _, tc := range []struct {
		runtime      types.CodeAgentRuntime
		wantProvider string
		wantLabel    string
	}{
		{types.CodeAgentRuntimeClaudeCode, types.SubscriptionProviderClaude, "Claude"},
		{types.CodeAgentRuntimeCodexCLI, types.SubscriptionProviderCodex, "ChatGPT"},
	} {
		err := missingSubscriptionError(tc.wantProvider, tc.wantLabel, &types.Session{
			Owner: "usr_1", OrganizationID: "org_1",
		})

		var missing *types.MissingSubscriptionError
		require.True(t, errors.As(err, &missing), "runtime %s", tc.runtime)
		assert.Equal(t, tc.wantProvider, missing.Provider)
		assert.Contains(t, err.Error(), tc.wantLabel)
		assert.Contains(t, err.Error(), "usr_1")
	}
}

// A task pinned to someone else's subscription that is no longer delegated must
// say whose it is. Telling the session owner to connect their own (as it did on
// meta, 2026-12-07) sends them the wrong way: theirs is never consulted.
func TestVerifySubscriptionCredentials_PinnedCredentialOwnerNamed(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	h := newTestExecutor(mockStore)
	session := &types.Session{
		ID: "ses_spec", Owner: "usr_kai", OrganizationID: "org_1",
		Metadata: types.SessionMetadata{
			SpecTaskID:        "spt_1",
			CredentialOwnerID: "usr_priya",
		},
	}
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_spec").Return(session, nil)
	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{
		ID: "spt_1",
		CodeAgentConfig: &types.CodeAgentExecutionConfig{
			Runtime: types.CodeAgentRuntimeClaudeCode, CredentialType: types.CodeAgentCredentialTypeSubscription,
		},
	}, nil)
	mockStore.EXPECT().GetSessionClaudeSubscription(gomock.Any(), session).Return(nil, store.ErrNotFound)
	mockStore.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "usr_priya"}).
		Return(&types.User{ID: "usr_priya", FullName: "Priya Samuel"}, nil)

	err := h.verifySubscriptionCredentials(context.Background(), &types.DesktopAgent{SessionID: "ses_spec"})

	var missing *types.MissingSubscriptionError
	require.True(t, errors.As(err, &missing))
	assert.Equal(t, types.SubscriptionProviderClaude, missing.Provider)
	assert.Contains(t, err.Error(), "Priya Samuel's Claude subscription")
	assert.NotContains(t, err.Error(), "usr_kai")
}
