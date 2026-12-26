package store

import (
	"context"
	"errors"
	"time"

	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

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
	return s.db.WithContext(ctx).Create(item).Error
}

func (s *SessionSecretRequestPersistence) ListSessionSecretRequests(ctx context.Context, sessionID string) ([]*types.SessionSecretRequest, error) {
	var items []*types.SessionSecretRequest
	// Never select values_encrypted in list queries — list endpoints only return metadata.
	err := s.db.WithContext(ctx).
		Omit("values_encrypted").
		Where("session_id = ?", sessionID).
		Order("created_at DESC").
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

func (s *SessionSecretRequestPersistence) CancelSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time) (bool, error) {
	res := s.db.WithContext(ctx).Model(&types.SessionSecretRequest{}).
		Where("id = ? AND session_id = ? AND status IN ?", id, sessionID, []string{"pending", "submitted"}).
		Updates(map[string]any{
			"status":           "cancelled",
			"values_encrypted": "",
			"updated_at":       now,
		})
	return res.RowsAffected == 1, res.Error
}

// TakeSessionSecretRequest atomically reads and wipes the encrypted payload
// inside a row-locked transaction so a secret can only be consumed once.
func (s *SessionSecretRequestPersistence) TakeSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time) (*types.SessionSecretRequest, string, error) {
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
		return tx.Model(&types.SessionSecretRequest{}).
			Where("status = ? AND expires_at <= ?", "pending", now).
			Updates(map[string]any{"status": "expired", "values_encrypted": "", "updated_at": now}).Error
	})
}
