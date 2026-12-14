package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/inferencerouter"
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

// Inference routing is independent of sandbox placement: a heartbeat from an
// inference-only runner (either flag) still keeps it routable for its
// profile's models, and the placement flag reaches the store unchanged.
func TestHeartbeatFromInferenceOnlyRunnerStaysRoutable(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	mockStore.EXPECT().UpdateSandboxHeartbeat(gomock.Any(), "gpu-1", gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, req *types.SandboxHeartbeatRequest, _ int) error {
			require.True(t, req.SandboxPlacementDisabled)
			return nil
		})
	mockStore.EXPECT().GetRunnerAssignment(gomock.Any(), "gpu-1").
		Return(&types.RunnerAssignment{RunnerID: "gpu-1", ProfileID: "prof-1"}, nil)
	mockStore.EXPECT().GetRunnerProfile(gomock.Any(), "prof-1").
		Return(&types.RunnerProfile{ID: "prof-1", Models: []types.ProfileModel{{Name: "qwen-test"}}}, nil)

	apiServer := &HelixAPIServer{
		Store:           mockStore,
		Cfg:             &config.ServerConfig{SandboxMaxDevContainers: -1},
		inferenceRouter: inferencerouter.NewRouter(),
	}
	router := newSandboxRegistryTestRouter(apiServer, &registryTestRunner)
	rec := serveRegistry(router, http.MethodPost, "/sandboxes/gpu-1/heartbeat",
		`{"sandbox_placement_disabled":true,"profile_status":"running"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	picked, err := apiServer.inferenceRouter.PickRunner("qwen-test")
	require.NoError(t, err)
	require.Equal(t, "gpu-1", picked.ID)
}
