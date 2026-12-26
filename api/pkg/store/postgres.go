package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	_ "github.com/doug-martin/goqu/v9/dialect/postgres" // postgres query builder
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres" // postgres migrations
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/lib/pq" // enable postgres driver

	"github.com/helixml/helix/api/pkg/config"
	orggorm "github.com/helixml/helix/api/pkg/org/infrastructure/persistence/gorm"
	"github.com/helixml/helix/api/pkg/orgstore"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

type PostgresStore struct {
	cfg config.Store
	*SecretIntakePersistence
	*SessionSecretRequestPersistence

	gdb    *gorm.DB
	pubsub pubsub.PubSub

	// Embedded org/tenant subsystem (Organizations, Teams, Memberships, Roles,
	// Invitations, AccessGrants + RBAC). Its methods are promoted onto
	// PostgresStore, satisfying the store.Store org methods. Single source of
	// truth, shared with downstream services (HelixOS) via the orgstore package.
	*orgstore.Store
}

// GormDB returns the underlying *gorm.DB so adjacent subsystems
// (notably the embedded helix-org org-store, H4.3) can land their
// own tables in the same Postgres database without opening a
// second connection pool. The connection lifecycle stays owned by
// PostgresStore; callers must not call (*sql.DB).Close on it.
func (s *PostgresStore) GormDB() *gorm.DB {
	return s.gdb
}

func NewPostgresStore(
	cfg config.Store,
	pubsub pubsub.PubSub,
) (*PostgresStore, error) {

	schema.RegisterSerializer("json", schema.JSONSerializer{})

	// Waiting for connection
	gormDB, err := connect(context.Background(), connectConfig{
		host:            cfg.Host,
		port:            cfg.Port,
		schemaName:      cfg.Schema,
		database:        cfg.Database,
		username:        cfg.Username,
		password:        cfg.Password,
		ssl:             cfg.SSL,
		idleConns:       cfg.IdleConns,
		maxConns:        cfg.MaxConns,
		maxConnIdleTime: cfg.MaxConnIdleTime,
		maxConnLifetime: cfg.MaxConnLifetime,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to Postgres: %w", err)
	}

	store := &PostgresStore{
		cfg:                             cfg,
		gdb:                             gormDB,
		pubsub:                          pubsub,
		Store:                           orgstore.New(gormDB),
		SecretIntakePersistence:         NewSecretIntakePersistence(gormDB),
		SessionSecretRequestPersistence: NewSessionSecretRequestPersistence(gormDB),
	}

	if cfg.AutoMigrate {
		err = store.autoMigrate()
		if err != nil {
			return nil, fmt.Errorf("there was an error doing the automigration: %s", err.Error())
		}
	}

	if cfg.SeedModels {
		err = store.seedModels(context.Background())
		if err != nil {
			return nil, fmt.Errorf("failed to seed models: %w", err)
		}
	}

	return store, nil
}

func (s *PostgresStore) Close() error {
	sqlDB, err := s.gdb.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

type MigrationScript struct {
	Name   string `gorm:"primaryKey"`
	HasRun bool
}

// skipAutoMigrate reports whether HELIX_SKIP_AUTOMIGRATE=1 applies to schema.
// CI sets it when migrations run in a separate step before parallel tests. It
// only covers the public schema: tests that create their own schemas still need
// migrations.
func skipAutoMigrate(schema string) bool {
	return os.Getenv("HELIX_SKIP_AUTOMIGRATE") == "1" && (schema == "" || schema == "public")
}

func (s *PostgresStore) autoMigrate() error {
	if skipAutoMigrate(s.cfg.Schema) {
		log.Debug().Msg("skipping automigrate for public schema (HELIX_SKIP_AUTOMIGRATE=1)")
		return nil
	}

	// If schema is specified, check if it exists and if not - create it
	if s.cfg.Schema != "" {
		err := s.gdb.WithContext(context.Background()).Exec(fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", s.cfg.Schema)).Error
		if err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), migrationLockWait)
	defer cancel()
	return s.withMigrationLock(ctx, s.runMigrations)
}

const (
	// migrationLockPollInterval is how often a process waiting for another
	// one's migration retries the advisory lock.
	migrationLockPollInterval = 500 * time.Millisecond
	// migrationLockWait bounds how long startup waits for another process's
	// migration; past it startup fails instead of hanging on a stuck holder.
	migrationLockWait = 30 * time.Minute
)

// withMigrationLock runs migrate while holding a Postgres advisory lock scoped
// to this database and schema, so API replicas starting together migrate one
// at a time instead of racing on CREATE TABLE / CREATE TYPE (which fails with
// a duplicate key on pg_type_typname_nsp_index).
//
// The lock is polled with pg_try_advisory_lock rather than awaited with
// pg_advisory_lock: a backend blocked inside pg_advisory_lock holds a
// snapshot, and the holder's CREATE INDEX CONCURRENTLY waits for every older
// snapshot to finish, which would deadlock the two processes. The lock is held
// on a dedicated connection and released when it closes, including when the
// process dies mid-migration.
func (s *PostgresStore) withMigrationLock(ctx context.Context, migrate func() error) error {
	sqlDB, err := s.gdb.DB()
	if err != nil {
		return fmt.Errorf("get sql db: %w", err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("get migration lock connection: %w", err)
	}
	defer conn.Close()

	key := "helix-automigrate:" + s.cfg.Schema
	for logged := false; ; {
		var acquired bool
		if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtext($1))", key).Scan(&acquired); err != nil {
			return fmt.Errorf("acquire migration lock: %w", err)
		}
		if acquired {
			break
		}
		if !logged {
			log.Info().Str("schema", s.cfg.Schema).Msg("waiting for another process to finish database migrations")
			logged = true
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("acquire migration lock: %w", ctx.Err())
		case <-time.After(migrationLockPollInterval):
		}
	}

	migrateErr := migrate()
	if _, err := conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock(hashtext($1))", key); err != nil && migrateErr == nil {
		return fmt.Errorf("release migration lock: %w", err)
	}
	return migrateErr
}

