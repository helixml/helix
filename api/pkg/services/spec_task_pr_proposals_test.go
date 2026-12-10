package services

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	giteagit "code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/git/gitcmd"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

// proposalStore is an in-memory slice of store.Store covering what the
// proposal flow touches; any other method panics via the nil embedded store.
type proposalStore struct {
	store.Store
	mu          sync.Mutex
	tasks       map[string]*types.SpecTask
	repos       map[string]*types.GitRepository
	project     *types.Project
	proposals   map[string]*types.SpecTaskPRProposal
	dismissed   []string
	taskUpdates int
	// failUpdates makes UpdateSpecTaskPRProposal fail for these proposal ids.
	failUpdates map[string]bool
	// onOwnerList, if set, runs after an owner-scoped proposal list (the one
	// propose decides from) has taken its snapshot, outside the store lock.
	onOwnerList func()
}

func clone[T any](v *T) *T { c := *v; return &c }

func (s *proposalStore) GetProject(_ context.Context, _ string) (*types.Project, error) {
	return clone(s.project), nil
}
func (s *proposalStore) GetSpecTask(_ context.Context, id string) (*types.SpecTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	c := clone(t)
	c.RepoPullRequests = append([]types.RepoPR(nil), t.RepoPullRequests...)
	return c, nil
}
func (s *proposalStore) UpdateSpecTask(_ context.Context, t *types.SpecTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[t.ID] = clone(t)
	s.taskUpdates++
	return nil
}
func (s *proposalStore) ListSpecTasks(_ context.Context, f *types.SpecTaskFilters) ([]*types.SpecTask, error) {
	var out []*types.SpecTask
	for _, t := range s.tasks {
		if f.BranchName == "" || t.BranchName == f.BranchName {
			out = append(out, clone(t))
		}
	}
	return out, nil
}
func (s *proposalStore) ListGitRepositories(_ context.Context, _ *types.ListGitRepositoriesRequest) ([]*types.GitRepository, error) {
	var out []*types.GitRepository
	for _, r := range s.repos {
		out = append(out, clone(r))
	}
	return out, nil
}
func (s *proposalStore) GetGitRepository(_ context.Context, id string) (*types.GitRepository, error) {
	return clone(s.repos[id]), nil
}
func (s *proposalStore) GetUser(_ context.Context, q *store.GetUserQuery) (*types.User, error) {
	return &types.User{ID: q.ID, Email: q.ID + "@example.com"}, nil
}
func (s *proposalStore) DismissAttentionEventByKey(_ context.Context, key string) error {
	s.dismissed = append(s.dismissed, key)
	return nil
}
func (s *proposalStore) CreateSpecTaskPRProposal(_ context.Context, p *types.SpecTaskPRProposal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.proposals[p.ID] = clone(p)
	return nil
}
func (s *proposalStore) GetSpecTaskPRProposal(_ context.Context, id string) (*types.SpecTaskPRProposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.proposals[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return clone(p), nil
}
func (s *proposalStore) ListSpecTaskPRProposals(_ context.Context, f *types.SpecTaskPRProposalFilter) ([]*types.SpecTaskPRProposal, error) {
	if s.onOwnerList != nil && (f.SpecTaskID != "" || f.OrgBotID != "") && f.HeadBranch != "" {
		defer s.onOwnerList() // after the snapshot is taken and the lock released
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*types.SpecTaskPRProposal
	for _, p := range s.proposals {
		if (f.SpecTaskID != "" && p.SpecTaskID != f.SpecTaskID) ||
			(f.OrgBotID != "" && (p.OrgBotID != f.OrgBotID || p.OrganizationID != f.OrganizationID)) ||
			(f.RepositoryID != "" && p.RepositoryID != f.RepositoryID) ||
			(f.HeadBranch != "" && p.HeadBranch != f.HeadBranch) {
			continue
		}
		if len(f.Statuses) > 0 {
			match := false
			for _, st := range f.Statuses {
				match = match || st == p.Status
			}
			if !match {
				continue
			}
		}
		out = append(out, clone(p))
	}
	return out, nil
}
func (s *proposalStore) UpdateSpecTaskPRProposal(_ context.Context, p *types.SpecTaskPRProposal, from ...types.SpecTaskPRProposalStatus) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failUpdates[p.ID] {
		return false, errors.New("database unavailable")
	}
	cur, ok := s.proposals[p.ID]
	if !ok {
		return false, nil
	}
	if len(from) > 0 {
		match := false
		for _, st := range from {
			match = match || st == cur.Status
		}
		if !match {
			return false, nil
		}
	}
	s.proposals[p.ID] = clone(p)
	return true, nil
}

type prUpdate struct {
	number            int
	title, body, user string
}

// fakeProvider stands in for the external git provider behind GitRepositoryService.
type fakeProvider struct {
	pushed    []string
	created   []string
	createErr error
	updated   []prUpdate
	updateErr error
	oauthErr  error
	nextPR    int
	// onCreate, if set, runs inside CreatePullRequest (e.g. to pause it).
	onCreate func()
	// onLockAttempt, if set, runs before waiting for the task lock.
	onLockAttempt func(string)
	locks         sync.Map // key -> *sync.Mutex, like GitRepositoryService
	// states overrides a PR's state by id; unset PRs are open.
	states map[string]types.PullRequestState
}

func (f *fakeProvider) WithRepoLock(key string, fn func() error) error {
	if f.onLockAttempt != nil {
		f.onLockAttempt(key)
	}
	m, _ := f.locks.LoadOrStore(key, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	return fn()
}
func (f *fakeProvider) PushBranchToRemote(_ context.Context, _ string, branch string, _ bool, _ ...string) error {
	f.pushed = append(f.pushed, branch)
	return nil
}
func (f *fakeProvider) ListPullRequests(context.Context, string) ([]*types.PullRequest, error) {
	return nil, nil
}
func (f *fakeProvider) GetPullRequest(_ context.Context, _ string, id string) (*types.PullRequest, error) {
	n, _ := strconv.Atoi(id)
	state := types.PullRequestStateOpen
	if st, ok := f.states[id]; ok {
		state = st
	}
	return &types.PullRequest{ID: id, Number: n, URL: "https://github.example/pull/" + id, State: state}, nil
}
func (f *fakeProvider) CreatePullRequest(_ context.Context, _ string, title, _, head, _ string, _ string) (string, error) {
	if f.onCreate != nil {
		f.onCreate()
	}
	if f.createErr != nil {
		return "", f.createErr
	}
	f.nextPR++
	f.created = append(f.created, head+":"+title)
	return strconv.Itoa(f.nextPR), nil
}
func (f *fakeProvider) UpdatePullRequest(_ context.Context, _ string, prNumber int, title, description, userID string) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updated = append(f.updated, prUpdate{number: prNumber, title: title, body: description, user: userID})
	return nil
}
func (f *fakeProvider) ValidateUserOAuth(context.Context, *types.GitRepository, string) error {
	return f.oauthErr
}

type PRProposalSuite struct {
	suite.Suite
	ctx         context.Context
	store       *proposalStore
	provider    *fakeProvider
	svc         *PRProposalService
	messages    []string
	provenances []types.TurnProvenance
	repoPath    string
	base        string
	user        *types.User
	// projectMembers maps a project to the users who may approve in it.
	projectMembers map[string][]string
}

func TestPRProposalSuite(t *testing.T) { suite.Run(t, new(PRProposalSuite)) }

func (s *PRProposalSuite) SetupTest() {
	s.ctx = context.Background()
	t := s.T()
	s.repoPath = filepath.Join(t.TempDir(), "repo")
	require.NoError(t, giteagit.InitRepository(s.ctx, s.repoPath, false, "sha1"))
	commit(t, s.ctx, s.repoPath, "README.md", "# initial", "initial")
	base, _, err := gitcmd.NewCommand().AddArguments("rev-parse", "--abbrev-ref", "HEAD").
		RunStdString(s.ctx, &gitcmd.RunOpts{Dir: s.repoPath})
	require.NoError(t, err)
	s.base = trimNewline(base)
	s.git("checkout", "-b", "feature/000001-task")
	commit(t, s.ctx, s.repoPath, "work.md", "task work", "task work")
	s.git("checkout", s.base)

	s.store = &proposalStore{
		tasks: map[string]*types.SpecTask{
			"spt_1": {ID: "spt_1", ProjectID: "prj_1", Name: "Task one", BranchName: "feature/000001-task", Status: types.TaskStatusImplementation},
			"spt_2": {ID: "spt_2", ProjectID: "prj_1", Name: "Task two", BranchName: "feature/000002-other", Status: types.TaskStatusImplementation},
		},
		repos: map[string]*types.GitRepository{
			"repo_ext": {ID: "repo_ext", Name: "app", LocalPath: s.repoPath, ExternalURL: "https://github.com/acme/app", IsExternal: true, DefaultBranch: s.base},
			"repo_int": {ID: "repo_int", Name: "playbook", LocalPath: s.repoPath, DefaultBranch: s.base},
		},
		project:   &types.Project{ID: "prj_1", DefaultRepoID: "repo_ext"},
		proposals: map[string]*types.SpecTaskPRProposal{},
	}
	s.provider = &fakeProvider{}
	s.messages = nil
	s.provenances = nil
	s.svc = NewPRProposalService(s.store, s.provider, nil, "http://helix.test")
	s.svc.SetMessageEnqueuer(func(_ context.Context, _ *types.SpecTask, msg string, _ string, provenance types.TurnProvenance) error {
		s.messages = append(s.messages, msg)
		s.provenances = append(s.provenances, provenance)
		return nil
	})
	s.user = &types.User{ID: "usr_reviewer", Email: "reviewer@example.com", TokenType: types.TokenTypeOIDC}
	s.projectMembers = map[string][]string{"prj_1": {"usr_owner", "usr_reviewer"}}
	s.svc.SetApproverAuthorizer(func(_ context.Context, user *types.User, projectID string) error {
		for _, id := range s.projectMembers[projectID] {
			if id == user.ID {
				return nil
			}
		}
		return errors.New("no access to project")
	})
}

func (s *PRProposalSuite) git(args ...string) {
	_, _, err := gitcmd.NewCommand().AddArguments(gitcmd.ToTrustedCmdArgs(args)...).
		RunStdString(s.ctx, &gitcmd.RunOpts{Dir: s.repoPath})
	s.Require().NoError(err)
}

func (s *PRProposalSuite) task(id string) *types.SpecTask {
	t, err := s.store.GetSpecTask(s.ctx, id)
	s.Require().NoError(err)
	return t
}

func (s *PRProposalSuite) propose(in ProposePRInput) (*types.SpecTaskPRProposal, error) {
	if in.Reason == "" {
		in.Reason = "ready for review"
	}
	return s.svc.Propose(s.ctx, s.task("spt_1"), in)
}

func (s *PRProposalSuite) TestFirstPROnTaskBranchOpensOnApproval() {
	p, err := s.propose(ProposePRInput{Title: "Add work"})
	s.Require().NoError(err)
	s.Equal("feature/000001-task", p.HeadBranch, "head defaults to the task branch")
	s.Equal(s.base, p.BaseBranch, "base defaults to the task target branch")
	s.Equal(types.PRProposalStatusPending, p.Status)
	s.Empty(s.provider.pushed, "nothing reaches the provider before approval")

	decided, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, decided.Status)
	s.Equal(1, decided.PRNumber)
	s.Equal([]string{"feature/000001-task"}, s.provider.pushed)

	task := s.task("spt_1")
	s.Equal(types.TaskStatusPullRequest, task.Status)
	s.Require().Len(task.RepoPullRequests, 1)
	s.Equal(p.ID, task.RepoPullRequests[0].ProposalID)
	s.Equal("feature/000001-task", task.RepoPullRequests[0].HeadBranch)
	s.Equal("usr_reviewer", task.ImplementationApprovedBy)

	s.Require().Len(s.messages, 1)
	s.Contains(s.messages[0], "Pull request #1 is open")
	s.Contains(s.messages[0], "https://github.example/pull/1")
	s.Len(s.store.dismissed, 1, "the approval request leaves Needs Attention once decided")
}

