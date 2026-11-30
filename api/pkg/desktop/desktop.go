// Package desktop provides desktop integration for Helix sandboxes.
// It manages GNOME RemoteDesktop/ScreenCast D-Bus sessions for video streaming
// and input injection, and provides HTTP APIs for screenshots, clipboard, etc.
package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// Config holds server configuration.
type Config struct {
	HTTPPort      string // HTTP server port (default: 9876)
	XDGRuntimeDir string // XDG_RUNTIME_DIR for sockets
	SessionID     string // HELIX_SESSION_ID for session identification
	WorkspaceOnly bool   // Serve workspace APIs without compositor/video initialization
}

// Server is the main desktop integration server.
// It manages D-Bus sessions for video/input and serves HTTP APIs.
type Server struct {
	// D-Bus session state (for video streaming + input)
	conn          *dbus.Conn
	rdSessionPath dbus.ObjectPath
	scSessionPath dbus.ObjectPath
	scStreamPath  dbus.ObjectPath
	nodeID        uint32
	pipeWireFd    int // PipeWire FD from OpenPipeWireRemote portal call

	// Screenshot-dedicated ScreenCast session (separate from video streaming)
	// This avoids buffer renegotiation conflicts when capturing screenshots
	// This session has cursor-mode=1 (Embedded) for MCP/agent screenshots
	ssScSessionPath dbus.ObjectPath
	ssScStreamPath  dbus.ObjectPath
	ssNodeID        uint32

	// No-cursor screenshot session for video polling mode
	// This session has cursor-mode=0 (Hidden) so cursors don't appear in video polling screenshots
	ssNoCursorScSessionPath dbus.ObjectPath
	ssNoCursorScStreamPath  dbus.ObjectPath
	ssNoCursorNodeID        uint32

	// Standalone video streaming ScreenCast session (NOT linked to RemoteDesktop)
	// CRITICAL: Linked sessions don't offer DmaBuf modifiers in GNOME headless mode!
	// This standalone session offers DmaBuf with NVIDIA tiled modifiers for zero-copy GPU capture.
	// Input still uses the linked session's stream path for NotifyPointerMotionAbsolute.
	videoScSessionPath dbus.ObjectPath
	videoScStreamPath  dbus.ObjectPath
	videoNodeID        uint32

	// Cursor-only ScreenCast session for cursor monitoring
	// This is a dedicated session that only the cursor client consumes.
	// GNOME doesn't allow multiple PipeWire consumers on the same node, so we need
	// a separate session to monitor cursor without conflicting with the video stream.
	// This session has cursor-mode=2 (Metadata) for client-side cursor rendering.
	cursorScSessionPath dbus.ObjectPath
	cursorScStreamPath  dbus.ObjectPath
	cursorNodeID        uint32
	cursorPipeWireFd    int // Separate PipeWire FD for cursor client (each PW connection needs its own FD)

	// Portal session state (for Sway/wlroots via xdg-desktop-portal-wlr)
	portalSessionHandle   string // ScreenCast session handle
	portalRDSessionHandle string // RemoteDesktop session handle (optional)
	compositorType        string // "gnome", "sway", or "unknown"

	// Wayland-native input for Sway (uses zwlr_virtual_pointer_v1 and zwp_virtual_keyboard_v1)
	waylandInput *WaylandInput

	// Keyboard state shared by every viewer's input connection
	keyboard sharedKeyboard

	// Input socket
	inputListener   net.Listener
	inputSocketPath string

	// GNOME clipboard: the MIME types the current selection owner advertises,
	// tracked from SelectionOwnerChanged. Mutter never announces an owner that
	// already existed when the clipboard was enabled, so this is nil until the
	// first copy after the session starts.
	clipboardMu           sync.Mutex
	clipboardOffer        []string
	clipboardSessionOwned bool // the bridge itself set the selection (paste into the desktop)
	clipboardSignalsOnce  sync.Once

	// Configuration
	config Config

	// Lifecycle
	running atomic.Bool
	wg      sync.WaitGroup
	logger  *slog.Logger

	// Stats
	moveCount      int
	scrollLogCount int
	inputCallCount uint64 // For D-Bus latency sampling

	// Screen dimensions for mouse coordinate scaling
	// Initialized from GAMESCOPE_WIDTH/HEIGHT env vars (default: 1920x1080)
	screenWidth  int
	screenHeight int

	// Monitor connector name for ScreenCast RecordMonitor calls.
	// "Meta-0" in headless mode, real connector (e.g., "Virtual-2") in DRM scanout mode.
	monitorName string

	// Display scale factor for Sway (from HELIX_ZOOM_LEVEL, default: 1.0)
	// With scale 2.0, physical 3840x2160 becomes logical 1920x1080
	// GNOME handles scaling internally so this is only used for Sway
	displayScale float64

	// Screenshot serialization - GNOME D-Bus Screenshot API only allows
	// one operation at a time per sender. Concurrent calls return
	// "There is an ongoing operation for this sender" error.
	screenshotMu sync.Mutex

	// Cursor state for screenshot compositing
	// In GNOME with Helix-Invisible cursor theme, we need to composite
	// the cursor onto screenshots since the actual cursor is transparent.
	cursorMu   sync.RWMutex
	cursorX    int32  // Last known cursor X position
	cursorY    int32  // Last known cursor Y position
	cursorName string // CSS cursor name (e.g., "default", "pointer", "text")

	mouseClickMu sync.Mutex

	// macOS keyboard remapping state

	// Optional MCP handler mounted at /mcp on the desktop HTTP server.
	// This allows the API gateway to reach the MCP server through the existing
	// RevDial tunnel (which targets port 9876, this server's port).
	mcpHandler http.Handler

	// Synthetic 60Hz scheduler-jitter canary; its stats are surfaced in the
	// Stats for Nerds panel via the Pong message so users can see whether
	// this container's frame producers are being preempted by co-tenant work.
	canary *SchedulerCanary
}

