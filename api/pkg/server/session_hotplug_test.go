package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"go.uber.org/mock/gomock"

	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/store"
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