func (s *PRProposalSuite) TestNewBranchNeedsApprovalBeforePushAndOpensOnPush() {
	allowed, err := s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_ext")
	s.Require().NoError(err)
	s.Empty(allowed)

	p, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-part-2", Title: "Part 2"})
	s.Require().NoError(err)
	allowed, _ = s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_ext")
	s.Empty(allowed, "a pending proposal grants no push rights")

	decided, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusApproved, decided.Status, "no commits yet, so the PR waits for the push")
	s.Empty(s.provider.created)
	s.Require().Len(s.messages, 1)
	s.Contains(s.messages[0], "git push origin feature/000001-part-2")

	allowed, _ = s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_ext")
	s.Equal([]string{"feature/000001-part-2"}, allowed)
	allowed, _ = s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_int")
	s.Empty(allowed, "grants are per repository")

	// The agent pushes the approved branch.
	s.git("checkout", "-b", "feature/000001-part-2")
	commit(s.T(), s.ctx, s.repoPath, "part2.md", "second slice", "part 2")
	s.git("checkout", s.base)
	s.svc.OnBranchPushed(s.ctx, "repo_ext", "feature/000001-part-2")

	got, _ := s.store.GetSpecTaskPRProposal(s.ctx, p.ID)
	s.Equal(types.PRProposalStatusOpened, got.Status)
	s.Equal([]string{"feature/000001-part-2:Part 2"}, s.provider.created)
	s.Require().Len(s.messages, 2)
	s.Contains(s.messages[1], "Pull request #1 is open")
}

