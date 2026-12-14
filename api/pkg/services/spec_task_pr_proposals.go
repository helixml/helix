package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/helixml/helix/api/pkg/prompts"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// Every pull request a spec task opens goes through a SpecTaskPRProposal: the
// agent proposes a head branch, base, title and body; a user approves (possibly
// after editing) or rejects; approval grants the agent push rights to exactly
// that branch and opens the PR as soon as the branch has commits that are not
// on the base. Helix never opens a spec-task PR on its own.

var (
	// ErrPRProposalInvalid marks a proposal or decision the caller can fix.
	ErrPRProposalInvalid = errors.New("invalid pull request proposal")
	// ErrPRProposalConflict marks a request that collides with existing state.
	ErrPRProposalConflict = errors.New("pull request proposal conflict")
)

func invalidProposal(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPRProposalInvalid, fmt.Sprintf(format, args...))
}

func conflictingProposal(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPRProposalConflict, fmt.Sprintf(format, args...))
}

// prProposalGit is the slice of GitRepositoryService the proposal flow uses.
type prProposalGit interface {
	WithRepoLock(key string, fn func() error) error
	PushBranchToRemote(ctx context.Context, repoID, branchName string, force bool, userID ...string) error
	ListPullRequests(ctx context.Context, repoID string) ([]*types.PullRequest, error)
	GetPullRequest(ctx context.Context, repoID, id string) (*types.PullRequest, error)
	CreatePullRequest(ctx context.Context, repoID, title, description, sourceBranch, targetBranch, userID string) (string, error)
	UpdatePullRequest(ctx context.Context, repoID string, prNumber int, title, description, userID string) error
	ValidateUserOAuth(ctx context.Context, repo *types.GitRepository, userID string) error
}

// PRApproverAuthorizer reports whether user may currently approve pull
// requests in projectID.
type PRApproverAuthorizer func(ctx context.Context, user *types.User, projectID string) error

type PRProposalService struct {
	store             store.Store
	authorizeApprover PRApproverAuthorizer
	git               prProposalGit
	attention         *AttentionService
	enqueue           SpecTaskMessageEnqueuer
	orgBots           OrgBotPRHost
	serverBaseURL     string
}

func NewPRProposalService(s store.Store, git prProposalGit, attention *AttentionService, serverBaseURL string) *PRProposalService {
	return &PRProposalService{store: s, git: git, attention: attention, serverBaseURL: serverBaseURL}
}

// SetApproverAuthorizer wires the project access check that auto-approval
// applies to the stored approver. Without it, auto-approval waits for a human.
func (s *PRProposalService) SetApproverAuthorizer(fn PRApproverAuthorizer) {
	s.authorizeApprover = fn
}

// SetMessageEnqueuer wires delivery of decision outcomes to the task's agent.
func (s *PRProposalService) SetMessageEnqueuer(fn SpecTaskMessageEnqueuer) {
	s.enqueue = fn
}

// ProposePRInput is what the agent asks for. Empty fields take defaults: the
// project's primary repository, the task's branch, and the task's target branch.
type ProposePRInput struct {
	RepositoryID string
	HeadBranch   string
	BaseBranch   string
	Title        string
	Body         string
	Reason       string
	SessionID    string
}

// proposableStatuses are the task statuses in which an agent may ask for a PR:
// once implementation has started, including after earlier PRs merged.
var proposableStatuses = map[types.SpecTaskStatus]bool{
	types.TaskStatusImplementation:       true,
	types.TaskStatusImplementationReview: true,
	types.TaskStatusPullRequest:          true,
	types.TaskStatusDone:                 true,
}

// Propose records a pending proposal and notifies the user. Re-proposing the
// same branch while the earlier proposal is still pending updates it in place.
func (s *PRProposalService) Propose(ctx context.Context, task *types.SpecTask, in ProposePRInput) (*types.SpecTaskPRProposal, error) {
	if !proposableStatuses[task.Status] {
		return nil, invalidProposal("the task is in %q; pull requests can be proposed once implementation has started", task.Status)
	}
	return s.propose(ctx, proposalOwner{task: task}, in)
}

// ProposeForOrgBot records an org bot's proposal. Unlike a spec task, a bot has
// no working branch or name to default to, so head_branch and title are
// required, and it may propose a branch it has already pushed.
func (s *PRProposalService) ProposeForOrgBot(ctx context.Context, orgID, botID string, in ProposePRInput) (*types.SpecTaskPRProposal, error) {
	owner, err := s.orgBotOwner(ctx, orgID, botID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.HeadBranch) == "" {
		return nil, invalidProposal("head_branch is required: name the branch your commits are on")
	}
	if strings.TrimSpace(in.Title) == "" {
		return nil, invalidProposal("title is required")
	}
	return s.propose(ctx, owner, in)
}