// runMigrations performs the actual database migrations.
func (s *PostgresStore) runMigrations() error {
	// Running migrations from ./migrations directory,
	// ref: https://github.com/golang-migrate/migrate
	err := s.MigrateUp()
	if err != nil {
		log.Err(err).Msg("there was an error doing the automigration, some functionality may not work")
		return fmt.Errorf("failed to run version migrations: %w", err)
	}

	// One-time schema fix: change prompt_history_entries.interrupt default from TRUE to FALSE.
	// Queue mode (interrupt=false) is the safe default — interrupt mode is the exceptional case.
	// GORM AutoMigrate doesn't change column defaults, so we do it here manually.
	// The IF EXISTS + ALTER is idempotent — safe to run on every startup.
	if s.gdb.Migrator().HasTable(&types.PromptHistoryEntry{}) {
		if err := s.gdb.WithContext(context.Background()).Exec(
			"ALTER TABLE prompt_history_entries ALTER COLUMN interrupt SET DEFAULT false",
		).Error; err != nil {
			return fmt.Errorf("failed to fix prompt_history_entries interrupt default: %w", err)
		}
	}

	// One-time data fix: truncate oversized session names before AutoMigrate
	// adds the varchar(255) constraint. Safe to run on every startup because
	// the WHERE clause makes it a no-op once all names are within bounds.
	// Input validation in CreateSession/UpdateSession/UpdateSessionName now
	// prevents new oversized names from being written.
	// Skip on fresh databases where the sessions table doesn't exist yet.
	if s.gdb.Migrator().HasTable(&types.Session{}) {
		if err := s.gdb.WithContext(context.Background()).Exec(
			"UPDATE sessions SET name = LEFT(name, 255) WHERE LENGTH(name) > 255",
		).Error; err != nil {
			return fmt.Errorf("failed to truncate oversized session names: %w", err)
		}
	}

	err = s.gdb.WithContext(context.Background()).AutoMigrate(
		&types.Organization{},
		&types.User{},
		&types.Team{},
		&types.TeamMembership{},
		&types.Role{},
		&types.OrganizationMembership{},
		&types.OrganizationInvitation{},
		&types.AccessGrant{},
		&types.AccessGrantRoleBinding{},
		&types.UserMeta{},
		&types.Session{},
		&types.Interaction{},
		&types.App{},
		&types.ApiKey{},
		&types.Tool{},
		&types.Knowledge{},
		&types.KnowledgeVersion{},
		&types.DataEntity{},
		&types.LLMCall{},
		&MigrationScript{},
		&types.Secret{},
		&types.LicenseKey{},
		&types.ProviderEndpoint{},
		&types.OAuthProvider{},
		&types.OAuthConnection{},
		&types.OAuthRequestToken{},
		&types.UserSession{},
		&types.GitProviderConnection{},
		&types.ServiceConnection{},
		&types.UsageMetric{},
		&types.Model{},
		&types.DynamicModelInfo{},
		&types.StepInfo{},
		&types.RunnerProfile{},
		&types.RunnerAssignment{},
		&types.RunnerToken{},
		&types.SlackThread{},
		&types.TeamsThread{},
		&types.CrispThread{},
		&types.TriggerConfiguration{},
		&types.TriggerExecution{},
		&types.SystemSettings{},
		&types.Wallet{},
		&types.Transaction{},
		&types.WebSearchRequest{},
		&types.TopUp{},
		&types.SubscriptionInvoiceCredit{},
		&types.Project{},
		&types.Artifact{},
		&types.ArtifactVersion{},
		&types.SecretIntake{},
		&types.SessionSecretRequest{},
		&types.WebhookEndpoint{},
		&types.WebhookEvent{},
		&types.WebhookDelivery{},
		&types.ProjectAuditLog{},   // Audit trail for project activity
		&types.OrgAuditLog{},       // Audit trail for Helix org activity
		&types.RequestAuditEvent{}, // Audit trail for API requests (incident forensics)
		&types.IdentityAttestationRedemption{},
		&types.SampleProject{},
		&types.SpecTask{},
		&types.SpecTaskWorkSession{},
		&types.SpecTaskZedThread{},
		&types.SpecTaskExternalAgent{},
		&types.SpecTaskDesignReview{},
		&types.SpecTaskPRProposal{},
		&types.SpecTaskDesignReviewComment{},
		&types.SpecTaskDesignReviewCommentReply{},
		&types.SpecTaskGitPushEvent{},
		&types.SpecTaskAttachment{},
		&types.GitRepository{},
		&types.GitPullRequest{},
		&types.ProjectRepository{}, // Junction table for project-repository many-to-many relationship
		&types.SpecTaskImplementationTask{},
		&types.AgentRunner{},
		&types.ZedSettingsOverride{},
		&types.Memory{},
		&types.SandboxInstance{},
		&types.Sandbox{},
		&types.SandboxRun{},
		&types.OrgCodeAgentHarness{},
		&types.DiskUsageHistory{},
		&types.GuidelinesHistory{},
		&types.PromptHistoryEntry{},
		&types.GlobalCounter{},
		&types.CloneGroup{},
		&types.ClaudeSubscription{},
		&types.CodexSubscription{},
		&types.AntigravitySubscription{},
		&types.AttentionEvent{},
		&types.EvaluationSuite{},
		&types.EvaluationRun{},
		&types.VHostRoute{},
		&types.ProjectWebServiceState{},
		&types.WebServiceDeploy{},
		&types.SandboxCacheState{}, // golden_builds
		&types.WebPage{},
	)
	if err != nil {
		return err
	}
	if err := s.migrateHashShowOnceAPIKeys(context.Background()); err != nil {
		return fmt.Errorf("failed to hash show-once API keys: %w", err)
	}
	if err := s.gdb.Set("gorm:table_options", "PARTITION BY RANGE (created)").AutoMigrate(&llmCallPayload{}); err != nil {
		return err
	}
	var invalid bool
	if err := s.gdb.Raw("SELECT EXISTS (SELECT FROM pg_index WHERE indexrelid = to_regclass('idx_llm_calls_legacy_payload') AND NOT indisvalid)").Scan(&invalid).Error; err != nil {
		return err
	}
	if invalid {
		if err := s.gdb.Exec("DROP INDEX CONCURRENTLY idx_llm_calls_legacy_payload").Error; err != nil {
			return err
		}
	}
	if err := s.gdb.Exec("CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_llm_calls_legacy_payload ON llm_calls (created,id) WHERE " + legacyPayload).Error; err != nil {
		return err
	}
	// users.token held whatever bearer token a request carried when the row
	// was last saved. User.Token is no longer persisted; clear stored values.
	// A no-op once cleared, and skipped where the column never existed.
	if s.gdb.Migrator().HasColumn("users", "token") {
		if err := s.gdb.WithContext(context.Background()).Exec(
			"UPDATE users SET token = '' WHERE token IS NOT NULL AND token <> ''",
		).Error; err != nil {
			return fmt.Errorf("failed to clear stored user tokens: %w", err)
		}
	}
	if err := s.gdb.WithContext(context.Background()).Exec(
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_llm_calls_request_id ON llm_calls (request_id)",
	).Error; err != nil {
		return fmt.Errorf("failed to create llm_calls request ID index: %w", err)
	}
	// Expression index for the sessions.config lookups in
	// GetProjectExploratorySession (config->>'project_id' = ? AND
	// config->>'session_role' = ?). The org-bot transcript Mirror polls that
	// lookup every 5s per tracked worker, so without an index each call is a
	// parallel seq scan of the whole sessions table — that pinned all 16 cores
	// of the prod runner on 2026-10-04 (~29 concurrent scans, ~850ms each over
	// 350k rows). In code, not a migrations/*.sql file: golang-migrate runs
	// before AutoMigrate creates the table on fresh databases, and CONCURRENTLY
	// must stay a lone statement (it cannot run in a transaction block, so it
	// can't be combined with an existence guard in one batch). IF NOT EXISTS
	// keeps every restart a no-op once built.
	if err := s.gdb.WithContext(context.Background()).Exec(
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_sessions_config_project_id_session_role ON sessions ((config->>'project_id'), (config->>'session_role'))",
	).Error; err != nil {
		return fmt.Errorf("failed to create sessions config lookup index: %w", err)
	}
	if err := s.gdb.WithContext(context.Background()).Exec(
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_sessions_config_provider_recovery_provider ON sessions ((config->'provider_recovery'->>'provider'))",
	).Error; err != nil {
		return fmt.Errorf("failed to create sessions provider recovery index: %w", err)
	}
	// One interaction per agent-reported user entry: overlapping readers of a
	// reconnecting agent can both pass the read-side dedupe in
	// userEntryAlreadyRecorded, and this index makes the second insert fail
	// (CreateInteraction reports it as ErrDuplicateExternalAgentUserEntry).
	// The text is part of the key, matching the read-side rule: an index an
	// agent restart renumbered can carry a genuinely new message. Partial, so
	// turns Helix sent (no entry id) are unaffected; CONCURRENTLY for the same
	// reason as the sessions indexes above.
	if err := s.gdb.WithContext(context.Background()).Exec(
		"CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS " + externalAgentUserEntryIndex +
			" ON interactions (session_id, generation_id, external_agent_user_thread_id, external_agent_user_entry_id, md5(prompt_message))" +
			" WHERE external_agent_user_entry_id <> ''",
	).Error; err != nil {
		return fmt.Errorf("failed to create interactions external agent user entry index: %w", err)
	}
	if err := s.backfillAgentKinds(context.Background()); err != nil {
		return err
	}
	if err := s.backfillEmailVerified(context.Background()); err != nil {
		return err
	}
	if err := s.backfillSessionAgentConnections(context.Background()); err != nil {
		return err
	}

	// Relax prompt_history_entries.spec_task_id / project_id to nullable. The
	// queue is now session-scoped: general/system sends (org bots via
	// POST /sessions/{id}/messages, and any non-spec-task session send) enqueue
	// by session with no spec task. AutoMigrate does not reliably DROP NOT NULL,
	// so do it explicitly. Idempotent — DROP NOT NULL on an already-nullable
	// column is a no-op.
	if s.gdb.Migrator().HasTable(&types.PromptHistoryEntry{}) {
		if err := s.gdb.WithContext(context.Background()).Exec(
			"ALTER TABLE prompt_history_entries ALTER COLUMN spec_task_id DROP NOT NULL, ALTER COLUMN project_id DROP NOT NULL",
		).Error; err != nil {
			return fmt.Errorf("failed to relax prompt_history_entries not-null constraints: %w", err)
		}
	}

	// One-time data fix: backfill secret scope for rows created before the
	// column existed. AutoMigrate adds the column with default 'dev', but
	// pre-existing rows can end up NULL/empty depending on the driver, so we
	// normalise them to 'dev' — the default scope, which also exactly preserves
	// the pre-feature behaviour (project secrets were dev-only). Idempotent.
	if s.gdb.Migrator().HasTable(&types.Secret{}) {
		if err := s.gdb.WithContext(context.Background()).Exec(
			"UPDATE secrets SET scope = 'dev' WHERE scope IS NULL OR scope = ''",
		).Error; err != nil {
			return fmt.Errorf("failed to backfill secret scope: %w", err)
		}
	}

	// One-time backfill: link pre-existing session-backed sandbox rows to the
	// helix-org bot whose session owns them. New rows get org_bot_id from the
	// executor at BeginSession; idempotent because the WHERE excludes rows
	// already linked.
	if s.gdb.Migrator().HasTable(&types.Sandbox{}) && s.gdb.Migrator().HasTable(&types.Session{}) {
		if err := s.gdb.WithContext(context.Background()).Exec(
			`UPDATE sandboxes SET org_bot_id = s.config->>'org_worker_id'
			 FROM sessions s
			 WHERE sandboxes.session_id = s.id
			   AND COALESCE(sandboxes.org_bot_id, '') = ''
			   AND COALESCE(s.config->>'org_worker_id', '') <> ''`,
		).Error; err != nil {
			return fmt.Errorf("failed to backfill sandboxes.org_bot_id: %w", err)
		}
	}

	// One-time backfill: seed the run ledger from sandboxes that ran before it
	// existed. A row only remembers its latest run, so this is one run per
	// sandbox; idempotent because rows that already have a run are skipped.
	if err := s.gdb.WithContext(context.Background()).Exec(
		`INSERT INTO sandbox_runs (id, sandbox_id, organization_id, runtime, v_cpus, started_at, stopped_at)
		 SELECT 'sbrun_' || sb.id, sb.id, sb.organization_id, sb.runtime, GREATEST(sb.v_cpus, 1), sb.started_at,
		        CASE WHEN sb.status = ? AND sb.deleted_at IS NULL THEN NULL
		             ELSE GREATEST(sb.started_at, COALESCE(sb.stopped_at, sb.deleted_at, sb.updated_at, sb.started_at)) END
		 FROM sandboxes sb
		 WHERE sb.started_at IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM sandbox_runs r WHERE r.sandbox_id = sb.id)
		 ON CONFLICT (id) DO NOTHING`,
		types.SandboxStatusRunning,
	).Error; err != nil {
		return fmt.Errorf("failed to backfill sandbox_runs: %w", err)
	}

	if err := s.encryptLegacyPlaintextSecrets(context.Background(), encryptLegacySecretsBatchSize); err != nil {
		return err
	}

	if err := s.reencryptDefaultKeySecrets(context.Background(), encryptLegacySecretsBatchSize); err != nil {
		return err
	}

	if err := s.migrateGoldenBuildsFromProjectMetadata(context.Background()); err != nil {
		return fmt.Errorf("failed to migrate golden build state out of project metadata: %w", err)
	}

	err = s.AutoMigrateRoleConfig(context.Background())
	if err != nil {
		return err
	}

	if err := createFK(s.gdb, types.OrganizationMembership{}, types.Organization{}, "organization_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.OrganizationInvitation{}, types.Organization{}, "organization_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.Team{}, types.Organization{}, "organization_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.Role{}, types.Organization{}, "organization_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.TeamMembership{}, types.Team{}, "team_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.TeamMembership{}, types.User{}, "user_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.AccessGrantRoleBinding{}, types.AccessGrant{}, "access_grant_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.AccessGrant{}, types.Organization{}, "organization_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.ApiKey{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.KnowledgeVersion{}, types.Knowledge{}, "knowledge_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.StepInfo{}, types.Session{}, "session_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.Interaction{}, types.Session{}, "session_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.SlackThread{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.CrispThread{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.TriggerConfiguration{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.TriggerExecution{}, types.TriggerConfiguration{}, "trigger_configuration_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.Memory{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.EvaluationRun{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	if err := createFK(s.gdb, types.EvaluationSuite{}, types.App{}, "app_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK")
	}

	// Project-Repository junction table FKs (cascade delete when project or repo is deleted)
	if err := createFK(s.gdb, types.ProjectRepository{}, types.Project{}, "project_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK for project_repositories -> projects")
	}
	if err := createFK(s.gdb, types.ProjectRepository{}, types.GitRepository{}, "repository_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK for project_repositories -> git_repositories")
	}

	if err := createFK(s.gdb, types.SandboxCacheState{}, types.Project{}, "project_id", "id", "CASCADE", "CASCADE"); err != nil {
		log.Err(err).Msg("failed to add DB FK for golden_builds -> projects")
	}

	// Ensure default project exists for spec tasks
	if err := s.ensureDefaultProject(context.Background()); err != nil {
		log.Err(err).Msg("failed to ensure default project exists")
		return err
	}

	// helix-org's org_* tables reference organizations, so they migrate last.
	if err := orggorm.Migrate(s.gdb, orggorm.Options{InstallOrganizationFK: true}); err != nil {
		return fmt.Errorf("failed to migrate helix-org tables: %w", err)
	}

	return nil
}

type namedTable interface {
	TableName() string
}

// createFK creates a foreign key relationship between two tables.
//
// The argument `src` is the table with the field (`fk`) which refers to the field `pk` in the other (`dest`) table.
func createFK(db *gorm.DB, src, dst interface{}, fk, pk string, onDelete, onUpdate string) error {
	var (
		srcTableName string
		dstTableName string
	)

	sourceType := reflect.TypeOf(src)
	_, ok := sourceType.MethodByName("TableName")
	if ok {
		srcTableName = src.(namedTable).TableName()
	} else {
		srcTableName = db.NamingStrategy.TableName(sourceType.Name())
	}

	destinationType := reflect.TypeOf(dst)
	_, ok = destinationType.MethodByName("TableName")
	if ok {
		dstTableName = dst.(namedTable).TableName()
	} else {
		dstTableName = db.NamingStrategy.TableName(destinationType.Name())
	}

	// Dealing with custom table names that contain schema in them
	// Use a hash-based approach to ensure constraint names stay under PostgreSQL's 63-character limit
	// while remaining deterministic and avoiding collisions
	constraintName := generateConstraintName(srcTableName, dstTableName, fk)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if !db.Migrator().HasConstraint(src, constraintName) {
		err := db.WithContext(ctx).Exec(fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s(%s) ON DELETE %s ON UPDATE %s",
			srcTableName,
			constraintName,
			fk,
			dstTableName,
			pk,
			onDelete,
			onUpdate)).Error
		if err != nil && !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}
	return nil
}

