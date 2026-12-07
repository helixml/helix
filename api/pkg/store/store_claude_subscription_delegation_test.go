package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// subscriptionDelegatedTo is the consent gate for SpecTask.CredentialOwnerID.
// If it ever returns true without an explicit grant, any member who can create a
// task could spend another user's Claude quota — so pin the behaviour.
func TestSubscriptionDelegatedTo(t *testing.T) {
	tests := []struct {
		name  string
		sub   *types.ClaudeSubscription
		orgID string
		want  bool
	}{
		{
			name:  "granted for this org",
			sub:   &types.ClaudeSubscription{DelegatedOrgIDs: []string{"org_a", "org_b"}},
			orgID: "org_b",
			want:  true,
		},
		{
			name:  "granted for a different org only",
			sub:   &types.ClaudeSubscription{DelegatedOrgIDs: []string{"org_a"}},
			orgID: "org_b",
			want:  false,
		},
		{
			name:  "no grant at all is the default and must not delegate",
			sub:   &types.ClaudeSubscription{},
			orgID: "org_a",
			want:  false,
		},
		{
			name:  "empty org id never matches",
			sub:   &types.ClaudeSubscription{DelegatedOrgIDs: []string{""}},
			orgID: "",
			want:  false,
		},
		{
			name:  "nil subscription",
			sub:   nil,
			orgID: "org_a",
			want:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := subscriptionDelegatedTo(tc.sub, tc.orgID); got != tc.want {
				t.Fatalf("subscriptionDelegatedTo() = %v, want %v", got, tc.want)
			}
		})
	}
}

func (suite *PostgresStoreTestSuite) TestUpdateClaudeSubscriptionDelegationConcurrent() {
	suffix := system.GenerateUUID()
	org, err := suite.db.CreateOrganization(suite.ctx, &types.Organization{
		ID: system.GenerateOrganizationID(), Name: "delegation-race-" + suffix, Owner: "usr_owner_" + suffix,
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _ = suite.db.DeleteOrganization(context.Background(), org.ID) })
	create := func(owner string) *types.ClaudeSubscription {
		sub, err := suite.db.CreateClaudeSubscription(suite.ctx, &types.ClaudeSubscription{
			OwnerID: owner, OwnerType: types.OwnerTypeUser, Status: "active",
			EncryptedCredentials: "encrypted", CreatedBy: owner,
		})
		suite.Require().NoError(err)
		suite.T().Cleanup(func() { _ = suite.db.DeleteClaudeSubscription(context.Background(), sub.ID) })
		return sub
	}
	subA := create("usr_a_" + suffix)
	subB := create("usr_b_" + suffix)

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, sub := range []*types.ClaudeSubscription{subA, subB} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			_, err := suite.db.UpdateClaudeSubscriptionDelegation(context.Background(), id, []string{org.ID}, false)
			results <- err
		}(sub.ID)
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	conflicts := 0
	for result := range results {
		if result == nil {
			successes++
			continue
		}
		var conflict *ClaudeSubscriptionDelegationConflictError
		suite.Require().True(errors.As(result, &conflict), result.Error())
		suite.Equal(org.ID, conflict.OrganizationID)
		conflicts++
	}
	suite.Equal(1, successes)
	suite.Equal(1, conflicts)

	delegated, err := suite.db.GetDelegatedClaudeSubscriptionForOrg(suite.ctx, org.ID)
	suite.Require().NoError(err)
	suite.Contains([]string{subA.ID, subB.ID}, delegated.ID)
}

