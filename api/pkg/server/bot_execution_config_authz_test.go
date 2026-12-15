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

func TestBotExecutionConfigRoutesEnforceTenantScope(t *testing.T) {
	srv := newUserDetailsTestServer(t)
	session := &types.Session{
		ID:             "ses_bot",
		Owner:          tenantAAdmin,
		OrganizationID: tenantAOrg,
		Metadata: types.SessionMetadata{
			AgentType:   string(types.AgentTypeZedExternal),
			OrgWorkerID: "b-worker",
		},
	}
	// No write or runtime access is expected from any refused request.
	srv.Store.(*store.MockStore).EXPECT().GetSession(gomock.Any(), session.ID).Return(session, nil).AnyTimes()
	botDetail := srv.withHelixOrgIdentity(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	const botPath = "/api/v1/orgs/" + tenantAOrg + "/bots/b-worker"
	config := types.SessionExecutionConfigUpdateRequest{CodeAgentConfig: &types.CodeAgentExecutionConfig{
		Runtime:        types.CodeAgentRuntimeOpenCode,
		CredentialType: types.CodeAgentCredentialTypeAPIKey,
		ProviderRef:    "approved-provider",
		Model:          "model",
	}}
	for _, tc := range []struct {
		name        string
		user        types.User
		wantBotRead int
	}{
		{"other tenant owner", types.User{ID: tenantBAdmin}, http.StatusForbidden},
		{"key scoped to another org", types.User{ID: tenantBAdmin, OrganizationID: tenantBOrg, TokenType: types.TokenTypeAPIKey}, http.StatusForbidden},
		{"member without session access", types.User{ID: tenantAUser}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, botPath, nil)
			req = mux.SetURLVars(req, map[string]string{"org": tenantAOrg})
			req = req.WithContext(setRequestUser(req.Context(), tc.user))
			rr := httptest.NewRecorder()
			botDetail.ServeHTTP(rr, req)
			require.Equal(t, tc.wantBotRead, rr.Code, rr.Body.String())

			rr = callUpdateSessionExecutionConfig(t, srv, tc.user, session.ID, config)
			require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		})
	}
}
