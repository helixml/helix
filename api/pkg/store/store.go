package store

import (
	"context"
	"errors"
	"time"

	"github.com/helixml/helix/api/pkg/license"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/datatypes"
)

type ListProjectsQuery struct {
	UserID            string
	OrganizationID    string
	IncludeStats      bool
	SidebarSummary    bool
	SidebarOwnerID    string
	SidebarSpecTaskID string
	SidebarArchived   bool
	FilterSidebarWork bool
	// AllScopes lists every project of every user and organization. Only
	// for admin maintenance; UserID and OrganizationID must be empty.
	AllScopes bool
}

type GetProjectsCountQuery struct {
	UserID         string
	OrganizationID string
}

type GetRepositoriesCountQuery struct {
	UserID         string
	OrganizationID string
}

type GetSpecTasksCountQuery struct {
	UserID          string
	OrganizationID  string
	IncludeArchived bool
	IncludeDone     bool
}

type GetJobsQuery struct {
	Owner     string          `json:"owner"`
	OwnerType types.OwnerType `json:"owner_type"`
}

type OwnerQuery struct {
	Owner     string          `json:"owner"`
	OwnerType types.OwnerType `json:"owner_type"`
}

type ListSessionsQuery struct {
	Owner                 string          `json:"owner"`
	OwnerType             types.OwnerType `json:"owner_type"`
	ParentSession         string          `json:"parent_session"`
	OrganizationID        string          `json:"organization_id"` // The organization this session belongs to, if any
	Page                  int             `json:"page"`
	PerPage               int             `json:"per_page"`
	Search                string          `json:"search"`
	AppID                 string          `json:"app_id"`
	ProjectID             string          `json:"project_id"`
	ProjectScope          string          `json:"project_scope"` // "project" returns direct project chats; "none" returns ungrouped chats
	SortBy                string          `json:"sort_by"`
	SessionRole           string          `json:"session_role"`  // Filter by session role (e.g. "job")
	ExcludeRoles          []string        `json:"exclude_roles"` // Exclude sessions with these roles
	IncludeExternalAgents bool            `json:"include_external_agents"`
	ExcludeArchived       bool            `json:"exclude_archived"` // Hide archived sessions
	ArchivedOnly          bool            `json:"archived_only"`    // Return ONLY archived sessions; takes precedence over ExcludeArchived
	// RestrictToProjects limits results to sessions whose project_id is in
	// ProjectIDs. An empty ProjectIDs then matches nothing. Used when listing
	// another member's sessions, which are only visible through projects the
	// caller can access.
	RestrictToProjects bool     `json:"restrict_to_projects"`
	ProjectIDs         []string `json:"project_ids"`
	// SpecTaskID limits results to the sessions of one spec task.
	SpecTaskID string `json:"spec_task_id"`
	// ExternalAgentID limits results to the sessions carried by one agent
	// connection (SessionMetadata.ExternalAgentID). It narrows the caller's
	// existing scope; it never widens it.
	ExternalAgentID string `json:"external_agent_id"`
	// AnyOwner drops the owner clause. Only valid together with a project
	// scope the caller has been authorized for: it is how a project group
	// shows every member's chats.
	AnyOwner                  bool     `json:"any_owner"`
	AnyOrganization           bool     `json:"-"`
	ProviderRecoveryProviders []string `json:"-"`
	// CodeAgentModels keeps sessions whose code_agent_config or
	// code_agent_overrides selects one of these model IDs.
	CodeAgentModels []string `json:"-"`
}

type ListAPIKeysQuery struct {
	Owner          string           `json:"owner"`
	OwnerType      types.OwnerType  `json:"owner_type"`
	Type           types.APIKeyType `json:"type"`
	AppID          string           `json:"app_id"`
	OrganizationID string           `json:"organization_id"`
	ProjectID      string           `json:"project_id"`
	// UserManaged excludes the ephemeral keys minted for a session or spec
	// task, leaving the keys a person created and revokes.
	UserManaged bool `json:"user_managed"`
}

type ListToolsQuery struct {
	Owner     string          `json:"owner"`
	OwnerType types.OwnerType `json:"owner_type"`
	Global    bool            `json:"global"`
}

type ListSecretsQuery struct {
	Owner     string          `json:"owner"`
	OwnerType types.OwnerType `json:"owner_type"`
	ProjectID string          `json:"project_id"` // optional, filter by project
	// UserLevelOnly restricts results to secrets with empty project_id and app_id.
	// Use for listings that should hide project- or app-scoped secrets.
	UserLevelOnly bool `json:"user_level_only"`
}

type ListAppsQuery struct {
	Owner          string          `json:"owner"`
	OwnerType      types.OwnerType `json:"owner_type"`
	Global         bool            `json:"global"`
	OrganizationID string          `json:"organization_id"`
}

type ListDataEntitiesQuery struct {
	Owner     string          `json:"owner"`
	OwnerType types.OwnerType `json:"owner_type"`
}

type ListProviderEndpointsQuery struct {
	Owner      string
	OwnerType  types.OwnerType
	All        bool
	WithGlobal bool
}

type GetProviderEndpointsQuery struct {
	Owner     string
	OwnerType types.OwnerType
	ID        string
	Name      string
}

type GetTriggerConfigurationQuery struct {
	ID             string
	Owner          string
	OwnerType      types.OwnerType
	OrganizationID string
}

type ListTriggerConfigurationsQuery struct {
	AppID          string
	Owner          string
	OwnerType      types.OwnerType
	OrganizationID string
	TriggerType    types.TriggerType
	Enabled        bool
}

type ListTriggerExecutionsQuery struct {
	TriggerID string
	Offset    int
	Limit     int
}

type ListUsersQuery struct {
	TokenType types.TokenType `json:"token_type"`
	Admin     bool            `json:"admin"`
	Type      types.OwnerType `json:"type"`
	Email     string          `json:"email"`
	Username  string          `json:"username"`
	// Query is a free-text search matched (ILIKE) against email, username, and full_name.
	// When set it is OR-combined and takes precedence over the separate Email/Username filters.
	Query string `json:"query"`
	// Waitlisted filters on the user.waitlisted column when non-nil. Nil = no filter.
	Waitlisted *bool `json:"waitlisted,omitempty"`
	Page       int
	PerPage    int
	Order      string // Defaults to Created Desc
}

// SearchUsersQuery defines parameters for searching users with partial matching
type SearchUsersQuery struct {
	Query          string `json:"query"`           // Query to match against email, name, or username (LIKE query)
	OrganizationID string `json:"organization_id"` // Organization ID to filter users that are members of the org
	Limit          int    `json:"limit"`           // Maximum number of results to return
	Offset         int    `json:"offset"`          // Offset for pagination
}

type AggregationLevel string

const (
	AggregationLevelDaily  AggregationLevel = "daily"
	AggregationLevelHourly AggregationLevel = "hourly"
	AggregationLevel30Min  AggregationLevel = "30min"
	AggregationLevel5Min   AggregationLevel = "5min"
)

type GetAggregatedUsageMetricsQuery struct {
	AggregationLevel AggregationLevel
	UserID           string
	OrganizationID   string
	ProjectID        string
	SpecTaskID       string
	TaskID           string
	AppID            string
	SessionID        string
	Provider         string
	Model            string
	From             time.Time
	To               time.Time
}

type GetOrgUsageSummaryQuery struct {
	OrganizationID string
	From           time.Time
	To             time.Time
	UserID         string
	ProjectID      string
	TaskID         string
	AppID          string
	SessionID      string
	Provider       string
	Model          string
	UserSearch     string
	UserLimit      int
	UserOffset     int
	ProjectLimit   int
	ProjectOffset  int
	TaskLimit      int
	TaskOffset     int
	SessionLimit   int
	SessionOffset  int
}

var _ Store = &PostgresStore{}

//go:generate mockgen -source $GOFILE -destination store_mocks.go -package $GOPACKAGE

var (
	// ErrNotFound aliases the org subsystem's sentinel so error comparisons
	// (== / errors.Is) match across the store and orgstore packages.
	ErrNotFound = orgstore.ErrNotFound
	ErrMultiple = errors.New("multiple found")
	ErrConflict = errors.New("conflict")
)

