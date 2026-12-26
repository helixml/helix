package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/function61/holepunch-server/pkg/wsconnadapter"
	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/rs/zerolog/log"
	"gocloud.dev/blob"
	"golang.org/x/sync/singleflight"

	api_skill "github.com/helixml/helix/api/pkg/agent/skill/api_skills"
	"github.com/helixml/helix/api/pkg/agent/skill/mcp"
	"github.com/helixml/helix/api/pkg/anthropic"
	"github.com/helixml/helix/api/pkg/attestation"
	"github.com/helixml/helix/api/pkg/auditlog"
	"github.com/helixml/helix/api/pkg/auth"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/connman"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/controller/knowledge"
	"github.com/helixml/helix/api/pkg/crypto"
	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/hosthistory"
	"github.com/helixml/helix/api/pkg/inferencerouter"
	"github.com/helixml/helix/api/pkg/janitor"
	"github.com/helixml/helix/api/pkg/model"
	"github.com/helixml/helix/api/pkg/netguard"
	"github.com/helixml/helix/api/pkg/notification"
	"github.com/helixml/helix/api/pkg/oauth"
	"github.com/helixml/helix/api/pkg/openai"
	openailogger "github.com/helixml/helix/api/pkg/openai/logger"
	"github.com/helixml/helix/api/pkg/openai/manager"
	"github.com/helixml/helix/api/pkg/opencode"
	"github.com/helixml/helix/api/pkg/proxy"
	"github.com/helixml/helix/api/pkg/pubsub"
	"github.com/helixml/helix/api/pkg/quota"
	"github.com/helixml/helix/api/pkg/revdial"
	"github.com/helixml/helix/api/pkg/sandbox"
	"github.com/helixml/helix/api/pkg/sandbox/compute"
	"github.com/helixml/helix/api/pkg/sandbox/compute/bootstrap"
	"github.com/helixml/helix/api/pkg/server/spa"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/sessionresources"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/stripe"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/trigger"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/helixml/helix/api/pkg/version"
	"github.com/helixml/helix/api/pkg/webhooks"
	"github.com/helixml/helix/api/pkg/websearch"
	"github.com/helixml/helix/api/pkg/webservice"
)

const APIPrefix = "/api/v1"

type Options struct {
	Config      *config.ServerConfig
	URL         string
	Host        string
	Port        int
	FrontendURL string // Can either be a URL to frontend or a path to static files
	RunnerToken string
	// List of admin user IDs, or contains "all" for dev mode where everyone is admin.
	// If empty, uses database admin field.
	AdminUserIDs []string
	// if this is specified then we provide the option to clone entire
	// sessions into this user without having to logout and login
	EvalUserID string
	// this is for when we are running localfs filesystem
	// and we need to add a route to view files based on their path
	// we are assuming all file storage is open right now
	// so we just deep link to the object path and don't apply auth
	// (this is so helix nodes can see files)
	// later, we might add a token to the URLs
	LocalFilestorePath string
}

// activeStreamProxy tracks a single active WebSocket proxy for deduplication.
// When the same browser tab reconnects (same session + client_id), the previous
// proxy is cancelled to prevent cascading duplicate connections.
//
// proxy is populated after NewResilientProxy is constructed so that a supersede
// can send a clean WebSocket close frame (code 4000 "superseded") on the old
// client connection before cancelling — otherwise the supersede manifests as a
// raw TCP close (code 1006) which the browser indistinguishably treats as a
// network failure and reconnects from, fueling a reconnect storm.
// See design/2026-05-21-stream-reconnect-storm-root-cause.md.
type activeStreamProxy struct {
	proxySessionID string
	cancel         context.CancelFunc
	proxy          *proxy.ResilientProxy
}

type HelixAPIServer struct {
	Cfg   *config.ServerConfig
	Store store.Store
	// sessionResources keeps heartbeat-reported sandbox utilization per session.
	sessionResources *sessionresources.Store
	// helixOrg is the optional helix-org subsystem, set once it is
	// mounted (nil otherwise). The core server holds only this handle;
	// the org primitives the Slack handlers need — the per-workspace
	// Topic reconciler and the Socket Mode manager — live inside it, not
	// as fields on this struct.
	helixOrg *helixOrgHandlers
	// orgSeeder creates the per-org Chief of Staff bot. Set by mountHelixOrg;
	// nil when helix-org is disabled
	// (the seeder's methods are nil-safe no-ops).
	orgSeeder *orgGraphSeeder
	// botInstances creates a Bot's instances for chats started with the Bot's
	// app id. Set by mountHelixOrg; nil when helix-org is disabled.
	botInstances *botInstances
	// gitTemplate configures the create-from-template endpoints.
	gitTemplate gitTemplateConfig
	// onServiceConnectionChange is an optional post-mutation hook a
	// subsystem registers (helix-org, in registerHelixOrgRoutes) so it can react to
	// the connection types it owns without the generic service-connection
	// handlers depending on it. nil when unregistered.
	onServiceConnectionChange func(ctx context.Context, conn *types.ServiceConnection, deleted bool)
	// orgAgentConfigChanged, when wired, is called after an App's
	// system prompt changes so the helix-org layer can flag any Bot backed
	// by that App as needing a sandbox restart. nil when helix-org is off.
	orgAgentConfigChanged func(ctx context.Context, appID string)
	// antigravityGoogle replaces Google's OAuth API in tests.
	antigravityGoogle antigravityGoogle
	// attestations mints and verifies identity attestations.
	attestations                *attestation.Signer
	Stripe                      *stripe.Stripe
	quotaManager                quota.QuotaManager
	Controller                  *controller.Controller
	Janitor                     *janitor.Janitor
	authMiddleware              *authMiddleware
	pubsub                      pubsub.PubSub
	mcpClientGetter             mcp.ClientGetter
	connman                     *connman.ConnectionManager
	providerManager             manager.ProviderManager
	modelInfoProvider           model.ModelInfoProvider
	openCodeResolver            *opencode.Resolver
	externalAgentExecutor       external_agent.Executor
	externalAgentWSManager      *ExternalAgentWSManager
	externalAgentRunnerManager  *ExternalAgentRunnerManager
	contextMappings             map[threadRouteKey]string // (agent connection, ACP thread) -> Helix session_id
	contextMappingsMutex        sync.RWMutex              // Mutex for contextMappings (and related mappings below)
	requestToSessionMapping     map[string]string         // request_id -> Helix session_id mapping (for chat_message routing)
	requestToInteractionMapping map[string]string         // request_id -> interaction_id (for routing message_added/completed to correct interaction)
	// interactionDispatchClaims guards against two senders delivering the same
	// waiting interaction to the external agent. Keyed by interaction_id and
	// held under contextMappingsMutex. See claimInteractionDispatch.
	interactionDispatchClaims map[string]dispatchClaim
	credentialTokensMu        sync.RWMutex
	credentialTokens          map[string]map[string]struct{} // org_id -> minted tokens
	// (interaction → prompt link is now persisted on Interaction.PromptID
	// so it survives API restart; the in-memory map was deleted in the
	// 2026-04-30 stuck-queue fix.)
	externalAgentSessionMapping map[string]string      // External agent session_id -> Helix session_id mapping
	pendingCancelChannels       map[string]chan string // request_id -> channel that receives turn_cancelled status
	cancelTurnMutexes           sync.Map               // session_id -> *sync.Mutex; serializes concurrent cancel requests
	pendingCancelRetries        sync.Map               // interaction_id -> struct{}; dedupes durable cancel retries
	pendingQuestionActions      sync.Map               // interaction_id/request_id -> struct{}; dedupes answer/cancel races
	autoRestartInflight         sync.Map               // session_id -> struct{}: dedupes concurrent auto-restart triggers (zero value ready)
	autoWakeWSAbsentSince       sync.Map               // interaction_id -> time.Time: requires sustained WS absence before a destructive restart
	desktopWakeInflight         sync.Map               // session_id -> struct{}: dedupes implementation handoff wake requests
	promptDrainMutexes          sync.Map               // session_id -> *sync.Mutex: serialises queue-drain dispatch per session (zero value ready). See lockPromptDrain.
	// Comment processing timeouts - uses database for queue state (QueuedAt/RequestID fields)
	sessionCommentTimeout     map[string]*time.Timer // planning_session_id -> timeout timer for current comment
	sessionCommentMutex       sync.RWMutex           // Mutex for timeout operations
	requestToCommenterMapping map[string]string      // request_id -> commenter user_id (for design review streaming)
	sessionToCommenterMapping map[string]string      // session_id -> commenter user_id (for streaming when request_id unavailable)
	inferenceServer           *openai.InternalHelixServer
	knowledgeManager          knowledge.Manager
	skillManager              *api_skill.Manager
	router                    *mux.Router
	inferenceRouter           *inferencerouter.Router
	pingService               *version.PingService
	authenticator             auth.Authenticator
	oidcClient                auth.OIDC
	oauthManager              *oauth.Manager
	sessionManager            *auth.SessionManager
	// passwordResetSends tracks reset emails being sent after their response.
	passwordResetSends sync.WaitGroup
	// loginThrottle refuses password sign-ins after repeated failures. Nil
	// disables it.
	loginThrottle *loginThrottle
	// loginTrustedProxies are the proxies whose X-Forwarded-For identifies
	// the client for loginThrottle (HELIX_LOGIN_TRUSTED_PROXIES).
	loginTrustedProxies      []*net.IPNet
	fileServerHandler        http.Handler
	cache                    *ristretto.Cache[string, string]
	avatarsBucket            *blob.Bucket
	trigger                  *trigger.Manager
	specDrivenTaskService    *services.SpecDrivenTaskService
	sampleProjectCodeService *services.SampleProjectCodeService
	gitRepositoryService     gitRepositoryServicer
	koditService             services.KoditServicer
	kodit                    *KoditResult
	mcpGateway               *MCPGateway
	gitHTTPServer            *services.GitHTTPServer
	githubCompatRouter       *mux.Router
	// Streaming context cache - avoids redundant DB queries during token streaming
	streamingContexts   map[string]*streamingContext // helix_session_id -> cached context
	streamingContextsMu sync.RWMutex
	// Rate limiting for streaming connections
	streamingRateLimiter       map[string]time.Time // session_id -> last connection time
	streamingRateLimiterMutex  sync.RWMutex
	specTaskOrchestrator       *services.SpecTaskOrchestrator
	attentionService           *services.AttentionService
	prProposals                *services.PRProposalService
	projectInternalRepoService *services.ProjectInternalRepoService
	anthropicProxy             *anthropic.Proxy
	webSearch                  websearch.Provider
	auditLogService            *services.AuditLogService
	// requestAudit is the durable request audit trail (one record per API
	// request). Nil when HELIX_AUDIT_LOG_ENABLED=false.
	requestAudit           *auditlog.Recorder
	requestAuditMiddleware *requestAuditMiddleware
	adminAlerter           *notification.AdminAlerter
	wg                     sync.WaitGroup // Control for goroutines to enable tests
	summaryService         *SummaryService
	goldenBuildService     *services.GoldenBuildService
	syncEventHook          SyncEventHook      // optional test hook, nil in production
	startTime              time.Time          // when the server started, for grace periods
	modelFetchGroup        singleflight.Group // deduplicates concurrent getProviderModels calls per cache key
	// WebSocket proxy deduplication - cancels superseded proxies for same session+client
	activeStreamProxies   map[string]*activeStreamProxy
	activeStreamProxiesMu sync.Mutex
	// Sandboxes API: ephemeral user-created containers
	sandboxController *sandbox.Controller

	// Project web service orchestrator (provision → bootstrap → cutover)
	webServiceController *webservice.Controller

	// computeManager pre-provisions sandbox HOSTS via a cloud
	// compute.Provider (currently only yellowdog): a PoolSupervisor that
	// runs one Manager per discovered YD pool. Nil when
	// HELIX_COMPUTE_PROVIDER is unset - in that case the legacy
	// self-registered host path is the only way SandboxInstance rows get
	// created. The server only nil-checks it and calls Run. See
	// api/pkg/sandbox/compute and api/pkg/sandbox/compute/bootstrap.
	computeManager *compute.PoolSupervisor

	openAIResponsesLogStores     []openailogger.LogStore
	openAIResponsesBillingLogger openailogger.LogStore
	openAIResponsesTransport     http.RoundTripper
	// openAIResponsesGuardedTransport is used instead of
	// openAIResponsesTransport for tenant-controlled (user/org) endpoints.
	openAIResponsesGuardedTransport http.RoundTripper

	// sharedRunnerTokenWarned holds the runner ids already warned about
	// using the shared runner token (authorizeRunnerIdentity), and
	// sharedRunnerTokenWarnCount how many there are (the set is capped).
	sharedRunnerTokenWarned    sync.Map
	sharedRunnerTokenWarnCount atomic.Int64
	// runnerTokenTunnels maps a RevDial key to the per-runner token that
	// registered its current tunnel (closeRunnerTokenTunnels).
	runnerTokenTunnels sync.Map
	// oauthBrowserKey* sign OAuth browser tickets (oauth_browser_flow.go).
	oauthBrowserKeyOnce  sync.Once
	oauthBrowserKeyBytes []byte
}

