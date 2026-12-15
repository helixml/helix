// Package api exposes the org-graph state as JSON under
// /api/v1/orgs/{org}/, alongside the MCP and webhook handlers in the
// sibling server package. The React pages at /orgs/:org_id/*
// consume these endpoints.
//
// DTOs carry only the data — predicates the React client derives
// client-side.
package api

import (
	"time"

	"github.com/helixml/helix/api/pkg/types"
)

// BotBadge is a compact reference to a Bot on the org overview.
type BotBadge struct {
	ID string `json:"id"`
}

// AssetLinkDTO is the public representation of an asset granted to an Org Bot.
type AssetLinkDTO struct {
	OrganizationID string    `json:"organization_id"`
	AssetID        string    `json:"asset_id"`
	BotID          string    `json:"bot_id"`
	CreatedAt      time.Time `json:"created_at"`
}

// OrgOverview is the body of GET /overview — a flat list of every Bot
// in the org. The React Overview page renders the reporting graph from
// the bots + their parent_ids (fetched via GET /bots).
type OrgOverview struct {
	Nodes []BotBadge `json:"bots"`
}

// ToolDTO is one entry in GET /tools — the catalogue of every tool
// that can be listed on a Bot. Powers the chart-UI bot editor's
// multi-select. Description is the human-readable one-liner the
// underlying tool surfaces to LLM callers via MCP.
type ToolDTO struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// BotDTO is one row in GET /bots and the body of GET /bots/{id}. A Bot
// IS its own job description: Content is the canonical instruction markdown,
// Tools is its live MCP surface. ParentIDs are the Nodes this one reports
// to (empty for the org root). Reporting is many-to-many — a Bot may
// report to several managers. A Bot's attachments are not on the bot —
// they live as (worker, source) rows.
type BotDTO struct {
	ID          string `json:"id"`
	LegacyAppID string `json:"legacy_app_id,omitempty"`
	// Name is the human-readable display label; empty means the UI falls
	// back to ID. Distinct from ID, which is the immutable handle.
	Name           string   `json:"name,omitempty"`
	Content        string   `json:"content"`
	Tools          []string `json:"tools,omitempty"`
	ProjectIDs     []string `json:"project_ids,omitempty"`
	ParentIDs      []string `json:"parent_ids,omitempty"`
	OrganizationID string   `json:"organization_id,omitempty"`
	PortraitIndex  *int     `json:"portrait_index,omitempty"`
	// CanEdit is true when the caller may change this Bot: organization
	// owners and platform admins, or a member who may update the Bot's
	// agent app. The UI hides edit, delete and re-parent controls when false.
	CanEdit bool `json:"can_edit"`
	// PreserveContext, when true, stops the runtime from wiping this
	// Bot's chat session before each re-activation, so it accumulates
	// context across triggers (e.g. Slack). Defaults to false.
	PreserveContext bool `json:"preserve_context"`
	// KeepAlive exempts the bot's desktop from idle shutdown. Changed through
	// PUT /orgs/{org}/bots/{id}/keep-alive.
	KeepAlive bool `json:"keep_alive"`
	// AutoApprovePullRequests approves the bot's PR proposals as
	// AutoApprovePullRequestsBy. Changed through PUT .../pr-auto-approve.
	AutoApprovePullRequests   bool   `json:"auto_approve_pull_requests"`
	AutoApprovePullRequestsBy string `json:"auto_approve_pull_requests_by,omitempty"`
	// Status is "running" when the bot's desktop sandbox is online,
	// "stopped" otherwise (no session, paused, never activated). Drives
	// the green/grey presence dot on the org chart.
	Status string `json:"status,omitempty"`
	// AgentWorkState is "working" only while the running Bot's latest
	// interaction is still waiting for its external agent.
	AgentWorkState types.AgentWorkState `json:"agent_work_state,omitempty"`
	// ActivationError is the latest completed activation failure. It clears
	// when a newer activation starts or succeeds.
	ActivationError string `json:"activation_error,omitempty"`
	// ActivationFailureStreak counts the newest activations that failed in a
	// row. Operator chat turns do not reset it, so repeated bounces of
	// scheduled deliveries surface even while the desktop answers chat.
	ActivationFailureStreak int `json:"activation_failure_streak,omitempty"`
	// LastActivationFailure is the error of the newest failed activation in
	// ActivationFailureStreak.
	LastActivationFailure string `json:"last_activation_failure,omitempty"`
	// RestartRequired is true when the sandbox is running but still holds
	// the tool list and instructions from before the last save. Drives the
	// restart banner on the bot page and the org chat panel.
	RestartRequired bool `json:"restart_required,omitempty"`
	// SandboxRuntime and SandboxResourceOverrides are the bot's own sandbox
	// config in the spec-task vocabulary; empty means "inherit the org
	// default". The Effective* fields are what the next container start will
	// actually use once org and global defaults are applied. SandboxID /
	// SandboxStatus come from the session-backed sandboxes row, when one
	// exists (pending, running, stopping, stopped, failed).
	SandboxRuntime                    types.SandboxRuntime            `json:"sandbox_runtime,omitempty"`
	SandboxResourceOverrides          *types.SandboxResourceOverrides `json:"sandbox_resource_overrides,omitempty"`
	EffectiveSandboxRuntime           types.SandboxRuntime            `json:"effective_sandbox_runtime,omitempty"`
	EffectiveSandboxResourceOverrides *types.SandboxResourceOverrides `json:"effective_sandbox_resource_overrides,omitempty"`
	SandboxID                         string                          `json:"sandbox_id,omitempty"`
	SandboxStatus                     string                          `json:"sandbox_status,omitempty"`
	SandboxStatusMessage              string                          `json:"sandbox_status_message,omitempty"`
	// ProjectID is the bot's own Helix project — the one whose exploratory
	// session is the bot's chat. SessionID is that session, when the bot
	// has been activated. Both come from runtime state and let the chat
	// sidebar list bots as top-level entries instead of surfacing their
	// project like an ordinary one.
	ProjectID string `json:"project_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// InstanceProfile is the effective profile of this Bot's instances (the
	// default when the Bot never configured one).
	InstanceProfile         types.BotInstanceProfile      `json:"instance_profile"`
	AgentRuntime            string                        `json:"agent_runtime,omitempty"`
	AgentModel              string                        `json:"agent_model,omitempty"`
	CodeAgentRuntime        types.CodeAgentRuntime        `json:"code_agent_runtime,omitempty"`
	CodeAgentCredentialType types.CodeAgentCredentialType `json:"code_agent_credential_type,omitempty"`
	Provider                string                        `json:"provider,omitempty"`
	Model                   string                        `json:"model,omitempty"`
	ReasoningEffort         string                        `json:"reasoning_effort,omitempty"`
	CreatedAt               string                        `json:"created_at,omitempty"`
	UpdatedAt               string                        `json:"updated_at,omitempty"`

	CodeAgentConfig *types.CodeAgentExecutionConfig `json:"code_agent_config,omitempty"`

	// DefaultInstructions is the built-in seed prompt for this node, when
	// one exists (currently only the Chief of Staff every org is seeded
	// with). It lets the UI offer "reset instructions" and hide that
	// affordance for operator-created nodes, which have no default to
	// reset to. Detail-only: GET /bots/{id} populates it, the list does
	// not (it would repeat kilobytes of prompt per row).
	DefaultInstructions string `json:"default_instructions,omitempty"`
}

// BotChatDTO is the POST /bots/{id}/chat response. LegacyAppID is the
// per-Bot legacy Helix App id and ProjectID is the Helix project that
// Desktop" deep-link (/orgs/<org>/projects/<id>/desktop/<session>),
// falling back to the legacy App only when the project's
// exploratory session can't be reached.
type BotChatDTO struct {
	LegacyAppID string `json:"legacy_app_id,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
}

