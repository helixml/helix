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

func TestEnableSkillRejectsScopedAPIKeys(t *testing.T) {
	tests := []struct {
		name string
		user *types.User
	}{
		{
			name: "org-scoped key",
			user: &types.User{
				ID: "usr_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeAPIKey,
				Token:      types.APIKeyPrefix + strings.Repeat("o", 44),
				APIKeyType: types.APIkeytypeAPI, OrganizationID: "org_1",
			},
		},
		{
			name: "agent-scoped key",
			user: &types.User{
				ID: "usr_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeAPIKey,
				Token:      types.APIKeyPrefix + strings.Repeat("p", 44),
				APIKeyType: types.APIkeytypeAPI, ProjectID: "prj_1",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			server := &HelixAPIServer{Store: mockStore}

			req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/app_1/skills/code-intelligence/enable", nil)
			req = mux.SetURLVars(req, map[string]string{"id": "app_1", "skill": "code-intelligence"})
			req = req.WithContext(setTestRequestUser(req.Context(), tc.user))

			rr := httptest.NewRecorder()
			system.Wrapper(server.handleEnableSkill)(rr, req)
			require.Equal(t, http.StatusForbidden, rr.Code)
		})
	}
}
