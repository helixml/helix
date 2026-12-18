package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/revdial"
	"github.com/helixml/helix/api/pkg/types"
)

var (
	socketPath  string
	socketDir   string
	dataDir     string
	logLevel    string
	apiURL      string
	runnerToken string
	sandboxID   string
)

func main() {
	rootCmd := &cobra.Command{
		Use:   "hydra",
		Short: "Hydra multi-Docker daemon",
		Long: `Hydra is a daemon that manages multiple isolated Docker daemon instances.
Each external agent desktop gets its own dedicated dockerd for container isolation.

Docker data persists across lobby restarts and sandbox container restarts.
Running containers are NOT preserved across restarts - only images, volumes, and build cache.`,
		Run: run,
	}

	rootCmd.Flags().StringVar(&socketPath, "socket", hydra.DefaultSocketPath, "Path to Hydra Unix socket")
	rootCmd.Flags().StringVar(&socketDir, "socket-dir", hydra.DefaultSocketDir, "Directory for per-scope Docker sockets")
	rootCmd.Flags().StringVar(&dataDir, "data-dir", hydra.DefaultDataDir, "Directory for persistent Docker data")
	rootCmd.Flags().StringVar(&logLevel, "log-level", "info", "Log level (debug, info, warn, error)")

	// RevDial configuration (can also be set via environment variables)
	rootCmd.Flags().StringVar(&apiURL, "api-url", "", "Helix API URL for RevDial (env: HELIX_API_URL)")
	rootCmd.Flags().StringVar(&runnerToken, "token", "", "Runner authentication token (env: RUNNER_TOKEN)")
	rootCmd.Flags().StringVar(&sandboxID, "sandbox-id", "", "Sandbox instance ID (env: SANDBOX_INSTANCE_ID)")

	if err := rootCmd.Execute(); err != nil {
		log.Fatal().Err(err).Msg("Failed to execute command")
	}
}

