import React, { FC, useState, useEffect, useCallback, useRef, useMemo } from "react";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Typography from "@mui/material/Typography";
import CircularProgress from "@mui/material/CircularProgress";
import IconButton from "@mui/material/IconButton";
import Tooltip from "@mui/material/Tooltip";
import Collapse from "@mui/material/Collapse";
import PlayArrow from "@mui/icons-material/PlayArrow";
import TaskSessionPlaceholder from "../tasks/TaskSessionPlaceholder";
import ChatIcon from "@mui/icons-material/Chat";
import ChevronRightIcon from "@mui/icons-material/ChevronRight";

import DesktopStreamViewer from "./DesktopStreamViewer";
import { isMobileOrTablet } from "../../utils/isMobileOrTablet";
import ScreenshotViewer from "./ScreenshotViewer";
import SandboxDropZone from "./SandboxDropZone";
import EmbeddedSessionView from "../session/EmbeddedSessionView";
import RobustPromptInput from "../common/RobustPromptInput";
import { optimisticallyMarkSessionStarting } from "../../utils/optimisticSessionStarting";
import useApi from "../../hooks/useApi";
import useLightTheme from "../../hooks/useLightTheme";
import useSnackbar from "../../hooks/useSnackbar";
import { useStreaming } from "../../contexts/streaming";
import { SESSION_TYPE_TEXT } from "../../types";
import { Api } from "../../api/api";
import { useQueryClient } from "@tanstack/react-query";
import { GET_SESSION_QUERY_KEY, useGetSession } from "../../services/sessionService";
import { deriveSandboxState } from "./sandboxState";

// Hook to track sandbox container state for external agent sessions
// Exported for use in SpecTaskDetailContent.tsx toolbar buttons
// Uses React Query (useGetSession) for automatic deduplication — multiple components
// polling the same sessionId share a single network request.
export const useSandboxState = (sessionId: string, enabled: boolean = true) => {
  const { data: sessionResponse } = useGetSession(sessionId, {
    enabled: enabled && !!sessionId,
    refetchInterval: 3000, // Poll every 3 seconds
  });

  const { sandboxState, statusMessage, hasDesktopLifecycleState } = useMemo(
    () => deriveSandboxState(sessionResponse?.data?.config),
    [sessionResponse?.data],
  );

  // Backend now returns 'starting' state for recently-created containers
  // Include 'loading' in isStarting to prevent DesktopStreamViewer from mounting
  // before we know the real state (avoids mount/unmount flicker)
  const isRunning = sandboxState === "running";
  const isStarting = sandboxState === "starting" || sandboxState === "loading";
  // Show "paused" only if container was previously running but is now absent
  const isPaused = sandboxState === "absent";

  return {
    sandboxState,
    isRunning,
    isPaused,
    isStarting,
    statusMessage,
    hasDesktopLifecycleState,
  };
};

interface ExternalAgentDesktopViewerProps {
  sessionId: string;
  sandboxId?: string;
  height?: number; // Optional - required for screenshot mode, ignored for stream mode (uses flex)
  mode?: "screenshot" | "stream"; // Screenshot mode for Kanban cards, stream mode for floating window
  onClientIdCalculated?: (clientId: string) => void;
  // Display settings from app's ExternalAgentConfig
  displayWidth?: number;
  displayHeight?: number;
  displayFps?: number;
  // Session panel settings (for stream mode only)
  showSessionPanel?: boolean; // Enable the collapsible session panel feature
  specTaskId?: string; // For prompt history sync
  projectId?: string; // For prompt history sync
  apiClient?: Api<unknown>["api"]; // For prompt history sync
  defaultPanelOpen?: boolean; // Default state of the session panel (default: false)
  startupErrorMessage?: string;
  /**
   * Offered instead of "start desktop" when the launch was refused for a
   * missing subscription — starting again cannot succeed until the provider
   * is connected.
   */
  connectSubscriptionLabel?: string;
  onConnectSubscription?: () => void;
  // Pre-computed sandbox state from the task list (avoids per-card session polling on Kanban)
  initialSandboxState?: string;
  initialSandboxStatusMessage?: string;
  sessionLabel?: string;
  // Sandboxes reuse the desktop stream transport, but they are not Helix
  // sessions. Hide session lifecycle/upload actions that would call
  // /sessions endpoints with a sandbox id.
  sandboxMode?: boolean;
}

