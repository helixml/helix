package helix

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	// Register file driver
	"gocloud.dev/blob/fileblob"

	"github.com/helixml/helix/api/pkg/anthropic"
	"github.com/helixml/helix/api/pkg/auth"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/controller/knowledge"
	"github.com/helixml/helix/api/pkg/controller/knowledge/browser"
	"github.com/helixml/helix/api/pkg/crypto"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/extract"
	"github.com/helixml/helix/api/pkg/filestore"
	"github.com/helixml/helix/api/pkg/janitor"
	"github.com/helixml/helix/api/pkg/leader"
	"github.com/helixml/helix/api/pkg/license"
	"github.com/helixml/helix/api/pkg/model"
	"github.com/helixml/helix/api/pkg/netguard"
	"github.com/helixml/helix/api/pkg/notification"
	"github.com/helixml/helix/api/pkg/oauth"
	"github.com/helixml/helix/api/pkg/openai"
	"github.com/helixml/helix/api/pkg/openai/logger"
	"github.com/helixml/helix/api/pkg/openai/manager"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/rag"
	"github.com/helixml/helix/api/pkg/server"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/stripe"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/trigger"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/helixml/helix/api/pkg/version"
	"github.com/helixml/helix/api/pkg/websearch/setup"

	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

func NewServeConfig() (*config.ServerConfig, error) {
	serverConfig, err := config.LoadServerConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load server config: %v", err)
	}

	if serverConfig.Controller.FilestorePresignSecret == "" {
		serverConfig.Controller.FilestorePresignSecret = system.GenerateUUID()
	}

	serverConfig.Janitor.AppURL = serverConfig.WebServer.URL
	serverConfig.Stripe.AppURL = serverConfig.WebServer.URL

	if serverConfig.GitHub.Enabled {
		if serverConfig.GitHub.ClientID == "" {
			return nil, fmt.Errorf("github client id is required")
		}
		if serverConfig.GitHub.ClientSecret == "" {
			return nil, fmt.Errorf("github client secret is required")
		}
	}

	return &serverConfig, nil
}

func NewServeCmd() *cobra.Command {
	serveConfig, err := NewServeConfig()
	if err != nil {
		log.Fatal().Err(err).Msg("failed to create serve options")
	}

	envHelpText := generateEnvHelpText(serveConfig, "")

	var migrateOnly bool

	serveCmd := &cobra.Command{
		Use:     "serve",
		Short:   "Start the helix api server.",
		Long:    "Start the helix api server.",
		Example: "TBD",
		RunE: func(cmd *cobra.Command, _ []string) error {
			// If --migrate-only is set, just run migrations and exit
			if migrateOnly {
				return runMigrationsOnly(serveConfig)
			}

			err := serve(cmd, serveConfig)
			if err != nil {
				log.Fatal().Err(err).Msg("failed to run server")
			}
			return nil
		},
	}

	serveCmd.Flags().BoolVar(&migrateOnly, "migrate-only", false, "Run database migrations and exit (for CI)")
	serveCmd.Long += "\n\nEnvironment Variables:\n\n" + envHelpText

	return serveCmd
}

// runMigrationsOnly runs every database migration (helix, then kodit) and
// exits without starting the server. CI runs it once before parallel test
// steps, and blue/green deploys run it in a one-off container with the new
// image before starting the new colour, which then runs with
// HELIX_SKIP_AUTOMIGRATE=1.
func runMigrationsOnly(cfg *config.ServerConfig) error {
	// Ensure AutoMigrate runs (don't skip it)
	os.Unsetenv("HELIX_SKIP_AUTOMIGRATE")

	ps, err := pubsub.NewInMemoryNats()
	if err != nil {
		return err
	}
	defer ps.Close()

	db, err := store.NewPostgresStore(cfg.Store, ps)
	if err != nil {
		return err
	}
	defer db.Close()

	if err := server.MigrateKodit(context.Background(), cfg); err != nil {
		return err
	}

	log.Info().Msg("migrations completed successfully")
	return nil
}