func run(cmd *cobra.Command, args []string) {
	// Configure logging
	level, err := zerolog.ParseLevel(logLevel)
	if err != nil {
		level = zerolog.InfoLevel
	}
	zerolog.SetGlobalLevel(level)

	// Create the shared log buffer first so we can tee zerolog into it
	// alongside stderr. The admin /logs WS endpoint reads from this buffer,
	// so capturing hydra's own diagnostics (not just inner-container output)
	// makes start-up failures and runtime warnings visible to admins.
	logBuffer := hydra.NewLogBuffer(0)
	logOutput := io.MultiWriter(
		zerolog.ConsoleWriter{Out: os.Stderr},
		zerolog.ConsoleWriter{Out: logBuffer.Writer(), NoColor: true},
	)
	log.Logger = log.Output(logOutput)

	log.Info().Msg("========================================")
	log.Info().Msg("  Hydra daemon starting")
	log.Info().
		Str("socket", socketPath).
		Str("socket_dir", socketDir).
		Str("data_dir", dataDir).
		Str("log_level", logLevel).
		Bool("privileged_mode", os.Getenv("HYDRA_PRIVILEGED_MODE_ENABLED") == "true").
		Msg("========================================")

	placementDisabled, validPlacementSetting := types.ParseSandboxPlacementDisabled(os.Getenv("SANDBOX_PLACEMENT_DISABLED"))
	if !validPlacementSetting {
		log.Warn().Str("SANDBOX_PLACEMENT_DISABLED", os.Getenv("SANDBOX_PLACEMENT_DISABLED")).
			Msg("Invalid SANDBOX_PLACEMENT_DISABLED (must be true or false); treating as true so no sandboxes are placed on this runner")
	}

	// Create manager and server. The server takes ownership of the log
	// buffer and exposes it via the /api/v1/logs WS endpoint.
	manager := hydra.NewManager(socketDir, dataDir)
	server := hydra.NewServerWithLogBuffer(manager, socketPath, logBuffer)

	// Create context that cancels on SIGINT/SIGTERM
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Handle shutdown signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigChan
		log.Info().Str("signal", sig.String()).Msg("Received shutdown signal")
		cancel()
	}()

	// Tail per-service log files written by the cont-init.d wrappers
	// (compose-manager, inference-proxy, sandbox-heartbeat, dockerd)
	// into the same LogBuffer hydra's zerolog uses. Each tailed line
	// gets a "[<svc>] " prefix derived from the filename, so the admin
	// Runner Logs view shows everything in the sandbox container with
	// no new endpoint or operator config. Done via tee-to-file from
	// the wrappers rather than a hydra-served Unix socket because
	// (a) it's a zero-IPC change, (b) the existing wrappers already
	// pipe through sed, so adding `tee -a` is one line each, and
	// (c) file-based decoupling means a hydra restart doesn't lose
	// in-flight log lines from the other services.
	hydra.StartServiceLogTailers(ctx, logBuffer, "/var/log/helix-services")

	// Resolve the shared control-plane endpoint before accepting lifecycle
	// requests. Hydra owns the fixed session-facing listener and its RevDial
	// client, but keeps their HTTP surfaces separate.
	revDialAPIURL := apiURL
	if revDialAPIURL == "" {
		revDialAPIURL = os.Getenv("HELIX_API_URL")
	}
	if revDialAPIURL != "" {
		// Do NOT log.Fatal on a bad upstream URL: that crash-loops the whole
		// sandbox host at boot over a misconfigured env var. Log loudly and keep
		// hydra's lifecycle API up so the host stays diagnosable; sessions that
		// need the API path will surface the misconfig, not the whole runner.
		if err := server.StartSandboxAPIProxyWithRetry(ctx, "", revDialAPIURL, 2*time.Second); err != nil {
			log.Error().Err(err).Str("upstream", revDialAPIURL).
				Msg("Sandbox API proxy not started (bad HELIX_API_URL); session API path unavailable")
		}
		// The control plane's SSH proxy (asset and sandbox SSH for agents) sits
		// beside the API; mirror it on the bridge so sandboxed agents can reach
		// it as helix-api.internal:2224.
		if sshUpstream, err := hydra.SandboxSSHProxyUpstream(revDialAPIURL); err != nil {
			log.Error().Err(err).Str("upstream", revDialAPIURL).Msg("Sandbox SSH proxy not started (bad HELIX_API_URL)")
		} else if err := server.StartSandboxSSHProxyWithRetry(ctx, "", sshUpstream, 2*time.Second); err != nil {
			log.Error().Err(err).Str("upstream", sshUpstream).Msg("Sandbox SSH proxy not started")
		}
	} else {
		log.Error().Msg("HELIX_API_URL is empty; sandbox API proxy not started, sessions cannot reach the Helix API")
	}

	// Managed-browser egress listener. It starts even with no routes
	// configured, so a routed session sees a clear proxy error instead of a
	// direct fallback.
	if browserEgressCfg, err := hydra.BrowserEgressConfigFromEnv(); err != nil {
		log.Error().Err(err).Msg("Browser egress routes misconfigured; routed browser sessions will fail")
		server.StartBrowserEgressProxyWithRetry(ctx, hydra.BrowserEgressConfig{}, 2*time.Second)
	} else {
		server.StartBrowserEgressProxyWithRetry(ctx, browserEgressCfg, 2*time.Second)
		if err := hydra.StartBrowserEgressProbe(ctx, browserEgressCfg); err != nil {
			log.Error().Err(err).Msg("Browser egress probe not started; monitoring will report it missing")
		}
	}

	// Start server
	if err := server.Start(ctx); err != nil {
		log.Fatal().Err(err).Msg("Failed to start Hydra server")
	}

	// Start RevDial client if configured
	// Environment variables take precedence over flags
	revDialToken := runnerToken
	if revDialToken == "" {
		revDialToken = os.Getenv("RUNNER_TOKEN")
	}
	revDialSandboxID := sandboxID
	if revDialSandboxID == "" {
		revDialSandboxID = os.Getenv("SANDBOX_INSTANCE_ID")
	}
	if revDialSandboxID == "" {
		revDialSandboxID = "local"
	}
	var revDialClient *revdial.Client
	if revDialAPIURL != "" && revDialToken != "" {
		revDialClient = revdial.NewClient(&revdial.ClientConfig{
			ServerURL:                revDialAPIURL,
			RunnerID:                 "hydra-" + revDialSandboxID,
			RunnerToken:              revDialToken,
			LocalAddr:                "unix://" + socketPath,
			ReconnectDelay:           5 * time.Second,
			InsecureSkipVerify:       true, // TODO: make configurable
			SandboxPlacementDisabled: &placementDisabled,
		})
		revDialClient.Start(ctx)
		log.Info().
			Str("runner_id", "hydra-"+revDialSandboxID).
			Msg("RevDial client started")
	} else {
		log.Info().Msg("RevDial not configured (no HELIX_API_URL or RUNNER_TOKEN)")
	}

	// Wait for context cancellation
	<-ctx.Done()

	// Graceful shutdown
	log.Info().Msg("Shutting down Hydra...")

	// Stop RevDial client
	if revDialClient != nil {
		revDialClient.Stop()
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer shutdownCancel()

	if err := server.Stop(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("Error during shutdown")
	}

	log.Info().Msg("Hydra daemon stopped")
}
