package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

func newTriggerScopeTestServer(t *testing.T) (*HelixAPIServer, *store.MockStore) {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	cfg := &config.ServerConfig{
		WebServer: config.WebServer{
			URL: "https://helix.example",
		},
	}
	return &HelixAPIServer{Cfg: cfg, Store: st}, st
}

func expectOrgLookupAndMembership(st *store.MockStore, orgID, orgName, userID string) {
	st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: orgID}).
		Return(&types.Organization{ID: orgID, Name: orgName}, nil).AnyTimes()
	if orgName != "" {
		st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{Name: orgName}).
			Return(&types.Organization{ID: orgID, Name: orgName}, nil).AnyTimes()
	}
	st.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: orgID,
		UserID:         userID,
	}).Return(&types.OrganizationMembership{
		OrganizationID: orgID,
		UserID:         userID,
		Role:           types.OrganizationRoleMember,
	}, nil).AnyTimes()
}

func sampleWebhookTrigger(id, orgID, appID, owner, secret string) *types.TriggerConfiguration {
	return &types.TriggerConfiguration{
		ID:             id,
		AppID:          appID,
		OrganizationID: orgID,
		Owner:          owner,
		OwnerType:      types.OwnerTypeUser,
		Name:           "ADO Webhook",
		Enabled:        true,
		TriggerType:    types.TriggerTypeAzureDevOps,
		Trigger: types.Trigger{
			AzureDevOps: &types.AzureDevOpsTrigger{
				Enabled:       true,
				WebhookSecret: secret,
			},
		},
	}
}

func sampleSlackTrigger(id, orgID, appID, owner, appToken, botToken string) *types.TriggerConfiguration {
	return &types.TriggerConfiguration{
		ID:             id,
		AppID:          appID,
		OrganizationID: orgID,
		Owner:          owner,
		OwnerType:      types.OwnerTypeUser,
		Name:           "Slack Bot",
		Enabled:        true,
		TriggerType:    types.TriggerTypeSlack,
		Trigger: types.Trigger{
			Slack: &types.SlackTrigger{
				Enabled:  true,
				AppToken: appToken,
				BotToken: botToken,
				Channels: []string{"C123"},
			},
		},
	}
}

func TestListTriggers_OrgKeyCrossOrgDenied(t *testing.T) {
	srv, st := newTriggerScopeTestServer(t)
	st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_b"}).
		Return(&types.Organization{ID: "org_b", Name: "org-b"}, nil)
	st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{Name: "org-b"}).
		Return(&types.Organization{ID: "org_b", Name: "org-b"}, nil)

	// No ListTriggerConfigurations expectation: cross-org must fail before querying triggers.
	_, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_b&trigger_type=azure_devops", "", orgKey("org_a"), nil))
	requireHTTPStatus(t, httpErr, http.StatusNotFound)

	_, httpErr = srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org-b&trigger_type=slack", "", orgKey("org_a"), nil))
	requireHTTPStatus(t, httpErr, http.StatusNotFound)
}

func TestListTriggers_OrgKeyDefaultsToOwnOrgAndRedactsSecrets(t *testing.T) {
	srv, st := newTriggerScopeTestServer(t)
	expectOrgLookupAndMembership(st, "org_a", "org-a", "usr_owner")

	adoTrigger := sampleWebhookTrigger("trg_ado_a", "org_a", "app_a", "usr_owner", "super-secret-ado-token")
	personalTrigger := sampleWebhookTrigger("trg_personal", "", "app_personal", "usr_owner", "personal-secret-token")

	st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
		OrganizationID: "org_a",
		Owner:          "usr_owner",
		TriggerType:    types.TriggerTypeAzureDevOps,
	}).Return([]*types.TriggerConfiguration{adoTrigger, personalTrigger}, nil)

	// Omitting org_id defaults an org-scoped key to its own org (never personal triggers).
	resp, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?trigger_type=azure_devops", "", orgKey("org_a"), nil))
	require.Nil(t, httpErr)
	require.Len(t, resp, 1)
	require.Equal(t, "trg_ado_a", resp[0].ID)
	require.Empty(t, resp[0].Trigger.AzureDevOps.WebhookSecret)
	require.Equal(t, "https://helix.example/api/v1/webhooks/trg_ado_a", resp[0].WebhookURL)
	require.NotContains(t, resp[0].WebhookURL, "token=")

	raw, err := json.Marshal(resp)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "super-secret-ado-token")
	require.NotContains(t, string(raw), "personal-secret-token")
	// Stored struct must not have been mutated.
	require.Equal(t, "super-secret-ado-token", adoTrigger.Trigger.AzureDevOps.WebhookSecret)
}