// BotActivateDTO is the POST /bots/{id}/activate response.
type BotActivateDTO struct {
	ActivationID string `json:"activation_id,omitempty"`
	ProjectID    string `json:"project_id,omitempty"`
	LegacyAppID  string `json:"legacy_app_id,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
}

// BotRestartDTO is the POST /bots/{id}/restart response. Mode "runtime"
// recreated the container on the same session; "first_start" activated a
// bot that had no session (the activate fields are then set).
type BotRestartDTO struct {
	Mode         string   `json:"mode"`
	SessionID    string   `json:"session_id,omitempty"`
	Preserves    []string `json:"preserves"`
	ActivationID string   `json:"activation_id,omitempty"`
	ProjectID    string   `json:"project_id,omitempty"`
	LegacyAppID  string   `json:"legacy_app_id,omitempty"`
}

// BotResetRequestDTO is the POST /bots/{id}/reset body.
type BotResetRequestDTO struct {
	// Scope is "session" or "session_and_home".
	Scope string `json:"scope"`
	// Confirm must equal the bot id.
	Confirm string `json:"confirm"`
}

// BotResetHomeDTO reports what happened to the bot home.
type BotResetHomeDTO struct {
	Existed     bool   `json:"existed"`
	Generation  string `json:"generation,omitempty"`
	RetiredPath string `json:"retired_path,omitempty"`
}

// BotResetDTO is the POST /bots/{id}/reset response.
type BotResetDTO struct {
	Scope             string           `json:"scope"`
	Erases            []string         `json:"erases"`
	Keeps             []string         `json:"keeps"`
	PreviousSessionID string           `json:"previous_session_id,omitempty"`
	Home              *BotResetHomeDTO `json:"home,omitempty"`
	ActivationID      string           `json:"activation_id,omitempty"`
	SessionID         string           `json:"session_id,omitempty"`
}

// BotResetScopeDTO describes one reset scope.
type BotResetScopeDTO struct {
	Scope  string   `json:"scope"`
	Erases []string `json:"erases"`
	Keeps  []string `json:"keeps"`
	// Available is false when the scope would be refused right now.
	Available         bool   `json:"available"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

// BotResetPlanDTO is the GET /bots/{id}/reset response.
type BotResetPlanDTO struct {
	Scopes []BotResetScopeDTO `json:"scopes"`
}

// BotDetailDTO is the full GET /bots/{id} response — the Bot plus the
// surrounding runtime context the UI's detail pane needs.
type BotDetailDTO struct {
	Bot BotDTO `json:"bot"`
	// LegacyAppID + ProjectID — see BotChatDTO comments.
	LegacyAppID string `json:"legacy_app_id,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
}

// CreateBotRequest is the body of POST /bots. Mirrors the MCP
// create_bot tool's args. ID is optional (a fresh handle is minted when
// empty). ParentID is the manager the new Bot reports to. Triggers are
// the Triggers the new Bot is attached to at creation (they must already
// exist).
type CreateBotRequest struct {
	ID string `json:"id,omitempty"`
	// Name is the human-readable display label (e.g. "Chief of Staff").
	// Optional; the ID stays the immutable handle.
	Name    string `json:"name,omitempty"`
	Content string `json:"content"`
	// Tools contains additions to the standard worker tool set.
	Tools           []string `json:"tools,omitempty"`
	Triggers        []string `json:"triggers,omitempty"`
	ParentID        string   `json:"parent_id,omitempty"`
	PreserveContext bool     `json:"preserve_context,omitempty"`
	// SandboxRuntime / SandboxResourceOverrides are optional; see BotDTO.
	// Only vcpus is read from the overrides — memory follows the preset.
	SandboxRuntime           types.SandboxRuntime            `json:"sandbox_runtime,omitempty"`
	SandboxResourceOverrides *types.SandboxResourceOverrides `json:"sandbox_resource_overrides,omitempty"`
	CodeAgentRuntime         types.CodeAgentRuntime          `json:"code_agent_runtime,omitempty"`
	CodeAgentCredentialType  types.CodeAgentCredentialType   `json:"code_agent_credential_type,omitempty"`
	Provider                 string                          `json:"provider,omitempty"`
	Model                    string                          `json:"model,omitempty"`
	ReasoningEffort          string                          `json:"reasoning_effort,omitempty"`
	// Owner makes this a manager Bot: it receives the canonical owner
	// tool set (standard worker tools plus org-management mutations such as
	// create_bot, delete_bot, and set_bot_content) so it can hire and manage
	// other Nodes. When true, Tools is ignored in favour of that set. Used to
	// seed a starter/root Bot for a new org.
	Owner bool `json:"owner,omitempty"`
}

// CreateBotResponse is the body of POST /bots on success.
type CreateBotResponse struct {
	ID           string `json:"id"`
	ActivationID string `json:"activation_id,omitempty"`
}

// UpdateBotRequest is the body of PATCH /bots/{id}. A nil field is left
// unchanged (content-only edit preserves Tools). Attachments are not
// part of the bot row — change them via subscribe/unsubscribe.
// PreserveContext is a pointer for the same reason: nil leaves the current
// setting alone.
type UpdateBotRequest struct {
	Name            *string  `json:"name,omitempty"`
	Content         *string  `json:"content,omitempty"`
	Tools           []string `json:"tools,omitempty"`
	ProjectIDs      []string `json:"project_ids,omitempty"`
	PreserveContext *bool    `json:"preserve_context,omitempty"`
	// SandboxRuntime / SandboxResourceOverrides patch the bot's sandbox
	// config. A present-but-empty runtime, or vcpus=0, resets that field to
	// inherit. Takes effect on the next container start; a running sandbox
	// gets restart_required.
	SandboxRuntime           *types.SandboxRuntime           `json:"sandbox_runtime,omitempty"`
	SandboxResourceOverrides *types.SandboxResourceOverrides `json:"sandbox_resource_overrides,omitempty"`
	CodeAgentRuntime         *types.CodeAgentRuntime         `json:"code_agent_runtime,omitempty"`
	CodeAgentCredentialType  *types.CodeAgentCredentialType  `json:"code_agent_credential_type,omitempty"`
	Provider                 *string                         `json:"provider,omitempty"`
	Model                    *string                         `json:"model,omitempty"`
	ReasoningEffort          *string                         `json:"reasoning_effort,omitempty"`
	// InstanceProfile replaces the profile of the Bot's instances. It applies
	// to new instances and to existing ones on their next sandbox start.
	InstanceProfile *types.BotInstanceProfile `json:"instance_profile,omitempty"`
}

// AddBotParentRequest is the body of POST /bots/{id}/parents. ParentID
// is a manager the Bot should now report to. Reporting is many-to-many,
// so this ADDS a line rather than replacing — the chart UI posts it
// when an accountability edge is drawn; deleting an edge hits DELETE
// /bots/{id}/parents/{parent_id}.
type AddBotParentRequest struct {
	ParentID string `json:"parent_id"`
}

// SettingsSpecDTO is one row in GET /settings.
type SettingsSpecDTO struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
	Configured  bool   `json:"configured"`
	Value       string `json:"value"`
}

// SettingsResponse is the body of GET /settings.
type SettingsResponse struct {
	PublicURL string            `json:"public_url,omitempty"`
	DBPath    string            `json:"db_path,omitempty"`
	Specs     []SettingsSpecDTO `json:"specs"`
}

// SetSettingRequest is the body of PUT /settings/{key}.
type SetSettingRequest struct {
	Value string `json:"value"`
}

// ErrorResponse is the envelope for non-2xx responses.
type ErrorResponse struct {
	Error string `json:"error"`
}