type Store interface {
	SecretIntakeStore
	SessionSecretRequestStore
	//  Auth + Authz
	CreateOrganization(ctx context.Context, org *types.Organization) (*types.Organization, error)
	GetOrganization(ctx context.Context, q *GetOrganizationQuery) (*types.Organization, error)
	GetOrganizationByDomain(ctx context.Context, domain string) (*types.Organization, error)
	UpdateOrganization(ctx context.Context, org *types.Organization) (*types.Organization, error)
	DeleteOrganization(ctx context.Context, id string) error
	ListOrganizations(ctx context.Context, query *ListOrganizationsQuery) ([]*types.Organization, error)

	// Guidelines history
	CreateGuidelinesHistory(ctx context.Context, history *types.GuidelinesHistory) error
	ListGuidelinesHistory(ctx context.Context, organizationID, projectID, userID string) ([]*types.GuidelinesHistory, error)

	CreateOrganizationMembership(ctx context.Context, membership *types.OrganizationMembership) (*types.OrganizationMembership, error)
	GetOrganizationMembership(ctx context.Context, q *GetOrganizationMembershipQuery) (*types.OrganizationMembership, error)
	UpdateOrganizationMembership(ctx context.Context, membership *types.OrganizationMembership) (*types.OrganizationMembership, error)
	DeleteOrganizationMembership(ctx context.Context, organizationID, userID string) error
	ListOrganizationMemberships(ctx context.Context, query *ListOrganizationMembershipsQuery) ([]*types.OrganizationMembership, error)

	CreateOrganizationInvitation(ctx context.Context, inv *types.OrganizationInvitation) (*types.OrganizationInvitation, error)
	GetOrganizationInvitation(ctx context.Context, q *GetOrganizationInvitationQuery) (*types.OrganizationInvitation, error)
	ListOrganizationInvitations(ctx context.Context, query *ListOrganizationInvitationsQuery) ([]*types.OrganizationInvitation, error)
	DeleteOrganizationInvitation(ctx context.Context, id string) error
	ConsumePendingInvitations(ctx context.Context, user *types.User) ([]*types.OrganizationMembership, error)
	ConsumeInvitation(ctx context.Context, user *types.User, invitationID, token string) ([]*types.OrganizationMembership, error)
	RotateOrganizationInvitationToken(ctx context.Context, id string) (*types.OrganizationInvitation, error)

	CreateTeam(ctx context.Context, team *types.Team) (*types.Team, error)
	GetTeam(ctx context.Context, q *GetTeamQuery) (*types.Team, error)
	UpdateTeam(ctx context.Context, team *types.Team) (*types.Team, error)
	DeleteTeam(ctx context.Context, id string) error
	ListTeams(ctx context.Context, query *ListTeamsQuery) ([]*types.Team, error)

	CreateTeamMembership(ctx context.Context, membership *types.TeamMembership) (*types.TeamMembership, error)
	GetTeamMembership(ctx context.Context, q *GetTeamMembershipQuery) (*types.TeamMembership, error)
	ListTeamMemberships(ctx context.Context, query *ListTeamMembershipsQuery) ([]*types.TeamMembership, error)
	DeleteTeamMembership(ctx context.Context, teamID, userID string) error

	CreateRole(ctx context.Context, role *types.Role) (*types.Role, error)
	GetRole(ctx context.Context, id string) (*types.Role, error)
	UpdateRole(ctx context.Context, role *types.Role) (*types.Role, error)
	DeleteRole(ctx context.Context, id string) error
	ListRoles(ctx context.Context, organizationID string) ([]*types.Role, error)
	CreateAccessGrant(ctx context.Context, resourceAccess *types.AccessGrant, roles []*types.Role) (*types.AccessGrant, error)
	ListAccessGrants(ctx context.Context, q *ListAccessGrantsQuery) ([]*types.AccessGrant, error)
	DeleteAccessGrant(ctx context.Context, id string) error

	CreateAccessGrantRoleBinding(ctx context.Context, binding *types.AccessGrantRoleBinding) (*types.AccessGrantRoleBinding, error)
	DeleteAccessGrantRoleBinding(ctx context.Context, accessGrantID, roleID string) error
	GetAccessGrantRoleBindings(ctx context.Context, q *GetAccessGrantRoleBindingsQuery) ([]*types.AccessGrantRoleBinding, error)

	// sessions
	GetSession(ctx context.Context, id string) (*types.Session, error)
	GetSessionsByIDs(ctx context.Context, ids []string) ([]*types.Session, error)      // Batch fetch for efficiency
	GetSessionIncludingDeleted(ctx context.Context, id string) (*types.Session, error) // Includes soft-deleted sessions
	ListSessions(ctx context.Context, query ListSessionsQuery) ([]*types.Session, int64, error)
	CreateSession(ctx context.Context, session types.Session) (*types.Session, error)
	UpdateSessionName(ctx context.Context, sessionID, name string) error
	UpdateSessionMetadata(ctx context.Context, sessionID string, metadata types.SessionMetadata) error
	SetSessionProviderRecovery(ctx context.Context, sessionID string, recovery *types.ProviderRecovery) error
	ClearSessionProviderRecovery(ctx context.Context, sessionID, promptID, interactionID string) (bool, error)
	RecordSessionAgentConfigApplied(ctx context.Context, sessionID string, appliedAt time.Time, handoffDelivered bool) error
	// ClaimSessionAutoRestart atomically records a restart unless another restart
	// was recorded after before.
	ClaimSessionAutoRestart(ctx context.Context, sessionID string, restartedAt, before time.Time) (bool, error)
	// SetSessionBotInstanceProfile replaces only config.bot_instance, so it
	// cannot revert status fields a concurrent writer changed.
	SetSessionBotInstanceProfile(ctx context.Context, sessionID string, profile types.BotInstanceProfile) error
	TouchSession(ctx context.Context, sessionID string) error
	UpdateSession(ctx context.Context, session types.Session) (*types.Session, error)
	UpdateSessionMeta(ctx context.Context, data types.SessionMetaUpdate) (*types.Session, error)
	DeleteSession(ctx context.Context, id string) (*types.Session, error)
	ClearStaleStartingSessions(ctx context.Context) (int64, error)
	// MarkSessionStartingIfIdle atomically flips external_agent_status to
	// "starting" + status_message to "Starting Desktop..." for a session,
	// but only if its current status is neither "starting" nor "running".
	// Targeted JSONB merge so it cannot race with the streaming path's
	// full-row writes. Returns true when a row was updated.
	MarkSessionStartingIfIdle(ctx context.Context, sessionID string) (bool, error)
	// MarkSessionRestarting unconditionally flips external_agent_status to
	// "restarting" + status_message to "Restarting desktop...". Written
	// before StopDesktop so the teardown+boot window reads as "a boot is in
	// flight" rather than "stopped" (StopDesktop preserves this marker).
	MarkSessionRestarting(ctx context.Context, sessionID string) error
	// ClearSessionStartingStatus moves a "starting"/"restarting" session to
	// "stopped" with an empty message, but only when a boot is actually
	// marked in flight. Used by the auto-wake worker on retry exhaustion and
	// by the restart handler's error paths, so the spinner reverts to
	// "Desktop Paused" instead of staying on a spinner forever.
	ClearSessionStartingStatus(ctx context.Context, sessionID string) (bool, error)
	ListSessionsBySandbox(ctx context.Context, sandboxID string) ([]*types.Session, error) // For cleanup on sandbox disconnect
	ListSessionsByOwner(ctx context.Context, ownerID string) ([]*types.Session, error)     // All non-deleted sessions for a user (any org, any model_name) — used to fan out user-scoped events
	ListIdleDesktops(ctx context.Context, idleSince time.Time) ([]*types.Session, error)   // Returns one session per desktop that has had no interaction since idleSince
	ListExternalAgentSessionIDs(ctx context.Context, cutoff time.Time) ([]string, error)   // IDs of live external-agent sessions (running, recently-updated, or keep_alive) — for the orphan-resource reaper
	ListActiveDesktopSessionIDs(ctx context.Context) ([]string, error)                     // IDs of desktop sessions running or (re)starting now, no recency window — for the orphan-resource reaper

	// interactions
	GetInteractionsSummary(ctx context.Context, sessionID string, generationID int) (count int64, maxUpdated time.Time, err error)
	ListInteractions(ctx context.Context, query *types.ListInteractionsQuery) ([]*types.Interaction, int64, error)
	GetLatestInteractionsForSessions(ctx context.Context, sessionIDs []string) (map[string]*types.Interaction, error) // Batch fetch newest interaction per session for activity detection
	CreateInteraction(ctx context.Context, interaction *types.Interaction) (*types.Interaction, error)
	CreateInteractions(ctx context.Context, interactions ...*types.Interaction) error
	GetInteraction(ctx context.Context, id string) (*types.Interaction, error)
	GetLatestInteractionByPromptID(ctx context.Context, promptID string) (*types.Interaction, error)
	UpdateInteraction(ctx context.Context, interaction *types.Interaction) (*types.Interaction, error)
	// UpdateInteractionStreamingFields persists only the columns the
	// websocket streaming layer owns: response content, the Zed message
	// offset/id pair, and updated. It deliberately does NOT touch state,
	// completed, or error so that a streaming flush cannot clobber a
	// concurrent transition written by handleTurnCancelled /
	// handleMessageCompleted. See the lost-update fix in
	// websocket_external_agent_sync.go.
	UpdateInteractionStreamingFields(ctx context.Context, interactionID string, generationID int, responseMessage string, responseEntries datatypes.JSON, lastZedMessageOffset int, lastZedMessageID string) error
	SetInteractionPendingQuestion(ctx context.Context, interactionID string, generationID int, question *types.PendingQuestion) (*types.Interaction, bool, error)
	// ResolveInteractionPendingQuestion moves the pending question into
	// history. answeredBy attributes it from the API submission in flight for
	// that question at resolution time (nil when there is none), and the
	// submission is dropped.
	ResolveInteractionPendingQuestion(ctx context.Context, interactionID string, generationID int, requestID, outcome string, answers map[string]string, answeredBy func(*types.QuestionSubmission) types.TurnProvenance) (*types.Interaction, bool, error)
	// RecordInteractionQuestionSubmission stores the API action accepted for
	// the pending question requestID, compare-and-set: false when that
	// question is no longer pending or already has a submission in flight.
	RecordInteractionQuestionSubmission(ctx context.Context, interactionID string, generationID int, requestID string, submission types.QuestionSubmission) (bool, error)
	// ClearInteractionQuestionSubmission drops the submission for question
	// requestID only when its nonce is submissionID, so it never removes a
	// newer submission.
	ClearInteractionQuestionSubmission(ctx context.Context, interactionID string, generationID int, requestID, submissionID string) error
	// BindInteractionExternalAgentRequest persists the request ID before an
	// external-agent turn is dispatched, so queued turns remain identifiable
	// across API restarts.
	BindInteractionExternalAgentRequest(ctx context.Context, interactionID string, generationID int, requestID string) (bool, error)
	// MarkInteractionExternalAgentDispatched records that the chat command is
	// being handed to the external agent. The update is guarded by state=waiting.
	MarkInteractionExternalAgentDispatched(ctx context.Context, interactionID string, generationID int, requestID string) (bool, error)
	// ClearInteractionExternalAgentDispatched rolls back a failed command enqueue.
	ClearInteractionExternalAgentDispatched(ctx context.Context, interactionID string, generationID int, requestID string) error
	// RequestInteractionCancellationIfWaiting durably records user intent before
	// attempting the WebSocket cancellation protocol.
	RequestInteractionCancellationIfWaiting(ctx context.Context, interactionID string, generationID int) (bool, error)
	// MarkInteractionInterruptedIfWaiting atomically completes cancellation
	// without racing streaming or message-completion writes.
	MarkInteractionInterruptedIfWaiting(ctx context.Context, interactionID string, generationID int) (bool, error)
	GetInteractionByExternalAgentRequestID(ctx context.Context, requestID string) (*types.Interaction, error)
	// AppendInteractionThreadReseed adds a reseed record to the interaction
	// without touching any other column. ErrNotFound when no row matches.
	AppendInteractionThreadReseed(ctx context.Context, interactionID string, generationID int, reseed types.ThreadReseed) error
	// GetInteractionByExternalAgentUserEntry returns the interaction of this
	// session generation recorded for a user entry the external agent
	// reported (ACP thread + Zed's message_id), newest first. ErrNotFound when
	// none exists.
	GetInteractionByExternalAgentUserEntry(ctx context.Context, sessionID string, generationID int, threadID, entryID string) (*types.Interaction, error)
	// MarkInteractionCompleteIfWaiting atomically transitions an interaction
	// from Waiting → Complete and sets completed=now. Returns true if the row
	// was transitioned, false if the row was already in a terminal state (no
	// change made). Used by the streaming transition handler so it cannot
	// resurrect a cancelled or errored turn as falsely "complete".
	MarkInteractionCompleteIfWaiting(ctx context.Context, interactionID string, generationID int) (bool, error)
	// MarkInteractionErrorIfWaiting atomically transitions an interaction
	// from Waiting to Error. Returns false when another terminal transition
	// already won.
	MarkInteractionErrorIfWaiting(ctx context.Context, interactionID string, generationID int, reason string) (bool, error)
	// MarkStaleInteractionErrorIfWaiting atomically errors a waiting interaction
	// only if it has not streamed any activity since observedUpdated.
	MarkStaleInteractionErrorIfWaiting(ctx context.Context, interactionID string, generationID int, observedUpdated time.Time, reason string) (bool, error)
	// ReapWaitingInteractions transitions all state=waiting interactions for a
	// session to newState (e.g. interrupted) when the external agent has gone
	// away (desktop idle-stopped/crashed/found-stopped). This clears the
	// prompt-queue busy-check so the desktop is allowed to resume instead of
	// deadlocking on a turn that can never complete. Returns the reaped rows so
	// callers can publish frontend updates. Distinct from auto-wake, which
	// retries live turns rather than terminating dead ones.
	ReapWaitingInteractions(ctx context.Context, sessionID string, newState types.InteractionState, reason string) ([]*types.Interaction, error)
	UpdateInteractionSummary(ctx context.Context, interactionID string, summary string) error
	DeleteInteraction(ctx context.Context, id string) error
	// ClearSessionInteractions hard-deletes every interaction belonging to a
	// session in a single statement, leaving the session row itself intact.
	// Used to "clear" a conversation so it can start fresh in the same session.
	ClearSessionInteractions(ctx context.Context, sessionID string) error
	// ListStuckWaitingInteractions returns up to `limit` stale waiting turns from
	// active external-agent sessions. Empty turns remain eligible for cold-start
	// recovery; partial turns are eligible only after the session is stopped.
	ListStuckWaitingInteractions(ctx context.Context, olderThan time.Time, limit int) ([]*types.Interaction, error)
	// CountAutoWakeAttemptsSince returns the number of interactions in
	// `sessionID` with auto_wake_count > 0 created strictly after `since`.
	// Used by the auto-wake worker to enforce a per-stuck-interaction
	// retry cap.
	//
	// DEPRECATED in favour of in-place retry on the stuck row itself
	// (IncrementInteractionAutoWakeCount). Kept on the interface so old
	// callers don't break; safe to remove if no one is calling it.
	CountAutoWakeAttemptsSince(ctx context.Context, sessionID string, since time.Time) (int64, error)
	// IncrementInteractionAutoWakeCount atomically bumps auto_wake_count
	// by 1 on the named interaction and returns the new value. Uses a
	// targeted column UPDATE so concurrent saves from the streaming
	// path (which use GORM Save and would zero the field back out from
	// their stale in-memory copy) cannot race with the bump.
	IncrementInteractionAutoWakeCount(ctx context.Context, interactionID string) (int, error)

	// runner profiles (compose-based runner replacement)
	CreateRunnerProfile(ctx context.Context, p *types.RunnerProfile) (*types.RunnerProfile, error)
	GetRunnerProfile(ctx context.Context, id string) (*types.RunnerProfile, error)
	GetRunnerProfileByName(ctx context.Context, name string) (*types.RunnerProfile, error)
	UpdateRunnerProfile(ctx context.Context, p *types.RunnerProfile) (*types.RunnerProfile, error)
	DeleteRunnerProfile(ctx context.Context, id string) error
	ListRunnerProfiles(ctx context.Context) ([]*types.RunnerProfile, error)

	// Per-runner tokens
	CreateRunnerToken(ctx context.Context, t *types.RunnerToken) (*types.RunnerToken, error)
	GetActiveRunnerTokenByHash(ctx context.Context, tokenHash string) (*types.RunnerToken, error)
	ListRunnerTokens(ctx context.Context, runnerID string) ([]*types.RunnerToken, error)
	RevokeRunnerToken(ctx context.Context, id, revokedBy string) (*types.RunnerToken, error)

	// runner-to-profile assignments
	GetRunnerAssignment(ctx context.Context, runnerID string) (*types.RunnerAssignment, error)
	SetRunnerAssignment(ctx context.Context, a *types.RunnerAssignment) (*types.RunnerAssignment, error)
	DeleteRunnerAssignment(ctx context.Context, runnerID string) error
	ListRunnerAssignments(ctx context.Context) ([]*types.RunnerAssignment, error)

	// step infos
	CreateStepInfo(ctx context.Context, stepInfo *types.StepInfo) (*types.StepInfo, error)
	ListStepInfos(ctx context.Context, query *ListStepInfosQuery) ([]*types.StepInfo, error)
	DeleteStepInfo(ctx context.Context, sessionID string) error

	// users
	GetUser(ctx context.Context, q *GetUserQuery) (*types.User, error)
	CreateUser(ctx context.Context, user *types.User) (*types.User, error)
	UpdateUser(ctx context.Context, user *types.User) (*types.User, error)
	// UpdateUserEmailVerification writes only the email-verification columns
	// (email_verified and, when oidcSubject is set, oidc_subject), so a
	// sign-in cannot clobber a concurrent password change with a stale row.
	UpdateUserEmailVerification(ctx context.Context, id string, verified bool, oidcSubject string) error
	// MarkUserOnboarded writes only the onboarding columns: onboarding
	// complete now, and off the waitlist.
	MarkUserOnboarded(ctx context.Context, id string) error
	DeleteUser(ctx context.Context, id string) error
	RevokeUserAPIKeys(ctx context.Context, userID string) error
	ListUsers(ctx context.Context, query *ListUsersQuery) ([]*types.User, int64, error)
	SearchUsers(ctx context.Context, query *SearchUsersQuery) ([]*types.User, int64, error)
	CountUsers(ctx context.Context) (int64, error)
	TouchUserLastSeen(ctx context.Context, userID string, at time.Time) error

	// usermeta
	GetUserMeta(ctx context.Context, id string) (*types.UserMeta, error)
	CreateUserMeta(ctx context.Context, UserMeta types.UserMeta) (*types.UserMeta, error)
	UpdateUserMeta(ctx context.Context, UserMeta types.UserMeta) (*types.UserMeta, error)
	EnsureUserMeta(ctx context.Context, UserMeta types.UserMeta) (*types.UserMeta, error)

	// api keys
	CreateAPIKey(ctx context.Context, apiKey *types.ApiKey) (*types.ApiKey, error)
	GetAPIKey(ctx context.Context, q *types.ApiKey) (*types.ApiKey, error)
	ListAPIKeys(ctx context.Context, query *ListAPIKeysQuery) ([]*types.ApiKey, error)
	DeleteAPIKey(ctx context.Context, apiKey string) error

	// provider endpoints
	CreateProviderEndpoint(ctx context.Context, providerEndpoint *types.ProviderEndpoint) (*types.ProviderEndpoint, error)
	UpdateProviderEndpoint(ctx context.Context, providerEndpoint *types.ProviderEndpoint) (*types.ProviderEndpoint, error)
	GetProviderEndpoint(ctx context.Context, q *GetProviderEndpointsQuery) (*types.ProviderEndpoint, error)
	ListProviderEndpoints(ctx context.Context, q *ListProviderEndpointsQuery) ([]*types.ProviderEndpoint, error)
	DeleteProviderEndpoint(ctx context.Context, id string) error

	CreateSecret(ctx context.Context, secret *types.Secret) (*types.Secret, error)
	UpdateSecret(ctx context.Context, secret *types.Secret) (*types.Secret, error)
	GetSecret(ctx context.Context, id string) (*types.Secret, error)
	ListSecrets(ctx context.Context, q *ListSecretsQuery) ([]*types.Secret, error)
	ListProjectSecrets(ctx context.Context, projectID string) ([]*types.Secret, error)
	DeleteSecret(ctx context.Context, id string) error

	// apps
	CreateApp(ctx context.Context, tool *types.App) (*types.App, error)
	UpdateApp(ctx context.Context, tool *types.App) (*types.App, error)
	GetApp(ctx context.Context, id string) (*types.App, error)
	GetAppWithTools(ctx context.Context, id string) (*types.App, error)
	ListApps(ctx context.Context, q *ListAppsQuery) ([]*types.App, error)
	DeleteApp(ctx context.Context, id string) error

	// data entities
	CreateDataEntity(ctx context.Context, dataEntity *types.DataEntity) (*types.DataEntity, error)
	UpdateDataEntity(ctx context.Context, dataEntity *types.DataEntity) (*types.DataEntity, error)
	GetDataEntity(ctx context.Context, id string) (*types.DataEntity, error)
	ListDataEntities(ctx context.Context, q *ListDataEntitiesQuery) ([]*types.DataEntity, error)
	ListDataEntitiesWithKoditRepo(ctx context.Context) ([]*types.DataEntity, error)
	ListDataEntitiesByKoditRepositoryID(ctx context.Context, koditRepositoryID int64) ([]*types.DataEntity, error)
	DeleteDataEntity(ctx context.Context, id string) error

	// Knowledge
	CreateKnowledge(ctx context.Context, knowledge *types.Knowledge) (*types.Knowledge, error)
	GetKnowledge(ctx context.Context, id string) (*types.Knowledge, error)
	LookupKnowledge(ctx context.Context, q *LookupKnowledgeQuery) (*types.Knowledge, error)
	UpdateKnowledge(ctx context.Context, knowledge *types.Knowledge) (*types.Knowledge, error)
	UpdateKnowledgeState(ctx context.Context, id string, state types.KnowledgeState, message string) error
	ListKnowledge(ctx context.Context, q *ListKnowledgeQuery) ([]*types.Knowledge, error)
	DeleteKnowledge(ctx context.Context, id string) error

	CreateKnowledgeVersion(ctx context.Context, version *types.KnowledgeVersion) (*types.KnowledgeVersion, error)
	GetKnowledgeVersion(ctx context.Context, id string) (*types.KnowledgeVersion, error)
	ListKnowledgeVersions(ctx context.Context, q *ListKnowledgeVersionQuery) ([]*types.KnowledgeVersion, error)
	DeleteKnowledgeVersion(ctx context.Context, id string) error

	CreateLLMCall(ctx context.Context, call *types.LLMCall) (*types.LLMCall, error)
	ListLLMCalls(ctx context.Context, q *ListLLMCallsQuery) ([]*types.LLMCall, int64, error)

	GetLicenseKey(ctx context.Context) (*types.LicenseKey, error)
	SetLicenseKey(ctx context.Context, licenseKey string) error

	GetDecodedLicense(ctx context.Context) (*license.License, error)

	CreateModel(ctx context.Context, model *types.Model) (*types.Model, error)
	UpdateModel(ctx context.Context, model *types.Model) (*types.Model, error)
	GetModel(ctx context.Context, id string) (*types.Model, error)
	ListModels(ctx context.Context, q *ListModelsQuery) ([]*types.Model, error)
	DeleteModel(ctx context.Context, id string) error

	// Model info for dynamic pricing
	CreateDynamicModelInfo(ctx context.Context, modelInfo *types.DynamicModelInfo) (*types.DynamicModelInfo, error)
	GetDynamicModelInfo(ctx context.Context, id string) (*types.DynamicModelInfo, error)
	UpdateDynamicModelInfo(ctx context.Context, modelInfo *types.DynamicModelInfo) (*types.DynamicModelInfo, error)
	DeleteDynamicModelInfo(ctx context.Context, id string) error
	ListDynamicModelInfos(ctx context.Context, q *types.ListDynamicModelInfosQuery) ([]*types.DynamicModelInfo, error)

	// OAuth Provider methods
	// ListOAuthProvidersQuery contains filters for listing OAuth providers
	// ListOAuthConnectionsQuery contains filters for listing OAuth connections
	CreateOAuthProvider(ctx context.Context, provider *types.OAuthProvider) (*types.OAuthProvider, error)
	GetOAuthProvider(ctx context.Context, id string) (*types.OAuthProvider, error)
	UpdateOAuthProvider(ctx context.Context, provider *types.OAuthProvider) (*types.OAuthProvider, error)
	DeleteOAuthProvider(ctx context.Context, id string) error
	ListOAuthProviders(ctx context.Context, query *ListOAuthProvidersQuery) ([]*types.OAuthProvider, error)

	// OAuth Connection methods
	CreateOAuthConnection(ctx context.Context, connection *types.OAuthConnection) (*types.OAuthConnection, error)
	GetOAuthConnection(ctx context.Context, id string) (*types.OAuthConnection, error)
	GetOAuthConnectionByUserAndProvider(ctx context.Context, userID, providerID string) (*types.OAuthConnection, error)
	UpdateOAuthConnection(ctx context.Context, connection *types.OAuthConnection) (*types.OAuthConnection, error)
	DeleteOAuthConnection(ctx context.Context, id string) error
	ListOAuthConnections(ctx context.Context, query *ListOAuthConnectionsQuery) ([]*types.OAuthConnection, error)
	GetOAuthConnectionsNearExpiry(ctx context.Context, expiresBefore time.Time) ([]*types.OAuthConnection, error)

	// OAuth Request Token methods
	CreateOAuthRequestToken(ctx context.Context, token *types.OAuthRequestToken) (*types.OAuthRequestToken, error)
	GetOAuthRequestToken(ctx context.Context, userID, providerID string) ([]*types.OAuthRequestToken, error)
	GetOAuthRequestTokenByState(ctx context.Context, state string) ([]*types.OAuthRequestToken, error)
	DeleteOAuthRequestToken(ctx context.Context, id string) error
	GenerateRandomState(ctx context.Context) (string, error)

	// Git Provider Connection methods (PAT-based connections)
	CreateGitProviderConnection(ctx context.Context, connection *types.GitProviderConnection) error
	GetGitProviderConnection(ctx context.Context, id string) (*types.GitProviderConnection, error)
	ListGitProviderConnections(ctx context.Context, userID string) ([]*types.GitProviderConnection, error)
	DeleteGitProviderConnection(ctx context.Context, id string) error

	// Service Connection methods (GitHub Apps, ADO Service Principals, etc.)
	CreateServiceConnection(ctx context.Context, connection *types.ServiceConnection) error
	GetServiceConnection(ctx context.Context, id string) (*types.ServiceConnection, error)
	ListServiceConnections(ctx context.Context, organizationID string) ([]*types.ServiceConnection, error)
	ListServiceConnectionsByType(ctx context.Context, organizationID string, connType types.ServiceConnectionType) ([]*types.ServiceConnection, error)
	ListServiceConnectionsByProvider(ctx context.Context, organizationID string, providerType types.ExternalRepositoryType) ([]*types.ServiceConnection, error)
	UpdateServiceConnection(ctx context.Context, connection *types.ServiceConnection) error
	DeleteServiceConnection(ctx context.Context, id string) error

	// User Session methods (BFF authentication)
	CreateUserSession(ctx context.Context, session *types.UserSession) (*types.UserSession, error)
	GetUserSession(ctx context.Context, id string) (*types.UserSession, error)
	GetUserSessionsByUser(ctx context.Context, userID string) ([]*types.UserSession, error)
	UpdateUserSession(ctx context.Context, session *types.UserSession) (*types.UserSession, error)
	DeleteUserSession(ctx context.Context, id string) error
	// MarkUserSessionOIDCRefreshDead and DeleteUserSessionWithRefreshToken act
	// only while the session still holds refreshToken, and report whether they did.
	MarkUserSessionOIDCRefreshDead(ctx context.Context, id, refreshToken string) (bool, error)
	DeleteUserSessionWithRefreshToken(ctx context.Context, id, refreshToken string) (bool, error)
	DeleteUserSessionsByUser(ctx context.Context, userID string) error
	GetUserSessionsNearOIDCExpiry(ctx context.Context, expiresBefore time.Time) ([]*types.UserSession, error)
	DeleteExpiredUserSessions(ctx context.Context) error

	CreateUsageMetric(ctx context.Context, metric *types.UsageMetric) (*types.UsageMetric, error)
	GetAppUsageMetrics(ctx context.Context, appID string, from time.Time, to time.Time) ([]*types.UsageMetric, error)
	GetAppDailyUsageMetrics(ctx context.Context, appID string, from time.Time, to time.Time) ([]*types.AggregatedUsageMetric, error)
	DeleteUsageMetrics(ctx context.Context, appID string) error
	GetUserMonthlyTokenUsage(ctx context.Context, userID string, providers []string) (int, error)
	GetUserModelUsage(ctx context.Context, userID string) ([]*types.UserModelUsage, error)
	GetUserLastUsage(ctx context.Context, userID string) (time.Time, error)

	GetProviderDailyUsageMetrics(ctx context.Context, providerID string, from time.Time, to time.Time) ([]*types.AggregatedUsageMetric, error)

	GetUsersAggregatedUsageMetrics(ctx context.Context, provider string, from time.Time, to time.Time) ([]*types.UsersAggregatedUsageMetric, error)
	GetAppUsersAggregatedUsageMetrics(ctx context.Context, appID string, from time.Time, to time.Time) ([]*types.UsersAggregatedUsageMetric, error)

	GetAggregatedUsageMetrics(ctx context.Context, q *GetAggregatedUsageMetricsQuery) ([]*types.AggregatedUsageMetric, error)
	GetOrgUsageSummary(ctx context.Context, q *GetOrgUsageSummaryQuery) (*types.OrgUsageSummaryResponse, error)
	GetSandboxUsageMetrics(ctx context.Context, q *GetAggregatedUsageMetricsQuery) ([]*types.AggregatedUsageMetric, error)
	GetOrgComputeUsage(ctx context.Context, q *GetOrgComputeUsageQuery) (*types.OrgComputeUsage, error)

	CreateWebSearchRequest(ctx context.Context, request *types.WebSearchRequest) error
	ListWebSearchRequests(ctx context.Context, q *WebSearchRequestsQuery) (*types.WebSearchRequestList, error)
	GetWebSearchUsage(ctx context.Context, q *WebSearchRequestsQuery) (*types.WebSearchUsage, error)

	CreateSlackThread(ctx context.Context, thread *types.SlackThread) (*types.SlackThread, error)
	GetSlackThread(ctx context.Context, appID, channel, threadKey string) (*types.SlackThread, error)
	GetSlackThreadBySpecTaskID(ctx context.Context, appID, specTaskID string) (*types.SlackThread, error)
	DeleteSlackThread(ctx context.Context, olderThan time.Time) error

	CreateCrispThread(ctx context.Context, thread *types.CrispThread) (*types.CrispThread, error)
	GetCrispThread(ctx context.Context, appID, crispSessionID string) (*types.CrispThread, error)
	DeleteCrispThread(ctx context.Context, olderThan time.Time) error

	CreateTeamsThread(ctx context.Context, thread *types.TeamsThread) (*types.TeamsThread, error)
	GetTeamsThread(ctx context.Context, appID, conversationID string) (*types.TeamsThread, error)
	DeleteTeamsThread(ctx context.Context, olderThan time.Time) error

	// wallet methods
	CreateWallet(ctx context.Context, wallet *types.Wallet) (*types.Wallet, error)
	GetWallet(ctx context.Context, id string) (*types.Wallet, error)
	GetWalletByUser(ctx context.Context, userID string) (*types.Wallet, error)
	GetWalletByOrg(ctx context.Context, orgID string) (*types.Wallet, error)
	ListWallets(ctx context.Context, q *ListWalletsQuery) ([]*types.Wallet, error)
	GetWalletByStripeCustomerID(ctx context.Context, stripeCustomerID string) (*types.Wallet, error)
	UpdateWalletSubscription(ctx context.Context, walletID string, state types.WalletSubscriptionState) (*types.Wallet, error)
	SetWalletPlanOverride(ctx context.Context, walletID string, plan string) (*types.Wallet, error)
	DeleteWallet(ctx context.Context, id string) error
	UpdateWalletBalance(ctx context.Context, walletID string, amount float64, meta types.TransactionMetadata) (*types.Wallet, error)

	// transaction methods
	ListTransactions(ctx context.Context, q *ListTransactionsQuery) ([]*types.Transaction, error)

	// topup methods
	ListTopUps(ctx context.Context, q *ListTopUpsQuery) ([]*types.TopUp, error)

	// trigger configurations
	CreateTriggerConfiguration(ctx context.Context, triggerConfig *types.TriggerConfiguration) (*types.TriggerConfiguration, error)
	GetTriggerConfiguration(ctx context.Context, q *GetTriggerConfigurationQuery) (*types.TriggerConfiguration, error)
	UpdateTriggerConfiguration(ctx context.Context, triggerConfig *types.TriggerConfiguration) (*types.TriggerConfiguration, error)
	DeleteTriggerConfiguration(ctx context.Context, id string) error
	ListTriggerConfigurations(ctx context.Context, q *ListTriggerConfigurationsQuery) ([]*types.TriggerConfiguration, error)

	ListTriggerExecutions(ctx context.Context, q *ListTriggerExecutionsQuery) ([]*types.TriggerExecution, error)
	CreateTriggerExecution(ctx context.Context, execution *types.TriggerExecution) (*types.TriggerExecution, error)
	CreateTriggerExecutionUnlessRunning(ctx context.Context, execution *types.TriggerExecution) (*types.TriggerExecution, bool, error)
	FinishTriggerExecution(ctx context.Context, sessionID string, status types.TriggerExecutionStatus, message string) (*types.TriggerExecution, error)
	UpdateTriggerExecution(ctx context.Context, execution *types.TriggerExecution) (*types.TriggerExecution, error)
	ResetRunningExecutions(ctx context.Context) error

	// system settings
	GetSystemSettings(ctx context.Context) (*types.SystemSettings, error)
	GetEffectiveSystemSettings(ctx context.Context) (*types.SystemSettings, error)
	UpdateSystemSettings(ctx context.Context, req *types.SystemSettingsRequest) (*types.SystemSettings, error)
	// EnsureJWTSigningSecret stores candidate as the JWT signing secret unless
	// one is already stored, and returns the stored value. Concurrent callers
	// with different candidates all receive the same, first-written secret.
	EnsureJWTSigningSecret(ctx context.Context, candidate string) (string, error)

	// model seeding
	SeedModelsFromEnvironment(ctx context.Context) error

	// spec-driven tasks
	CreateSpecTask(ctx context.Context, task *types.SpecTask) error
	GetSpecTasksCount(ctx context.Context, query *GetSpecTasksCountQuery) (int64, error)
	GetSpecTask(ctx context.Context, id string) (*types.SpecTask, error)
	UpdateSpecTask(ctx context.Context, task *types.SpecTask) error
	UpdateSpecTaskFields(ctx context.Context, taskID string, updates map[string]any) error
	ApproveSpecTask(ctx context.Context, approval SpecTaskApproval) (*types.SpecTask, bool, error)
	RecordSpecTaskApprovalRetry(ctx context.Context, taskID, message string) error
	TransitionSpecTaskStatus(ctx context.Context, taskID string, fromStatuses []types.SpecTaskStatus, newStatus types.SpecTaskStatus, extraFields map[string]any) (bool, error)
	TransitionSpecTaskStatusWithinCapacity(ctx context.Context, taskID string, fromStatuses []types.SpecTaskStatus, newStatus types.SpecTaskStatus, settleSince time.Time, budget int) (claimed bool, capacityFull bool, err error)
	// SetPlanningSessionIDIfEmpty atomically claims a spec task's planning_session_id
	// slot. Returns true if this caller won the claim (row updated), false if another
	// caller had already set planning_session_id to a non-empty value. The single SQL
	// statement closes the TOCTOU window that a read-then-write guard leaves open and
	// is the primary defence against two concurrent StartSpecGeneration calls each
	// creating a session and spawning a dev container against the same workspace.
	SetPlanningSessionIDIfEmpty(ctx context.Context, taskID string, sessionID string) (bool, error)
	DeleteSpecTask(ctx context.Context, id string) error
	ListSpecTasks(ctx context.Context, filters *types.SpecTaskFilters) ([]*types.SpecTask, error)
	ListProjectLabels(ctx context.Context, projectID string) ([]string, error)
	AddSpecTaskLabel(ctx context.Context, taskID string, label string) error
	RemoveSpecTaskLabel(ctx context.Context, taskID string, label string) error
	SubscribeForTasks(ctx context.Context, filter *SpecTaskSubscriptionFilter, handler func(task *types.SpecTask) error) (pubsub.Subscription, error)

	// spec-driven task attachments (user-uploaded screenshots/documents)
	CreateSpecTaskAttachment(ctx context.Context, attachment *types.SpecTaskAttachment) error
	GetSpecTaskAttachment(ctx context.Context, id string) (*types.SpecTaskAttachment, error)
	UpdateSpecTaskAttachment(ctx context.Context, attachment *types.SpecTaskAttachment) error
	DeleteSpecTaskAttachment(ctx context.Context, id string) error
	ListSpecTaskAttachments(ctx context.Context, specTaskID string) ([]*types.SpecTaskAttachment, error)
	DeleteSpecTaskAttachmentsByTaskID(ctx context.Context, specTaskID string) error

	CreateSpecTaskPRProposal(ctx context.Context, proposal *types.SpecTaskPRProposal) error
	GetSpecTaskPRProposal(ctx context.Context, id string) (*types.SpecTaskPRProposal, error)
	ListSpecTaskPRProposals(ctx context.Context, filter *types.SpecTaskPRProposalFilter) ([]*types.SpecTaskPRProposal, error)
	UpdateSpecTaskPRProposal(ctx context.Context, proposal *types.SpecTaskPRProposal, fromStatuses ...types.SpecTaskPRProposalStatus) (bool, error)

	// spec-driven task work sessions
	CreateSpecTaskWorkSession(ctx context.Context, workSession *types.SpecTaskWorkSession) error
	GetSpecTaskWorkSession(ctx context.Context, id string) (*types.SpecTaskWorkSession, error)
	UpdateSpecTaskWorkSession(ctx context.Context, workSession *types.SpecTaskWorkSession) error
	DeleteSpecTaskWorkSession(ctx context.Context, id string) error
	ListSpecTaskWorkSessions(ctx context.Context, specTaskID string) ([]*types.SpecTaskWorkSession, error)
	ListWorkSessionsBySpecTask(ctx context.Context, specTaskID string, phase *types.SpecTaskPhase) ([]*types.SpecTaskWorkSession, error)
	GetSpecTaskWorkSessionByHelixSession(ctx context.Context, helixSessionID string) (*types.SpecTaskWorkSession, error)

	// spec-driven task zed threads
	CreateSpecTaskZedThread(ctx context.Context, zedThread *types.SpecTaskZedThread) error
	GetSpecTaskZedThread(ctx context.Context, id string) (*types.SpecTaskZedThread, error)
	GetSpecTaskZedThreadByWorkSession(ctx context.Context, workSessionID string) (*types.SpecTaskZedThread, error)
	GetSpecTaskZedThreadByZedThreadID(ctx context.Context, zedThreadID string) (*types.SpecTaskZedThread, error)
	UpdateSpecTaskZedThread(ctx context.Context, zedThread *types.SpecTaskZedThread) error
	DeleteSpecTaskZedThread(ctx context.Context, id string) error
	ListSpecTaskZedThreads(ctx context.Context, specTaskID string) ([]*types.SpecTaskZedThread, error)

	// spec-driven task implementation tasks
	CreateSpecTaskImplementationTask(ctx context.Context, implTask *types.SpecTaskImplementationTask) error
	GetSpecTaskImplementationTask(ctx context.Context, id string) (*types.SpecTaskImplementationTask, error)
	UpdateSpecTaskImplementationTask(ctx context.Context, implTask *types.SpecTaskImplementationTask) error
	DeleteSpecTaskImplementationTask(ctx context.Context, id string) error
	ListSpecTaskImplementationTasks(ctx context.Context, specTaskID string) ([]*types.SpecTaskImplementationTask, error)
	ParseAndCreateImplementationTasks(ctx context.Context, specTaskID string, implementationPlan string) ([]*types.SpecTaskImplementationTask, error)

	// spec-driven task design reviews
	CreateSpecTaskDesignReview(ctx context.Context, review *types.SpecTaskDesignReview) error
	GetSpecTaskDesignReview(ctx context.Context, id string) (*types.SpecTaskDesignReview, error)
	UpdateSpecTaskDesignReview(ctx context.Context, review *types.SpecTaskDesignReview) error
	UpdateSpecTaskDesignReviewDocument(ctx context.Context, reviewID, taskID string, reviewUpdates, taskUpdates map[string]any) error
	DeleteSpecTaskDesignReview(ctx context.Context, id string) error
	ListSpecTaskDesignReviews(ctx context.Context, specTaskID string) ([]types.SpecTaskDesignReview, error)
	GetLatestDesignReview(ctx context.Context, specTaskID string) (*types.SpecTaskDesignReview, error)

	// design review comments
	CreateSpecTaskDesignReviewComment(ctx context.Context, comment *types.SpecTaskDesignReviewComment) error
	GetSpecTaskDesignReviewComment(ctx context.Context, id string) (*types.SpecTaskDesignReviewComment, error)
	UpdateSpecTaskDesignReviewComment(ctx context.Context, comment *types.SpecTaskDesignReviewComment) error
	UpdateCommentAgentResponse(ctx context.Context, commentID string, agentResponse string, agentResponseAt *time.Time) error
	UpdateCommentResolved(ctx context.Context, commentID string, resolved bool, resolvedAt *time.Time, resolvedBy string, resolutionReason string) error
	DeleteSpecTaskDesignReviewComment(ctx context.Context, id string) error
	ListSpecTaskDesignReviewComments(ctx context.Context, reviewID string) ([]types.SpecTaskDesignReviewComment, error)
	ListUnresolvedComments(ctx context.Context, reviewID string) ([]types.SpecTaskDesignReviewComment, error)
	GetCommentByInteractionID(ctx context.Context, interactionID string) (*types.SpecTaskDesignReviewComment, error)
	GetCommentByRequestID(ctx context.Context, requestID string) (*types.SpecTaskDesignReviewComment, error)
	GetCommentByPromptID(ctx context.Context, promptID string) (*types.SpecTaskDesignReviewComment, error)
	GetUnresolvedCommentsForTask(ctx context.Context, specTaskID string) ([]types.SpecTaskDesignReviewComment, error)
	GetPendingCommentByPlanningSessionID(ctx context.Context, planningSessionID string) (*types.SpecTaskDesignReviewComment, error)
	GetNextQueuedCommentForSession(ctx context.Context, planningSessionID string) (*types.SpecTaskDesignReviewComment, error)
	IsCommentBeingProcessedForSession(ctx context.Context, planningSessionID string) (bool, error)
	GetSessionsWithPendingComments(ctx context.Context) ([]string, error)
	ResetStuckComments(ctx context.Context) (int64, error)

	// design review comment replies
	CreateSpecTaskDesignReviewCommentReply(ctx context.Context, reply *types.SpecTaskDesignReviewCommentReply) error
	GetSpecTaskDesignReviewCommentReply(ctx context.Context, id string) (*types.SpecTaskDesignReviewCommentReply, error)
	ListSpecTaskDesignReviewCommentReplies(ctx context.Context, commentID string) ([]types.SpecTaskDesignReviewCommentReply, error)

	// git push events
	CreateSpecTaskGitPushEvent(ctx context.Context, event *types.SpecTaskGitPushEvent) error
	GetSpecTaskGitPushEvent(ctx context.Context, id string) (*types.SpecTaskGitPushEvent, error)
	GetSpecTaskGitPushEventByCommit(ctx context.Context, specTaskID, commitHash string) (*types.SpecTaskGitPushEvent, error)
	UpdateSpecTaskGitPushEvent(ctx context.Context, event *types.SpecTaskGitPushEvent) error
	ListSpecTaskGitPushEvents(ctx context.Context, specTaskID string) ([]types.SpecTaskGitPushEvent, error)
	ListUnprocessedGitPushEvents(ctx context.Context) ([]types.SpecTaskGitPushEvent, error)

	// git repositories
	CreateGitRepository(ctx context.Context, repo *types.GitRepository) error
	GetGitRepository(ctx context.Context, id string) (*types.GitRepository, error)
	GetGitRepositoryByExternalURL(ctx context.Context, orgID, externalURL string) (*types.GitRepository, error)
	UpdateGitRepository(ctx context.Context, repo *types.GitRepository) error
	MarkGitRepositorySyncStarted(ctx context.Context, id string, startedAt time.Time) error
	SetGitRepositoryDefaultBranchIfUnchanged(ctx context.Context, id, expected, branch string) (bool, error)
	MarkGitRepositorySyncFinished(ctx context.Context, id string, finishedAt time.Time, syncErr string) error
	ClearStaleGitRepositorySync(ctx context.Context, id string, staleSince time.Time, syncErr string) error
	DeleteGitRepository(ctx context.Context, id string) error
	ListGitRepositories(ctx context.Context, request *types.ListGitRepositoriesRequest) ([]*types.GitRepository, error)
	CountGitRepositoriesByKoditRepoID(ctx context.Context, koditRepoID int64, excludeRepoID string) (int64, error)
	ListGitRepositoriesByKoditRepoID(ctx context.Context, koditRepoID int64) ([]*types.GitRepository, error)

	// Git pull request methods (Helix-hosted repositories)
	CreateGitPullRequest(ctx context.Context, pr *types.GitPullRequest) error
	GetGitPullRequest(ctx context.Context, repositoryID string, number int) (*types.GitPullRequest, error)
	ListGitPullRequests(ctx context.Context, repositoryID, state string) ([]*types.GitPullRequest, error)
	UpdateGitPullRequest(ctx context.Context, pr *types.GitPullRequest) error
	DeleteGitPullRequestsForRepository(ctx context.Context, repositoryID string) error

	// spec-driven task multi-session management
	CreateImplementationSessions(ctx context.Context, specTaskID string, config *types.SpecTaskImplementationSessionsCreateRequest) ([]*types.SpecTaskWorkSession, error)
	SpawnWorkSession(ctx context.Context, parentSessionID string, config *types.SpecTaskWorkSessionSpawnRequest) (*types.SpecTaskWorkSession, error)
	GetSpecTaskMultiSessionOverview(ctx context.Context, specTaskID string) (*types.SpecTaskMultiSessionOverviewResponse, error)
	GetSpecTaskProgress(ctx context.Context, specTaskID string) (*types.SpecTaskProgressResponse, error)
	UpdateSpecTaskZedInstance(ctx context.Context, specTaskID string, zedInstanceID string) error

	// SpecTask External Agent methods (per-SpecTask agents spanning multiple sessions)
	CreateSpecTaskExternalAgent(ctx context.Context, agent *types.SpecTaskExternalAgent) error
	GetSpecTaskExternalAgent(ctx context.Context, specTaskID string) (*types.SpecTaskExternalAgent, error)
	GetSpecTaskExternalAgentByID(ctx context.Context, agentID string) (*types.SpecTaskExternalAgent, error)
	UpdateSpecTaskExternalAgent(ctx context.Context, agent *types.SpecTaskExternalAgent) error
	DeleteSpecTaskExternalAgent(ctx context.Context, agentID string) error
	ListSpecTaskExternalAgents(ctx context.Context, userID string) ([]*types.SpecTaskExternalAgent, error)

	// Attention Event methods
	CreateAttentionEvent(ctx context.Context, event *types.AttentionEvent) (*types.AttentionEvent, error)
	ListAttentionEvents(ctx context.Context, userID, organizationID string, filters types.AttentionEventFilters) ([]*types.AttentionEvent, error)
	GetAttentionEvent(ctx context.Context, id string) (*types.AttentionEvent, error)
	UpdateAttentionEvent(ctx context.Context, id string, update *types.AttentionEventUpdateRequest) error
	BulkDismissAttentionEvents(ctx context.Context, userID, organizationID string) (int64, error)
	DismissAttentionEventsForTask(ctx context.Context, specTaskID string) (int64, error)
	DismissAttentionEventByKey(ctx context.Context, idempotencyKey string) error
	CleanupExpiredAttentionEvents(ctx context.Context, olderThan time.Duration) (int64, error)

	// Clone Group methods
	CreateCloneGroup(ctx context.Context, group *types.CloneGroup) (*types.CloneGroup, error)
	GetCloneGroup(ctx context.Context, id string) (*types.CloneGroup, error)
	ListCloneGroupsForTask(ctx context.Context, taskID string) ([]*types.CloneGroup, error)
	GetCloneGroupProgress(ctx context.Context, groupID string) (*types.CloneGroupProgress, error)
	ListReposWithoutProjects(ctx context.Context, organizationID, ownerID string) ([]*types.GitRepository, error)

	// Agent runner methods
	CreateAgentRunner(ctx context.Context, runnerID string) (*types.AgentRunner, error)
	GetAgentRunner(ctx context.Context, runnerID string) (*types.AgentRunner, error)
	UpdateAgentRunner(ctx context.Context, runner *types.AgentRunner) error
	UpdateAgentRunnerStatus(ctx context.Context, runnerID, status string) error
	UpdateAgentRunnerHeartbeat(ctx context.Context, runnerID string) error
	ListAgentRunners(ctx context.Context, query types.ListAgentRunnersQuery) ([]*types.AgentRunner, int64, error)
	DeleteAgentRunner(ctx context.Context, runnerID string) error
	CleanupStaleAgentRunners(ctx context.Context, staleThreshold time.Duration) (int64, error)
	GetOrCreateAgentRunner(ctx context.Context, runnerID string) (*types.AgentRunner, error)

	// Project methods
	CreateProject(ctx context.Context, project *types.Project) (*types.Project, error)
	GetProject(ctx context.Context, projectID string) (*types.Project, error)
	ListProjects(ctx context.Context, query *ListProjectsQuery) ([]*types.Project, error)
	GetProjectsCount(ctx context.Context, query *GetProjectsCountQuery) (int64, error)
	GetProjectCountsByOrganization(ctx context.Context, orgIDs []string) (map[string]int64, error)
	UpdateProject(ctx context.Context, project *types.Project) error
	DeleteProject(ctx context.Context, projectID string) error

	// Golden Docker cache build state, per project per sandbox
	ListGoldenBuilds(ctx context.Context, q *ListGoldenBuildsQuery) ([]*types.SandboxCacheState, error)
	GetGoldenBuild(ctx context.Context, projectID, sandboxID string) (*types.SandboxCacheState, error)
	UpdateGoldenBuild(ctx context.Context, projectID, sandboxID string, update func(*types.SandboxCacheState) bool) (*types.SandboxCacheState, error)
	DeleteGoldenBuilds(ctx context.Context, projectID string) error

	// Project artifacts
	CreateArtifact(ctx context.Context, artifact *types.Artifact, version *types.ArtifactVersion) error
	GetArtifact(ctx context.Context, artifactID string) (*types.Artifact, error)
	ListArtifacts(ctx context.Context, query *ListArtifactsQuery) ([]*types.Artifact, error)
	UpdateArtifact(ctx context.Context, artifact *types.Artifact, version *types.ArtifactVersion) error
	ListArtifactVersions(ctx context.Context, artifactID string) ([]*types.ArtifactVersion, error)
	DeleteArtifact(ctx context.Context, artifactID string) error

	// Durable Standard Webhooks endpoints, outbox events, and delivery attempts.
	CreateWebhookEndpoint(ctx context.Context, endpoint *types.WebhookEndpoint) error
	GetWebhookEndpoint(ctx context.Context, organizationID, endpointID string) (*types.WebhookEndpoint, error)
	ListWebhookEndpoints(ctx context.Context, organizationID string) ([]*types.WebhookEndpoint, error)
	UpdateWebhookEndpointConfig(ctx context.Context, endpoint *types.WebhookEndpoint) error
	RotateWebhookEndpointSecret(ctx context.Context, endpoint *types.WebhookEndpoint) error
	DisableWebhookEndpoint(ctx context.Context, organizationID, endpointID, reason, updatedBy string) error
	ListWebhookDeliveries(ctx context.Context, endpointID string, limit int) ([]*types.WebhookDelivery, error)
	GetWebhookDelivery(ctx context.Context, endpointID, deliveryID string) (*types.WebhookDelivery, error)
	GetWebhookEvent(ctx context.Context, eventID string) (*types.WebhookEvent, error)
	ClaimWebhookDeliveries(ctx context.Context, now, lockedUntil time.Time, limit int) ([]*types.WebhookDelivery, error)
	CompleteWebhookDelivery(ctx context.Context, update *WebhookDeliveryUpdate) error
	ReplayWebhookDelivery(ctx context.Context, endpointID, deliveryID string, now time.Time) error
	// EnqueueWebhookEvent records an event, and a delivery for each matching
	// endpoint, for state that isn't written in a store transaction of its own.
	EnqueueWebhookEvent(ctx context.Context, eventType, organizationID, projectID string, data any) error
	SetProjectPrimaryRepository(ctx context.Context, projectID string, repoID string) error
	AttachRepositoryToProject(ctx context.Context, projectID string, repoID string) error
	DetachRepositoryFromProject(ctx context.Context, projectID string, repoID string) error // NOTE: signature changed to include projectID
	GetProjectExploratorySession(ctx context.Context, projectID string) (*types.Session, error)

	// Project-Repository junction table methods (many-to-many relationship)
	CreateProjectRepository(ctx context.Context, projectID, repositoryID, organizationID string) error
	UpdateProjectRepository(ctx context.Context, pr *types.ProjectRepository) error
	DeleteProjectRepository(ctx context.Context, projectID, repositoryID string) error
	DeleteProjectRepositoriesByProject(ctx context.Context, projectID string) error
	DeleteProjectRepositoriesByRepository(ctx context.Context, repositoryID string) error
	ListProjectRepositories(ctx context.Context, q *types.ListProjectRepositoriesQuery) ([]*types.ProjectRepository, error)
	GetProjectsForRepository(ctx context.Context, repositoryID string) ([]string, error)
	GetRepositoriesForProject(ctx context.Context, projectID string) ([]string, error)
	GetRepositoriesCount(ctx context.Context, query *GetRepositoriesCountQuery) (int64, error)
	// IncrementProjectTaskNumber atomically increments NextTaskNumber and returns the new value
	// Used to assign unique task numbers for human-readable design doc paths
	// DEPRECATED: Use IncrementGlobalTaskNumber for new tasks
	IncrementProjectTaskNumber(ctx context.Context, projectID string) (int, error)

	// IncrementGlobalTaskNumber atomically increments the global task counter and returns the new value
	// Task numbers are unique across the entire deployment (not per-project)
	IncrementGlobalTaskNumber(ctx context.Context) (int, error)

	// Project Audit Log methods - append-only audit trail for project activity
	CreateProjectAuditLog(ctx context.Context, log *types.ProjectAuditLog) error
	ListProjectAuditLogs(ctx context.Context, filters *types.ProjectAuditLogFilters) (*types.ProjectAuditLogResponse, error)

	// RedeemIdentityAttestation records an attestation's jti as verified. It
	// returns false when the jti was already redeemed. Expired redemptions
	// are dropped on the way.
	RedeemIdentityAttestation(ctx context.Context, jti string, expiresAt time.Time) (bool, error)

	// Org Audit Log methods - append-only audit trail for Helix org activity
	CreateOrgAuditLog(ctx context.Context, log *types.OrgAuditLog) error
	ListOrgAuditLogs(ctx context.Context, filters *types.OrgAuditLogFilters) (*types.OrgAuditLogResponse, error)

	// Request Audit Event methods - append-only forensic record of API requests
	InsertRequestAuditEvents(ctx context.Context, events []*types.RequestAuditEvent) error
	ListRequestAuditEvents(ctx context.Context, filters *types.RequestAuditEventFilters) (*types.RequestAuditEventResponse, error)
	PruneRequestAuditEvents(ctx context.Context, before time.Time, batchSize int) (int64, error)

	// Sample Project methods
	CreateSampleProject(ctx context.Context, sample *types.SampleProject) (*types.SampleProject, error)
	GetSampleProject(ctx context.Context, id string) (*types.SampleProject, error)
	ListSampleProjects(ctx context.Context) ([]*types.SampleProject, error)
	DeleteSampleProject(ctx context.Context, id string) error

	// Zed Settings Override methods
	UpsertZedSettingsOverride(ctx context.Context, override *types.ZedSettingsOverride) error
	GetZedSettingsOverride(ctx context.Context, sessionID string) (*types.ZedSettingsOverride, error)
	DeleteZedSettingsOverride(ctx context.Context, sessionID string) error

	// Memory methods
	CreateMemory(ctx context.Context, memory *types.Memory) (*types.Memory, error)
	UpdateMemory(ctx context.Context, memory *types.Memory) (*types.Memory, error)
	DeleteMemory(ctx context.Context, memory *types.Memory) error
	ListMemories(ctx context.Context, q *types.ListMemoryRequest) ([]*types.Memory, error)

	// Evaluation suite methods
	CreateEvaluationSuite(ctx context.Context, suite *types.EvaluationSuite) (*types.EvaluationSuite, error)
	GetEvaluationSuite(ctx context.Context, id string) (*types.EvaluationSuite, error)
	UpdateEvaluationSuite(ctx context.Context, suite *types.EvaluationSuite) (*types.EvaluationSuite, error)
	ListEvaluationSuites(ctx context.Context, req *types.ListEvaluationSuitesRequest) ([]*types.EvaluationSuite, error)
	DeleteEvaluationSuite(ctx context.Context, id string) error

	// Evaluation run methods
	CreateEvaluationRun(ctx context.Context, run *types.EvaluationRun) (*types.EvaluationRun, error)
	GetEvaluationRun(ctx context.Context, id string) (*types.EvaluationRun, error)
	UpdateEvaluationRun(ctx context.Context, run *types.EvaluationRun) (*types.EvaluationRun, error)
	ListEvaluationRuns(ctx context.Context, req *types.ListEvaluationRunsRequest) ([]*types.EvaluationRun, error)
	DeleteEvaluationRun(ctx context.Context, id string) error

	// Sandbox host registry methods (hydra hosts running dev containers)
	RegisterSandboxInstance(ctx context.Context, instance *types.SandboxInstance) error
	UpdateSandboxHeartbeat(ctx context.Context, id string, req *types.SandboxHeartbeatRequest, defaultMaxSandboxes int) error
	GetSandboxInstance(ctx context.Context, id string) (*types.SandboxInstance, error)
	ListSandboxInstances(ctx context.Context) ([]*types.SandboxInstance, error)
	DeregisterSandboxInstance(ctx context.Context, id string) error
	UpdateSandboxInstanceStatus(ctx context.Context, id string, status string) error
	SetSandboxPlacementDisabled(ctx context.Context, id string, disabled bool) error
	SetSandboxPlacementDisabledByRunner(ctx context.Context, id string, disabled bool) error
	UpdateSandboxInstanceComputeState(ctx context.Context, id, computeState string) error
	UpdateSandboxInstanceProviderID(ctx context.Context, id, providerID string) error
	UpdateSandboxInstanceNetwork(ctx context.Context, id, ipAddress, hostname string, lastSeen time.Time) error
	MarkSandboxInstanceOfflineIfStale(ctx context.Context, id string, staleBefore time.Time) (int64, error)
	IncrementSandboxContainerCount(ctx context.Context, id string) error
	DecrementSandboxContainerCount(ctx context.Context, id string) error
	SetSandboxContainerCount(ctx context.Context, id string, count int) error
	BackfillSandboxMaxSandboxes(ctx context.Context, value int) (int64, error)
	ResetSandboxOnReconnect(ctx context.Context, id string) error
	GetSandboxInstancesOlderThanHeartbeat(ctx context.Context, olderThan time.Time) ([]*types.SandboxInstance, error)
	FindAvailableSandboxInstance(ctx context.Context, desktopType string, requiresDisplay bool) (*types.SandboxInstance, error)

	// User Sandbox methods (Sandboxes API — POST /organizations/{org}/sandboxes etc.)
	CreateSandbox(ctx context.Context, sandbox *types.Sandbox) (*types.Sandbox, error)
	GetSandbox(ctx context.Context, id string) (*types.Sandbox, error)
	GetSandboxBySession(ctx context.Context, sessionID string) (*types.Sandbox, error)
	ListSandboxes(ctx context.Context, q *ListSandboxesQuery) ([]*types.Sandbox, error)

	// Organization coding-agent harness policy
	ListOrgCodeAgentHarnesses(ctx context.Context, orgID string) ([]*types.OrgCodeAgentHarness, error)
	GetOrgCodeAgentHarness(ctx context.Context, orgID string, runtime types.CodeAgentRuntime) (*types.OrgCodeAgentHarness, error)
	UpsertOrgCodeAgentHarnesses(ctx context.Context, orgID string, actingUserID string, updates []types.OrgCodeAgentHarnessUpdate) ([]*types.OrgCodeAgentHarness, error)
	UpdateSandbox(ctx context.Context, sandbox *types.Sandbox) (*types.Sandbox, error)
	UpdateSandboxDetails(ctx context.Context, sandbox *types.Sandbox) (*types.Sandbox, error)
	SetSandboxStatus(ctx context.Context, id string, status types.SandboxStatus, message string) error
	ChargeSandbox(ctx context.Context, charge SandboxCharge) (insufficient bool, err error)
	SetRunningSandboxesBillingLastChargedAt(ctx context.Context, chargedAt time.Time) error
	SetSandboxContainer(ctx context.Context, id string, hostDeviceID, containerID string) error
	SetSandboxResources(ctx context.Context, id string, vcpus, memoryMB int) error
	DeleteSandbox(ctx context.Context, id string) error
	ListExpiredSandboxes(ctx context.Context, now time.Time) ([]*types.Sandbox, error)
	ListStoppedNonPersistentSandboxes(ctx context.Context, before time.Time) ([]*types.Sandbox, error)
	// SumSandboxCharges totals the absolute credit amount of every wallet
	// transaction tagged with this sandbox id. Returned in credits.
	SumSandboxCharges(ctx context.Context, sandboxID string) (float64, error)

	// Disk usage history methods
	CreateDiskUsageHistory(ctx context.Context, history *types.DiskUsageHistory) error
	GetDiskUsageHistory(ctx context.Context, sandboxID string, since time.Time) ([]*types.DiskUsageHistory, error)
	DeleteOldDiskUsageHistory(ctx context.Context, olderThan time.Time) (int64, error)

	// Prompt history methods (for cross-device sync)
	CreatePromptHistoryEntry(ctx context.Context, entry *types.PromptHistoryEntry) error
	CreatePromptHistoryEntryIfAbsent(ctx context.Context, entry *types.PromptHistoryEntry) (bool, error)
	SyncPromptHistory(ctx context.Context, userID string, provenance types.TurnProvenance, req *types.PromptHistorySyncRequest) (*types.PromptHistorySyncResponse, error)
	ListPromptHistory(ctx context.Context, req *types.PromptHistoryListRequest) (*types.PromptHistoryListResponse, error)
	GetPromptHistoryEntry(ctx context.Context, id string) (*types.PromptHistoryEntry, error)
	GetNextPendingPrompt(ctx context.Context, sessionID string) (*types.PromptHistoryEntry, error)
	GetAnyPendingPrompt(ctx context.Context, sessionID string) (*types.PromptHistoryEntry, error)
	GetNextInterruptPrompt(ctx context.Context, sessionID string) (*types.PromptHistoryEntry, error)
	GetNextSteerPrompt(ctx context.Context, sessionID string) (*types.PromptHistoryEntry, error)
	ListPromptHistoryBySpecTask(ctx context.Context, specTaskID string) ([]*types.PromptHistoryEntry, error)
	ListPromptHistoryBySession(ctx context.Context, sessionID string) ([]*types.PromptHistoryEntry, error)
	GetLatestActivationPromptHistoryEntry(ctx context.Context, sessionID string) (*types.PromptHistoryEntry, error)
	MarkPromptAsPending(ctx context.Context, promptID string) error
	RecoverProviderPrompt(ctx context.Context, sessionID, promptID string, now, nextCheckAt time.Time, maxAttempts int) (bool, error)
	RecoverFailedPrompt(ctx context.Context, sessionID, promptID, interactionID string) (bool, error)
	// RevertPromptToPending returns a claimed prompt to the queue after a
	// busy-defer, without charging the retry budget. See the implementation.
	RevertPromptToPending(ctx context.Context, promptID string) error
	MarkPromptAsSent(ctx context.Context, promptID string) error
	// MarkPromptAsFailed records the failure reason and bumps retry_count + next_retry_at
	// for exponential backoff. errorMsg is shown to the user in the UI; pass err.Error()
	// from whatever produced the failure. Truncated to 500 chars by the implementation.
	MarkPromptAsFailed(ctx context.Context, promptID string, errorMsg string) error
	// MarkPromptAsCrashed records the failure reason but pins next_retry_at far in the
	// future so the auto-retry loop never picks the prompt back up. Used for terminal
	// errors that no number of retries can recover from (e.g. the Claude Agent process
	// inside Zed exited and Helix has no way to respawn it without the user creating a
	// fresh thread). The frontend recognises this state and offers a manual Restart
	// action which calls ResetCrashedPromptsForSession to undo it.
	MarkPromptAsCrashed(ctx context.Context, promptID string, errorMsg string) error
	// ResetCrashedPromptsForSession finds every prompt for sessionID whose status is
	// 'failed' and whose next_retry_at is the far-future sentinel set by
	// MarkPromptAsCrashed, and resets them to status='pending' with retry_count=0,
	// next_retry_at=NULL, error_message=''. Returns the number of prompts reset.
	// Called when the user clicks Restart after a Claude Agent crash.
	ResetCrashedPromptsForSession(ctx context.Context, sessionID string) (int, error)
	// ReconcileStuckSendingPrompts finds prompt_history_entries that are stuck in
	// 'sending' state (the in-memory link from interaction → prompt was lost
	// before MarkPromptAsSent fired — historically caused by API restart or any
	// of the dispatch-failure paths that orphaned the mapping) and marks them
	// 'sent' if their associated interaction has reached state='complete'. Called
	// once at server startup as a one-shot janitor; idempotent and safe to re-run.
	// Returns the number of prompts reconciled.
	ReconcileStuckSendingPrompts(ctx context.Context) (int, error)
	// RequeueBouncedPrompt marks an exact in-flight prompt as failed so it can retry.
	RequeueBouncedPrompt(ctx context.Context, promptID string) error
	// ClaimPromptForSending atomically transitions a prompt from pending/failed→sending.
	// Returns true if this caller won the claim (rows affected > 0). If false, another
	// goroutine already claimed it and the caller must not send the prompt.
	ClaimPromptForSending(ctx context.Context, promptID string) (bool, error)
	DeletePromptHistoryEntry(ctx context.Context, id string) error
	UnifiedSearch(ctx context.Context, userID string, req *types.UnifiedSearchRequest) (*types.UnifiedSearchResponse, error)

	// ResourceSearch - fast concurrent search across multiple resource types
	ResourceSearch(ctx context.Context, req *types.ResourceSearchRequest) (*types.ResourceSearchResponse, error)

	// Claude subscription methods
	CreateClaudeSubscription(ctx context.Context, sub *types.ClaudeSubscription) (*types.ClaudeSubscription, error)
	GetClaudeSubscription(ctx context.Context, id string) (*types.ClaudeSubscription, error)
	GetClaudeSubscriptionForOwner(ctx context.Context, ownerID string, ownerType types.OwnerType) (*types.ClaudeSubscription, error)
	UpdateClaudeSubscription(ctx context.Context, sub *types.ClaudeSubscription) (*types.ClaudeSubscription, error)
	UpdateClaudeSubscriptionDelegation(ctx context.Context, id string, orgIDs []string, replaceExisting bool) (*types.ClaudeSubscription, error)
	UpdateClaudeSubscriptionCredentialsIfNewer(ctx context.Context, id, encryptedCredentials string, expiresAt, refreshTokenExpiresAt, refreshedAt time.Time) (bool, error)
	UpdateClaudeSubscriptionStatus(ctx context.Context, sub *types.ClaudeSubscription) error
	DeleteClaudeSubscription(ctx context.Context, id string) error
	ListClaudeSubscriptions(ctx context.Context, ownerID string) ([]*types.ClaudeSubscription, error)
	GetDelegatedClaudeSubscriptionForOrg(ctx context.Context, orgID string) (*types.ClaudeSubscription, error)
	GetEffectiveClaudeSubscription(ctx context.Context, userID, orgID string) (*types.ClaudeSubscription, error)
	GetSessionClaudeSubscription(ctx context.Context, session *types.Session) (*types.ClaudeSubscription, error)
	CreateCodexSubscription(ctx context.Context, sub *types.CodexSubscription) (*types.CodexSubscription, error)
	GetCodexSubscription(ctx context.Context, id string) (*types.CodexSubscription, error)
	GetCodexSubscriptionForOwner(ctx context.Context, ownerID string, ownerType types.OwnerType) (*types.CodexSubscription, error)
	UpdateCodexSubscription(ctx context.Context, sub *types.CodexSubscription) (*types.CodexSubscription, error)
	UpdateCodexSubscriptionCredentialsIfNewer(ctx context.Context, id, encryptedCredentials, accountID string, refreshedAt time.Time) (bool, error)
	UpdateCodexSubscriptionIdentity(ctx context.Context, id, accountEmail, accountDisplayName, planType, accountID string) error
	DeleteCodexSubscription(ctx context.Context, id string) error
	ListCodexSubscriptions(ctx context.Context, ownerID string) ([]*types.CodexSubscription, error)
	GetEffectiveCodexSubscription(ctx context.Context, userID, orgID string) (*types.CodexSubscription, error)

	ReplaceAntigravitySubscription(ctx context.Context, sub *types.AntigravitySubscription) (*types.AntigravitySubscription, error)
	GetAntigravitySubscription(ctx context.Context, id string) (*types.AntigravitySubscription, error)
	GetAntigravitySubscriptionForOwner(ctx context.Context, ownerID string, ownerType types.OwnerType) (*types.AntigravitySubscription, error)
	UpdateAntigravitySubscriptionCredentialsIfNewer(ctx context.Context, id, encryptedCredentials string, capturedAt time.Time) (bool, error)
	SetAntigravitySubscriptionStatus(ctx context.Context, id, status string) error
	DeleteAntigravitySubscription(ctx context.Context, id string) error
	ListAntigravitySubscriptions(ctx context.Context, ownerID string) ([]*types.AntigravitySubscription, error)
	GetEffectiveAntigravitySubscription(ctx context.Context, userID, orgID string) (*types.AntigravitySubscription, error)

	// VHost routes — hostname → routable target (project web service or sandbox preview).
	CreateVHostRoute(ctx context.Context, r *types.VHostRoute) error
	GetVHostRouteByHostname(ctx context.Context, hostname string) (*types.VHostRoute, error)
	GetVHostRouteByID(ctx context.Context, id string) (*types.VHostRoute, error)
	ListVHostRoutesByTarget(ctx context.Context, kind types.VHostTargetKind, targetID string) ([]*types.VHostRoute, error)
	DeleteVHostRoute(ctx context.Context, id string) error
	DeleteVHostRoutesByTarget(ctx context.Context, kind types.VHostTargetKind, targetID string) error
	RotateVHostRouteHostname(ctx context.Context, id, newHostname string) error
	MarkVHostRouteVerified(ctx context.Context, id string) error

	// Project web service state and deploy history.
	UpsertProjectWebServiceState(ctx context.Context, state *types.ProjectWebServiceState) error
	GetProjectWebServiceState(ctx context.Context, projectID string) (*types.ProjectWebServiceState, error)
	SetActiveWebServiceSandbox(ctx context.Context, projectID, sandboxID string) error
	SetWebServiceHostDeviceID(ctx context.Context, projectID, hostDeviceID string) error
	CreateWebServiceDeploy(ctx context.Context, d *types.WebServiceDeploy) error
	UpdateWebServiceDeploy(ctx context.Context, id string, updates map[string]interface{}) error
	ListWebServiceDeploys(ctx context.Context, projectID string, limit int) ([]*types.WebServiceDeploy, error)
	FailInFlightWebServiceDeploys(ctx context.Context) (int64, error)
	ListEnabledWebServiceProjectsByRepo(ctx context.Context, repoID string) ([]*types.Project, error)
	ListActiveWebServices(ctx context.Context) ([]*types.ProjectWebServiceState, error)
	ListPendingVHostRoutes(ctx context.Context, limit int) ([]*types.VHostRoute, error)

	// Web search page cache, shared across organizations (public content).
	GetWebPage(ctx context.Context, url string) (*types.WebPage, error)
	UpsertWebPage(ctx context.Context, page *types.WebPage) error
}