func TestListTriggers_OrgKeySlackSecretsRedacted(t *testing.T) {
	srv, st := newTriggerScopeTestServer(t)
	expectOrgLookupAndMembership(st, "org_a", "org-a", "usr_owner")

	slackTrigger := sampleSlackTrigger("trg_slack_a", "org_a", "app_a", "usr_owner", "xapp-fixture-app", "xoxb-fixture-bot")
	st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
		OrganizationID: "org_a",
		Owner:          "usr_owner",
		TriggerType:    types.TriggerTypeSlack,
	}).Return([]*types.TriggerConfiguration{slackTrigger}, nil)

	resp, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_a&trigger_type=slack", "", orgKey("org_a"), nil))
	require.Nil(t, httpErr)
	require.Len(t, resp, 1)
	require.Equal(t, maskedSecret, resp[0].Trigger.Slack.AppToken)
	require.Equal(t, maskedSecret, resp[0].Trigger.Slack.BotToken)
	require.Equal(t, []string{"C123"}, resp[0].Trigger.Slack.Channels)

	raw, err := json.Marshal(resp)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "xapp-fixture-app")
	require.NotContains(t, string(raw), "xoxb-fixture-bot")
	require.Equal(t, "xapp-fixture-app", slackTrigger.Trigger.Slack.AppToken)
	require.Equal(t, "xoxb-fixture-bot", slackTrigger.Trigger.Slack.BotToken)
}

func TestListTriggers_NonMemberPersonalKeyDenied(t *testing.T) {
	srv, st := newTriggerScopeTestServer(t)
	st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_b"}).
		Return(&types.Organization{ID: "org_b", Name: "org-b"}, nil)
	st.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: "org_b",
		UserID:         "usr_owner",
	}).Return(nil, store.ErrNotFound)

	_, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_b&trigger_type=azure_devops", "", personalKey(), nil))
	requireHTTPStatus(t, httpErr, http.StatusNotFound)
}

