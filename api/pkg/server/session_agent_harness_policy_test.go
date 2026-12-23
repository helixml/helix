package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/store/memorystore"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const harnessPolicyOrgID = "org_harness_policy"

// harnessPolicyStore overrides harness rows for harnessPolicyOrgID only, so a
// check against any other organization ID sees the default (enabled) policy.
type harnessPolicyStore struct {
	*memorystore.MemoryStore
	disabled types.CodeAgentRuntime
	policies map[types.CodeAgentRuntime]*types.OrgCodeAgentHarness
}

func (s *harnessPolicyStore) GetOrganizationMembership(_ context.Context, q *store.GetOrganizationMembershipQuery) (*types.OrganizationMembership, error) {
	if q.OrganizationID != harnessPolicyOrgID {
		return nil, store.ErrNotFound
	}
	return &types.OrganizationMembership{OrganizationID: q.OrganizationID, UserID: q.UserID, Role: types.OrganizationRoleMember}, nil
}

func (s *harnessPolicyStore) ListTeams(_ context.Context, _ *store.ListTeamsQuery) ([]*types.Team, error) {
	return nil, nil
}

func (s *harnessPolicyStore) ListAccessGrants(_ context.Context, _ *store.ListAccessGrantsQuery) ([]*types.AccessGrant, error) {
	return nil, nil
}

func (s *harnessPolicyStore) ListProjects(_ context.Context, _ *store.ListProjectsQuery) ([]*types.Project, error) {
	return nil, nil
}

func (s *harnessPolicyStore) GetOrgCodeAgentHarness(_ context.Context, orgID string, runtime types.CodeAgentRuntime) (*types.OrgCodeAgentHarness, error) {
	if orgID != harnessPolicyOrgID {
		return nil, store.ErrNotFound
	}
	if h, ok := s.policies[runtime]; ok {
		return h, nil
	}
	if runtime != s.disabled {
		return nil, store.ErrNotFound
	}
	return &types.OrgCodeAgentHarness{OrganizationID: orgID, Runtime: runtime, Enabled: false}, nil
}

func newHarnessPolicyTestServer(t *testing.T, disabled types.CodeAgentRuntime) (*HelixAPIServer, *memorystore.MemoryStore, *types.User, *types.Session) {
	t.Helper()
	mem := memorystore.New()
	ps, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	srv := NewTestServer(&harnessPolicyStore{MemoryStore: mem, disabled: disabled}, ps)

	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser}
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	mem.SeedApp(&types.App{ID: "app_target", Owner: "user_a", AgentKind: types.AgentKindCoding, OrganizationID: harnessPolicyOrgID, Config: types.AppConfig{Helix: types.AppHelixConfig{
		Assistants: []types.AssistantConfig{{
			AgentType: types.AgentTypeZedExternal, CodeAgentRuntime: disabled,
		}},
	}}})
	session := newTestParentSession(user.ID)
	session.OrganizationID = harnessPolicyOrgID
	seedParentWithInteractions(t, mem, session, 1)
	return srv, mem, user, session
}

func TestSwitchAgentRejectsRuntimeDisabledForOrg(t *testing.T) {
	srv, mem, user, session := newHarnessPolicyTestServer(t, types.CodeAgentRuntimeZedAgent)

	rr := callSwitchAgentHTTP(t, srv, user, session.ID, SwitchAgentRequest{HelixAppID: "app_target"})
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code, "body: %s", rr.Body.String())
	assert.Contains(t, rr.Body.String(), `coding-agent runtime "zed_agent" is not enabled for this organization`)

	unchanged, err := mem.GetSession(context.Background(), session.ID)
	require.NoError(t, err)
	assert.Equal(t, session.ParentApp, unchanged.ParentApp)
}

func TestForkRejectsRuntimeDisabledForOrg(t *testing.T) {
	srv, mem, user, session := newHarnessPolicyTestServer(t, types.CodeAgentRuntimeZedAgent)

	rr := callForkHTTP(t, srv, user, session.ID, ForkSessionRequest{HelixAppID: "app_target"})
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code, "body: %s", rr.Body.String())
	assert.Contains(t, rr.Body.String(), `coding-agent runtime "zed_agent" is not enabled for this organization`)

	parent, err := mem.GetSession(context.Background(), session.ID)
	require.NoError(t, err)
	assert.False(t, parent.Metadata.Paused, "a rejected fork must not pause the parent")
}