// SetMCPHandler mounts an MCP handler at /mcp on the desktop HTTP server.
// This makes the MCP server reachable through the RevDial tunnel without
// needing a separate port or tunnel.
func (s *Server) SetMCPHandler(handler http.Handler) {
	s.mcpHandler = handler
}

// NewServer creates a new desktop server with the given config.
func NewServer(cfg Config, logger *slog.Logger) *Server {
	if cfg.HTTPPort == "" {
		cfg.HTTPPort = "9876"
	}
	if cfg.XDGRuntimeDir == "" {
		cfg.XDGRuntimeDir = "/run/user/1000"
	}

	// Read screen dimensions from environment (set by Dockerfile)
	// These should match the video resolution being captured/streamed
	screenWidth := 1920
	screenHeight := 1080
	if w := os.Getenv("GAMESCOPE_WIDTH"); w != "" {
		if parsed, err := strconv.Atoi(w); err == nil && parsed > 0 {
			screenWidth = parsed
		}
	}
	if h := os.Getenv("GAMESCOPE_HEIGHT"); h != "" {
		if parsed, err := strconv.Atoi(h); err == nil && parsed > 0 {
			screenHeight = parsed
		}
	}

	// Read display scale from HELIX_ZOOM_LEVEL (percentage, default 100)
	// Used for Sway to convert physical coords to logical coords
	displayScale := 1.0
	if z := os.Getenv("HELIX_ZOOM_LEVEL"); z != "" {
		if parsed, err := strconv.Atoi(z); err == nil && parsed > 0 {
			displayScale = float64(parsed) / 100.0
		}
	}

	logger.Info("screen dimensions for mouse scaling",
		"width", screenWidth,
		"height", screenHeight,
		"display_scale", displayScale)

	return &Server{
		config:          cfg,
		inputSocketPath: cfg.XDGRuntimeDir + "/helix-input.sock",
		logger:          logger,
		screenWidth:     screenWidth,
		screenHeight:    screenHeight,
		displayScale:    displayScale,
		cursorName:      "default", // Start with default arrow cursor
		canary:          NewSchedulerCanary(),
	}
}

