package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func evaluationAuthzRequest(method, agentID, suiteID string, user *types.User) *http.Request {
	path := "/api/v1/agents/" + agentID + "/evaluation-suites/" + suiteID
	if method == http.MethodPost {
		path += "/runs"
	}
	var body *strings.Reader
	if method == http.MethodPut {
		body = strings.NewReader(`{"name":"updated"}`)
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, body)
	req = mux.SetURLVars(req, map[string]string{"agent_id": agentID, "id": suiteID})
	return req.WithContext(setTestRequestUser(req.Context(), user))
}

func expectEvaluationAppAuth(mockStore *store.MockStore, membership *types.OrganizationMembership, membershipErr error, grants []*types.AccessGrant) {
	mockStore.EXPECT().GetAppWithTools(gomock.Any(), "app_1").Return(&types.App{
		ID: "app_1", Owner: "usr_victim", OrganizationID: "org_1",
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(membership, membershipErr).AnyTimes()
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(grants, nil).AnyTimes()
	mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
}

// Evaluation suite reads and mutations require access to the owning app; a
// same-org member without a grant is refused and cross-tenant callers get 404.
// No UpdateEvaluationSuite/DeleteEvaluationSuite expectations exist, so any
// write on the refusal paths fails the test.
func TestEvaluationSuiteHandlersRequireAppAccess(t *testing.T) {
	handlers := []struct {
		name string
		call func(*HelixAPIServer, *http.Request) *system.HTTPError
	}{
		{
			name: "get",
			call: func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, httpErr := s.getEvaluationSuite(httptest.NewRecorder(), req)
				return httpErr
			},
		},
		{
			name: "update",
			call: func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, httpErr := s.updateEvaluationSuite(httptest.NewRecorder(), req)
				return httpErr
			},
		},
		{
			name: "delete",
			call: func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, httpErr := s.deleteEvaluationSuite(httptest.NewRecorder(), req)
				return httpErr
			},
		},
	}

	for _, h := range handlers {
		for _, tc := range []struct {
			name          string
			membership    *types.OrganizationMembership
			membershipErr error
			expected      int
		}{
			{
				name:       "same-org member without grant",
				membership: &types.OrganizationMembership{OrganizationID: "org_1", UserID: "usr_member", Role: types.OrganizationRoleMember},
				expected:   http.StatusForbidden,
			},
			{
				name:          "cross-tenant caller",
				membershipErr: store.ErrNotFound,
				expected:      http.StatusNotFound,
			},
		} {
			t.Run(h.name+"/"+tc.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				mockStore := store.NewMockStore(ctrl)
				server := &HelixAPIServer{Store: mockStore}
				user := &types.User{ID: "usr_member", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

				// App authorization runs before loading the suite, so a caller
				// cannot probe suite IDs on an inaccessible app.
				expectEvaluationAppAuth(mockStore, tc.membership, tc.membershipErr, nil)

				req := evaluationAuthzRequest(http.MethodGet, "app_1", "suite_1", user)
				httpErr := h.call(server, req)
				require.NotNil(t, httpErr)
				require.Equal(t, tc.expected, httpErr.StatusCode)
			})
		}
	}
}

// A suite that belongs to another agent is invisible even to someone who can
// access the requested agent. No run store calls may happen on the mismatch.
func TestEvaluationSuiteHandlersRejectAgentMismatch(t *testing.T) {
	t.Run("suite handlers", func(t *testing.T) {
		handlers := []struct {
			name string
			call func(*HelixAPIServer, *http.Request) *system.HTTPError
		}{
			{"get", func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, e := s.getEvaluationSuite(httptest.NewRecorder(), req)
				return e
			}},
			{"update", func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, e := s.updateEvaluationSuite(httptest.NewRecorder(), req)
				return e
			}},
			{"delete", func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, e := s.deleteEvaluationSuite(httptest.NewRecorder(), req)
				return e
			}},
		}
		for _, h := range handlers {
			t.Run(h.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				mockStore := store.NewMockStore(ctrl)
				server := &HelixAPIServer{Store: mockStore}
				user := &types.User{ID: "usr_owner", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
				mockStore.EXPECT().GetAppWithTools(gomock.Any(), "app_1").Return(&types.App{
					ID: "app_1", Owner: user.ID,
				}, nil)
				mockStore.EXPECT().GetEvaluationSuite(gomock.Any(), "suite_1").Return(&types.EvaluationSuite{
					ID: "suite_1", AppID: "app_other", OrganizationID: "org_1",
				}, nil)

				httpErr := h.call(server, evaluationAuthzRequest(http.MethodGet, "app_1", "suite_1", user))
				require.NotNil(t, httpErr)
				require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
			})
		}
	})

	t.Run("run start and list", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			method string
		}{
			{"start", http.MethodPost},
			{"list", http.MethodGet},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				mockStore := store.NewMockStore(ctrl)
				server := &HelixAPIServer{Store: mockStore}
				user := &types.User{ID: "usr_owner", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
				mockStore.EXPECT().GetAppWithTools(gomock.Any(), "app_1").Return(&types.App{
					ID: "app_1", Owner: user.ID,
				}, nil)
				mockStore.EXPECT().GetEvaluationSuite(gomock.Any(), "suite_1").Return(&types.EvaluationSuite{
					ID: "suite_1", AppID: "app_other",
				}, nil)

				req := evaluationAuthzRequest(tc.method, "app_1", "suite_1", user)
				var httpErr *system.HTTPError
				if tc.method == http.MethodPost {
					_, httpErr = server.startEvaluationRun(httptest.NewRecorder(), req)
				} else {
					_, httpErr = server.listEvaluationRuns(httptest.NewRecorder(), req)
				}
				require.NotNil(t, httpErr)
				require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
			})
		}
	})
}

// A member granted only read access cannot run or mutate a suite either.
func TestEvaluationRunStartRequiresUpdateAccess(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_reader", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	grants := []*types.AccessGrant{{
		ResourceID: "app_1", OrganizationID: "org_1", UserID: user.ID,
		Roles: []types.Role{{
			Name: "reader",
			Config: types.Config{Rules: []types.Rule{{
				Effect: types.EffectAllow, Resources: []types.Resource{types.ResourceApplication},
				Actions: []types.Action{types.ActionGet},
			}}},
		}},
	}}
	expectEvaluationAppAuth(mockStore,
		&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember},
		nil, grants)

	_, httpErr := server.startEvaluationRun(httptest.NewRecorder(),
		evaluationAuthzRequest(http.MethodPost, "app_1", "suite_1", user))
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}

// Non-admin users cannot read evaluation suites of a global app they do not own.
func TestEvaluationGlobalAppSuitesDeniedToNonAdmin(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_other", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	mockStore.EXPECT().GetAppWithTools(gomock.Any(), "app_global").Return(&types.App{
		ID: "app_global", Owner: "usr_admin", Global: true,
	}, nil)

	_, httpErr := server.listEvaluationSuites(httptest.NewRecorder(),
		evaluationAuthzRequest(http.MethodGet, "app_global", "", user))
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}