func getFilestore(ctx context.Context, cfg *config.ServerConfig) (filestore.FileStore, error) {
	var store filestore.FileStore
	if cfg.WebServer.URL == "" {
		return nil, fmt.Errorf("server url is required")
	}
	if cfg.FileStore.Type == types.FileStoreTypeLocalFS {
		if cfg.FileStore.LocalFSPath == "" {
			return nil, fmt.Errorf("local fs path is required")
		}
		rootPath := filepath.Join(cfg.FileStore.LocalFSPath, cfg.Controller.FilePrefixGlobal)
		if _, err := os.Stat(rootPath); os.IsNotExist(err) {
			err := os.MkdirAll(rootPath, 0755)
			if err != nil {
				return nil, err
			}
		}
		store = filestore.NewFileSystemStorage(cfg.FileStore.LocalFSPath, fmt.Sprintf("%s/api/v1/filestore/viewer", cfg.WebServer.URL), cfg.Controller.FilestorePresignSecret)
	} else if cfg.FileStore.Type == types.FileStoreTypeLocalGCS {
		if cfg.FileStore.GCSKeyBase64 != "" {
			keyfile, err := func() (string, error) {
				decoded, err := base64.StdEncoding.DecodeString(cfg.FileStore.GCSKeyBase64)
				if err != nil {
					return "", fmt.Errorf("failed to decode GCS key: %v", err)
				}
				tmpfile, err := os.CreateTemp("", "gcskey")
				if err != nil {
					return "", fmt.Errorf("failed to create temporary file for GCS key: %v", err)
				}
				defer tmpfile.Close()
				if _, err := tmpfile.Write(decoded); err != nil {
					return "", fmt.Errorf("failed to write GCS key to temporary file: %v", err)
				}
				return tmpfile.Name(), nil
			}()
			if err != nil {
				return nil, err
			}
			cfg.FileStore.GCSKeyFile = keyfile
		}
		if cfg.FileStore.GCSKeyFile == "" {
			return nil, fmt.Errorf("gcs key is required")
		}
		if _, err := os.Stat(cfg.FileStore.GCSKeyFile); os.IsNotExist(err) {
			return nil, fmt.Errorf("gcs key file does not exist")
		}
		gcs, err := filestore.NewGCSStorage(ctx, cfg.FileStore.GCSKeyFile, cfg.FileStore.GCSBucket)
		if err != nil {
			return nil, err
		}
		store = gcs
	} else {
		return nil, fmt.Errorf("unknown filestore type: %s", cfg.FileStore.Type)
	}
	// let's make sure the global prefix folder exists
	// from here on it will be user directories being created
	_, err := store.CreateFolder(ctx, cfg.Controller.FilePrefixGlobal)
	if err != nil {
		return nil, err
	}

	// Create the users and apps top-level directories
	_, err = store.CreateFolder(ctx, filepath.Join(cfg.Controller.FilePrefixGlobal, "users"))
	if err != nil {
		return nil, err
	}

	_, err = store.CreateFolder(ctx, filepath.Join(cfg.Controller.FilePrefixGlobal, "apps"))
	if err != nil {
		return nil, err
	}

	return store, nil
}