type SpecTaskApproval struct {
	TaskID         string
	ReviewID       string
	ApprovedBy     string
	OverallComment string
	ApprovedAt     time.Time
	QueuedBy       types.TurnProvenance
}

// SecretIntakeStore owns the atomic persistence operations used by secret intake.
// The API and MCP layers never receive a database handle.
type SecretIntakeStore interface {
	CreateSecretIntake(context.Context, *types.SecretIntake) error
	GetSecretIntake(context.Context, string, string) (*types.SecretIntake, error)
	GetSecretIntakeByFlow(context.Context, string, time.Time) (*types.SecretIntake, error)
	RedeemSecretIntakeInvitation(context.Context, string, string, string, string, time.Time, time.Time) (bool, error)
	SubmitSecretIntake(context.Context, string, string, string, time.Time, time.Time) (bool, error)
	RevokeSecretIntake(context.Context, string, string) error
	TakeSecretIntake(context.Context, string, string, time.Time) (string, error)
	ReapExpiredSecretIntakes(context.Context, time.Time) error
}

// SessionSecretRequestStore owns atomic persistence for in-chat session secret
// requests created by agents via request_secret and consumed once via consume_secret.
type SessionSecretRequestStore interface {
	CreateSessionSecretRequest(context.Context, *types.SessionSecretRequest) error
	ListSessionSecretRequests(context.Context, string) ([]*types.SessionSecretRequest, error)
	GetSessionSecretRequest(context.Context, string, string) (*types.SessionSecretRequest, error)
	SubmitSessionSecretRequest(context.Context, string, string, string, time.Time, time.Time) (bool, error)
	RevertSessionSecretRequestSubmission(context.Context, string, string, time.Time) error
	CancelSessionSecretRequest(context.Context, string, string, time.Time) (bool, error)
	TakeSessionSecretRequest(context.Context, string, string, time.Time, func(cipher string) error) (*types.SessionSecretRequest, string, error)
	ReapExpiredSessionSecretRequests(context.Context, time.Time) error
}