func NewServer(
	cfg *config.ServerConfig,
	store store.Store,
	ps pubsub.PubSub,
	providerManager manager.ProviderManager,
	modelInfoProvider model.ModelInfoProvider,
	inferenceServer *openai.InternalHelixServer,
	authenticator auth.Authenticator,
	stripe *stripe.Stripe,
	appController *controller.Controller,
	janitor *janitor.Janitor,
	knowledgeManager knowledge.Manager,
	pingService *version.PingService,
	oauthManager *oauth.Manager,
	avatarsBucket *blob.Bucket,
	trigger *trigger.Manager,
	anthropicProxy *anthropic.Proxy,
	gitRepositoryService *services.GitRepositoryService,
	preInitKodit *KoditResult,
	webSearch websearch.Provider,
) (*HelixAPIServer, error) {
	if cfg.ConnectPortal.SecretIntakeEnabled && os.Getenv("HELIX_ENCRYPTION_KEY") == "" {
		return nil, fmt.Errorf("HELIX_ENCRYPTION_KEY is required when secret intake is enabled")
	}
	if cfg.WebServer.URL == "" {
		return nil, fmt.Errorf("server url is required")
	}

	if cfg.WebServer.Host == "" {
		return nil, fmt.Errorf("server host is required")
	}

	if cfg.WebServer.Port == 0 {
		return nil, fmt.Errorf("server port is required")
	}

	if cfg.WebServer.RunnerToken == "" {
		return nil, fmt.Errorf("runner token is required")
	}

	switch cfg.Auth.Provider {
	case types.AuthProviderRegular, types.AuthProviderOIDC:
	default:
		// An unrecognised value would otherwise disable OIDC while leaving
		// some password paths reachable; refuse to start instead.
		return nil, fmt.Errorf("unsupported AUTH_PROVIDER %q: must be %q or %q",
			cfg.Auth.Provider, types.AuthProviderRegular, types.AuthProviderOIDC)
	}

	// Create OIDC client if using OIDC auth provider
	helixRedirectURL := fmt.Sprintf("%s/api/v1/auth/callback", cfg.WebServer.URL)
	// Initialize AdminAlerter early so it can be passed to the OIDC client
	adminAlerter, err := notification.NewAdminAlerter(&cfg.Notifications, store)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to initialize admin alerter - admin email alerts will be disabled")
	} else if janitor != nil {
		adminAlerter.SetSlackSender(janitor)
	}

	var oidcClient auth.OIDC
	if cfg.Auth.Provider == types.AuthProviderOIDC {
		if cfg.Auth.OIDC.Audience == "" {
			return nil, fmt.Errorf("oidc audience is required")
		}

		oidcCfg := auth.OIDCConfig{
			ProviderURL:         cfg.Auth.OIDC.URL,
			ClientID:            cfg.Auth.OIDC.ClientID,
			ClientSecret:        cfg.Auth.OIDC.ClientSecret,
			RedirectURL:         helixRedirectURL,
			AdminUserIDs:        cfg.WebServer.AdminUserIDs,
			Audience:            cfg.Auth.OIDC.Audience,
			Scopes:              strings.Split(cfg.Auth.OIDC.Scopes, ","),
			Store:               store,
			ExpectedIssuer:      cfg.Auth.OIDC.ExpectedIssuer,
			TokenURL:            cfg.Auth.OIDC.TokenURL,
			OfflineAccess:       cfg.Auth.OIDC.OfflineAccess,
			Waitlist:            cfg.Auth.Waitlist,
			AllowedEmailDomains: auth.ParseEmailDomains(cfg.Auth.OIDC.AllowedEmailDomains),

			WaitlistOutsideAllowedDomains: cfg.Auth.OIDC.WaitlistOutsideAllowedDomains,
		}
		if oidcCfg.WaitlistOutsideAllowedDomains && len(oidcCfg.AllowedEmailDomains) == 0 {
			log.Warn().Msg("OIDC_WAITLIST_OUTSIDE_ALLOWED_DOMAINS has no effect without OIDC_ALLOWED_EMAIL_DOMAINS")
		}
		if adminAlerter != nil {
			oidcCfg.EventHandler = &oidcSignupNotifier{alerter: adminAlerter}
		}

		client, err := auth.NewOIDCClient(appController.Ctx, oidcCfg)
		if err != nil {
			return nil, fmt.Errorf("failed to create oidc client: %w", err)
		}
		oidcClient = client
	}

	cache, err := ristretto.NewCache(&ristretto.Config[string, string]{
		NumCounters: 1e7,     // number of keys to track frequency of (10M).
		MaxCost:     1 << 30, // maximum cost of cache (1GB).
		BufferItems: 64,      // number of keys per Get buffer.
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create cache: %w", err)
	}

	responsesLogStores, responsesBillingLogger := providerManager.OpenAIResponsesLogStores()

	// Initialize skill manager
	skillManager := api_skill.NewManager()

	// Initialize external agent WebSocket manager BEFORE executor
	externalAgentWSManager := NewExternalAgentWSManager()

	// Initialize connection manager for reverse dial BEFORE executor (needed for RevDial screenshot/clipboard)
	connectionManager := connman.New()

	// Use SandboxAPIURL if set (direct HTTP bypassing reverse proxy), otherwise fall back to main URL
	sandboxAPIURL := cfg.WebServer.SandboxAPIURL
	if sandboxAPIURL == "" {
		sandboxAPIURL = cfg.WebServer.URL
	}

	// Get license key for nested Helix instances (Helix-in-Helix)
	// Priority: 1) LICENSE_KEY env, 2) database
	licenseKeyForHydra := cfg.LicenseKey
	if licenseKeyForHydra == "" {
		// Try loading from database (user may have set it via API/UI)
		if dbLicense, err := store.GetLicenseKey(context.Background()); err != nil {
			log.Warn().Err(err).Msg("Failed to load license key from database for Hydra")
		} else if dbLicense != nil && dbLicense.LicenseKey != "" {
			licenseKeyForHydra = dbLicense.LicenseKey
			log.Info().Msg("Loaded license key from database for nested Helix instances")
		}
	}

	// Create Hydra executor for container lifecycle management
	log.Info().Msg("Initializing Hydra executor for container management")
	externalAgentExecutor := external_agent.NewHydraExecutor(external_agent.HydraExecutorConfig{
		Store:                         store,
		HelixAPIToken:                 cfg.WebServer.RunnerToken,
		WorkspaceBasePathForContainer: "/workspace",       // Path inside dev container
		WorkspaceBasePathForCloning:   "/data/workspaces", // Path on sandbox filesystem (not API - Hydra creates dirs)
		FilestoreLocalPath:            cfg.FileStore.LocalFSPath,
		Connman:                       connectionManager,
		GPUVendor:                     os.Getenv("GPU_VENDOR"), // "nvidia", "amd", "intel", or ""
		LicenseKey:                    licenseKeyForHydra,      // Pass to nested Helix instances
		DesktopRootless:               cfg.Sandboxes.DesktopRootless,
		DesktopRootlessProjectIDs:     cfg.Sandboxes.DesktopRootlessProjectIDs,
	})
	appController.Options.ExternalAgentExecutor = externalAgentExecutor

	quotaManager := quota.NewDefaultQuotaManager(store, cfg, externalAgentExecutor)

	// Set it after initializing it as it depends on the external agent executor
	externalAgentExecutor.SetQuotaManager(quotaManager)

	// Wire up callback to clear session metadata when sandbox disconnects
	// The key format is "hydra-{sandboxID}" - we strip the prefix to get the sandbox ID
	connectionManager.SetOnGracePeriodExpired(func(key string) {
		if strings.HasPrefix(key, "hydra-") {
			sandboxID := strings.TrimPrefix(key, "hydra-")
			externalAgentExecutor.OnSandboxDisconnected(sandboxID)
		}
	})

	// Initialize external agent runner connection manager
	externalAgentRunnerManager := NewExternalAgentRunnerManager()

	log.Info().Msg("External agent architecture initialized: WebSocket-based runner pool ready")

	// Durable request audit trail (incident forensics). The credential
	// fingerprint is an HMAC under the deployment's existing encryption key, so
	// a copy of the audit table cannot be brute-forced offline.
	requestAuditRecorder := newRequestAuditRecorder(cfg.AuditLog, store)
	requestAuditFingerprintKey, err := crypto.GetEncryptionKey()
	if err != nil {
		return nil, fmt.Errorf("failed to derive request audit fingerprint key: %w", err)
	}
	requestAuditOpts, err := newRequestAuditOptions(cfg.AuditLog, requestAuditFingerprintKey)
	if err != nil {
		return nil, err
	}
	loginTrustedProxies, err := parseTrustedProxies(cfg.Auth.LoginTrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("HELIX_LOGIN_TRUSTED_PROXIES: %w", err)
	}

	// The same secret the authenticator resolved in serve; the signer derives
	// its own key from it.
	jwtSecret, err := auth.ResolveJWTSecret(context.Background(), store, cfg.Auth.Regular.JWTSecret)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve JWT secret for identity attestations: %w", err)
	}
	attestations, err := attestation.NewSigner(jwtSecret)
	if err != nil {
		return nil, err
	}

	apiServer := &HelixAPIServer{
		Cfg:                        cfg,
		sessionResources:           newSessionResourceStore(cfg),
		attestations:               attestations,
		Store:                      store,
		Stripe:                     stripe,
		startTime:                  time.Now(),
		quotaManager:               quotaManager,
		Controller:                 appController,
		Janitor:                    janitor,
		gitRepositoryService:       gitRepositoryService,
		externalAgentExecutor:      externalAgentExecutor,
		externalAgentWSManager:     externalAgentWSManager,
		externalAgentRunnerManager: externalAgentRunnerManager,
		contextMappings:            make(map[threadRouteKey]string),
		gitTemplate:                defaultGitTemplateConfig(),

		requestToSessionMapping:     make(map[string]string),
		requestToInteractionMapping: make(map[string]string),
		interactionDispatchClaims:   make(map[string]dispatchClaim),
		credentialTokens:            make(map[string]map[string]struct{}),
		pendingCancelChannels:       make(map[string]chan string),
		externalAgentSessionMapping: make(map[string]string),
		sessionCommentTimeout:       make(map[string]*time.Timer),
		requestToCommenterMapping:   make(map[string]string),
		streamingContexts:           make(map[string]*streamingContext),
		streamingRateLimiter:        make(map[string]time.Time),
		activeStreamProxies:         make(map[string]*activeStreamProxy),
		inferenceServer:             inferenceServer,
		sessionManager:              auth.NewSessionManager(store, oidcClient, cfg),
		providerManager:             providerManager,
		modelInfoProvider:           modelInfoProvider,
		openCodeResolver:            opencode.NewResolver(nil, cfg.Sandboxes.OpenCodeReleasesURL),
		pubsub:                      ps,
		mcpClientGetter: mcp.NewDefaultClientGetter(cfg.Tools.TLSSkipVerify,
			netguard.Policy{AllowPrivate: cfg.Tools.AllowPrivateNetworks}, cfg.WebServer.URL),
		knowledgeManager: knowledgeManager,
		skillManager:     skillManager,
		inferenceRouter:  inferencerouter.NewRouter(),
		pingService:      pingService,
		// Note: inferenceServer's router wired below post-construction
		// (avoids order-of-init issues with the apiServer literal).
		authenticator:     authenticator,
		oidcClient:        oidcClient,
		oauthManager:      oauthManager,
		fileServerHandler: http.FileServer(neuteredFileSystem{http.Dir(cfg.FileStore.LocalFSPath)}),
		cache:             cache,
		avatarsBucket:     avatarsBucket,
		trigger:           trigger,
		anthropicProxy:    anthropicProxy,
		webSearch:         webSearch,
		specDrivenTaskService: services.NewSpecDrivenTaskService(
			store,
			appController.Options.Notifier,
			"helix-spec-agent",         // Default Helix agent for spec generation
			[]string{"zed-1", "zed-2"}, // Pool of Zed agents for implementation
			ps,                         // PubSub for Zed integration
			externalAgentExecutor,      // Hydra executor for launching external agents
			gitRepositoryService,
			nil,                                // Will set callback after apiServer is constructed
			services.NewDisabledKoditService(), // Replaced after kodit init below
		),
		sampleProjectCodeService: services.NewSampleProjectCodeService(),
		connman:                  connectionManager,
		auditLogService:          services.NewAuditLogService(store),
		// Durable request audit trail (incident forensics). Nil when disabled.
		requestAudit:           requestAuditRecorder,
		requestAuditMiddleware: newRequestAuditMiddleware(requestAuditRecorder, requestAuditOpts),
		loginThrottle:          newLoginThrottle(),
		loginTrustedProxies:    loginTrustedProxies,

		openAIResponsesLogStores:     responsesLogStores,
		openAIResponsesBillingLogger: responsesBillingLogger,
		openAIResponsesTransport:     newOpenAIResponsesTransport(cfg.Tools.TLSSkipVerify),
		openAIResponsesGuardedTransport: newOpenAIResponsesGuardedTransport(cfg.Tools.TLSSkipVerify,
			netguard.Policy{AllowPrivate: cfg.Providers.AllowPrivateNetworks}),
	}

	// Sandboxes API controller — orchestrates user-created sandboxes via hydra.
	sandboxRuntimes, err := sandbox.NewRuntimeRegistry(cfg.Sandboxes)
	if err != nil {
		return nil, fmt.Errorf("invalid sandbox runtime config: %w", err)
	}
	// Use the sandbox-API URL (override if set) for the desktop-bridge dial-back,
	// and the same `/data/workspaces` root that hydra uses for spec tasks so
	// all per-sandbox dirs (workspace, pipewire, crash dumps) are visible to
	// hydra inside the sandbox container.
	apiServer.sandboxController = sandbox.New(
		store,
		connectionManager,
		sandboxRuntimes,
		sandboxAPIURL,
		"/data/workspaces/sandboxes",
	)
	apiServer.webServiceController = webservice.New(store, apiServer.sandboxController)
	go apiServer.backfillWebhookTriggerSecrets(context.Background())
	go webservice.NewDomainVerifier(store,
		netguard.Policy{AllowPrivate: cfg.Tools.AllowPrivateNetworks}).Start(context.Background())

	// Unify compute billing: desktops provisioned by the external-agent
	// executor (spec tasks, exploratory sessions, subscription desktops) get a
	// sandbox row so they are metered, quota-checked and listed on the same
	// terms as user-created sandboxes. The two halves are wired to each other
	// here because neither package may import the other.
	externalAgentExecutor.SetSandboxMeter(apiServer.sandboxController)
	apiServer.sandboxController.SetDesktopStopper(externalAgentExecutor.StopDesktop)

	// Bootstrap the compute subsystem (cloud-side host provisioning).
	// Returns (nil, nil) when HELIX_COMPUTE_PROVIDER is unset, leaving
	// Helix on the legacy self-registered-host path. A non-nil error
	// is fatal: better to fail boot than start with a misconfigured
	// Manager that silently drops Provision calls. Managed hosts mint a
	// per-runner token bound to their own sandbox id (never the shared
	// RUNNER_TOKEN) and revoke it (closing live tunnels) on teardown.
	computeManager, err := bootstrap.Bootstrap(
		cfg.Compute,
		cfg.SandboxMaxDevContainers,
		cfg.WebServer.URL,
		store,
		func(tokenID string) { apiServer.closeRunnerTokenTunnels(tokenID) },
	)
	if err != nil {
		return nil, fmt.Errorf("bootstrap compute subsystem: %w", err)
	}
	apiServer.computeManager = computeManager

	// Backfill existing Runner rows with the current ceiling so a change
	// to HELIX_SANDBOX_MAX_DEV_CONTAINERS takes effect across the fleet
	// on next API restart, not just for Runners that re-register after
	// the change. Idempotent (only updates rows that disagree), and
	// non-fatal: a backfill failure logs but doesn't block boot.
	if rows, backfillErr := store.BackfillSandboxMaxSandboxes(context.Background(), cfg.SandboxMaxDevContainers); backfillErr != nil {
		log.Warn().Err(backfillErr).Int("max_dev_containers", cfg.SandboxMaxDevContainers).
			Msg("Boot-time backfill of sandbox_instances.max_sandboxes failed; existing Runners keep their persisted value")
	} else if rows > 0 {
		log.Info().Int("rows_updated", int(rows)).Int("new_value", cfg.SandboxMaxDevContainers).
			Msg("Backfilled max_sandboxes on existing Runner rows to current HELIX_SANDBOX_MAX_DEV_CONTAINERS")
	}

	// Sandbox-absorbs-runner: wire the inference router into the
	// internal helix server so it picks sandboxes by model name. Safe
	// to call even when no sandboxes are connected — the router returns
	// ErrNoRunner and enqueueRequest falls back to the scheduler path.
	if apiServer.inferenceServer != nil {
		apiServer.inferenceServer.SetInferenceRouter(apiServer.inferenceRouter)
		// Inference is dispatched to a sandbox over its RevDial tunnel, keyed
		// by sandbox id — never by network host. Works for sandboxes on any
		// network, including behind NAT.
		apiServer.inferenceServer.SetDialer(apiServer.connman)
	}

	contextMappings := &controller.ExternalAgentRequestContextMappings{
		ContextMappingsMutex:        &apiServer.contextMappingsMutex,
		RequestToSessionMapping:     &apiServer.requestToSessionMapping,
		RequestToInteractionMapping: &apiServer.requestToInteractionMapping,
	}

	apiServer.Controller.SetExternalAgentHooks(controller.ExternalAgentHooks{
		WaitForExternalAgentReady:    apiServer.waitForExternalAgentReady,
		GetAgentNameForSession:       apiServer.getAgentNameForSession,
		PrepareMessage:               apiServer.maybePrependTranscript,
		SendCommand:                  apiServer.sendCommandToExternalAgent,
		StoreResponseChannel:         apiServer.storeResponseChannel,
		CleanupResponseChannel:       apiServer.cleanupResponseChannel,
		SetRequestInteractionMapping: contextMappings.SetRequestInteractionMapping,
		SetRequestSessionMapping:     contextMappings.SetRequestSessionMapping,
		ClaimInteractionDispatch:     apiServer.claimInteractionDispatch,
		ReleaseInteractionDispatch:   apiServer.releaseInteractionDispatch,
	})

	// Initialize auth middleware with session manager for BFF authentication
	apiServer.authMiddleware = newAuthMiddleware(
		authenticator,
		oidcClient,
		store,
		authMiddlewareConfig{
			adminUserIDs: cfg.WebServer.AdminUserIDs,
			runnerToken:  cfg.WebServer.RunnerToken,
		},
		cfg,
		apiServer.sessionManager,
	)

	// Initialize SummaryService for async interaction summaries and session titles
	apiServer.summaryService = NewSummaryService(store, providerManager, ps)

	// Initialize git repository base directory
	if apiServer.gitRepositoryService != nil {
		if err := apiServer.gitRepositoryService.Initialize(context.Background()); err != nil {
			return nil, fmt.Errorf("failed to initialize git repository service: %w", err)
		}
	}

	// Initialize Kodit code intelligence library (in-process).
	// If a pre-initialized KoditResult is provided (e.g. when using the kodit RAG provider),
	// reuse it to avoid creating a second kodit client with duplicate workers/embedding models.
	var kr *KoditResult
	if preInitKodit != nil {
		kr = preInitKodit
		// gitRepositoryService needs the kodit service set on it even when reusing a pre-init result.
		if apiServer.gitRepositoryService != nil && kr.Service != nil {
			apiServer.gitRepositoryService.SetKoditService(kr.Service)
		}
	} else {
		var initErr error
		kr, initErr = InitKodit(cfg, gitRepositoryService, apiServer.Store)
		if initErr != nil {
			return nil, initErr
		}
	}
	apiServer.kodit = kr
	apiServer.koditService = kr.Service
	apiServer.specDrivenTaskService.SetKoditService(kr.Service)
	apiServer.specDrivenTaskService.SetKoditRepoLister(apiServer.koditAgentRepos)

	// Initialize MCP Gateway for authenticated MCP proxying
	apiServer.mcpGateway = NewMCPGateway()

	// Register Kodit MCP backend (code intelligence)
	kr.mcpBackend.SetSessionAuthorizer(apiServer.authorizeUserToSession)       //nolint:staticcheck // mcpBackend is package-private but accessible within this package
	kr.mcpBackend.SetRepositoryAuthorizer(apiServer.authorizeUserToRepository) //nolint:staticcheck // mcpBackend is package-private but accessible within this package
	apiServer.mcpGateway.RegisterBackend("kodit", kr.mcpBackend)               //nolint:staticcheck // mcpBackend is package-private but accessible within this package

	// Register Helix native MCP backend (APIs, Knowledge, Zapier).
	// authorizeUserToApp enforces the same RBAC as the REST handlers so a scoped
	// app can be delegated to a specific end-user session via access grants.
	apiServer.mcpGateway.RegisterBackend("helix", NewHelixMCPBackend(store, appController, apiServer.authorizeUserToApp))

	// Register Session MCP backend (session navigation and context tools)
	sessionMCPBackend := NewSessionMCPBackend(store, appController.Options.Notifier, apiServer.authorizeUserToSession)
	apiServer.mcpGateway.RegisterBackend("session", sessionMCPBackend)

	// Register Visualization MCP backend (html_render inline pages). Wired into
	// every agent config as helix-viz, independent of instance profiles.
	apiServer.mcpGateway.RegisterBackend(types.MCPBackendVisualization, NewVisualizationMCPBackend(store, appController))

	// Register Secrets MCP backend (request_secret / consume_secret inline cards).
	// Wired into every agent config as helix-secrets, independent of instance profiles.
	apiServer.mcpGateway.RegisterBackend(types.MCPBackendSecrets, NewSecretsMCPBackend(store, apiServer, apiServer.authorizeUserToSession))

	// Register External MCP backend (user-configured MCP servers)
	// This proxies requests from Zed to external MCP servers configured in agents
	// Route: /api/v1/mcp/external/{mcp_name}/{path...}
	externalMCPBackend := NewExternalMCPBackend(store)
	externalMCPBackend.clientGetter = apiServer.mcpClientGetter
	apiServer.mcpGateway.RegisterBackend("external", externalMCPBackend)

	// Register Desktop MCP backend (screenshot, clipboard, input, window management)
	// Proxies MCP requests via RevDial to desktop-bridge inside sandbox containers
	// Route: /api/v1/mcp/desktop?session_id={sessionID}
	apiServer.mcpGateway.RegisterBackend("desktop", NewDesktopMCPBackend(store, connectionManager, apiServer.authorizeUserToSession))

	log.Info().Msg("Initialized MCP Gateway with Kodit, Helix, Session, External, and Desktop backends")

	// Initialize Git HTTP Server for clone/push operations (pure Go implementation)
	gitHTTPConfig := &services.GitHTTPServerConfig{
		ServerBaseURL:   cfg.WebServer.URL,
		AuthTokenHeader: "Authorization",
		EnablePush:      true,
		EnablePull:      true,
		MaxRepoSize:     1024 * 1024 * 1024, // 1GB
		RequestTimeout:  5 * time.Minute,
	}

	apiServer.gitHTTPServer = services.NewGitHTTPServer(
		store,
		gitRepositoryService,
		*gitHTTPConfig, // Dereference the pointer
		apiServer.authorizeUserToRepository,
		apiServer.trigger,
	)
	log.Info().Msg("Initialized Git HTTP server (native git via gitcmd)")

	// Wire project-web-service auto-deploy: a successful push to a repo's
	// default branch triggers webservice.Controller.Redeploy on every
	// project that uses this repo as primary AND has web service enabled.
	apiServer.gitHTTPServer.SetOnDefaultBranchPush(apiServer.onDefaultBranchPushForWebService)

	// Initialize Project Repository Service (startup scripts stored in code repos at .helix/startup.sh)
	projectsBasePath := filepath.Join(cfg.FileStore.LocalFSPath, "projects")
	apiServer.projectInternalRepoService = services.NewProjectInternalRepoService(projectsBasePath)
	log.Info().
		Str("projects_base_path", projectsBasePath).
		Msg("Initialized project repository service")

	// Wire spec task creator into the trigger manager for cron triggers with action "spec_task"
	apiServer.trigger.SetSpecTaskCreator(apiServer.specDrivenTaskService)
	// Wire external agent starter for cron triggers with agent_type "zed_external"
	apiServer.trigger.SetExternalAgentStarter(apiServer)

	// Set the request mapping callback for SpecDrivenTaskService
	apiServer.specDrivenTaskService.RegisterRequestMapping = apiServer.RegisterRequestToSessionMapping
	// Set the message enqueuer callback for SpecDrivenTaskService — the single
	// sender path (session-scoped prompt queue). Delivery is deferred until idle
	// for interrupt=false, or cancel-then-send for interrupt=true.
	apiServer.specDrivenTaskService.EnqueueMessageToAgent = apiServer.enqueueSpecTaskAgentMessage
	apiServer.specDrivenTaskService.TransitionToImplementation = apiServer.transitionSpecTaskToImplementation
	apiServer.specDrivenTaskService.AuthorizeTaskExecution = apiServer.authorizeSpecTaskExecutionAs
	// Set the exec-in-desktop callback for running commands in containers (e.g., updating git identity)
	apiServer.specDrivenTaskService.ExecInDesktop = apiServer.execCommandInDesktop
	apiServer.specDrivenTaskService.WakeDesktop = apiServer.requestDesktopWake
	// Wire project-secret injection into HydraExecutor so every desktop container
	// (spec task, exploratory session, resume) picks up project secrets without
	// each caller having to remember. Desktop containers are the "dev"
	// environment, so they only receive dev- and both-scoped secrets.
	externalAgentExecutor.SetProjectSecretsGetter(func(ctx context.Context, projectID string) (types.ProjectSecretEnv, error) {
		return apiServer.GetProjectSecretsAsEnvVars(ctx, projectID, types.SecretScopeDev)
	})
	externalAgentExecutor.SetUndecryptableSecretsReporter(apiServer.reportUndecryptableProjectSecrets)
	// Web service deploys are the "prod" environment, so they receive prod- and
	// both-scoped secrets, injected into the deployed container's environment.
	// Undecryptable secrets are logged by GetProjectSecretsAsEnvVars and badged
	// on the project's secrets list.
	apiServer.webServiceController.SetProjectSecretsGetter(func(ctx context.Context, projectID string) ([]string, error) {
		secrets, err := apiServer.GetProjectSecretsAsEnvVars(ctx, projectID, types.SecretScopeProd)
		return secrets.Env, err
	})
	// Set the attachment blob reader so the service can pull uploaded files from the filestore.
	apiServer.specDrivenTaskService.ReadAttachmentBlob = apiServer.readSpecTaskAttachmentBlob

	// Initialize Attention Service for human-needed event notifications
	apiServer.attentionService = services.NewAttentionService(store, cfg)
	apiServer.gitHTTPServer.SetAttentionService(apiServer.attentionService)

	// Every spec-task PR is opened from an agent proposal a user approved.
	apiServer.prProposals = services.NewPRProposalService(store, gitRepositoryService, apiServer.attentionService, cfg.WebServer.URL)
	apiServer.prProposals.SetMessageEnqueuer(apiServer.enqueueSpecTaskAgentMessage)
	apiServer.prProposals.SetApproverAuthorizer(func(ctx context.Context, user *types.User, projectID string) error {
		return apiServer.authorizeUserToProjectForTaskExecution(ctx, user, projectID, types.ActionUpdate)
	})
	apiServer.gitHTTPServer.SetPRProposals(apiServer.prProposals)
	sessionMCPBackend.SetPRProposals(apiServer.prProposals)

	// Initialize SpecTask Orchestrator components
	apiServer.specTaskOrchestrator = services.NewSpecTaskOrchestrator(
		store,
		gitRepositoryService,
		apiServer.specDrivenTaskService,
		apiServer.externalAgentExecutor, // Hydra executor for external agent management
	)

	// Initialize golden build service for Docker cache pre-warming
	apiServer.goldenBuildService = services.NewGoldenBuildService(
		store,
		externalAgentExecutor,
		apiServer.specDrivenTaskService,
	)
	apiServer.specTaskOrchestrator.SetGoldenBuildService(apiServer.goldenBuildService)
	apiServer.specTaskOrchestrator.SetPRProposals(apiServer.prProposals)
	apiServer.specTaskOrchestrator.SetAttentionService(apiServer.attentionService)
	apiServer.specTaskOrchestrator.SetCINotifier(services.NewEnqueueCINotifier(apiServer.enqueueSpecTaskAgentMessage))

	// GitHub PR review feedback: when enabled, PR creations install a
	// pull_request_review webhook on external repos (per-repo secret generated
	// at install) and /api/v1/webhooks/github/reviews/{repo_id} correlates
	// deliveries to spec tasks.
	reviewWebhookURL := ""
	if cfg.GitHub.ReviewWebhooks {
		reviewWebhookURL = fmt.Sprintf("%s/api/v1/webhooks/github/reviews", strings.TrimSuffix(cfg.WebServer.URL, "/"))
	}
	gitRepositoryService.SetGitHubReviewWebhooks(reviewWebhookURL)

	// Helix-hosted repositories take the GitHub pull request code path against
	// this server's GitHub-compatible API, in-process.
	gitRepositoryService.SetInternalGitHubCompat(cfg.WebServer.URL, apiServer.newInternalCompatDispatch())

	// Start orchestrator
	go func() {
		if err := apiServer.specTaskOrchestrator.Start(context.Background()); err != nil {
			log.Error().Err(err).Msg("Failed to start SpecTask orchestrator")
		}
	}()

	// Start the auto-wake worker for stuck `state=waiting` interactions.
	// Papers over the upstream ACP turn-locked-events bug where buffered
	// session_update notifications only flush on a fresh session/prompt.
	// See design/2026-04-25-zed-claude-async-event-flush-on-user-input.md.
	apiServer.startAutoWakeStuckInteractionsWorker(context.Background())

	// Clear sessions stuck in "starting" state from a previous API crash.
	// If the API just started, no session can legitimately be mid-startup.
	if cleaned, err := store.ClearStaleStartingSessions(context.Background()); err != nil {
		log.Error().Err(err).Msg("Failed to clear stale starting sessions")
	} else if cleaned > 0 {
		log.Info().Int64("cleaned", cleaned).Msg("Cleared stale 'starting' sessions from previous API crash")
	}

	// One-shot reconciliation: catch up prompt_history_entries stuck in
	// 'sending' because the old in-memory interactionToPromptMapping was lost
	// before MarkPromptAsSent could fire (typically across an API restart).
	// See design/2026-04-30-queue-and-other-stuck-state-bugs.md. New rows
	// shouldn't get stuck — Interaction.PromptID persists the link — but this
	// also unsticks legacy rows from before that schema change. Run in a
	// goroutine so it doesn't block server startup; the queries are cheap and
	// idempotent.
	go func() {
		fixed, err := store.ReconcileStuckSendingPrompts(context.Background())
		if err != nil {
			log.Error().Err(err).Msg("Failed to reconcile stuck 'sending' prompts at startup")
			return
		}
		if fixed > 0 {
			log.Info().Int("count", fixed).Msg("✅ [QUEUE] Reconciled stuck 'sending' prompts at startup (legacy in-memory-mapping orphans)")
		}
	}()

	// Assign admin alerter to server (initialized earlier for OIDC wiring)
	if adminAlerter != nil {
		apiServer.adminAlerter = adminAlerter
	}

	return apiServer, nil
}