func (s *PRProposalSuite) TestSeveralPRsPerTask() {
	first, err := s.propose(ProposePRInput{Title: "Slice 1"})
	s.Require().NoError(err)
	_, err = s.svc.Decide(s.ctx, s.user, first.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)

	again, err := s.propose(ProposePRInput{Title: "Again"})
	s.Require().NoError(err)
	s.Equal(first.ID, again.UpdatesProposalID, "re-proposing the open PR's branch proposes an update, not a second PR")

	s.git("checkout", "-b", "feature/000001-slice-2", "feature/000001-task")
	commit(s.T(), s.ctx, s.repoPath, "slice2.md", "slice 2", "slice 2")
	s.git("checkout", s.base)
	// Branch exists but was never granted: proposing it must still be possible
	// only if it is the agent's own... it is not, so it is rejected.
	_, err = s.propose(ProposePRInput{HeadBranch: "feature/000001-slice-2", Title: "Slice 2"})
	s.ErrorIs(err, ErrPRProposalConflict, "an existing branch the task was never granted cannot be claimed")

	second, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-slice-3", Title: "Slice 3"})
	s.Require().NoError(err)
	_, err = s.svc.Decide(s.ctx, s.user, second.ID, &types.PRProposalDecisionRequest{
		Decision: types.PRProposalDecisionApprove, HeadBranch: "feature/000001-renamed",
	})
	s.Require().NoError(err)
	s.Contains(s.messages[len(s.messages)-1], "`feature/000001-slice-3` → `feature/000001-renamed`", "the agent is told to push to the name the user approved")

	s.git("branch", "feature/000001-renamed", "feature/000001-slice-2")
	s.svc.OnBranchPushed(s.ctx, "repo_ext", "feature/000001-renamed")

	task := s.task("spt_1")
	s.Len(task.RepoPullRequests, 2)
	s.Equal(types.TaskStatusPullRequest, task.Status)
}

