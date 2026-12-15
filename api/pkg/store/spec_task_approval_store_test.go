package store

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type approvalLockOrderTestKey struct{}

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

func (suite *PostgresStoreTestSuite) TestDesignReviewDocumentUpdateUsesApprovalLockOrder() {
	task, review := suite.createApprovalFixture()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	documentAtTask := make(chan struct{})
	allowDocumentTask := make(chan struct{})
	approvalAtTask := make(chan struct{})
	allowApprovalTask := make(chan struct{})
	approvalLockedTask := make(chan struct{})
	allowApprovalReview := make(chan struct{})
	var documentBeforeOnce sync.Once
	var approvalBeforeOnce sync.Once
	var approvalAfterOnce sync.Once
	var releaseDocumentOnce sync.Once
	var releaseApprovalTaskOnce sync.Once
	var releaseApprovalReviewOnce sync.Once
	releaseDocument := func() { releaseDocumentOnce.Do(func() { close(allowDocumentTask) }) }
	releaseApprovalTask := func() { releaseApprovalTaskOnce.Do(func() { close(allowApprovalTask) }) }
	releaseApprovalReview := func() { releaseApprovalReviewOnce.Do(func() { close(allowApprovalReview) }) }
	defer releaseDocument()
	defer releaseApprovalTask()
	defer releaseApprovalReview()

	queryCallback := "test:design-review-lock-order:query"
	suite.Require().NoError(suite.db.gdb.Callback().Query().Before("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if tx.Statement.Table != "spec_tasks" {
			return
		}
		switch tx.Statement.Context.Value(approvalLockOrderTestKey{}) {
		case "document":
			documentBeforeOnce.Do(func() {
				close(documentAtTask)
				<-allowDocumentTask
			})
		case "approval":
			approvalBeforeOnce.Do(func() {
				close(approvalAtTask)
				<-allowApprovalTask
			})
		}
	}))
	updateCallback := "test:design-review-lock-order:update"
	suite.Require().NoError(suite.db.gdb.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
		if tx.Statement.Table != "spec_tasks" || tx.Statement.Context.Value(approvalLockOrderTestKey{}) != "document" {
			return
		}
		documentBeforeOnce.Do(func() {
			close(documentAtTask)
			<-allowDocumentTask
		})
	}))
	queryAfterCallback := "test:design-review-lock-order:query-after"
	suite.Require().NoError(suite.db.gdb.Callback().Query().After("gorm:query").Register(queryAfterCallback, func(tx *gorm.DB) {
		if tx.Statement.Table != "spec_tasks" || tx.Statement.Context.Value(approvalLockOrderTestKey{}) != "approval" {
			return
		}
		approvalAfterOnce.Do(func() {
			close(approvalLockedTask)
			<-allowApprovalReview
		})
	}))
	defer suite.db.gdb.Callback().Query().Remove(queryCallback)
	defer suite.db.gdb.Callback().Update().Remove(updateCallback)
	defer suite.db.gdb.Callback().Query().Remove(queryAfterCallback)

	blocker := suite.db.gdb.WithContext(ctx).Begin()
	suite.Require().NoError(blocker.Error)
	defer blocker.Rollback()
	var blockedTask types.SpecTask
	suite.Require().NoError(blocker.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", task.ID).Take(&blockedTask).Error)

	documentErr := make(chan error, 1)
	go func() {
		documentCtx := context.WithValue(ctx, approvalLockOrderTestKey{}, "document")
		documentErr <- suite.db.UpdateSpecTaskDesignReviewDocument(documentCtx, review.ID, task.ID,
			map[string]any{"requirements_spec": "edited review"},
			map[string]any{"requirements_spec": "edited task"},
		)
	}()

	select {
	case <-documentAtTask:
	case <-ctx.Done():
		suite.Require().NoError(ctx.Err(), "document update did not attempt the task lock")
	}

	probe := suite.db.gdb.WithContext(ctx).Begin()
	suite.Require().NoError(probe.Error)
	var probedReview types.SpecTaskDesignReview
	probeErr := probe.Clauses(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}).
		Select("id").Where("id = ?", review.ID).Take(&probedReview).Error
	suite.Require().NoError(probe.Rollback().Error)

	type approvalResult struct {
		transitioned bool
		err          error
	}
	approvalDone := make(chan approvalResult, 1)
	go func() {
		approvalCtx := context.WithValue(ctx, approvalLockOrderTestKey{}, "approval")
		_, transitioned, err := suite.db.ApproveSpecTask(approvalCtx, approvalRequest(task.ID, review.ID, "approver", time.Now()))
		approvalDone <- approvalResult{transitioned: transitioned, err: err}
	}()

	select {
	case <-approvalAtTask:
	case <-ctx.Done():
		suite.Require().NoError(ctx.Err(), "approval did not attempt the task lock")
	}
	suite.Require().NoError(blocker.Commit().Error)
	releaseApprovalTask()
	select {
	case <-approvalLockedTask:
	case <-ctx.Done():
		suite.Require().NoError(ctx.Err(), "approval did not acquire the task lock")
	}
	releaseDocument()
	releaseApprovalReview()

	var approval approvalResult
	select {
	case approval = <-approvalDone:
	case <-ctx.Done():
		suite.Require().NoError(ctx.Err(), "approval did not finish")
	}
	var updateErr error
	select {
	case updateErr = <-documentErr:
	case <-ctx.Done():
		suite.Require().NoError(ctx.Err(), "document update did not finish")
	}

	suite.Require().NoError(approval.err)
	suite.True(approval.transitioned)
	suite.ErrorIs(updateErr, ErrSpecTaskDesignReviewNotEditable)
	suite.Require().NoError(probeErr, "document update locked the review before the task")

	storedTask, err := suite.db.GetSpecTask(suite.ctx, task.ID)
	suite.Require().NoError(err)
	suite.Equal(types.TaskStatusSpecApproved, storedTask.Status)
	suite.Empty(storedTask.RequirementsSpec)
	storedReview, err := suite.db.GetSpecTaskDesignReview(suite.ctx, review.ID)
	suite.Require().NoError(err)
	suite.Equal(types.SpecTaskDesignReviewStatusApproved, storedReview.Status)
	suite.Empty(storedReview.RequirementsSpec)
}