// generateConstraintName creates a deterministic constraint name that stays under PostgreSQL's 63-character limit
// It uses a hash-based approach to avoid collisions while keeping names readable
func generateConstraintName(srcTableName, dstTableName, fkColumn string) string {
	// Extract just the table names without schema prefixes for readability
	srcTable := extractTableName(srcTableName)
	dstTable := extractTableName(dstTableName)

	// Create a base name that's human-readable
	baseName := fmt.Sprintf("fk_%s_%s_%s", srcTable, dstTable, fkColumn)

	// If the base name is short enough AND the table names don't contain schema prefixes, use it as-is
	if len(baseName) <= 63 && !strings.Contains(srcTableName, ".") && !strings.Contains(dstTableName, ".") {
		return baseName
	}

	// Otherwise, create a hash-based name that includes the full table names for uniqueness
	// This ensures different schemas produce different constraint names
	fullName := fmt.Sprintf("%s_%s_%s", srcTableName, dstTableName, fkColumn)
	hash := sha256.Sum256([]byte(fullName))
	hashStr := hex.EncodeToString(hash[:])[:16] // Use first 16 characters of hash

	// Create a constraint name that's guaranteed to be under 63 characters
	constraintName := fmt.Sprintf("fk_%s_%s_%s", srcTable, dstTable, hashStr)

	// Final safety check - truncate if still too long (shouldn't happen with our format)
	if len(constraintName) > 63 {
		constraintName = constraintName[:63]
	}

	return constraintName
}

