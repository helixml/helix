package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestDeleteAPIKeyRejectsNonOrgScopedNonAgentKey(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{
		Store:      mockStore,
		Controller: &controller.Controller{Options: controller.Options{Store: mockStore}},
	}
	user := &types.User{
		ID: "usr_1", Type: types.OwnerTypeUser, TokenType: types.TokenTypeAPIKey,
		Token: types.APIKeyPrefix + strings.Repeat("a", 44), APIKeyType: types.APIkeytypeApp, AppID: "app_1",
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/api_keys?key="+types.APIKeyPrefix+strings.Repeat("b", 44), nil)
	req = req.WithContext(setTestRequestUser(req.Context(), user))

	_, err := server.deleteAPIKey(nil, req)
	var httpErr *system.HTTPError
	require.ErrorAs(t, err, &httpErr)
	require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
}