func (suite *PostgresStoreTestSuite) TestDelegatedClaudeSubscriptionResolution() {
	suffix := system.GenerateUUID()
	orgID := "org_" + suffix
	create := func(owner string, orgs ...string) *types.ClaudeSubscription {
		sub, err := suite.db.CreateClaudeSubscription(suite.ctx, &types.ClaudeSubscription{
			OwnerID: owner, OwnerType: types.OwnerTypeUser, Status: "active",
			EncryptedCredentials: "encrypted", CreatedBy: owner, DelegatedOrgIDs: orgs,
		})
		suite.Require().NoError(err)
		suite.T().Cleanup(func() { _ = suite.db.DeleteClaudeSubscription(context.Background(), sub.ID) })
		return sub
	}
	createOrg := func(orgID string) *types.ClaudeSubscription {
		sub, err := suite.db.CreateClaudeSubscription(suite.ctx, &types.ClaudeSubscription{
			OwnerID: orgID, OwnerType: types.OwnerTypeOrg, Status: "active",
			EncryptedCredentials: "encrypted", CreatedBy: "usr_admin_" + suffix,
		})
		suite.Require().NoError(err)
		suite.T().Cleanup(func() { _ = suite.db.DeleteClaudeSubscription(context.Background(), sub.ID) })
		return sub
	}

	delegated := create("usr_delegate_"+suffix, orgID)
	owner := create("usr_owner_" + suffix)
	createOrg(orgID)

	sub, err := suite.db.GetDelegatedClaudeSubscriptionForOrg(suite.ctx, orgID)
	suite.Require().NoError(err)
	suite.Equal(delegated.ID, sub.ID)

	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgID,
		Metadata: types.SessionMetadata{SpecTaskID: "spt_1"},
	})
	suite.Require().NoError(err)
	suite.Equal(delegated.ID, sub.ID)

	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgID,
		Metadata: types.SessionMetadata{OrgWorkerID: "chief-of-staff"},
	})
	suite.Require().NoError(err)
	suite.Equal(delegated.ID, sub.ID)

	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgID,
	})
	suite.Require().NoError(err)
	suite.Equal(owner.ID, sub.ID)

	orgFallbackID := "org_owned_fallback_" + suffix
	orgOwned := createOrg(orgFallbackID)
	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: "usr_without_subscription_" + suffix, OrganizationID: orgFallbackID,
		Metadata: types.SessionMetadata{OrgWorkerID: "chief-of-staff"},
	})
	suite.Require().NoError(err)
	suite.Equal(orgOwned.ID, sub.ID)
	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgFallbackID,
		Metadata: types.SessionMetadata{OrgWorkerID: "chief-of-staff"},
	})
	suite.Require().NoError(err)
	suite.Equal(owner.ID, sub.ID)

	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: "org_without_delegation_" + suffix,
		Metadata: types.SessionMetadata{OrgWorkerID: "chief-of-staff"},
	})
	suite.Require().NoError(err)
	suite.Equal(owner.ID, sub.ID)

	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgID,
		Metadata: types.SessionMetadata{SpecTaskID: "spt_1", CredentialOwnerID: delegated.OwnerID},
	})
	suite.Require().NoError(err)
	suite.Equal(delegated.ID, sub.ID)

	// A task stranded on someone who no longer pays for the org's agents runs
	// on the org's current delegate, never on the named owner's quota…
	undelegated := create("usr_undelegated_" + suffix)
	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgID,
		Metadata: types.SessionMetadata{SpecTaskID: "spt_1", CredentialOwnerID: undelegated.OwnerID},
	})
	suite.Require().NoError(err)
	suite.Equal(delegated.ID, sub.ID)
	sub, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: orgID,
		Metadata: types.SessionMetadata{SpecTaskID: "spt_1", CredentialOwnerID: "dev-user"},
	})
	suite.Require().NoError(err)
	suite.Equal(delegated.ID, sub.ID)
	// …and fails closed when the org has no delegate.
	_, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: owner.OwnerID, OrganizationID: "org_without_delegation_" + suffix,
		Metadata: types.SessionMetadata{SpecTaskID: "spt_1", CredentialOwnerID: undelegated.OwnerID},
	})
	suite.True(errors.Is(err, ErrNotFound))
	// A person's own task never switches to someone else's subscription.
	_, err = suite.db.GetSessionClaudeSubscription(suite.ctx, &types.Session{
		Owner: "usr_without_subscription_" + suffix, OrganizationID: orgID,
		Metadata: types.SessionMetadata{SpecTaskID: "spt_1", CredentialOwnerID: "usr_without_subscription_" + suffix},
	})
	suite.True(errors.Is(err, ErrNotFound))

	create("usr_other_"+suffix, orgID)
	_, err = suite.db.GetDelegatedClaudeSubscriptionForOrg(suite.ctx, orgID)
	suite.ErrorContains(err, "multiple Claude subscriptions")
	_, err = suite.db.GetDelegatedClaudeSubscriptionForOrg(suite.ctx, "org_missing_"+suffix)
	suite.True(errors.Is(err, ErrNotFound))
}

func (suite *PostgresStoreTestSuite) TestUpdateClaudeSubscriptionDelegationReplaceExisting() {
	ctx := context.Background()
	org := suite.createDelegationTestOrg()
	other := suite.createDelegationTestOrg()
	holder := suite.createDelegationTestSubscription("holder-"+system.GenerateUUID(), org.ID, other.ID)
	taker := suite.createDelegationTestSubscription("taker-" + system.GenerateUUID())

	_, err := suite.db.UpdateClaudeSubscriptionDelegation(ctx, taker.ID, []string{org.ID}, false)
	var conflict *ClaudeSubscriptionDelegationConflictError
	suite.Require().ErrorAs(err, &conflict)
	suite.Equal(holder.OwnerID, conflict.OwnerID)

	updated, err := suite.db.UpdateClaudeSubscriptionDelegation(ctx, taker.ID, []string{org.ID}, true)
	suite.Require().NoError(err)
	suite.Equal([]string{org.ID}, []string(updated.DelegatedOrgIDs))

	// The previous holder keeps its other delegations; only this org moved.
	previous, err := suite.db.GetClaudeSubscription(ctx, holder.ID)
	suite.Require().NoError(err)
	suite.Equal([]string{other.ID}, []string(previous.DelegatedOrgIDs))

	delegated, err := suite.db.GetDelegatedClaudeSubscriptionForOrg(ctx, org.ID)
	suite.Require().NoError(err)
	suite.Equal(taker.ID, delegated.ID)
}

