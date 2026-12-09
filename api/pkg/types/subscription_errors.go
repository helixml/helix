package types

import "fmt"

// Task metadata keys carrying a machine-readable reason for a failed launch.
// The human message alone forces the browser to pattern-match prose to decide
// what to offer the user, which breaks the moment the wording changes.
const (
	TaskErrorCodeKey     = "error_code"
	TaskErrorProviderKey = "error_provider"

	TaskErrorSubscriptionRequired = "subscription_required"

	SubscriptionProviderClaude      = "claude"
	SubscriptionProviderCodex       = "codex"
	SubscriptionProviderAntigravity = "antigravity"
)

// MissingSubscriptionError reports that a desktop was refused because the
// agent authenticates with the user's own Claude/ChatGPT subscription and no
// such subscription is reachable from the session.
//
// It carries the provider so callers can send the user to the right login
// rather than to a generic settings page: the fix is always "connect this
// provider", and the user cannot discover which one from prose alone.
type MissingSubscriptionError struct {
	// Provider is SubscriptionProviderClaude, SubscriptionProviderCodex or
	// SubscriptionProviderAntigravity.
	Provider string
	// Label is the provider's user-facing name ("Claude", "ChatGPT").
	Label string
	Owner string
	OrgID string
	// CredentialOwner names the person whose subscription the task is pinned to,
	// when that is not the session owner. Their subscription is no longer
	// delegated to the org, so the session owner connecting one would not help.
	CredentialOwner string
}

func (e *MissingSubscriptionError) Error() string {
	if e.CredentialOwner != "" {
		return fmt.Sprintf(
			"this task runs on %s's %s subscription, which is no longer shared with this organization (org %q) — an organization owner can share theirs from AI Providers, and the task will use it",
			e.CredentialOwner, e.Label, e.OrgID,
		)
	}
	return fmt.Sprintf(
		"agent is configured to use a %s subscription, but no active %s subscription is available to session owner %s (org %q) — connect one in Settings, or switch the agent to API-key credentials",
		e.Label, e.Label, e.Owner, e.OrgID,
	)
}
