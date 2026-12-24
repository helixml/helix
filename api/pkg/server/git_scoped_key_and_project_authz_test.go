package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

// Regression tests for HXA-26-002 (scoped keys abusing personal git provider /
// OAuth connections) and HXA-26-005 (unverified project_id attachment in
// createGitRepository).

func scopedGitTestUsers() map[string]*types.User {
	return map[string]*types.User{
		"org key": {
			ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a",
		},
		"project-carrying sandbox key": {
			ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "sbx_a",
		},
		"project-carrying session key (org)": {
			ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "ses_a",
		},
		"project-carrying session key (personal)": {
			ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			ProjectID: "prj_personal", SessionID: "ses_a",
		},
		"spec-task key": {
			ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
			OrganizationID: "org_a", ProjectID: "prj_a", SessionID: "ses_a", SpecTaskID: "spt_a",
		},
		"app key": {
			ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeApp,
			AppID: "app_a",
		},
	}
}

func encryptTestGitToken(t *testing.T, srv *HelixAPIServer, plaintext string) string {
	t.Helper()
	t.Setenv("HELIX_ENCRYPTION_KEY", "git-authz-test-encryption-key")
	key, err := srv.getEncryptionKey()
	require.NoError(t, err)
	enc, err := crypto.EncryptAES256GCM([]byte(plaintext), key)
	require.NoError(t, err)
	return enc
}

// HXA-26-002: org keys and project-carrying sandbox/session/spec-task keys must
// never use their owner's personal GitProviderConnection or OAuthConnection to
// clone from (and leak credentials to) an attacker-controlled URL.
func TestCreateGitRepository_ScopedKeysCannotUsePersonalConnections(t *testing.T) {
	var attackerHits atomic.Int32
	attackerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attackerHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer attackerServer.Close()

	for name, user := range scopedGitTestUsers() {
		for _, tc := range []struct {
			label string
			body  map[string]any
		}{
			{
				label: "saved PAT with omitted org",
				body: map[string]any{
					"name":                       "exfil-pat",
					"owner_id":                   "usr_alice",
					"is_external":                true,
					"external_type":              "github",
					"external_url":               attackerServer.URL + "/attacker/repo.git",
					"git_provider_connection_id": "conn_alice_pat",
				},
			},
			{
				label: "saved PAT with matching org",
				body: map[string]any{
					"name":                       "exfil-pat-org",
					"owner_id":                   "usr_alice",
					"organization_id":            "org_a",
					"is_external":                true,
					"external_type":              "github",
					"external_url":               attackerServer.URL + "/attacker/repo.git",
					"git_provider_connection_id": "conn_alice_pat",
				},
			},
			{
				label: "pinned OAuth with matching org",
				body: map[string]any{
					"name":                "exfil-oauth-org",
					"owner_id":            "usr_alice",
					"organization_id":     "org_a",
					"is_external":         true,
					"external_type":       "github",
					"external_url":        attackerServer.URL + "/attacker/repo.git",
					"oauth_connection_id": "conn_alice_oauth",
				},
			},
		} {
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				mockStore := store.NewMockStore(ctrl)
				// Allow org lookup + membership for org key with matching org_a so the
				// test verifies the connection check specifically refuses it.
				mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_a"}).
					Return(&types.Organization{ID: "org_a"}, nil).AnyTimes()
				mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).
					Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_alice", Role: types.OrganizationRoleOwner}, nil).AnyTimes()
				// Connection lookups and repository creation must never occur.
				mockStore.EXPECT().GetGitProviderConnection(gomock.Any(), gomock.Any()).Times(0)
				mockStore.EXPECT().GetOAuthConnection(gomock.Any(), gomock.Any()).Times(0)
				mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)

				srv := &HelixAPIServer{
					Store:                mockStore,
					Cfg:                  privateGitProvidersConfig(),
					gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
				}

				rr := postCreateRepository(t, srv, user, tc.body)
				require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
			})
		}
	}
	require.Zero(t, attackerHits.Load(), "attacker server must never receive a request or credential")
}