func TestForkHTTPToAntigravityInOrg(t *testing.T) {
	mem := memorystore.New()
	ps, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	hStore := &harnessPolicyStore{
		MemoryStore: mem,
		policies:    map[types.CodeAgentRuntime]*types.OrgCodeAgentHarness{},
	}
	srv := NewTestServer(hStore, ps)

	user := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	mem.SeedApp(&types.App{
		ID:             "app_antigravity",
		Owner:          "user_a",
		AgentKind:      types.AgentKindCoding,
		OrganizationID: harnessPolicyOrgID,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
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
	seedParentWithInteractions(t, mem, session, 1)

	hStore.policies[types.CodeAgentRuntimeAntigravityCLI] = &types.OrgCodeAgentHarness{
		OrganizationID:      harnessPolicyOrgID,
		Runtime:             types.CodeAgentRuntimeAntigravityCLI,
		Enabled:             true,
		SubscriptionEnabled: boolPointer(false),
	}
	rr := callForkHTTP(t, srv, user, session.ID, ForkSessionRequest{HelixAppID: "app_antigravity"})
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code, "body: %s", rr.Body.String())
	assert.Contains(t, rr.Body.String(), "subscription credentials are not enabled")

	hStore.policies[types.CodeAgentRuntimeAntigravityCLI] = &types.OrgCodeAgentHarness{
		OrganizationID:      harnessPolicyOrgID,
		Runtime:             types.CodeAgentRuntimeAntigravityCLI,
		Enabled:             true,
		SubscriptionEnabled: boolPointer(true),
	}
	rr = callForkHTTP(t, srv, user, session.ID, ForkSessionRequest{HelixAppID: "app_antigravity"})
	require.Equal(t, http.StatusOK, rr.Code, "body: %s", rr.Body.String())
}

func TestSwitchAgentAndForkRejectCrossTenantApp(t *testing.T) {
	mem := memorystore.New()
	ps, err := pubsub.NewInMemoryNats()
	require.NoError(t, err)
	hStore := &harnessPolicyStore{
		MemoryStore: mem,
		policies:    map[types.CodeAgentRuntime]*types.OrgCodeAgentHarness{},
	}
	srv := NewTestServer(hStore, ps)
	ctx := context.Background()

	caller := &types.User{ID: "user_a", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	seedCodingAgent(mem, "app_parent", "anthropic", "claude-opus-4-7")
	mem.SeedApp(&types.App{
		ID:             "app_other_org",
		Owner:          "user_victim",
		OrganizationID: "org_other",
		AgentKind:      types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Assistants: []types.AssistantConfig{{
				AgentType:        types.AgentTypeZedExternal,
				CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
				Model:            "gpt-6-sol",
			}},
		}},
	})
	mem.SeedApp(&types.App{
		ID:        "app_other_personal",
		Owner:     "user_victim",
		AgentKind: types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Assistants: []types.AssistantConfig{{
				AgentType:        types.AgentTypeZedExternal,
				CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
				Model:            "gpt-6-sol",
			}},
		}},
	})
	mem.SeedApp(&types.App{
		ID:             "app_same_org_unshared",
		Owner:          "user_victim",
		OrganizationID: harnessPolicyOrgID,
		AgentKind:      types.AgentKindCoding,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Assistants: []types.AssistantConfig{{
				AgentType:        types.AgentTypeZedExternal,
				CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
				Model:            "gpt-6-sol",
			}},
		}},
	})

	session := newTestParentSession(caller.ID)
	session.OrganizationID = harnessPolicyOrgID
	session.Metadata.ZedThreadID = "thread_existing"
	seedParentWithInteractions(t, mem, session, 1)

	for _, targetAppID := range []string{"app_other_org", "app_other_personal", "app_same_org_unshared"} {
		t.Run("switch/"+targetAppID, func(t *testing.T) {
			rr := callSwitchAgentHTTP(t, srv, caller, session.ID, SwitchAgentRequest{HelixAppID: targetAppID})
			require.Equal(t, http.StatusForbidden, rr.Code, "body: %s", rr.Body.String())

			stored, getErr := mem.GetSession(ctx, session.ID)
			require.NoError(t, getErr)
			assert.Equal(t, session.ParentApp, stored.ParentApp)
			assert.Equal(t, session.Metadata.CodeAgentRuntime, stored.Metadata.CodeAgentRuntime)
			assert.Equal(t, "thread_existing", stored.Metadata.ZedThreadID)
		})

		t.Run("fork/"+targetAppID, func(t *testing.T) {
			rr := callForkHTTP(t, srv, caller, session.ID, ForkSessionRequest{HelixAppID: targetAppID})
			require.Equal(t, http.StatusForbidden, rr.Code, "body: %s", rr.Body.String())

			stored, getErr := mem.GetSession(ctx, session.ID)
			require.NoError(t, getErr)
			assert.False(t, stored.Metadata.Paused, "rejected cross-tenant fork must not pause parent")
			assert.Equal(t, session.ParentApp, stored.ParentApp)
		})
	}
}
