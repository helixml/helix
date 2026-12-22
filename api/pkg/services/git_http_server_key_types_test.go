package services

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"go.uber.org/mock/gomock"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

func gitReq(method, target, repoID string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	return mux.SetURLVars(r, map[string]string{"repo_id": repoID})
}

// A bot instance key reads its own project's repositories and nothing else;
// an embed key never reaches git.
func TestGitKeyTypes(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: "prj_bot"}).
		Return([]*types.GitRepository{{ID: "repo_bot"}, {ID: "repo_skills"}}, nil).AnyTimes()
	st.EXPECT().GetSession(gomock.Any(), "ses_A").Return(&types.Session{ID: "ses_A"}, nil).AnyTimes()
	st.EXPECT().GetSession(gomock.Any(), "ses_W").Return(&types.Session{ID: "ses_W", Metadata: types.SessionMetadata{OrgWorkerID: "chief-of-staff"}}, nil).AnyTimes()
	st.EXPECT().GetSession(gomock.Any(), "ses_gone").Return(nil, store.ErrNotFound).AnyTimes()
	s := &GitHTTPServer{store: st}

	instance := &types.ApiKey{Type: types.APIkeytypeBotInstance, ProjectID: "prj_bot", SessionID: "ses_A"}
	cases := []struct {
		name   string
		key    *types.ApiKey
		req    *http.Request
		expect bool
	}{
		{"instance clones its repo", instance, gitReq("GET", "/git/repo_bot/info/refs?service=git-upload-pack", "repo_bot"), true},
		{"instance fetches an attached repo", instance, gitReq("POST", "/git/repo_skills/git-upload-pack", "repo_skills"), true},
		{"instance cannot push", instance, gitReq("POST", "/git/repo_bot/git-receive-pack", "repo_bot"), false},
		{"instance cannot advertise for push", instance, gitReq("GET", "/git/repo_bot/info/refs?service=git-receive-pack", "repo_bot"), false},
		{"instance cannot read another repo", instance, gitReq("GET", "/git/repo_other/info/refs?service=git-upload-pack", "repo_other"), false},
		{"instance cannot read status", instance, gitReq("GET", "/git/repo_bot/status", "repo_bot"), false},
		{"instance key without a project reads nothing", &types.ApiKey{Type: types.APIkeytypeBotInstance}, gitReq("POST", "/git/repo_bot/git-upload-pack", "repo_bot"), false},
		{"embed key never reaches git", &types.ApiKey{Type: types.APIkeytypeEmbed}, gitReq("POST", "/git/repo_bot/git-upload-pack", "repo_bot"), false},
		{"sandbox key outside a project reaches no repository", &types.ApiKey{Type: types.APIkeytypeAPI, SessionID: "sbx_A"}, gitReq("POST", "/git/repo_other/git-upload-pack", "repo_other"), false},
		{"project sandbox key is left to project scope", &types.ApiKey{Type: types.APIkeytypeAPI, SessionID: "sbx_A", ProjectID: "prj_1"}, gitReq("POST", "/git/repo_bot/git-upload-pack", "repo_bot"), true},
		{"session key outside a project reaches no repository", &types.ApiKey{Type: types.APIkeytypeAPI, SessionID: "ses_A"}, gitReq("POST", "/git/repo_other/git-upload-pack", "repo_other"), false},
		{"session key whose session is gone reaches no repository", &types.ApiKey{Type: types.APIkeytypeAPI, SessionID: "ses_gone"}, gitReq("POST", "/git/repo_other/git-upload-pack", "repo_other"), false},
		{"helix-org worker key is unchanged", &types.ApiKey{Type: types.APIkeytypeAPI, SessionID: "ses_W", OrganizationID: "org_1"}, gitReq("POST", "/git/repo_other/git-upload-pack", "repo_other"), true},
		{"project session key is left to project scope", &types.ApiKey{Type: types.APIkeytypeAPI, SessionID: "ses_A", ProjectID: "prj_1"}, gitReq("POST", "/git/repo_bot/git-receive-pack", "repo_bot"), true},
		{"ordinary key is unchanged", &types.ApiKey{Type: types.APIkeytypeAPI}, gitReq("POST", "/git/repo_other/git-receive-pack", "repo_other"), true},
	}
	for _, c := range cases {
		if got := s.keyTypeAllowsGit(c.req, c.key); got != c.expect {
			t.Errorf("%s: got %v, want %v", c.name, got, c.expect)
		}
	}
}