func (s *PRProposalSuite) TestRejectWithdrawsPushRights() {
	p, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-extra"})
	s.Require().NoError(err)
	_, err = s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	allowed, _ := s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_ext")
	s.Equal([]string{"feature/000001-extra"}, allowed)

	rejected, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionReject, Comment: "not needed"})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusRejected, rejected.Status)
	allowed, _ = s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_ext")
	s.Empty(allowed)
	s.Contains(s.messages[len(s.messages)-1], "**Reviewer note:** not needed")

	_, err = s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.ErrorIs(err, ErrPRProposalConflict, "a rejected proposal cannot be approved later")
}

func (s *PRProposalSuite) TestProviderFailureIsRetryable() {
	p, err := s.propose(ProposePRInput{})
	s.Require().NoError(err)
	s.provider.createErr = errors.New("422 validation failed")
	failed, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusFailed, failed.Status)
	s.Contains(failed.Error, "422 validation failed")
	s.Contains(s.messages[0], "could not be opened")
	outstanding, _ := s.svc.HasOutstanding(s.ctx, "spt_1")
	s.True(outstanding, "a failed proposal keeps the task open")

	s.provider.createErr = nil
	opened, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, opened.Status)
	outstanding, _ = s.svc.HasOutstanding(s.ctx, "spt_1")
	s.False(outstanding)
}

// Helix-hosted repositories have pull requests too (served by Helix's
// GitHub-compatible API), so they are proposable like external ones.
func (s *PRProposalSuite) TestInternalRepoIsProposable() {
	p, err := s.propose(ProposePRInput{RepositoryID: "playbook"})
	s.Require().NoError(err)
	s.Equal("repo_int", p.RepositoryID)
	s.Equal(types.PRProposalStatusPending, p.Status)

	opened, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, opened.Status)
	s.Empty(s.provider.pushed, "a Helix-hosted branch is already where the PR reads it; nothing is pushed")
	s.Len(s.provider.created, 1)
}

func (s *PRProposalSuite) TestMissingOAuthGrantsNothing() {
	p, err := s.propose(ProposePRInput{})
	s.Require().NoError(err)
	s.provider.oauthErr = &OAuthRequiredError{ProviderType: "github"}
	_, err = s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	var oauthErr *OAuthRequiredError
	s.ErrorAs(err, &oauthErr)
	got, _ := s.store.GetSpecTaskPRProposal(s.ctx, p.ID)
	s.Equal(types.PRProposalStatusPending, got.Status)
}

