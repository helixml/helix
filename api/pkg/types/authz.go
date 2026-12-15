package types

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

/*

- Organization is the top level entity in the hierarchy.
- Users join the organization through OrganizationMembership and are assigned a role, either owner or member.
- Owners can create teams within organization.
- Teams can have multiple members and multiple roles (roles provide permissions to resources)
- Members of a team example:
	1. User1 has Read role - can see and access most of the resources
	2. User2 has Write role - can see and access most of the resources, update and delete apps
	3. User3 has Admin role - can see and access all resources, invite new members

- Users grant access to Apps using AccessGrant. You can create many instances of AccessGrant for multiple
  users and teams. Each instance can have different roles.
*/

type Organization struct {
	ID          string                   `gorm:"primaryKey" json:"id"`
	CreatedAt   time.Time                `json:"created_at"`
	UpdatedAt   time.Time                `json:"updated_at"`
	DeletedAt   gorm.DeletedAt           `gorm:"index" json:"deleted_at"`
	Name        string                   `json:"name" gorm:"uniqueIndex"`
	DisplayName string                   `json:"display_name"`
	Owner       string                   `json:"owner"`                                                           // Who created the org
	Teams       []Team                   `json:"teams" gorm:"constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`       // Teams in the organization
	Memberships []OrganizationMembership `json:"memberships" gorm:"constraint:OnUpdate:CASCADE,OnDelete:CASCADE"` // Memberships in the organization
	Roles       []Role                   `json:"roles" gorm:"constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`       // Roles in the organization

	Member       bool `json:"member" gorm:"-"`        // Whether the current user is a member of the organization
	ProjectCount int  `json:"project_count" gorm:"-"` // Number of projects in the organization
	// ViewerRole is the requesting user's role in this organization, filled in
	// per request by GET /api/v1/organizations from the caller's own
	// memberships. Empty when the caller is not a member (an admin viewing an
	// org they don't belong to). Never persisted.
	ViewerRole OrganizationRole `json:"viewer_role,omitempty" gorm:"-"`

	// AutoJoinDomain - if set, users logging in via OIDC with this email domain are automatically added as members
	// Note: Uniqueness is enforced in application code (updateOrganization handler) rather than DB constraint
	// because empty strings would conflict with each other in a unique index
	AutoJoinDomain string `json:"auto_join_domain" gorm:"size:255"`

	// Guidelines for AI agents - style guides, conventions, and instructions that apply to all projects
	Guidelines          string    `json:"guidelines" gorm:"type:text"`
	GuidelinesVersion   int       `json:"guidelines_version" gorm:"default:0"`            // Incremented on each update
	GuidelinesUpdatedAt time.Time `json:"guidelines_updated_at"`                          // When guidelines were last updated
	GuidelinesUpdatedBy string    `json:"guidelines_updated_by" gorm:"type:varchar(255)"` // User ID who last updated guidelines
}