func TestGitAuthRejectsWaitlistedUser(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-test"}).Return(&types.ApiKey{
		Key: "hl-test", Owner: "user-123", Type: types.APIkeytypeAPI,
	}, nil)
	st.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-123"}).Return(&types.User{
		ID: "user-123", Waitlisted: true,
	}, nil)
	server := &GitHTTPServer{store: st, authTokenHeader: "X-API-Key"}
	request := httptest.NewRequest(http.MethodGet, "/git/repo/info/refs", nil)
	request.Header.Set("X-API-Key", "hl-test")
	response := httptest.NewRecorder()

	server.authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("got status %d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestGitAuthRejectsDeactivatedUser(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-test"}).Return(&types.ApiKey{
		Key: "hl-test", Owner: "user-123", Type: types.APIkeytypeAPI,
	}, nil)
	st.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-123"}).Return(&types.User{
		ID: "user-123", Deactivated: true,
	}, nil)
	server := &GitHTTPServer{store: st, authTokenHeader: "X-API-Key"}
	request := httptest.NewRequest(http.MethodGet, "/git/repo/info/refs", nil)
	request.Header.Set("X-API-Key", "hl-test")
	response := httptest.NewRecorder()

	server.authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("got status %d, want %d", response.Code, http.StatusForbidden)
	}
}

// App keys and unknown key types fail closed at git; only ordinary keys and
// bot-instance keys (with their own confinement) can reach a repository.
func TestGitKeyTypesFailClosed(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	s := &GitHTTPServer{store: st}
	appID := &sql.NullString{String: "app_1", Valid: true}

	cases := []struct {
		name string
		key  *types.ApiKey
		want bool
	}{
		{"app key type", &types.ApiKey{Type: types.APIkeytypeApp}, false},
		{"app key with app id", &types.ApiKey{Type: types.APIkeytypeApp, AppID: appID}, false},
		{"api key with app id", &types.ApiKey{Type: types.APIkeytypeAPI, AppID: appID}, false},
		{"empty type with app id", &types.ApiKey{AppID: appID}, false},
		{"app key without app id", &types.ApiKey{Type: types.APIkeytypeApp}, false},
		{"embed key", &types.ApiKey{Type: types.APIkeytypeEmbed}, false},
		{"unknown type", &types.ApiKey{Type: types.APIKeyType("mystery")}, false},
		{"empty type ordinary key", &types.ApiKey{}, true},
	}
	for _, c := range cases {
		for _, req := range []*http.Request{
			gitReq("GET", "/git/repo_bot/info/refs?service=git-upload-pack", "repo_bot"),
			gitReq("POST", "/git/repo_bot/git-upload-pack", "repo_bot"),
			gitReq("POST", "/git/repo_bot/git-receive-pack", "repo_bot"),
			gitReq("GET", "/git/repo_bot/info/refs?service=git-receive-pack", "repo_bot"),
			gitReq("GET", "/git/repo_bot/status", "repo_bot"),
			gitReq("GET", "/git/repo_bot/clone-info", "repo_bot"),
		} {
			if got := s.keyTypeAllowsGit(req, c.key); got != c.want {
				t.Errorf("%s: %s %s got %v, want %v", c.name, req.Method, req.URL.Path, got, c.want)
			}
		}
	}
}

