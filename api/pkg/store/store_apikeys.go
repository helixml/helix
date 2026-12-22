package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/types"
	"gorm.io/gorm"
)

func (s *PostgresStore) CreateAPIKey(ctx context.Context, apiKey *types.ApiKey) (*types.ApiKey, error) {
	if apiKey.Owner == "" {
		return nil, fmt.Errorf("owner not specified")
	}

	if apiKey.Key == "" {
		return nil, fmt.Errorf("key not specified")
	}

	row := *apiKey
	row.Created = time.Now()
	plaintext := ""
	hashed := false
	if apiKey.ShouldHashAtRest() && !types.IsHashedAPIKey(apiKey.Key) {
		plaintext = apiKey.Key
		hashed = true
		row.Key = types.HashAPIKeySecret(plaintext)
		if row.KeyPrefix == "" {
			row.KeyPrefix = types.APIKeyVisiblePrefix(plaintext)
		}
	} else if row.KeyPrefix == "" && !types.IsHashedAPIKey(row.Key) {
		row.KeyPrefix = types.APIKeyVisiblePrefix(row.Key)
	}
	apiKey.Created = row.Created

	err := s.gdb.WithContext(ctx).Create(&row).Error
	if err != nil {
		return nil, err
	}
	var created types.ApiKey
	if err := s.gdb.WithContext(ctx).Where("key = ?", row.Key).First(&created).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if hashed {
		created.Key = plaintext
	}
	return &created, nil
}

func (s *PostgresStore) GetAPIKey(ctx context.Context, query *types.ApiKey) (*types.ApiKey, error) {
	if query.Key == "" && query.Owner == "" {
		return nil, fmt.Errorf("key or owner not specified")
	}

	queryCopy := *query
	db := s.gdb.WithContext(ctx)
	if queryCopy.Key != "" {
		// Never accept a stored digest as a credential: GetAPIKey is an
		// authentication lookup and must require the plaintext secret.
		if strings.HasPrefix(queryCopy.Key, types.HashedAPIKeyPrefix) {
			return nil, ErrNotFound
		}
		rawKey := queryCopy.Key
		queryCopy.Key = ""
		db = db.Where("key IN ?", []string{types.HashAPIKeySecret(rawKey), rawKey})
	}
	var apiKey types.ApiKey
	err := db.Where(&queryCopy).First(&apiKey).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &apiKey, nil
}

func (s *PostgresStore) ListAPIKeys(ctx context.Context, q *ListAPIKeysQuery) ([]*types.ApiKey, error) {
	var apiKeys []*types.ApiKey
	queryAPIKey := &types.ApiKey{
		Owner:          q.Owner,
		OwnerType:      q.OwnerType,
		OrganizationID: q.OrganizationID,
		ProjectID:      q.ProjectID,
	}

	if q.Type != "" {
		queryAPIKey.Type = q.Type
	}

	if q.AppID != "" {
		queryAPIKey.AppID = &sql.NullString{String: q.AppID, Valid: true}
	}

	db := s.gdb.WithContext(ctx).Where(queryAPIKey)
	if q.UserManaged {
		db = db.Where("COALESCE(session_id, '') = '' AND COALESCE(spec_task_id, '') = ''")
	}
	if err := db.Find(&apiKeys).Error; err != nil {
		return nil, err
	}
	return apiKeys, nil
}

func (s *PostgresStore) DeleteAPIKey(ctx context.Context, key string) error {
	if key == "" {
		return fmt.Errorf("key not specified")
	}
	db := s.gdb.WithContext(ctx)
	if types.IsHashedAPIKey(key) {
		db = db.Where(&types.ApiKey{Key: key})
	} else {
		db = db.Where("key IN ?", []string{types.HashAPIKeySecret(key), key})
	}
	return db.Delete(&types.ApiKey{}).Error
}

// migrateHashShowOnceAPIKeys hashes show-once keys (app, org and project
// user-managed keys) that are still stored in plaintext. Idempotent: hashed
// rows are skipped.
func (s *PostgresStore) migrateHashShowOnceAPIKeys(ctx context.Context) error {
	var rows []*types.ApiKey
	if err := s.gdb.WithContext(ctx).
		Where(
			"key NOT LIKE ? AND (type = ? OR COALESCE(app_id, '') <> '' OR (type = ? AND COALESCE(session_id, '') = '' AND COALESCE(spec_task_id, '') = '' AND (COALESCE(organization_id, '') <> '' OR COALESCE(project_id, '') <> '')))",
			types.HashedAPIKeyPrefix+"%", types.APIkeytypeApp, types.APIkeytypeAPI,
		).
		Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if !row.ShouldHashAtRest() || types.IsHashedAPIKey(row.Key) {
			continue
		}
		plaintext := row.Key
		updates := map[string]interface{}{"key": types.HashAPIKeySecret(plaintext)}
		if row.KeyPrefix == "" {
			updates["key_prefix"] = types.APIKeyVisiblePrefix(plaintext)
		}
		err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return tx.Model(&types.ApiKey{}).Where("key = ?", plaintext).Updates(updates).Error
		})
		if err != nil {
			return fmt.Errorf("hash api key %s: %w", types.APIKeyID(plaintext), err)
		}
	}
	return nil
}