// SchedulerCanary returns the in-process scheduler-jitter canary, started
// alongside the desktop server's HTTP listener. Nil-safe callers should check
// before use — older code paths that don't construct a Server still work.
func (s *Server) SchedulerCanary() *SchedulerCanary {
	return s.canary
}

// UpdateCursorState updates the cursor position and shape for screenshot compositing.
// Called by the cursor socket listener when cursor state changes.
func (s *Server) UpdateCursorState(x, y int32, cursorName string) {
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	s.cursorX = x
	s.cursorY = y
	if cursorName != "" {
		s.cursorName = cursorName
	}
}

// UpdateCursorPosition updates just the cursor position (called from input events).
func (s *Server) UpdateCursorPosition(x, y int32) {
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	s.cursorX = x
	s.cursorY = y
}

// GetCursorState returns the current cursor position and shape.
func (s *Server) GetCursorState() (x, y int32, cursorName string) {
	s.cursorMu.RLock()
	defer s.cursorMu.RUnlock()
	return s.cursorX, s.cursorY, s.cursorName
}

// Run starts the server and blocks until context is cancelled.
func (s *Server) Run(ctx context.Context) error {
	if s.config.WorkspaceOnly {
		return s.runWorkspaceServer(ctx)
	}

	s.logger.Info("starting desktop server",
		"port", s.config.HTTPPort,
		"session_id", s.config.SessionID,
	)

	// Scheduler-jitter canary: tied to the server's lifecycle context so it
	// exits when Run returns. Always-on (no env-var gate) — the cost is
	// trivial (<0.1% CPU) and the metric pays for itself the first time
	// "video is laggy" is reported.
	if s.canary != nil {
		s.canary.Start(ctx)
	}

	// Warm GStreamer up in the background: the registry scan and NVENC plugin
	// load take tens of seconds under CPU load and must not hold back the HTTP
	// listener (which serves helix-desktop MCP). Video code waits on the same
	// InitGStreamer once.
	go WarmUpGStreamer(s.logger)

	// Watch our own GPU file-descriptor usage. A desktop-bridge that leaks GPU
	// resources starves every other tenant on the card, and until now nothing
	// detected it — the 2026-07-28 incident ran for 45 hours before a human
	// noticed. See gpu_guard.go.
	StartGPUResourceGuard(s.logger)

	// Detect compositor type and setup D-Bus sessions accordingly
	s.compositorType = s.detectCompositor()
	s.logger.Info("detected compositor", "type", s.compositorType)

	if isGNOMEEnvironment() {
		// GNOME: Use native Mutter ScreenCast/RemoteDesktop D-Bus APIs
		s.compositorType = "gnome"

		// 1. Connect to D-Bus (with retry)
		if err := s.connectDBus(ctx); err != nil {
			return fmt.Errorf("dbus connect: %w", err)
		}
		defer s.conn.Close()

		// 2. Create RemoteDesktop + ScreenCast sessions
		if err := s.createSession(ctx); err != nil {
			return fmt.Errorf("create session: %w", err)
		}

		isScanoutMode := getVideoMode("") == VideoModeScanout

		if isScanoutMode {
			// Scanout mode: video comes from QEMU TCP, not PipeWire ScreenCast.
			// We still need the linked ScreenCast session for absolute mouse positioning —
			// Mutter's NotifyPointerMotionAbsolute requires an active screen cast stream
			// to map coordinates to the correct monitor.
			s.logger.Info("scanout mode: starting RemoteDesktop+ScreenCast session (input coordinates)")
			if err := s.startSession(ctx); err != nil {
				s.logger.Warn("failed to start linked session in scanout mode, absolute mouse may not work", "err", err)
				// Try starting RemoteDesktop alone as fallback (keyboard + relative mouse will work)
				rdSession := s.conn.Object(remoteDesktopBus, s.rdSessionPath)
				if err := rdSession.Call(remoteDesktopSessionIface+".Start", 0).Err; err != nil {
					s.logger.Warn("failed to start RemoteDesktop session in scanout mode", "err", err)
				} else if err := s.enableClipboardGNOME(); err != nil {
					s.logger.Warn("failed to enable clipboard in scanout mode", "err", err)
				}
			}
			s.primeKeyboardInput()

			if err := s.createInputSocket(); err != nil {
				return fmt.Errorf("create input socket: %w", err)
			}
			defer s.inputListener.Close()
			defer os.Remove(s.inputSocketPath)

			s.logger.Info("scanout mode: input ready (absolute+relative), video via QEMU TCP",
				"stream_path", s.scStreamPath)
		} else {
			// Standard mode: PipeWire ScreenCast for video capture

			// 3. Start session, get PipeWire node ID
			if err := s.startSession(ctx); err != nil {
				return fmt.Errorf("start session: %w", err)
			}

			// 4. Prime keyboard input with a dummy Escape key press+release
			s.primeKeyboardInput()

			// 5. Create input socket
			if err := s.createInputSocket(); err != nil {
				return fmt.Errorf("create input socket: %w", err)
			}
			defer s.inputListener.Close()
			defer os.Remove(s.inputSocketPath)

			// 6. Both GNOME and Sway now use pipewirezerocopysrc directly
			s.logger.Info("GNOME: using pipewirezerocopysrc (zero-copy DMA-BUF)")

			// 7. Create standalone ScreenCast session for VIDEO STREAMING
			if err := s.createVideoSession(ctx); err != nil {
				s.logger.Warn("failed to create standalone video session, falling back to linked session",
					"err", err,
					"note", "video will use SHM path instead of DmaBuf zero-copy")
			} else {
				s.logger.Info("video session ready (standalone, DmaBuf enabled)",
					"video_node_id", s.videoNodeID,
					"input_node_id", s.nodeID)
			}

			// 8. Create dedicated screenshot ScreenCast session
			if err := s.createScreenshotSession(ctx); err != nil {
				s.logger.Warn("failed to create screenshot session, will use D-Bus Screenshot API",
					"err", err)
			} else {
				s.logger.Info("screenshot session ready",
					"screenshot_node_id", s.ssNodeID,
					"video_node_id", s.videoNodeID)
			}

			// 9. Create no-cursor screenshot session for video polling mode
			if err := s.createNoCursorScreenshotSession(ctx); err != nil {
				s.logger.Warn("failed to create no-cursor screenshot session, will use cursor session",
					"err", err)
			} else {
				s.logger.Info("no-cursor screenshot session ready",
					"no_cursor_node_id", s.ssNoCursorNodeID,
					"cursor_node_id", s.ssNodeID)
			}

			// 10. Cursor session
			if s.cursorNodeID != 0 {
				s.logger.Info("cursor session ready (linked)",
					"cursor_node_id", s.cursorNodeID,
					"video_node_id", s.nodeID)
			} else {
				s.logger.Warn("cursor session not available, cursor monitoring disabled")
			}
		}

		// Mark as running BEFORE starting goroutines that check isRunning()
		// CRITICAL: This fixes a race condition where input bridge would exit
		// immediately because s.running was false when the goroutine started.
		s.running.Store(true)

		// 11. Start input bridge
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.runInputBridge(ctx)
		}()

		// 12. Start session monitor (detects session closure and recreates)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.monitorSession(ctx)
		}()

	} else if isSwayEnvironment() {
		// Sway: Use native Wayland protocols for video capture
		// Our pipewirezerocopysrc plugin uses ext-image-copy-capture (Sway 1.10+) or
		// wlr-screencopy (legacy) directly, bypassing xdg-desktop-portal-wlr entirely.
		// This avoids the portal ScreenCast interface which isn't properly supported.
		s.compositorType = "sway"

		// SKIP portal connection for Sway - we don't use it at all:
		// - Video capture: pipewirezerocopysrc uses ext-image-copy-capture directly (Wayland)
		// - Input injection: WaylandInput uses zwlr_virtual_pointer/keyboard directly (Wayland)
		//
		// Previously we tried to connect to the portal (with 60s timeout) "just in case",
		// but this caused 1+ minute startup delays when the portal was slow to respond.
		// Since we don't actually use the portal for anything on Sway, skip it entirely.
		s.logger.Info("Sway mode: skipping portal connection (using native Wayland protocols)")

		// Create Wayland-native virtual input for Sway
		// Uses zwlr_virtual_pointer_v1 and zwp_virtual_keyboard_v1 protocols
		// No /dev/uinput or root privileges required
		//
		// IMPORTANT: Use LOGICAL dimensions (physical / scale), not physical!
		// Sway's virtual pointer operates in logical coordinate space.
		// With scale=2.0, physical 3840x2160 becomes logical 1920x1080.
		logicalWidth := int(float64(s.screenWidth) / s.displayScale)
		logicalHeight := int(float64(s.screenHeight) / s.displayScale)
		wi, err := NewWaylandInput(s.logger, logicalWidth, logicalHeight)
		if err != nil {
			s.logger.Error("failed to create Wayland virtual input", "err", err)
			// This is a critical failure for Sway - input won't work without it
		} else {
			s.waylandInput = wi
			s.logger.Info("Wayland virtual input created for Sway",
				"physical", fmt.Sprintf("%dx%d", s.screenWidth, s.screenHeight),
				"logical", fmt.Sprintf("%dx%d", logicalWidth, logicalHeight),
				"scale", s.displayScale)
		}

		// 5. pipewirezerocopysrc uses native Wayland protocols for Sway
		// It automatically detects Sway and uses:
		// - ext-image-copy-capture-v1 (Sway 1.10+) - modern protocol with damage tracking
		// - wlr-screencopy-unstable-v1 (legacy fallback)
		// Both paths bypass PipeWire entirely - no portal node ID needed.
		// Video is captured directly from Sway via Wayland, then hardware encoded.

		s.running.Store(true)
		s.logger.Info("Sway session ready (using pipewirezerocopysrc with ext-image-copy-capture)",
			"note", "bypasses xdg-desktop-portal, uses native Wayland protocols")
	} else {
		s.logger.Info("unknown compositor environment, skipping D-Bus session setup")
		// In non-GNOME/non-Sway mode, still set running for HTTP server
		s.running.Store(true)
	}

	// 9. Start HTTP server

	httpServer := &http.Server{
		Addr:    desktopHTTPAddress(s.config.HTTPPort),
		Handler: s.httpHandler(),
	}

	errCh := make(chan error, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.logger.Info("HTTP server starting", "port", s.config.HTTPPort)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("http: %w", err)
		}
	}()

	// Wait for shutdown or error
	select {
	case <-ctx.Done():
		s.logger.Info("shutting down...")
	case err := <-errCh:
		return err
	}

	s.running.Store(false)

	// Graceful HTTP shutdown
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	httpServer.Shutdown(shutdownCtx)

	// Stop D-Bus session
	if s.rdSessionPath != "" && s.conn != nil {
		rdSession := s.conn.Object(remoteDesktopBus, s.rdSessionPath)
		rdSession.Call(remoteDesktopSessionIface+".Stop", 0)
	}

	// Close Wayland input devices
	if s.waylandInput != nil {
		s.waylandInput.Close()
	}

	s.wg.Wait()
	return ctx.Err()
}