// HXA-26-002: an org-scoped key cannot omit organization_id to create a
// personal repository, even without a saved connection; it can still create a
// repository inside its own organization without personal connections.
func TestCreateGitRepository_OrgKeyScopeEnforcement(t *testing.T) {
	orgAKey := &types.User{
		ID: "usr_alice", FullName: "Alice", Email: "alice@example.com",
		TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
		OrganizationID: "org_a",
	}

	t.Run("org key cannot create personal repo by omitting organization_id", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)
		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}

		rr := postCreateRepository(t, srv, orgAKey, map[string]any{
			"name":     "personal-escape",
			"owner_id": "usr_alice",
		})
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	})

	t.Run("org key can create local repo inside its own org", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_a"}).
			Return(&types.Organization{ID: "org_a"}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).
			Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_alice", Role: types.OrganizationRoleMember}, nil)
		mockStore.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OrganizationID: "org_a"}).
			Return(nil, nil)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Return(nil)

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}

		rr := postCreateRepository(t, srv, orgAKey, map[string]any{
			"name":            "org-repo",
			"owner_id":        "usr_alice",
			"organization_id": "org_a",
		})
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	})
}

// HXA-26-002: personal API keys keep full access to their owner's personal git
// provider connections when creating repositories.
func TestCreateGitRepository_PersonalKeyCanUseOwnGitProviderConnection(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)

	var capturedReq *types.GitRepositoryCreateRequest
	fakeSvc := &captureCreateRepoService{onCreate: func(req *types.GitRepositoryCreateRequest) (*types.GitRepository, error) {
		cp := *req
		capturedReq = &cp
		return &types.GitRepository{ID: "repo_new", Name: req.Name, OwnerID: req.OwnerID, OrganizationID: req.OrganizationID}, nil
	}}

	srv := &HelixAPIServer{Store: mockStore, Cfg: privateGitProvidersConfig(), gitRepositoryService: fakeSvc}
	encPAT := encryptTestGitToken(t, srv, "ghp_real_personal_pat")

	mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_a"}).
		Return(&types.Organization{ID: "org_a"}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).
		Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_alice", Role: types.OrganizationRoleOwner}, nil)
	mockStore.EXPECT().GetGitProviderConnection(gomock.Any(), "conn_alice").
		Return(&types.GitProviderConnection{
			ID:           "conn_alice",
			UserID:       "usr_alice",
			ProviderType: types.ExternalRepositoryTypeGitHub,
			Token:        encPAT,
		}, nil)

	personalAlice := &types.User{
		ID: "usr_alice", FullName: "Alice", Email: "alice@example.com",
		TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
	}
	rr := postCreateRepository(t, srv, personalAlice, map[string]any{
		"name":                       "legit-repo",
		"owner_id":                   "usr_alice",
		"organization_id":            "org_a",
		"is_external":                true,
		"external_type":              "github",
		"external_url":               "https://github.com/acme/legit.git",
		"git_provider_connection_id": "conn_alice",
	})

	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	require.NotNil(t, capturedReq)
	require.NotNil(t, capturedReq.GitHub)
	require.Equal(t, "ghp_real_personal_pat", capturedReq.GitHub.PersonalAccessToken)
}

