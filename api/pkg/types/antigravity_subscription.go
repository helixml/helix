package types

import (
	"fmt"
	"path"
	"regexp"
	"time"
)

// AntigravitySubscription stores a user's or organization's Google account
// credentials for Antigravity CLI (agy).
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

// AntigravityCredentials is agy's on-disk token store, captured verbatim.
// agy does not document its token format, so Helix moves the files rather
// than parsing them. Files maps a path relative to the user's home directory
// to the file's base64-encoded content.
type AntigravityCredentials struct {
	Files      map[string]string `json:"files"`
	CapturedAt time.Time         `json:"captured_at"`
}

// MaxAntigravityCredentialFileBytes bounds a single captured token file.
const MaxAntigravityCredentialFileBytes = 64 << 10

// agy keeps its file-based token store as "<prefix>-oauth-token" under its
// data directories when it runs in a container. Only those files are synced:
// they are the credential, and nothing else in those directories is.
var antigravityCredentialPathPattern = regexp.MustCompile(
	`^(\.gemini/|\.gemini/antigravity-cli/|\.config/antigravity/)[A-Za-z0-9._-]*oauth-token[A-Za-z0-9._-]*$`,
)

// IsAntigravityCredentialPath reports whether a home-relative path may hold
// an agy token file. Callers write these paths into a user's container, so
// anything else is refused.
func IsAntigravityCredentialPath(relativePath string) bool {
	return path.Clean(relativePath) == relativePath && antigravityCredentialPathPattern.MatchString(relativePath)
}

func (c AntigravityCredentials) Validate() error {
	if len(c.Files) == 0 {
		return fmt.Errorf("no Antigravity token files")
	}
	for relativePath, content := range c.Files {
		if !IsAntigravityCredentialPath(relativePath) {
			return fmt.Errorf("unexpected Antigravity credential path %q", relativePath)
		}
		if content == "" || len(content) > MaxAntigravityCredentialFileBytes*4/3+4 {
			return fmt.Errorf("Antigravity credential file %q is empty or too large", relativePath)
		}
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

type SubmitAntigravityLoginCodeRequest struct {
	// Code is the authorization code Google shows after sign-in, or the full
	// URL of the page the browser landed on.
	Code string `json:"code"`
}