// runWorkspaceServer serves the git/file APIs needed by headless tasks without
// initializing GStreamer, D-Bus, a compositor, or any input/video resources.
func (s *Server) runWorkspaceServer(ctx context.Context) error {
	s.logger.Info("starting headless workspace server",
		"port", s.config.HTTPPort,
		"session_id", s.config.SessionID,
	)
	s.running.Store(true)
	defer s.running.Store(false)

	httpServer := &http.Server{
		Addr:    desktopHTTPAddress(s.config.HTTPPort),
		Handler: s.workspaceHTTPHandler(),
	}
	errCh := make(chan error, 1)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("http: %w", err)
		}
	}()

	select {
	case <-ctx.Done():
		s.logger.Info("shutting down headless workspace server")
	case err := <-errCh:
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown workspace server: %w", err)
	}
	return ctx.Err()
}

func desktopHTTPAddress(port string) string {
	return net.JoinHostPort("127.0.0.1", port)
}

// httpHandler returns the HTTP handler with all routes.
func (s *Server) httpHandler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/screenshot", s.handleScreenshot)
	mux.HandleFunc("/clipboard", s.handleClipboard)
	mux.HandleFunc("/ws/input", s.handleWSInput)   // Direct WebSocket input
	mux.HandleFunc("/ws/stream", s.handleWSStream) // Direct WebSocket video streaming
	s.registerWorkspaceRoutes(mux)
	mux.HandleFunc("/clients", s.handleClients)
	mux.HandleFunc("/video/stats", s.handleVideoStats)

	// Mount MCP handler if set (allows API gateway to reach MCP via RevDial)
	if s.mcpHandler != nil {
		mux.Handle("/mcp", s.mcpHandler)
	}

	return mux
}

