package services

import (
	"context"
	"errors"
	"testing"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func allowApproveSpecsExecution(t *testing.T, service *SpecDrivenTaskService, mockStore *store.MockStore, sessionID string) {
	t.Helper()
	mockStore.EXPECT().GetSession(gomock.Any(), sessionID).Return(&types.Session{
		ID: sessionID, Owner: "usr_runtime_owner",
	}, nil).AnyTimes()
	service.AuthorizeTaskExecution = func(_ context.Context, _ *types.SpecTask, userID string) error {
		require.Equal(t, "usr_runtime_owner", userID)
		return nil
	}
}

func TestStartSpecGeneration_RechecksTaskOwnerAccessBeforeProvisioning(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	service := NewSpecDrivenTaskService(mockStore, nil, "", nil, nil, nil, nil, nil, NewDisabledKoditService())
	service.AuthorizeTaskExecution = func(_ context.Context, _ *types.SpecTask, userID string) error {
		require.Equal(t, "usr_creator", userID)
		return errors.New("project write access revoked")
	}
	mockStore.EXPECT().UpdateSpecTask(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, task *types.SpecTask) error {
			require.Equal(t, types.TaskStatusBacklog, task.Status)
			require.Contains(t, task.Metadata["error"], "project write access revoked")
			return nil
		})

	service.StartSpecGeneration(context.Background(), &types.SpecTask{
		ID:        "spt_1",
		ProjectID: "prj_1",
		CreatedBy: "usr_creator",
		Status:    types.TaskStatusQueuedSpecGeneration,
	})
}

func TestTaskExecutionAuthorization_FailsClosedWhenUnconfigured(t *testing.T) {
	service := NewSpecDrivenTaskService(nil, nil, "", nil, nil, nil, nil, nil, NewDisabledKoditService())
	require.Error(t, service.authorizeTaskExecution(context.Background(), &types.SpecTask{}, "usr_1"))
}

func TestApproveSpecs_RechecksPlanningSessionOwnerBeforeImplementation(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	service := NewSpecDrivenTaskService(mockStore, nil, "", nil, nil, nil, nil, nil, NewDisabledKoditService())
	task := &types.SpecTask{
		ID:                "spt_approve",
		ProjectID:         "prj_1",
		CreatedBy:         "usr_admin",
		PlanningSessionID: "ses_planning",
		Status:            types.TaskStatusSpecApproved,
		SpecApproval:      &types.SpecApprovalResponse{Approved: true},
		CodeAgentConfig:   testSpecTaskCodeAgentConfig(),
	}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	mockStore.EXPECT().GetSession(gomock.Any(), task.PlanningSessionID).Return(&types.Session{
		ID: task.PlanningSessionID, Owner: "usr_runtime_owner",
	}, nil)
	service.AuthorizeTaskExecution = func(_ context.Context, authorizedTask *types.SpecTask, userID string) error {
		require.Same(t, task, authorizedTask)
		require.Equal(t, "usr_runtime_owner", userID)
		return errors.New("project write access revoked")
	}
	service.EnqueueMessageToAgent = func(context.Context, *types.SpecTask, string, string, types.TurnProvenance) error {
		t.Fatal("approval must not enqueue implementation after authorization fails")
		return nil
	}
	service.TransitionToImplementation = func(context.Context, *types.SpecTask, string) error {
		t.Fatal("approval must not switch agent phase after authorization fails")
		return nil
	}

	err := service.ApproveSpecs(context.Background(), &types.SpecTask{ID: task.ID})

	require.ErrorContains(t, err, "task implementation authorization failed")
	require.ErrorContains(t, err, "project write access revoked")
}

func TestApproveSpecs_PlanningSessionLookupFailureDoesNotFallbackToCreator(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	service := NewSpecDrivenTaskService(mockStore, nil, "", nil, nil, nil, nil, nil, NewDisabledKoditService())
	task := &types.SpecTask{
		ID:                "spt_missing_session",
		CreatedBy:         "usr_creator",
		PlanningSessionID: "ses_missing",
		Status:            types.TaskStatusSpecApproved,
		SpecApproval:      &types.SpecApprovalResponse{Approved: true},
	}
	mockStore.EXPECT().GetSpecTask(gomock.Any(), task.ID).Return(task, nil)
	mockStore.EXPECT().GetSession(gomock.Any(), task.PlanningSessionID).Return(nil, store.ErrNotFound)
	service.AuthorizeTaskExecution = func(context.Context, *types.SpecTask, string) error {
		t.Fatal("missing planning session must not fall back to the task creator")
		return nil
	}

	err := service.ApproveSpecs(context.Background(), &types.SpecTask{ID: task.ID})

	require.ErrorContains(t, err, "failed to get planning session")
}