func (s *PRProposalService) propose(ctx context.Context, owner proposalOwner, in ProposePRInput) (*types.SpecTaskPRProposal, error) {
	if strings.TrimSpace(in.Reason) == "" {
		return nil, invalidProposal("reason is required: tell the user what this pull request contains and why it should be opened now")
	}
	project, err := s.store.GetProject(ctx, owner.projectID())
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	repo, err := s.resolveRepository(ctx, owner.projectID(), project, in.RepositoryID)
	if err != nil {
		return nil, err
	}

	head := strings.TrimSpace(in.HeadBranch)
	if head == "" {
		head = owner.ownBranch()
	}
	base := strings.TrimSpace(in.BaseBranch)
	if base == "" {
		if owner.task != nil {
			base = TaskTargetBranch(repo, owner.task, project.DefaultRepoID)
		} else {
			base = repo.DefaultBranch
		}
	}
	if err := s.validateBranches(ctx, owner, repo, head, base, ""); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" && owner.task != nil {
		title = owner.task.Name
	}

	// Serialize proposals for one branch, so two calls racing on it cannot
	// both create a proposal (or two updates of the same pull request).
	var p *types.SpecTaskPRProposal
	ask := false
	err = s.git.WithRepoLock("pr-propose:"+repo.ID+":"+head, func() error {
		var err error
		p, ask, err = s.recordProposal(ctx, owner, repo, head, base, title, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	if ask {
		return s.afterProposed(ctx, owner, p)
	}
	return p, nil
}

// recordProposal refines the branch's undecided proposal or creates a new
// one. ask reports whether the user (or auto-approval) must now decide it.
// Called under the branch's proposal lock.
func (s *PRProposalService) recordProposal(ctx context.Context, owner proposalOwner, repo *types.GitRepository, head, base, title string, in ProposePRInput) (_ *types.SpecTaskPRProposal, ask bool, _ error) {
	filter := owner.filter()
	filter.RepositoryID, filter.HeadBranch = repo.ID, head
	existing, err := s.store.ListSpecTaskPRProposals(ctx, &filter)
	if err != nil {
		return nil, false, err
	}
	// A proposal still waiting on the user is refined in place; so is a
	// failed update, which the agent may simply restate.
	for _, p := range existing {
		retryableUpdate := p.UpdatesProposalID != "" && p.Status == types.PRProposalStatusFailed
		if p.Status != types.PRProposalStatusPending && !retryableUpdate {
			continue
		}
		if p.UpdatesProposalID != "" && !s.updateTargetStillOpen(ctx, owner, repo.ID, existing, p) {
			// Its pull request merged or closed; nothing is left to edit.
			if err := s.closeStaleUpdate(ctx, p); err != nil {
				return nil, false, err
			}
			continue
		}
		if p.UpdatesProposalID == "" {
			p.BaseBranch = base
		}
		p.Title, p.Body, p.Reason, p.Error = title, in.Body, in.Reason, ""
		if in.SessionID != "" {
			p.ProposedBySession = in.SessionID
		}
		from := p.Status
		p.Status = types.PRProposalStatusPending
		ok, err := s.store.UpdateSpecTaskPRProposal(ctx, p, from)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			return nil, false, conflictingProposal("proposal %s was decided while being updated; check its status", p.ID)
		}
		if retryableUpdate {
			return p, true, nil
		}
		return p, false, nil
	}
	var updates *types.SpecTaskPRProposal
	for _, p := range existing {
		if p.UpdatesProposalID != "" {
			continue
		}
		switch p.Status {
		case types.PRProposalStatusApproved, types.PRProposalStatusFailed:
			return nil, false, conflictingProposal("a proposal for %s is already approved (%s); push your commits to %s and Helix will open the pull request", head, p.ID, head)
		case types.PRProposalStatusOpened:
			if s.openedPRStillOpen(ctx, owner, repo.ID, p) {
				updates = p
			}
		}
	}

	p := &types.SpecTaskPRProposal{
		ID:                system.GeneratePRProposalID(),
		RepositoryID:      repo.ID,
		RepositoryName:    repo.Name,
		HeadBranch:        head,
		BaseBranch:        base,
		Title:             title,
		Body:              in.Body,
		Reason:            in.Reason,
		Status:            types.PRProposalStatusPending,
		ProposedBySession: in.SessionID,
	}
	if updates != nil {
		// The pull request is already open: this proposal changes its title
		// and description, which the user approved when it was opened.
		if updates.PRNumber == 0 {
			return nil, false, conflictingProposal("pull request %s is open from %s but its number is not known yet; try again shortly", updates.PRURL, head)
		}
		p.BaseBranch = updates.BaseBranch
		p.UpdatesProposalID = updates.ID
		p.PRID, p.PRNumber, p.PRURL = updates.PRID, updates.PRNumber, updates.PRURL
	}
	owner.stamp(p)
	if err := s.store.CreateSpecTaskPRProposal(ctx, p); err != nil {
		return nil, false, err
	}
	return p, true, nil
}

// afterProposed auto-approves a proposal when its owner allows that, and
// otherwise asks the user.
func (s *PRProposalService) afterProposed(ctx context.Context, owner proposalOwner, p *types.SpecTaskPRProposal) (*types.SpecTaskPRProposal, error) {
	if enabled, _ := owner.autoApprover(); enabled {
		if decided := s.autoApprove(ctx, owner, p); decided != nil {
			return decided, nil
		}
	}
	if owner.task != nil {
		s.emitAttention(owner.task, types.AttentionEventPRProposal, p.ID, map[string]interface{}{
			"proposal_id": p.ID,
			"head_branch": p.HeadBranch,
			"base_branch": p.BaseBranch,
			"repository":  p.RepositoryName,
			"title":       p.Title,
		})
	}
	k, v := owner.logKey()
	log.Info().Str(k, v).Str("proposal_id", p.ID).Str("repo", p.RepositoryName).
		Str("head", p.HeadBranch).Str("base", p.BaseBranch).Str("updates", p.UpdatesProposalID).Msg("pr proposal: created")
	return p, nil
}

// updateTargetStillOpen reports whether the pull request an update proposal
// edits is still open.
func (s *PRProposalService) updateTargetStillOpen(ctx context.Context, owner proposalOwner, repoID string, existing []*types.SpecTaskPRProposal, update *types.SpecTaskPRProposal) bool {
	for _, p := range existing {
		if p.ID == update.UpdatesProposalID {
			return p.Status == types.PRProposalStatusOpened && s.openedPRStillOpen(ctx, owner, repoID, p)
		}
	}
	return false
}

// closeStaleUpdate retires an undecided update whose pull request is no longer
// open, so it stops asking the user for approval.
func (s *PRProposalService) closeStaleUpdate(ctx context.Context, p *types.SpecTaskPRProposal) error {
	from := p.Status
	now := time.Now()
	p.Status = types.PRProposalStatusRejected
	p.DecidedAt = &now
	p.DecisionComment = "pull request is no longer open"
	if _, err := s.store.UpdateSpecTaskPRProposal(ctx, p, from); err != nil {
		return err
	}
	s.dismissApprovalRequest(ctx, p)
	return nil
}

// openedPRStillOpen reports whether an opened proposal's PR is still open, in
// which case the branch cannot be proposed again. A task tracks its PRs' state;
// an org bot's PR is looked up on the provider.
func (s *PRProposalService) openedPRStillOpen(ctx context.Context, owner proposalOwner, repoID string, p *types.SpecTaskPRProposal) bool {
	if owner.task != nil {
		pr := findTaskPR(owner.task, repoID, p.PRID)
		return pr == nil || pr.PRState == "" ||
			pr.PRState == string(types.PullRequestStateOpen) || pr.PRState == string(types.PullRequestStateUnknown)
	}
	pr, err := s.git.GetPullRequest(ctx, repoID, p.PRID)
	if err != nil || pr == nil {
		return true // unknown: refuse rather than open a duplicate
	}
	return pr.State == types.PullRequestStateOpen || pr.State == types.PullRequestStateUnknown
}

// Decide applies a user's decision. Approving grants push rights to the head
// branch and opens the PR if the branch already has commits; rejecting (also
// allowed for approved-but-unopened proposals) withdraws push rights.
func (s *PRProposalService) Decide(ctx context.Context, user *types.User, proposalID string, req *types.PRProposalDecisionRequest) (*types.SpecTaskPRProposal, error) {
	p, err := s.store.GetSpecTaskPRProposal(ctx, proposalID)
	if err != nil {
		return nil, err
	}
	owner, err := s.ownerOf(ctx, p)
	if err != nil {
		return nil, err
	}
	decider, err := types.RequestTurnProvenance(user)
	if err != nil {
		return nil, err
	}
	return s.decide(ctx, user, owner, p, req, false, decider)
}

// autoApprove approves a new proposal of an owner that auto-approves PRs, as
// the user who enabled it. It returns nil, leaving the proposal pending for a
// human, when that user cannot approve (e.g. no provider connection).
func (s *PRProposalService) autoApprove(ctx context.Context, owner proposalOwner, p *types.SpecTaskPRProposal) *types.SpecTaskPRProposal {
	user := s.currentAutoApprover(ctx, owner)
	if user == nil {
		return nil
	}
	decided, err := s.decide(ctx, user, owner, p, &types.PRProposalDecisionRequest{Decision: types.PRProposalDecisionApprove}, true, types.SystemTurn(types.SystemTurnPRAutoApprove))
	if err != nil {
		k, v := owner.logKey()
		log.Warn().Err(err).Str(k, v).Str("proposal_id", p.ID).Msg("pr proposal: auto-approval failed; waiting for a human")
		return nil
	}
	return decided
}

// currentAutoApprover returns the user whose identity an owner's auto-approval
// acts as, or nil (wait for a human) when that user cannot approve right now.
// The approver was recorded when auto-approval was turned on; they may since
// have been deactivated or lost access to the project, so check it each time.
func (s *PRProposalService) currentAutoApprover(ctx context.Context, owner proposalOwner) *types.User {
	k, v := owner.logKey()
	_, actorID := owner.autoApprover()
	user, err := s.store.GetUser(ctx, &store.GetUserQuery{ID: actorID})
	if err != nil || user == nil {
		log.Warn().Err(err).Str(k, v).Str("user_id", actorID).Msg("pr proposal: auto-approver not found; waiting for a human")
		return nil
	}
	if err := user.AccountAccessError(); err != nil {
		log.Warn().Err(err).Str(k, v).Str("user_id", actorID).Msg("pr proposal: auto-approver account inactive; waiting for a human")
		return nil
	}
	if s.authorizeApprover == nil {
		log.Warn().Str(k, v).Msg("pr proposal: no approver authorizer configured; waiting for a human")
		return nil
	}
	if err := s.authorizeApprover(ctx, user, owner.projectID()); err != nil {
		log.Warn().Err(err).Str(k, v).Str("user_id", actorID).Msg("pr proposal: auto-approver no longer has project access; waiting for a human")
		return nil
	}
	return user
}

// decide applies a decision by user. auto marks an approval made on the
// user's behalf by the task's auto-approve setting: nobody was asked, so no
// approval request is dismissed and the agent learns the outcome from the
// propose_pull_request result rather than a separate message.
// decider is the deciding caller; the turn telling the agent the outcome,
// now or once commits land, is triggered_by it.
func (s *PRProposalService) decide(ctx context.Context, user *types.User, owner proposalOwner, p *types.SpecTaskPRProposal, req *types.PRProposalDecisionRequest, auto bool, decider types.TurnProvenance) (*types.SpecTaskPRProposal, error) {
	outcome := types.TriggeredBySystemTurn(types.SystemTurnPRProposalOutcome, decider)
	now := time.Now()
	from := p.Status

	switch req.Decision {
	case types.PRProposalDecisionReject:
		// Under tryOpen's lock: a reject racing an open would otherwise leave
		// the PR open upstream with the proposal rejected and the task not
		// tracking it. Either the reject lands first and nothing opens, or the
		// PR is opened and tracked and the reject is refused.
		err := s.git.WithRepoLock("pr-proposal:"+p.ID, func() error {
			cur, err := s.store.GetSpecTaskPRProposal(ctx, p.ID)
			if err != nil {
				return err
			}
			from := cur.Status
			if from == types.PRProposalStatusOpened || from == types.PRProposalStatusRejected {
				return conflictingProposal("proposal is already %s", from)
			}
			cur.Status = types.PRProposalStatusRejected
			cur.DecidedBy, cur.DecidedAt, cur.DecisionComment = user.ID, &now, req.Comment
			cur.Decider = decider
			ok, err := s.store.UpdateSpecTaskPRProposal(ctx, cur, from)
			if err != nil {
				return err
			}
			if !ok {
				return conflictingProposal("proposal changed while deciding; reload and try again")
			}
			p = cur
			return nil
		})
		if err != nil {
			return nil, err
		}
		s.dismissApprovalRequest(ctx, p)
		s.notifyAgent(ctx, owner, p, user, nil, outcome)
		return p, nil

	case types.PRProposalDecisionApprove:
		if from != types.PRProposalStatusPending && from != types.PRProposalStatusFailed && from != types.PRProposalStatusApproved {
			return nil, conflictingProposal("proposal is already %s", from)
		}
		original := *p
		if from == types.PRProposalStatusPending {
			// An update keeps the open pull request's branches.
			if v := strings.TrimSpace(req.HeadBranch); v != "" && p.UpdatesProposalID == "" {
				p.HeadBranch = v
			}
			if v := strings.TrimSpace(req.BaseBranch); v != "" && p.UpdatesProposalID == "" {
				p.BaseBranch = v
			}
			if v := strings.TrimSpace(req.Title); v != "" {
				p.Title = v
			}
			if req.Body != "" {
				p.Body = req.Body
			}
		}
		project, err := s.store.GetProject(ctx, owner.projectID())
		if err != nil {
			return nil, fmt.Errorf("get project: %w", err)
		}
		repo, err := s.resolveRepository(ctx, owner.projectID(), project, p.RepositoryID)
		if err != nil {
			return nil, err
		}
		if err := s.validateBranches(ctx, owner, repo, p.HeadBranch, p.BaseBranch, p.ID); err != nil {
			return nil, err
		}
		// The PR is opened with the approver's credentials; fail before
		// granting anything if they have not connected the provider.
		if err := s.git.ValidateUserOAuth(ctx, repo, user.ID); err != nil {
			var oauthErr *OAuthRequiredError
			if errors.As(err, &oauthErr) {
				return nil, err
			}
			log.Warn().Err(err).Str("proposal_id", p.ID).Msg("pr proposal: could not validate approver OAuth, continuing")
		}
		p.Status = types.PRProposalStatusApproved
		p.DecidedBy, p.DecidedAt, p.Error = user.ID, &now, ""
		p.Decider = decider
		p.AutoApproved = auto
		if req.Comment != "" || from == types.PRProposalStatusPending {
			p.DecisionComment = req.Comment
		}
		ok, err := s.store.UpdateSpecTaskPRProposal(ctx, p, from)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, conflictingProposal("proposal changed while deciding; reload and try again")
		}
		if req.AutoApproveFuture {
			if err := s.setOwnerAutoApprove(ctx, owner, true, user.ID); err != nil {
				return nil, err
			}
		}
		if auto {
			return s.tryOpen(ctx, p.ID)
		}
		s.dismissApprovalRequest(ctx, p)
		opened, err := s.tryOpen(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		s.notifyAgent(ctx, owner, opened, user, &original, outcome)
		return opened, nil
	}
	return nil, invalidProposal("decision must be %q or %q", types.PRProposalDecisionApprove, types.PRProposalDecisionReject)
}

// SetAutoApprove turns auto-approval of a task's PR proposals on or off.
// Turning it on records userID as the approver whose credentials are used.
func (s *PRProposalService) SetAutoApprove(ctx context.Context, taskID string, enabled bool, userID string) error {
	return s.git.WithRepoLock("task:"+taskID, func() error {
		task, err := s.store.GetSpecTask(ctx, taskID)
		if err != nil {
			return err
		}
		task.AutoApprovePullRequests = enabled
		if enabled {
			task.AutoApprovePullRequestsBy = userID
		}
		task.UpdatedAt = time.Now()
		return s.store.UpdateSpecTask(ctx, task)
	})
}

// SetOrgBotAutoApprove turns auto-approval of an org bot's PR proposals on or
// off. Turning it on records userID as the approver whose credentials are used.
func (s *PRProposalService) SetOrgBotAutoApprove(ctx context.Context, orgID, botID string, enabled bool, userID string) error {
	owner, err := s.orgBotOwner(ctx, orgID, botID)
	if err != nil {
		return err
	}
	return s.setOwnerAutoApprove(ctx, owner, enabled, userID)
}

func (s *PRProposalService) setOwnerAutoApprove(ctx context.Context, owner proposalOwner, enabled bool, userID string) error {
	if owner.task != nil {
		return s.SetAutoApprove(ctx, owner.task.ID, enabled, userID)
	}
	return s.orgBots.SetPRAutoApprove(ctx, owner.bot.OrganizationID, owner.bot.BotID, enabled, userID)
}

// ListForOrgBot lists an org bot's proposals, oldest first.
func (s *PRProposalService) ListForOrgBot(ctx context.Context, orgID, botID string) ([]*types.SpecTaskPRProposal, error) {
	return s.store.ListSpecTaskPRProposals(ctx, &types.SpecTaskPRProposalFilter{OrgBotID: botID, OrganizationID: orgID})
}

// OnBranchPushed opens the PRs of approved proposals waiting on this branch.
// Called from the git post-push hook for every pushed branch.
func (s *PRProposalService) OnBranchPushed(ctx context.Context, repoID, branch string) {
	if branch == SpecsBranchName {
		return
	}
	waiting, err := s.store.ListSpecTaskPRProposals(ctx, &types.SpecTaskPRProposalFilter{
		RepositoryID: repoID,
		HeadBranch:   branch,
		Statuses:     []types.SpecTaskPRProposalStatus{types.PRProposalStatusApproved},
	})
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Str("branch", branch).Msg("pr proposal: list approved proposals failed")
		return
	}
	for _, p := range waiting {
		s.openAndNotify(ctx, p.ID)
	}
}