func (s *PRProposalSuite) TestValidation() {
	cases := []struct {
		name string
		in   ProposePRInput
		want error
	}{
		{"unknown repo", ProposePRInput{RepositoryID: "nope"}, ErrPRProposalInvalid},
		{"invalid branch name", ProposePRInput{HeadBranch: "bad..name"}, ErrPRProposalInvalid},
		{"head equals base", ProposePRInput{HeadBranch: "x", BaseBranch: "x"}, ErrPRProposalInvalid},
		{"cannot propose from helix-specs", ProposePRInput{HeadBranch: SpecsBranchName}, ErrPRProposalInvalid},
		{"cannot propose from the default branch", ProposePRInput{HeadBranch: "", BaseBranch: "feature/000001-task"}, ErrPRProposalInvalid},
		{"missing base", ProposePRInput{BaseBranch: "does-not-exist"}, ErrPRProposalInvalid},
		{"another task's branch", ProposePRInput{HeadBranch: "feature/000002-other"}, ErrPRProposalConflict},
		{"reason required", ProposePRInput{Reason: " "}, ErrPRProposalInvalid},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			in := tc.in
			if tc.name == "cannot propose from the default branch" {
				in.HeadBranch = s.base
			}
			if in.Reason == "" {
				in.Reason = "why"
			}
			_, err := s.svc.Propose(s.ctx, s.task("spt_1"), in)
			s.ErrorIs(err, tc.want)
		})
	}

	backlog := s.task("spt_1")
	backlog.Status = types.TaskStatusBacklog
	_, err := s.svc.Propose(s.ctx, backlog, ProposePRInput{Reason: "why"})
	s.ErrorIs(err, ErrPRProposalInvalid, "no PRs before implementation starts")
}

func (s *PRProposalSuite) TestBranchClaimedByAnotherTasksProposal() {
	other := s.task("spt_2")
	_, err := s.svc.Propose(s.ctx, other, ProposePRInput{HeadBranch: "feature/shared", Reason: "mine"})
	s.Require().NoError(err)
	_, err = s.propose(ProposePRInput{HeadBranch: "feature/shared"})
	s.ErrorIs(err, ErrPRProposalConflict)
}

func (s *PRProposalSuite) TestReproposingPendingUpdatesInPlace() {
	first, err := s.propose(ProposePRInput{Title: "v1"})
	s.Require().NoError(err)
	second, err := s.propose(ProposePRInput{Title: "v2"})
	s.Require().NoError(err)
	s.Equal(first.ID, second.ID)
	s.Equal("v2", second.Title)
	s.Len(s.store.proposals, 1)
}

func (s *PRProposalSuite) TestCompletedTaskReopensForFollowUpPR() {
	t := s.task("spt_1")
	t.Status = types.TaskStatusDone
	t.RepoPullRequests = []types.RepoPR{{RepositoryID: "repo_ext", PRID: "7", PRNumber: 7, PRState: "merged", HeadBranch: "feature/000001-task"}}
	s.Require().NoError(s.store.UpdateSpecTask(s.ctx, t))

	p, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-follow-up", Title: "Follow-up"})
	s.Require().NoError(err)
	_, err = s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.git("branch", "feature/000001-follow-up", "feature/000001-task")
	s.svc.OnBranchPushed(s.ctx, "repo_ext", "feature/000001-follow-up")

	t = s.task("spt_1")
	s.Equal(types.TaskStatusPullRequest, t.Status, "a new PR reopens a completed task")
	s.Nil(t.CompletedAt)
	s.Len(t.RepoPullRequests, 2, "earlier PRs are kept")
}

func (s *PRProposalSuite) TestConcurrentDecisionsOnlyOneWins() {
	p, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-race"})
	s.Require().NoError(err)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, d := range []string{types.PRProposalDecisionApprove, types.PRProposalDecisionReject} {
		wg.Add(1)
		go func(decision string) {
			defer wg.Done()
			_, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: decision})
			results <- err
		}(d)
	}
	wg.Wait()
	close(results)
	var failures int
	for err := range results {
		if err != nil {
			s.ErrorIs(err, ErrPRProposalConflict)
			failures++
		}
	}
	// Approve-then-reject is a legitimate sequence (revoking an approval), so
	// either both succeed in order or one loses the compare-and-set.
	got, _ := s.store.GetSpecTaskPRProposal(s.ctx, p.ID)
	s.Contains([]types.SpecTaskPRProposalStatus{types.PRProposalStatusApproved, types.PRProposalStatusRejected}, got.Status)
	s.LessOrEqual(failures, 1)
}