func TestListTriggers_SandboxAndSessionKeysWithProjectID(t *testing.T) {
	sandboxWithOrg := &types.User{
		ID:             "usr_owner",
		TokenType:      types.TokenTypeAPIKey,
		APIKeyType:     types.APIkeytypeAPI,
		OrganizationID: "org_a",
		ProjectID:      "prj_a",
		SessionID:      "sbx_123",
	}
	sessionWithoutOrg := &types.User{
		ID:         "usr_owner",
		TokenType:  types.TokenTypeAPIKey,
		APIKeyType: types.APIkeytypeAPI,
		ProjectID:  "prj_a",
		SessionID:  "ses_123",
	}
	taskConfined := &types.User{
		ID:             "usr_owner",
		TokenType:      types.TokenTypeAPIKey,
		APIKeyType:     types.APIkeytypeAPI,
		OrganizationID: "org_a",
		ProjectID:      "prj_a",
		SessionID:      "ses_123",
		SpecTaskID:     "spt_123",
		TaskConfined:   true,
	}

	t.Run("personal listing denied for project-carrying sandbox/session/task-confined keys", func(t *testing.T) {
		srv, _ := newTriggerScopeTestServer(t)
		for _, caller := range []*types.User{sandboxWithOrg, sessionWithoutOrg, taskConfined, ownerProjectKey()} {
			_, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?trigger_type=azure_devops", "", caller, nil))
			requireHTTPStatus(t, httpErr, http.StatusForbidden)
		}
	})

	t.Run("foreign org listing denied when key carries OrganizationID", func(t *testing.T) {
		srv, st := newTriggerScopeTestServer(t)
		st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_b"}).
			Return(&types.Organization{ID: "org_b", Name: "org-b"}, nil).Times(2)

		_, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_b&trigger_type=azure_devops", "", sandboxWithOrg, nil))
		requireHTTPStatus(t, httpErr, http.StatusNotFound)

		_, httpErr = srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_b&trigger_type=slack", "", taskConfined, nil))
		requireHTTPStatus(t, httpErr, http.StatusNotFound)
	})

	t.Run("foreign org listing denied when key has ProjectID without OrganizationID", func(t *testing.T) {
		srv, st := newTriggerScopeTestServer(t)
		expectOrgLookupAndMembership(st, "org_b", "org-b", "usr_owner")
		st.EXPECT().GetProject(gomock.Any(), "prj_a").
			Return(&types.Project{ID: "prj_a", OrganizationID: "org_a", DefaultHelixAppID: "app_in_project"}, nil)

		_, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_b&trigger_type=azure_devops", "", sessionWithoutOrg, nil))
		requireHTTPStatus(t, httpErr, http.StatusForbidden)
	})

	t.Run("in-org listing confines to project apps and redacts secrets without backfilling", func(t *testing.T) {
		srv, st := newTriggerScopeTestServer(t)
		expectOrgLookupAndMembership(st, "org_a", "org-a", "usr_owner")
		st.EXPECT().GetProject(gomock.Any(), "prj_a").
			Return(&types.Project{ID: "prj_a", OrganizationID: "org_a", DefaultHelixAppID: "app_in_project"}, nil)
		st.EXPECT().GetApp(gomock.Any(), "app_in_project").
			Return(&types.App{ID: "app_in_project", OrganizationID: "org_a", Owner: "usr_owner"}, nil)
		st.EXPECT().GetApp(gomock.Any(), "app_other").
			Return(&types.App{ID: "app_other", OrganizationID: "org_a", Owner: "usr_owner"}, nil)
		st.EXPECT().GetSession(gomock.Any(), "sbx_123").Return(nil, store.ErrNotFound).AnyTimes()

		inProjectTrigger := sampleWebhookTrigger("trg_in_prj", "org_a", "app_in_project", "usr_owner", "project-webhook-secret")
		otherAppTrigger := sampleWebhookTrigger("trg_other_app", "org_a", "app_other", "usr_owner", "other-app-webhook-secret")
		st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
			OrganizationID: "org_a",
			Owner:          "usr_owner",
			TriggerType:    types.TriggerTypeAzureDevOps,
		}).Return([]*types.TriggerConfiguration{inProjectTrigger, otherAppTrigger}, nil)

		resp, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org_a&trigger_type=azure_devops", "", sandboxWithOrg, nil))
		require.Nil(t, httpErr)
		require.Len(t, resp, 1)
		require.Equal(t, "trg_in_prj", resp[0].ID)
		require.Empty(t, resp[0].Trigger.AzureDevOps.WebhookSecret)
		require.Equal(t, "https://helix.example/api/v1/webhooks/trg_in_prj", resp[0].WebhookURL)
		require.NotContains(t, resp[0].WebhookURL, "token=")

		raw, err := json.Marshal(resp)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "project-webhook-secret")
		require.NotContains(t, string(raw), "other-app-webhook-secret")
	})
}