type Team struct {
	ID             string           `gorm:"primaryKey" json:"id"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	DeletedAt      gorm.DeletedAt   `gorm:"index" json:"deleted_at"`
	OrganizationID string           `json:"organization_id" gorm:"index"`
	Name           string           `json:"name"`
	Memberships    []TeamMembership `json:"memberships" gorm:"constraint:OnUpdate:CASCADE,OnDelete:CASCADE"` // Memberships in the team
}

// OrganizationMembership - organization membership is simple, once added, the user is either an owner or a member
type OrganizationMembership struct {
	UserID         string `json:"user_id" yaml:"user_id" gorm:"primaryKey"` // composite key
	OrganizationID string `json:"organization_id" yaml:"organization_id" gorm:"primaryKey"`

	CreatedAt time.Time `json:"created_at" yaml:"created_at"`
	UpdatedAt time.Time `json:"updated_at" yaml:"updated_at"`

	// Role - the role of the user in the organization (owner or member)
	Role OrganizationRole `json:"role" yaml:"role"`
	User User             `json:"user" yaml:"user"`

	// Online is true when the member has authenticated against the API within
	// PresenceOnlineWindow. Computed by the members list, never persisted.
	Online bool `json:"online" yaml:"-" gorm:"-"`
}

// PresenceOnlineWindow is how recently a user must have authenticated to be
// shown as online. It must exceed the auth middleware's last_seen_at write
// throttle, otherwise a continuously active user flickers offline between
// writes.
const PresenceOnlineWindow = 3 * time.Minute

// IsUserOnline reports whether the user authenticated within PresenceOnlineWindow of now.
func IsUserOnline(user *User, now time.Time) bool {
	if user == nil || user.LastSeenAt == nil {
		return false
	}
	return now.Sub(*user.LastSeenAt) < PresenceOnlineWindow
}

type AddOrganizationMemberRequest struct {
	UserReference string           `json:"user_reference"` // Either user ID or user email
	Role          OrganizationRole `json:"role"`

	// AppID + GrantRoles are optional and only meaningful when the
	// request creates an invitation (because the email doesn't match an
	// existing user). They tell the server which app to attach the
	// invitation to, so the access grant can be materialised when the
	// invitee accepts. When set, the invitation will also be filtered
	// to this app in the access-management list.
	AppID      string   `json:"app_id,omitempty"`
	GrantRoles []string `json:"grant_roles,omitempty"`
}

// OrganizationInvitation - pending invitation for someone who is not yet a
// Helix user. The invitation is consumed at registration time, creating an
// OrganizationMembership with the recorded role and (optionally) an
// AccessGrant on the resource the invitation was sent from.
type OrganizationInvitation struct {
	ID             string           `json:"id" gorm:"primaryKey"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	OrganizationID string           `json:"organization_id" gorm:"index;not null"`
	Email          string           `json:"email" gorm:"index;not null"` // Normalised to lowercase
	Role           OrganizationRole `json:"role"`
	InvitedBy      string           `json:"invited_by"` // User ID of the inviter

	// AppID + GrantRoles record the optional access-grant context. When an
	// invitation is sent from a project/app's access management dialog,
	// we store the resource id and the role names the inviter chose, so
	// that consuming the invitation at register time can also materialise
	// the access grant — the invitee then shows up in the project access
	// list immediately, exactly as if they had been added directly.
	// Despite the name, AppID is a generic resource ID: the shared access
	// dialog passes an app, project (prj_…) or repository ID. Pending
	// invitations are unique per (organization, email, app_id).
	AppID      string         `json:"app_id,omitempty" gorm:"index"`
	GrantRoles pq.StringArray `json:"grant_roles,omitempty" gorm:"type:text[];default:'{}'"`

	// TokenHash is the SHA-256 of the invitation's secret token. The token
	// itself is only ever put in the invite link (sent to Email, or handed
	// to an org owner) and is what proves the holder received it; the ID
	// alone, which org members can see, is not enough to accept.
	TokenHash string `json:"-"`
	// Token is the plaintext token, set only on the value returned when it
	// is (re)generated. Never persisted or serialised.
	Token string `json:"-" gorm:"-"`
}

// AddOrganizationMemberResponse covers both the immediate-membership and
// invitation-created paths so the frontend can distinguish them.
type AddOrganizationMemberResponse struct {
	Membership *OrganizationMembership `json:"membership,omitempty"`
	Invitation *OrganizationInvitation `json:"invitation,omitempty"`
	// Invited is true when no user exists yet and an invitation row was
	// created instead of a membership.
	Invited bool `json:"invited"`
}

// PublicInvitationInfo is the minimal, unauthenticated payload the
// invitation-accept page reads to pre-fill the registration form. We
// expose just the email (which the recipient already knows since the
// invitation arrived in their inbox) and the org's display name (used
// for "Join {OrgName}" framing). The invitation ID functions as the
// secret — same threat model as a password-reset token.
type PublicInvitationInfo struct {
	ID                      string `json:"id"`
	Email                   string `json:"email"`
	OrganizationName        string `json:"organization_name"`
	OrganizationDisplayName string `json:"organization_display_name"`
}