// workspaceHTTPHandler is the complete HTTP surface exposed by a headless
// task. Desktop-only screenshot, clipboard, input, video, and MCP routes are
// intentionally absent.
func (s *Server) workspaceHTTPHandler() http.Handler {
	mux := http.NewServeMux()
	s.registerWorkspaceRoutes(mux)
	return mux
}

func (s *Server) registerWorkspaceRoutes(mux *http.ServeMux) {
	// Chat attachments are a workspace concern, not a desktop one: a headless
	// task has no compositor but still needs to receive pasted/dropped files
	// and serve them back to the UI.
	mux.HandleFunc("/upload", s.handleUpload)
	mux.HandleFunc("/file", s.handleFile)
	// /exec is not desktop-specific either: git identity sync on spec approval
	// and the Claude/Codex subscription login flows all target headless
	// containers. The server is loopback-only and reached through authenticated
	// RevDial API routes; authorization is enforced by the public API route.
	mux.HandleFunc("/exec", s.handleExec)
	mux.HandleFunc("/workspaces", s.handleWorkspaces)
	mux.HandleFunc("/workspace/review", s.handleWorkspaceReview)
	mux.HandleFunc("/workspace/files", s.handleWorkspaceFiles)
	mux.HandleFunc("/workspace/file", s.handleWorkspaceFile)
	mux.HandleFunc("/workspace/file/download", s.handleWorkspaceFileDownload)
	mux.HandleFunc("/workspace/skills", s.handleWorkspaceSkills)
	mux.HandleFunc("/workspace/checkpoints/capture", s.handleWorkspaceCheckpointCapture)
	mux.HandleFunc("/workspace/checkpoints/diff", s.handleWorkspaceCheckpointDiff)
	// Git plumbing used by the fork-and-pause safety net stays on fixed,
	// dedicated endpoints so callers receive structured responses.
	mux.HandleFunc("/workspace/status", s.handleWorkspaceStatus)
	mux.HandleFunc("/workspace/commit-and-push", s.handleWorkspaceCommitAndPush)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
}