// extractTableName extracts the table name from a potentially schema-qualified table name
func extractTableName(fullTableName string) string {
	parts := strings.Split(fullTableName, ".")
	if len(parts) > 1 {
		return parts[len(parts)-1] // Return the last part (table name)
	}
	return fullTableName
}

type Scanner interface {
	Scan(dest ...interface{}) error
}

// Compile-time interface check:
var _ Store = (*PostgresStore)(nil)

func (s *PostgresStore) MigrateUp() error {
	migrations, err := s.GetMigrations()
	if err != nil {
		return err
	}

	err = migrations.Up()
	if err != migrate.ErrNoChange {
		return err
	}
	return nil
}

func (s *PostgresStore) MigrateDown() error {
	migrations, err := s.GetMigrations()
	if err != nil {
		return err
	}
	err = migrations.Down()
	if err != migrate.ErrNoChange {
		return err
	}
	return nil
}

//go:embed migrations/*.sql
var fs embed.FS

func (s *PostgresStore) GetMigrations() (*migrate.Migrate, error) {
	files, err := iofs.New(fs, "migrations")
	if err != nil {
		return nil, err
	}

	// Read SSL setting from environment
	sqlSettings := "sslmode=disable"
	if s.cfg.SSL {
		sqlSettings = "sslmode=require"
	}

	if s.cfg.Schema != "" {
		sqlSettings += fmt.Sprintf("&search_path=%s", s.cfg.Schema)
	}

	connectionString := fmt.Sprintf(
		"postgres://%s:%s@%s:%d/%s?%s",
		s.cfg.Username,
		s.cfg.Password,
		s.cfg.Host,
		s.cfg.Port,
		s.cfg.Database,
		sqlSettings,
	)

	migrations, err := migrate.NewWithSourceInstance(
		"iofs",
		files,
		fmt.Sprintf("%s&&x-migrations-table=helix_migrations", connectionString),
	)
	if err != nil {
		return nil, err
	}
	return migrations, nil
}

