package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"

	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

type SessionHotplugSuite struct {
	suite.Suite
	ctrl     *gomock.Controller
	store    *store.MockStore
	executor *external_agent.MockExecutor
	ps       *pubsub.Nats
	server   *HelixAPIServer
}

func TestSessionHotplugSuite(t *testing.T) {
	suite.Run(t, new(SessionHotplugSuite))
}

func (s *SessionHotplugSuite) SetupTest() {
	s.ctrl = gomock.NewController(s.T())
	s.store = store.NewMockStore(s.ctrl)
	s.executor = external_agent.NewMockExecutor(s.ctrl)
	ps, err := pubsub.NewInMemoryNats()
	s.Require().NoError(err)
	s.ps = ps
	s.server = &HelixAPIServer{Store: s.store, externalAgentExecutor: s.executor, pubsub: ps}
}

func (s *SessionHotplugSuite) TearDownTest() { s.ctrl.Finish() }

func (s *SessionHotplugSuite) subscribe(owner, sessionID string) chan []byte {
	got := make(chan []byte, 4)
	sub, err := s.ps.Subscribe(context.Background(), pubsub.GetSessionQueue(owner, sessionID), func(payload []byte) error {
		got <- payload
		return nil
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = sub.Unsubscribe() })
	return got
}

func (s *SessionHotplugSuite) TestPublishesOnlyToSessionsOfTheProject() {
	inProject := s.subscribe("usr_a", "ses_in")
	otherProject := s.subscribe("usr_b", "ses_other")

	s.executor.EXPECT().ListSessions().Return([]*external_agent.ZedSession{
		{SessionID: "ses_in", ProjectID: "prj_1"},
		{SessionID: "ses_other", ProjectID: "prj_2"},
	})
	s.store.EXPECT().GetSession(gomock.Any(), "ses_in").Return(&types.Session{ID: "ses_in", Owner: "usr_a"}, nil)

	s.server.publishProjectConfigChanged(context.Background(), "prj_1", configChangedFieldRepositories)

	select {
	case payload := <-inProject:
		var evt map[string]string
		s.Require().NoError(json.Unmarshal(payload, &evt))
		s.Equal("config_changed", evt["type"])
		s.Equal("repositories", evt["field"])
	case <-time.After(2 * time.Second):
		s.Fail("live session of the project did not receive config_changed")
	}
	select {
	case <-otherProject:
		s.Fail("session of another project received config_changed")
	case <-time.After(200 * time.Millisecond):
	}
}

func (s *SessionHotplugSuite) TestSessionRepositoriesSkipsInternalRepos() {
	s.store.EXPECT().ListGitRepositories(gomock.Any(), &types.ListGitRepositoriesRequest{ProjectID: "prj_1"}).Return([]*types.GitRepository{
		{ID: "repo_code", Name: "app", RepoType: types.GitRepositoryTypeCode},
		{ID: "repo_internal", Name: "cfg", RepoType: types.GitRepositoryTypeInternal},
	}, nil)

	repos, err := s.server.sessionRepositories(context.Background(), "prj_1")
	s.Require().NoError(err)
	s.Equal([]types.ZedRepository{{ID: "repo_code", Name: "app"}}, repos)
}

func callAddSessionWorktree(srv *HelixAPIServer, caller *types.User, id, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+id+"/worktrees", strings.NewReader(body))
	req = mux.SetURLVars(req, map[string]string{"id": id})
	req = req.WithContext(setTestRequestUser(req.Context(), caller))
	rr := httptest.NewRecorder()
	system.Wrapper(srv.addSessionWorktree)(rr, req)
	return rr.Code
}

// Only the session's owner may open a worktree in its Zed. Every refused
// caller must leave the live connection untouched.
func TestAddSessionWorktree_CrossTenant(t *testing.T) {
	srv := newSessionResourcesTestServer(t)
	sendChan := make(chan types.ExternalAgentCommand, 8)
	srv.externalAgentWSManager = NewExternalAgentWSManager()
	srv.externalAgentWSManager.registerConnection(resourcesSessionA, &ExternalAgentWSConnection{SessionID: resourcesSessionA, SendChan: sendChan})
	body := `{"path":"/home/retro/work/new-repo"}`

	refused := []struct {
		name   string
		caller *types.User
		id     string
		want   int
	}{
		{"other tenant's owner", &types.User{ID: tenantBAdmin, TokenType: types.TokenTypeAPIKey}, resourcesSessionA, http.StatusForbidden},
		{"other tenant's member", &types.User{ID: tenantBUser}, resourcesSessionA, http.StatusForbidden},
		{"key scoped to another org", &types.User{ID: tenantBAdmin, OrganizationID: tenantBOrg, TokenType: types.TokenTypeAPIKey}, resourcesSessionA, http.StatusForbidden},
		{"key claiming a non-member org", &types.User{ID: tenantBAdmin, OrganizationID: tenantAOrg, TokenType: types.TokenTypeAPIKey}, resourcesSessionA, http.StatusForbidden},
		{"same-org member without access", &types.User{ID: tenantAUser}, resourcesSessionA, http.StatusForbidden},
		{"unknown session", &types.User{ID: tenantAAdmin}, "ses_missing", http.StatusNotFound},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, callAddSessionWorktree(srv, tt.caller, tt.id, body))
			require.Empty(t, sendChan, "a refused caller must not reach Zed")
		})
	}

	t.Run("owner opens a worktree", func(t *testing.T) {
		require.Equal(t, http.StatusOK, callAddSessionWorktree(srv, &types.User{ID: tenantAAdmin}, resourcesSessionA, body))
		require.Len(t, sendChan, 1)
		cmd := <-sendChan
		require.Equal(t, "add_worktree", cmd.Type)
		require.Equal(t, "/home/retro/work/new-repo", cmd.Data["path"])
	})

	for _, path := range []string{"/etc", "/home/retro/work", "/home/retro/work/../x", "/home/retro/work/a/b", "/home/retro/work/.ssh", "relative"} {
		t.Run("rejects path "+path, func(t *testing.T) {
			require.Equal(t, http.StatusBadRequest, callAddSessionWorktree(srv, &types.User{ID: tenantAAdmin}, resourcesSessionA, `{"path":"`+path+`"}`))
			require.Empty(t, sendChan)
		})
	}
}
