package types

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// apiKeyIDPrefix marks a derived API key ID. Key secrets start with
// APIKeyPrefix, so the two can never be confused.
const apiKeyIDPrefix = "key_"

// apiKeyVisiblePrefixLen is how much of the secret a listing may show to tell
// keys apart: APIKeyPrefix plus four random characters (24 bits of a 256-bit
// secret), the same amount the UI used to show when masking.
const apiKeyVisiblePrefixLen = len(APIKeyPrefix) + 4

// HashedAPIKeyPrefix marks an API key stored as a SHA-256 digest instead of
// the secret itself. Show-once keys (app, org, project) are hashed at rest.
const HashedAPIKeyPrefix = "sha256:"

// APIKeySummary is an API key without its secret. Listings that can include
// keys the caller does not hold the secret for (org owners listing members'
// keys, scoped keys listing their owner's keys) return this, never ApiKey.
type APIKeySummary struct {
	// ID is a stable, non-secret handle for the key, derived from a hash of
	// the secret. Use it to delete a key you did not create.
	ID             string     `json:"id"`
	KeyPrefix      string     `json:"key_prefix"`
	Name           string     `json:"name"`
	Owner          string     `json:"owner"`
	OwnerType      OwnerType  `json:"owner_type"`
	Created        time.Time  `json:"created"`
	Type           APIKeyType `json:"type"`
	AppID          string     `json:"app_id,omitempty"`
	OrganizationID string     `json:"organization_id,omitempty"`
	ProjectID      string     `json:"project_id,omitempty"`
}

// HashAPIKeySecret returns the at-rest representation of a show-once API key
// secret. It is idempotent: an already hashed value is returned unchanged.
func HashAPIKeySecret(secret string) string {
	if IsHashedAPIKey(secret) {
		return secret
	}
	sum := sha256.Sum256([]byte(secret))
	return HashedAPIKeyPrefix + hex.EncodeToString(sum[:])
}

// IsHashedAPIKey reports whether k is a stored SHA-256 key hash.
func IsHashedAPIKey(k string) bool {
	if !strings.HasPrefix(k, HashedAPIKeyPrefix) || len(k) != len(HashedAPIKeyPrefix)+64 {
		return false
	}
	for i := len(HashedAPIKeyPrefix); i < len(k); i++ {
		c := k[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// APIKeyVisiblePrefix returns the non-secret prefix shown for a key secret.
// Short secrets reveal nothing; a hash is never a displayable prefix.
func APIKeyVisiblePrefix(secret string) string {
	if IsHashedAPIKey(secret) {
		return ""
	}
	if len(secret) > 2*apiKeyVisiblePrefixLen {
		return secret[:apiKeyVisiblePrefixLen]
	}
	return ""
}

// APIKeyID derives the non-secret ID for an API key secret. The api_keys table
// is keyed by the secret itself, so the ID is computed rather than stored; a
// SHA-256 prefix cannot be reversed into the secret. A stored hash derives the
// same ID as its plaintext, so key IDs stay stable across hashing at rest.
func APIKeyID(secret string) string {
	if IsHashedAPIKey(secret) {
		return apiKeyIDPrefix + secret[len(HashedAPIKeyPrefix):len(HashedAPIKeyPrefix)+24]
	}
	sum := sha256.Sum256([]byte(secret))
	return apiKeyIDPrefix + hex.EncodeToString(sum[:12])
}

// IsAPIKeyID reports whether s is shaped like an ID from APIKeyID.
func IsAPIKeyID(s string) bool {
	return strings.HasPrefix(s, apiKeyIDPrefix) && len(s) == len(apiKeyIDPrefix)+24
}

// Summary returns the key's metadata without its secret.
func (k *ApiKey) Summary() *APIKeySummary {
	// Only show a prefix of a long secret; a short one would be mostly
	// revealed. A stored hash can never be shown or sliced into a prefix.
	prefix := k.KeyPrefix
	if prefix == "" && !IsHashedAPIKey(k.Key) {
		prefix = APIKeyVisiblePrefix(k.Key)
	}
	s := &APIKeySummary{
		ID:             APIKeyID(k.Key),
		KeyPrefix:      prefix,
		Name:           k.Name,
		Owner:          k.Owner,
		OwnerType:      k.OwnerType,
		Created:        k.Created,
		Type:           k.Type,
		OrganizationID: k.OrganizationID,
		ProjectID:      k.ProjectID,
	}
	if k.AppID != nil && k.AppID.Valid {
		s.AppID = k.AppID.String
	}
	return s
}