// Available DB types
const (
	DatabaseTypePostgres = "postgres"
)

type connectConfig struct {
	host            string
	port            int
	schemaName      string
	database        string
	username        string
	password        string
	ssl             bool
	idleConns       int
	maxConns        int
	maxConnIdleTime time.Duration
	maxConnLifetime time.Duration
}

func connect(ctx context.Context, cfg connectConfig) (*gorm.DB, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("sql store startup deadline exceeded")
		default:
			log.Info().
				Str("host", cfg.host).
				Int("port", cfg.port).
				Str("database", cfg.database).
				Msg("connecting to DB")

			var (
				err       error
				dialector gorm.Dialector
			)

			// Read SSL setting from environment
			sslSettings := "sslmode=disable"
			if cfg.ssl {
				sslSettings = "sslmode=require"
			}

			dsn := fmt.Sprintf("user=%s password=%s host=%s port=%d dbname=%s %s",
				cfg.username, cfg.password, cfg.host, cfg.port, cfg.database, sslSettings)

			// When using a custom schema, set search_path so Postgres resolves
			// unqualified table names within that schema. Without this, GORM's
			// NamingStrategy{TablePrefix} can leak FK constraints into the public
			// schema because the connection's search_path defaults to public.
			if cfg.schemaName != "" {
				dsn += fmt.Sprintf(" options='-csearch_path=%s'", cfg.schemaName)
			}

			dialector = gormpostgres.Open(dsn)

			gormConfig := &gorm.Config{
				Logger: NewGormLogger(time.Second, true),
			}

			if cfg.schemaName != "" {
				gormConfig.NamingStrategy = schema.NamingStrategy{
					TablePrefix: cfg.schemaName + ".",
				}
			}

			db, err := gorm.Open(dialector, gormConfig)
			if err != nil {
				time.Sleep(1 * time.Second)

				log.Err(err).Msg("sql store connector can't reach DB, waiting")

				continue
			}

			sqlDB, err := db.DB()
			if err != nil {
				return nil, err
			}
			sqlDB.SetMaxIdleConns(cfg.idleConns)
			sqlDB.SetMaxOpenConns(cfg.maxConns)
			sqlDB.SetConnMaxIdleTime(cfg.maxConnIdleTime)
			sqlDB.SetConnMaxLifetime(cfg.maxConnLifetime)

			log.Info().Msg("sql store connected")

			// success
			return db, nil
		}
	}
}