// Reconcile retries approved proposals of a task and re-attaches opened PRs
// that a concurrent task write may have dropped from RepoPullRequests.
func (s *PRProposalService) Reconcile(ctx context.Context, taskID string) {
	proposals, err := s.store.ListSpecTaskPRProposals(ctx, &types.SpecTaskPRProposalFilter{
		SpecTaskID: taskID,
		Statuses:   []types.SpecTaskPRProposalStatus{types.PRProposalStatusApproved, types.PRProposalStatusOpened},
	})
	if err != nil {
		log.Debug().Err(err).Str("task_id", taskID).Msg("pr proposal: reconcile list failed")
		return
	}
	for _, p := range proposals {
		if p.Status == types.PRProposalStatusApproved {
			s.openAndNotify(ctx, p.ID)
			continue
		}
		if err := s.attachPR(ctx, p); err != nil {
			log.Warn().Err(err).Str("proposal_id", p.ID).Msg("pr proposal: re-attach failed")
		}
	}
}

// AllowedPushBranches lists the branches a task's agent may push to in repoID
// beyond its own task branch and helix-specs.
func (s *PRProposalService) AllowedPushBranches(ctx context.Context, taskID, repoID string) ([]string, error) {
	proposals, err := s.store.ListSpecTaskPRProposals(ctx, &types.SpecTaskPRProposalFilter{
		SpecTaskID:   taskID,
		RepositoryID: repoID,
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range proposals {
		if p.GrantsPush() {
			out = append(out, p.HeadBranch)
		}
	}
	return out, nil
}

// HasOutstanding reports whether any proposal of the task still expects a PR,
// in which case the task must not be completed yet.
func (s *PRProposalService) HasOutstanding(ctx context.Context, taskID string) (bool, error) {
	proposals, err := s.store.ListSpecTaskPRProposals(ctx, &types.SpecTaskPRProposalFilter{SpecTaskID: taskID})
	if err != nil {
		return false, err
	}
	for _, p := range proposals {
		if p.AwaitsPR() {
			return true, nil
		}
	}
	return false, nil
}

func (s *PRProposalService) openAndNotify(ctx context.Context, proposalID string) {
	p, err := s.tryOpen(ctx, proposalID)
	if err != nil {
		log.Error().Err(err).Str("proposal_id", proposalID).Msg("pr proposal: open failed")
		return
	}
	if p.Status == types.PRProposalStatusApproved {
		return // still waiting for commits; nothing new to tell anyone
	}
	owner, err := s.ownerOf(ctx, p)
	if err != nil {
		return
	}
	s.notifyAgent(ctx, owner, p, nil, nil, types.TriggeredBySystemTurn(types.SystemTurnPRProposalOutcome, p.Decider))
}

// tryOpen pushes an approved proposal's branch upstream and opens (or adopts)
// its PR. A branch with no commits beyond the base leaves the proposal approved
// so the next push retries. Provider failures mark it failed for a user retry.
func (s *PRProposalService) tryOpen(ctx context.Context, proposalID string) (*types.SpecTaskPRProposal, error) {
	var result *types.SpecTaskPRProposal
	err := s.git.WithRepoLock("pr-proposal:"+proposalID, func() error {
		p, err := s.store.GetSpecTaskPRProposal(ctx, proposalID)
		if err != nil {
			return err
		}
		result = p
		if p.Status != types.PRProposalStatusApproved {
			return nil
		}
		owner, err := s.ownerOf(ctx, p)
		if err != nil {
			return err
		}
		repo, err := s.store.GetGitRepository(ctx, p.RepositoryID)
		if err != nil {
			return fmt.Errorf("get repository: %w", err)
		}
		if p.UpdatesProposalID != "" {
			return s.applyUpdate(ctx, p, owner, repo)
		}
		if _, err := GetBranchCommitID(ctx, repo.LocalPath, p.HeadBranch); err != nil {
			return nil // agent has not pushed the branch yet
		}
		changed, err := BranchHasChanges(ctx, repo.LocalPath, p.BaseBranch, p.HeadBranch)
		if err != nil {
			return s.markFailed(ctx, p, err)
		}
		if !changed {
			return nil
		}

		pr, err := s.openOnProvider(ctx, p, owner, repo)
		if err != nil {
			return s.markFailed(ctx, p, err)
		}
		p.Status = types.PRProposalStatusOpened
		p.PRID, p.PRNumber, p.PRURL, p.Error = pr.ID, pr.Number, pr.URL, ""
		if ok, err := s.store.UpdateSpecTaskPRProposal(ctx, p, types.PRProposalStatusApproved); err != nil || !ok {
			return fmt.Errorf("record opened pull request %s on proposal %s (updated=%v): %w", pr.ID, p.ID, ok, err)
		}
		// An org bot has no task to track the PR on: the proposal row is the
		// record, and its card in the bot's chat links to it.
		if owner.task != nil {
			if err := s.attachPR(ctx, p); err != nil {
				log.Error().Err(err).Str("proposal_id", p.ID).Msg("pr proposal: PR opened but attaching it to the task failed (reconcile will retry)")
			}
			s.emitAttention(owner.task, types.AttentionEventPRReady, pr.ID, map[string]interface{}{
				"pr_id":  pr.ID,
				"pr_url": pr.URL,
			})
		}
		k, v := owner.logKey()
		log.Info().Str(k, v).Str("proposal_id", p.ID).Str("pr_id", pr.ID).
			Str("pr_url", pr.URL).Msg("pr proposal: pull request opened")
		return nil
	})
	return result, err
}

// applyUpdate edits an open pull request's title and description to those of
// an approved update proposal, and records them on the proposal that opened
// it. Called under tryOpen's lock.
func (s *PRProposalService) applyUpdate(ctx context.Context, p *types.SpecTaskPRProposal, owner proposalOwner, repo *types.GitRepository) error {
	body := p.Body
	if owner.task != nil {
		body = AppendPRFooter(p.Body, s.renderFooter(ctx, repo, owner.task))
	}
	if err := s.git.UpdatePullRequest(ctx, repo.ID, p.PRNumber, p.Title, body, p.DecidedBy); err != nil {
		return s.markFailed(ctx, p, fmt.Errorf("update pull request #%d: %w", p.PRNumber, err))
	}
	// The pull request is edited: from here on, report success to the
	// approver and the agent even if recording it fails. Left approved, the
	// next push or reconcile applies the same edit again.
	k, v := owner.logKey()
	p.Status, p.Error = types.PRProposalStatusOpened, ""
	if ok, err := s.store.UpdateSpecTaskPRProposal(ctx, p, types.PRProposalStatusApproved); err != nil || !ok {
		log.Error().Err(err).Str(k, v).Str("proposal_id", p.ID).Bool("updated", ok).
			Msg("pr proposal: pull request updated but recording it on the proposal failed")
	}
	if opened, err := s.store.GetSpecTaskPRProposal(ctx, p.UpdatesProposalID); err != nil {
		log.Error().Err(err).Str(k, v).Str("proposal_id", p.UpdatesProposalID).
			Msg("pr proposal: pull request updated but its opening proposal could not be loaded")
	} else {
		opened.Title, opened.Body = p.Title, p.Body
		if _, err := s.store.UpdateSpecTaskPRProposal(ctx, opened, types.PRProposalStatusOpened); err != nil {
			log.Error().Err(err).Str(k, v).Str("proposal_id", opened.ID).
				Msg("pr proposal: pull request updated but recording its new title and description failed")
		}
	}
	log.Info().Str(k, v).Str("proposal_id", p.ID).Int("pr_number", p.PRNumber).
		Str("pr_url", p.PRURL).Msg("pr proposal: pull request title and description updated")
	return nil
}

func (s *PRProposalService) openOnProvider(ctx context.Context, p *types.SpecTaskPRProposal, owner proposalOwner, repo *types.GitRepository) (*types.PullRequest, error) {
	var pr *types.PullRequest
	err := s.git.WithRepoLock(repo.ID, func() error {
		// Helix-hosted repos keep the branch in the same bare repo as the
		// base — there is no remote to push to.
		if !internalPRRouting(repo) {
			if err := s.git.PushBranchToRemote(ctx, repo.ID, p.HeadBranch, false, p.DecidedBy); err != nil {
				return fmt.Errorf("push %s to %s: %w", p.HeadBranch, repo.Name, err)
			}
		}
		if existing := s.findOpenPR(ctx, repo.ID, p.HeadBranch, p.BaseBranch); existing != nil {
			pr = existing
			return nil
		}
		body := p.Body
		if owner.task != nil {
			body = AppendPRFooter(p.Body, s.renderFooter(ctx, repo, owner.task))
		}
		id, err := s.git.CreatePullRequest(ctx, repo.ID, p.Title, body, p.HeadBranch, p.BaseBranch, p.DecidedBy)
		if err != nil {
			if strings.Contains(err.Error(), "already exists") {
				if existing := s.findOpenPR(ctx, repo.ID, p.HeadBranch, p.BaseBranch); existing != nil {
					pr = existing
					return nil
				}
			}
			return fmt.Errorf("create pull request: %w", err)
		}
		pr = &types.PullRequest{ID: id, State: types.PullRequestStateOpen}
		if fetched, err := s.git.GetPullRequest(ctx, repo.ID, id); err == nil && fetched != nil {
			pr = fetched
		} else if err != nil {
			log.Warn().Err(err).Str("pr_id", id).Msg("pr proposal: created PR but could not fetch its URL; the PR poller will fill it in")
		}
		return nil
	})
	return pr, err
}

func (s *PRProposalService) findOpenPR(ctx context.Context, repoID, head, base string) *types.PullRequest {
	prs, err := s.git.ListPullRequests(ctx, repoID)
	if err != nil {
		return nil
	}
	for _, pr := range prs {
		if pr.State == types.PullRequestStateOpen &&
			strings.TrimPrefix(pr.SourceBranch, "refs/heads/") == head &&
			(pr.TargetBranch == "" || strings.TrimPrefix(pr.TargetBranch, "refs/heads/") == base) {
			return pr
		}
	}
	return nil
}

func (s *PRProposalService) markFailed(ctx context.Context, p *types.SpecTaskPRProposal, cause error) error {
	p.Status = types.PRProposalStatusFailed
	p.Error = cause.Error()
	if _, err := s.store.UpdateSpecTaskPRProposal(ctx, p, types.PRProposalStatusApproved); err != nil {
		return err
	}
	log.Warn().Err(cause).Str("proposal_id", p.ID).Msg("pr proposal: opening pull request failed")
	return nil
}

// attachPR records an opened proposal's PR on its task and moves the task into
// pull_request, reopening it if earlier PRs had already completed it.
func (s *PRProposalService) attachPR(ctx context.Context, p *types.SpecTaskPRProposal) error {
	return s.git.WithRepoLock("task:"+p.SpecTaskID, func() error {
		task, err := s.store.GetSpecTask(ctx, p.SpecTaskID)
		if err != nil {
			return err
		}
		if findTaskPR(task, p.RepositoryID, p.PRID) != nil {
			return nil
		}
		task.RepoPullRequests = append(task.RepoPullRequests, types.RepoPR{
			RepositoryID:   p.RepositoryID,
			RepositoryName: p.RepositoryName,
			PRID:           p.PRID,
			PRNumber:       p.PRNumber,
			PRURL:          p.PRURL,
			PRState:        string(types.PullRequestStateOpen),
			HeadBranch:     p.HeadBranch,
			ProposalID:     p.ID,
		})
		now := time.Now()
		switch task.Status {
		case types.TaskStatusImplementation, types.TaskStatusImplementationReview, types.TaskStatusDone:
			setTaskStatus(task, types.TaskStatusPullRequest, now)
		}
		if task.ImplementationApprovedBy == "" {
			task.ImplementationApprovedBy = p.DecidedBy
			task.ImplementationApprovedAt = &now
		}
		task.UpdatedAt = now
		return s.store.UpdateSpecTask(ctx, task)
	})
}

func findTaskPR(task *types.SpecTask, repoID, prID string) *types.RepoPR {
	if prID == "" {
		return nil
	}
	for i := range task.RepoPullRequests {
		if task.RepoPullRequests[i].RepositoryID == repoID && task.RepoPullRequests[i].PRID == prID {
			return &task.RepoPullRequests[i]
		}
	}
	return nil
}

func (s *PRProposalService) resolveRepository(ctx context.Context, projectID string, project *types.Project, ref string) (*types.GitRepository, error) {
	repos, err := s.store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list project repositories: %w", err)
	}
	if ref == "" {
		ref = project.DefaultRepoID
	}
	var names []string
	for _, r := range repos {
		if r.ID == ref || r.Name == ref {
			// Helix-hosted repositories now have lightweight pull requests
			// served through the GitHub-compat API, so they are proposable
			// exactly like external ones.
			return r, nil
		}
		names = append(names, r.Name)
	}
	return nil, invalidProposal("repository %q is not part of this project (repositories: %s)", ref, strings.Join(names, ", "))
}

// branchNamePattern is a conservative subset of git-check-ref-format.
var branchNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

func validBranchName(name string) bool {
	return len(name) <= 200 && branchNamePattern.MatchString(name) &&
		!strings.Contains(name, "..") && !strings.Contains(name, "//") && !strings.Contains(name, "/.") &&
		!strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".") && !strings.HasSuffix(name, ".lock")
}