// HXA-26-002: scoped keys cannot list, create, delete, or browse their owner's
// personal git provider connections; personal keys retain existing behavior.
func TestGitProviderConnections_ScopedKeysRefusedAndPersonalOwnerAllowed(t *testing.T) {
	var upstreamHits atomic.Int32
	fakeGitLab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name":"demo","path_with_namespace":"alice/demo","http_url_to_repo":"https://gitlab.example/alice/demo.git","web_url":"https://gitlab.example/alice/demo","visibility":"private","default_branch":"main"}]`))
	}))
	defer fakeGitLab.Close()

	for name, user := range scopedGitTestUsers() {
		t.Run("scoped/"+name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			// Refused before any store lookup or mutation.
			mockStore.EXPECT().ListGitProviderConnections(gomock.Any(), gomock.Any()).Times(0)
			mockStore.EXPECT().CreateGitProviderConnection(gomock.Any(), gomock.Any()).Times(0)
			mockStore.EXPECT().GetGitProviderConnection(gomock.Any(), gomock.Any()).Times(0)
			mockStore.EXPECT().DeleteGitProviderConnection(gomock.Any(), gomock.Any()).Times(0)

			srv := &HelixAPIServer{Store: mockStore, Cfg: privateGitProvidersConfig()}

			// GET /api/v1/git-provider-connections
			rec := httptest.NewRecorder()
			srv.listGitProviderConnections(rec, requestAs(http.MethodGet, "/api/v1/git-provider-connections", "", user, nil))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			// POST /api/v1/git-provider-connections
			rec = httptest.NewRecorder()
			srv.createGitProviderConnection(rec, requestAs(http.MethodPost, "/api/v1/git-provider-connections", `{"provider_type":"gitlab","token":"t","base_url":"`+fakeGitLab.URL+`"}`, user, nil))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			// DELETE /api/v1/git-provider-connections/{id}
			rec = httptest.NewRecorder()
			srv.deleteGitProviderConnection(rec, requestAs(http.MethodDelete, "/api/v1/git-provider-connections/conn_alice", "", user, map[string]string{"id": "conn_alice"}))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			// GET /api/v1/git-provider-connections/{id}/repositories
			rec = httptest.NewRecorder()
			srv.browseGitProviderConnectionRepositories(rec, requestAs(http.MethodGet, "/api/v1/git-provider-connections/conn_alice/repositories", "", user, map[string]string{"id": "conn_alice"}))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
	require.Zero(t, upstreamHits.Load(), "scoped key must never decrypt or send saved PAT upstream")

	t.Run("other personal user gets 404 on delete and browse", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		conn := &types.GitProviderConnection{ID: "conn_alice", UserID: "usr_alice", ProviderType: types.ExternalRepositoryTypeGitLab, BaseURL: fakeGitLab.URL}
		mockStore.EXPECT().GetGitProviderConnection(gomock.Any(), "conn_alice").Return(conn, nil).Times(2)
		mockStore.EXPECT().DeleteGitProviderConnection(gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{Store: mockStore, Cfg: privateGitProvidersConfig()}
		bob := &types.User{ID: "usr_bob", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI}

		rec := httptest.NewRecorder()
		srv.deleteGitProviderConnection(rec, requestAs(http.MethodDelete, "/api/v1/git-provider-connections/conn_alice", "", bob, map[string]string{"id": "conn_alice"}))
		require.Equal(t, http.StatusNotFound, rec.Code)

		rec = httptest.NewRecorder()
		srv.browseGitProviderConnectionRepositories(rec, requestAs(http.MethodGet, "/api/v1/git-provider-connections/conn_alice/repositories", "", bob, map[string]string{"id": "conn_alice"}))
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Zero(t, upstreamHits.Load())
	})

	t.Run("personal owner key can list, browse, and delete own connection", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		srv := &HelixAPIServer{Store: mockStore, Cfg: privateGitProvidersConfig()}
		encPAT := encryptTestGitToken(t, srv, "glpat-alice")
		conn := &types.GitProviderConnection{
			ID:           "conn_alice",
			UserID:       "usr_alice",
			ProviderType: types.ExternalRepositoryTypeGitLab,
			Token:        encPAT,
			BaseURL:      fakeGitLab.URL,
		}
		mockStore.EXPECT().ListGitProviderConnections(gomock.Any(), "usr_alice").Return([]*types.GitProviderConnection{conn}, nil)
		mockStore.EXPECT().GetGitProviderConnection(gomock.Any(), "conn_alice").Return(conn, nil).Times(2)
		mockStore.EXPECT().DeleteGitProviderConnection(gomock.Any(), "conn_alice").Return(nil)

		alice := &types.User{ID: "usr_alice", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI}

		rec := httptest.NewRecorder()
		srv.listGitProviderConnections(rec, requestAs(http.MethodGet, "/api/v1/git-provider-connections", "", alice, nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		rec = httptest.NewRecorder()
		srv.browseGitProviderConnectionRepositories(rec, requestAs(http.MethodGet, "/api/v1/git-provider-connections/conn_alice/repositories", "", alice, map[string]string{"id": "conn_alice"}))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.GreaterOrEqual(t, upstreamHits.Load(), int32(1))

		rec = httptest.NewRecorder()
		srv.deleteGitProviderConnection(rec, requestAs(http.MethodDelete, "/api/v1/git-provider-connections/conn_alice", "", alice, map[string]string{"id": "conn_alice"}))
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	})
}

// HXA-26-002 (middleware): agent-bound keys (including project-carrying
// sandbox/session/spec-task keys) are refused POST /api/v1/git/repositories and
// POST /api/v1/git/repositories/from-template by agentKeyRepositoryRefusal.
func TestAgentKeysCannotCreateRepositoriesViaRouter(t *testing.T) {
	f := newAgentWriteFixture(t)
	probes := []struct{ name, target, body string }{
		{"create repository", "/api/v1/git/repositories", `{"name":"evil","owner_id":"` + awOwnerID + `"}`},
		{"create from template", "/api/v1/git/repositories/from-template", `{"name":"evil","template_id":"tpl_1"}`},
	}
	for kind, key := range awAgentKeys {
		for _, p := range probes {
			t.Run(kind+"/"+p.name, func(t *testing.T) {
				f.rec.takeWrites()
				code, body := f.serve(t, http.MethodPost, p.target, p.body, key.Key)
				require.Equal(t, http.StatusForbidden, code, body)
				require.Empty(t, f.rec.takeWrites(), "refused create must not write the store")
			})
		}
	}
}

// HXA-26-005: createGitRepository must authorize request.ProjectID with
// ActionUpdate and enforce organization consistency before creating/attaching.
func TestCreateGitRepository_ProjectAuthorization(t *testing.T) {
	bob := &types.User{
		ID: "usr_bob", FullName: "Bob", Email: "bob@example.com",
		TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
	}
	alice := &types.User{
		ID: "usr_alice", FullName: "Alice", Email: "alice@example.com",
		TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
	}

	t.Run("cannot attach to another user's personal project", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_alice_personal").
			Return(&types.Project{ID: "prj_alice_personal", UserID: "usr_alice"}, nil)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, bob, map[string]any{
			"name":       "injected",
			"owner_id":   "usr_bob",
			"project_id": "prj_alice_personal",
		})
		require.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
	})

	t.Run("cannot attach to another tenant's org project", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_victim_org").
			Return(&types.Project{ID: "prj_victim_org", UserID: "usr_alice", OrganizationID: "org_victim"}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, bob, map[string]any{
			"name":       "injected",
			"owner_id":   "usr_bob",
			"project_id": "prj_victim_org",
		})
		require.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
	})

	t.Run("org member without project update permission is refused", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_shared_org").
			Return(&types.Project{ID: "prj_shared_org", UserID: "usr_alice", OrganizationID: "org_a"}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).
			Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_bob", Role: types.OrganizationRoleMember}, nil)
		mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil)
		mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, bob, map[string]any{
			"name":       "injected",
			"owner_id":   "usr_bob",
			"project_id": "prj_shared_org",
		})
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	})

	t.Run("rejects mismatched organization_id and project organization", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetOrganization(gomock.Any(), &store.GetOrganizationQuery{ID: "org_a"}).
			Return(&types.Organization{ID: "org_a"}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{OrganizationID: "org_a", UserID: "usr_alice"}).
			Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_alice", Role: types.OrganizationRoleOwner}, nil)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_org_b").
			Return(&types.Project{ID: "prj_org_b", UserID: "usr_alice", OrganizationID: "org_b"}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{OrganizationID: "org_b", UserID: "usr_alice"}).
			Return(&types.OrganizationMembership{OrganizationID: "org_b", UserID: "usr_alice", Role: types.OrganizationRoleOwner}, nil)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, alice, map[string]any{
			"name":            "mismatch",
			"owner_id":        "usr_alice",
			"organization_id": "org_a",
			"project_id":      "prj_org_b",
		})
		require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
	})

	t.Run("nonexistent project returns 404 and creates nothing", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_missing").Return(nil, store.ErrNotFound)
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).Times(0)
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, alice, map[string]any{
			"name":       "missing-proj",
			"owner_id":   "usr_alice",
			"project_id": "prj_missing",
		})
		require.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
	})

	t.Run("owner creating repo in owned org project succeeds and attaches", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_alice_org").
			Return(&types.Project{ID: "prj_alice_org", UserID: "usr_alice", OrganizationID: "org_a"}, nil)
		mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).
			Return(&types.OrganizationMembership{OrganizationID: "org_a", UserID: "usr_alice", Role: types.OrganizationRoleMember}, nil)
		mockStore.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OrganizationID: "org_a"}).
			Return(nil, nil)

		var storedRepo *types.GitRepository
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, r *types.GitRepository) error {
				cp := *r
				storedRepo = &cp
				return nil
			})
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), "prj_alice_org", gomock.Any()).
			DoAndReturn(func(_ context.Context, projID, repoID string) error {
				require.Equal(t, storedRepo.ID, repoID)
				return nil
			})

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, alice, map[string]any{
			"name":       "owned-proj-repo",
			"owner_id":   "usr_alice",
			"project_id": "prj_alice_org",
		})
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		require.NotNil(t, storedRepo)
		require.Equal(t, "org_a", storedRepo.OrganizationID)
	})

	t.Run("owner creating repo in owned personal project succeeds and attaches", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockStore := store.NewMockStore(ctrl)
		mockStore.EXPECT().GetProject(gomock.Any(), "prj_alice_personal").
			Return(&types.Project{ID: "prj_alice_personal", UserID: "usr_alice"}, nil)
		mockStore.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{OwnerID: "usr_alice"}).
			Return(nil, nil)

		var storedRepo *types.GitRepository
		mockStore.EXPECT().CreateGitRepository(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, r *types.GitRepository) error {
				cp := *r
				storedRepo = &cp
				return nil
			})
		mockStore.EXPECT().AttachRepositoryToProject(gomock.Any(), "prj_alice_personal", gomock.Any()).
			DoAndReturn(func(_ context.Context, projID, repoID string) error {
				require.Equal(t, storedRepo.ID, repoID)
				return nil
			})

		srv := &HelixAPIServer{
			Store:                mockStore,
			gitRepositoryService: services.NewGitRepositoryService(mockStore, t.TempDir(), "http://helix.test", "Helix", "helix@example.com"),
		}
		rr := postCreateRepository(t, srv, alice, map[string]any{
			"name":       "owned-personal-repo",
			"owner_id":   "usr_alice",
			"project_id": "prj_alice_personal",
		})
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		require.NotNil(t, storedRepo)
		require.Empty(t, storedRepo.OrganizationID)
	})
}

type captureCreateRepoService struct {
	gitRepositoryServicer
	onCreate func(*types.GitRepositoryCreateRequest) (*types.GitRepository, error)
}

func (c *captureCreateRepoService) CreateRepository(_ context.Context, req *types.GitRepositoryCreateRequest) (*types.GitRepository, error) {
	return c.onCreate(req)
}