// isRunning returns whether the server is still running.
func (s *Server) isRunning() bool {
	return s.running.Load()
}

// handleWSStream handles the combined WebSocket video+input streaming endpoint.
// This streams H.264 encoded video directly from PipeWire to the browser
// and handles input events in the same connection.
//
// For GNOME: Uses PipeWire ScreenCast with nodeID from portal session.
// For Sway: Uses pipewirezerocopysrc with ext-image-copy-capture (no PipeWire needed).
func (s *Server) handleWSStream(w http.ResponseWriter, r *http.Request) {
	nodeID := s.nodeID // Use linked session
	if nodeID == 0 {
		nodeID = s.videoNodeID // Fallback to standalone
		if nodeID != 0 {
			s.logger.Warn("using standalone session for video (linked unavailable)",
				"fallback_node_id", nodeID)
		}
	} else {
		s.logger.Info("using linked session for video",
			"linked_node_id", nodeID,
			"standalone_node_id", s.videoNodeID)
	}

	// Scanout mode: nodeID is irrelevant - H.264 comes from QEMU TCP, not PipeWire.
	// Sway: nodeID can be 0 because pipewirezerocopysrc uses ext-image-copy-capture.
	if nodeID == 0 && getVideoMode("") == VideoModeScanout {
		s.logger.Info("scanout mode: video from QEMU TCP (no PipeWire node needed)")
		nodeID = 1 // Dummy value - VideoStreamer will use scanout source instead
	} else if nodeID == 0 && s.compositorType != "sway" {
		s.logger.Error("cannot stream video: no PipeWire node ID available (GNOME requires portal)")
		http.Error(w, "Video streaming not available - no screen capture session", http.StatusServiceUnavailable)
		return
	} else if nodeID == 0 {
		// Sway: use dummy node ID (pipewirezerocopysrc will ignore it and use ext-image-copy-capture)
		s.logger.Info("Sway mode: using ext-image-copy-capture (no PipeWire node needed)")
		nodeID = 1 // Dummy value - ignored by pipewirezerocopysrc for Sway
	}

	// Call handleStreamWebSocketInternal directly with our selected nodeID
	// (handleStreamWebSocketWithServer has its own logic that would override our choice)
	handleStreamWebSocketInternal(w, r, nodeID, s.logger, s)
}

