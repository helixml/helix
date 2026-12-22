package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

func newAPIKeyHashStore(t *testing.T) *PostgresStore {
	t.Helper()
	base := GetTestDB()
	schemaName := "apikeyhash_" + strings.ToLower(system.GenerateUUID()[:8])
	require.NoError(t, base.gdb.Exec("CREATE SCHEMA "+schemaName).Error)
	t.Cleanup(func() { base.gdb.Exec("DROP SCHEMA " + schemaName + " CASCADE") })

	cfg := base.cfg
	cfg.Schema = schemaName
	gdb, err := connect(context.Background(), connectConfig{
		host: cfg.Host, port: cfg.Port, schemaName: schemaName, database: cfg.Database,
		username: cfg.Username, password: cfg.Password, ssl: cfg.SSL,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, gdb.AutoMigrate(&types.ApiKey{}))
	return &PostgresStore{cfg: cfg, gdb: gdb}
}

func apiKeyTestSecret(fill string) string {
	return types.APIKeyPrefix + strings.Repeat(fill, 44)
}

func TestCreateGetDeleteHashedAPIKeyRoundtrip(t *testing.T) {
	db := newAPIKeyHashStore(t)
	ctx := context.Background()
	secret := apiKeyTestSecret("app")
	appID := &sql.NullString{String: "app_1", Valid: true}

	created, err := db.CreateAPIKey(ctx, &types.ApiKey{
		Owner: "user_1", OwnerType: types.OwnerTypeUser, Key: secret,
		Name: "app key", Type: types.APIkeytypeApp, AppID: appID,
	})
	require.NoError(t, err)
	require.Equal(t, secret, created.Key, "creation returns the plaintext once")
	require.Equal(t, "hl-appa", created.KeyPrefix)
	require.Equal(t, types.APIKeyID(secret), types.APIKeyID(created.Key))

	var raw types.ApiKey
	require.NoError(t, db.gdb.Where("key = ?", types.HashAPIKeySecret(secret)).First(&raw).Error)
	require.Equal(t, types.HashAPIKeySecret(secret), raw.Key)
	require.NotEqual(t, secret, raw.Key)
	require.Equal(t, "hl-appa", raw.KeyPrefix)
	var plainCount int64
	require.NoError(t, db.gdb.Model(&types.ApiKey{}).Where("key = ?", secret).Count(&plainCount).Error)
	require.Zero(t, plainCount, "plaintext secret must not be stored")

	got, err := db.GetAPIKey(ctx, &types.ApiKey{Key: secret})
	require.NoError(t, err)
	require.Equal(t, types.HashAPIKeySecret(secret), got.Key)
	require.Equal(t, "hl-appa", got.KeyPrefix)

	// Pass-the-hash must fail: GetAPIKey never authenticates a stored digest.
	_, err = db.GetAPIKey(ctx, &types.ApiKey{Key: types.HashAPIKeySecret(secret)})
	require.ErrorIs(t, err, ErrNotFound)

	// A wrong owner filter does not match.
	_, err = db.GetAPIKey(ctx, &types.ApiKey{Key: secret, Owner: "user_2"})
	require.ErrorIs(t, err, ErrNotFound)

	require.NoError(t, db.DeleteAPIKey(ctx, secret))
	_, err = db.GetAPIKey(ctx, &types.ApiKey{Key: secret})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestCreateAPIKeyHashesOrgAndProjectKeysButNotPersonalOrSession(t *testing.T) {
	db := newAPIKeyHashStore(t)
	ctx := context.Background()

	cases := []struct {
		name   string
		key    *types.ApiKey
		hashed bool
	}{
		{"org", &types.ApiKey{Name: "org", Type: types.APIkeytypeAPI, OrganizationID: "org_1"}, true},
		{"project", &types.ApiKey{Name: "project", Type: types.APIkeytypeAPI, ProjectID: "prj_1"}, true},
		{"personal", &types.ApiKey{Name: "personal", Type: types.APIkeytypeAPI}, false},
		{"org session", &types.ApiKey{Name: "session", Type: types.APIkeytypeAPI, OrganizationID: "org_1", SessionID: "ses_1"}, false},
		{"spec task", &types.ApiKey{Name: "task", Type: types.APIkeytypeAPI, ProjectID: "prj_1", SpecTaskID: "spt_1"}, false},
		{"embed", &types.ApiKey{Name: "embed", Type: types.APIkeytypeEmbed, SpecTaskID: "spt_1"}, false},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			secret := apiKeyTestSecret(string(rune('a' + i)))
			c.key.Key = secret
			c.key.Owner = "user_1"
			c.key.OwnerType = types.OwnerTypeUser
			created, err := db.CreateAPIKey(ctx, c.key)
			require.NoError(t, err)
			require.Equal(t, secret, created.Key)
			require.NotEmpty(t, created.KeyPrefix)

			var raw types.ApiKey
			require.NoError(t, db.gdb.Where("owner = ? AND name = ?", "user_1", c.key.Name).First(&raw).Error)
			if c.hashed {
				require.Equal(t, types.HashAPIKeySecret(secret), raw.Key)
				require.Equal(t, types.APIKeyVisiblePrefix(secret), raw.KeyPrefix)
			} else {
				require.Equal(t, secret, raw.Key)
			}

			// Delete by derived ID lookup: delete the row using its stored key.
			require.NoError(t, db.DeleteAPIKey(ctx, raw.Key))
		})
	}
}

