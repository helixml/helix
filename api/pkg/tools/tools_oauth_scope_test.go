package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/helixml/helix/api/pkg/oauth"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestRunAPIActionWithParameters_RefusesPersonalOAuthForScopedCredentials(t *testing.T) {
	var hits atomic.Int32
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":1,"name":"rex"}`))
	}))
	defer ts.Close()

	strategy := &ChainStrategy{httpClient: ts.Client()}

	makeTool := func() *types.Tool {
		return &types.Tool{
			Name:     "pets",
			ToolType: types.ToolTypeAPI,
			Config: types.ToolConfig{API: &types.ToolAPIConfig{
				URL:           ts.URL,
				Schema:        petStoreAPISpec,
				OAuthProvider: "github",
			}},
		}
	}

	for name, scopedUser := range map[string]*types.User{
		"org key": {
			ID: "usr_owner", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a",
		},
		"project session key": {
			ID: "usr_owner", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "ses_a",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := oauth.WithPersonalOAuthPolicy(context.Background(), scopedUser)
			_, err := strategy.RunAPIActionWithParameters(ctx, &types.RunAPIActionRequest{
				Tool:        makeTool(),
				Action:      "showPetById",
				Parameters:  map[string]interface{}{"petId": "1"},
				OAuthTokens: map[string]string{"github": "gho_secret_personal_token"},
			})
			require.ErrorIs(t, err, oauth.ErrPersonalOAuthNotAllowed)
			require.Zero(t, hits.Load(), "scoped credential must not send any outbound request")
		})
	}

	t.Run("personal credential succeeds with OAuth bearer token", func(t *testing.T) {
		personalUser := &types.User{
			ID: "usr_owner", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
		}
		ctx := oauth.WithPersonalOAuthPolicy(context.Background(), personalUser)
		resp, err := strategy.RunAPIActionWithParameters(ctx, &types.RunAPIActionRequest{
			Tool:        makeTool(),
			Action:      "showPetById",
			Parameters:  map[string]interface{}{"petId": "1"},
			OAuthTokens: map[string]string{"github": "gho_secret_personal_token"},
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, int32(1), hits.Load())
		require.Equal(t, "Bearer gho_secret_personal_token", gotAuth)
	})
}