// OrgUserLookupResponse — returned by GET /organizations/{id}/users/lookup.
// Powers the invite UI so it can show the right call-to-action ("Send
// invitation" vs "Add to org" vs "Add to project") without first calling
// the membership endpoint and observing which branch the server took.
// We deliberately return only the bare minimum (id + display name) when a
// user exists, never the full User row, to avoid leaking PII to org owners
// who happen to know any email address.
type OrgUserLookupResponse struct {
	Email    string `json:"email"`
	Exists   bool   `json:"exists"`    // a Helix user account exists with this email
	IsMember bool   `json:"is_member"` // user is also a member of the queried org
	// EmailVerified — the existing account has been shown to own the address.
	// Adding by email only adds such an account; otherwise it is invited.
	EmailVerified bool `json:"email_verified"`
	// IsInvited — a pending invitation exists for this email in the queried
	// org. Used by the invite UI to disable the "Send invitation" button so
	// admins don't accidentally double-invite.
	IsInvited    bool   `json:"is_invited"`
	InvitationID string `json:"invitation_id,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	FullName     string `json:"full_name,omitempty"`
}

type AddTeamMemberRequest struct {
	UserReference string `json:"user_reference"` // Either user ID or user email
}

type UpdateOrganizationMemberRequest struct {
	Role OrganizationRole `json:"role"`
}

type OrganizationRole string

const (
	OrganizationRoleOwner  OrganizationRole = "owner"  // Has full administrative access to the entire organization.
	OrganizationRoleMember OrganizationRole = "member" // Can see every member and team in the organization and can create new apps
)

// Role - a role is a collection of permissions that can be assigned to a user or team.
// Roles are defined within an organization and can be used across teams.
type Role struct {
	ID             string    `json:"id" yaml:"id" gorm:"primaryKey"`
	CreatedAt      time.Time `json:"created_at" yaml:"created_at"`
	UpdatedAt      time.Time `json:"updated_at" yaml:"updated_at"`
	OrganizationID string    `json:"organization_id" yaml:"organization_id" gorm:"index"`
	Name           string    `json:"name" yaml:"name"`
	Description    string    `json:"description" yaml:"description"`
	Config         Config    `json:"config" yaml:"config"`
}

type TeamMembership struct {
	UserID string `json:"user_id" yaml:"user_id" gorm:"primaryKey"` // composite key
	TeamID string `json:"team_id" yaml:"team_id" gorm:"primaryKey"`

	OrganizationID string `json:"organization_id" yaml:"organization_id" gorm:"index"`

	CreatedAt time.Time `json:"created_at" yaml:"created_at"`
	UpdatedAt time.Time `json:"updated_at" yaml:"updated_at"`

	// extra data fields (optional)
	User User `json:"user,omitempty" yaml:"user,omitempty"`
	Team Team `json:"team,omitempty" yaml:"team,omitempty"`
}

type AuthProvider string

const (
	AuthProviderRegular AuthProvider = "regular" // Embedded in Helix, no external dependencies
	AuthProviderOIDC    AuthProvider = "oidc"
	// AuthProviderService is a non-human account an admin creates for an
	// orchestrator (POST /admin/service-accounts). It has no password and no
	// IdP identity, so it can only act through the API keys minted for it.
	AuthProviderService AuthProvider = "service"
	// TODO: oauth github, google, etc
)

type User struct {
	ID        string         `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"deleted_at"`

	// Token is the credential the current request authenticated with. It is
	// request state only: never stored on the user row and never serialized,
	// because user records are embedded in responses other users read (team
	// members, grants, project and agent owners). /auth/user returns the
	// caller's own token through UserResponse.
	Token string `json:"-" gorm:"-"`
	// none, runner. keycloak, api_key
	TokenType TokenType `json:"token_type"`
	// if the ID of the user is contained in the env setting
	Admin bool `json:"admin"`
	// APIKeyType is the type of the API key this request authenticated with, when
	// it authenticated with one. Carried so the auth middleware can apply the
	// per-type restrictions (app keys: chat paths only; embed keys: one spec task).
	APIKeyType APIKeyType `json:"api_key_type" gorm:"-"`
	// APIKeyName is the name of that API key, for usage logs.
	APIKeyName string `json:"-" gorm:"-"`
	// EmbedInteractive: an embed key that may drive its bound session's desktop.
	EmbedInteractive bool `json:"embed_interactive,omitempty" gorm:"-"`
	// if the token is associated with an app
	AppID          string `json:"app_id"`
	ProjectID      string `json:"project_id" gorm:"-"`      // When running in Helix Code sandbox
	SpecTaskID     string `json:"spec_task_id" gorm:"-"`    // When running in Helix Code sandbox
	SessionID      string `json:"session_id" gorm:"-"`      // Session this API key is scoped to (ephemeral keys)
	OrganizationID string `json:"organization_id" gorm:"-"` // Organization this API key is scoped to (ephemeral keys)
	// TaskConfined: the key reaches only its spec task (SpecTaskID) and that
	// task's sessions (ApiKey.TaskConfined).
	TaskConfined bool `json:"task_confined,omitempty" gorm:"-"`
	// RunnerID is the runner a per-runner token is bound to. Empty for the
	// shared runner token and for every non-runner credential.
	RunnerID string `json:"runner_id,omitempty" gorm:"-"`
	// RunnerTokenID is the id of the per-runner token the request used, so
	// what it opened (RevDial tunnels) can be cut when it is revoked.
	RunnerTokenID string `json:"-" gorm:"-"`
	// these are set by the keycloak user based on the token
	// if it's an app token - the keycloak user is loaded from the owner of the app
	// if it's a runner token - these values will be empty
	Type     OwnerType `json:"type"`
	Email    string    `json:"email"`
	Username string    `json:"username"`
	FullName string    `json:"full_name"`

	// GitCommitName and GitCommitEmail override the account identity for commits.
	// Empty values inherit FullName/Username and Email respectively.
	GitCommitName  string `json:"git_commit_name"`
	GitCommitEmail string `json:"git_commit_email"`
	// PRFooterTemplate is nullable so nil can inherit the Helix default while an
	// explicit empty string disables the footer.
	PRFooterTemplate *string `json:"pr_footer_template" gorm:"type:text"`

	AuthProvider AuthProvider `json:"auth_provider"`

	// EmailVerified records that the account's owner has been shown to control
	// Email: the identity provider asserted email_verified, an admin created the
	// account, or the owner used a link sent to the address (invitation,
	// password reset). A password sign-up proves nothing, so it is false until
	// then. Resolving an account by email for a grant (adding an org or team
	// member) requires it; anything else would hand the grant to whoever
	// registered the address first.
	EmailVerified bool `json:"email_verified"`

	// OIDCSubject is the identity provider's subject this account is signed in
	// with. For accounts created by SSO it equals ID; for an account created
	// another way and later linked to an SSO identity by its verified email,
	// it records that link so later sign-ins resolve by subject.
	OIDCSubject string `json:"oidc_subject,omitempty" gorm:"column:oidc_subject;index"`

	Password           string `json:"-" gorm:"-"`           // Temporary field for password input, not persisted
	PasswordHash       []byte `json:"-"`                    // bcrypt hash of the password
	MustChangePassword bool   `json:"must_change_password"` // if the user must change their password

	SB          bool `json:"sb"`
	Deactivated bool `json:"deactivated"`

	// DesktopIdentity marks the single account that Helix Desktop's
	// auto-login (DESKTOP_AUTO_LOGIN_SECRET) signs in as. The desktop flow
	// never signs in as, or promotes, any other account.
	DesktopIdentity bool `json:"desktop_identity,omitempty" gorm:"index"`

	OnboardingCompleted   bool      `json:"onboarding_completed"`
	OnboardingCompletedAt time.Time `json:"onboarding_completed_at"`

	Waitlisted bool `json:"waitlisted"`

	// Trial intent stashed by admin before the user has created their first org.
	// Consumed by wallet creation on first owned org, then cleared.
	TrialDaysOnFirstOrg    *int     `json:"trial_days_on_first_org,omitempty"`
	TrialCreditsOnFirstOrg *float64 `json:"trial_credits_on_first_org,omitempty"`

	// PlanOnFirstOrg, when set ("pro"), grants a paid plan override to the
	// user's first owned org's wallet on creation — admin "Activate" with a
	// paid (non-Stripe) plan for a user who has no org yet. Consumed alongside
	// the trial intent, then cleared.
	PlanOnFirstOrg *string `json:"plan_on_first_org,omitempty"`

	// PendingAdminCreditsOnFirstOrg holds credits stashed by admin via the
	// /admin/users/{id}/credits endpoint when the user has no owned org yet.
	// Consumed by consumeUserAdminCredits on first owned org, then cleared.
	// Kept separate from TrialCreditsOnFirstOrg so admins can comp credits
	// without entangling the grant with trial-state UI or revocation flows.
	PendingAdminCreditsOnFirstOrg *float64 `json:"pending_admin_credits_on_first_org,omitempty"`

	// Transient trial-display fields populated by the admin users list when
	// ?include=trial is set. Not persisted (gorm:"-") and not emitted unless
	// explicitly populated (json:"...,omitempty").
	TrialStatus string `json:"trial_status,omitempty" gorm:"-"`
	TrialOrgID  string `json:"trial_org_id,omitempty" gorm:"-"`
	TrialEndsAt *int64 `json:"trial_ends_at,omitempty" gorm:"-"`

	// LastSeenAt is the most recent time the user authenticated against the API.
	// Updated (throttled) from auth middleware so the column isn't hammered on every request.
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`

	// AlphaFeatures lists feature flags granted to this user.
	// Granted per-user via SQL (no deploy).
	AlphaFeatures pq.StringArray `gorm:"type:text[];default:'{}'" json:"alpha_features"`
}