func TestListTriggers_PersonalOwnerInScopePreservesSecrets(t *testing.T) {
	t.Run("personal triggers with empty org_id", func(t *testing.T) {
		srv, st := newTriggerScopeTestServer(t)
		personalADO := sampleWebhookTrigger("trg_personal_ado", "", "app_personal", "usr_owner", "owner-personal-secret")
		orgADO := sampleWebhookTrigger("trg_org_ado", "org_a", "app_org", "usr_owner", "")
		// Note: orgADO has no secret; filtering must happen BEFORE backfill so UpdateTriggerConfiguration is never called.
		st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
			OrganizationID: "",
			Owner:          "usr_owner",
			TriggerType:    types.TriggerTypeAzureDevOps,
		}).Return([]*types.TriggerConfiguration{personalADO, orgADO}, nil)

		resp, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?trigger_type=azure_devops", "", personalKey(), nil))
		require.Nil(t, httpErr)
		require.Len(t, resp, 1)
		require.Equal(t, "trg_personal_ado", resp[0].ID)
		require.Equal(t, "https://helix.example/api/v1/webhooks/trg_personal_ado?token=owner-personal-secret", resp[0].WebhookURL)
		require.Equal(t, "owner-personal-secret", resp[0].Trigger.AzureDevOps.WebhookSecret)
	})

	t.Run("org triggers for personal owner who is an org member", func(t *testing.T) {
		srv, st := newTriggerScopeTestServer(t)
		expectOrgLookupAndMembership(st, "org_a", "org-a", "usr_owner")

		orgSlack := sampleSlackTrigger("trg_org_slack", "org_a", "app_org", "usr_owner", "xapp-owner-123", "xoxb-owner-456")
		st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
			OrganizationID: "org_a",
			Owner:          "usr_owner",
			TriggerType:    types.TriggerTypeSlack,
		}).Return([]*types.TriggerConfiguration{orgSlack}, nil)

		browserUser := &types.User{ID: "usr_owner", Email: "owner@example.com"}
		resp, httpErr := srv.listTriggers(nil, requestAs(http.MethodGet, "/api/v1/triggers?org_id=org-a&trigger_type=slack", "", browserUser, nil))
		require.Nil(t, httpErr)
		require.Len(t, resp, 1)
		require.Equal(t, "xapp-owner-123", resp[0].Trigger.Slack.AppToken)
		require.Equal(t, "xoxb-owner-456", resp[0].Trigger.Slack.BotToken)
	})
}

func TestListAppTriggers_RedactsSecretsForScopedKeyAndNonOwnerManager(t *testing.T) {
	srv, st := newTriggerScopeTestServer(t)
	app := &types.App{
		ID:             "app_a",
		OrganizationID: "org_a",
		Owner:          "usr_owner",
		AgentKind:      types.AgentKindHelix,
	}
	st.EXPECT().GetApp(gomock.Any(), "app_a").Return(app, nil).AnyTimes()
	expectOrgLookupAndMembership(st, "org_a", "org-a", "usr_owner")

	adoTrigger := sampleWebhookTrigger("trg_ado_a", "org_a", "app_a", "usr_owner", "secret-webhook-val")
	slackTrigger := sampleSlackTrigger("trg_slack_a", "org_a", "app_a", "usr_owner", "xapp-val", "xoxb-val")
	otherOwnersSlack := sampleSlackTrigger("trg_other_slack", "org_a", "app_a", "usr_other", "xapp-other", "xoxb-other")

	t.Run("org-scoped key receives redacted secrets", func(t *testing.T) {
		st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
			AppID:          "app_a",
			OrganizationID: "org_a",
		}).Return([]*types.TriggerConfiguration{adoTrigger, slackTrigger}, nil)

		req := requestAs(http.MethodGet, "/api/v1/agents/app_a/triggers", "", orgKey("org_a"), map[string]string{"agent_id": "app_a"})
		resp, httpErr := srv.listAppTriggers(nil, req)
		require.Nil(t, httpErr)
		require.Len(t, resp, 2)
		require.Empty(t, resp[0].Trigger.AzureDevOps.WebhookSecret)
		require.Equal(t, "https://helix.example/api/v1/webhooks/trg_ado_a", resp[0].WebhookURL)
		require.Equal(t, maskedSecret, resp[1].Trigger.Slack.AppToken)
		require.Equal(t, maskedSecret, resp[1].Trigger.Slack.BotToken)
	})

	t.Run("personal app manager sees own secrets but not another owner's secrets", func(t *testing.T) {
		st.EXPECT().ListTriggerConfigurations(gomock.Any(), &store.ListTriggerConfigurationsQuery{
			AppID:          "app_a",
			OrganizationID: "org_a",
		}).Return([]*types.TriggerConfiguration{adoTrigger, otherOwnersSlack}, nil)

		req := mux.SetURLVars(
			requestAs(http.MethodGet, "/api/v1/agents/app_a/triggers", "", &types.User{ID: "usr_owner"}, nil),
			map[string]string{"agent_id": "app_a"},
		)
		resp, httpErr := srv.listAppTriggers(nil, req)
		require.Nil(t, httpErr)
		require.Len(t, resp, 2)
		require.Equal(t, "https://helix.example/api/v1/webhooks/trg_ado_a?token=secret-webhook-val", resp[0].WebhookURL)
		require.Equal(t, maskedSecret, resp[1].Trigger.Slack.AppToken)
		require.Equal(t, maskedSecret, resp[1].Trigger.Slack.BotToken)
	})
}