func (s *PRProposalSuite) enableAutoApprove(by string) {
	t := s.task("spt_1")
	t.AutoApprovePullRequests = true
	t.AutoApprovePullRequestsBy = by
	s.Require().NoError(s.store.UpdateSpecTask(s.ctx, t))
}

func (s *PRProposalSuite) TestAutoApproveOpensWithoutAsking() {
	s.enableAutoApprove("usr_owner")
	p, err := s.propose(ProposePRInput{Title: "Slice 1"})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, p.Status, "the PR opens straight away")
	s.True(p.AutoApproved)
	s.Equal("usr_owner", p.DecidedBy, "approved as the user who enabled auto-approval")
	s.Empty(s.messages, "the agent learns the outcome from the tool result, not a queued message")
	s.Empty(s.store.dismissed, "no approval request was raised, so none is dismissed")
	s.Equal(types.TaskStatusPullRequest, s.task("spt_1").Status)
}

func (s *PRProposalSuite) TestAutoApprovedNewBranchStillNeedsCommits() {
	s.enableAutoApprove("usr_owner")
	p, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-auto", Title: "Auto"})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusApproved, p.Status)
	allowed, _ := s.svc.AllowedPushBranches(s.ctx, "spt_1", "repo_ext")
	s.Equal([]string{"feature/000001-auto"}, allowed, "auto-approval grants push rights to exactly that branch")

	s.git("branch", "feature/000001-auto", "feature/000001-task")
	s.svc.OnBranchPushed(s.ctx, "repo_ext", "feature/000001-auto")
	got, _ := s.store.GetSpecTaskPRProposal(s.ctx, p.ID)
	s.Equal(types.PRProposalStatusOpened, got.Status)
	s.Require().Len(s.messages, 1)
	s.Contains(s.messages[0], "auto-approved")
}

func (s *PRProposalSuite) TestAutoApproveStillEnforcesBranchRules() {
	s.enableAutoApprove("usr_owner")
	_, err := s.propose(ProposePRInput{HeadBranch: "feature/000002-other"})
	s.ErrorIs(err, ErrPRProposalConflict, "auto-approval cannot claim another task's branch")
}

func (s *PRProposalSuite) TestAutoApproveWithoutConnectionWaitsForHuman() {
	s.enableAutoApprove("usr_owner")
	s.provider.oauthErr = &OAuthRequiredError{ProviderType: "github"}
	p, err := s.propose(ProposePRInput{})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusPending, p.Status)
	s.False(p.AutoApproved)
	s.Empty(s.provider.pushed)
}

// The approver is stored when auto-approval is enabled; losing project access
// afterwards must stop proposals being approved in their name.
func (s *PRProposalSuite) TestAutoApproveRechecksApproverProjectAccess() {
	s.enableAutoApprove("usr_former")
	p, err := s.propose(ProposePRInput{})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusPending, p.Status, "a stranger to the project cannot auto-approve")
	s.False(p.AutoApproved)
	s.Empty(s.provider.pushed)
}

func (s *PRProposalSuite) TestAutoApproveWithoutAuthorizerWaitsForHuman() {
	s.enableAutoApprove("usr_owner")
	s.svc.SetApproverAuthorizer(nil)
	p, err := s.propose(ProposePRInput{})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusPending, p.Status)
	s.False(p.AutoApproved)
}

func (s *PRProposalSuite) TestApprovingWithAutoApproveFutureEnablesIt() {
	first, err := s.propose(ProposePRInput{Title: "Slice 1"})
	s.Require().NoError(err)
	_, err = s.svc.Decide(s.ctx, s.user, first.ID, &types.PRProposalDecisionRequest{
		Decision: types.PRProposalDecisionApprove, AutoApproveFuture: true,
	})
	s.Require().NoError(err)
	task := s.task("spt_1")
	s.True(task.AutoApprovePullRequests)
	s.Equal("usr_reviewer", task.AutoApprovePullRequestsBy)

	next, err := s.propose(ProposePRInput{HeadBranch: "feature/000001-next", Title: "Next"})
	s.Require().NoError(err)
	s.True(next.AutoApproved)
	s.Equal(types.PRProposalStatusApproved, next.Status)
	s.Equal("usr_reviewer", next.DecidedBy)
}

