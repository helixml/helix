package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func newSandboxPlacementTestRouter(apiServer *HelixAPIServer, caller *types.User) *mux.Router {
	router := mux.NewRouter()
	subRouter := router.PathPrefix(APIPrefix).Subrouter()
	subRouter.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if caller != nil {
				r = r.WithContext(setRequestUser(r.Context(), *caller))
			}
			next.ServeHTTP(w, r)
		})
	})
	adminRouter := subRouter.MatcherFunc(matchAllRoutes).Subrouter()
	adminRouter.Use(requireAdmin)
	adminRouter.HandleFunc("/sandboxes/{id}/placement", apiServer.setSandboxPlacement).Methods(http.MethodPut)
	return router
}

// Non-admins (users and runner tokens) must be refused before any store
// access; the mock has no expectations, so a write would fail the test.
func TestSetSandboxPlacement_NonAdminDenied(t *testing.T) {
	for _, caller := range []*types.User{&registryTestUser, &registryTestRunner, nil} {
		ctrl := gomock.NewController(t)
		router := newSandboxPlacementTestRouter(&HelixAPIServer{Store: store.NewMockStore(ctrl)}, caller)
		rec := serveRegistry(router, http.MethodPut, "/sandboxes/gpu-1/placement", `{"disabled":true}`)
		require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, rec.Code)
		ctrl.Finish()
	}
}

func TestSetSandboxPlacement_AdminTogglesFlag(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	router := newSandboxPlacementTestRouter(&HelixAPIServer{Store: mockStore}, &registryTestAdmin)

	for _, disabled := range []bool{true, false} {
		mockStore.EXPECT().SetSandboxPlacementDisabled(gomock.Any(), "gpu-1", disabled).Return(nil)
		mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "gpu-1").
			Return(&types.SandboxInstance{ID: "gpu-1", Status: "online", SandboxPlacementDisabled: disabled}, nil)

		body := `{"disabled":false}`
		if disabled {
			body = `{"disabled":true}`
		}
		rec := serveRegistry(router, http.MethodPut, "/sandboxes/gpu-1/placement", body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got types.SandboxInstance
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, disabled, got.SandboxPlacementDisabled)
	}
}

func TestSetSandboxPlacement_Validation(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	router := newSandboxPlacementTestRouter(&HelixAPIServer{Store: mockStore}, &registryTestAdmin)

	rec := serveRegistry(router, http.MethodPut, "/sandboxes/gpu-1/placement", `{}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	mockStore.EXPECT().SetSandboxPlacementDisabled(gomock.Any(), "missing", true).Return(store.ErrNotFound)
	rec = serveRegistry(router, http.MethodPut, "/sandboxes/missing/placement", `{"disabled":true}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
}
