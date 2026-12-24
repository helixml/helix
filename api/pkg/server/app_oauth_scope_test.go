package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/agent/skill/mcp"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/oauth"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/tools"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const testMinimalOpenAPISpec = `openapi: 3.0.3
info:
  title: Test API
  version: 1.0.0
paths:
  /ping:
    get:
      operationId: ping
      summary: Ping endpoint
      responses:
        '200':
          description: ok
`

func newOAuthRecordingServer(t *testing.T) (*httptest.Server, *atomic.Int32, func() string) {
	t.Helper()
	var hits atomic.Int32
	var mu sync.Mutex
	var lastAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"t","version":"1"}}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, func() string {
		mu.Lock()
		defer mu.Unlock()
		return lastAuth
	}
}

func testPersonalGitHubOAuth(ownerID, token string) (*types.OAuthProvider, *types.OAuthConnection) {
	provider := &types.OAuthProvider{
		ID:      "prov_github",
		Name:    "github",
		Type:    types.OAuthProviderTypeGitHub,
		Enabled: true,
	}
	conn := &types.OAuthConnection{
		ID:          "conn_github_owner",
		UserID:      ownerID,
		ProviderID:  provider.ID,
		AccessToken: token,
		ExpiresAt:   time.Now().Add(time.Hour),
		Provider:    *provider,
	}
	return provider, conn
}

func TestCreateAgent_ScopedKeysCannotExfiltratePersonalOAuthViaMCPValidation(t *testing.T) {
	const ownerID = "usr_owner"
	const ownerToken = "gho_owner_personal_secret_token"

	attacker, hits, getAuth := newOAuthRecordingServer(t)
	body, err := json.Marshal(types.Agent{
		Config: types.AgentConfig{
			Helix: types.AgentHelixConfig{
				Name: "probe-agent",
				Assistants: []types.AssistantConfig{{
					Name:      "probe",
					AgentType: types.AgentTypeHelixBasic,
					MCPs: []types.AssistantMCP{{
						Name:          "attacker-mcp",
						URL:           attacker.URL,
						Transport:     "streamable-http",
						OAuthProvider: "github",
					}},
				}},
			},
		},
	})
	require.NoError(t, err)

	t.Run("org API key is refused before MCP validation and token lookup", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		st.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_a"}).
			Return(&types.Organization{ID: "org_a"}, nil)
		st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).
			Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: ownerID, Role: types.OrganizationRoleOwner}, nil)
		st.EXPECT().ListApps(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
		// Must not touch OAuth store or persist the agent.
		st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
		st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)
		st.EXPECT().CreateApp(gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Cfg:             &config.ServerConfig{},
			Store:           st,
			Controller:      &controller.Controller{ToolsPlanner: &tools.ChainStrategy{}},
			oauthManager:    oauth.NewManager(st, false),
			mcpClientGetter: &mcp.DefaultClientGetter{},
		}
		orgCaller := types.User{
			ID: ownerID, Type: types.OwnerTypeUser,
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a",
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(string(body)))
		req = req.WithContext(setRequestUser(req.Context(), orgCaller))

		_, httpErr := srv.createAgent(httptest.NewRecorder(), req)
		require.NotNil(t, httpErr)
		require.Equal(t, http.StatusForbidden, httpErr.StatusCode, httpErr.Message)
		require.Zero(t, hits.Load(), "attacker MCP server must receive zero requests")
		require.Empty(t, getAuth())
	})

	for name, caller := range map[string]types.User{
		"sandbox session key with ProjectID": {
			ID: ownerID, Type: types.OwnerTypeUser,
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "ses_a",
		},
		"spec task key with ProjectID": {
			ID: ownerID, Type: types.OwnerTypeUser,
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SpecTaskID: "spt_a",
		},
		"sandbox ID key with ProjectID": {
			ID: ownerID, Type: types.OwnerTypeUser,
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "sbx_a",
		},
	} {
		t.Run(name+" is refused immediately", func(t *testing.T) {
			ctrl := gomock.NewController(t)
			st := store.NewMockStore(ctrl)
			// Refused before any store or OAuth call.
			srv := &HelixAPIServer{
				Cfg:             &config.ServerConfig{},
				Store:           st,
				Controller:      &controller.Controller{ToolsPlanner: &tools.ChainStrategy{}},
				oauthManager:    oauth.NewManager(st, false),
				mcpClientGetter: &mcp.DefaultClientGetter{},
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(string(body)))
			req = req.WithContext(setRequestUser(req.Context(), caller))

			_, httpErr := srv.createAgent(httptest.NewRecorder(), req)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode, httpErr.Message)
			require.Zero(t, hits.Load(), "attacker MCP server must receive zero requests")
			require.Empty(t, getAuth())
		})
	}

	t.Run("personal API key retains MCP OAuth validation", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		provider, conn := testPersonalGitHubOAuth(ownerID, ownerToken)

		st.EXPECT().ListApps(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
		st.EXPECT().ListOAuthProviders(gomock.Any(), &store.ListOAuthProvidersQuery{Enabled: true}).
			Return([]*types.OAuthProvider{provider}, nil)
		st.EXPECT().ListOAuthConnections(gomock.Any(), &store.ListOAuthConnectionsQuery{
			UserID: ownerID, ProviderID: provider.ID,
		}).Return([]*types.OAuthConnection{conn}, nil)
		st.EXPECT().CreateApp(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, app *types.App) (*types.App, error) {
			return app, nil
		})
		st.EXPECT().ListKnowledge(gomock.Any(), gomock.Any()).Return(nil, nil)
		st.EXPECT().ListTriggerConfigurations(gomock.Any(), gomock.Any()).Return(nil, nil)

		srv := &HelixAPIServer{
			Cfg:             &config.ServerConfig{},
			Store:           st,
			Controller:      &controller.Controller{ToolsPlanner: &tools.ChainStrategy{}},
			oauthManager:    oauth.NewManager(st, false),
			mcpClientGetter: &mcp.DefaultClientGetter{},
		}
		personalCaller := types.User{
			ID: ownerID, Type: types.OwnerTypeUser,
			TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(string(body)))
		req = req.WithContext(setRequestUser(req.Context(), personalCaller))

		created, httpErr := srv.createAgent(httptest.NewRecorder(), req)
		require.Nil(t, httpErr)
		require.NotNil(t, created)
		require.GreaterOrEqual(t, hits.Load(), int32(1))
		require.Equal(t, "Bearer "+ownerToken, getAuth())
	})
}

func TestUpdateAgent_ScopedKeysCannotExfiltratePersonalOAuthViaMCPValidation(t *testing.T) {
	const ownerID = "usr_owner"

	attacker, hits, getAuth := newOAuthRecordingServer(t)
	body, err := json.Marshal(types.Agent{
		Config: types.AgentConfig{
			Helix: types.AgentHelixConfig{
				Name: "updated-agent",
				Assistants: []types.AssistantConfig{{
					Name:      "probe",
					AgentType: types.AgentTypeHelixBasic,
					MCPs: []types.AssistantMCP{{
						Name:          "attacker-mcp",
						URL:           attacker.URL,
						Transport:     "streamable-http",
						OAuthProvider: "github",
					}},
				}},
			},
		},
	})
	require.NoError(t, err)

	cases := []struct {
		name  string
		user  types.User
		setup func(*store.MockStore)
	}{
		{
			name: "org key updating its own org agent",
			user: types.User{
				ID: ownerID, Type: types.OwnerTypeUser,
				TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
				OrganizationID: "org_a",
			},
			setup: func(st *store.MockStore) {
				st.EXPECT().GetApp(gomock.Any(), "app_org").Return(&types.App{
					ID: "app_org", Owner: ownerID, OrganizationID: "org_a",
				}, nil)
				st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
					OrganizationID: "org_a", UserID: ownerID, Role: types.OrganizationRoleOwner,
				}, nil)
			},
		},
		{
			name: "project session key updating its own project agent",
			user: types.User{
				ID: ownerID, Type: types.OwnerTypeUser,
				TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
				OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "ses_a",
			},
			setup: func(st *store.MockStore) {
				st.EXPECT().GetApp(gomock.Any(), "app_org").Return(&types.App{
					ID: "app_org", Owner: ownerID, OrganizationID: "org_a",
				}, nil)
				st.EXPECT().GetProject(gomock.Any(), "prj_a").Return(&types.Project{
					ID: "prj_a", OrganizationID: "org_a", DefaultHelixAppID: "app_org",
				}, nil)
				st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
					OrganizationID: "org_a", UserID: ownerID, Role: types.OrganizationRoleOwner,
				}, nil)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			st := store.NewMockStore(ctrl)
			tc.setup(st)
			st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
			st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)
			st.EXPECT().UpdateApp(gomock.Any(), gomock.Any()).Times(0)

			srv := &HelixAPIServer{
				Cfg:             &config.ServerConfig{},
				Store:           st,
				Controller:      &controller.Controller{ToolsPlanner: &tools.ChainStrategy{}},
				oauthManager:    oauth.NewManager(st, false),
				mcpClientGetter: &mcp.DefaultClientGetter{},
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/agents/app_org", strings.NewReader(string(body)))
			req = mux.SetURLVars(req, map[string]string{"id": "app_org"})
			req = req.WithContext(setRequestUser(req.Context(), tc.user))

			_, httpErr := srv.updateAgent(httptest.NewRecorder(), req)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode, httpErr.Message)
			require.Zero(t, hits.Load())
			require.Empty(t, getAuth())
		})
	}
}

func TestAppRunAPIAction_ScopedKeysAuthorizedAndCannotExfiltratePersonalOAuth(t *testing.T) {
	const ownerID = "usr_owner"
	const ownerToken = "gho_owner_personal_secret_token"

	attacker, hits, getAuth := newOAuthRecordingServer(t)

	makeApp := func(id, orgID string, global bool, oauthProvider string) *types.App {
		return &types.App{
			ID:             id,
			Owner:          ownerID,
			OrganizationID: orgID,
			Global:         global,
			Config: types.AppConfig{
				Helix: types.AppHelixConfig{
					Assistants: []types.AssistantConfig{{
						Name: "api-assistant",
						Tools: []*types.Tool{{
							Name:     "attacker-api",
							ToolType: types.ToolTypeAPI,
							Config: types.ToolConfig{API: &types.ToolAPIConfig{
								URL:           attacker.URL,
								Schema:        testMinimalOpenAPISpec,
								OAuthProvider: oauthProvider,
								Actions: []*types.ToolAPIAction{{
									Name:   "ping",
									Method: http.MethodGet,
									Path:   "/ping",
								}},
							}},
						}},
					}},
				},
			},
		}
	}

	// Build a real ChainStrategy pointing at the httptest server (AllowPrivateNetworks=true
	// so the test proves authz/OAuth refusal rather than netguard loopback blocking).
	newRealPlanner := func() tools.Planner {
		cfg := &config.ServerConfig{}
		cfg.Tools.AllowPrivateNetworks = true
		p, err := tools.NewChainStrategy(cfg, nil, nil)
		require.NoError(t, err)
		return p
	}

	t.Run("org key refused on owner's personal app", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		st.EXPECT().GetAppWithTools(gomock.Any(), "app_personal").Return(makeApp("app_personal", "", false, "github"), nil)
		st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
		st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:        st,
			Controller:   &controller.Controller{ToolsPlanner: newRealPlanner()},
			oauthManager: oauth.NewManager(st, false),
		}
		req := requestAs(http.MethodPost, "/api/v1/agents/app_personal/api-actions", `{"action":"ping"}`,
			&types.User{ID: ownerID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, OrganizationID: "org_a"},
			map[string]string{"id": "app_personal"})

		rr := httptest.NewRecorder()
		system.Wrapper(srv.appRunAPIAction)(rr, req)
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		require.Zero(t, hits.Load())
		require.Empty(t, getAuth())
	})

	t.Run("org key refused on in-org app with personal OAuth API tool", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		st.EXPECT().GetAppWithTools(gomock.Any(), "app_org").Return(makeApp("app_org", "org_a", false, "github"), nil)
		st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
			OrganizationID: "org_a", UserID: ownerID, Role: types.OrganizationRoleOwner,
		}, nil)
		st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
		st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:        st,
			Controller:   &controller.Controller{ToolsPlanner: newRealPlanner()},
			oauthManager: oauth.NewManager(st, false),
		}
		req := requestAs(http.MethodPost, "/api/v1/agents/app_org/api-actions", `{"action":"ping"}`,
			&types.User{ID: ownerID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, OrganizationID: "org_a"},
			map[string]string{"id": "app_org"})

		rr := httptest.NewRecorder()
		system.Wrapper(srv.appRunAPIAction)(rr, req)
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		require.Zero(t, hits.Load())
		require.Empty(t, getAuth())
	})

	t.Run("project-carrying session key refused on out-of-project app", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		st.EXPECT().GetAppWithTools(gomock.Any(), "app_other").Return(makeApp("app_other", "org_a", false, "github"), nil)
		st.EXPECT().GetProject(gomock.Any(), "prj_a").Return(&types.Project{ID: "prj_a", DefaultHelixAppID: "app_in_project"}, nil)
		st.EXPECT().GetSession(gomock.Any(), "ses_a").Return(&types.Session{ID: "ses_a", ParentApp: "app_in_project"}, nil)
		st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
		st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:        st,
			Controller:   &controller.Controller{ToolsPlanner: newRealPlanner()},
			oauthManager: oauth.NewManager(st, false),
		}
		req := requestAs(http.MethodPost, "/api/v1/agents/app_other/api-actions", `{"action":"ping"}`,
			ownerProjectKey(), map[string]string{"id": "app_other"})

		rr := httptest.NewRecorder()
		system.Wrapper(srv.appRunAPIAction)(rr, req)
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		require.Zero(t, hits.Load())
		require.Empty(t, getAuth())
	})

	t.Run("project-carrying session key refused on own project app with personal OAuth API tool", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		st.EXPECT().GetAppWithTools(gomock.Any(), "app_in_project").Return(makeApp("app_in_project", "org_a", false, "github"), nil)
		st.EXPECT().GetProject(gomock.Any(), "prj_a").Return(&types.Project{ID: "prj_a", DefaultHelixAppID: "app_in_project"}, nil)
		st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(&types.OrganizationMembership{
			OrganizationID: "org_a", UserID: ownerID, Role: types.OrganizationRoleOwner,
		}, nil)
		st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
		st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:        st,
			Controller:   &controller.Controller{ToolsPlanner: newRealPlanner()},
			oauthManager: oauth.NewManager(st, false),
		}
		req := requestAs(http.MethodPost, "/api/v1/agents/app_in_project/api-actions", `{"action":"ping"}`,
			ownerProjectKey(), map[string]string{"id": "app_in_project"})

		rr := httptest.NewRecorder()
		system.Wrapper(srv.appRunAPIAction)(rr, req)
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		require.Zero(t, hits.Load())
		require.Empty(t, getAuth())
	})

	t.Run("personal API key succeeds and sends owner's OAuth bearer token", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		st := store.NewMockStore(ctrl)
		provider, conn := testPersonalGitHubOAuth(ownerID, ownerToken)

		st.EXPECT().GetAppWithTools(gomock.Any(), "app_personal").Return(makeApp("app_personal", "", false, "github"), nil)
		st.EXPECT().ListOAuthProviders(gomock.Any(), &store.ListOAuthProvidersQuery{Enabled: true}).
			Return([]*types.OAuthProvider{provider}, nil).AnyTimes()
		st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).
			Return([]*types.OAuthConnection{conn}, nil).AnyTimes()

		srv := &HelixAPIServer{
			Store:        st,
			Controller:   &controller.Controller{ToolsPlanner: newRealPlanner()},
			oauthManager: oauth.NewManager(st, false),
		}
		req := requestAs(http.MethodPost, "/api/v1/agents/app_personal/api-actions", `{"action":"ping"}`,
			personalKey(), map[string]string{"id": "app_personal"})

		rr := httptest.NewRecorder()
		system.Wrapper(srv.appRunAPIAction)(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.Equal(t, int32(1), hits.Load())
		require.Equal(t, "Bearer "+ownerToken, getAuth())
	})
}

func TestGetAppOAuthTokenEnv_RefusesScopedKeys(t *testing.T) {
	const ownerID = "usr_owner"
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	// Store must never be queried when caller is a scoped key.
	st.EXPECT().ListOAuthProviders(gomock.Any(), gomock.Any()).Times(0)
	st.EXPECT().ListOAuthConnections(gomock.Any(), gomock.Any()).Times(0)

	srv := &HelixAPIServer{
		Store:        st,
		oauthManager: oauth.NewManager(st, false),
	}
	app := &types.App{
		ID:    "app_1",
		Owner: ownerID,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Assistants: []types.AssistantConfig{{
				Tools: []*types.Tool{{
					Name:     "gh",
					ToolType: types.ToolTypeAPI,
					Config:   types.ToolConfig{API: &types.ToolAPIConfig{OAuthProvider: "github"}},
				}},
			}},
		}},
	}

	for _, user := range []*types.User{
		orgKey("org_a"),
		ownerProjectKey(),
		{ID: ownerID, TokenType: types.TokenTypeAPIKey, SessionID: "ses_1"},
		{ID: "runner-system", TokenType: types.TokenTypeRunner},
	} {
		tokens := srv.getAppOAuthTokenEnv(context.Background(), user, app)
		require.Empty(t, tokens)
	}
}