func (s *PRProposalSuite) TestRejectingIgnoresAutoApproveFuture() {
	p, err := s.propose(ProposePRInput{})
	s.Require().NoError(err)
	_, err = s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{
		Decision: types.PRProposalDecisionReject, AutoApproveFuture: true,
	})
	s.Require().NoError(err)
	s.False(s.task("spt_1").AutoApprovePullRequests)
}

// A reject that arrives while the pull request is being opened must not leave
// it open upstream with the proposal rejected and the task not tracking it.
func (s *PRProposalSuite) TestRejectDuringOpenWaitsAndIsRefused() {
	p, err := s.propose(ProposePRInput{Title: "Slice 1"})
	s.Require().NoError(err)

	creating, release := make(chan struct{}), make(chan struct{})
	s.provider.onCreate = func() {
		close(creating)
		<-release
	}
	approved := make(chan error, 1)
	go func() {
		_, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
		approved <- err
	}()
	<-creating // the PR is being created upstream

	rejected := make(chan error, 1)
	go func() {
		_, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionReject})
		rejected <- err
	}()
	select {
	case err := <-rejected:
		s.FailNow("reject did not wait for the open to finish", "err=%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	s.Require().NoError(<-approved)
	s.ErrorIs(<-rejected, ErrPRProposalConflict)
	got, _ := s.store.GetSpecTaskPRProposal(s.ctx, p.ID)
	s.Equal(types.PRProposalStatusOpened, got.Status)
	s.Require().Len(s.task("spt_1").RepoPullRequests, 1, "the opened PR is tracked on the task")
}

// openFirstPR opens a PR from the task branch and returns its proposal.
func (s *PRProposalSuite) openFirstPR() *types.SpecTaskPRProposal {
	p, err := s.propose(ProposePRInput{Title: "Old title", Body: "Old body"})
	s.Require().NoError(err)
	opened, err := s.svc.Decide(s.ctx, s.user, p.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Require().Equal(types.PRProposalStatusOpened, opened.Status)
	s.messages = nil
	return opened
}

func (s *PRProposalSuite) TestUpdatingOpenPRDescriptionNeedsApproval() {
	opened := s.openFirstPR()

	update, err := s.propose(ProposePRInput{Title: "New title", Body: "New body", Reason: "the design changed"})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusPending, update.Status)
	s.Equal(opened.ID, update.UpdatesProposalID)
	s.Equal(opened.PRNumber, update.PRNumber)
	s.Equal(opened.PRURL, update.PRURL)
	s.Empty(s.provider.updated, "the open PR is not touched before the user approves")

	refined, err := s.propose(ProposePRInput{Title: "Newer title", Body: "Newer body", Reason: "fixed a typo"})
	s.Require().NoError(err)
	s.Equal(update.ID, refined.ID, "a pending update is refined in place")

	decided, err := s.svc.Decide(s.ctx, s.user, update.ID, &types.PRProposalDecisionRequest{
		Decision:   types.PRProposalDecisionApprove,
		HeadBranch: "feature/elsewhere",
	})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, decided.Status)
	s.Equal("feature/000001-task", decided.HeadBranch, "an update keeps the open PR's branch")
	s.Require().Len(s.provider.updated, 1)
	s.Equal(opened.PRNumber, s.provider.updated[0].number)
	s.Equal("Newer title", s.provider.updated[0].title)
	s.Contains(s.provider.updated[0].body, "Newer body")
	s.Equal("usr_reviewer", s.provider.updated[0].user, "the edit uses the approver's credentials")
	s.Len(s.provider.created, 1, "no second pull request is opened")

	original, err := s.store.GetSpecTaskPRProposal(s.ctx, opened.ID)
	s.Require().NoError(err)
	s.Equal("Newer title", original.Title, "the opening proposal records the PR's current title")
	s.Equal("Newer body", original.Body)
	s.Len(s.task("spt_1").RepoPullRequests, 1)

	s.Require().Len(s.messages, 1)
	s.Contains(s.messages[0], "Pull request description updated")

	_, err = s.propose(ProposePRInput{Title: "Third title"})
	s.Require().NoError(err, "an applied update does not block the next one")
}

