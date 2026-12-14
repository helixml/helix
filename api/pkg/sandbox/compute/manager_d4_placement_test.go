package compute

import (
	"context"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestD4NeverShedsPlacementDisabledRunners(t *testing.T) {
	store := newFakeStore()
	m, err := NewManager(NewStubProvider("stub"), store, ManagerConfig{
		Floor:                   0,
		Max:                     3,
		MaxConcurrentProvisions: 1,
		ReconcileInterval:       time.Second,
		HealthCheckTimeout:      time.Second,
		IdleTimeout:             time.Minute,
	})
	require.NoError(t, err)

	rows := []*types.SandboxInstance{
		{ID: "admin-disabled", Provider: "stub", ProviderID: "wr-admin", ComputeState: string(StateReady), Status: "online", SandboxPlacementDisabled: true},
		{ID: "runner-disabled", Provider: "stub", ProviderID: "wr-runner", ComputeState: string(StateReady), Status: "online", SandboxPlacementDisabledByRunner: true},
		{ID: "placeable", Provider: "stub", ProviderID: "wr-placeable", ComputeState: string(StateReady), Status: "online", MaxSandboxes: -1},
	}
	for _, row := range rows {
		require.NoError(t, store.RegisterSandboxInstance(context.Background(), row))
		m.idleSince[row.ID] = time.Now().Add(-2 * time.Minute)
	}

	require.NoError(t, m.Reconcile(context.Background()))
	_, adminErr := store.GetSandboxInstance(context.Background(), "admin-disabled")
	_, runnerErr := store.GetSandboxInstance(context.Background(), "runner-disabled")
	_, placeableErr := store.GetSandboxInstance(context.Background(), "placeable")
	require.NoError(t, adminErr)
	require.NoError(t, runnerErr)
	require.Error(t, placeableErr)
}

func TestD4PlacementDisabledRunnerDoesNotSatisfyFloor(t *testing.T) {
	store := newFakeStore()
	m, err := NewManager(NewStubProvider("stub"), store, ManagerConfig{
		Floor:                   1,
		Max:                     2,
		MaxConcurrentProvisions: 1,
		ReconcileInterval:       time.Second,
		HealthCheckTimeout:      time.Second,
		IdleTimeout:             time.Minute,
	})
	require.NoError(t, err)

	rows := []*types.SandboxInstance{
		{ID: "inference-only", Provider: "stub", ProviderID: "wr-inference", ComputeState: string(StateReady), Status: "online", SandboxPlacementDisabled: true},
		{ID: "last-placeable", Provider: "stub", ProviderID: "wr-placeable", ComputeState: string(StateReady), Status: "online", MaxSandboxes: -1},
	}
	for _, row := range rows {
		require.NoError(t, store.RegisterSandboxInstance(context.Background(), row))
		m.idleSince[row.ID] = time.Now().Add(-2 * time.Minute)
	}

	require.NoError(t, m.Reconcile(context.Background()))
	for _, id := range []string{"inference-only", "last-placeable"} {
		_, err := store.GetSandboxInstance(context.Background(), id)
		require.NoError(t, err)
	}
}
