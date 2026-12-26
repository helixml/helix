package types

import "time"

// SessionSecretField defines one input rendered inside an inline secure
// credential card in Helix chat (e.g. username/email with secret=false and
// password with secret=true).
type SessionSecretField struct {
	Name         string `json:"name"`
	Label        string `json:"label"`
	Placeholder  string `json:"placeholder,omitempty"`
	Secret       bool   `json:"secret"`
	Optional     bool   `json:"optional,omitempty"`
	Autocomplete string `json:"autocomplete,omitempty"`
}

// SessionSecretRequest holds a session-scoped credential request created by an
// agent via the request_secret MCP tool. Submitted values are stored encrypted
// with AES-256-GCM until consumed once by the requesting session's agent, and
// are never serialized in API responses or chat history.
type SessionSecretRequest struct {
	ID              string               `gorm:"primaryKey;type:varchar(64)" json:"id"`
	SessionID       string               `gorm:"index;not null;type:varchar(64)" json:"session_id"`
	OrganizationID  string               `gorm:"index;type:varchar(64)" json:"organization_id,omitempty"`
	Title           string               `gorm:"not null;type:varchar(100)" json:"title"`
	Reason          string               `gorm:"type:varchar(400)" json:"reason,omitempty"`
	URL             string               `gorm:"type:varchar(512)" json:"url,omitempty"`
	Fields          []SessionSecretField `gorm:"type:jsonb;serializer:json;not null" json:"fields"`
	Status          string               `gorm:"index;not null;type:varchar(24)" json:"status"` // pending | submitted | consumed | cancelled | expired
	ValuesEncrypted string               `gorm:"type:text" json:"-"`
	ExpiresAt       time.Time            `gorm:"index;not null" json:"expires_at"`
	ValuesExpiresAt time.Time            `gorm:"index" json:"values_expires_at,omitempty"`
	SubmittedAt     *time.Time           `json:"submitted_at,omitempty"`
	ConsumedAt      *time.Time           `json:"consumed_at,omitempty"`
	CreatedAt       time.Time            `gorm:"not null" json:"created_at"`
	UpdatedAt       time.Time            `gorm:"not null" json:"updated_at"`
}

func (SessionSecretRequest) TableName() string { return "session_secret_requests" }