func (s *PRProposalSuite) TestRejectedUpdateLeavesOpenPRAlone() {
	opened := s.openFirstPR()
	update, err := s.propose(ProposePRInput{Title: "New title"})
	s.Require().NoError(err)

	_, err = s.svc.Decide(s.ctx, s.user, update.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionReject, Comment: "keep it"})
	s.Require().NoError(err)
	s.Empty(s.provider.updated)
	original, _ := s.store.GetSpecTaskPRProposal(s.ctx, opened.ID)
	s.Equal("Old title", original.Title)
	s.Equal(types.PRProposalStatusOpened, original.Status)
	s.Require().Len(s.messages, 1)
	s.Contains(s.messages[0], "Pull request update rejected")
	s.NotContains(s.messages[0], "Do not push", "rejecting a description change does not withdraw the branch")
}

func (s *PRProposalSuite) TestFailedUpdateIsRetryable() {
	s.openFirstPR()
	s.provider.updateErr = errors.New("provider down")
	update, err := s.propose(ProposePRInput{Title: "New title"})
	s.Require().NoError(err)
	failed, err := s.svc.Decide(s.ctx, s.user, update.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusFailed, failed.Status)
	s.Contains(failed.Error, "provider down")

	restated, err := s.propose(ProposePRInput{Title: "New title again"})
	s.Require().NoError(err)
	s.Equal(update.ID, restated.ID, "the agent restating a failed update reuses it")
	s.Equal(types.PRProposalStatusPending, restated.Status)

	s.provider.updateErr = nil
	retried, err := s.svc.Decide(s.ctx, s.user, update.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, retried.Status)
	s.Require().Len(s.provider.updated, 1)
	s.Equal("New title again", s.provider.updated[0].title)
}

func (s *PRProposalSuite) TestAutoApprovedUpdateIsApplied() {
	s.openFirstPR()
	s.enableAutoApprove("usr_owner")
	update, err := s.propose(ProposePRInput{Title: "New title"})
	s.Require().NoError(err)
	s.Equal(types.PRProposalStatusOpened, update.Status)
	s.True(update.AutoApproved)
	s.Require().Len(s.provider.updated, 1)
	s.Equal("usr_owner", s.provider.updated[0].user)
}

func (s *PRProposalSuite) TestClosedPRBranchIsProposedAsANewPR() {
	opened := s.openFirstPR()
	task := s.task("spt_1")
	task.RepoPullRequests[0].PRState = string(types.PullRequestStateMerged)
	s.Require().NoError(s.store.UpdateSpecTask(s.ctx, task))

	p, err := s.propose(ProposePRInput{Title: "Follow-up"})
	s.Require().NoError(err)
	s.Empty(p.UpdatesProposalID, "a merged PR cannot be edited; a new one is proposed")
	s.NotEqual(opened.ID, p.ID)
}

// Two proposes racing on an open PR's branch must not both create an update:
// both would be approvable and flip the PR's text back and forth.
func (s *PRProposalSuite) TestConcurrentUpdatesOfOnePRCreateOneProposal() {
	s.openFirstPR()
	// Hold each propose just after it lists the branch's proposals until the
	// other has listed too, so without serialization both decide from the
	// same snapshot.
	var arrived sync.WaitGroup
	arrived.Add(2)
	s.store.onOwnerList = func() {
		arrived.Done()
		done := make(chan struct{})
		go func() { arrived.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(300 * time.Millisecond):
		}
	}
	var wg sync.WaitGroup
	for _, title := range []string{"Title A", "Title B"} {
		wg.Add(1)
		go func(title string) {
			defer wg.Done()
			_, err := s.propose(ProposePRInput{Title: title})
			s.NoError(err)
		}(title)
	}
	wg.Wait()
	s.store.onOwnerList = nil

	pending, err := s.store.ListSpecTaskPRProposals(s.ctx, &types.SpecTaskPRProposalFilter{
		Statuses: []types.SpecTaskPRProposalStatus{types.PRProposalStatusPending},
	})
	s.Require().NoError(err)
	s.Len(pending, 1, "the second propose refines the first update instead of creating another")
}

// Once the provider has edited the PR, a failure to record it must not
// report the approval as failed or keep the agent from hearing about it.
func (s *PRProposalSuite) TestUpdateReportedEvenIfRecordingFails() {
	opened := s.openFirstPR()
	update, err := s.propose(ProposePRInput{Title: "New title"})
	s.Require().NoError(err)
	s.store.failUpdates = map[string]bool{opened.ID: true}

	decided, err := s.svc.Decide(s.ctx, s.user, update.ID, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove})
	s.Require().NoError(err, "the pull request was edited, so the approval succeeded")
	s.Equal(types.PRProposalStatusOpened, decided.Status)
	s.Require().Len(s.provider.updated, 1)
	s.Require().Len(s.messages, 1)
	s.Contains(s.messages[0], "Pull request description updated")
}
