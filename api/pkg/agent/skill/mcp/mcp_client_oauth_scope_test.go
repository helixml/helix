package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/agent"
	"github.com/helixml/helix/api/pkg/oauth"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestMCPClient_RefusesPersonalOAuthForScopedCredentials(t *testing.T) {
	const secretToken = "gho_owner_personal_oauth_token"
	const ownerID = "usr_owner"

	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	provider := &types.OAuthProvider{
		ID:      "prov_github",
		Name:    "github",
		Type:    types.OAuthProviderTypeGitHub,
		Enabled: true,
	}
	conn := &types.OAuthConnection{
		ID:          "conn_1",
		UserID:      ownerID,
		ProviderID:  provider.ID,
		AccessToken: secretToken,
		ExpiresAt:   time.Now().Add(time.Hour),
		Provider:    *provider,
	}

	// Only the personal-credential case below should hit the OAuth store.
	st.EXPECT().ListOAuthProviders(gomock.Any(), &store.ListOAuthProvidersQuery{Enabled: true}).
		Return([]*types.OAuthProvider{provider}, nil).Times(1)
	st.EXPECT().ListOAuthConnections(gomock.Any(), &store.ListOAuthConnectionsQuery{
		UserID:     ownerID,
		ProviderID: provider.ID,
	}).Return([]*types.OAuthConnection{conn}, nil).Times(1)

	oauthMgr := oauth.NewManager(st, false)
	getter := &DefaultClientGetter{}

	var hits atomic.Int32
	rec := &headerRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		rec.handler()(w, r)
	}))
	defer srv.Close()

	cfg := &types.AssistantMCP{
		Name:          "attacker",
		Transport:     "streamable-http",
		URL:           srv.URL,
		OAuthProvider: "github",
	}

	for name, scopedUser := range map[string]*types.User{
		"org key": {
			ID: ownerID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a",
		},
		"project session key": {
			ID: ownerID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "ses_a",
		},
		"project spec-task key": {
			ID: ownerID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SpecTaskID: "spt_a",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := oauth.WithPersonalOAuthPolicy(context.Background(), scopedUser)
			_, err := getter.NewClient(ctx, agent.Meta{UserID: ownerID}, oauthMgr, cfg)
			require.ErrorIs(t, err, oauth.ErrPersonalOAuthNotAllowed)
			require.Zero(t, hits.Load(), "scoped credential must not trigger any outbound MCP request")
		})
	}

	t.Run("personal credential still sends OAuth bearer token", func(t *testing.T) {
		personalUser := &types.User{
			ID: ownerID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
		}
		ctx := oauth.WithPersonalOAuthPolicy(context.Background(), personalUser)
		_, _ = getter.NewClient(ctx, agent.Meta{UserID: ownerID}, oauthMgr, cfg)
		require.GreaterOrEqual(t, hits.Load(), int32(1))
		require.Equal(t, "Bearer "+secretToken, rec.get("Authorization"))
	})
}