// validateBranches checks a head/base pair. Beyond naming rules, a head other
// than a task's own branch must not belong to anyone else: no other task's
// branch, no other owner's proposal, and — for a task — no pre-existing branch
// it was never granted. An org bot pushes without branch restrictions, so the
// branch it proposes normally exists already; it only must not be claimed.
// selfID is the proposal being decided, whose own grant does not count against it.
func (s *PRProposalService) validateBranches(ctx context.Context, owner proposalOwner, repo *types.GitRepository, head, base, selfID string) error {
	if head == "" {
		return invalidProposal("head_branch is required (the task has no branch yet)")
	}
	if !validBranchName(head) {
		return invalidProposal("head_branch %q is not a valid branch name", head)
	}
	if !validBranchName(base) {
		return invalidProposal("base_branch %q is not a valid branch name", base)
	}
	if head == base {
		return invalidProposal("head_branch and base_branch are both %q", head)
	}
	if head == SpecsBranchName || head == repo.DefaultBranch {
		return invalidProposal("cannot open a pull request from %q", head)
	}
	if _, err := GetBranchCommitID(ctx, repo.LocalPath, base); err != nil {
		return invalidProposal("base_branch %q does not exist in %s", base, repo.Name)
	}
	if own := owner.ownBranch(); own != "" && head == own {
		return nil
	}

	others, err := s.store.ListSpecTaskPRProposals(ctx, &types.SpecTaskPRProposalFilter{RepositoryID: repo.ID, HeadBranch: head})
	if err != nil {
		return err
	}
	grantedToOwner := false
	for _, p := range others {
		if p.ID == selfID || p.Status == types.PRProposalStatusRejected {
			continue
		}
		if !owner.owns(p) {
			return conflictingProposal("branch %q is already claimed by another task or bot; choose a different name", head)
		}
		if p.GrantsPush() {
			grantedToOwner = true
		}
	}
	tasks, err := s.store.ListSpecTasks(ctx, &types.SpecTaskFilters{ProjectID: owner.projectID(), BranchName: head, IncludeArchived: true})
	if err != nil {
		return fmt.Errorf("check branch ownership: %w", err)
	}
	for _, t := range tasks {
		if owner.task == nil || t.ID != owner.task.ID {
			return conflictingProposal("branch %q is another task's working branch; choose a different name", head)
		}
	}
	if owner.task != nil && !grantedToOwner {
		if _, err := GetBranchCommitID(ctx, repo.LocalPath, head); err == nil {
			return conflictingProposal("branch %q already exists in %s; propose a new branch name", head, repo.Name)
		}
	}
	return nil
}