func (s *HelixAPIServer) requestDesktopWake(sessionID string) {
	if _, inflight := s.desktopWakeInflight.LoadOrStore(sessionID, struct{}{}); inflight {
		return
	}
	go func() {
		defer s.desktopWakeInflight.Delete(sessionID)
		_ = s.autoStartDevContainerForSession(context.Background(), sessionID) // logged inside
	}()
}

// oidcSignupNotifier implements auth.OIDCEventHandler to send Slack
// notifications when a new waitlisted user signs up via OIDC.
type oidcSignupNotifier struct {
	alerter *notification.AdminAlerter
}

func (n *oidcSignupNotifier) OnNewUser(user *types.User) {
	n.alerter.SendWaitlistSignupAlert(user)
}

func (apiServer *HelixAPIServer) ListenAndServe(ctx context.Context, _ *system.CleanupManager) error {
	if err := apiServer.buildRouter(ctx); err != nil {
		return err
	}

	log.Info().Msg("Loading YAML skills")
	if err := apiServer.skillManager.LoadSkills(ctx); err != nil {
		log.Error().Err(err).Msg("Failed to load skills, continuing without them")
	}

	// Ensure MCP gateway cleanup on shutdown
	defer apiServer.mcpGateway.Stop()
	if apiServer.Cfg.ConnectPortal.SecretIntakeEnabled {
		go apiServer.runSecretIntakeReaper(ctx)
	}
	go apiServer.runSessionSecretRequestReaper(ctx)

	go func() {
		if err := hosthistory.Run(ctx, apiServer.hostHistoryDir()); err != nil {
			log.Error().Err(err).Msg("host resource collector stopped")
		}
	}()
	go apiServer.sessionResources.Run(ctx)
	// Request audit trail sinks: batched Postgres inserts and daily retention.
	if apiServer.requestAudit != nil {
		go apiServer.requestAudit.Run(ctx)
		go apiServer.requestAudit.RunPruner(ctx)
	}

	// Close kodit client on shutdown
	if apiServer.kodit != nil && apiServer.kodit.closer != nil {
		defer func() {
			if err := apiServer.kodit.closer.Close(); err != nil {
				log.Error().Err(err).Msg("failed to close kodit client")
			}
		}()
	}

	// Seed models from environment variables
	if err := apiServer.Store.SeedModelsFromEnvironment(ctx); err != nil {
		log.Error().Err(err).Msg("failed to seed models from environment - continuing startup")
		// Don't fail startup if seeding fails, just log the error
	}

	// Start background model cache refresh to ensure provider model lists are always cached.
	// This is critical for:
	// 1. API-only clients that don't use the UI (which triggers cache population)
	// 2. Handling HuggingFace model IDs like "Qwen/Qwen3-Coder" correctly
	// 3. Detecting when providers come back online after being down
	apiServer.StartModelCacheRefresh(ctx)

	// Resume comment queue processing for any comments that were pending before restart
	go apiServer.ResumeCommentQueueProcessing(ctx)

	// Automatically shut down desktops that have been idle for too long
	go external_agent.RunDesktopIdleChecker(ctx, apiServer.externalAgentExecutor, apiServer.Store, apiServer.Cfg.DesktopIdleTimeout, apiServer.Cfg.DesktopIdleCheckInterval)

	// Durable, DB-driven garbage collection of leaked session zvols and
	// per-task/session workspace dirs (survives host reboots / API restarts).
	if apiServer.Cfg.OrphanReaperEnabled {
		go external_agent.RunOrphanResourceReaper(ctx, apiServer.externalAgentExecutor, apiServer.Store, apiServer.Cfg.OrphanReaperInterval, apiServer.Cfg.OrphanReaperGracePeriod, apiServer.Cfg.OrphanReaperDryRun)
	}

	// Reap expired sandboxes (Sandboxes API).
	go apiServer.sandboxController.StartReaper(ctx, time.Minute)

	// Claude OAuth access tokens last ~8h and their refresh tokens ~9 days.
	// Without this, a subscription only survived while sessions were running.
	go apiServer.StartClaudeSubscriptionRefresher(ctx, claudeRefreshInterval)

	// Probe live web services and auto-recover any that stop responding
	// (crashed/hung stack heals without a human).
	go webservice.NewHealthMonitor(apiServer.Store, apiServer.webServiceController).Start(ctx)

	// Continuous delivery for agent-created apps: when a GitHub-hosted project's
	// default branch advances (e.g. a PR is merged), redeploy its web service.
	// (Helix-hosted repos already auto-deploy via the git post-receive hook.)
	go webservice.NewGitHubDeployWatcher(apiServer.Store, apiServer.webServiceController, apiServer.gitRepositoryService).Start(ctx)

	// Deliver durable, signed Standard Webhooks events from the transactional outbox.
	go webhooks.NewDispatcher(apiServer.Store, apiServer.getEncryptionKey, apiServer.Cfg.Webhooks).Start(ctx)

	// Reap stale runner registrations: sandbox_instances rows whose
	// last_seen is older than the stale-threshold get their status
	// flipped to "offline" so the admin UI + the FindAvailable selector
	// stop treating dead Runners as available. Thresholds configurable
	// via HELIX_SANDBOX_REAPER_INTERVAL / HELIX_SANDBOX_STALE_THRESHOLD.
	go apiServer.startSandboxInstanceReaper(
		ctx,
		apiServer.Cfg.SandboxReaperInterval,
		apiServer.Cfg.SandboxStaleThreshold,
	)

	// Reconcile dev-container state against every online sandbox on a timer.
	// Discovery otherwise only runs on sandbox register / RevDial connect, so a
	// container that dies while its sandbox stays connected leaves its session
	// pinned at external_agent_status="running" forever. Interval configurable
	// via HELIX_SANDBOX_CONTAINER_RECONCILE_INTERVAL.
	go apiServer.startSandboxContainerReconciler(ctx, apiServer.Cfg.SandboxContainerReconcileInterval)

	// Compute manager reconcile loop: brings sandbox hosts into
	// existence via a cloud Provider (currently only YellowDog) and
	// keeps the count at Floor. Nil when HELIX_COMPUTE_PROVIDER is
	// unset - in that case Helix is fully on the legacy self-registered
	// host path and no goroutine is started. Logged-and-skip rather
	// than fatal so existing deployments are unaffected.
	if apiServer.computeManager != nil {
		go func() {
			if err := apiServer.computeManager.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Error().Err(err).Msg("compute manager Run exited with unexpected error")
			}
		}()
	}

	// Zed Agent Runner WebSocket Server
	// External Agent Runner WebSocket Server (with query parameter auth)
	// Note: External agent runners connect via /ws/external-agent-runner endpoint

	// Start UNIX socket server for embeddings if configured
	if apiServer.Cfg.WebServer.EmbeddingsSocket != "" {
		go func() {
			if err := apiServer.startEmbeddingsSocketServer(ctx); err != nil {
				log.Error().Err(err).Msg("failed to start embeddings socket server")
			}
		}()
	}

	// Configure name-based virtual hosting (project web services + sandbox
	// preview tokens). Reuses existing DEV_SUBDOMAIN as the base and
	// SERVER_URL as the canonical hostname. The middleware is a no-op
	// fall-through when DEV_SUBDOMAIN is unset.
	vhostCfg := parseVHostConfig(apiServer.Cfg.WebServer.DevSubdomain, apiServer.Cfg.WebServer.URL)
	if vhostCfg.Enabled {
		log.Info().
			Str("base_domain", vhostCfg.BaseDomain).
			Int("canonical_hostnames", len(vhostCfg.CanonicalHostnames)).
			Msg("vhost middleware enabled (project web services + preview tokens)")
	}
	// Security headers go on the application router only, not around the
	// vhost proxy: customer web services and previews set their own.
	appHandler := securityHeadersMiddleware(apiServer.Cfg.WebServer.URL, apiServer.Cfg.WebServer.HSTSMaxAge, serverTimingMiddleware(cleanWebSearchBasePath(apiServer.router)))
	var handler http.Handler = NewVHostMiddleware(vhostCfg, apiServer, appHandler)

	// Request audit trail: one durable record per request, wrapped around the
	// vhost proxy so customer traffic that never reaches the mux is audited
	// too. Independent of LOG_LEVEL.
	handler = apiServer.requestAuditMiddleware.Handler(handler)

	// Optional certmagic-based HTTPS on :443 + :80, alongside the plain
	// HTTP listener below. No-op when HELIX_VHOST_TLS_MODE=off (default).
	if err := apiServer.startCertMagicListener(ctx, vhostCfg, handler); err != nil {
		log.Error().Err(err).Msg("vhost TLS auto mode failed to start; continuing without it")
	}

	// Optional dedicated Prometheus /metrics listener. Deliberately separate
	// from the main router so metrics are never served on the public app port —
	// firewall this address to your Prometheus. No-op when unset.
	apiServer.startMetricsListener(ctx)

	srv := &http.Server{
		Addr: fmt.Sprintf("%s:%d", apiServer.Cfg.WebServer.Host, apiServer.Cfg.WebServer.Port),
		// WriteTimeout and ReadTimeout set to 0 (no timeout) to support:
		// - Large git clone/push operations that can take a long time
		// - Long-running streaming responses (SSE, WebSocket upgrades)
		// - LLM inference streaming that can take minutes
		// Note: ReadHeaderTimeout is kept to prevent slowloris attacks
		WriteTimeout:      0,
		ReadTimeout:       0,
		ReadHeaderTimeout: time.Second * 60,
		IdleTimeout:       time.Minute * 60,
		Handler:           handler,
	}
	return srv.ListenAndServe()
}

func matchAllRoutes(*http.Request, *mux.RouteMatch) bool {
	return true
}

