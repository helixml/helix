package store

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
)

func (suite *PostgresStoreTestSuite) createApprovalFixture() (*types.SpecTask, *types.SpecTaskDesignReview) {
	project := suite.createTestProject()
	task := &types.SpecTask{
		ID: "task-" + system.GenerateUUID(), ProjectID: project.ID, Name: "approval",
		Status: types.TaskStatusSpecReview, CreatedBy: project.UserID, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	suite.Require().NoError(suite.db.CreateSpecTask(suite.ctx, task))
	review := &types.SpecTaskDesignReview{
		ID: "review-" + system.GenerateUUID(), SpecTaskID: task.ID,
		Status: types.SpecTaskDesignReviewStatusPending, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	suite.Require().NoError(suite.db.CreateSpecTaskDesignReview(suite.ctx, review))
	suite.T().Cleanup(func() { _ = suite.db.DeleteProject(context.Background(), project.ID) })
	return task, review
}

func approvalRequest(taskID, reviewID, userID string, at time.Time) SpecTaskApproval {
	return SpecTaskApproval{
		TaskID: taskID, ReviewID: reviewID, ApprovedBy: userID, ApprovedAt: at,
		QueuedBy: types.TurnProvenance{Origin: types.TurnOriginUser, UserID: userID},
	}
}

func (suite *PostgresStoreTestSuite) TestApproveSpecTaskRollsBackReviewWhenTaskWriteFails() {
	task, review := suite.createApprovalFixture()
	callback := "test:fail-approval-" + task.ID
	suite.Require().NoError(suite.db.gdb.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "spec_tasks" {
			tx.AddError(errors.New("forced task write failure"))
		}
	}))
	suite.T().Cleanup(func() { _ = suite.db.gdb.Callback().Update().Remove(callback) })

	_, _, err := suite.db.ApproveSpecTask(suite.ctx, approvalRequest(task.ID, review.ID, "user-1", time.Now()))
	suite.Require().ErrorContains(err, "forced task write failure")
	storedReview, err := suite.db.GetSpecTaskDesignReview(suite.ctx, review.ID)
	suite.Require().NoError(err)
	suite.Equal(types.SpecTaskDesignReviewStatusPending, storedReview.Status)
	storedTask, err := suite.db.GetSpecTask(suite.ctx, task.ID)
	suite.Require().NoError(err)
	suite.Equal(types.TaskStatusSpecReview, storedTask.Status)
}

func (suite *PostgresStoreTestSuite) TestApproveSpecTaskConcurrentReplayPreservesFirstApproval() {
	task, review := suite.createApprovalFixture()
	stale := time.Now().Add(-time.Hour)
	task.SpecApprovedAt = &stale
	suite.Require().NoError(suite.db.UpdateSpecTask(suite.ctx, task))

	times := []time.Time{time.Now().Add(-time.Minute), time.Now()}
	type result struct {
		task         *types.SpecTask
		transitioned bool
		err          error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i := range times {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			approved, transitioned, err := suite.db.ApproveSpecTask(context.Background(), approvalRequest(task.ID, review.ID, string(rune('a'+i)), times[i]))
			results <- result{approved, transitioned, err}
		}(i)
	}
	wg.Wait()
	close(results)
	winners := 0
	var winner *types.SpecTask
	for result := range results {
		suite.Require().NoError(result.err)
		if result.transitioned {
			winners++
			winner = result.task
		}
	}
	suite.Equal(1, winners)
	storedTask, err := suite.db.GetSpecTask(suite.ctx, task.ID)
	suite.Require().NoError(err)
	suite.Require().NotNil(winner)
	suite.Equal(winner.SpecApprovedBy, storedTask.SpecApprovedBy)
	suite.Equal(winner.SpecApprovedAt.UTC(), storedTask.SpecApprovedAt.UTC())
	suite.NotEqual(stale.UTC(), storedTask.SpecApprovedAt.UTC())
	storedReview, err := suite.db.GetSpecTaskDesignReview(suite.ctx, review.ID)
	suite.Require().NoError(err)
	suite.Equal(storedTask.SpecApprovedAt.UTC(), storedReview.ApprovedAt.UTC())
}