// AccountAccessDenied says why an account may not use the API. Its text is
// shown to the caller as is.
type AccountAccessDenied string

func (e AccountAccessDenied) Error() string { return string(e) }

const (
	ErrAccountWaitlisted  AccountAccessDenied = "Account is waiting for approval"
	ErrAccountDeactivated AccountAccessDenied = "Account is deactivated"
	ErrAccountDeleted     AccountAccessDenied = "Account has been deleted"
)

// AccountAccessError reports why this account may not use the API, or nil
// when it may. It is the single account-state policy for every credential
// that acts as a user: session cookies, user tokens and API keys of any type
// (the key carries its owner's state). Runner and other system identities
// have none of these flags set and pass.
func (u *User) AccountAccessError() error {
	switch {
	case u == nil:
		return nil
	case u.DeletedAt.Valid:
		return ErrAccountDeleted
	case u.Deactivated:
		return ErrAccountDeactivated
	case u.Waitlisted:
		return ErrAccountWaitlisted
	}
	return nil
}

// IsHumanCredential reports whether the request authenticated as a person: a
// browser session, an OIDC token, or a personal or org API key. Agent-bound
// keys (ApiKey.IsAgentBound), runner tokens and other system identities are
// not human.
func (u *User) IsHumanCredential() bool {
	if u == nil {
		return false
	}
	switch u.TokenType {
	case TokenTypeOIDC, TokenTypeSession:
		return true
	case TokenTypeAPIKey:
		key := ApiKey{Type: u.APIKeyType, SessionID: u.SessionID, ProjectID: u.ProjectID, SpecTaskID: u.SpecTaskID}
		return u.AppID == "" && !key.IsAgentBound()
	}
	return false
}