func (apiServer *HelixAPIServer) registerRoutes(ctx context.Context) (*mux.Router, error) {
	router := mux.NewRouter()

	// The audit trail itself wraps the whole server (see ListenAndServe), outside
	// the vhost proxy and outside this mux. This only hands the matched route
	// template to it, which is all the mux can contribute.
	router.Use(stampRequestAuditRoute)

	// we do token extraction for all routes
	// if there is a token we will assign the user if not then oh well no user it's all gravy
	router.Use(ErrorLoggingMiddleware)

	// Optional generic reverse proxy (HELIX_PROXY_PATH_PREFIX → HELIX_PROXY_UPSTREAM).
	// Registered on the bare router (no auth/CSRF) and before the SPA catch-all so
	// the prefix wins — e.g. /auth/ → external IdP when Helix terminates TLS itself.
	if err := apiServer.mountConfiguredProxy(router); err != nil {
		return nil, err
	}

	// GitHub-compatible API for Helix-hosted repositories. Header auth only, so
	// it sits outside the /api/v1 cookie and CSRF middleware.
	apiServer.registerGitHubCompatRoutes(router)

	// insecure router is under /api/v1 but not protected by auth
	insecureRouter := router.PathPrefix(APIPrefix).Subrouter()

	// any route that lives under /api/v1
	// Extract auth for /api/v1 routes only (not frontend static assets)
	subRouter := router.PathPrefix(APIPrefix).Subrouter()
	subRouter.Use(apiServer.authMiddleware.extractMiddleware)
	subRouter.Use(apiServer.authMiddleware.csrfMiddleware)

	// user-or-runner router: the few user routes sandbox hosts also call with
	// the runner token. authRouter refuses the runner token.
	userOrRunnerRouter := subRouter.MatcherFunc(matchAllRoutes).Subrouter()
	userOrRunnerRouter.Use(requireUserOrRunner)

	// auth router requires a valid token from keycloak or api key
	authRouter := subRouter.MatcherFunc(matchAllRoutes).Subrouter()
	authRouter.Use(requireUser)

	// runner router requires a valid runner token
	runnerRouter := subRouter.MatcherFunc(matchAllRoutes).Subrouter()
	runnerRouter.Use(requireRunner)

	// admin auth requires a user with admin flag
	adminRouter := authRouter.MatcherFunc(matchAllRoutes).Subrouter()
	adminRouter.Use(requireAdmin)

	// admin-or-runner router: infrastructure reads/ops shared by the admin UI
	// and sandbox hosts (which authenticate with the runner token)
	adminOrRunnerRouter := subRouter.MatcherFunc(matchAllRoutes).Subrouter()
	adminOrRunnerRouter.Use(requireAdminOrRunner)

	// helix-org: register the helix-org HTTP surface. All of its routing +
	// lifecycle wiring lives in registerHelixOrgRoutes (helix_org.go).
	// Route registration does not depend on a deployment-wide service user.
	if err := apiServer.registerHelixOrgRoutes(ctx, insecureRouter, authRouter); err != nil {
		return nil, err
	}

	// Setup OAuth routes with the auth router (except for callback)
	apiServer.setupOAuthRoutes(authRouter)

	// Setup OAuth callback route (no auth required)
	insecureRouter.Handle("/oauth/flow/callback", apiServer.oauthCallbackHandler()).Methods("GET")
	// A popup opened from an app embedding Helix finishes a flow the app started
	// with the person's key; the signed ticket is the credential.
	insecureRouter.Handle("/oauth/flow/browser/{ticket}", apiServer.oauthBrowserFlowHandler()).Methods("GET")

	insecureRouter.HandleFunc("/webhooks/{id}", apiServer.webhookTriggerHandler).Methods(http.MethodPost, http.MethodPut)

	// GitHub PR review feedback for spec tasks - auth is the delivering repo's
	// own per-repo webhook secret (auto-generated at install, stored on the
	// repo row), so one org's secret can't forge deliveries into another org's
	// tasks on a shared deployment.
	insecureRouter.HandleFunc("/webhooks/github/reviews/{repo_id}", apiServer.specTaskGitHubReviewWebhook).Methods(http.MethodPost)

	// Teams Bot Framework webhook - auth handled by Bot Framework JWT validation
	insecureRouter.HandleFunc("/teams/webhook/{appID}", apiServer.teamsWebhookHandler).Methods(http.MethodPost)

	// Public: the SPA loads it before sign-in. Signed-in callers get the
	// build and deployment identity on top (see config).
	insecureRouter.HandleFunc("/config", apiServer.authMiddleware.optionalUser(system.DefaultWrapperWithConfig(apiServer.config, system.WrapperConfig{
		SilenceErrors: true,
	}))).Methods(http.MethodGet)

	insecureRouter.Handle("/swagger", apiServer.swaggerHandler()).Methods(http.MethodGet)

	// this is not authenticated because we use the webhook signing secret
	// the stripe library handles http management
	subRouter.HandleFunc("/stripe/webhook", apiServer.subscriptionWebhook).Methods(http.MethodPost)

	authRouter.HandleFunc("/status", system.DefaultWrapper(apiServer.status)).Methods(http.MethodGet)

	// the auth here is handled because we prefix the user path based on the auth context
	// e.g. /sessions/123 becomes /users/456/sessions/123
	// so - the point is, the auth is done by injecting the user id based on the token
	authRouter.HandleFunc("/filestore/config", system.DefaultWrapper(apiServer.filestoreConfig)).Methods(http.MethodGet)
	authRouter.HandleFunc("/filestore/list", system.DefaultWrapper(withFilestoreErrors(apiServer.filestoreList))).Methods(http.MethodGet)
	authRouter.HandleFunc("/filestore/get", system.DefaultWrapper(withFilestoreErrors(apiServer.filestoreGet))).Methods(http.MethodGet)
	authRouter.HandleFunc("/filestore/folder", system.DefaultWrapper(withFilestoreErrors(apiServer.filestoreCreateFolder))).Methods(http.MethodPost)
	authRouter.HandleFunc("/filestore/upload", system.DefaultWrapper(withFilestoreErrors(apiServer.filestoreUpload))).Methods(http.MethodPost)
	authRouter.HandleFunc("/filestore/rename", system.DefaultWrapper(withFilestoreErrors(apiServer.filestoreRename))).Methods(http.MethodPut)
	authRouter.HandleFunc("/filestore/delete", system.DefaultWrapper(withFilestoreErrors(apiServer.filestoreDelete))).Methods(http.MethodDelete)
	// Authentication is done within the handler itself based on API path
	subRouter.PathPrefix("/filestore/viewer/").Handler(http.StripPrefix(APIPrefix+"/filestore/viewer/", http.HandlerFunc(apiServer.filestoreViewerHandler)))

	authRouter.HandleFunc("/api_keys", system.DefaultWrapper(apiServer.createAPIKey)).Methods(http.MethodPost)
	authRouter.HandleFunc("/api_keys", system.DefaultWrapper(apiServer.getAPIKeys)).Methods(http.MethodGet)
	authRouter.HandleFunc("/api_keys", system.DefaultWrapper(apiServer.deleteAPIKey)).Methods(http.MethodDelete)

	// Identity attestations: a desktop's key mints, a verifier redeems once.
	authRouter.HandleFunc("/identity/attestations", system.Wrapper(apiServer.createIdentityAttestation)).Methods(http.MethodPost)
	authRouter.HandleFunc("/identity/attestations/verify", apiServer.verifyIdentityAttestation).Methods(http.MethodPost)
	authRouter.HandleFunc("/api_keys/check", system.DefaultWrapper(apiServer.checkAPIKey)).Methods(http.MethodGet)

	// User search endpoint
	authRouter.HandleFunc("/users/search", apiServer.searchUsers).Methods(http.MethodGet)
	authRouter.HandleFunc("/users/token-usage", apiServer.getUserTokenUsage).Methods(http.MethodGet)

	// User guidelines (personal workspace)
	authRouter.HandleFunc("/users/me/guidelines", apiServer.getUserGuidelines).Methods(http.MethodGet)
	authRouter.HandleFunc("/users/me/guidelines", apiServer.updateUserGuidelines).Methods(http.MethodPut)
	authRouter.HandleFunc("/users/me/guidelines-history", apiServer.getUserGuidelinesHistory).Methods(http.MethodGet)

	// User color scheme preference (light/dark) - propagated to GNOME and Zed
	authRouter.HandleFunc("/users/me/color-scheme", apiServer.updateUserColorScheme).Methods(http.MethodPut)

	// User chat settings (defaults applied when chatting without an app)
	authRouter.HandleFunc("/users/me/chat-settings", apiServer.getUserChatSettings).Methods(http.MethodGet)
	authRouter.HandleFunc("/users/me/chat-settings", apiServer.updateUserChatSettings).Methods(http.MethodPut)

	// Pinned projects
	authRouter.HandleFunc("/users/me/pinned-projects", system.Wrapper(apiServer.getPinnedProjects)).Methods(http.MethodGet)
	authRouter.HandleFunc("/users/me/pinned-chats", system.Wrapper(apiServer.getPinnedChats)).Methods(http.MethodGet)
	authRouter.HandleFunc("/users/me/pinned-chats", system.Wrapper(apiServer.pinChat)).Methods(http.MethodPost)
	authRouter.HandleFunc("/users/me/pinned-chats", system.Wrapper(apiServer.unpinChat)).Methods(http.MethodDelete)

	// Onboarding
	authRouter.HandleFunc("/users/me/onboarding", apiServer.completeOnboarding).Methods(http.MethodPost)

	authRouter.HandleFunc("/users/{id}", apiServer.getUserDetails).Methods(http.MethodGet)
	authRouter.HandleFunc("/users/{id}/stats", apiServer.getUserStats).Methods(http.MethodGet)

	// Billing
	authRouter.HandleFunc("/wallet", system.Wrapper(apiServer.getWalletHandler)).Methods(http.MethodGet)

	authRouter.HandleFunc("/subscription/new", system.DefaultWrapper(apiServer.subscriptionCreate)).Methods(http.MethodPost)
	authRouter.HandleFunc("/subscription/manage", system.DefaultWrapper(apiServer.subscriptionManage)).Methods(http.MethodPost)

	authRouter.HandleFunc("/top-ups/new", system.DefaultWrapper(apiServer.createTopUp)).Methods(http.MethodPost)

	// Usage
	authRouter.HandleFunc("/usage", system.Wrapper(apiServer.getUsage)).Methods(http.MethodGet)
	authRouter.HandleFunc("/usage/org-summary", system.Wrapper(apiServer.getOrgUsageSummary)).Methods(http.MethodGet)

	// Quotas
	authRouter.HandleFunc("/quotas", apiServer.getQuotasHandler).Methods(http.MethodGet)

	// Security telemetry monitoring routes
	// TODO: Fix compilation errors in security_telemetry_handlers.go before enabling
	// apiServer.registerSecurityRoutes(subRouter)

	// OpenAI API compatible routes
	// Domain ownership verification (HTTP-01-style). Public on purpose:
	// the operator's DNS verifier must reach us without auth and the
	// only thing we return is the token from the URL.
	router.HandleFunc("/.well-known/helix-domain-verify/{token}", apiServer.domainVerificationResponse).Methods(http.MethodGet)

	router.HandleFunc("/v1/chat/completions", apiServer.authMiddleware.auth(apiServer.createChatCompletion)).Methods(http.MethodPost, http.MethodOptions)
	router.HandleFunc("/v1/responses", apiServer.authMiddleware.auth(apiServer.openAIResponsesProxyHandler)).Methods(http.MethodPost, http.MethodOptions)
	router.HandleFunc("/v1/embeddings", apiServer.authMiddleware.auth(apiServer.createEmbeddings)).Methods(http.MethodPost, http.MethodOptions)
	router.HandleFunc("/v1/models", apiServer.authMiddleware.auth(apiServer.listModels)).Methods(http.MethodGet)
	// Anthropic API compatible routes
	router.HandleFunc("/v1/messages", apiServer.authMiddleware.auth(apiServer.anthropicAPIProxyHandler)).Methods(http.MethodPost, http.MethodOptions)
	// router.HandleFunc("/v1/messages/count_tokens", apiServer.authMiddleware.auth(apiServer.anthropicTokenCountHandler)).Methods(http.MethodPost, http.MethodOptions)
	// Azure OpenAI API compatible routes
	router.HandleFunc("/openai/deployments/{model}/chat/completions", apiServer.authMiddleware.auth(apiServer.createChatCompletion)).Methods(http.MethodPost, http.MethodOptions)

	// Exa-compatible web search API
	apiServer.registerWebSearchRoutes(authRouter)
	apiServer.registerWebSearchUsageRoutes(authRouter)

	authRouter.HandleFunc("/providers", apiServer.listProviders).Methods(http.MethodGet)

	// Insecure router as unauthenticated users will see all public provider endpoints
	subRouter.HandleFunc("/provider-endpoints", apiServer.listProviderEndpoints).Methods(http.MethodGet)

	// Probes the API host's local ports and returns what it finds: admins only
	// (connecting a detected server creates a global endpoint, also admin-only).
	adminRouter.HandleFunc("/providers/detect-local", apiServer.detectLocalProviders).Methods(http.MethodGet)
	authRouter.HandleFunc("/provider-endpoints", apiServer.createProviderEndpoint).Methods(http.MethodPost)
	authRouter.HandleFunc("/provider-endpoints/{id}", apiServer.updateProviderEndpoint).Methods(http.MethodPut)
	authRouter.HandleFunc("/provider-endpoints/{id}", apiServer.deleteProviderEndpoint).Methods(http.MethodDelete)
	authRouter.HandleFunc("/provider-endpoints/{id}/available-models", apiServer.listProviderEndpointModels).Methods(http.MethodGet)
	authRouter.HandleFunc("/provider-endpoints/{id}/models", apiServer.updateProviderEndpointModels).Methods(http.MethodPut)
	authRouter.HandleFunc("/provider-endpoints/{id}/local-models", apiServer.listLocalModels).Methods(http.MethodGet)
	authRouter.HandleFunc("/provider-endpoints/{id}/local-models/load", apiServer.loadLocalModel).Methods(http.MethodPost)
	authRouter.HandleFunc("/provider-endpoints/{id}/local-models/unload", apiServer.unloadLocalModel).Methods(http.MethodPost)
	authRouter.HandleFunc("/provider-endpoints/{id}/daily-usage", apiServer.getProviderDailyUsage).Methods(http.MethodGet)
	authRouter.HandleFunc("/provider-endpoints/{id}/throughput-usage", apiServer.getProviderThroughputUsage).Methods(http.MethodGet)
	authRouter.HandleFunc("/provider-endpoints/{id}/users-daily-usage", apiServer.getProviderUsersDailyUsage).Methods(http.MethodGet)
	// Helix inference route
	authRouter.HandleFunc("/sessions/chat", apiServer.startChatSessionHandler).Methods(http.MethodPost)

	authRouter.HandleFunc("/sessions", system.DefaultWrapper(apiServer.listSessions)).Methods(http.MethodGet)
	subRouter.HandleFunc("/sessions/{id}", apiServer.getSession).Methods(http.MethodGet)
	// Serve agent-published inline visualizations. On subRouter (not authRouter)
	// so an iframe can load it with the SPA's access_token cookie; the handler
	// authorizes the session itself.
	subRouter.HandleFunc("/sessions/{id}/visualization", apiServer.getSessionVisualization).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}", system.Wrapper(apiServer.deleteSession)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/sessions/{id}", system.Wrapper(apiServer.updateSession)).Methods(http.MethodPut)
	authRouter.HandleFunc("/sessions/{id}/archive", system.Wrapper(apiServer.archiveSession)).Methods(http.MethodPatch)
	authRouter.HandleFunc("/sessions/{id}/clear", system.Wrapper(apiServer.clearSessionHandler)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/interactions", system.Wrapper(apiServer.listInteractions)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/usage", system.Wrapper(apiServer.getSessionUsage)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/resources", system.Wrapper(apiServer.getSessionResources)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/interactions/{interaction_id}", system.Wrapper(apiServer.getInteraction)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/interactions/{interaction_id}/feedback", system.Wrapper(apiServer.feedbackInteraction)).Methods(http.MethodPost)
	authRouter.HandleFunc("/interactions/{interaction_id}/questions/{request_id}/respond", system.Wrapper(apiServer.respondToInteractionQuestion)).Methods(http.MethodPost)
	authRouter.HandleFunc("/interactions/{interaction_id}/questions/{request_id}/cancel", system.Wrapper(apiServer.cancelInteractionQuestion)).Methods(http.MethodPost)

	authRouter.HandleFunc("/sessions/{id}/step-info", system.Wrapper(apiServer.getSessionStepInfo)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/rdp-connection", apiServer.getSessionRDPConnection).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/sandbox-state", apiServer.getSessionSandboxState).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/operator-access", apiServer.getSessionOperatorAccess).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/resume", apiServer.resumeSession).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/messages", system.Wrapper(apiServer.sendSessionMessage)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/ensure-agent", system.Wrapper(apiServer.ensureSessionAgent)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/fork", system.Wrapper(apiServer.forkSession)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/switch-agent", system.Wrapper(apiServer.switchAgent)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/execution-config", apiServer.getSessionExecutionConfig).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/execution-config", apiServer.updateSessionExecutionConfig).Methods(http.MethodPatch)
	authRouter.HandleFunc("/sessions/{id}/agent-config-applied", system.Wrapper(apiServer.agentConfigApplied)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/agent-startup-error", system.Wrapper(apiServer.reportAgentStartupError)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/worktrees", system.Wrapper(apiServer.addSessionWorktree)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/workspace-status", system.Wrapper(apiServer.workspaceStatus)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/stop-external-agent", system.Wrapper(apiServer.stopExternalAgentSession)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/sessions/{id}/cancel", system.Wrapper(apiServer.cancelSessionTurn)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/restart-agent", system.Wrapper(apiServer.restartCrashedAgentThread)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/foreground-thread", system.Wrapper(apiServer.foregroundSessionThread)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/output", system.Wrapper(apiServer.getSessionOutput)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/terminal", apiServer.sessionTerminal).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/terminal/sessions", apiServer.sessionTerminalSessions).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/terminal/sessions/{terminal_session}", apiServer.deleteSessionTerminalSession).Methods(http.MethodDelete)

	// Preview-token URLs for sharing a session's running port over a
	// random share-* subdomain.
	authRouter.HandleFunc("/sessions/{id}/preview-tokens", system.Wrapper(apiServer.listSessionPreviewTokens)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/preview-tokens", system.Wrapper(apiServer.mintSessionPreviewToken)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/preview-tokens/{token_id}/rotate", system.Wrapper(apiServer.rotateSessionPreviewToken)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/preview-tokens/{token_id}", system.Wrapper(apiServer.deleteSessionPreviewToken)).Methods(http.MethodDelete)

	// Session TOC and turn-based navigation for agent context retrieval
	authRouter.HandleFunc("/sessions/{id}/toc", system.Wrapper(apiServer.getSessionTOC)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/turns/{turn}", system.Wrapper(apiServer.getInteractionByTurn)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/search", system.Wrapper(apiServer.searchSessionInteractions)).Methods(http.MethodGet)

	authRouter.HandleFunc("/secrets", system.Wrapper(apiServer.listSecrets)).Methods(http.MethodGet)
	authRouter.HandleFunc("/secrets", system.Wrapper(apiServer.createSecret)).Methods(http.MethodPost)
	authRouter.HandleFunc("/secrets/{id}", system.Wrapper(apiServer.updateSecret)).Methods(http.MethodPut)
	authRouter.HandleFunc("/secrets/{id}", system.Wrapper(apiServer.deleteSecret)).Methods(http.MethodDelete)

	// Durable prompt delivery queue endpoints (cross-device recovery)
	authRouter.HandleFunc("/prompt-history", system.Wrapper(apiServer.listPromptHistory)).Methods(http.MethodGet)
	authRouter.HandleFunc("/prompt-history/sync", system.Wrapper(apiServer.syncPromptHistory)).Methods(http.MethodPost)
	authRouter.HandleFunc("/prompt-history/{id}", system.Wrapper(apiServer.deletePromptHistoryEntry)).Methods(http.MethodDelete)

	// Unified search endpoint (q= param)
	authRouter.HandleFunc("/search", system.Wrapper(apiServer.unifiedSearch)).Methods(http.MethodGet).Queries("q", "{q}")

	// Zed config endpoints
	userOrRunnerRouter.HandleFunc("/sessions/{id}/zed-config", system.Wrapper(apiServer.getZedConfig)).Methods(http.MethodGet)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/zed-config/user", system.Wrapper(apiServer.updateZedUserSettings)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/zed-settings", system.Wrapper(apiServer.getMergedZedSettings)).Methods(http.MethodGet)

	// Claude subscription endpoints
	authRouter.HandleFunc("/claude-subscriptions", system.Wrapper(apiServer.createClaudeSubscription)).Methods(http.MethodPost)
	authRouter.HandleFunc("/claude-subscriptions", system.Wrapper(apiServer.listClaudeSubscriptions)).Methods(http.MethodGet)
	authRouter.HandleFunc("/claude-subscriptions/models", system.Wrapper(apiServer.listClaudeModels)).Methods(http.MethodGet)
	authRouter.HandleFunc("/claude-subscriptions/{id}", system.Wrapper(apiServer.getClaudeSubscription)).Methods(http.MethodGet)
	authRouter.HandleFunc("/claude-subscriptions/{id}", system.Wrapper(apiServer.deleteClaudeSubscription)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/claude-subscriptions/{id}/delegation", system.Wrapper(apiServer.updateClaudeSubscriptionDelegation)).Methods(http.MethodPut)
	// Browser-side PKCE: no sandbox, no CLI. Distinct from the desktop-session
	// login above, which drives the real Claude Code CLI inside a container.
	authRouter.HandleFunc("/claude-subscriptions/oauth/start", system.Wrapper(apiServer.startClaudeOAuthLogin)).Methods(http.MethodPost)
	authRouter.HandleFunc("/claude-subscriptions/oauth/complete", system.Wrapper(apiServer.completeClaudeOAuthLogin)).Methods(http.MethodPost)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/claude-credentials", system.Wrapper(apiServer.getSessionClaudeCredentials)).Methods(http.MethodGet)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/claude-credentials", system.Wrapper(apiServer.updateSessionClaudeCredentials)).Methods(http.MethodPut)
	authRouter.HandleFunc("/codex-subscriptions", system.Wrapper(apiServer.createCodexSubscription)).Methods(http.MethodPost)
	authRouter.HandleFunc("/codex-subscriptions", system.Wrapper(apiServer.listCodexSubscriptions)).Methods(http.MethodGet)
	authRouter.HandleFunc("/codex-subscriptions/{id}", system.Wrapper(apiServer.getCodexSubscription)).Methods(http.MethodGet)
	authRouter.HandleFunc("/codex-subscriptions/{id}", system.Wrapper(apiServer.deleteCodexSubscription)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/codex-subscriptions/start-login", system.Wrapper(apiServer.startCodexLogin)).Methods(http.MethodPost)
	authRouter.HandleFunc("/codex-subscriptions/poll-login/{sessionId}", system.Wrapper(apiServer.pollCodexLogin)).Methods(http.MethodGet)
	authRouter.HandleFunc("/codex-subscriptions/login/{sessionId}", system.Wrapper(apiServer.cancelCodexLogin)).Methods(http.MethodDelete)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/codex-credentials", system.Wrapper(apiServer.getSessionCodexCredentials)).Methods(http.MethodGet)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/codex-credentials", system.Wrapper(apiServer.updateSessionCodexCredentials)).Methods(http.MethodPut)
	authRouter.HandleFunc("/antigravity-subscriptions", system.Wrapper(apiServer.listAntigravitySubscriptions)).Methods(http.MethodGet)
	authRouter.HandleFunc("/antigravity-subscriptions/{id}", system.Wrapper(apiServer.getAntigravitySubscription)).Methods(http.MethodGet)
	authRouter.HandleFunc("/antigravity-subscriptions/{id}", system.Wrapper(apiServer.deleteAntigravitySubscription)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/antigravity-subscriptions/oauth/start", system.Wrapper(apiServer.startAntigravityLogin)).Methods(http.MethodPost)
	authRouter.HandleFunc("/antigravity-subscriptions/oauth/complete", system.Wrapper(apiServer.completeAntigravityLogin)).Methods(http.MethodPost)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/antigravity-credentials", system.Wrapper(apiServer.getSessionAntigravityCredentials)).Methods(http.MethodGet)
	userOrRunnerRouter.HandleFunc("/sessions/{id}/antigravity-credentials", system.Wrapper(apiServer.updateSessionAntigravityCredentials)).Methods(http.MethodPut)

	apiServer.registerAgentRoutes(authRouter, insecureRouter)

	// Triggers provide an ability for users to create recurring tasks for agents or
	// to connect an agent built by another user to their own slack/dicord/etc.
	authRouter.HandleFunc("/triggers", system.Wrapper(apiServer.listTriggers)).Methods(http.MethodGet)
	authRouter.HandleFunc("/triggers", system.Wrapper(apiServer.createAppTrigger)).Methods(http.MethodPost)
	authRouter.HandleFunc("/triggers/{trigger_id}", system.Wrapper(apiServer.updateAppTrigger)).Methods(http.MethodPut)
	authRouter.HandleFunc("/triggers/{trigger_id}", system.Wrapper(apiServer.deleteAppTrigger)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/triggers/{trigger_id}/execute", system.Wrapper(apiServer.executeAppTrigger)).Methods(http.MethodPost)

	authRouter.HandleFunc("/triggers/{trigger_id}/executions", system.Wrapper(apiServer.listTriggerExecutions)).Methods(http.MethodGet)

	// Knowledge search endpoint (prompt= param)
	authRouter.HandleFunc("/search", system.Wrapper(apiServer.knowledgeSearch)).Methods(http.MethodGet).Queries("prompt", "{prompt}")
	authRouter.HandleFunc("/resource-search", system.Wrapper(apiServer.resourceSearch)).Methods(http.MethodPost)

	authRouter.HandleFunc("/knowledge", system.Wrapper(apiServer.listKnowledge)).Methods(http.MethodGet)
	authRouter.HandleFunc("/knowledge/{id}", system.Wrapper(apiServer.getKnowledge)).Methods(http.MethodGet)
	authRouter.HandleFunc("/knowledge/{id}", system.Wrapper(apiServer.deleteKnowledge)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/knowledge/{id}/refresh", system.Wrapper(apiServer.refreshKnowledge)).Methods(http.MethodPost)
	authRouter.HandleFunc("/knowledge/{id}/complete", system.Wrapper(apiServer.completeKnowledgePreparation)).Methods(http.MethodPost)
	authRouter.HandleFunc("/knowledge/{id}/versions", system.Wrapper(apiServer.listKnowledgeVersions)).Methods(http.MethodGet)
	authRouter.HandleFunc("/knowledge/{id}/download", apiServer.downloadKnowledgeFiles).Methods(http.MethodGet)

	// Skill routes
	authRouter.HandleFunc("/skills", system.DefaultWrapper(apiServer.handleListSkills)).Methods("GET")
	authRouter.HandleFunc("/skills/{id}", system.DefaultWrapper(apiServer.handleGetSkill)).Methods("GET")
	authRouter.HandleFunc("/skills/reload", system.DefaultWrapper(apiServer.handleReloadSkills)).Methods("POST")
	authRouter.HandleFunc("/skills/validate", system.DefaultWrapper(apiServer.handleValidateMcpSkill)).Methods("POST")
	// External agent routes - desktop streaming and Zed agent communication
	// Note: Session start/stop/resume use /sessions endpoints, not /external-agents
	// WebSocket: Zed agent bidirectional communication (chat, tool calls)
	userOrRunnerRouter.HandleFunc("/external-agents/sync", apiServer.authorizeExternalAgentSync(apiServer.handleExternalAgentSync)).Methods("GET")

	authRouter.HandleFunc("/external-agents/{sessionID}/screenshot", apiServer.getExternalAgentScreenshot).Methods("GET")              // Desktop screenshots for previews and fallback display
	authRouter.HandleFunc("/bandwidth-probe", apiServer.getBandwidthProbe).Methods("GET")                                              // Network throughput measurement for adaptive video bitrate
	authRouter.HandleFunc("/external-agents/{sessionID}/clipboard", apiServer.getExternalAgentClipboard).Methods("GET")                // Read remote desktop clipboard to sync locally
	authRouter.HandleFunc("/external-agents/{sessionID}/clipboard", apiServer.setExternalAgentClipboard).Methods("POST")               // Write local clipboard to remote desktop
	authRouter.HandleFunc("/external-agents/{sessionID}/upload", apiServer.uploadFileToSandbox).Methods("POST")                        // Upload files to sandbox container
	authRouter.HandleFunc("/external-agents/{sessionID}/file", apiServer.getExternalAgentFile).Methods(http.MethodGet)                 // Read uploaded chat attachments
	authRouter.HandleFunc("/external-agents/{sessionID}/exec", apiServer.execInSandbox).Methods("POST")                                // Execute an authenticated sandbox command
	authRouter.HandleFunc("/external-agents/{sessionID}/ws/input", apiServer.proxyInputWebSocket).Methods("GET")                       // WebSocket: keyboard/mouse input stream
	authRouter.HandleFunc("/external-agents/{sessionID}/ws/stream", apiServer.proxyStreamWebSocket).Methods("GET")                     // WebSocket: H.264 video stream (primary)
	authRouter.HandleFunc("/external-agents/{sessionID}/configure-pending-session", apiServer.configurePendingSession).Methods("POST") // Configure session before container starts
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-review", apiServer.getWorkspaceReview).Methods("GET")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-review/turn/{interactionID}", apiServer.getWorkspaceTurnReview).Methods("GET")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-files", apiServer.getWorkspaceFiles).Methods("GET")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-file", apiServer.getWorkspaceFile).Methods("GET")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-file/download", apiServer.downloadWorkspaceFile).Methods("GET")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-file", apiServer.putWorkspaceFile).Methods("PUT")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspace-skills", apiServer.getWorkspaceSkills).Methods("GET")
	authRouter.HandleFunc("/external-agents/{sessionID}/workspaces", apiServer.getExternalAgentWorkspaces).Methods("GET") // List git workspaces in container

	// Sandbox instance registry routes (multi-sandbox support)
	apiServer.registerSandboxRegistryRoutes(authRouter, runnerRouter, adminOrRunnerRouter, userOrRunnerRouter)
	// Reverse dial endpoint: sandbox hosts register with the runner token,
	// desktops with their session's key (ownership checked in the handler)
	userOrRunnerRouter.Handle("/revdial", apiServer.handleRevDial()).Methods("GET")

	// RDP proxy management endpoints
	// Note: RDP proxy health endpoint removed - not implemented

	// External agent WebSocket runner endpoint
	apiServer.startExternalAgentRunnerWebSocketServer(subRouter, "/ws/external-agent-runner")

	authRouter.HandleFunc("/external-agents/{sessionID}/command", apiServer.sendCommandToExternalAgentHandler).Methods("POST")

	// Agent Sandboxes debugging routes (admin only). Registered on
	// adminRouter so requireAdmin actually enforces the gate. Comment
	// previously claimed "admin only" while the route sat on authRouter
	// (any authenticated user) — this PR widens what the response
	// includes (per-GPU sandbox_id), so the gap is closed at the same
	// time. The /admin/... path prefix is required because adminRouter
	// is a MatcherFunc subrouter, not a PathPrefix subrouter — see
	// server.go:760.
	adminRouter.HandleFunc("/admin/agent-sandboxes/debug", apiServer.getAgentSandboxesDebug).Methods("GET")
	adminRouter.HandleFunc("/admin/agent-sandboxes/events", apiServer.getAgentSandboxesEvents).Methods("GET")

	// UI @ functionality
	authRouter.HandleFunc("/context-menu", system.Wrapper(apiServer.contextMenuHandler)).Methods(http.MethodGet)

	// User auth, BFF
	insecureRouter.HandleFunc("/auth/register", apiServer.register).Methods(http.MethodPost)
	insecureRouter.HandleFunc("/invitations/{id}/info", apiServer.publicInvitationInfo).Methods(http.MethodGet)
	// Authenticates itself (session + CSRF) so waitlisted accounts can accept.
	insecureRouter.HandleFunc("/invitations/{id}/accept", apiServer.acceptInvitationHandler).Methods(http.MethodPost)
	insecureRouter.HandleFunc("/auth/login", apiServer.login).Methods(http.MethodPost)
	insecureRouter.HandleFunc("/auth/callback", apiServer.callback).Methods(http.MethodGet)
	insecureRouter.HandleFunc("/auth/user", apiServer.user).Methods(http.MethodGet)
	insecureRouter.HandleFunc("/auth/session", apiServer.session).Methods(http.MethodGet)
	insecureRouter.HandleFunc("/auth/logout", apiServer.logout).Methods(http.MethodPost)
	insecureRouter.HandleFunc("/auth/authenticated", apiServer.authenticated).Methods(http.MethodGet)
	insecureRouter.HandleFunc("/auth/refresh", apiServer.refresh).Methods(http.MethodPost)

	insecureRouter.HandleFunc("/auth/password-reset", apiServer.passwordReset).Methods(http.MethodPost)
	insecureRouter.HandleFunc("/auth/password-reset-complete", apiServer.passwordResetComplete).Methods(http.MethodPost)
	insecureRouter.HandleFunc("/auth/desktop-callback", apiServer.desktopCallback).Methods(http.MethodGet)

	authRouter.HandleFunc("/auth/password-update", apiServer.passwordUpdate).Methods(http.MethodPost) // Update for authenticated users
	authRouter.HandleFunc("/auth/update", apiServer.accountUpdate).Methods(http.MethodPost)           // Update for authenticated users

	// Orgs, authz
	authRouter.HandleFunc("/organizations", apiServer.listOrganizations).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations", apiServer.createOrganization).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}", apiServer.getOrganization).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}", apiServer.updateOrganization).Methods(http.MethodPut)
	authRouter.HandleFunc("/organizations/{id}", apiServer.deleteOrganization).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{id}/members", apiServer.listOrganizationMembers).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/members", apiServer.addOrganizationMember).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/members/{user_id}", apiServer.removeOrganizationMember).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{id}/members/{user_id}", apiServer.updateOrganizationMember).Methods(http.MethodPut)
	authRouter.HandleFunc("/organizations/{id}/invitations", apiServer.listOrganizationInvitations).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/invitations", apiServer.createOrganizationInvitationHandler).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/invitations/{invitation_id}", apiServer.deleteOrganizationInvitation).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{id}/invitations/{invitation_id}/link", apiServer.createInvitationLink).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/users/lookup", apiServer.lookupOrgUser).Methods(http.MethodGet)

	authRouter.HandleFunc("/organizations/{id}/roles", apiServer.listOrganizationRoles).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/guidelines-history", apiServer.getOrganizationGuidelinesHistory).Methods(http.MethodGet)

	// Org API Keys
	authRouter.HandleFunc("/organizations/{id}/api_keys", apiServer.listOrgAPIKeys).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/api_keys", apiServer.createOrgAPIKey).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/api_keys/{key}", apiServer.deleteOrgAPIKey).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints", apiServer.listWebhookEndpoints).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints", apiServer.createWebhookEndpoint).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints/{endpoint_id}", apiServer.updateWebhookEndpoint).Methods(http.MethodPut)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints/{endpoint_id}", apiServer.deleteWebhookEndpoint).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints/{endpoint_id}/rotate-secret", apiServer.rotateWebhookEndpointSecret).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints/{endpoint_id}/deliveries", apiServer.listWebhookDeliveries).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/webhook-endpoints/{endpoint_id}/deliveries/{delivery_id}/replay", apiServer.replayWebhookDelivery).Methods(http.MethodPost)

	// Coding-agent harness policy. Providers remain independent organization
	// endpoints; tasks combine an enabled harness with a provider/model.
	authRouter.HandleFunc("/organizations/{org_id}/code-agent-harnesses", system.Wrapper(apiServer.listOrgCodeAgentHarnesses)).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/code-agent-harnesses", system.Wrapper(apiServer.updateOrgCodeAgentHarnesses)).Methods(http.MethodPut)

	// Sandboxes API — ephemeral org-scoped containers (Vercel-style).
	authRouter.HandleFunc("/sandbox-runtimes", apiServer.listSandboxRuntimes).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes", apiServer.listOrgSandboxes).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes", apiServer.createOrgSandbox).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}", apiServer.getSandbox).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}", apiServer.updateSandbox).Methods(http.MethodPatch)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}", apiServer.deleteSandbox).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/commands", apiServer.runSandboxCommand).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/commands", apiServer.listSandboxCommands).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/commands/{cmd_id}", apiServer.getSandboxCommand).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/commands/{cmd_id}/logs", apiServer.streamSandboxCommandLogs).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/commands/{cmd_id}/kill", apiServer.killSandboxCommand).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/files", apiServer.sandboxFile).Methods(http.MethodGet, http.MethodPut, http.MethodDelete)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/files/list", apiServer.listSandboxFiles).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/terminal", apiServer.sandboxTerminal).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/terminal/sessions", apiServer.sandboxTerminalSessions).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/screenshot", apiServer.sandboxScreenshot).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{org_id}/sandboxes/{id}/billing", apiServer.sandboxBilling).Methods(http.MethodGet)

	// Teams
	authRouter.HandleFunc("/organizations/{id}/teams", apiServer.listTeams).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/teams", apiServer.createTeam).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/teams/{team_id}", apiServer.updateTeam).Methods(http.MethodPut)
	authRouter.HandleFunc("/organizations/{id}/teams/{team_id}", apiServer.deleteTeam).Methods(http.MethodDelete)
	authRouter.HandleFunc("/organizations/{id}/teams/{team_id}/members", apiServer.listTeamMembers).Methods(http.MethodGet)
	authRouter.HandleFunc("/organizations/{id}/teams/{team_id}/members", apiServer.addTeamMember).Methods(http.MethodPost)
	authRouter.HandleFunc("/organizations/{id}/teams/{team_id}/members/{user_id}", apiServer.removeTeamMember).Methods(http.MethodDelete)

	// Sandbox-absorbs-runner pivot: legacy /dashboard endpoint gone — UI
	// reads SandboxInstance + RunnerProfile + /v1/models directly.
	adminRouter.HandleFunc("/organization-domains", apiServer.listOrganizationDomains).Methods(http.MethodGet)
	adminRouter.HandleFunc("/users", system.DefaultWrapper(apiServer.usersList)).Methods(http.MethodGet)
	adminRouter.HandleFunc("/users", system.DefaultWrapper(apiServer.createUser)).Methods(http.MethodPost)

	adminRouter.HandleFunc("/admin/users/{id}/password", system.DefaultWrapper(apiServer.adminResetPassword)).Methods(http.MethodPut)
	// system.Wrapper, not DefaultWrapper: DefaultWrapper flattens every error to
	// 500, and a caller must be able to tell "this person has no Helix account"
	// (expected, fall back quietly) from "Helix is broken" (shout).
	adminRouter.HandleFunc("/admin/users/{id}/api-keys", system.Wrapper(apiServer.adminMintUserAPIKey)).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/users/{id}", system.DefaultWrapper(apiServer.adminDeleteUser)).Methods(http.MethodDelete)
	adminRouter.HandleFunc("/admin/users/{id}/approve", system.DefaultWrapper(apiServer.adminApproveUser)).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/users/{id}/trial-activate", system.DefaultWrapper(apiServer.adminActivateTrial)).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/users/{id}/trial-activate", system.DefaultWrapper(apiServer.adminRevokeTrial)).Methods(http.MethodDelete)
	adminRouter.HandleFunc("/admin/users/{id}/credits", system.DefaultWrapper(apiServer.adminGrantCredits)).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/users/{id}/owned-orgs", system.DefaultWrapper(apiServer.listUserOwnedOrgs)).Methods(http.MethodGet)

	adminRouter.HandleFunc("/admin/orgs", apiServer.adminListOrganizations).Methods(http.MethodGet)
	adminRouter.HandleFunc("/admin/orgs/{id}/plan", apiServer.adminSetOrgPlan).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/models/replace", system.Wrapper(apiServer.adminReplaceModel)).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/service-accounts", system.Wrapper(apiServer.adminCreateServiceAccount)).Methods(http.MethodPost)

	// Request audit trail reads (incident forensics): newest first, filterable.
	adminRouter.HandleFunc("/admin/audit-events", apiServer.listRequestAuditEvents).Methods(http.MethodGet)

	// Sandbox-absorbs-runner pivot: /scheduler/heartbeats and /slots
	// endpoints removed — no scheduler, no slots.
	adminRouter.HandleFunc("/llm_calls", system.Wrapper(apiServer.listLLMCalls)).Methods(http.MethodGet)

	// Runner profiles (compose-based runner replacement). All routes are
	// admin-only — operators define and assign profiles.
	adminRouter.HandleFunc("/runner-profiles", apiServer.listRunnerProfiles).Methods(http.MethodGet)
	adminRouter.HandleFunc("/runner-profiles", apiServer.createRunnerProfile).Methods(http.MethodPost)
	adminRouter.HandleFunc("/runner-profiles/{id}", apiServer.getRunnerProfile).Methods(http.MethodGet)
	adminRouter.HandleFunc("/runner-profiles/{id}", apiServer.updateRunnerProfile).Methods(http.MethodPut)
	adminRouter.HandleFunc("/runner-profiles/{id}", apiServer.deleteRunnerProfile).Methods(http.MethodDelete)
	adminRouter.HandleFunc("/runners/{runner_id}/compatible-profiles", apiServer.listCompatibleRunnerProfiles).Methods(http.MethodGet)
	adminRouter.HandleFunc("/runners/{runner_id}/assignment", apiServer.getRunnerAssignment).Methods(http.MethodGet)
	adminRouter.HandleFunc("/runners/{runner_id}/assign-profile", apiServer.assignRunnerProfile).Methods(http.MethodPost)
	adminRouter.HandleFunc("/runners/{runner_id}/clear-profile", apiServer.clearRunnerProfile).Methods(http.MethodPost)
	// Inference-only toggle: stop/allow new sandbox placement on a runner.
	adminRouter.HandleFunc("/sandboxes/{id}/placement", apiServer.setSandboxPlacement).Methods(http.MethodPut)
	// Live-tail of a runner's hydra-aggregated logs over WebSocket.
	// See design/2026-05-29-admin-runner-logs.md.
	// NOTE: adminRouter is auth-based, not path-based (MatcherFunc, no
	// PathPrefix). Existing admin user routes hard-prefix `/admin/` so
	// they live at /api/v1/admin/... — the runner-profile family above
	// (`/runner-profiles`, `/runners/...`) lives at /api/v1/... and is
	// an existing naming inconsistency. This new route follows the
	// /admin/... convention to match the frontend's URL builder.
	adminRouter.HandleFunc("/admin/runners/{runner_id}/logs", apiServer.streamAdminRunnerLogs).Methods(http.MethodGet)

	// Per-runner tokens: mint, list, revoke (admin only).
	apiServer.registerRunnerTokenRoutes(adminRouter)

	// Runner-token-authenticated read paths so the sandbox-side compose-
	// manager can fetch its own assignment + profile content using the
	// shared runner token. Distinct paths avoid colliding with the
	// admin-only /runners/{id}/... namespace (gorilla/mux matches the
	// admin subrouter first and rejects the runner token).
	runnerRouter.HandleFunc("/runner/{runner_id}/assignment", apiServer.getRunnerAssignment).Methods(http.MethodGet)
	runnerRouter.HandleFunc("/runner/profiles/{id}", apiServer.getRunnerProfile).Methods(http.MethodGet)

	// OpenAI-compatible /v1/models — union of models across runners whose
	// active profile is `running`. No auth on the read; matches OpenAI's
	// public-list convention. The chat/embeddings/images endpoints (which
	// stream actual inference) keep their existing auth.
	authRouter.HandleFunc("/v1/models", apiServer.listInferenceModels).Methods(http.MethodGet)

	// Sandbox-absorbs-runner pivot: /logs and per-slot logs endpoints gone
	// (they used the runner's slot CRUD API). Per-service compose logs
	// will be exposed via a future /api/v1/runner/{id}/services/{name}/logs
	// route on the runnerRouter.

	// Helix models — unified registry: list combines store metadata with
	// available-from-router models (see profile-derived integration).
	authRouter.HandleFunc("/helix-models", apiServer.listHelixModels).Methods(http.MethodGet)
	// Memory-estimate endpoints removed with the scheduler.
	// only admins can create, update, or delete helix models
	adminRouter.HandleFunc("/helix-models", apiServer.createHelixModel).Methods(http.MethodPost)
	adminRouter.HandleFunc("/helix-models/{id:.*}", apiServer.updateHelixModel).Methods(http.MethodPut)
	adminRouter.HandleFunc("/helix-models/{id:.*}", apiServer.deleteHelixModel).Methods(http.MethodDelete)

	// Dynamic model info - all operations require admin privileges
	adminRouter.HandleFunc("/model-info", apiServer.listDynamicModelInfos).Methods(http.MethodGet)
	adminRouter.HandleFunc("/model-info", apiServer.createDynamicModelInfo).Methods(http.MethodPost)
	adminRouter.HandleFunc("/model-info/{id:.*}", apiServer.getDynamicModelInfo).Methods(http.MethodGet)
	adminRouter.HandleFunc("/model-info/{id:.*}", apiServer.updateDynamicModelInfo).Methods(http.MethodPut)
	adminRouter.HandleFunc("/model-info/{id:.*}", apiServer.deleteDynamicModelInfo).Methods(http.MethodDelete)

	// System settings - only admins can access
	adminRouter.HandleFunc("/system/host-history", apiServer.getHostHistory).Methods(http.MethodGet)
	adminRouter.HandleFunc("/system/settings", apiServer.getSystemSettings).Methods(http.MethodGet)
	adminRouter.HandleFunc("/system/settings", apiServer.updateSystemSettings).Methods(http.MethodPut)

	// Kodit admin routes
	adminRouter.HandleFunc("/admin/kodit/stats", apiServer.adminGetKoditStats).Methods(http.MethodGet)
	adminRouter.HandleFunc("/admin/kodit/repositories", apiServer.adminListKoditRepositories).Methods(http.MethodGet)
	// Batch routes before /{koditRepoId}/...: otherwise "batch" is read as a
	// repository id and POST .../batch/rescan reaches the single-repo rescan.
	adminRouter.HandleFunc("/admin/kodit/repositories/batch/delete", apiServer.adminBatchDeleteKoditRepositories).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/kodit/repositories/batch/rescan", apiServer.adminBatchRescanKoditRepositories).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/kodit/repositories/{koditRepoId}", apiServer.adminGetKoditRepository).Methods(http.MethodGet)
	adminRouter.HandleFunc("/admin/kodit/repositories/{koditRepoId}/sync", apiServer.adminSyncKoditRepository).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/kodit/repositories/{koditRepoId}/rescan", apiServer.adminRescanKoditRepository).Methods(http.MethodPost)
	adminRouter.HandleFunc("/admin/kodit/repositories/{koditRepoId}/tasks", apiServer.adminGetKoditRepositoryTasks).Methods(http.MethodGet)
	adminRouter.HandleFunc("/admin/kodit/repositories/{koditRepoId}", apiServer.adminDeleteKoditRepository).Methods(http.MethodDelete)
	adminRouter.HandleFunc("/admin/kodit/queue", apiServer.adminListKoditQueue).Methods(http.MethodGet)
	adminRouter.HandleFunc("/admin/kodit/queue/{taskId}", apiServer.adminDeleteKoditTask).Methods(http.MethodDelete)
	adminRouter.HandleFunc("/admin/kodit/queue/{taskId}/priority", apiServer.adminUpdateKoditTaskPriority).Methods(http.MethodPut)

	apiServer.registerRunnerNATSProxy(insecureRouter)

	registerDebugRoutes(router, apiServer.authMiddleware.extractMiddleware)

	// Register Git HTTP protocol routes for clone/push operations BEFORE default handler
	// These routes don't use authRouter - they have their own auth middleware
	// IMPORTANT: Must be before registerDefaultHandler to avoid being proxied to frontend
	apiServer.gitHTTPServer.RegisterRoutes(router)

	// /artifacts/{id} is a frontend viewer. Its iframe enters the isolated
	// artifact origin through these narrowly scoped embed routes.
	artifactEmbedHandler := apiServer.authMiddleware.extractMiddleware(http.HandlerFunc(apiServer.serveArtifactEmbed))
	router.Handle("/artifacts/{artifact_id}/embed", artifactEmbedHandler).Methods(http.MethodGet, http.MethodHead)
	router.Handle("/artifacts/{artifact_id}/embed/", artifactEmbedHandler).Methods(http.MethodGet, http.MethodHead)
	router.Handle("/artifacts/{artifact_id}/embed/{artifact_path:.*}", artifactEmbedHandler).Methods(http.MethodGet, http.MethodHead)
	artifactDocumentHandler := apiServer.authMiddleware.extractMiddleware(http.HandlerFunc(apiServer.serveArtifactDocument))
	router.Handle("/artifacts/{artifact_id}/document", artifactDocumentHandler).Methods(http.MethodGet, http.MethodHead)
	artifactDownloadHandler := apiServer.authMiddleware.extractMiddleware(http.HandlerFunc(apiServer.serveArtifactDownload))
	router.Handle("/artifacts/{artifact_id}/download", artifactDownloadHandler).Methods(http.MethodGet, http.MethodHead)
	artifactViewerHandler := apiServer.authMiddleware.extractMiddleware(http.HandlerFunc(apiServer.getArtifactViewer))
	insecureRouter.Handle("/public/artifacts/{artifact_id}", artifactViewerHandler).Methods(http.MethodGet)
	// Public: Slack and other chat apps fetch link preview images without
	// cookies. Only a task's title, number, status, PR counts and project name
	// are drawn; see linkpreview.Preview.
	insecureRouter.HandleFunc("/public/spec-tasks/{taskId}/preview.png", apiServer.serveSpecTaskPreviewImage).Methods(http.MethodGet, http.MethodHead)
	apiServer.registerSecretIntakeRoutes(router, authRouter)
	apiServer.registerSessionSecretRequestRoutes(authRouter)

	// Set a custom NotFoundHandler for /api/v1/ routes to log unknown paths
	subRouter.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Error().
			Str("method", r.Method).
			Str("path", r.URL.Path).
			Str("remote_addr", r.RemoteAddr).
			Msg("unknown API path")
		http.Error(w, "Not Found", http.StatusNotFound)
	})

	// proxy other routes to frontend (MUST BE LAST - catch-all handler)
	apiServer.registerDefaultHandler(router)

	// only admins can manage licenses
	adminRouter.HandleFunc("/license", apiServer.handleGetLicenseKey).Methods("GET")
	adminRouter.HandleFunc("/license", apiServer.handleSetLicenseKey).Methods("POST")

	// OAuth routes
	// These routes are already set up by apiServer.setupOAuthRoutes(authRouter) above

	// Project routes
	authRouter.HandleFunc("/projects/sidebar-summary", system.Wrapper(apiServer.listProjectSidebarSummaries)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects", system.Wrapper(apiServer.listProjects)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects", system.Wrapper(apiServer.createProject)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/apply", system.Wrapper(apiServer.applyProject)).Methods(http.MethodPut)
	authRouter.HandleFunc("/projects/{id}", system.Wrapper(apiServer.getProject)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/artifacts", apiServer.listProjectArtifacts).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/artifacts", apiServer.createProjectArtifact).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/spec-task-agents", system.Wrapper(apiServer.listProjectSpecTaskAgents)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}", system.Wrapper(apiServer.updateProject)).Methods(http.MethodPut)
	authRouter.HandleFunc("/projects/{id}", system.Wrapper(apiServer.deleteProject)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/projects/{id}/repositories", system.Wrapper(apiServer.getProjectRepositories)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/vcs-connections", system.Wrapper(apiServer.getProjectVCSConnections)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/goose-recipes", system.Wrapper(apiServer.listProjectGooseRecipes)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/repositories/{repo_id}/primary", system.Wrapper(apiServer.setProjectPrimaryRepository)).Methods(http.MethodPut)
	authRouter.HandleFunc("/projects/{id}/repositories/{repo_id}/attach", system.Wrapper(apiServer.attachRepositoryToProject)).Methods(http.MethodPut)
	authRouter.HandleFunc("/projects/{id}/repositories/{repo_id}/detach", system.Wrapper(apiServer.detachRepositoryFromProject)).Methods(http.MethodPut)
	authRouter.HandleFunc("/projects/{id}/exploratory-session", system.Wrapper(apiServer.getProjectExploratorySession)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/exploratory-session", system.Wrapper(apiServer.startExploratorySession)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/exploratory-session", system.Wrapper(apiServer.stopExploratorySession)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/projects/{id}/startup-script/history", wrapWithETag[[]services.StartupScriptVersion](apiServer.getProjectStartupScriptHistory)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/guidelines-history", system.Wrapper(apiServer.getProjectGuidelinesHistory)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/move", system.Wrapper(apiServer.moveProject)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/usage", system.Wrapper(apiServer.getProjectUsage)).Methods(http.MethodGet)

	// Project web service hosting (name-based virtual hosting + custom domains).
	authRouter.HandleFunc("/projects/{id}/web-service", system.Wrapper(apiServer.getProjectWebService)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/web-service", system.Wrapper(apiServer.putProjectWebService)).Methods(http.MethodPut)
	authRouter.HandleFunc("/projects/{id}/web-service/active-sandbox", system.Wrapper(apiServer.setActiveWebServiceSandbox)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/web-service/deploy", system.Wrapper(apiServer.deployProjectWebService)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/web-service/logs", system.Wrapper(apiServer.getProjectWebServiceLogs)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/web-service/domains", system.Wrapper(apiServer.addProjectWebServiceDomain)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/web-service/domains/{domain_id}", system.Wrapper(apiServer.deleteProjectWebServiceDomain)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/projects/{id}/move/preview", system.Wrapper(apiServer.moveProjectPreview)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/docker-cache/build", system.Wrapper(apiServer.triggerGoldenBuild)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/docker-cache/cancel", system.Wrapper(apiServer.cancelGoldenBuild)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/docker-cache", system.Wrapper(apiServer.deleteDockerCache)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/projects/{id}/docker-cache/zfs-tree", system.Wrapper(apiServer.getDockerCacheZFSTree)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/tasks-progress", apiServer.getBatchTaskProgress).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/tasks-usage", apiServer.getBatchTaskUsage).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{projectId}/labels", apiServer.listProjectLabels).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/pin", system.Wrapper(apiServer.pinProject)).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/pin", system.Wrapper(apiServer.unpinProject)).Methods(http.MethodDelete)

	// Project access grant routes
	authRouter.HandleFunc("/projects/{id}/access-grants", apiServer.listProjectAccessGrants).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/access-grants", apiServer.createProjectAccessGrant).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/access-grants/{grant_id}", apiServer.deleteProjectAccessGrant).Methods(http.MethodDelete)

	// Project secrets routes (encrypted at rest, injected as env vars in sessions)
	authRouter.HandleFunc("/projects/{id}/secrets", system.Wrapper(apiServer.listProjectSecrets)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/secrets", system.Wrapper(apiServer.createProjectSecret)).Methods(http.MethodPost)

	// Project audit log routes
	authRouter.HandleFunc("/projects/{id}/audit-logs", system.Wrapper(apiServer.listProjectAuditLogs)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/api_keys", system.Wrapper(apiServer.listProjectAPIKeys)).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/api_keys/{key_id}", system.Wrapper(apiServer.deleteProjectAPIKey)).Methods(http.MethodDelete)
	authRouter.HandleFunc("/artifacts/{artifact_id}", apiServer.getArtifact).Methods(http.MethodGet)
	authRouter.HandleFunc("/artifacts/{artifact_id}/download", apiServer.serveArtifactDownload).Methods(http.MethodGet, http.MethodHead)
	authRouter.HandleFunc("/artifacts/{artifact_id}", apiServer.updateArtifact).Methods(http.MethodPut)
	authRouter.HandleFunc("/artifacts/{artifact_id}", apiServer.deleteArtifact).Methods(http.MethodDelete)
	authRouter.HandleFunc("/artifacts/{artifact_id}/versions", apiServer.listArtifactVersions).Methods(http.MethodGet)

	// Sample project routes (simple in-memory)
	authRouter.HandleFunc("/sample-projects/simple", system.Wrapper(apiServer.listSimpleSampleProjects)).Methods(http.MethodGet)
	authRouter.HandleFunc("/sample-projects/simple/fork", system.Wrapper(apiServer.forkSimpleProject)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sample-projects/simple/check-access", system.Wrapper(apiServer.checkSampleProjectAccess)).Methods(http.MethodPost)
	authRouter.HandleFunc("/sample-projects/simple/fork-repos", system.Wrapper(apiServer.forkSampleProjectRepositories)).Methods(http.MethodPost)

	// Attention event routes
	authRouter.HandleFunc("/attention-events", apiServer.listAttentionEvents).Methods(http.MethodGet)
	authRouter.HandleFunc("/attention-events/dismiss-all", apiServer.dismissAllAttentionEvents).Methods(http.MethodPost)
	authRouter.HandleFunc("/attention-events/{id}", apiServer.updateAttentionEvent).Methods(http.MethodPut)

	// Spec-driven task routes
	authRouter.HandleFunc("/spec-tasks/from-prompt", apiServer.createTaskFromPrompt).Methods(http.MethodPost, http.MethodOptions)
	authRouter.HandleFunc("/spec-tasks", apiServer.listTasks).Methods(http.MethodGet)
	// Registered before /spec-tasks/{taskId}, which would otherwise match it.
	authRouter.HandleFunc("/spec-tasks/board-settings", apiServer.getBoardSettings).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/board-settings", apiServer.updateBoardSettings).Methods(http.MethodPut)
	authRouter.HandleFunc("/spec-tasks/{taskId}", apiServer.getTask).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/refresh-pull-request", apiServer.refreshSpecTaskPullRequest).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{taskId}", apiServer.updateSpecTask).Methods(http.MethodPut)
	authRouter.HandleFunc("/agent-tools", apiServer.listAgentToolCatalogue).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/execution-config", apiServer.getSpecTaskExecutionConfig).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/execution-config", apiServer.updateSpecTaskExecutionConfig).Methods(http.MethodPatch)
	authRouter.HandleFunc("/spec-tasks/{taskId}/interactive-embed-model", apiServer.getInteractiveEmbedModel).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/interactive-embed-model", apiServer.updateInteractiveEmbedModel).Methods(http.MethodPatch)
	authRouter.HandleFunc("/spec-tasks/{taskId}", apiServer.deleteSpecTask).Methods(http.MethodDelete)
	authRouter.HandleFunc("/spec-tasks/{taskId}/archive", apiServer.archiveSpecTask).Methods(http.MethodPatch)
	authRouter.HandleFunc("/spec-tasks/{taskId}/specs", apiServer.getTaskSpecs).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/progress", apiServer.getTaskProgress).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/start-planning", apiServer.startPlanning).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{taskId}/approve-specs", apiServer.approveSpecs).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{taskId}/clone", apiServer.cloneSpecTask).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{taskId}/clone-groups", apiServer.listCloneGroups).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/labels", apiServer.addSpecTaskLabel).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{taskId}/labels/{label}", apiServer.removeSpecTaskLabel).Methods(http.MethodDelete)

	// Spec task attachments (screenshots / documents)
	authRouter.HandleFunc("/spec-tasks/{taskId}/attachments", apiServer.uploadSpecTaskAttachments).Methods(http.MethodPost, http.MethodOptions)
	authRouter.HandleFunc("/spec-tasks/{taskId}/attachments", apiServer.listSpecTaskAttachments).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/attachments/{attId}", apiServer.deleteSpecTaskAttachment).Methods(http.MethodDelete)
	authRouter.HandleFunc("/spec-tasks/{id}/usage", system.Wrapper(apiServer.getSpecTaskUsage)).Methods(http.MethodGet)
	authRouter.HandleFunc("/clone-groups/{groupId}/progress", apiServer.getCloneGroupProgress).Methods(http.MethodGet)
	authRouter.HandleFunc("/repositories/without-projects", apiServer.listReposWithoutProjects).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/quick-create", apiServer.quickCreateProject).Methods(http.MethodPost)

	// Workflow automation routes
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/approve-implementation", apiServer.approveImplementation).Methods(http.MethodPost) // MOVE
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/pr-proposals", apiServer.listSpecTaskPRProposals).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/pr-proposals/{proposal_id}/decide", apiServer.decideSpecTaskPRProposal).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/completion/decide", apiServer.decideSpecTaskCompletion).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/stop-agent", apiServer.stopAgentSession).Methods(http.MethodPost)

	// Design review routes
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews", apiServer.listDesignReviews).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}", apiServer.getDesignReview).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}/document", apiServer.updateDesignReviewDocument).Methods(http.MethodPut)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}/submit", apiServer.submitDesignReview).Methods(http.MethodPost) // TODO: move
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}/comments", apiServer.createDesignReviewComment).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}/comments", apiServer.listDesignReviewComments).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}/comments/{comment_id}/resolve", apiServer.resolveDesignReviewComment).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{spec_task_id}/design-reviews/{review_id}/comment-queue-status", apiServer.getDesignReviewCommentQueueStatus).Methods(http.MethodGet)

	// Zed integration routes
	authRouter.HandleFunc("/zed/events", apiServer.handleZedInstanceEvent).Methods(http.MethodPost)
	authRouter.HandleFunc("/zed/instances/{instanceId}/threads/{threadId}/events", apiServer.handleZedThreadEvent).Methods(http.MethodPost)
	authRouter.HandleFunc("/zed/instances/{instanceId}/heartbeat", apiServer.handleZedConnectionHeartbeat).Methods(http.MethodPost)
	authRouter.HandleFunc("/zed/threads/{threadId}/activity", apiServer.updateZedThreadActivity).Methods(http.MethodPost)
	authRouter.HandleFunc("/spec-tasks/{taskId}/zed-instance", apiServer.getZedInstanceStatus).Methods(http.MethodGet)
	authRouter.HandleFunc("/spec-tasks/{taskId}/zed-instance", apiServer.shutdownZedInstance).Methods(http.MethodDelete)
	authRouter.HandleFunc("/spec-tasks/{taskId}/zed-threads", apiServer.listZedThreads).Methods(http.MethodGet)
	authRouter.HandleFunc("/work-sessions/{sessionId}/zed-thread", apiServer.createZedThreadForWorkSession).Methods(http.MethodPost)

	// Git repository routes (actual git repository management)
	// Create a repository in the user's own GitHub/GitLab account from a template.
	// Registered before /git/repositories/{id} so "from-template" is not read as an id.
	authRouter.HandleFunc("/git/owners", apiServer.listGitOwners).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/from-template", apiServer.createGitRepositoryFromTemplate).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories", apiServer.createGitRepository).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories", apiServer.listGitRepositories).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}", apiServer.getGitRepository).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}", apiServer.updateGitRepository).Methods(http.MethodPut)
	authRouter.HandleFunc("/git/repositories/{id}", apiServer.deleteGitRepository).Methods(http.MethodDelete)
	authRouter.HandleFunc("/git/repositories/{id}/clone-command", apiServer.getGitRepositoryCloneCommand).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/branches", apiServer.listGitRepositoryBranches).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/branches", apiServer.createGitRepositoryBranch).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/tree", apiServer.browseGitRepositoryTree).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/contents", apiServer.getGitRepositoryFileContents).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/contents", apiServer.createOrUpdateGitRepositoryFileContents).Methods(http.MethodPut)
	authRouter.HandleFunc("/git/repositories/{id}/enrichments", apiServer.getRepositoryEnrichments).Methods(http.MethodGet)
	authRouter.HandleFunc("/kodit/repositories/{koditRepoId}/enrichments", apiServer.getKoditRepoEnrichments).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/enrichments/{enrichmentId}", apiServer.getEnrichment).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/kodit-commits", apiServer.getRepositoryKoditCommits).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/search-snippets", apiServer.searchRepositorySnippets).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/kodit-status", apiServer.getRepositoryIndexingStatus).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/kodit-rescan", apiServer.rescanRepository).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/wiki", apiServer.getRepositoryWikiTree).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/wiki-page", apiServer.getRepositoryWikiPage).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/semantic-search", apiServer.semanticSearchRepository).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/keyword-search", apiServer.keywordSearchRepository).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/visual-search", apiServer.visualSearchRepository).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/page-image", apiServer.pageImageRepository).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/grep", apiServer.grepRepository).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/files", apiServer.listRepositoryFiles).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/file-content", apiServer.readRepositoryFile).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/push-pull", apiServer.pushPullGitRepository).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/pull", apiServer.pullFromRemote).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/push", apiServer.pushToRemote).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/sync-all", apiServer.syncAllBranches).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/commits", apiServer.listGitRepositoryCommits).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/pull-requests", apiServer.listGitRepositoryPullRequests).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/pull-requests", apiServer.createGitRepositoryPullRequest).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/pulls", apiServer.listGitRepositoryPulls).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/pulls/{number}", apiServer.getGitRepositoryPull).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/pulls/{number}", apiServer.updateGitRepositoryPull).Methods(http.MethodPatch)
	authRouter.HandleFunc("/git/repositories/{id}/pulls/{number}/merge", apiServer.mergeGitRepositoryPull).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/pulls/{number}/request-rebase", apiServer.requestGitRepositoryPullRebase).Methods(http.MethodPost)

	// Browse remote repositories using PAT credentials (without needing OAuth)
	authRouter.HandleFunc("/git/browse-remote", apiServer.browseRemoteRepositories).Methods(http.MethodPost)

	// Git provider connections - persistent PAT-based connections for browsing repositories
	authRouter.HandleFunc("/git-provider-connections", apiServer.listGitProviderConnections).Methods(http.MethodGet)
	authRouter.HandleFunc("/git-provider-connections", apiServer.createGitProviderConnection).Methods(http.MethodPost)
	authRouter.HandleFunc("/git-provider-connections/{id}", apiServer.deleteGitProviderConnection).Methods(http.MethodDelete)
	authRouter.HandleFunc("/git-provider-connections/{id}/repositories", apiServer.browseGitProviderConnectionRepositories).Methods(http.MethodGet)

	// Service connections - admin-configured GitHub Apps, ADO Service Principals, etc.
	authRouter.HandleFunc("/service-connections", apiServer.listServiceConnections).Methods(http.MethodGet)
	authRouter.HandleFunc("/service-connections", apiServer.createServiceConnection).Methods(http.MethodPost)
	authRouter.HandleFunc("/service-connections/{id}", apiServer.getServiceConnection).Methods(http.MethodGet)
	authRouter.HandleFunc("/service-connections/{id}", apiServer.updateServiceConnection).Methods(http.MethodPut)
	authRouter.HandleFunc("/service-connections/{id}", apiServer.deleteServiceConnection).Methods(http.MethodDelete)
	authRouter.HandleFunc("/service-connections/{id}/test", apiServer.testServiceConnectionEndpoint).Methods(http.MethodPost)

	// Git repository access grant routes
	authRouter.HandleFunc("/git/repositories/{id}/access-grants", apiServer.listRepositoryAccessGrants).Methods(http.MethodGet)
	authRouter.HandleFunc("/git/repositories/{id}/access-grants", apiServer.createRepositoryAccessGrant).Methods(http.MethodPost)
	authRouter.HandleFunc("/git/repositories/{id}/access-grants/{grant_id}", apiServer.deleteRepositoryAccessGrant).Methods(http.MethodDelete)

	// MCP Gateway routes - unified endpoint for all MCP backends (Kodit, Helix native, etc.)
	// Supports both streamable HTTP and SSE transports for MCP protocol
	// Route: /api/v1/mcp/{server}/{path...} where server is "kodit", "helix", etc.
	authRouter.HandleFunc("/mcp/{server}", apiServer.mcpGatewayHandler).Methods(http.MethodGet, http.MethodPost, http.MethodOptions)
	authRouter.HandleFunc("/mcp/{server}/{path:.*}", apiServer.mcpGatewayHandler).Methods(http.MethodGet, http.MethodPost, http.MethodOptions)

	// Spec-driven task routes
	authRouter.HandleFunc("/specs/sample-types", apiServer.getSampleTypes).Methods(http.MethodGet)

	// SpecTask orchestrator routes
	// authRouter.HandleFunc("/spec-tasks/from-demo", system.Wrapper(apiServer.createSpecTaskFromDemo)).Methods(http.MethodPost)
	// authRouter.HandleFunc("/spec-tasks/{id}/external-agent/status", apiServer.getSpecTaskExternalAgentStatus).Methods(http.MethodGet)
	// authRouter.HandleFunc("/spec-tasks/{id}/external-agent/start", apiServer.startSpecTaskExternalAgent).Methods(http.MethodPost)
	// authRouter.HandleFunc("/spec-tasks/{id}/external-agent/stop", apiServer.stopSpecTaskExternalAgent).Methods(http.MethodPost)

	// Public design docs viewer (no auth required if task.PublicDesignDocs is true)
	subRouter.HandleFunc("/spec-tasks/{id}/view", apiServer.viewDesignDocsPublic).Methods(http.MethodGet)

	// Attachment content endpoint — public if task.PublicDesignDocs is true,
	// otherwise auth-gated by the handler itself. Mounted on the unauthenticated
	// subrouter so anonymous reads work for public design docs.
	subRouter.HandleFunc("/spec-tasks/{taskId}/attachments/{attId}/content", apiServer.getSpecTaskAttachmentContent).Methods(http.MethodGet)

	// Sample repository routes
	authRouter.HandleFunc("/samples/repositories", apiServer.createSampleRepository).Methods(http.MethodPost)
	authRouter.HandleFunc("/samples/initialize", apiServer.initializeSampleRepositories).Methods(http.MethodPost)

	apiServer.router = router

	return subRouter, nil
}