func (s *PostgresStore) GetAppCount() (int, error) {
	var count int
	err := s.gdb.Raw("SELECT COUNT(*) FROM apps").Scan(&count).Error
	if err != nil {
		return 0, fmt.Errorf("error getting app count: %w", err)
	}
	return count, nil
}

// IncrementProjectTaskNumber atomically increments NextTaskNumber and returns the current value
// Uses raw SQL with RETURNING for database-level atomicity - no race conditions
// Returns the value BEFORE incrementing (so first task gets 1, second gets 2, etc.)
func (s *PostgresStore) IncrementProjectTaskNumber(ctx context.Context, projectID string) (int, error) {
	var currentNumber int
	err := s.gdb.WithContext(ctx).Raw(`
		UPDATE projects
		SET next_task_number = next_task_number + 1
		WHERE id = ?
		RETURNING next_task_number - 1
	`, projectID).Scan(&currentNumber).Error
	if err != nil {
		return 0, fmt.Errorf("error incrementing project task number: %w", err)
	}
	return currentNumber, nil
}

// IncrementGlobalTaskNumber atomically increments the global task counter and returns the new value
// Uses INSERT ON CONFLICT (upsert) to handle first-time creation, then UPDATE RETURNING for atomicity
// Returns the value AFTER incrementing (so first task gets 1, second gets 2, etc.)
func (s *PostgresStore) IncrementGlobalTaskNumber(ctx context.Context) (int, error) {
	var newNumber int
	err := s.gdb.WithContext(ctx).Raw(`
		INSERT INTO global_counters (name, value, updated_at)
		VALUES ('task_number', 1, NOW())
		ON CONFLICT (name) DO UPDATE
		SET value = global_counters.value + 1, updated_at = NOW()
		RETURNING value
	`).Scan(&newNumber).Error
	if err != nil {
		return 0, fmt.Errorf("error incrementing global task number: %w", err)
	}
	return newNumber, nil
}