func (suite *PostgresStoreTestSuite) TestDesignReviewDocumentUpdateRejectsClosedReviews() {
	for _, status := range []types.SpecTaskDesignReviewStatus{
		types.SpecTaskDesignReviewStatusApproved,
		types.SpecTaskDesignReviewStatusSuperseded,
	} {
		suite.Run(string(status), func() {
			task, review := suite.createApprovalFixture()
			review.Status = status
			suite.Require().NoError(suite.db.UpdateSpecTaskDesignReview(suite.ctx, review))

			err := suite.db.UpdateSpecTaskDesignReviewDocument(suite.ctx, review.ID, task.ID,
				map[string]any{"requirements_spec": "edited review"},
				map[string]any{"requirements_spec": "edited task"},
			)
			suite.ErrorIs(err, ErrSpecTaskDesignReviewNotEditable)

			storedTask, err := suite.db.GetSpecTask(suite.ctx, task.ID)
			suite.Require().NoError(err)
			suite.Empty(storedTask.RequirementsSpec)
			storedReview, err := suite.db.GetSpecTaskDesignReview(suite.ctx, review.ID)
			suite.Require().NoError(err)
			suite.Equal(status, storedReview.Status)
			suite.Empty(storedReview.RequirementsSpec)
		})
	}
}

func (suite *PostgresStoreTestSuite) TestDesignReviewDocumentUpdateMissingTaskDoesNotWriteReview() {
	_, review := suite.createApprovalFixture()
	err := suite.db.UpdateSpecTaskDesignReviewDocument(suite.ctx, review.ID, "missing-task",
		map[string]any{"requirements_spec": "edited review"},
		map[string]any{"requirements_spec": "edited task"},
	)
	suite.ErrorIs(err, ErrSpecTaskDesignReviewNotEditable)

	storedReview, err := suite.db.GetSpecTaskDesignReview(suite.ctx, review.ID)
	suite.Require().NoError(err)
	suite.Equal(types.SpecTaskDesignReviewStatusPending, storedReview.Status)
	suite.Empty(storedReview.RequirementsSpec)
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