// buildRouter registers every HTTP route the API serves on apiServer.router.
// It is the single place routes are mounted, so route_auth_policy_test.go can
// walk exactly what production serves.
func (apiServer *HelixAPIServer) buildRouter(ctx context.Context) error {
	apiRouter, err := apiServer.registerRoutes(ctx)
	if err != nil {
		return err
	}
	apiServer.startUserWebSocketServer(ctx, apiRouter, "/ws/user")
	apiServer.startRunnerWebSocketServer(ctx, apiRouter, "/ws/runner")
	return nil
}

func getID(r *http.Request) string {
	vars := mux.Vars(r)
	return vars["id"]
}

// Static files router
func (apiServer *HelixAPIServer) registerDefaultHandler(router *mux.Router) {
	frontendURL := apiServer.Cfg.WebServer.FrontendURL

	if frontendURL == "" {
		log.Fatal().Msg("FRONTEND_URL must be set - use a URL (http://...) for dev proxy or a path (/www) for static files")
	}

	// If FrontendURL is a URL (http:// or https://), proxy to it (dev mode)
	// Otherwise, serve from filesystem (prod mode, e.g. /www)
	if strings.HasPrefix(frontendURL, "http://") || strings.HasPrefix(frontendURL, "https://") {
		log.Info().Msgf("proxying frontend requests to %s", frontendURL)
		router.PathPrefix("/").Handler(spa.NewSPAReverseProxyServer(frontendURL, apiServer.linkPreviewHead))
	} else {
		log.Info().Msgf("serving static UI files from %s", frontendURL)
		fileSystem := http.Dir(frontendURL)
		router.PathPrefix("/").Handler(spa.NewSPAFileServer(fileSystem, spa.ShellPolicy{FrameAncestors: apiServer.Cfg.WebServer.FrameAncestors, HeadTags: apiServer.linkPreviewHead}))
	}
}

