package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func taskDesktopSession() *types.Session {
	return &types.Session{
		ID:             "ses_task_desktop",
		Owner:          "usr_task_owner",
		OrganizationID: taskExecutionOrg,
		ProjectID:      taskExecutionProject,
		Metadata:       types.SessionMetadata{SpecTaskID: taskExecutionTask},
	}
}

func TestDesktopStream_GlobalAdminWithoutProjectWriteIsReadOnly(t *testing.T) {
	server, st := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true}
	session := taskDesktopSession()
	task := &types.SpecTask{ID: taskExecutionTask, ProjectID: taskExecutionProject}
	st.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).Times(2)
	st.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil).Times(2)
	st.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: taskExecutionOrg, UserID: admin.ID,
	}).Return(nil, store.ErrNotFound)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/external-agents/"+session.ID+"/ws/stream", nil)
	req = req.WithContext(setRequestUser(req.Context(), *admin))
	rec := httptest.NewRecorder()
	require.True(t, server.authorizeDesktopID(rec, req, session.ID, types.ActionGet))
	require.True(t, server.desktopStreamReadOnly(req, session.ID))
}

func TestProxyStreamWebSocketChecksTaskControlPermissionBeforeProxy(t *testing.T) {
	server, st := taskExecutionServer(t)
	admin := &types.User{ID: "usr_admin", Admin: true}
	session := taskDesktopSession()
	task := &types.SpecTask{ID: taskExecutionTask, ProjectID: taskExecutionProject}
	st.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).Times(2)
	st.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil).Times(2)
	st.EXPECT().GetOrganizationMembership(gomock.Any(), &store.GetOrganizationMembershipQuery{
		OrganizationID: taskExecutionOrg, UserID: admin.ID,
	}).Return(nil, store.ErrNotFound)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/external-agents/"+session.ID+"/ws/stream", nil)
	req = mux.SetURLVars(req, map[string]string{"sessionID": session.ID})
	req = req.WithContext(setRequestUser(req.Context(), *admin))
	rec := httptest.NewRecorder()

	server.proxyStreamWebSocket(rec, req)

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "doesn't support connection hijacking")
}

func TestDesktopStream_ProjectWriterCanControlTaskDesktop(t *testing.T) {
	server, st := taskExecutionServer(t)
	writer := &types.User{ID: "usr_writer"}
	session := taskDesktopSession()
	task := &types.SpecTask{ID: taskExecutionTask, ProjectID: taskExecutionProject}
	st.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil)
	st.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	expectTaskExecutionMembership(st, writer.ID)
	expectTaskExecutionGrant(st, writer.ID, types.ActionUpdate)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/external-agents/"+session.ID+"/ws/stream", nil)
	req = req.WithContext(setRequestUser(req.Context(), *writer))
	require.False(t, server.desktopStreamReadOnly(req, session.ID))
}

func TestDesktopStream_ForeignScopedKeyCannotViewOrControl(t *testing.T) {
	server, st := taskExecutionServer(t)
	session := taskDesktopSession()
	st.EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).Times(2)
	key := &types.User{
		ID: "usr_task_owner", TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI,
		OrganizationID: taskExecutionOrg, ProjectID: "prj_other", SessionID: "ses_other", SpecTaskID: "spt_other",
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/external-agents/"+session.ID+"/ws/stream", nil)
	req = req.WithContext(setRequestUser(req.Context(), *key))
	rec := httptest.NewRecorder()
	require.False(t, server.authorizeDesktopID(rec, req, session.ID, types.ActionGet))
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.True(t, server.desktopStreamReadOnly(req, session.ID))
}