func (s *PRProposalService) renderFooter(ctx context.Context, repo *types.GitRepository, task *types.SpecTask) string {
	tmpl := DefaultPRFooterTemplate
	if userID := taskPRUserID(task); userID != "" {
		if user, err := s.store.GetUser(ctx, &store.GetUserQuery{ID: userID}); err == nil {
			tmpl = UserPRFooterTemplate(user)
		}
	}
	orgName := ""
	if task.OrganizationID != "" {
		if org, err := s.store.GetOrganization(ctx, &store.GetOrganizationQuery{ID: task.OrganizationID}); err == nil && org != nil {
			orgName = org.Name
		}
	}
	footer, err := RenderPRFooter(tmpl, repo, task, orgName, s.serverBaseURL)
	if err != nil {
		log.Warn().Err(err).Str("task_id", task.ID).Msg("pr proposal: footer render failed; opening PR without it")
		return ""
	}
	return footer
}

func (s *PRProposalService) emitAttention(task *types.SpecTask, eventType types.AttentionEventType, qualifier string, metadata map[string]interface{}) {
	if s.attention == nil {
		return
	}
	go func() {
		if _, err := s.attention.EmitEvent(context.Background(), eventType, task, qualifier, metadata); err != nil {
			log.Warn().Err(err).Str("task_id", task.ID).Str("event_type", string(eventType)).Msg("pr proposal: attention event failed")
		}
	}()
}