// wrapWithETag adapts a system.Wrapper-style handler to use ETag responses.
func wrapWithETag[T any](handler func(http.ResponseWriter, *http.Request) (T, *system.HTTPError)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, httpErr := handler(w, r)
		if httpErr != nil {
			statusCode := httpErr.StatusCode
			if statusCode == 0 {
				statusCode = http.StatusInternalServerError
			}
			http.Error(w, httpErr.Error(), statusCode)
			return
		}
		writeResponseWithETag(w, r, data)
	}
}

// writeResponseWithETag serializes data to JSON, computes an ETag, and returns
// 304 Not Modified if the client already has the current version. Use this for
// polling endpoints where the response rarely changes between requests.
func writeResponseWithETag(w http.ResponseWriter, r *http.Request, data interface{}) {
	jsonBytes, err := json.Marshal(data)
	if err != nil {
		http.Error(w, "failed to encode response", http.StatusInternalServerError)
		return
	}

	h := fnv.New64a()
	h.Write(jsonBytes)
	etag := fmt.Sprintf(`"%x"`, h.Sum64())

	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache, must-revalidate")

	if match := r.Header.Get("If-None-Match"); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write(jsonBytes) //nolint:errcheck
}

func writeResponse(rw http.ResponseWriter, data interface{}, statusCode int) {
	rw.Header().Set("Content-Type", "application/json")

	rw.WriteHeader(statusCode)

	if data == nil {
		return
	}

	err := json.NewEncoder(rw).Encode(data)
	if err != nil {
		log.Err(err).Msg("error writing response")
		http.Error(rw, "Internal server error", http.StatusInternalServerError)
	}
}