// validateAPIKeyAndGetUser carries the key's type and app id and never
// carries the owner's global admin on a non-personal key.
func TestGitValidateAPIKeyCarriesScopeAndDropsAdmin(t *testing.T) {
	for name, tc := range map[string]struct {
		key     *types.ApiKey
		wantApp string
	}{
		"app key": {
			key: &types.ApiKey{Key: "hl-app", Owner: "user-1", Type: types.APIkeytypeApp,
				AppID: &sql.NullString{String: "app_1", Valid: true}},
			wantApp: "app_1",
		},
		"task-only embed key": {
			key: &types.ApiKey{Key: "hl-embed", Owner: "user-1", Type: types.APIkeytypeEmbed,
				SpecTaskID: "spt_1"},
		},
		"org-minted app key": {
			key: &types.ApiKey{Key: "hl-orgapp", Owner: "user-1", Type: types.APIkeytypeApp,
				OrganizationID: "org_1", AppID: &sql.NullString{String: "app_2", Valid: true}},
			wantApp: "app_2",
		},
		"personal key keeps admin": {
			key: &types.ApiKey{Key: "hl-personal", Owner: "user-1", Type: types.APIkeytypeAPI},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			st := store.NewMockStore(ctrl)
			st.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: tc.key.Key}).Return(tc.key, nil)
			st.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-1"}).
				Return(&types.User{ID: "user-1", Admin: true}, nil)
			s := &GitHTTPServer{store: st}
			user, _, err := s.validateAPIKeyAndGetUser(t.Context(), tc.key.Key)
			if err != nil {
				t.Fatal(err)
			}
			if user.APIKeyType != tc.key.Type {
				t.Fatalf("APIKeyType = %q, want %q", user.APIKeyType, tc.key.Type)
			}
			if user.AppID != tc.wantApp {
				t.Fatalf("AppID = %q, want %q", user.AppID, tc.wantApp)
			}
			wantAdmin := tc.key.IsPersonal()
			if user.Admin != wantAdmin {
				t.Fatalf("Admin = %v, want %v", user.Admin, wantAdmin)
			}
		})
	}
}

// Every git endpoint refuses an app key (including one minted under an org)
// or a key carrying an app id before any repository is touched.
func TestGitAuthRejectsAppAndUnknownKeysOnEveryEndpoint(t *testing.T) {
	for name, key := range map[string]*types.ApiKey{
		"app type":      {Key: "hl-key", Owner: "user-1", Type: types.APIkeytypeApp, OrganizationID: "org_1"},
		"app id on api": {Key: "hl-key", Owner: "user-1", Type: types.APIkeytypeAPI, OrganizationID: "org_1", AppID: &sql.NullString{String: "app_1", Valid: true}},
		"unknown type":  {Key: "hl-key", Owner: "user-1", Type: types.APIKeyType("mystery")},
		"embed key":     {Key: "hl-key", Owner: "user-1", Type: types.APIkeytypeEmbed},
	} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct{ method, target string }{
				{http.MethodGet, "/git/repo_1/info/refs?service=git-upload-pack"},
				{http.MethodPost, "/git/repo_1/git-upload-pack"},
				{http.MethodPost, "/git/repo_1/git-receive-pack"},
				{http.MethodGet, "/git/repo_1/info/refs?service=git-receive-pack"},
				{http.MethodGet, "/git/repo_1/status"},
				{http.MethodGet, "/git/repo_1/clone-info"},
			} {
				ctrl := gomock.NewController(t)
				st := store.NewMockStore(ctrl)
				st.EXPECT().GetAPIKey(gomock.Any(), &types.ApiKey{Key: "hl-key"}).Return(key, nil)
				st.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: "user-1"}).
					Return(&types.User{ID: "user-1", Admin: true}, nil)
				server := &GitHTTPServer{store: st, authTokenHeader: "X-API-Key"}
				request := httptest.NewRequest(tc.method, tc.target, nil)
				request.Header.Set("X-API-Key", "hl-key")
				response := httptest.NewRecorder()
				reached := false
				server.authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reached = true
					w.WriteHeader(http.StatusNoContent)
				})).ServeHTTP(response, request)
				if response.Code != http.StatusForbidden {
					t.Fatalf("%s %s: got status %d, want 403", tc.method, tc.target, response.Code)
				}
				if reached {
					t.Fatalf("%s %s: handler reached for refused key", tc.method, tc.target)
				}
			}
		})
	}
}

// Pass-the-hash defense: a stored sha256 digest presented as a git credential
// must never reach the store or authenticate.
func TestGitAuthRejectsHashedAPIKeyDigest(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl) // no GetAPIKey call allowed
	server := &GitHTTPServer{store: st, authTokenHeader: "X-API-Key"}
	digest := types.HashAPIKeySecret(types.APIKeyPrefix + "secret-value-for-git-hash-test")
	request := httptest.NewRequest(http.MethodGet, "/git/repo_1/info/refs?service=git-upload-pack", nil)
	request.Header.Set("X-API-Key", digest)
	response := httptest.NewRecorder()
	reached := false
	server.authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("got status %d, want 401", response.Code)
	}
	if reached {
		t.Fatal("handler reached for hashed digest")
	}
}