func serve(cmd *cobra.Command, cfg *config.ServerConfig) error {
	// Ensure all internal service hosts (Chrome, Typesense, Tika, SearXNG, etc.)
	// bypass any configured HTTP proxy. This must run before any HTTP requests
	// so that Go's proxy configuration includes these hosts.
	cfg.EnsureNoProxyForInternalHosts()

	// Validate license key if provided
	var userLicense *license.License
	if cfg.LicenseKey != "" {
		validator := license.NewLicenseValidator()
		var err error
		userLicense, err = validator.Validate(cfg.LicenseKey)
		if err != nil {
			return fmt.Errorf("invalid license key: %w", err)
		}
	}

	system.SetupLogging()
	if cfg.InstanceID != "" {
		log.Logger = log.With().Str("instance", cfg.InstanceID).Logger()
	}

	// Cleanup manager ensures that resources are freed before exiting:
	cm := system.NewCleanupManager()
	defer cm.Cleanup(cmd.Context())

	// Create a cancellable context for license checks
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()

	// Create license manager
	lm := license.NewLicenseManager(userLicense)

	// Run background license checks
	go func() {
		err := lm.Run(ctx)
		if err != nil {
			log.Error().Err(err).Msg("license is not valid anymore")
			// don't actually shut down the server yet, we'll start enforcing licenses in the next version
			// cancel() // Cancel context when license becomes invalid
		}
	}()

	// Run until ctrl+c or SIGTERM (`docker stop`, and the blue/green deploy
	// stopping the old colour), then drain gracefully.
	ctx, signalCancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer signalCancel()

	fs, err := getFilestore(ctx, cfg)
	if err != nil {
		return err
	}

	ps, err := pubsub.New(cfg)
	if err != nil {
		return fmt.Errorf("failed to create pubsub provider: %w", err)
	}

	postgresStore, err := store.NewPostgresStore(cfg.Store, ps)
	if err != nil {
		return err
	}

	// Initialize dynamic providers from environment variable
	err = postgresStore.InitializeDynamicProviders(ctx, cfg.Providers.DynamicProviders)
	if err != nil {
		log.Error().Err(err).Msg("Failed to initialize dynamic providers, continuing with startup")
		// Don't fail the entire startup if dynamic providers fail to initialize
	}

	// Work that must have one owner among the API processes sharing this
	// database (cron, bots, orchestration, startup resets) runs only while
	// this process holds the leader lease. A single instance takes it at
	// boot; in a blue/green deploy the new colour takes it when the old one
	// exits.
	sqlDB, err := postgresStore.GormDB().DB()
	if err != nil {
		return fmt.Errorf("get database handle for leader lease: %w", err)
	}
	elector := leader.New(sqlDB, "helix-leader:"+cfg.Store.Schema)

	if cfg.WebServer.RunnerToken == "" {
		return fmt.Errorf("runner token is required")
	}

	notifier, err := notification.New(&cfg.Notifications, postgresStore,
		netguard.Policy{AllowPrivate: cfg.Tools.AllowPrivateNetworks})
	if err != nil {
		return fmt.Errorf("failed to create notifier: %v", err)
	}

	// HelixAuthenticator handles user management for all auth modes.
	// For OIDC mode, the actual authentication is handled by oidcClient in the server,
	// while HelixAuthenticator handles API key lookups and user database operations.
	crypto.WarnIfDefaultEncryptionKey()

	jwtSecret, err := auth.ResolveJWTSecret(ctx, postgresStore, cfg.Auth.Regular.JWTSecret)
	if err != nil {
		return fmt.Errorf("failed to resolve JWT secret: %v", err)
	}
	authenticator, err := auth.NewHelixAuthenticator(cfg, postgresStore, jwtSecret, notifier)
	if err != nil {
		return fmt.Errorf("failed to create helix authenticator: %v", err)
	}

	janitor := janitor.NewJanitor(cfg.Janitor)

	// External agent executor not used - following GPTScript pattern with WebSocket + PubSub
	log.Info().Msg("Using GPTScript-style external agent pattern (WebSocket + PubSub)")
	var gse external_agent.Executor // nil executor - communication via WebSocket + PubSub

	extractor := extract.NewDefaultExtractor(cfg.TextExtractor.URL)

	// Sandbox-absorbs-runner pivot: RunnerController (the NATS-pub/sub
	// liaison to the old runner image) is gone. Sandboxes now report state
	// via HTTP heartbeats; assignment commands flow back via HTTP polling.
	// No NATS controller needed.

	var appController *controller.Controller

	// Sandbox-absorbs-runner pivot: scheduler / memory estimation /
	// prewarming all gone. The inferencerouter (constructed inside
	// HelixAPIServer) replaces them.
	helixInference := openai.NewInternalHelixServer(cfg, postgresStore, ps)

	var logStores []logger.LogStore

	if !cfg.DisableLLMCallLogging {
		logStores = []logger.LogStore{
			postgresStore,
			// TODO: bigquery
		}
	}

	if !cfg.DisableUsageLogging {
		logStores = append(logStores, logger.NewUsageLogger(postgresStore))
	}

	baseInfoProvider, err := model.NewBaseModelInfoProvider()
	if err != nil {
		return fmt.Errorf("failed to create model info provider: %w", err)
	}

	baseInfoProvider.StartRefresh(ctx, filepath.Join(cfg.FileStore.LocalFSPath, ".models-dev", "catalog.json.gz"))

	// Dynamic info providers allows overriding the base model prices and model information (defining Helix LLM prices)
	dynamicInfoProvider := model.NewDynamicModelInfoProvider(postgresStore, baseInfoProvider)

	providerManager := manager.NewProviderManager(cfg, postgresStore, helixInference, dynamicInfoProvider, logStores...)

	// Sandbox-absorbs-runner pivot: provider manager's runner-availability
	// hint is now driven by the inference router (built into apiServer).
	// SetRunnerController is no-op'd in the provider manager; the helix
	// provider is always listed and individual model availability flows
	// through /v1/models from the router.

	// Will run async and watch for changes in the API keys, non-blocking
	providerManager.StartRefresh(ctx)

	// gitRepositoryService is created early so it can be passed to InitKodit.
	gitRepositoryService := services.NewGitRepositoryService(
		postgresStore,
		cfg.FileStore.LocalFSPath,
		cfg.WebServer.URL,
		"Helix System",
		"system@helix.ml",
	)
	gitRepositoryService.SetOutboundPolicy(netguard.Policy{AllowPrivate: cfg.GitProviders.AllowPrivateNetworks})

	// Initialize kodit once here so that the kodit RAG provider and the API server
	// share a single kodit instance (and therefore a single embedding model / worker pool).
	koditInit, err := server.InitKodit(cfg, gitRepositoryService, postgresStore)
	if err != nil {
		return fmt.Errorf("failed to initialize kodit: %w", err)
	}
	elector.Go("kodit-workers", koditInit.RunWorkers)

	ragClient := rag.NewKoditRAG(koditInit.Service, postgresStore, cfg.FileStore)
	log.Info().Msgf("Using Kodit for RAG")

	// Initialize browser pool
	browserPool, err := browser.New(cfg)
	if err != nil {
		return fmt.Errorf("failed to create browser pool: %w", err)
	}

	webSearch, err := setup.NewProvider(cfg.WebSearch, cfg.Stripe, setup.Deps{
		Store:     postgresStore,
		Providers: providerManager,
		Documents: extractor,
		Browser:   browserPool,
	})
	if err != nil {
		return err
	}
	if webSearch.EgressProxy != nil {
		if err := serveEgressProxy(ctx, cfg.WebSearch.BrowserProxyListenAddr, webSearch.EgressProxy); err != nil {
			return err
		}
	}

	controllerOptions := controller.Options{
		Config:                cfg,
		Store:                 postgresStore,
		PubSub:                ps,
		RAG:                   ragClient,
		Extractor:             extractor,
		ExternalAgentExecutor: gse, // Using external agent executor
		Filestore:             fs,
		Janitor:               janitor,
		Notifier:              notifier,
		ProviderManager:       providerManager,
		ModelInfoProvider:     dynamicInfoProvider,
		WebSearch:             webSearch.Provider,
		GitRepositoryService:  gitRepositoryService,
	}

	// Create the OAuth manager
	oauthManager := oauth.NewManager(postgresStore, cfg.Tools.TLSSkipVerify)
	err = oauthManager.LoadProviders(ctx)
	if err != nil {
		log.Error().Err(err).Msg("failed to load oauth providers")
	} else {
		// Keep the provider configuration current
		oauthManager.Start(ctx)
	}
	elector.Go("oauth-token-refresh", oauthManager.RunTokenRefresh)

	// Update controller options with the OAuth manager
	controllerOptions.OAuthManager = oauthManager

	appController, err = controller.NewController(ctx, controllerOptions)
	if err != nil {
		return err
	}

	err = appController.Initialize()
	if err != nil {
		return err
	}

	knowledgeReconciler, err := knowledge.New(cfg, postgresStore, fs, extractor, ragClient, browserPool, oauthManager, koditInit.Service)
	if err != nil {
		return err
	}

	elector.Go("knowledge-reconciler", func(ctx context.Context) {
		if err := knowledgeReconciler.Start(ctx); err != nil {
			log.Error().Err(err).Msg("failed to start knowledge reconciler")
		}
	})

	// Started below, AFTER server.NewServer has wired the spec task creator and
	// external agent starter into it — starting here would race those setters.
	trigger := trigger.NewTriggerManager(cfg, postgresStore, notifier, appController)

	stripe := stripe.NewStripe(
		cfg.Stripe,
		postgresStore,
	)
	stripe.SetSlackSender(janitor)

	// Initialize ping service if not disabled
	var pingService *version.PingService
	if !cfg.DisableVersionPing {
		pingService = version.NewPingService(postgresStore, cfg.LicenseKey, cfg.LaunchpadURL, cfg.Edition)
		pingService.Start(ctx)
		defer pingService.Stop()
	}

	// Ensure the directory exists
	err = os.MkdirAll(filepath.Join(cfg.FileStore.AvatarsPath, "avatars"), 0755)
	if err != nil {
		log.Error().Err(err).Msg("failed to create avatars directory, app avatars will not be saved")
	}

	avatarsBucket, err := fileblob.OpenBucket(cfg.FileStore.AvatarsPath, &fileblob.Options{
		NoTempDir: true,
	})
	if err != nil {
		return err
	}

	anthropicProxy := anthropic.New(cfg, postgresStore, dynamicInfoProvider, logStores...)

	server, err := server.NewServer(
		cfg,
		postgresStore,
		ps,
		providerManager,
		dynamicInfoProvider,
		helixInference,
		authenticator,
		stripe,
		appController,
		janitor,
		knowledgeReconciler,
		pingService,
		oauthManager,
		avatarsBucket,
		trigger,
		anthropicProxy,
		gitRepositoryService,
		koditInit,
		webSearch.Provider,
		elector,
	)
	if err != nil {
		return err
	}

	// Sandbox health monitoring is handled by the Hydra executor

	// Start integrations. NewServer has now wired the spec task creator and the
	// external agent starter into the manager, so cron triggers with
	// action="spec_task" / agent_type="zed_external" can actually execute.
	go postgresStore.MaintainLLMPayloads(ctx)
	elector.Go("triggers", trigger.Start)

	electorDone := make(chan struct{})
	go func() {
		elector.Run(ctx)
		close(electorDone)
	}()

	log.Info().Msgf("Helix server listening on %s:%d", cfg.WebServer.Host, cfg.WebServer.Port)

	// ListenAndServe returns once ctx is cancelled and in-flight requests have
	// drained (server.DrainTimeout).
	if err := server.ListenAndServe(ctx, cm); err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	// The lease is released once the leader's tasks have stopped; exiting
	// releases it regardless, so don't wait long.
	select {
	case <-electorDone:
	case <-time.After(10 * time.Second):
		log.Warn().Strs("tasks", elector.Running()).Msg("leader tasks still stopping; exiting")
	}
	return nil
}

// serveEgressProxy serves the web search egress proxy that headless Chrome's
// page fetches go through, until ctx is cancelled.
func serveEgressProxy(ctx context.Context, addr string, proxy http.Handler) error {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("web search egress proxy: listen on %s: %w", addr, err)
	}
	srv := &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		if err := srv.Close(); err != nil {
			log.Error().Err(err).Msg("failed to close web search egress proxy")
		}
	}()
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("web search egress proxy stopped")
		}
	}()
	log.Info().Str("addr", addr).Msg("web search egress proxy listening")
	return nil
}