func writeErrResponse(rw http.ResponseWriter, err error, statusCode int) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(statusCode)

	_ = json.NewEncoder(rw).Encode(&system.HTTPError{
		StatusCode: statusCode,
		Message:    err.Error(),
	})
}

// embeddingsSocketMode is the file mode of the embeddings socket. Requests on
// the socket are not authenticated, so only the API server's own user and
// group may connect; a client in another container must share that group.
const embeddingsSocketMode = 0o660

// listenEmbeddingsSocket replaces any stale socket file at socketPath and
// listens on it with embeddingsSocketMode. The socket is bound inside a
// private (0700) directory, given its final mode, and only then renamed into
// place, so it is never reachable with wider permissions.
func listenEmbeddingsSocket(socketPath string) (net.Listener, error) {
	tmpDir, err := os.MkdirTemp(filepath.Dir(socketPath), ".embeddings-sock-")
	if err != nil {
		return nil, fmt.Errorf("failed to create socket staging directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	tmpPath := filepath.Join(tmpDir, "s.sock")
	listener, err := net.Listen("unix", tmpPath)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on unix socket: %w", err)
	}
	// The listener's path changes with the rename below; a stale socket file
	// is replaced on the next start.
	listener.(*net.UnixListener).SetUnlinkOnClose(false)

	if err := os.Chmod(tmpPath, embeddingsSocketMode); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("failed to set socket permissions: %w", err)
	}
	// rename(2) atomically replaces a stale socket file at socketPath.
	if err := os.Rename(tmpPath, socketPath); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("failed to move socket into place: %w", err)
	}
	return listener, nil
}

// embeddingsSocketRouter serves the embeddings unix socket. The socket has no
// credentials, so every request runs as one fixed identity: the configured
// HELIX_EMBEDDINGS_SOCKET_USER_ID, or the built-in socket user. The identity
// is attached here, so handlers that require a caller (listModels) serve it.
func (apiServer *HelixAPIServer) embeddingsSocketRouter(ctx context.Context) (*mux.Router, error) {
	router := mux.NewRouter()

	router.Use(ErrorLoggingMiddleware)
	router.Use(stampRequestAuditRoute)

	// The socket identity: the configured user if set, else the socket user.
	user := &types.User{ID: socketUserID, Type: types.OwnerTypeSocket, TokenType: types.TokenTypeSocket}
	if apiServer.Cfg.WebServer.EmbeddingsSocketUserID != "" {
		configured, err := apiServer.Store.GetUser(ctx, &store.GetUserQuery{
			ID: apiServer.Cfg.WebServer.EmbeddingsSocketUserID,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to get user for socket: %w", err)
		}
		user = configured

		log.Info().
			Str("user_id", apiServer.Cfg.WebServer.EmbeddingsSocketUserID).
			Str("user_email", user.Email).
			Msg("setting user for embeddings socket")
	}
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(setRequestUser(r.Context(), *user)))
		})
	})

	// Register only the necessary endpoints with no auth
	router.HandleFunc("/v1/embeddings", apiServer.createEmbeddings).Methods(http.MethodPost, http.MethodOptions)

	// Add models endpoint to allow checking available models
	router.HandleFunc("/v1/models", apiServer.listModels).Methods(http.MethodGet, http.MethodOptions)

	router.HandleFunc("/v1/chat/completions", apiServer.createChatCompletion).Methods(http.MethodPost, http.MethodOptions)

	return router, nil
}

// startEmbeddingsSocketServer starts a UNIX socket server that serves just the /v1/embeddings endpoint with no auth
func (apiServer *HelixAPIServer) startEmbeddingsSocketServer(ctx context.Context) error {
	socketPath := apiServer.Cfg.WebServer.EmbeddingsSocket

	router, err := apiServer.embeddingsSocketRouter(ctx)
	if err != nil {
		return err
	}

	listener, err := listenEmbeddingsSocket(socketPath)
	if err != nil {
		return err
	}

	// Create HTTP server
	srv := &http.Server{
		Handler:      apiServer.requestAuditMiddleware.Handler(router),
		ReadTimeout:  0, // No timeout for long-running operations
		WriteTimeout: 0, // No timeout for streaming responses
	}

	log.Info().Str("socket", socketPath).Msg("starting embeddings socket server")

	// Ensure the server is shut down when the context is canceled
	go func() {
		<-ctx.Done()
		log.Info().Msg("shutting down embeddings socket server")
		if err := srv.Shutdown(context.Background()); err != nil {
			log.Error().Err(err).Msg("error shutting down embeddings socket server")
		}
		if err := listener.Close(); err != nil {
			log.Error().Err(err).Msg("error closing embeddings socket listener")
		}
	}()

	// Start the server
	if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("embeddings socket server error: %w", err)
	}

	return nil
}

// startExternalAgentRunnerWebSocketServer starts a WebSocket server for external agent runners
// Follows the exact same pattern as GPTScript runner for consistency
func (apiServer *HelixAPIServer) startExternalAgentRunnerWebSocketServer(r *mux.Router, path string) {
	r.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		// Extract authentication and runner info from query parameters (like GPTScript)
		runnerID := r.URL.Query().Get("runnerid")
		accessToken := r.URL.Query().Get("access_token")
		concurrencyStr := r.URL.Query().Get("concurrency")

		log.Info().
			Str("EXTERNAL_AGENT_DEBUG", "websocket_connection_attempt").
			Str("path", path).
			Str("remote_addr", r.RemoteAddr).
			Str("runner_id", runnerID).
			Msg("🔗 EXTERNAL_AGENT_DEBUG: External agent runner attempting WebSocket connection")

		if runnerID == "" {
			log.Error().
				Str("EXTERNAL_AGENT_DEBUG", "missing_runner_id").
				Msg("❌ EXTERNAL_AGENT_DEBUG: runnerid is required")
			http.Error(w, "runnerid is required", http.StatusBadRequest)
			return
		}
		if accessToken == "" {
			log.Error().
				Str("EXTERNAL_AGENT_DEBUG", "missing_access_token").
				Msg("❌ EXTERNAL_AGENT_DEBUG: access_token is required")
			http.Error(w, "access_token is required", http.StatusBadRequest)
			return
		}

		// Validate the runner credential: the shared runner token or this
		// runner's own per-runner token.
		runnerUser, isRunnerToken, err := runnerUserFromToken(r.Context(), apiServer.Store, apiServer.Cfg.WebServer.RunnerToken, accessToken)
		if !isRunnerToken || err != nil {
			log.Warn().
				Str("EXTERNAL_AGENT_DEBUG", "invalid_token").
				Str("runner_id", runnerID).
				Msg("❌ EXTERNAL_AGENT_DEBUG: Invalid runner token for external agent runner")
			http.Error(w, "Invalid access token", http.StatusUnauthorized)
			return
		}
		if err := apiServer.authorizeRunnerIdentity(runnerUser, runnerID); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		log.Info().
			Str("EXTERNAL_AGENT_DEBUG", "auth_success").
			Str("runner_id", runnerID).
			Msg("✅ EXTERNAL_AGENT_DEBUG: External agent runner authenticated successfully")

		wsConn, err := userWebsocketUpgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Error().
				Str("EXTERNAL_AGENT_DEBUG", "websocket_upgrade_error").
				Err(err).
				Msg("❌ EXTERNAL_AGENT_DEBUG: Error upgrading external agent runner websocket")
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer wsConn.Close()

		log.Info().
			Str("EXTERNAL_AGENT_DEBUG", "websocket_upgraded").
			Msg("🔌 EXTERNAL_AGENT_DEBUG: WebSocket connection upgraded successfully")

		// Set initial read deadline to prevent hanging connections
		const readTimeout = 60 * time.Second
		wsConn.SetReadDeadline(time.Now().Add(readTimeout))

		// Set up ping handler to track when runner sends pings to us
		wsConn.SetPingHandler(func(appData string) error {
			// log.Info().
			// 	Str("EXTERNAL_AGENT_DEBUG", "ping_received").
			// 	Str("runner_id", runnerID).
			// 	Str("app_data", appData).
			// 	Msg("🏓 EXTERNAL_AGENT_DEBUG: Received ping from external agent runner")

			// Update last ping time in connection manager
			if apiServer.externalAgentRunnerManager != nil {
				apiServer.externalAgentRunnerManager.updatePingByRunner(runnerID)
				// log.Info().
				// 	Str("EXTERNAL_AGENT_DEBUG", "ping_timestamp_updated").
				// 	Str("runner_id", runnerID).
				// 	Msg("🏓 EXTERNAL_AGENT_DEBUG: Updated last ping timestamp in connection manager")
			} else {
				log.Error().
					Str("EXTERNAL_AGENT_DEBUG", "no_connection_manager").
					Str("runner_id", runnerID).
					Msg("❌ EXTERNAL_AGENT_DEBUG: No external agent runner manager available to update ping")
			}

			// Refresh read deadline on ping to keep connection alive
			wsConn.SetReadDeadline(time.Now().Add(readTimeout))

			// Send pong response back to runner (this is what the default ping handler does)
			err := wsConn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(time.Second))
			if err != nil {
				log.Error().
					Str("EXTERNAL_AGENT_DEBUG", "pong_send_error").
					Str("runner_id", runnerID).
					Err(err).
					Msg("❌ EXTERNAL_AGENT_DEBUG: Failed to send pong response")
			} else {
				log.Info().
					Str("EXTERNAL_AGENT_DEBUG", "pong_sent").
					Str("runner_id", runnerID).
					Msg("🏓 EXTERNAL_AGENT_DEBUG: Sent pong response to external agent runner")
			}

			return nil
		})

		concurrency := 1
		if concurrencyStr != "" {
			if c, err := strconv.Atoi(concurrencyStr); err == nil {
				concurrency = c
			} else {
				log.Error().
					Str("EXTERNAL_AGENT_DEBUG", "concurrency_parse_error").
					Err(err).
					Str("concurrency_str", concurrencyStr).
					Msg("❌ EXTERNAL_AGENT_DEBUG: Error parsing concurrency")
			}
		}

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		// Mutex for thread-safe WebSocket writes (pings + NATS messages can race)
		var wsMu sync.Mutex

		// Start server-initiated ping goroutine to keep connection alive through proxies/firewalls
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					wsMu.Lock()
					err := wsConn.WriteControl(websocket.PingMessage, []byte{}, time.Now().Add(5*time.Second))
					wsMu.Unlock()
					if err != nil {
						log.Debug().
							Err(err).
							Str("runner_id", runnerID).
							Msg("Failed to send ping to external agent runner, connection may be closing")
						return
					}
				}
			}
		}()

		// Declare connectionID before defer so it's in scope
		var connectionID string

		defer func() {
			// Update runner status to offline in store
			if updateErr := apiServer.Store.UpdateAgentRunnerStatus(ctx, runnerID, "offline"); updateErr != nil {
				log.Warn().Err(updateErr).Str("runner_id", runnerID).Msg("Failed to update runner status to offline")
			}

			// Remove the connection from the runner manager
			if connectionID != "" {
				apiServer.externalAgentRunnerManager.removeConnection(runnerID, connectionID)
			}

			log.Info().
				Str("EXTERNAL_AGENT_DEBUG", "runner_disconnect").
				Str("runner_id", runnerID).
				Msg("🟠 EXTERNAL_AGENT_DEBUG: External agent runner disconnected")
		}()

		log.Info().
			Str("EXTERNAL_AGENT_DEBUG", "runner_connected").
			Str("action", "🟢 External agent runner connected").
			Str("runner_id", runnerID).
			Int("concurrency", concurrency).
			Msg("🎉 EXTERNAL_AGENT_DEBUG: Connected external agent runner websocket")

		// Track the connection in the runner manager
		connectionID = apiServer.externalAgentRunnerManager.addConnection(runnerID, concurrency)

		// Create or update agent runner in store with new RDP password
		log.Info().
			Str("EXTERNAL_AGENT_DEBUG", "creating_or_updating_runner_in_store").
			Str("runner_id", runnerID).
			Msg("💾 EXTERNAL_AGENT_DEBUG: Creating or updating agent runner in store")

		agentRunner, err := apiServer.Store.GetOrCreateAgentRunner(ctx, runnerID)
		if err != nil {
			log.Error().
				Err(err).
				Str("runner_id", runnerID).
				Msg("Failed to create or update agent runner in store")
			// Continue anyway - don't fail the connection for this
		} else {
			log.Info().
				Str("runner_id", runnerID).
				Str("status", agentRunner.Status).
				Msg("✅ Agent runner created/updated in store")

			// Update runner status to online
			err = apiServer.Store.UpdateAgentRunnerStatus(ctx, runnerID, "online")
			if err != nil {
				log.Warn().Err(err).Str("runner_id", runnerID).Msg("Failed to update runner status to online")
			}
		}

		// Subscribe to Zed agent tasks (using ZedAgentRunnerStream like GPTScript uses ScriptRunnerStream)
		log.Info().
			Str("ZED_FLOW_DEBUG", "websocket_subscribing_to_nats").
			Str("stream", pubsub.ZedAgentRunnerStream).
			Str("queue", pubsub.ZedAgentQueue).
			Str("runner_id", runnerID).
			Msg("📡 ZED_FLOW_DEBUG: [STEP 2.5] WebSocket server about to subscribe to NATS stream")

		// Track consecutive WebSocket write failures for circuit breaker pattern
		var consecutiveFailures int
		const maxConsecutiveFailures = 3

		zedAgentSub, err := apiServer.pubsub.StreamConsume(ctx, pubsub.ZedAgentRunnerStream, pubsub.ZedAgentQueue, func(msg *pubsub.Message) error {
			log.Info().
				Str("ZED_FLOW_DEBUG", "message_from_nats_stream").
				Str("runner_id", runnerID).
				Str("kind", msg.Header.Get("kind")).
				Str("reply", msg.Reply).
				Int("data_length", len(msg.Data)).
				Msg("🎯 ZED_FLOW_DEBUG: [STEP 3] Received message from NATS stream - about to forward to WebSocket")

			var messageType types.RunnerEventRequestType

			switch msg.Header.Get("kind") {
			case "zed_agent":
				messageType = types.RunnerEventRequestDesktopAgent
				log.Info().
					Str("ZED_FLOW_DEBUG", "message_type_zed_agent").
					Str("runner_id", runnerID).
					Msg("🎯 ZED_FLOW_DEBUG: Message type identified as zed_agent")
			case "stop_zed_agent":
				messageType = types.RunnerEventRequestDesktopAgent // Handle stop requests
				log.Info().
					Str("ZED_FLOW_DEBUG", "message_type_stop_zed_agent").
					Str("runner_id", runnerID).
					Msg("🎯 ZED_FLOW_DEBUG: Message type identified as stop_zed_agent")
			default:
				log.Warn().
					Str("ZED_FLOW_DEBUG", "unknown_message_type").
					Str("kind", msg.Header.Get("kind")).
					Str("runner_id", runnerID).
					Msg("⚠️ ZED_FLOW_DEBUG: Unknown message kind, defaulting to zed_agent")
				messageType = types.RunnerEventRequestDesktopAgent
			}

			envelope := &types.RunnerEventRequestEnvelope{
				RequestID: system.GenerateRequestID(),
				Reply:     msg.Reply, // Runner will need this inbox channel to send messages back to the requestor
				Type:      messageType,
				Payload:   msg.Data, // The actual payload (Zed agent request)
			}

			log.Info().
				Str("ZED_FLOW_DEBUG", "envelope_created").
				Str("runner_id", runnerID).
				Str("request_id", envelope.RequestID).
				Str("reply", envelope.Reply).
				Int("type", int(envelope.Type)).
				Int("payload_length", len(envelope.Payload)).
				Msg("📦 ZED_FLOW_DEBUG: Created envelope - about to send via WebSocket")

			wsMu.Lock()
			err := wsConn.WriteJSON(envelope)
			wsMu.Unlock()
			if err != nil {
				consecutiveFailures++
				log.Error().
					Str("ZED_FLOW_DEBUG", "websocket_write_error").
					Err(err).
					Str("runner_id", runnerID).
					Str("request_id", envelope.RequestID).
					Int("consecutive_failures", consecutiveFailures).
					Msg("❌ ZED_FLOW_DEBUG: [STEP 4 FAILED] Error writing envelope to WebSocket - NAK'ing message but continuing subscription")

				// NAK the message so it can be redelivered to another runner
				if nakErr := msg.Nak(); nakErr != nil {
					log.Error().
						Str("ZED_FLOW_DEBUG", "nats_nak_error").
						Err(nakErr).
						Str("runner_id", runnerID).
						Str("request_id", envelope.RequestID).
						Msg("❌ ZED_FLOW_DEBUG: Failed to NAK message after WebSocket write error")
				}

				// Circuit breaker: if too many consecutive failures, break the subscription
				// This allows the WebSocket to close cleanly and the runner to reconnect
				if consecutiveFailures >= maxConsecutiveFailures {
					log.Error().
						Str("ZED_FLOW_DEBUG", "circuit_breaker_triggered").
						Str("runner_id", runnerID).
						Int("consecutive_failures", consecutiveFailures).
						Int("max_failures", maxConsecutiveFailures).
						Msg("🔥 ZED_FLOW_DEBUG: Circuit breaker triggered - too many consecutive WebSocket failures, closing connection to allow reconnect")
					return fmt.Errorf("circuit breaker: %d consecutive WebSocket write failures", consecutiveFailures)
				}

				// Don't return error for isolated failures - this would break the entire NATS subscription
				// Instead, let the WebSocket connection detection handle the cleanup
				// The message will be redelivered to another healthy runner
				return nil
			}

			// Reset failure counter on successful write
			consecutiveFailures = 0

			log.Info().
				Str("ZED_FLOW_DEBUG", "websocket_write_success").
				Str("runner_id", runnerID).
				Str("request_id", envelope.RequestID).
				Msg("✅ ZED_FLOW_DEBUG: [STEP 4] Successfully sent envelope to external agent runner via WebSocket")

			if err := msg.Ack(); err != nil {
				log.Error().
					Str("ZED_FLOW_DEBUG", "nats_ack_error").
					Err(err).
					Str("runner_id", runnerID).
					Str("request_id", envelope.RequestID).
					Msg("❌ ZED_FLOW_DEBUG: Failed to acknowledge NATS message")
				return fmt.Errorf("failed to ack the message: %v", err)
			}

			log.Info().
				Str("ZED_FLOW_DEBUG", "nats_message_acked").
				Str("runner_id", runnerID).
				Str("request_id", envelope.RequestID).
				Msg("✅ ZED_FLOW_DEBUG: NATS message acknowledged successfully")

			return nil
		})
		if err != nil {
			log.Error().
				Str("ZED_FLOW_DEBUG", "nats_subscription_failed").
				Err(err).
				Str("stream", pubsub.ZedAgentRunnerStream).
				Str("queue", pubsub.ZedAgentQueue).
				Str("runner_id", runnerID).
				Msg("❌ ZED_FLOW_DEBUG: [STEP 2.5 FAILED] WebSocket server failed to subscribe to NATS - no messages will be received")
			return
		}

		log.Info().
			Str("ZED_FLOW_DEBUG", "nats_subscription_success").
			Str("runner_id", runnerID).
			Msg("✅ ZED_FLOW_DEBUG: [STEP 2.5] WebSocket server successfully subscribed to NATS - waiting for messages")
		defer func() {
			if err := zedAgentSub.Unsubscribe(); err != nil {
				log.Err(err).
					Str("ZED_FLOW_DEBUG", "nats_unsubscribe_error").
					Str("runner_id", runnerID).
					Msg("❌ ZED_FLOW_DEBUG: Error unsubscribing from NATS stream")
			}
		}()

		// Block reads in order to detect disconnects and handle responses
		log.Info().
			Str("ZED_FLOW_DEBUG", "websocket_message_loop_start").
			Str("runner_id", runnerID).
			Msg("🔄 ZED_FLOW_DEBUG: Starting WebSocket message read loop - ready to receive responses from external agent")

		for {
			messageType, messageBytes, err := wsConn.ReadMessage()
			if err != nil || messageType == websocket.CloseMessage {
				// Only log as error if it's an unexpected close
				if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
					log.Error().
						Str("EXTERNAL_AGENT_DEBUG", "runner_disconnect").
						Str("action", "🟠 External agent runner ws DISCONNECT").
						Str("runner_id", runnerID).
						Err(err).
						Msg("🟠 EXTERNAL_AGENT_DEBUG: Unexpected close error from external agent runner websocket")
				} else {
					log.Info().
						Str("EXTERNAL_AGENT_DEBUG", "runner_disconnect").
						Str("action", "🟠 External agent runner ws DISCONNECT").
						Str("runner_id", runnerID).
						Err(err).
						Msg("🟠 EXTERNAL_AGENT_DEBUG: Disconnected external agent runner websocket")
				}
				return
			}

			// Refresh read deadline on any message to keep connection alive
			wsConn.SetReadDeadline(time.Now().Add(readTimeout))

			// Log all incoming WebSocket messages with their types
			log.Info().
				Str("EXTERNAL_AGENT_DEBUG", "websocket_message_received").
				Str("runner_id", runnerID).
				Int("message_type", int(messageType)).
				Str("message_type_name", getWebSocketMessageTypeName(messageType)).
				Int("message_length", len(messageBytes)).
				Msg("📨 EXTERNAL_AGENT_DEBUG: WebSocket message received from external agent runner")

			// Note: Ping messages are now handled automatically by the WebSocket library
			// and our SetPongHandler above will track the ping timestamps

			// Handle pong messages (if any - though these should be handled by SetPongHandler)
			if messageType == websocket.PongMessage {
				log.Debug().
					Str("EXTERNAL_AGENT_DEBUG", "pong_received_in_readloop").
					Str("runner_id", runnerID).
					Msg("🏓 EXTERNAL_AGENT_DEBUG: Received pong in read message loop (unexpected)")
				continue
			}

			// Only process text messages as JSON
			if messageType != websocket.TextMessage {
				log.Debug().
					Str("EXTERNAL_AGENT_DEBUG", "non_text_message").
					Str("runner_id", runnerID).
					Int("message_type", int(messageType)).
					Msg("🔄 EXTERNAL_AGENT_DEBUG: Received non-text message, skipping")
				continue
			}

			log.Debug().
				Str("EXTERNAL_AGENT_DEBUG", "runner_response").
				Str("runner_id", runnerID).
				Int("message_type", int(messageType)).
				Int("message_length", len(messageBytes)).
				Str("message_preview", func() string {
					if len(messageBytes) > 200 {
						return string(messageBytes[:200]) + "..."
					}
					return string(messageBytes)
				}()).
				Msg("📨 EXTERNAL_AGENT_DEBUG: External agent runner websocket response")

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			var resp types.RunnerEventResponseEnvelope
			err = json.Unmarshal(messageBytes, &resp)
			if err != nil {
				log.Error().
					Str("EXTERNAL_AGENT_DEBUG", "response_unmarshal_error").
					Err(err).
					Str("runner_id", runnerID).
					Str("raw_message", string(messageBytes)).
					Msg("❌ EXTERNAL_AGENT_DEBUG: Error unmarshalling websocket event")
				continue
			}

			log.Debug().
				Str("EXTERNAL_AGENT_DEBUG", "response_parsed").
				Str("runner_id", runnerID).
				Str("request_id", resp.RequestID).
				Str("reply", resp.Reply).
				Msg("📋 EXTERNAL_AGENT_DEBUG: Parsed runner response envelope")

			err = apiServer.pubsub.Publish(ctx, resp.Reply, resp.Payload)
			if err != nil {
				log.Error().
					Str("EXTERNAL_AGENT_DEBUG", "publish_response_error").
					Err(err).
					Str("runner_id", runnerID).
					Str("reply", resp.Reply).
					Msg("❌ EXTERNAL_AGENT_DEBUG: Error publishing external agent response")
			} else {
				log.Debug().
					Str("EXTERNAL_AGENT_DEBUG", "response_published").
					Str("runner_id", runnerID).
					Str("reply", resp.Reply).
					Msg("✅ EXTERNAL_AGENT_DEBUG: External agent response published successfully")
			}
		}
	})
}