func (suite *PostgresStoreTestSuite) createDelegationTestOrg() *types.Organization {
	suffix := system.GenerateUUID()
	org, err := suite.db.CreateOrganization(suite.ctx, &types.Organization{
		ID: system.GenerateOrganizationID(), Name: "delegation-" + suffix, Owner: "usr_owner_" + suffix,
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _ = suite.db.DeleteOrganization(context.Background(), org.ID) })
	return org
}

func (suite *PostgresStoreTestSuite) createDelegationTestSubscription(owner string, orgIDs ...string) *types.ClaudeSubscription {
	sub, err := suite.db.CreateClaudeSubscription(suite.ctx, &types.ClaudeSubscription{
		OwnerID: owner, OwnerType: types.OwnerTypeUser, Status: "active",
		EncryptedCredentials: "encrypted", CreatedBy: owner, DelegatedOrgIDs: orgIDs,
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _ = suite.db.DeleteClaudeSubscription(context.Background(), sub.ID) })
	return sub
}

// Tasks snapshot the org delegate as their credential owner. When the
// delegation moves, tasks stranded on the previous delegate must follow it —
// whether the move was a replace or a revoke followed by a new delegation —
// while a person's own tasks keep their own subscription.
func (suite *PostgresStoreTestSuite) TestDelegationAdoptsStrandedTasksAndSessions() {
	ctx := context.Background()
	org := suite.createDelegationTestOrg()
	suffix := system.GenerateUUID()
	priya, kai, luke, kaiNew := "usr_priya_"+suffix, "usr_kai_"+suffix, "usr_luke_"+suffix, "usr_kai2_"+suffix
	project, err := suite.db.CreateProject(ctx, &types.Project{
		ID: "project-" + suffix, Name: "delegation adoption " + suffix, UserID: kai, OrganizationID: org.ID,
	})
	suite.Require().NoError(err)
	suite.T().Cleanup(func() { _ = suite.db.DeleteProject(context.Background(), project.ID) })

	newTask := func(createdBy, credentialOwner string) string {
		task := &types.SpecTask{
			ID: "task-" + system.GenerateUUID(), ProjectID: project.ID, OrganizationID: org.ID,
			Name: "adoption", Type: "feature", Priority: types.SpecTaskPriorityMedium, Status: types.TaskStatusBacklog,
			CreatedBy: createdBy, CredentialOwnerID: credentialOwner, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}
		suite.Require().NoError(suite.db.CreateSpecTask(ctx, task))
		return task.ID
	}
	newSession := func(owner, credentialOwner string) string {
		session, err := suite.db.CreateSession(ctx, types.Session{
			ID: system.GenerateSessionID(), Owner: owner, OrganizationID: org.ID, Created: time.Now(), Updated: time.Now(),
			Metadata: types.SessionMetadata{CredentialOwnerID: credentialOwner},
		})
		suite.Require().NoError(err)
		suite.T().Cleanup(func() { _, _ = suite.db.DeleteSession(context.Background(), session.ID) })
		return session.ID
	}
	taskCredential := func(id string) string {
		task, err := suite.db.GetSpecTask(ctx, id)
		suite.Require().NoError(err)
		return task.CredentialOwnerID
	}
	sessionCredential := func(id string) string {
		session, err := suite.db.GetSession(ctx, id)
		suite.Require().NoError(err)
		return session.Metadata.CredentialOwnerID
	}

	suite.createDelegationTestSubscription(priya, org.ID)
	taker := suite.createDelegationTestSubscription(luke)
	kaisTask := newTask(kai, priya)       // pinned to the delegate: stranded once it moves
	priyasTask := newTask(priya, priya)   // her own task: keeps her subscription
	unpinnedTask := newTask(kai, "")      // follows the org delegate already
	kaisSession := newSession(kai, priya) // mirrors kaisTask
	priyasSession := newSession(priya, priya)

	_, err = suite.db.UpdateClaudeSubscriptionDelegation(ctx, taker.ID, []string{org.ID}, true)
	suite.Require().NoError(err)

	suite.Equal(luke, taskCredential(kaisTask))
	suite.Equal(priya, taskCredential(priyasTask))
	suite.Equal("", taskCredential(unpinnedTask))
	suite.Equal(luke, sessionCredential(kaisSession))
	suite.Equal(priya, sessionCredential(priyasSession))

	// Revocation alone leaves tasks failing closed on the revoked delegate…
	revokedTask := newTask(kai, luke)
	_, err = suite.db.UpdateClaudeSubscriptionDelegation(ctx, taker.ID, []string{}, false)
	suite.Require().NoError(err)
	suite.Equal(luke, taskCredential(revokedTask))

	// …until someone delegates to the org again, which adopts them.
	again := suite.createDelegationTestSubscription(kaiNew)
	_, err = suite.db.UpdateClaudeSubscriptionDelegation(ctx, again.ID, []string{org.ID}, false)
	suite.Require().NoError(err)
	suite.Equal(kaiNew, taskCredential(revokedTask))
	suite.Equal(kaiNew, taskCredential(kaisTask))
	suite.Equal(priya, taskCredential(priyasTask))

}
