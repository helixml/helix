package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func llmCallsAuthzRequest(user *types.User, path, appID string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = mux.SetURLVars(req, map[string]string{"id": appID})
	return req.WithContext(setTestRequestUser(req.Context(), user))
}

func appReadGrant(appID, userID string, actions ...types.Action) *types.AccessGrant {
	return &types.AccessGrant{
		ResourceID: appID, OrganizationID: "org_1", UserID: userID,
		Roles: []types.Role{{
			Name: "grant",
			Config: types.Config{Rules: []types.Rule{{
				Effect: types.EffectAllow, Resources: []types.Resource{types.ResourceApplication}, Actions: actions,
			}}},
		}},
	}
}

func TestAppTelemetryHandlersRequireAppAccess(t *testing.T) {
	handlers := []struct {
		name string
		call func(*HelixAPIServer, *http.Request) *system.HTTPError
	}{
		{
			name: "llm-calls",
			call: func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, e := s.listAppLLMCalls(httptest.NewRecorder(), req)
				return e
			},
		},
		{
			name: "interactions",
			call: func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, e := s.listAppInteractions(httptest.NewRecorder(), req)
				return e
			},
		},
		{
			name: "step-info",
			call: func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
				_, e := s.listAppStepInfo(httptest.NewRecorder(), req)
				return e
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

				mockStore.EXPECT().GetApp(gomock.Any(), "app_1").Return(&types.App{
					ID: "app_1", Owner: "usr_victim", OrganizationID: "org_1",
				}, nil)
				mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(tc.membership, tc.membershipErr).AnyTimes()
				mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
				mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
				mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

				httpErr := h.call(server, llmCallsAuthzRequest(user, "/api/v1/agents/app_1/x", "app_1"))
				require.NotNil(t, httpErr)
				require.Equal(t, tc.expected, httpErr.StatusCode)
			})
		}
	}
}

// A read-only member using ?feedback=like must not have the user filter
// cleared and therefore cannot read other users' feedback.
func TestListAppInteractionsFeedbackKeepsUserFilterForReaders(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_reader", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").Return(&types.App{
		ID: "app_1", Owner: "usr_victim", OrganizationID: "org_1",
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(
		&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(
		[]*types.AccessGrant{appReadGrant("app_1", user.ID, types.ActionGet)}, nil).AnyTimes()
	mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListInteractions(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ interface{}, query *types.ListInteractionsQuery) ([]*types.Interaction, int64, error) {
			require.Equal(t, user.ID, query.UserID)
			require.Equal(t, "like", query.Feedback)
			return nil, 0, nil
		})

	_, httpErr := server.listAppInteractions(httptest.NewRecorder(),
		llmCallsAuthzRequest(user, "/api/v1/agents/app_1/interactions?feedback=like", "app_1"))
	require.Nil(t, httpErr)
}

// An update grant still opens the cross-user feedback view.
func TestListAppInteractionsFeedbackClearsUserFilterForEditors(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_editor", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}

	mockStore.EXPECT().GetApp(gomock.Any(), "app_1").Return(&types.App{
		ID: "app_1", Owner: "usr_victim", OrganizationID: "org_1",
	}, nil)
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(
		&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
	mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(
		[]*types.AccessGrant{appReadGrant("app_1", user.ID, types.ActionGet, types.ActionUpdate)}, nil).AnyTimes()
	mockStore.EXPECT().ListInteractions(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ interface{}, query *types.ListInteractionsQuery) ([]*types.Interaction, int64, error) {
			require.Empty(t, query.UserID)
			require.Equal(t, "like", query.Feedback)
			return nil, 0, nil
		})

	_, httpErr := server.listAppInteractions(httptest.NewRecorder(),
		llmCallsAuthzRequest(user, "/api/v1/agents/app_1/interactions?feedback=like", "app_1"))
	require.Nil(t, httpErr)
}

func TestListAppStepInfoMissingAppReturns404(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	user := &types.User{ID: "usr_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	mockStore.EXPECT().GetApp(gomock.Any(), "app_missing").Return(nil, store.ErrNotFound)

	_, httpErr := server.listAppStepInfo(httptest.NewRecorder(),
		llmCallsAuthzRequest(user, "/api/v1/agents/app_missing/step-info", "app_missing"))
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusNotFound, httpErr.StatusCode)
}

// Non-admin users cannot read LLM calls or step info on a global app, nor can
// read-only org members dump other users' LLM calls or step info.
func TestAppTelemetryBlocksGlobalAppAndReadOnlyMembers(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(*HelixAPIServer, *http.Request) *system.HTTPError
	}{
		{"llm-calls", func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
			_, e := s.listAppLLMCalls(httptest.NewRecorder(), req)
			return e
		}},
		{"step-info", func(s *HelixAPIServer, req *http.Request) *system.HTTPError {
			_, e := s.listAppStepInfo(httptest.NewRecorder(), req)
			return e
		}},
	} {
		t.Run(tc.name+"/global app non-admin", func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: mockStore}
			user := &types.User{ID: "usr_other", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
			mockStore.EXPECT().GetApp(gomock.Any(), "app_global").Return(&types.App{
				ID: "app_global", Owner: "usr_admin", Global: true,
			}, nil)

			httpErr := tc.call(server, llmCallsAuthzRequest(user, "/api/v1/agents/app_global/x", "app_global"))
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})

		t.Run(tc.name+"/org app read-only grant", func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: mockStore}
			user := &types.User{ID: "usr_reader", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
			mockStore.EXPECT().GetApp(gomock.Any(), "app_1").Return(&types.App{
				ID: "app_1", Owner: "usr_victim", OrganizationID: "org_1",
			}, nil)
			mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(
				&types.OrganizationMembership{OrganizationID: "org_1", UserID: user.ID, Role: types.OrganizationRoleMember}, nil).AnyTimes()
			mockStore.EXPECT().ListTeams(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
			mockStore.EXPECT().ListAccessGrants(gomock.Any(), gomock.Any()).Return(
				[]*types.AccessGrant{appReadGrant("app_1", user.ID, types.ActionGet)}, nil).AnyTimes()
			mockStore.EXPECT().ListProjects(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

			httpErr := tc.call(server, llmCallsAuthzRequest(user, "/api/v1/agents/app_1/x", "app_1"))
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}
}