// Helper function to get WebSocket message type names for logging
func getWebSocketMessageTypeName(messageType int) string {
	switch messageType {
	case websocket.TextMessage:
		return "TextMessage"
	case websocket.BinaryMessage:
		return "BinaryMessage"
	case websocket.CloseMessage:
		return "CloseMessage"
	case websocket.PingMessage:
		return "PingMessage"
	case websocket.PongMessage:
		return "PongMessage"
	default:
		return fmt.Sprintf("Unknown(%d)", messageType)
	}
}

// handleRevDial handles reverse dial connections from external agent runners
// ensureSandboxRegistered auto-registers a sandbox instance if it doesn't exist
// This allows sandbox containers to self-register on first connection
func (apiServer *HelixAPIServer) ensureSandboxRegistered(ctx context.Context, sandboxID string, remoteAddr string, placementDisabled *bool) error {
	// Check if already registered
	instances, err := apiServer.Store.ListSandboxInstances(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to check existing sandboxes for auto-registration")
		return err
	}

	for _, instance := range instances {
		if instance.ID != sandboxID {
			continue
		}
		if placementDisabled != nil {
			if err := apiServer.Store.SetSandboxPlacementDisabledByRunner(ctx, sandboxID, *placementDisabled); err != nil {
				return fmt.Errorf("set runner placement config: %w", err)
			}
		}

		// Manager-provisioned host registering for the FIRST time
		// (ComputeState=provisioning), OR a Manager-provisioned host
		// that the Manager marked failed but is now phoning home (e.g.
		// the upstream task recovered after a transient HealthCheck
		// failure). Both cases get the same forward-transition
		// treatment: populate the network identity columns, flip
		// Status to online, and move ComputeState to ready.
		//
		// Critically we do this via THREE targeted column updates
		// instead of a full-row gorm.Save. Save would overwrite
		// every column with the value `instance` had when we loaded
		// it from ListSandboxInstances above - any column written by
		// the heartbeat goroutine between our load and our Save
		// (gpus, service_health, profile_status, profile_progress,
		// helix_version, desktop_versions) would be stamped back to
		// stale. The race window is small but real because the
		// heartbeat goroutine often runs before the WS upgrade
		// handler returns.
		//
		// Treating `failed` as a forward-transition recovery path
		// closes a real recovery gap: a row that the Manager rolled
		// forward to ComputeState=failed (due to a transient
		// HealthCheck issue) would, on the host eventually phoning
		// home, fall through to ResetSandboxOnReconnect - Status
		// would flip to online but ComputeState stayed `failed`
		// forever. `isAvailable()` returns false for `failed`, so
		// the Manager would pre-warm a replacement even though this
		// host was now serving.
		switch compute.State(instance.ComputeState) {
		case compute.StateProvisioning, compute.StateFailed:
			now := time.Now()
			hostname := fmt.Sprintf("sandbox-%s", sandboxID)
			if err := apiServer.Store.UpdateSandboxInstanceComputeState(ctx, sandboxID, string(compute.StateReady)); err != nil {
				log.Error().
					Err(err).
					Str("sandbox_id", sandboxID).
					Str("provider", instance.Provider).
					Str("from_compute_state", instance.ComputeState).
					Msg("Failed to bridge Manager-provisioned host registration (compute_state update)")
				return err
			}
			if err := apiServer.Store.UpdateSandboxInstanceStatus(ctx, sandboxID, "online"); err != nil {
				log.Error().
					Err(err).
					Str("sandbox_id", sandboxID).
					Msg("Failed to bridge Manager-provisioned host registration (status update)")
				return err
			}
			if err := apiServer.Store.UpdateSandboxInstanceNetwork(ctx, sandboxID, remoteAddr, hostname, now); err != nil {
				log.Error().
					Err(err).
					Str("sandbox_id", sandboxID).
					Msg("Failed to bridge Manager-provisioned host registration (network update)")
				return err
			}
			log.Info().
				Str("sandbox_id", sandboxID).
				Str("provider", instance.Provider).
				Str("provider_id", instance.ProviderID).
				Str("ip_address", remoteAddr).
				Str("from_compute_state", instance.ComputeState).
				Msg("Manager-provisioned host registered; transitioned compute_state -> ready")
			return nil
		}

		// Reconnect of an already-registered host (either a legacy
		// self-registered host coming back after a crash, or a
		// Manager-provisioned host that has been online before and
		// is now reconnecting). Reset stale counters and flip Status
		// back to online via the existing reaper-safe path.
		err := apiServer.Store.ResetSandboxOnReconnect(ctx, sandboxID)
		if err != nil {
			log.Error().
				Err(err).
				Str("sandbox_id", sandboxID).
				Msg("Failed to reset sandbox on reconnect")
		} else {
			log.Info().
				Str("sandbox_id", sandboxID).
				Int("previous_container_count", instance.ActiveSandboxes).
				Msg("Reset sandbox on reconnect (flipped status to online; container count is preserved and will be resynced from hydra by DiscoverContainersFromSandbox)")
		}
		// Placement config is already persisted above. Keep the tunnel available
		// for inference; the next heartbeat repairs status and last_seen.
		return nil
	}

	// Not registered - auto-register it.
	//
	// MaxSandboxes comes from HELIX_SANDBOX_MAX_DEV_CONTAINERS (default -1,
	// unlimited).
	// This is the per-Runner ceiling on isolated dev containers that hydra
	// will spawn inside this helix-sandbox host. Operators tuning for
	// smaller hosts or wanting the autoscaler to trigger sooner can set a
	// positive value without redeploying the runner image.
	instance := &types.SandboxInstance{
		ID:           sandboxID,
		Hostname:     fmt.Sprintf("sandbox-%s", sandboxID),
		IPAddress:    remoteAddr,
		MaxSandboxes: apiServer.Cfg.SandboxMaxDevContainers,
		Status:       "online",
	}
	if placementDisabled != nil {
		instance.SandboxPlacementDisabledByRunner = *placementDisabled
	}

	err = apiServer.Store.RegisterSandboxInstance(ctx, instance)
	if err != nil {
		log.Error().
			Err(err).
			Str("sandbox_id", sandboxID).
			Msg("Failed to auto-register sandbox")
		return err
	}

	log.Info().
		Str("sandbox_id", sandboxID).
		Str("hostname", instance.Hostname).
		Str("ip_address", instance.IPAddress).
		Int("max_sandboxes", instance.MaxSandboxes).
		Msg("Auto-registered sandbox on first RevDial connection")
	return nil
}

func (apiServer *HelixAPIServer) handleRevDial() http.Handler {
	// Create the WebSocket handler for data connections using revdial.ConnHandler
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return true // Allow all origins for now
		},
		// Disable strict header validation for compatibility
		EnableCompression: false,
	}

	revDialConnHandler := revdial.ConnHandler(upgrader)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check if this is a DATA connection (WebSocket with revdial.dialer parameter)
		// Control connections are WebSocket too, but without the dialer parameter
		dialerParam := r.URL.Query().Get("revdial.dialer")
		if websocket.IsWebSocketUpgrade(r) && dialerParam != "" {
			// This is a data connection - use the revdial ConnHandler
			revDialConnHandler.ServeHTTP(w, r)
			return
		}

		// This is a CONTROL connection (WebSocket without dialer parameter, or non-WebSocket)
		log.Info().
			Bool("is_websocket", websocket.IsWebSocketUpgrade(r)).
			Str("upgrade_header", r.Header.Get("Upgrade")).
			Str("connection_header", r.Header.Get("Connection")).
			Str("remote_addr", r.RemoteAddr).
			Msg("Handling revdial CONTROL connection")

		// Control connections are WebSockets (revdial.Client). The old
		// hijacked-HTTP form had no client left and is refused.
		if !websocket.IsWebSocketUpgrade(r) {
			http.Error(w, "RevDial control connections must be WebSocket upgrades", http.StatusBadRequest)
			return
		}

		// Get authenticated user from middleware (accepts both runner and user tokens)
		user := getRequestUser(r)
		if user == nil {
			log.Error().Msg("Unauthorized reverse dial request - authentication required")
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}

		// Extract runner ID from query parameter
		runnerID := r.URL.Query().Get("runnerid")
		if runnerID == "" {
			log.Error().Msg("Missing runnerid in reverse dial request")
			http.Error(w, "runnerid is required", http.StatusBadRequest)
			return
		}

		// Runner tokens only register host tunnels ("hydra-" / "sandbox-").
		// Desktop tunnels belong to one session and are registered with that
		// session's own key (checked below).
		if user.TokenType == types.TokenTypeRunner && !runnerTokenMayRegisterRevDial(runnerID) {
			log.Warn().
				Str("runner_id", runnerID).
				Str("remote_addr", r.RemoteAddr).
				Msg("Refused RevDial registration: runner token may only register host tunnels")
			http.Error(w, "runner token may only register hydra- or sandbox- tunnels", http.StatusForbidden)
			return
		}
		// A per-runner token registers only its own host's tunnels; the
		// shared token is refused by default (RUNNER_REQUIRE_PER_HOST_TOKENS).
		if err := apiServer.authorizeRunnerIdentity(user, runnerID); err != nil {
			runnerRefusalLog().Warn().
				Err(err).
				Str("runner_id", runnerID).
				Str("remote_addr", r.RemoteAddr).
				Msg("Refused RevDial registration")
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}

		// If using a user token (not runner token), validate session ownership
		if user.TokenType != types.TokenTypeRunner {
			// Extract session ID from runner ID (format: desktop-{session_id})
			// Note: "desktop-" prefix is for per-session containers, "sandbox-" is for the outer sandbox
			sessionID := strings.TrimPrefix(runnerID, "desktop-")
			if sessionID == runnerID {
				log.Error().
					Str("runner_id", runnerID).
					Msg("Invalid runner ID format - must be desktop-{session_id}")
				http.Error(w, "invalid runner ID format", http.StatusBadRequest)
				return
			}

			// Ownership of the session is not enough on its own: a key
			// minted for one session's sandbox must not register another of
			// the owner's desktops, and keys handed to other people (app
			// keys) register none.
			if err := revDialKeyMayRegisterDesktop(user, sessionID); err != nil {
				log.Warn().
					Err(err).
					Str("runner_id", runnerID).
					Str("remote_addr", r.RemoteAddr).
					Msg("Refused RevDial registration")
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}

			// Verify the session belongs to this user. The same `desktop-`
			// runnerID prefix is reused by the user-facing Sandboxes API
			// (where the "session id" is actually a sandbox id), so fall
			// through and check the sandboxes table when the sessions table
			// has nothing.
			session, err := apiServer.Store.GetSession(r.Context(), sessionID)
			if err == nil && session.Owner == user.ID {
				// session-owned, OK
			} else if strings.HasPrefix(sessionID, "sbx_") {
				sb, sbErr := apiServer.Store.GetSandbox(r.Context(), sessionID)
				if sbErr != nil || sb.Owner != user.ID {
					log.Error().
						Err(sbErr).
						Str("user_id", user.ID).
						Str("sandbox_id", sessionID).
						Msg("Unauthorized: sandbox not found or not owned by user")
					http.Error(w, "unauthorized: session not owned by user", http.StatusForbidden)
					return
				}
			} else {
				log.Error().
					Err(err).
					Str("user_id", user.ID).
					Str("session_id", sessionID).
					Msg("Unauthorized: session not found or not owned by user")
				http.Error(w, "unauthorized: session not owned by user", http.StatusForbidden)
				return
			}

			log.Trace().
				Str("user_id", user.ID).
				Str("session_id", sessionID).
				Msg("User token validated for RevDial connection")
		}

		log.Trace().
			Str("remote_addr", r.RemoteAddr).
			Str("runner_id", runnerID).
			Str("token_type", string(user.TokenType)).
			Msg("Authenticated RevDial connection (runner or user token)")

		// Auto-register sandbox instances if this is a sandbox-* or hydra-* runner ID
		var sandboxID string
		switch {
		case strings.HasPrefix(runnerID, "hydra-"):
			sandboxID = strings.TrimPrefix(runnerID, "hydra-")
		case strings.HasPrefix(runnerID, "sandbox-"):
			sandboxID = strings.TrimPrefix(runnerID, "sandbox-")
		}
		if sandboxID != "" {
			var placementDisabled *bool
			if raw := r.Header.Get(revdial.SandboxPlacementDisabledHeader); raw != "" {
				value, err := strconv.ParseBool(raw)
				if err != nil {
					http.Error(w, "invalid runner placement config", http.StatusBadRequest)
					return
				}
				placementDisabled = &value
			}
			if err := apiServer.ensureSandboxRegistered(r.Context(), sandboxID, r.RemoteAddr, placementDisabled); err != nil {
				log.Error().Err(err).Str("sandbox_id", sandboxID).Msg("Failed to register sandbox from RevDial")
				http.Error(w, "failed to register sandbox", http.StatusInternalServerError)
				return
			}
		}

		log.Trace().Str("runner_id", runnerID).Msg("Establishing reverse dial connection")

		log.Trace().Msg("Upgrading WebSocket for RevDial control connection")
		wsConn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Error().Err(err).Str("runner_id", runnerID).Msg("Failed to upgrade WebSocket")
			return
		}

		// Start server-initiated ping goroutine to keep connection alive through proxies/firewalls
		// This runs until the WebSocket is closed (WriteControl fails)
		go func(ws *websocket.Conn, rID string) {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				<-ticker.C
				if err := ws.WriteControl(websocket.PingMessage, []byte{}, time.Now().Add(5*time.Second)); err != nil {
					log.Debug().
						Err(err).
						Str("runner_id", rID).
						Msg("RevDial WebSocket ping failed, connection closing")
					return
				}
			}
		}(wsConn, runnerID)

		conn := wsconnadapter.New(wsConn)
		log.Trace().Str("runner_id", runnerID).Msg("WebSocket control connection established")

		// Register the reverse dial connection in connman. The last
		// registration wins so a host reconnecting with its own per-runner
		// token always reclaims its id. Every displacement is logged with
		// both addresses for diagnostics and audit visibility.
		origin := revDialOrigin(r)
		if displaced := apiServer.connman.Set(runnerID, conn, origin); displaced != nil {
			log.Warn().
				Str("runner_id", runnerID).
				Str("token_type", string(user.TokenType)).
				Str("new_remote_addr", origin).
				Str("displaced_remote_addr", displaced.Origin).
				Msg("RevDial registration displaced an existing tunnel")
		}
		apiServer.trackRunnerTokenTunnel(runnerID, conn, user)
		log.Trace().Str("runner_id", runnerID).Msg("Registered reverse dial connection in connman")

		// If this is a Hydra connection (hydra-{sandbox_id}), discover running containers.
		// This reconciles container state when the API restarts but containers
		// are still running on the sandbox.
		if strings.HasPrefix(runnerID, "hydra-") && apiServer.externalAgentExecutor != nil {
			sandboxID := strings.TrimPrefix(runnerID, "hydra-")
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := apiServer.externalAgentExecutor.DiscoverContainersFromSandbox(ctx, sandboxID); err != nil {
					log.Debug().Err(err).Str("sandbox_id", sandboxID).Msg("Container discovery failed on revdial connect")
				}
				// Resume golden builds from persisted state now that this
				// sandbox's Hydra is reachable (API or Hydra restart).
				apiServer.goldenBuildService.ReconcileSandbox(context.Background(), sandboxID)
			}()
		}

		// The connection is now managed by connman
		// It will be used when external_agent_handlers.go calls connman.Dial(runnerID)
	})
}

// getUserDefaultExternalAgentApp gets the user's default app for external agents (zed_external)
// Returns the first app with zed_external agent type, or the first app if none found
func (apiServer *HelixAPIServer) getUserDefaultExternalAgentApp(ctx context.Context, userID string) (*types.App, error) {
	apps, err := apiServer.Store.ListApps(ctx, &store.ListAppsQuery{
		Owner:     userID,
		OwnerType: types.OwnerTypeUser,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list user apps: %w", err)
	}

	if len(apps) == 0 {
		return nil, fmt.Errorf("user has no apps configured")
	}

	// Find the first app with zed_external default agent type
	for _, app := range apps {
		if app.Config.Helix.DefaultAgentType == "zed_external" {
			return app, nil
		}
	}

	// Fall back to first app if no zed_external app found
	return apps[0], nil
}