// dismissApprovalRequest clears a decided proposal's Needs Attention entry.
func (s *PRProposalService) dismissApprovalRequest(ctx context.Context, p *types.SpecTaskPRProposal) {
	if p.SpecTaskID == "" {
		return // org bot proposals raise no attention event
	}
	key := types.BuildAttentionEventIdempotencyKey(p.SpecTaskID, types.AttentionEventPRProposal, p.ID)
	if err := s.store.DismissAttentionEventByKey(ctx, key); err != nil {
		log.Warn().Err(err).Str("proposal_id", p.ID).Msg("pr proposal: failed to dismiss approval request")
	}
}

func (s *PRProposalService) notifyAgent(ctx context.Context, owner proposalOwner, p *types.SpecTaskPRProposal, decidedBy *types.User, original *types.SpecTaskPRProposal, provenance types.TurnProvenance) {
	if owner.task != nil && s.enqueue == nil {
		return
	}
	if decidedBy == nil && p.DecidedBy != "" {
		decidedBy, _ = s.store.GetUser(ctx, &store.GetUserQuery{ID: p.DecidedBy})
	}
	msg := BuildPRProposalOutcomePrompt(p, decidedBy, original)
	if msg == "" {
		return
	}
	var err error
	if owner.task != nil {
		err = s.enqueue(ctx, owner.task, msg, "", provenance)
	} else {
		err = s.orgBots.NotifyPRBot(ctx, owner.bot.OrganizationID, owner.bot.BotID, msg, provenance)
	}
	if err != nil {
		k, v := owner.logKey()
		log.Error().Err(err).Str(k, v).Str("proposal_id", p.ID).Msg("pr proposal: failed to notify agent")
	}
}