// SetProjectPrimaryRepository sets the primary repository for a project
func (s *PostgresStore) SetProjectPrimaryRepository(ctx context.Context, projectID string, repoID string) error {
	err := s.gdb.WithContext(ctx).Model(&types.Project{}).Where("id = ?", projectID).Update("default_repo_id", repoID).Error
	if err != nil {
		return fmt.Errorf("error setting project primary repository: %w", err)
	}
	return nil
}

// AttachRepositoryToProject attaches a repository to a project via the junction table.
func (s *PostgresStore) AttachRepositoryToProject(ctx context.Context, projectID string, repoID string) error {
	if projectID == "" || repoID == "" {
		return fmt.Errorf("project id or repository id not specified")
	}

	// Get repository to find organization_id
	repo, err := s.GetGitRepository(ctx, repoID)
	if err != nil {
		return fmt.Errorf("failed to get repository: %w", err)
	}

	// Write to junction table (idempotent - does nothing if already exists)
	err = s.CreateProjectRepository(ctx, projectID, repoID, repo.OrganizationID)
	if err != nil {
		return fmt.Errorf("error creating project repository junction: %w", err)
	}

	return nil
}

// DetachRepositoryFromProject detaches a repository from a specific project.
// NOTE: Signature changed to require projectID since a repo can now be attached to multiple projects.
func (s *PostgresStore) DetachRepositoryFromProject(ctx context.Context, projectID string, repoID string) error {
	if projectID == "" {
		return fmt.Errorf("project id not specified")
	}
	if repoID == "" {
		return fmt.Errorf("repository id not specified")
	}

	// Delete from junction table
	err := s.DeleteProjectRepository(ctx, projectID, repoID)
	if err != nil {
		return fmt.Errorf("error deleting project repository junction: %w", err)
	}

	return nil
}