func (suite *PostgresStoreTestSuite) TestApproveSpecTaskPublishesAfterReviewCommit() {
	task, review := suite.createApprovalFixture()
	observed := make(chan types.SpecTaskDesignReviewStatus, 1)
	sub, err := suite.db.SubscribeForTasks(suite.ctx, &SpecTaskSubscriptionFilter{
		Statuses: []types.SpecTaskStatus{types.TaskStatusSpecApproved},
	}, func(*types.SpecTask) error {
		stored, getErr := suite.db.GetSpecTaskDesignReview(context.Background(), review.ID)
		if getErr != nil {
			return getErr
		}
		observed <- stored.Status
		return nil
	})
	suite.Require().NoError(err)
	defer sub.Unsubscribe()
	time.Sleep(50 * time.Millisecond)

	_, transitioned, err := suite.db.ApproveSpecTask(suite.ctx, approvalRequest(task.ID, review.ID, "user-1", time.Now()))
	suite.Require().NoError(err)
	suite.True(transitioned)
	select {
	case status := <-observed:
		suite.Equal(types.SpecTaskDesignReviewStatusApproved, status)
	case <-time.After(2 * time.Second):
		suite.Fail("timed out waiting for approved task event")
	}
}

func (suite *PostgresStoreTestSuite) TestArchivedTaskCannotBeApprovedOrClaimImplementation() {
	task, review := suite.createApprovalFixture()
	task.Archived = true
	suite.Require().NoError(suite.db.UpdateSpecTask(suite.ctx, task))

	_, _, err := suite.db.ApproveSpecTask(suite.ctx, approvalRequest(task.ID, review.ID, "user-1", time.Now()))
	suite.Require().ErrorIs(err, ErrSpecTaskNotAwaitingApproval)
	storedReview, getErr := suite.db.GetSpecTaskDesignReview(suite.ctx, review.ID)
	suite.Require().NoError(getErr)
	suite.Equal(types.SpecTaskDesignReviewStatusPending, storedReview.Status)

	task.Status = types.TaskStatusSpecApproved
	suite.Require().NoError(suite.db.UpdateSpecTask(suite.ctx, task))
	transitioned, transitionErr := suite.db.TransitionSpecTaskStatus(
		suite.ctx, task.ID, []types.SpecTaskStatus{types.TaskStatusSpecApproved}, types.TaskStatusImplementationQueued, nil,
	)
	suite.Require().NoError(transitionErr)
	suite.False(transitioned)
}

func (suite *PostgresStoreTestSuite) TestRecordSpecTaskApprovalRetryPersistsWithoutPublishingOrOverwritingMovedTask() {
	task, review := suite.createApprovalFixture()
	_, _, err := suite.db.ApproveSpecTask(suite.ctx, approvalRequest(task.ID, review.ID, "user-1", time.Now()))
	suite.Require().NoError(err)
	events := make(chan struct{}, 1)
	sub, err := suite.db.SubscribeForTasks(suite.ctx, &SpecTaskSubscriptionFilter{Statuses: []types.SpecTaskStatus{
		types.TaskStatusSpecApproved, types.TaskStatusImplementationQueued,
	}}, func(*types.SpecTask) error {
		events <- struct{}{}
		return nil
	})
	suite.Require().NoError(err)
	time.Sleep(50 * time.Millisecond)

	suite.Require().NoError(suite.db.RecordSpecTaskApprovalRetry(suite.ctx, task.ID, "implementation handoff retrying: database unavailable"))
	stored, err := suite.db.GetSpecTask(suite.ctx, task.ID)
	suite.Require().NoError(err)
	suite.Equal("implementation handoff retrying: database unavailable", stored.Metadata["error"])
	suite.NotEmpty(stored.Metadata["error_timestamp"])
	select {
	case <-events:
		suite.Fail("approval retry metadata must not publish a task event")
	case <-time.After(150 * time.Millisecond):
	}
	suite.Require().NoError(sub.Unsubscribe())

	stored.Status = types.TaskStatusImplementation
	suite.Require().NoError(suite.db.UpdateSpecTask(suite.ctx, stored))
	suite.Require().NoError(suite.db.RecordSpecTaskApprovalRetry(suite.ctx, task.ID, "new retry"))
	stored, err = suite.db.GetSpecTask(suite.ctx, task.ID)
	suite.Require().NoError(err)
	suite.Equal("implementation handoff retrying: database unavailable", stored.Metadata["error"])
}