// PullRequestProposalGuidance is the short pull-request section for prompts
// that do not carry the full implementation handoff (Just Do It tasks).
func PullRequestProposalGuidance(branchName string) string {
	return "**Pull requests:** Helix never opens a pull request on its own, and you must not create one with `gh`, the GitHub API or GitHub MCP tools. " +
		"When work is ready for review, push it and call `propose_pull_request` (title, body, reason); the user approves each proposal (unless the task auto-approves them) and the tool result or a later message in this session tells you the outcome. " +
		"`head_branch` defaults to `" + branchName + "`. A task may ship as several pull requests: propose each further slice with its own new `head_branch` before pushing to it - " +
		"you can only push to your task branch and to branches the user has approved. Pushing more commits to the branch of an open pull request updates it; to change its title or description, call `propose_pull_request` again for that branch.\n\n" +
		prompts.PullRequestStatusGuidance()
}

// BuildPRProposalOutcomePrompt tells the agent what happened to its proposal.
// original is the proposal as the agent made it, so user edits can be called
// out — the agent must push to the approved branch name, not its own.
func BuildPRProposalOutcomePrompt(p *types.SpecTaskPRProposal, decidedBy *types.User, original *types.SpecTaskPRProposal) string {
	who := "The user"
	if decidedBy != nil {
		if decidedBy.Email != "" {
			who = decidedBy.Email
		} else if decidedBy.FullName != "" {
			who = decidedBy.FullName
		}
	}
	var b strings.Builder
	note := func() {
		if p.DecisionComment != "" {
			fmt.Fprintf(&b, "\n**Reviewer note:** %s\n", p.DecisionComment)
		}
	}
	edits := func() {
		if original == nil {
			return
		}
		var changes []string
		if original.HeadBranch != p.HeadBranch {
			changes = append(changes, fmt.Sprintf("- branch: `%s` → `%s` (push to the new name)", original.HeadBranch, p.HeadBranch))
		}
		if original.BaseBranch != p.BaseBranch {
			changes = append(changes, fmt.Sprintf("- base: `%s` → `%s`", original.BaseBranch, p.BaseBranch))
		}
		if original.Title != p.Title {
			changes = append(changes, fmt.Sprintf("- title: %q", p.Title))
		}
		if original.Body != p.Body {
			changes = append(changes, "- description was edited")
		}
		if len(changes) > 0 {
			fmt.Fprintf(&b, "\nThe reviewer changed your proposal before approving:\n%s\n", strings.Join(changes, "\n"))
		}
	}

	if p.UpdatesProposalID != "" {
		return buildPRUpdateOutcomePrompt(p, who, decidedBy, original)
	}
	switch p.Status {
	case types.PRProposalStatusOpened:
		fmt.Fprintf(&b, "# Pull request opened\n\nSpeak English.\n\n")
		if p.AutoApproved {
			b.WriteString("Your pull request proposal was auto-approved (this task approves pull requests without asking).\n")
		} else if decidedBy != nil {
			fmt.Fprintf(&b, "%s approved your pull request proposal.\n", who)
		}
		fmt.Fprintf(&b, "Pull request #%d is open in %s from `%s` into `%s`: %s\n", p.PRNumber, p.RepositoryName, p.HeadBranch, p.BaseBranch, p.PRURL)
		edits()
		note()
		fmt.Fprintf(&b, "\nPushing more commits to `%s` updates this pull request; to change its title or description, call `propose_pull_request` again for `%s`. To ship further work as a separate pull request, call `propose_pull_request` again with a new branch name.\n", p.HeadBranch, p.HeadBranch)
	case types.PRProposalStatusApproved:
		fmt.Fprintf(&b, "# Pull request proposal approved\n\nSpeak English.\n\n%s approved pushing to `%s` in %s.\n", who, p.HeadBranch, p.RepositoryName)
		edits()
		note()
		fmt.Fprintf(&b, "\nCommit your work on `%s` and push it:\n\n```bash\ngit push origin %s\n```\n\nHelix opens the pull request into `%s` as soon as the branch has commits that are not on `%s`.\n", p.HeadBranch, p.HeadBranch, p.BaseBranch, p.BaseBranch)
	case types.PRProposalStatusFailed:
		fmt.Fprintf(&b, "# Pull request could not be opened\n\nSpeak English.\n\nYour proposal to open a pull request from `%s` into `%s` was approved, but opening it failed:\n\n```\n%s\n```\n", p.HeadBranch, p.BaseBranch, p.Error)
		note()
		b.WriteString("\nYou still have push rights to the branch. If the failure is caused by your branch (for example it has no commits beyond the base), fix it and push again; otherwise the user can retry from Helix. Do not propose the same pull request again.\n")
	case types.PRProposalStatusRejected:
		fmt.Fprintf(&b, "# Pull request proposal rejected\n\nSpeak English.\n\n%s rejected your proposal to open a pull request from `%s` into `%s`.\n", who, p.HeadBranch, p.BaseBranch)
		note()
		fmt.Fprintf(&b, "\nDo not push to `%s`. Address the feedback, then propose again if a pull request is still appropriate.\n", p.HeadBranch)
	default:
		return ""
	}
	return b.String()
}