const ExternalAgentDesktopViewer: FC<ExternalAgentDesktopViewerProps> = ({
  sessionId,
  sandboxId,
  height,
  mode = "stream", // Default to stream for floating window
  onClientIdCalculated,
  displayWidth,
  displayHeight,
  displayFps,
  showSessionPanel = false,
  specTaskId,
  projectId,
  apiClient,
  defaultPanelOpen = false,
  startupErrorMessage,
  connectSubscriptionLabel,
  onConnectSubscription,
  initialSandboxState,
  initialSandboxStatusMessage,
  sessionLabel = "task",
  sandboxMode = false,
}) => {
  const api = useApi();
  const lightTheme = useLightTheme();
  const snackbar = useSnackbar();
  const queryClient = useQueryClient();
  const { NewInference, setCurrentSessionId } = useStreaming();
  // When initialSandboxState is provided (Kanban screenshot mode), skip polling — state comes from the task list.
  const pollingEnabled = initialSandboxState === undefined;
  const polled = useSandboxState(sessionId, pollingEnabled);
  const sandboxStateValue = initialSandboxState ?? polled.sandboxState;
  const statusMessage = initialSandboxStatusMessage ?? polled.statusMessage;
  const isRunning = sandboxStateValue === "running" || sandboxStateValue === "resumable";
  const isStarting = sandboxStateValue === "starting" || sandboxStateValue === "loading";
  const isPaused = sandboxStateValue === "absent";
  const [isResuming, setIsResuming] = useState(false);
  // Wake signal for DesktopStreamViewer: bump a counter whenever the desktop
  // RE-ENTERS "running" after having left it. DesktopStreamViewer resets its
  // retry budget and reconnects on this signal, which is what points the
  // transport at the new container after a wake or a restart.
  //
  // This used to key off the paused->reachable edge (sawPausedRef). That worked
  // only because a restart incidentally passed through "absent": the backend
  // cleared the status during teardown while the container name was still set,
  // so the live probe reported "stopped". Fixing that (the desktop now reports
  // "restarting" throughout) deletes the "absent" state from a restart
  // entirely, so the old edge would never fire and the viewer would keep a
  // possibly-exhausted retry budget pointed at the dead container.
  //
  // "Left running, then came back" strictly contains the old paused->running
  // case (a pause always leaves running first), so it replaces that logic
  // rather than adding to it, and it also covers running -> restarting/starting
  // -> running. First mount (loading -> running) must NOT fire: leftRunningRef
  // is only armed once we have actually observed a running desktop and then
  // seen it stop being running.
  const wasRunningRef = useRef(false);
  const leftRunningRef = useRef(false);
  const [wakeSignal, setWakeSignal] = useState(0);
  useEffect(() => {
    if (isRunning) {
      if (leftRunningRef.current) {
        leftRunningRef.current = false;
        setWakeSignal((n) => n + 1);
      }
      wasRunningRef.current = true;
    } else if (wasRunningRef.current) {
      leftRunningRef.current = true;
    }
  }, [isRunning]);
  // Track if we've ever been running - once running, keep stream mounted to avoid fullscreen exit
  const [hasEverBeenRunning, setHasEverBeenRunning] = useState(false);
  const [pausedScreenshotUrl, setPausedScreenshotUrl] = useState<string | null>(null);
  useEffect(() => {
    if (!isPaused || (mode === "stream" && hasEverBeenRunning)) {
      setPausedScreenshotUrl(null);
      return;
    }

    const controller = new AbortController();
    let objectUrl: string | null = null;
    setPausedScreenshotUrl(null);

    // Embed authentication is attached to fetch requests; a raw img src cannot
    // carry the bearer token and receives 401 on embedded Helix sessions.
    fetch(`/api/v1/external-agents/${sessionId}/screenshot`, {
      signal: controller.signal,
    })
      .then((response) => {
        if (!response.ok) throw new Error(`Screenshot request failed: ${response.status}`);
        return response.blob();
      })
      .then((blob) => {
        if (controller.signal.aborted) return;
        objectUrl = URL.createObjectURL(blob);
        setPausedScreenshotUrl(objectUrl);
      })
      .catch(() => {});

    return () => {
      controller.abort();
      if (objectUrl) URL.revokeObjectURL(objectUrl);
    };
  }, [hasEverBeenRunning, isPaused, mode, sessionId]);
  // Session panel state
  const [sessionPanelOpen, setSessionPanelOpen] = useState(defaultPanelOpen);
  // Track uploaded file paths to append to prompt input (uses unique key to trigger append)
  const [uploadedFilePath, setUploadedFilePath] = useState<
    string | undefined
  >();
  const uploadCountRef = useRef(0);
  // A stopped desktop carries the reason its last start failed in
  // status_message; show it with the Start button.
  const pausedDetail = startupErrorMessage || statusMessage || undefined;
  const desktopLimitError =
    startupErrorMessage && startupErrorMessage.toLowerCase().startsWith('desktop limit reached')
      ? startupErrorMessage
      : undefined;

  // Track how long we've been in "starting" state so we can show a recovery UI
  // if the desktop fails to start within 2 minutes (issue #5 from ZFS deployment).
  const startingStartTimeRef = useRef<number | null>(null);
  const [startingTooLong, setStartingTooLong] = useState(false);
  const [isStopping, setIsStopping] = useState(false);

  // Determine if agent has an active (waiting) interaction — for cancel button
  const { data: sessionForCancel } = useGetSession(sessionId, {
    enabled: !!sessionId,
    refetchInterval: 3000,
  });
  const isAgentBusy = useMemo(() => {
    const interactions = sessionForCancel?.data?.interactions;
    if (!interactions || interactions.length === 0) return false;
    return interactions[interactions.length - 1].state === 'waiting';
  }, [sessionForCancel?.data?.interactions]);

  const handleCancelTurn = useCallback(async () => {
    try {
      await fetch(`/api/v1/sessions/${sessionId}/cancel`, {
        method: 'POST',
        credentials: 'include',
      });
    } catch (error: any) {
      console.error("Failed to cancel turn:", error);
      snackbar.error(error?.message || "Failed to cancel");
    }
  }, [sessionId]);

  useEffect(() => {
    if (isStarting) {
      if (startingStartTimeRef.current === null) {
        startingStartTimeRef.current = Date.now();
        setStartingTooLong(false);
      }
      const check = setInterval(() => {
        if (startingStartTimeRef.current !== null && Date.now() - startingStartTimeRef.current > 120_000) {
          setStartingTooLong(true);
        }
      }, 5000);
      return () => clearInterval(check);
    } else {
      startingStartTimeRef.current = null;
      setStartingTooLong(false);
    }
  }, [isStarting]);

  const handleStopFromStarting = async (e?: React.MouseEvent) => {
    e?.stopPropagation();
    if (sandboxMode) return;
    setIsStopping(true);
    try {
      await api.getApiClient().v1SessionsStopExternalAgentDelete(sessionId);
    } catch (error: any) {
      console.error("Failed to stop session:", error);
      snackbar.error(error?.message || "Failed to stop desktop");
    } finally {
      setIsStopping(false);
    }
  };

  // NOTE: WebSocket subscription is handled by parent components (SpecTaskDetailContent, etc.)
  // based on whether the chat panel is visible. This component no longer subscribes directly
  // to avoid duplicate subscriptions and to allow proper disconnect when chat is collapsed.

  // Handle file upload from drag/drop - append path to prompt input with a unique key
  const handleFileUploaded = useCallback((filePath: string) => {
    uploadCountRef.current += 1;
    // Include counter to make each value unique and trigger the useEffect in RobustPromptInput
    setUploadedFilePath(`${filePath}#${uploadCountRef.current}`);
  }, []);

  // Handle image paste in RobustPromptInput - uploads without opening file manager
  const handleImagePaste = useCallback(
    async (file: File): Promise<string | null> => {
      try {
        const response = await api
          .getApiClient()
          .v1ExternalAgentsUploadCreate(
            sessionId,
            { file },
            { open_file_manager: false },
          );

        if (response.data?.path) {
          snackbar.success(`${file.name} uploaded to ~/work/incoming`);
          return response.data.path;
        }
        return null;
      } catch (error) {
        console.error("Image upload error:", error);
        snackbar.error("Failed to upload image");
        return null;
      }
    },
    [sessionId],
  );

  // Once running, remember it to prevent unmounting on transient state changes
  useEffect(() => {
    if (isRunning && !hasEverBeenRunning) {
      setHasEverBeenRunning(true);
    }
  }, [isRunning, hasEverBeenRunning]);

  const handleResume = async (e?: React.MouseEvent) => {
    e?.stopPropagation(); // Prevent click from bubbling to parent (e.g., Kanban card navigation)
    if (sandboxMode) return;
    setIsResuming(true);
    try {
      await api.getApiClient().v1SessionsResumeCreate(sessionId);
      snackbar.success("External agent started successfully");
      // Success - don't reset isResuming here
      // The useEffect below will reset it when container state changes
    } catch (error: any) {
      console.error("Failed to resume agent:", error);
      const message = error?.response?.data || error?.message || "Failed to start agent";
      snackbar.error(typeof message === "string" ? message.trim() : "Failed to start agent");
      // Error - reset so user can retry
      setIsResuming(false);
    }
  };

  // Reset resuming state when container state changes
  // This handles both success (isStarting/isRunning) and failure (isPaused after attempt)
  useEffect(() => {
    // Only reset if we were resuming and state has resolved
    if (isResuming && (isRunning || isStarting)) {
      // Container started successfully - button will disappear anyway
      setIsResuming(false);
    }
  }, [isRunning, isStarting, isResuming]);

  // Also reset if container goes back to paused (failed to start)
  // Use a ref to track if we were in a non-paused state
  const wasNotPausedRef = useRef(false);
  useEffect(() => {
    if (!isPaused) {
      wasNotPausedRef.current = true;
    } else if (wasNotPausedRef.current && isPaused) {
      // Transitioned from non-paused back to paused (container failed)
      setIsResuming(false);
      wasNotPausedRef.current = false;
    }
  }, [isPaused]);

  // Optimistic UI hook fired the moment the user hits Send. Flips the cached
  // session config to external_agent_status="starting" so a paused desktop
  // shows the spinner immediately, before the backend auto-start path
  // (no-WS dispatch → goroutine → StartDesktop → DB write) catches up. The
  // helper also kicks the next session poll via invalidateQueries.
  const handleWillSend = useCallback(() => {
    optimisticallyMarkSessionStarting(queryClient, sessionId);
  }, [queryClient, sessionId]);

  // Handler for sending messages from the session panel
  // IMPORTANT: This hook must be before any early returns to satisfy React's rules of hooks
  const handleSendMessage = useCallback(
    async (message: string, interrupt?: boolean) => {
      await NewInference({
        type: SESSION_TYPE_TEXT,
        message,
        sessionId,
        interrupt: interrupt ?? true,
      });
      // Immediately invalidate session query to refresh the interaction list
      // This ensures the user's message appears right away without waiting for poll
      queryClient.invalidateQueries({
        queryKey: GET_SESSION_QUERY_KEY(sessionId),
      });
    },
    [NewInference, sessionId, queryClient],
  );

  // Session panel width
  const SESSION_PANEL_WIDTH = 400;

  // For screenshot mode (Kanban cards), use traditional early-return rendering
  // For stream mode (floating window), keep stream mounted to prevent fullscreen exit on hiccups

  // Screenshot mode: use traditional early-return rendering
  // Use height prop if provided, otherwise fill parent container (for aspect-ratio containers)
  const screenshotHeight = height ?? "100%";

  if (mode === "screenshot") {
    // Starting state - show spinner
    if (isStarting) {
      return (
        <Box
          sx={{
            width: "100%",
            height: screenshotHeight,
            position: "relative",
            border: "1px solid",
            borderColor: "divider",
            borderRadius: 1,
            overflow: "hidden",
            backgroundColor: lightTheme.panelColor,
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            justifyContent: "center",
            gap: 2,
          }}
        >
          {desktopLimitError ? (
            <Typography variant="body2" sx={{ color: 'error.main', fontWeight: 500, textAlign: 'center', px: 2 }}>
              {desktopLimitError}
            </Typography>
          ) : (
            <>
              <CircularProgress size={32} sx={{ color: 'primary.main' }} />
              <Typography variant="body2" sx={{ color: 'text.secondary', fontWeight: 500 }}>
                {startingTooLong ? "Desktop may have failed to start" : (statusMessage || "Starting Desktop...")}
              </Typography>
              {!sandboxMode && (
                <Button
                  variant="outlined"
                  size="small"
                  onClick={handleStopFromStarting}
                  disabled={isStopping}
                  sx={{ mt: 1 }}
                >
                  {isStopping ? "Stopping..." : "Stop"}
                </Button>
              )}
            </>
          )}
        </Box>
      );
    }

    if (isPaused) {
      // Show the last screenshot (served from PausedScreenshotPath on the API) behind
      // a semi-transparent overlay.
      return (
        <Box
          sx={{
            width: "100%",
            height: screenshotHeight,
            position: "relative",
            border: "1px solid",
            borderColor: "divider",
            borderRadius: 1,
            overflow: "hidden",
            backgroundColor: lightTheme.panelColor,
          }}
        >
          {pausedScreenshotUrl && (
            <Box
              component="img"
              src={pausedScreenshotUrl}
              alt="Paused Desktop"
              sx={{
                width: "100%",
                height: "100%",
                objectFit: "contain",
                // Triple CSS filter + opacity forces GPU compositing — simplify on mobile
                ...(isMobileOrTablet()
                  ? { opacity: 0.4 }
                  : { filter: "grayscale(0.5) brightness(0.7) blur(1px)", opacity: 0.6 }),
              }}
              onError={(e: React.SyntheticEvent<HTMLImageElement>) => {
                e.currentTarget.style.display = "none";
                URL.revokeObjectURL(e.currentTarget.src);
                setPausedScreenshotUrl(null);
              }}
            />
          )}
          <Box
            sx={{
              position: "absolute",
              top: 0,
              left: 0,
              right: 0,
              bottom: 0,
              backgroundColor: lightTheme.isLight ? "rgba(255,255,255,0.55)" : "rgba(0,0,0,0.3)",
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              justifyContent: "center",
              gap: 2,
            }}
          >
            <TaskSessionPlaceholder
              variant="overlay"
              tone="paused"
              detail={pausedDetail}
              primaryAction={
                connectSubscriptionLabel && onConnectSubscription
                  ? { label: connectSubscriptionLabel, onClick: onConnectSubscription }
                  : undefined
              }
              title={sandboxMode ? "Desktop unavailable" : "Desktop paused"}
              description={
                sandboxMode
                  ? "This sandbox has no desktop to display."
                  : `This ${sessionLabel}'s sandbox is stopped. Start the desktop to interact with it.`
              }
              onStart={sandboxMode ? undefined : handleResume}
              starting={isResuming}
            />
          </Box>
        </Box>
      );
    }

    return (
      <Box
        sx={{
          height: screenshotHeight,
          width: "100%",
          overflow: "hidden",
        }}
      >
        <ScreenshotViewer
          sessionId={sessionId}
          autoRefresh={true}
          refreshInterval={1500}
          enableStreaming={false}
          showToolbar={false}
          showTimestamp={false}
          quality={5}
        />
      </Box>
    );
  }

  // Stream mode (floating window) - KEEP STREAM MOUNTED to prevent fullscreen exit on hiccups
  // Once we've been running, show overlays instead of unmounting the stream viewer
  // Use flex: 1 to fill available space (no fixed height)

  // Starting state before we've ever been running - show spinner
  if (isStarting && !hasEverBeenRunning) {
    return (
      <Box
        sx={{
          width: "100%",
          flex: 1,
          minHeight: 0,
          position: "relative",
          border: "1px solid",
          borderColor: "divider",
          borderRadius: 1,
          overflow: "hidden",
          backgroundColor: lightTheme.panelColor,
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          justifyContent: "center",
          gap: 2,
        }}
      >
        {desktopLimitError ? (
          <Typography variant="body2" sx={{ color: 'error.main', fontWeight: 500, textAlign: 'center', px: 2 }}>
            {desktopLimitError}
          </Typography>
        ) : (
          <>
            <CircularProgress size={32} sx={{ color: 'primary.main' }} />
            <Typography variant="body2" sx={{ color: 'text.secondary', fontWeight: 500 }}>
              {startingTooLong ? "Desktop may have failed to start — click Stop to retry" : (statusMessage || "Starting Desktop...")}
            </Typography>
            {!sandboxMode && (
              <Button
                variant="outlined"
                size="small"
                onClick={handleStopFromStarting}
                disabled={isStopping}
                sx={{ mt: 1 }}
              >
                {isStopping ? "Stopping..." : "Stop"}
              </Button>
            )}
          </>
        )}
      </Box>
    );
  }

  // Paused state before we've ever been running - show paused UI
  if (isPaused && !hasEverBeenRunning) {
    return (
      <Box
        sx={{
          width: "100%",
          flex: 1,
          minHeight: 0,
          position: "relative",
          border: "1px solid",
          borderColor: "divider",
          borderRadius: 1,
          overflow: "hidden",
          backgroundColor: lightTheme.panelColor,
        }}
      >
        {pausedScreenshotUrl && (
          <Box
            component="img"
            src={pausedScreenshotUrl}
            alt="Paused Desktop"
            sx={{
              width: "100%",
              height: "100%",
              objectFit: "contain",
              filter: "grayscale(0.5) brightness(0.7) blur(1px)",
              opacity: 0.6,
            }}
            onError={(e: React.SyntheticEvent<HTMLImageElement>) => {
              e.currentTarget.style.display = "none";
              URL.revokeObjectURL(e.currentTarget.src);
              setPausedScreenshotUrl(null);
            }}
          />
        )}
        <Box
          sx={{
            position: "absolute",
            top: 0,
            left: 0,
            right: 0,
            bottom: 0,
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            justifyContent: "center",
            gap: 2,
            backgroundColor: lightTheme.isLight ? "rgba(255,255,255,0.55)" : "rgba(0,0,0,0.3)",
          }}
        >
          <TaskSessionPlaceholder
            variant="overlay"
            tone="paused"
            detail={pausedDetail}
            primaryAction={
              connectSubscriptionLabel && onConnectSubscription
                ? { label: connectSubscriptionLabel, onClick: onConnectSubscription }
                : undefined
            }
            title={sandboxMode ? "Desktop unavailable" : "Desktop paused"}
            description={
              sandboxMode
                ? "This sandbox has no desktop to display."
                : `This ${sessionLabel}'s sandbox is stopped. Start the desktop to interact with it.`
            }
            onStart={sandboxMode ? undefined : handleResume}
            starting={isResuming}
          />
        </Box>
      </Box>
    );
  }

  // Once running (or has ever been running) - ALWAYS keep DesktopStreamViewer mounted
  // Show overlays for state changes instead of unmounting (prevents fullscreen exit)
  const showReconnectingOverlay = !isRunning && hasEverBeenRunning;


  return (
    <Box
      sx={{
        display: "flex",
        flex: 1,
        minHeight: 0,
        width: "100%",
        position: "relative",
      }}
    >
      {/* Main desktop viewer */}
      <SandboxDropZone
        sessionId={sessionId}
        disabled={!isRunning || sandboxMode}
        onFileUploaded={handleFileUploaded}
      >
        <Box
          sx={{
            flex: 1,
            minHeight: 0,
            width: "100%",
            overflow: "hidden",
            position: "relative",
          }}
        >
          <DesktopStreamViewer
            sessionId={sessionId}
            sandboxId={sandboxId}
            width={displayWidth}
            height={displayHeight}
            fps={displayFps}
            onError={(error) => {
              console.error("Stream viewer error:", error);
            }}
            onClientIdCalculated={onClientIdCalculated}
            // Suppress DesktopStreamViewer's overlay when we're showing our own reconnecting overlay
            // This prevents double spinners when container state changes
            suppressOverlay={showReconnectingOverlay}
            // Signal wake-ups so the viewer resets its reconnect retry budget when the
            // session is woken (via message send or "Start Desktop") after going to sleep.
            wakeSignal={wakeSignal}
          />

          {/* Reconnecting overlay - shown when state changes but stream stays mounted */}
          {showReconnectingOverlay && (
            <Box
              sx={{
                position: "absolute",
                top: 0,
                left: 0,
                right: 0,
                bottom: 0,
                display: "flex",
                flexDirection: "column",
                alignItems: "center",
                justifyContent: "center",
                gap: 2,
                backgroundColor: lightTheme.isLight ? "rgba(255,255,255,0.7)" : "rgba(0,0,0,0.7)",
                zIndex: 100,
              }}
            >
              {isPaused ? (
                <TaskSessionPlaceholder
                  variant="overlay"
                  tone="paused"
                  detail={pausedDetail}
                  primaryAction={
                    connectSubscriptionLabel && onConnectSubscription
                      ? { label: connectSubscriptionLabel, onClick: onConnectSubscription }
                      : undefined
                  }
                  title={sandboxMode ? "Desktop unavailable" : "Desktop paused"}
                  description={
                    sandboxMode
                      ? "This sandbox has no desktop to display."
                      : `This ${sessionLabel}'s sandbox is stopped. Restart the desktop to interact with it.`
                  }
                  onStart={sandboxMode ? undefined : handleResume}
                  starting={isResuming}
                  startLabel="Restart desktop"
                />
              ) : (
                <>
                  <CircularProgress size={40} sx={{ color: "warning.main" }} />
                  <Typography
                    variant="body1"
                    sx={{ color: lightTheme.isLight ? "text.primary" : "rgba(255,255,255,0.9)", fontWeight: 500 }}
                  >
                    {/* The backend's own progress text ("Restarting desktop...",
                        then the boot's golden-cache unpack messages) is more
                        informative than a bare "Reconnecting...". */}
                    {startingTooLong
                      ? "Desktop is taking longer than expected"
                      : statusMessage || "Reconnecting..."}
                  </Typography>
                  {/* The same 2-minute watchdog the pre-first-boot spinner uses.
                      A wedged restart otherwise spins forever with no way out. */}
                  {startingTooLong && !sandboxMode && (
                    <Button
                      variant="outlined"
                      size="small"
                      onClick={handleStopFromStarting}
                      disabled={isStopping}
                    >
                      {isStopping ? "Stopping..." : "Stop"}
                    </Button>
                  )}
                </>
              )}
            </Box>
          )}

          {/* Session panel toggle button - positioned on the right edge */}
          {showSessionPanel && (
            <Tooltip
              title={
                sessionPanelOpen ? "Hide session panel" : "Show session panel"
              }
            >
              <IconButton
                onClick={() => setSessionPanelOpen(!sessionPanelOpen)}
                sx={{
                  position: "absolute",
                  right: sessionPanelOpen ? SESSION_PANEL_WIDTH + 8 : 8,
                  top: 8,
                  zIndex: 200,
                  bgcolor: "background.paper",
                  border: "1px solid",
                  borderColor: "divider",
                  boxShadow: 2,
                  transition: "right 0.3s ease",
                  "&:hover": {
                    bgcolor: "action.hover",
                  },
                }}
              >
                {sessionPanelOpen ? <ChevronRightIcon /> : <ChatIcon />}
              </IconButton>
            </Tooltip>
          )}
        </Box>
      </SandboxDropZone>

      {/* Collapsible session panel */}
      {showSessionPanel && (
        <Collapse
          in={sessionPanelOpen}
          orientation="horizontal"
          sx={{
            flexShrink: 0,
            borderLeft: sessionPanelOpen ? "1px solid" : "none",
            borderColor: "divider",
          }}
        >
          <Box
            sx={{
              width: SESSION_PANEL_WIDTH,
              height: "100%",
              display: "flex",
              flexDirection: "column",
              bgcolor: "background.paper",
            }}
          >
            {/* Session messages */}
            <Box
              sx={{
                flex: 1,
                minHeight: 0,
                overflow: "hidden",
                display: "flex",
                flexDirection: "column",
              }}
            >
              <EmbeddedSessionView sessionId={sessionId} />
            </Box>

            {/* Prompt input */}
            <Box
              sx={{ p: 2, borderTop: 1, borderColor: "divider", flexShrink: 0 }}
            >
              <RobustPromptInput
                sessionId={sessionId}
                specTaskId={specTaskId}
                projectId={projectId}
                apiClient={apiClient}
                onSend={handleSendMessage}
                onWillSend={handleWillSend}
                placeholder="Send message to agent..."
                appendText={uploadedFilePath}
                onImagePaste={handleImagePaste}
                onCancel={handleCancelTurn}
                isAgentBusy={isAgentBusy}
                steeringSupported={!!sessionForCancel?.data?.config?.agent_steering_supported}
                enableSandboxCompletions
                showContextUsage
              />
            </Box>
          </Box>
        </Collapse>
      )}
    </Box>
  );
};

export default ExternalAgentDesktopViewer;
