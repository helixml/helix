package store

import (
	"context"
	"errors"
	"time"

	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// MaxActiveSessionSecretRequests caps active (pending or submitted) secret
	// requests per session so a looping agent cannot flood chat.
	MaxActiveSessionSecretRequests = 5
	sessionSecretRetentionWindow   = 24 * time.Hour
)

// ErrTooManySessionSecretRequests is returned when a session already has
// MaxActiveSessionSecretRequests active (non-expired pending/submitted) cards.
var ErrTooManySessionSecretRequests = errors.New("too many active credential requests in this session")

// SessionSecretRequestPersistence owns atomic persistence operations for
// in-chat session secret requests.
type SessionSecretRequestPersistence struct{ db *gorm.DB }

func NewSessionSecretRequestPersistence(db *gorm.DB) *SessionSecretRequestPersistence {
	return &SessionSecretRequestPersistence{db: db}
}

func sessionSecretStoreErr(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

func (s *SessionSecretRequestPersistence) CreateSessionSecretRequest(ctx context.Context, item *types.SessionSecretRequest) error {
	now := item.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var activeCount int64
		if err := tx.Model(&types.SessionSecretRequest{}).
			Where(
				"session_id = ? AND ((status = ? AND expires_at > ?) OR (status = ? AND values_expires_at > ?))",
				item.SessionID, "pending", now, "submitted", now,
			).
			Count(&activeCount).Error; err != nil {
			return err
		}
		if activeCount >= MaxActiveSessionSecretRequests {
			return ErrTooManySessionSecretRequests
		}
		return tx.Create(item).Error
	})
}

func (s *SessionSecretRequestPersistence) ListSessionSecretRequests(ctx context.Context, sessionID string) ([]*types.SessionSecretRequest, error) {
	var items []*types.SessionSecretRequest
	// Never select values_encrypted in list queries — list endpoints only return
	// metadata. Order active requests first so older pending/submitted cards are
	// never displaced by newer terminal rows.
	err := s.db.WithContext(ctx).
		Omit("values_encrypted").
		Where("session_id = ?", sessionID).
		Order("CASE WHEN status IN ('pending', 'submitted') THEN 0 ELSE 1 END ASC, created_at DESC").
		Limit(25).
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

func (s *SessionSecretRequestPersistence) GetSessionSecretRequest(ctx context.Context, sessionID, id string) (*types.SessionSecretRequest, error) {
	var item types.SessionSecretRequest
	err := s.db.WithContext(ctx).
		Omit("values_encrypted").
		Where("id = ? AND session_id = ?", id, sessionID).
		First(&item).Error
	if err != nil {
		return nil, sessionSecretStoreErr(err)
	}
	return &item, nil
}

func (s *SessionSecretRequestPersistence) SubmitSessionSecretRequest(ctx context.Context, sessionID, id, cipher string, now, valuesExpiresAt time.Time) (bool, error) {
	res := s.db.WithContext(ctx).Model(&types.SessionSecretRequest{}).
		Where("id = ? AND session_id = ? AND status = ? AND expires_at > ?", id, sessionID, "pending", now).
		Updates(map[string]any{
			"status":            "submitted",
			"values_encrypted":  cipher,
			"values_expires_at": valuesExpiresAt,
			"submitted_at":      now,
			"updated_at":        now,
		})
	return res.RowsAffected == 1, res.Error
}

// RevertSessionSecretRequestSubmission rolls a freshly submitted row back to
// pending and wipes its ciphertext if waking the agent fails, so the user can
// retry rather than having credentials stranded until TTL expiry.
func (s *SessionSecretRequestPersistence) RevertSessionSecretRequestSubmission(ctx context.Context, sessionID, id string, now time.Time) error {
	return s.db.WithContext(ctx).Model(&types.SessionSecretRequest{}).
		Where("id = ? AND session_id = ? AND status = ?", id, sessionID, "submitted").
		Updates(map[string]any{
			"status":            "pending",
			"values_encrypted":  "",
			"values_expires_at": time.Time{},
			"submitted_at":      nil,
			"updated_at":        now,
		}).Error
}

// CancelSessionSecretRequest transitions only a pending request to cancelled.
// Submitted requests are already waking the agent for one-time delivery, so
// keeping pending->submitted and pending->cancelled mutually exclusive prevents
// contradictory wakeups.
func (s *SessionSecretRequestPersistence) CancelSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time) (bool, error) {
	res := s.db.WithContext(ctx).Model(&types.SessionSecretRequest{}).
		Where("id = ? AND session_id = ? AND status = ?", id, sessionID, "pending").
		Updates(map[string]any{
			"status":           "cancelled",
			"values_encrypted": "",
			"updated_at":       now,
		})
	return res.RowsAffected == 1, res.Error
}

// TakeSessionSecretRequest atomically verifies (e.g. decrypts/decodes) and wipes
// the encrypted payload inside a row-locked transaction so a secret can only be
// consumed once, without burning the ciphertext if decryption fails.
func (s *SessionSecretRequestPersistence) TakeSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time, verify func(cipher string) error) (*types.SessionSecretRequest, string, error) {
	var item types.SessionSecretRequest
	var cipher string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND session_id = ?", id, sessionID).
			First(&item).Error; err != nil {
			return sessionSecretStoreErr(err)
		}
		if item.Status != "submitted" || !item.ValuesExpiresAt.After(now) || item.ValuesEncrypted == "" {
			return ErrConflict
		}
		cipher = item.ValuesEncrypted
		if verify != nil {
			if err := verify(cipher); err != nil {
				return err
			}
		}
		res := tx.Model(&types.SessionSecretRequest{}).
			Where("id = ? AND session_id = ? AND status = ?", id, sessionID, "submitted").
			Updates(map[string]any{
				"status":           "consumed",
				"values_encrypted": "",
				"consumed_at":      now,
				"updated_at":       now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrConflict
		}
		item.Status = "consumed"
		item.ValuesEncrypted = ""
		item.ConsumedAt = &now
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return &item, cipher, nil
}

func (s *SessionSecretRequestPersistence) ReapExpiredSessionSecretRequests(ctx context.Context, now time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&types.SessionSecretRequest{}).
			Where("status = ? AND values_expires_at <= ?", "submitted", now).
			Updates(map[string]any{"status": "expired", "values_encrypted": "", "updated_at": now}).Error; err != nil {
			return err
		}
		if err := tx.Model(&types.SessionSecretRequest{}).
			Where("status = ? AND expires_at <= ?", "pending", now).
			Updates(map[string]any{"status": "expired", "values_encrypted": "", "updated_at": now}).Error; err != nil {
			return err
		}
		// Purge finished rows older than 24h so the table stays bounded.
		cutoff := now.Add(-sessionSecretRetentionWindow)
		return tx.Where("status IN ? AND updated_at < ?", []string{"consumed", "cancelled", "expired"}, cutoff).
			Delete(&types.SessionSecretRequest{}).Error
	})
}