type UserSearchResponse struct {
	Users      []*User `json:"users"`
	TotalCount int64   `json:"total_count"`
	Limit      int     `json:"limit"`
	Offset     int     `json:"offset"`
}

type UserTokenUsageResponse struct {
	QuotasEnabled   bool    `json:"quotas_enabled"`
	MonthlyUsage    int     `json:"monthly_usage"`
	MonthlyLimit    int     `json:"monthly_limit"`
	IsProTier       bool    `json:"is_pro_tier"`
	UsagePercentage float64 `json:"usage_percentage"`
}

// CreateAccessGrantRequest - request to create an access grant for a team or user
type CreateAccessGrantRequest struct {
	UserReference string   `json:"user_reference"` // User ID or email
	TeamID        string   `json:"team_id"`        // Team ID
	Roles         []string `json:"roles"`          // Role names
}

// CreateAccessGrantResponse wraps AccessGrant with metadata about side effects
type CreateAccessGrantResponse struct {
	AccessGrant
	AddedToOrganization bool `json:"added_to_organization"`
}

// AccessGrant - grant access to a resource for a team or user. This allows users
// to share their application, knowledge, provider endpoint, etc with other users or teams.
type AccessGrant struct {
	ID             string    `json:"id" yaml:"id" gorm:"primaryKey"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	ResourceID     string    `json:"resource_id" yaml:"resource_id"`         // App ID, Knowledge ID, etc
	OrganizationID string    `json:"organization_id" yaml:"organization_id"` // If granted to an organization
	TeamID         string    `json:"team_id" yaml:"team_id"`                 // If granted to a team
	UserID         string    `json:"user_id" yaml:"user_id"`                 // If granted to a user
	User           User      `json:"user" yaml:"user" gorm:"-"`              // Populated by the server if UserID is set
	Roles          []Role    `json:"roles,omitempty" yaml:"roles,omitempty" gorm:"-"`
}

// AccessGrantRoleBinding grants a role to the resource access binding
type AccessGrantRoleBinding struct {
	AccessGrantID  string    `json:"access_grant_id" yaml:"access_grant_id" gorm:"primaryKey"` //
	RoleID         string    `json:"role_id" yaml:"role_id" gorm:"primaryKey"`
	CreatedAt      time.Time `json:"created_at" yaml:"created_at"`
	UpdatedAt      time.Time `json:"updated_at" yaml:"updated_at"`
	OrganizationID string    `json:"organization_id" yaml:"organization_id" gorm:"index"`
}

// this lives in the database
// the ID is the keycloak user ID
// there might not be a record for every user
type UserMeta struct {
	ID     string     `json:"id"`
	Slug   string     `json:"slug" gorm:"uniqueIndex"` // URL-friendly username slug for GitHub-style URLs
	Config UserConfig `json:"config" gorm:"type:json"`

	// Guidelines for AI agents - personal workspace style guides, conventions, and instructions
	Guidelines          string    `json:"guidelines" gorm:"type:text"`
	GuidelinesVersion   int       `json:"guidelines_version" gorm:"default:0"`            // Incremented on each update
	GuidelinesUpdatedAt time.Time `json:"guidelines_updated_at"`                          // When guidelines were last updated
	GuidelinesUpdatedBy string    `json:"guidelines_updated_by" gorm:"type:varchar(255)"` // User ID who last updated guidelines

	// User-defined defaults applied when chatting directly with a model (no app/agent).
	// Per-app assistants override these with their own settings.
	ChatSettings UserChatSettings `json:"chat_settings" gorm:"type:jsonb;serializer:json"`
}

// DefaultChatSystemPrompt is the system prompt applied when a user chats
// directly with a model and has not customised one in their chat settings.
// Apps and agents always use their own prompts and ignore this default.
const DefaultChatSystemPrompt = "You are a helpful assistant."

// UserChatSettings overrides the default LLM call parameters when a user is
// chatting directly with a model (i.e. there is no app/assistant in the loop).
// Numeric fields are pointers so that an explicit zero (e.g. temperature=0)
// can be distinguished from "unset".
type UserChatSettings struct {
	// SystemPromptEnabled toggles whether any system prompt at all is sent
	// to the model. Pointer so nil means "not set" and we fall back to the
	// default-on behaviour. When explicitly false, no system prompt is sent
	// regardless of SystemPrompt.
	SystemPromptEnabled *bool    `json:"system_prompt_enabled,omitempty"`
	SystemPrompt        string   `json:"system_prompt,omitempty"`
	Temperature         *float32 `json:"temperature,omitempty"`
	TopP                *float32 `json:"top_p,omitempty"`
	MaxTokens           *int     `json:"max_tokens,omitempty"`
	FrequencyPenalty    *float32 `json:"frequency_penalty,omitempty"`
	PresencePenalty     *float32 `json:"presence_penalty,omitempty"`
}

// ApplyToAssistantConfig copies any set chat-settings values onto the given
// assistant config. Used when there is no app, to drive inference parameters
// from the user's stored defaults via the existing assistant code path.
//
// System-prompt resolution:
//   - If SystemPromptEnabled is explicitly false, the system prompt is cleared.
//   - Else if SystemPrompt is non-empty, it overrides whatever cfg currently has.
//   - Else cfg.SystemPrompt is left untouched (caller is expected to have
//     pre-populated it with DefaultChatSystemPrompt).
func (s UserChatSettings) ApplyToAssistantConfig(cfg *AssistantConfig) {
	if cfg == nil {
		return
	}
	switch {
	case s.SystemPromptEnabled != nil && !*s.SystemPromptEnabled:
		cfg.SystemPrompt = ""
	case s.SystemPrompt != "":
		cfg.SystemPrompt = s.SystemPrompt
	}
	if s.Temperature != nil {
		cfg.Temperature = *s.Temperature
	}
	if s.TopP != nil {
		cfg.TopP = *s.TopP
	}
	if s.MaxTokens != nil {
		cfg.MaxTokens = *s.MaxTokens
	}
	if s.FrequencyPenalty != nil {
		cfg.FrequencyPenalty = *s.FrequencyPenalty
	}
	if s.PresencePenalty != nil {
		cfg.PresencePenalty = *s.PresencePenalty
	}
}

// UpdateUserGuidelinesRequest is the request body for updating user guidelines
type UpdateUserGuidelinesRequest struct {
	Guidelines string `json:"guidelines"`
}

// UserGuidelinesResponse is the response for user guidelines endpoints
type UserGuidelinesResponse struct {
	Guidelines          string    `json:"guidelines"`
	GuidelinesVersion   int       `json:"guidelines_version"`
	GuidelinesUpdatedAt time.Time `json:"guidelines_updated_at"`
	GuidelinesUpdatedBy string    `json:"guidelines_updated_by"`
}

type UserConfig struct {
	StripeSubscriptionActive bool         `json:"stripe_subscription_active"`
	StripeCustomerID         string       `json:"stripe_customer_id"`
	StripeSubscriptionID     string       `json:"stripe_subscription_id"`
	PinnedProjectIDs         []string     `json:"pinned_project_ids,omitempty"`
	PinnedChats              []PinnedChat `json:"pinned_chats,omitempty"`
	// ColorScheme is the user's preferred UI color scheme: "light" or "dark".
	// Empty string means follow OS preference. Propagated to the GNOME desktop
	// (gsettings color-scheme) and Zed editor inside spec-task sessions owned
	// by this user.
	ColorScheme string `json:"color_scheme,omitempty"`
}

type PinnedChat struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	ProjectID string    `json:"project_id,omitempty"`
	PinnedAt  time.Time `json:"pinned_at"`
}

// UpdateUserColorSchemeRequest is the request body for setting a user's color scheme.
type UpdateUserColorSchemeRequest struct {
	ColorScheme string `json:"color_scheme"` // "light", "dark", or "" (follow OS)
}

func (u UserConfig) Value() (driver.Value, error) {
	j, err := json.Marshal(u)
	return j, err
}

func (u *UserConfig) Scan(src interface{}) error {
	source, ok := src.([]byte)
	if !ok {
		return errors.New("type assertion .([]byte) failed")
	}
	var result UserConfig
	if err := json.Unmarshal(source, &result); err != nil {
		return err
	}
	*u = result
	return nil
}

func (UserConfig) GormDataType() string {
	return "json"
}

type Config struct {
	Rules []Rule `json:"rules,omitempty" yaml:"rules,omitempty"`
}

type Rule struct {
	Resources []Resource `json:"resource,omitempty" yaml:"resource,omitempty"`
	Actions   []Action   `json:"actions,omitempty" yaml:"actions,omitempty"`
	Effect    Effect     `json:"effect,omitempty" yaml:"effect,omitempty"`
}

type Effect string

const (
	EffectAllow = Effect("allow")
	EffectDeny  = Effect("deny")
)

type Resource string

func (Resource) GormDataType() string {
	return "varchar(255)"
}

const (
	ResourceTeam                  Resource = "Team"
	ResourceOrganization          Resource = "Organization"
	ResourceRole                  Resource = "Role"
	ResourceMembership            Resource = "Membership"
	ResourceMembershipRoleBinding Resource = "MembershipRoleBinding"
	ResourceApplication           Resource = "Application"
	ResourceAccessGrants          Resource = "AccessGrants"
	ResourceKnowledge             Resource = "Knowledge"
	ResourceUser                  Resource = "User"
	ResourceAny                   Resource = "*"
	ResourceTypeDataset           Resource = "Dataset"
	ResourceProject               Resource = "Project"
	ResourceGitRepository         Resource = "GitRepository"
	ResourceSpecTask              Resource = "SpecTask"
	ResourceSession               Resource = "Session"
	ResourceDesktop               Resource = "Desktop"
)

type Action string

const (
	ActionGet       Action = "Get"
	ActionList      Action = "List"
	ActionDelete    Action = "Delete"
	ActionUpdate    Action = "Update"
	ActionCreate    Action = "Create"
	ActionUseAction Action = "UseAction" // For example "use app"
)

var AvailableActions = map[Action]bool{
	ActionGet:       true,
	ActionList:      true,
	ActionCreate:    true,
	ActionDelete:    true,
	ActionUpdate:    true,
	ActionUseAction: true,
}

func (a Action) String() string {
	return string(a)
}

func ParseActions(actions []string) ([]Action, error) {
	var result []Action
	for _, action := range actions {
		a, err := ParseAction(action)
		if err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, nil

}

func ParseAction(a string) (Action, error) {
	_, ok := AvailableActions[Action(cases.Title(language.English).String(a))]
	if !ok {
		return Action(""), fmt.Errorf("action %s not found", a)
	}
	return Action(cases.Title(language.English).String(a)), nil
}

func (Config) GormDataType() string {
	return "json"
}

// GormDBDataType gorm db data type
func (Config) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	switch db.Dialector.Name() {
	case "sqlite":
		return "JSON"
	case "mysql":
		return "JSON"
	case "postgres":
		return "JSONB"
	}
	return ""
}

func (m Config) Value() (driver.Value, error) {
	j, err := json.Marshal(m)
	return j, err
}

func (m *Config) Scan(src interface{}) error {
	source, ok := src.([]byte)
	if !ok {
		return errors.New("type assertion .([]byte]) failed")
	}
	var result Config
	if err := json.Unmarshal(source, &result); err != nil {
		return err
	}
	*m = result
	return nil
}

type CreateTeamRequest struct {
	Name           string `json:"name"`
	OrganizationID string `json:"organization_id"`
}

type UpdateTeamRequest struct {
	Name string `json:"name"`
}

type OrgDetails struct {
	Organization Organization              `json:"organization"`
	Wallet       Wallet                    `json:"wallet"`
	Members      []*OrganizationMembership `json:"members"`
	Projects     []Project                 `json:"projects"`
}