// CreateSampleProject creates a new sample project
func (s *PostgresStore) CreateSampleProject(ctx context.Context, sample *types.SampleProject) (*types.SampleProject, error) {
	err := s.gdb.WithContext(ctx).Create(sample).Error
	if err != nil {
		return nil, fmt.Errorf("error creating sample project: %w", err)
	}
	return sample, nil
}

// GetSampleProject gets a sample project by ID
func (s *PostgresStore) GetSampleProject(ctx context.Context, id string) (*types.SampleProject, error) {
	var sample types.SampleProject
	err := s.gdb.WithContext(ctx).Where("id = ?", id).First(&sample).Error
	if err != nil {
		return nil, fmt.Errorf("error getting sample project: %w", err)
	}
	return &sample, nil
}

// ListSampleProjects lists all available sample projects
func (s *PostgresStore) ListSampleProjects(ctx context.Context) ([]*types.SampleProject, error) {
	var samples []*types.SampleProject
	err := s.gdb.WithContext(ctx).Order("created_at DESC").Find(&samples).Error
	if err != nil {
		return nil, fmt.Errorf("error listing sample projects: %w", err)
	}
	return samples, nil
}

// DeleteSampleProject deletes a sample project by ID
func (s *PostgresStore) DeleteSampleProject(ctx context.Context, id string) error {
	err := s.gdb.WithContext(ctx).Delete(&types.SampleProject{}, "id = ?", id).Error
	if err != nil {
		return fmt.Errorf("error deleting sample project: %w", err)
	}
	return nil
}

// ensureDefaultProject ensures that the default project exists for spec tasks
// This project is used as a singleton board for all spec tasks until multi-project support is fully implemented
func (s *PostgresStore) ensureDefaultProject(ctx context.Context) error {
	var project types.Project
	err := s.gdb.WithContext(ctx).Where("id = ?", "default").First(&project).Error

	if err == gorm.ErrRecordNotFound {
		// Create default project with board settings
		defaultProject := &types.Project{
			ID:          "default",
			Name:        "Default Project",
			Description: "Default project for spec-driven tasks",
			Status:      "active",
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
			Metadata: types.ProjectMetadata{
				BoardSettings: &types.BoardSettings{
					WIPLimits: types.WIPLimits{
						Planning: 3,
						Review:   2,
					},
				},
			},
		}

		err = s.gdb.WithContext(ctx).Create(defaultProject).Error
		if err != nil {
			return fmt.Errorf("failed to create default project: %w", err)
		}

		log.Info().Msg("Created default project for spec tasks")
		return nil
	} else if err != nil {
		return fmt.Errorf("failed to check for default project: %w", err)
	}

	// Project exists, nothing to do
	return nil
}

// GetDB returns the underlying GORM database connection for testing purposes
// This should only be used in tests when direct database access is needed
func (s *PostgresStore) GetDB() *gorm.DB {
	return s.gdb
}
