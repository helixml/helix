package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

type approvalSecurityRoute struct {
	name    string
	body    string
	vars    map[string]string
	handler func(*HelixAPIServer) http.HandlerFunc
}

func TestAsyncApprovalHandlersIgnoreForgedOwnershipFields(t *testing.T) {
	for _, route := range approvalSecurityRoutes("task-a") {
		t.Run(route.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			user := types.User{ID: "owner-a", TokenType: types.TokenTypeSession}
			project := &types.Project{ID: "project-a", UserID: user.ID}
			task := &types.SpecTask{ID: "task-a", ProjectID: project.ID, CreatedBy: user.ID, Status: types.TaskStatusSpecReview}
			review := &types.SpecTaskDesignReview{ID: "review-a", SpecTaskID: task.ID, Status: types.SpecTaskDesignReviewStatusPending}
			approvedReview := *review
			approvedReview.Status = types.SpecTaskDesignReviewStatusApproved
			approvedTask := *task
			approvedTask.Status = types.TaskStatusSpecApproved

			mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
			mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).Times(3)
			if route.name == "design review submit" {
				mockStore.EXPECT().GetSpecTaskDesignReview(gomock.Any(), review.ID).Return(review, nil)
			} else {
				mockStore.EXPECT().ListSpecTaskDesignReviews(gomock.Any(), task.ID).Return([]types.SpecTaskDesignReview{*review}, nil)
			}
			mockStore.EXPECT().ApproveSpecTask(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, approval store.SpecTaskApproval) (*types.SpecTask, bool, error) {
					require.Equal(t, task.ID, approval.TaskID)
					require.Equal(t, review.ID, approval.ReviewID)
					require.Equal(t, user.ID, approval.ApprovedBy)
					require.Equal(t, types.TurnOriginUser, approval.QueuedBy.Origin)
					require.Equal(t, user.ID, approval.QueuedBy.UserID)
					return &approvedTask, true, nil
				},
			)
			if route.name == "design review submit" {
				mockStore.EXPECT().GetSpecTaskDesignReview(gomock.Any(), review.ID).Return(&approvedReview, nil)
			}
			server := &HelixAPIServer{Store: mockStore}
			forged := `{"decision":"approve","approved":true,"task_id":"task-b","project_id":"project-b","organization_id":"org-b","approved_by":"attacker"}`
			route.body = forged

			response := serveApprovalSecurityRoute(route, server, user)

			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		})
	}
}

func approvalSecurityRoutes(taskID string) []approvalSecurityRoute {
	return []approvalSecurityRoute{
		{
			name: "design review submit", body: `{"decision":"approve"}`,
			vars:    map[string]string{"spec_task_id": taskID, "review_id": "review-a"},
			handler: func(server *HelixAPIServer) http.HandlerFunc { return server.submitDesignReview },
		},
		{
			name: "direct spec approval", body: `{"approved":true}`,
			vars:    map[string]string{"taskId": taskID},
			handler: func(server *HelixAPIServer) http.HandlerFunc { return server.approveSpecs },
		},
	}
}

func serveApprovalSecurityRoute(route approvalSecurityRoute, server *HelixAPIServer, user types.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/task-a/approval", bytes.NewBufferString(route.body))
	req = mux.SetURLVars(req, route.vars)
	req = req.WithContext(setRequestUser(req.Context(), user))
	response := httptest.NewRecorder()
	route.handler(server)(response, req)
	return response
}

func TestAsyncApprovalHandlersRefuseOutOfScopeCallersWithoutWrites(t *testing.T) {
	task := &types.SpecTask{ID: "task-a", ProjectID: "project-a", CreatedBy: "owner-a", Status: types.TaskStatusSpecReview}
	project := &types.Project{ID: task.ProjectID, UserID: task.CreatedBy, OrganizationID: "org-a"}
	tests := []struct {
		name       string
		user       types.User
		status     int
		expectAuth func(*store.MockStore)
	}{
		{
			name: "other tenant", user: types.User{ID: "user-b", TokenType: types.TokenTypeSession}, status: http.StatusNotFound,
			expectAuth: func(mockStore *store.MockStore) {
				mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
				mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{OrganizationID: project.OrganizationID, UserID: "user-b"}).Return(nil, store.ErrNotFound)
			},
		},
		{
			name: "org scoped key outside org", user: types.User{ID: "owner-a", TokenType: types.TokenTypeAPIKey, OrganizationID: "org-b"}, status: http.StatusNotFound,
			expectAuth: func(mockStore *store.MockStore) {
				mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
			},
		},
		{
			name: "project scoped key outside project", user: types.User{ID: "owner-a", TokenType: types.TokenTypeAPIKey, ProjectID: "project-b"}, status: http.StatusNotFound,
			expectAuth: func(mockStore *store.MockStore) {
				mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil)
			},
		},
		{
			name: "task scoped key outside task", user: types.User{ID: "owner-a", TokenType: types.TokenTypeAPIKey, ProjectID: project.ID, SpecTaskID: "task-b", TaskConfined: true}, status: http.StatusNotFound,
			expectAuth: func(*store.MockStore) {},
		},
		{
			name: "member without update role", user: types.User{ID: "reader-a", TokenType: types.TokenTypeSession}, status: http.StatusForbidden,
			expectAuth: func(mockStore *store.MockStore) {
				expectReadOnlyOrgMember(mockStore, project, "reader-a")
			},
		},
	}

	for _, route := range approvalSecurityRoutes(task.ID) {
		for _, test := range tests {
			t.Run(route.name+"/"+test.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				mockStore := store.NewMockStore(ctrl)
				mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
				test.expectAuth(mockStore)
				server := &HelixAPIServer{Store: mockStore}
				user := test.user
				if user.TokenType == types.TokenTypeAPIKey {
					user.Token = "hl-security-test"
					user.APIKeyType = types.APIkeytypeAPI
				}

				response := serveApprovalSecurityRoute(route, server, user)

				require.Equal(t, test.status, response.Code, response.Body.String())
			})
		}
	}
}

func TestAsyncApprovalHandlersRejectInactiveAccountsBeforeWrites(t *testing.T) {
	for _, route := range approvalSecurityRoutes("task-a") {
		for state, setState := range accountStates {
			t.Run(route.name+"/"+state, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				mockStore := store.NewMockStore(ctrl)
				user := &types.User{ID: "inactive-user"}
				setState(user)
				auth, request := credentialCases[0].setup(t, ctrl, mockStore, user)
				auth.lastSeenCache.Store(user.ID, time.Now())
				request.Method = http.MethodPost
				request.URL.Path = "/api/v1/spec-tasks/task-a/approval"
				request.Body = io.NopCloser(bytes.NewBufferString(route.body))
				request = mux.SetURLVars(request, route.vars)
				server := &HelixAPIServer{Store: mockStore}
				response := httptest.NewRecorder()

				auth.extractMiddleware(route.handler(server)).ServeHTTP(response, request)

				require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), user.AccountAccessError().Error())
			})
		}
	}
}