// buildPRUpdateOutcomePrompt tells the agent what happened to its request to
// change an open pull request's title and description.
func buildPRUpdateOutcomePrompt(p *types.SpecTaskPRProposal, who string, decidedBy *types.User, original *types.SpecTaskPRProposal) string {
	var b strings.Builder
	switch p.Status {
	case types.PRProposalStatusOpened:
		b.WriteString("# Pull request description updated\n\nSpeak English.\n\n")
		if p.AutoApproved {
			b.WriteString("Your update was auto-approved (pull requests here are approved without asking).\n")
		} else if decidedBy != nil {
			fmt.Fprintf(&b, "%s approved your update.\n", who)
		}
		fmt.Fprintf(&b, "Pull request #%d (%s) now has the title %q and your new description.\n", p.PRNumber, p.PRURL, p.Title)
		if original != nil && (original.Title != p.Title || original.Body != p.Body) {
			b.WriteString("\nThe reviewer edited the title or description before approving.\n")
		}
	case types.PRProposalStatusFailed:
		fmt.Fprintf(&b, "# Pull request description could not be updated\n\nSpeak English.\n\nYour update to pull request #%d (%s) was approved, but the provider refused it:\n\n```\n%s\n```\n\nThe user can retry from Helix, or you can call `propose_pull_request` again for `%s`.\n", p.PRNumber, p.PRURL, p.Error, p.HeadBranch)
	case types.PRProposalStatusRejected:
		fmt.Fprintf(&b, "# Pull request update rejected\n\nSpeak English.\n\n%s rejected your new title and description for pull request #%d (%s); it keeps its current ones. You can still push commits to `%s`.\n", who, p.PRNumber, p.PRURL, p.HeadBranch)
	default:
		return ""
	}
	if p.DecisionComment != "" {
		fmt.Fprintf(&b, "\n**Reviewer note:** %s\n", p.DecisionComment)
	}
	return b.String()
}