func TestRedactTriggerConfiguration_MasksAllSecretTypesWithoutMutatingOriginal(t *testing.T) {
	orig := &types.TriggerConfiguration{
		ID:         "trg_all",
		WebhookURL: "https://helix.example/api/v1/webhooks/trg_all?token=raw-webhook",
		Trigger: types.Trigger{
			AzureDevOps: &types.AzureDevOpsTrigger{Enabled: true, WebhookSecret: "raw-webhook"},
			Slack:       &types.SlackTrigger{Enabled: true, AppToken: "xapp-raw", BotToken: "xoxb-raw"},
			Teams:       &types.TeamsTrigger{Enabled: true, AppID: "teams-id", AppPassword: "teams-password-raw"},
			Crisp:       &types.CrispTrigger{Enabled: true, Identifier: "crisp-id", Token: "crisp-token-raw"},
		},
	}

	redacted := redactTriggerConfiguration(orig)
	require.Empty(t, redacted.WebhookURL)
	require.Empty(t, redacted.Trigger.AzureDevOps.WebhookSecret)
	require.Equal(t, maskedSecret, redacted.Trigger.Slack.AppToken)
	require.Equal(t, maskedSecret, redacted.Trigger.Slack.BotToken)
	require.Equal(t, maskedSecret, redacted.Trigger.Teams.AppPassword)
	require.Equal(t, "teams-id", redacted.Trigger.Teams.AppID)
	require.Equal(t, maskedSecret, redacted.Trigger.Crisp.Token)
	require.Equal(t, "crisp-id", redacted.Trigger.Crisp.Identifier)

	// Original must remain untouched.
	require.Equal(t, "raw-webhook", orig.Trigger.AzureDevOps.WebhookSecret)
	require.Equal(t, "xapp-raw", orig.Trigger.Slack.AppToken)
	require.Equal(t, "xoxb-raw", orig.Trigger.Slack.BotToken)
	require.Equal(t, "teams-password-raw", orig.Trigger.Teams.AppPassword)
	require.Equal(t, "crisp-token-raw", orig.Trigger.Crisp.Token)
}

func TestCanViewTriggerSecrets(t *testing.T) {
	trg := &types.TriggerConfiguration{ID: "trg_1", Owner: "usr_owner"}
	require.True(t, canViewTriggerSecrets(&types.User{ID: "usr_owner"}, trg))
	require.True(t, canViewTriggerSecrets(personalKey(), trg))
	require.False(t, canViewTriggerSecrets(&types.User{ID: "usr_other"}, trg))
	require.False(t, canViewTriggerSecrets(orgKey("org_a"), trg))
	require.False(t, canViewTriggerSecrets(ownerProjectKey(), trg))
	require.False(t, canViewTriggerSecrets(&types.User{ID: "usr_owner", SessionID: "ses_1"}, trg))
	require.False(t, canViewTriggerSecrets(&types.User{ID: "usr_owner", SpecTaskID: "spt_1"}, trg))
	require.False(t, canViewTriggerSecrets(&types.User{ID: "usr_owner", TaskConfined: true}, trg))
	require.False(t, canViewTriggerSecrets(&types.User{ID: "usr_owner", AppID: "app_1"}, trg))
	require.False(t, canViewTriggerSecrets(&types.User{
		ID:         "usr_owner",
		TokenType:  types.TokenTypeAPIKey,
		APIKeyType: types.APIkeytypeEmbed,
	}, trg))
	require.False(t, canViewTriggerSecrets(nil, trg))
	require.False(t, canViewTriggerSecrets(personalKey(), nil))
}