func TestMigrateHashShowOnceAPIKeys(t *testing.T) {
	db := newAPIKeyHashStore(t)
	ctx := context.Background()

	appPlain := apiKeyTestSecret("m")
	orgPlain := apiKeyTestSecret("n")
	projectPlain := apiKeyTestSecret("o")
	personalPlain := apiKeyTestSecret("p")
	sessionPlain := apiKeyTestSecret("q")
	alreadyHashed := types.HashAPIKeySecret(apiKeyTestSecret("r"))
	appID := &sql.NullString{String: "app_1", Valid: true}

	rows := []*types.ApiKey{
		{Key: appPlain, Owner: "u", OwnerType: types.OwnerTypeUser, Name: "app", Type: types.APIkeytypeApp, AppID: appID},
		{Key: orgPlain, Owner: "u", OwnerType: types.OwnerTypeUser, Name: "org", Type: types.APIkeytypeAPI, OrganizationID: "org_1", KeyPrefix: "hl-nnnn"},
		{Key: projectPlain, Owner: "u", OwnerType: types.OwnerTypeUser, Name: "project", Type: types.APIkeytypeAPI, ProjectID: "prj_1"},
		{Key: personalPlain, Owner: "u", OwnerType: types.OwnerTypeUser, Name: "personal", Type: types.APIkeytypeAPI},
		{Key: sessionPlain, Owner: "u", OwnerType: types.OwnerTypeUser, Name: "session", Type: types.APIkeytypeAPI, OrganizationID: "org_1", SessionID: "ses_1"},
		{Key: alreadyHashed, Owner: "u", OwnerType: types.OwnerTypeUser, Name: "already", Type: types.APIkeytypeApp, KeyPrefix: "hl-rrrr"},
	}
	for _, row := range rows {
		require.NoError(t, db.gdb.Create(row).Error)
	}

	require.NoError(t, db.migrateHashShowOnceAPIKeys(ctx))
	// Idempotent second run.
	require.NoError(t, db.migrateHashShowOnceAPIKeys(ctx))

	getRaw := func(key string) types.ApiKey {
		var row types.ApiKey
		require.NoError(t, db.gdb.Where("key = ?", key).First(&row).Error)
		return row
	}
	require.Equal(t, types.HashAPIKeySecret(appPlain), getRaw(types.HashAPIKeySecret(appPlain)).Key)
	require.Equal(t, types.APIKeyVisiblePrefix(appPlain), getRaw(types.HashAPIKeySecret(appPlain)).KeyPrefix)
	require.Equal(t, types.HashAPIKeySecret(orgPlain), getRaw(types.HashAPIKeySecret(orgPlain)).Key)
	require.Equal(t, "hl-nnnn", getRaw(types.HashAPIKeySecret(orgPlain)).KeyPrefix)
	require.Equal(t, types.HashAPIKeySecret(projectPlain), getRaw(types.HashAPIKeySecret(projectPlain)).Key)
	require.Equal(t, types.APIKeyVisiblePrefix(projectPlain), getRaw(types.HashAPIKeySecret(projectPlain)).KeyPrefix)
	require.Equal(t, personalPlain, getRaw(personalPlain).Key)
	require.Equal(t, sessionPlain, getRaw(sessionPlain).Key)
	require.Equal(t, alreadyHashed, getRaw(alreadyHashed).Key)
	require.Equal(t, "hl-rrrr", getRaw(alreadyHashed).KeyPrefix)
}
