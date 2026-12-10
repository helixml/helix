package store

import (
	"sync"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// Concurrent sign-ins (a double-clicked or retried OAuth callback) must leave
// exactly one subscription for the user, and never touch another owner's.
func (suite *PostgresStoreTestSuite) TestReplaceAntigravitySubscriptionConcurrent() {
	userID := system.GenerateUserID()
	otherID := system.GenerateUserID()
	newSub := func(owner string) *types.AntigravitySubscription {
		return &types.AntigravitySubscription{
			OwnerID: owner, OwnerType: types.OwnerTypeUser, Name: "My Google Subscription",
			EncryptedCredentials: "sealed", Status: "active", CreatedBy: owner,
		}
	}
	other, err := suite.db.ReplaceAntigravitySubscription(suite.ctx, newSub(otherID))
	suite.Require().NoError(err)
	_, err = suite.db.ReplaceAntigravitySubscription(suite.ctx, newSub(userID))
	suite.Require().NoError(err)

	const signIns = 8
	var wg sync.WaitGroup
	errs := make([]error, signIns)
	for i := range signIns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = suite.db.ReplaceAntigravitySubscription(suite.ctx, newSub(userID))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		suite.Require().NoError(err)
	}

	subs, err := suite.db.ListAntigravitySubscriptions(suite.ctx, userID)
	suite.Require().NoError(err)
	suite.Len(subs, 1)
	kept, err := suite.db.ListAntigravitySubscriptions(suite.ctx, otherID)
	suite.Require().NoError(err)
	suite.Require().Len(kept, 1)
	suite.Equal(other.ID, kept[0].ID)
}
