package types

import (
	"fmt"
	"time"
)

// AntigravitySubscription stores a user's Google account credentials for
// Google's antigravity-acp agent.
type AntigravitySubscription struct {
	ID                   string     `json:"id" gorm:"primaryKey"`
	Created              time.Time  `json:"created"`
	Updated              time.Time  `json:"updated"`
	OwnerID              string     `json:"owner_id" gorm:"not null;index"`
	OwnerType            OwnerType  `json:"owner_type" gorm:"not null"`
	Name                 string     `json:"name"`
	EncryptedCredentials string     `json:"-" gorm:"type:text;not null"`
	Status               string     `json:"status"`
	LastRefreshedAt      *time.Time `json:"last_refreshed_at,omitempty"`
	CreatedBy            string     `json:"created_by" gorm:"not null"`
}

// Google's OAuth client for Antigravity. It is a public installed-app client
// (RFC 8252): the "secret" ships inside Google's antigravity-acp binary and
// identifies the app, not Helix. Sign-in uses PKCE.
const (
	AntigravityOAuthClientID     = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	AntigravityOAuthClientSecret = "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"
	AntigravityOAuthTokenURI     = "https://oauth2.googleapis.com/token"
	// Google's hosted callback page shows the authorization code for the user
	// to paste back, so sign-in needs no listener on the user's machine.
	AntigravityOAuthRedirectURI = "https://antigravity.google/oauth-callback"
)

// AntigravityOAuthScopes are the scopes antigravity-acp requests; it warns
// about any it was not granted.
var AntigravityOAuthScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/aicode",
}

// AntigravityToken holds the stored Google OAuth refresh token for
// antigravity-acp, synced by settings-sync-daemon into
// ~/.gemini/antigravity-cli/antigravity-oauth-token.
type AntigravityToken struct {
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	RefreshToken string   `json:"refresh_token"`
	TokenURI     string   `json:"token_uri"`
	Scopes       []string `json:"scopes"`
	// ProjectID is the Google Cloud project antigravity-acp resolves on first
	// use and caches here; empty until then.
	ProjectID string `json:"project_id,omitempty"`
}

// AntigravityCredentials is the stored credential: the token file and when it
// was captured, so a stale copy never overwrites a newer one.
type AntigravityCredentials struct {
	Token      AntigravityToken `json:"token"`
	CapturedAt time.Time        `json:"captured_at"`
}

const maxAntigravityTokenFieldLength = 4096

func (c AntigravityCredentials) Validate() error {
	t := c.Token
	if t.ClientID != AntigravityOAuthClientID || t.TokenURI != AntigravityOAuthTokenURI {
		return fmt.Errorf("token is not for Google's Antigravity OAuth client")
	}
	if t.RefreshToken == "" {
		return fmt.Errorf("refresh_token is required")
	}
	if len(t.RefreshToken) > maxAntigravityTokenFieldLength || len(t.ClientSecret) > maxAntigravityTokenFieldLength ||
		len(t.ProjectID) > 256 || len(t.Scopes) > 32 {
		return fmt.Errorf("token field too large")
	}
	if c.CapturedAt.IsZero() {
		return fmt.Errorf("captured_at is required")
	}
	return nil
}

type StartAntigravityLoginRequest struct {
	// OrganizationID identifies the org whose Antigravity runtime is enabled
	// after the login succeeds.
	OrganizationID string `json:"organization_id,omitempty"`
}

type StartAntigravityLoginResponse struct {
	// LoginID is an opaque, sealed handle for this sign-in attempt. Pass it
	// back to oauth/complete.
	LoginID string `json:"login_id"`
	// URL is the Google sign-in page to open.
	URL string `json:"url"`
}

type CompleteAntigravityLoginRequest struct {
	LoginID string `json:"login_id"`
	// Code is the authorization code Google shows after sign-in, or the full
	// URL of the page the browser landed on.
	Code string `json:"code"`
}
