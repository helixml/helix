package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
)

// ReplaceAntigravitySubscription stores sub as its owner's only Antigravity
// subscription, deleting any the owner already had. A per-owner advisory lock
// serializes concurrent sign-ins (a double-clicked or retried OAuth callback),
// so exactly one subscription survives and the swap is never half done.
func (s *PostgresStore) ReplaceAntigravitySubscription(ctx context.Context, sub *types.AntigravitySubscription) (*types.AntigravitySubscription, error) {
	if sub.ID == "" {
		sub.ID = system.GenerateAntigravitySubscriptionID()
	}
	if sub.OwnerID == "" || sub.OwnerType == "" || sub.EncryptedCredentials == "" || sub.CreatedBy == "" {
		return nil, fmt.Errorf("owner, encrypted credentials, and creator are required")
	}
	sub.Created = time.Now()
	sub.Updated = sub.Created
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('antigravity_subscription'), hashtext(?))", sub.OwnerID).Error; err != nil {
			return fmt.Errorf("lock owner's Antigravity subscriptions: %w", err)
		}
		if err := tx.Where("owner_id = ? AND owner_type = ?", sub.OwnerID, sub.OwnerType).Delete(&types.AntigravitySubscription{}).Error; err != nil {
			return fmt.Errorf("delete replaced Antigravity subscriptions: %w", err)
		}
		return tx.Create(sub).Error
	})
	if err != nil {
		return nil, err
	}
	// Not re-read: once the lock is released a concurrent sign-in may already
	// have replaced this row.
	return sub, nil
}

func (s *PostgresStore) GetAntigravitySubscription(ctx context.Context, id string) (*types.AntigravitySubscription, error) {
	var sub types.AntigravitySubscription
	if err := s.gdb.WithContext(ctx).Where("id = ?", id).First(&sub).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &sub, nil
}

func (s *PostgresStore) GetAntigravitySubscriptionForOwner(ctx context.Context, ownerID string, ownerType types.OwnerType) (*types.AntigravitySubscription, error) {
	var sub types.AntigravitySubscription
	if err := s.gdb.WithContext(ctx).Where("owner_id = ? AND owner_type = ?", ownerID, ownerType).Order("created DESC").First(&sub).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &sub, nil
}

// UpdateAntigravitySubscriptionCredentialsIfNewer stores credentials a
// container captured after antigravity-acp rewrote its token. Several desktops can
// share one subscription, so the conditional write keeps the newest capture.
func (s *PostgresStore) UpdateAntigravitySubscriptionCredentialsIfNewer(ctx context.Context, id, encryptedCredentials string, capturedAt time.Time) (bool, error) {
	result := s.gdb.WithContext(ctx).Model(&types.AntigravitySubscription{}).
		Where("id = ? AND (last_refreshed_at IS NULL OR last_refreshed_at < ?)", id, capturedAt).
		Updates(map[string]interface{}{
			"encrypted_credentials": encryptedCredentials,
			"last_refreshed_at":     capturedAt,
			"status":                "active",
			"updated":               time.Now(),
		})
	return result.RowsAffected == 1, result.Error
}

// SetAntigravitySubscriptionStatus records whether the stored token still
// works ("active") or Google refused it ("error").
func (s *PostgresStore) SetAntigravitySubscriptionStatus(ctx context.Context, id, status string) error {
	return s.gdb.WithContext(ctx).Model(&types.AntigravitySubscription{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{"status": status, "updated": time.Now()}).Error
}

func (s *PostgresStore) DeleteAntigravitySubscription(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("id not specified")
	}
	return s.gdb.WithContext(ctx).Delete(&types.AntigravitySubscription{ID: id}).Error
}

func (s *PostgresStore) ListAntigravitySubscriptions(ctx context.Context, ownerID string) ([]*types.AntigravitySubscription, error) {
	if ownerID == "" {
		return nil, fmt.Errorf("owner id not specified")
	}
	var subs []*types.AntigravitySubscription
	if err := s.gdb.WithContext(ctx).Where("owner_id = ?", ownerID).Order("created DESC").Find(&subs).Error; err != nil {
		return nil, err
	}
	return subs, nil
}

// GetEffectiveAntigravitySubscription prefers the user's own subscription and
// falls back to one the organization owns.
func (s *PostgresStore) GetEffectiveAntigravitySubscription(ctx context.Context, userID, orgID string) (*types.AntigravitySubscription, error) {
	sub, err := s.GetAntigravitySubscriptionForOwner(ctx, userID, types.OwnerTypeUser)
	if err == nil || !errors.Is(err, ErrNotFound) {
		return sub, err
	}
	if orgID == "" {
		return nil, ErrNotFound
	}
	return s.GetAntigravitySubscriptionForOwner(ctx, orgID, types.OwnerTypeOrg)
}