// ClientInfo is the JSON response for a connected client (no WebSocket conn exposed)
type ClientInfo struct {
	ID        uint32 `json:"id"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	AvatarURL string `json:"avatar_url,omitempty"`
	Color     string `json:"color"`
	LastX     int32  `json:"last_x"`
	LastY     int32  `json:"last_y"`
	LastSeen  string `json:"last_seen"`
}

// ClientsResponse is the JSON response for the /clients endpoint
type ClientsResponse struct {
	SessionID string       `json:"session_id"`
	Clients   []ClientInfo `json:"clients"`
}

// handleClients returns the list of connected WebSocket clients for this session.
// Used by the admin dashboard to show multi-player info.
func (s *Server) handleClients(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sessionID := s.config.SessionID
	clients := GetSessionRegistry().GetConnectedUsers(sessionID)

	response := ClientsResponse{
		SessionID: sessionID,
		Clients:   make([]ClientInfo, 0, len(clients)),
	}

	for _, c := range clients {
		response.Clients = append(response.Clients, ClientInfo{
			ID:        c.ID,
			UserID:    c.UserID,
			UserName:  c.UserName,
			AvatarURL: c.AvatarURL,
			Color:     c.Color,
			LastX:     c.LastX,
			LastY:     c.LastY,
			LastSeen:  c.LastSeen.Format(time.RFC3339),
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// VideoStatsResponse is the JSON response for the /video/stats endpoint
type VideoStatsResponse struct {
	SessionID string        `json:"session_id"`
	Sources   []SourceStats `json:"sources"`
}

// handleVideoStats returns video streaming statistics including per-client buffer usage.
// Used by the admin dashboard to monitor streaming performance.
func (s *Server) handleVideoStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	response := VideoStatsResponse{
		SessionID: s.config.SessionID,
		Sources:   GetSharedVideoRegistry().GetAllStats(),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}
