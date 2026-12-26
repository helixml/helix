import React, { useRef, useEffect, useState, useCallback } from "react";
import { v4 as uuidv4 } from "uuid";
import Box from "@mui/material/Box";
import Typography from "@mui/material/Typography";
import Alert from "@mui/material/Alert";
import CircularProgress from "@mui/material/CircularProgress";
import IconButton from "@mui/material/IconButton";
import Button from "@mui/material/Button";
import Tooltip from "@mui/material/Tooltip";
import Menu from "@mui/material/Menu";
import MenuItem from "@mui/material/MenuItem";
import Fullscreen from "@mui/icons-material/Fullscreen";
import FullscreenExit from "@mui/icons-material/FullscreenExit";
import Refresh from "@mui/icons-material/Refresh";
import BarChart from "@mui/icons-material/BarChart";
import Wifi from "@mui/icons-material/Wifi";
import SignalCellularAlt from "@mui/icons-material/SignalCellularAlt";
import Speed from "@mui/icons-material/Speed";
import StreamIcon from "@mui/icons-material/Stream";
import Timeline from "@mui/icons-material/Timeline";
import KeyboardIcon from "@mui/icons-material/Keyboard";
import LockIcon from "@mui/icons-material/Lock";
import CameraAlt from "@mui/icons-material/CameraAlt";
import TouchApp from "@mui/icons-material/TouchApp";
import PanTool from "@mui/icons-material/PanTool";
import {
  WebSocketStream,
  CursorImageData,
  RemoteUserInfo,
  RemoteCursorPosition,
  AgentCursorInfo,
  RemoteTouchInfo,
} from "../../lib/helix-stream/stream/websocket-stream";
import {
  defaultStreamSettings,
  getDefaultBitrateForResolution,
} from "../../lib/helix-stream/component/settings_menu";
import {
  getWebCodecsSupportedVideoFormats,
  getStandardVideoFormats,
} from "../../lib/helix-stream/stream/video";
import useApi from "../../hooks/useApi";
import useLightTheme from "../../hooks/useLightTheme";
import { useAccount } from "../../contexts/account";
import { useVideoStream } from "../../contexts/VideoStreamContext";
import { TypesClipboardData } from "../../api/api";
import {
  DesktopStreamViewerProps,
  StreamStats,
  ActiveConnection,
  QualityMode,
} from "./DesktopStreamViewer.types";
import StatsOverlay from "./StatsOverlay";
import ChartsPanel from "./ChartsPanel";
import ConnectionOverlay from "./ConnectionOverlay";
import RemoteCursorsOverlay from "./RemoteCursorsOverlay";
import AgentCursorOverlay from "./AgentCursorOverlay";
import CursorRenderer from "./CursorRenderer";
import InsecureContextWarning from "./InsecureContextWarning";
import { isMobileOrTablet } from "../../utils/isMobileOrTablet";
import { PLACEHOLDER_PNG_BASE64 } from "../../utils/clipboardPlaceholder";

/**
 * Clipboard helpers: WKWebView (macOS Wails app) blocks navigator.clipboard
 * in iframes even with user gestures. When running inside an iframe, use
 * postMessage to the parent frame which has access to the Wails runtime
 * clipboard (backed by NSPasteboard). Falls back to navigator.clipboard
 * for regular browser usage.
 *
 * The postMessage protocol carries a `mime` discriminator so we can
 * round-trip both text and image clipboard data through the macOS app:
 *   { type: 'helix-clipboard-write', mime: 'text/plain', text: string }
 *   { type: 'helix-clipboard-write', mime: 'image/png',  base64: string }
 *   { type: 'helix-clipboard-read',  id: string }
 *   { type: 'helix-clipboard-response', id, mime, text? | base64? }
 *
 * Old text-only iframe message shape is still accepted by the Wails parent
 * (no `mime` field → treated as text/plain) for back-compat during deploys.
 */
const isInIframe = typeof window !== "undefined" && window.parent !== window;

// Upper bound for "Type clipboard" (one keystroke per character).
export const TYPE_CLIPBOARD_MAX_CHARS = 1000;

// WebKit (Safari, and every browser on iOS) only honours a clipboard write that
// is started synchronously inside the user-gesture task, so it needs the
// deferred ClipboardItem in the copy handler — which forces declaring every MIME
// type up front and therefore the placeholder PNG. Chromium and Firefox accept a
// write made after the remote clipboard has been fetched, so they write only
// the real representation.
const isWebKit =
  typeof navigator !== "undefined" && /Apple/i.test(navigator.vendor ?? "");

export type ClipboardReadResult =
  | { mime: "text/plain"; text: string }
  | { mime: "image/png"; base64: string }
  | { mime: "empty" };

export type ClipboardWritePayload =
  | { mime: "text/plain"; text: string }
  | { mime: "image/png"; base64: string };

type ClipboardToastAction = { label: string; onClick: () => void };

// A desktop clipboard change is copied to the local clipboard only if this
// viewer had input this recently: a copy made with a button or menu in the
// desktop lands milliseconds after the click, while an agent's or another
// viewer's copy must not overwrite the clipboard of someone not using it.
const DESKTOP_COPY_INPUT_WINDOW_MS = 10_000;

async function clipboardWrite(payload: ClipboardWritePayload): Promise<void> {
  // Prefer the direct Async Clipboard API. It works both in a top-level tab and
  // in a cross-origin iframe when the embedding host delegates clipboard-write
  // via allow="clipboard-write" (as HelixOS does). The parent postMessage bridge
  // is only a fallback for hosts where navigator.clipboard is blocked — notably
  // the macOS Wails app, whose WKWebView blocks navigator.clipboard in iframes
  // even with a user gesture and answers via NSPasteboard instead.
  if (navigator.clipboard) {
    try {
      if (payload.mime === "image/png") {
        if (navigator.clipboard.write && typeof ClipboardItem !== "undefined") {
          const blob = new Blob([base64ToBytes(payload.base64)], {
            type: "image/png",
          });
          await navigator.clipboard.write([
            new ClipboardItem({ "image/png": blob }),
          ]);
          return;
        }
        // No image support in this browser — fall through to the bridge (if any).
      } else {
        await navigator.clipboard.writeText(payload.text);
        return;
      }
    } catch (err) {
      // Blocked (e.g. WKWebView in the Wails app) — fall through to the bridge.
      console.warn(
        "[Clipboard] direct write failed, trying parent bridge:",
        err,
      );
    }
  }
  if (isInIframe) {
    if (payload.mime === "image/png") {
      window.parent.postMessage(
        {
          type: "helix-clipboard-write",
          mime: "image/png",
          base64: payload.base64,
        },
        "*",
      );
    } else {
      // Include `mime` for new parents and `text` for old ones.
      window.parent.postMessage(
        {
          type: "helix-clipboard-write",
          mime: "text/plain",
          text: payload.text,
        },
        "*",
      );
    }
    return;
  }
  throw new Error("No clipboard write mechanism available");
}

function clipboardReadAny(): Promise<ClipboardReadResult> {
  // Prefer the direct Async Clipboard API. In a cross-origin iframe it works when
  // the host delegates clipboard-read via allow="clipboard-read" (HelixOS) and
  // the read runs under a user gesture (the paste-keystroke handler). Only when
  // the direct API is unavailable or blocked (the macOS Wails app) do we fall
  // back to the parent postMessage bridge, which answers via NSPasteboard.
  //
  // `null` from readViaNavigator means "unavailable/blocked — try the bridge".
  // A resolved {mime:"empty"} means the direct read worked but found nothing,
  // which we trust as-is (no bridge round-trip, so no 2s hang in HelixOS).
  const readViaNavigator = async (): Promise<ClipboardReadResult | null> => {
    if (!navigator.clipboard) return null;
    if (navigator.clipboard.read) {
      try {
        const items = await navigator.clipboard.read();
        if (items.length === 0) return { mime: "empty" };
        const item = items[0];
        // Prefer non-empty text/plain over image/png. A text copy from the remote
        // leaves a 1x1 placeholder image/png alongside the text (see
        // PLACEHOLDER_PNG_BASE64); checking image first would paste the
        // transparent pixel instead of the text. Genuine image copies carry an
        // empty text/plain, so they still fall through to image.
        if (item.types.includes("text/plain")) {
          const blob = await item.getType("text/plain");
          const text = await blob.text();
          if (text) return { mime: "text/plain", text };
        }
        if (item.types.includes("image/png")) {
          const blob = await item.getType("image/png");
          const buf = await blob.arrayBuffer();
          const base64 = btoa(String.fromCharCode(...new Uint8Array(buf)));
          return { mime: "image/png", base64 };
        }
        return { mime: "empty" };
      } catch {
        return null; // blocked — signal caller to try the bridge
      }
    }
    if (navigator.clipboard.readText) {
      try {
        const text = await navigator.clipboard.readText();
        return text ? { mime: "text/plain", text } : { mime: "empty" };
      } catch {
        return null;
      }
    }
    return null;
  };

  const readViaBridge = (): Promise<ClipboardReadResult> => {
    if (!isInIframe) return Promise.resolve({ mime: "empty" });
    return new Promise((resolve) => {
      const id = Math.random().toString(36).slice(2);
      const handler = (event: MessageEvent) => {
        if (
          event.data?.type === "helix-clipboard-response" &&
          event.data.id === id
        ) {
          window.removeEventListener("message", handler);
          const mime = event.data.mime as string | undefined;
          // Prefer non-empty text/plain over image/png for parity with the
          // navigator.clipboard.read() branch. Includes old-parent responses
          // that lacked `mime` entirely.
          if (typeof event.data.text === "string" && event.data.text) {
            resolve({ mime: "text/plain", text: event.data.text });
          } else if (
            mime === "image/png" &&
            typeof event.data.base64 === "string"
          ) {
            resolve({ mime: "image/png", base64: event.data.base64 });
          } else {
            resolve({ mime: "empty" });
          }
        }
      };
      window.addEventListener("message", handler);
      window.parent.postMessage({ type: "helix-clipboard-read", id }, "*");
      // Timeout after 2s to avoid hanging
      setTimeout(() => {
        window.removeEventListener("message", handler);
        resolve({ mime: "empty" });
      }, 2000);
    });
  };

  return readViaNavigator().then((result) =>
    result === null ? readViaBridge() : result,
  );
}

function base64ToBytes(base64: string): Uint8Array<ArrayBuffer> {
  const binary = atob(base64);
  // Allocate the ArrayBuffer explicitly so the resulting Uint8Array is
  // typed as Uint8Array<ArrayBuffer>, which the Blob constructor accepts.
  // (The default `new Uint8Array(length)` overload also returns this type,
  // but pinning the return annotation prevents it from widening to the
  // generic Uint8Array<ArrayBufferLike>, which Blob rejects in TS 5.7+.)
  const buffer = new ArrayBuffer(binary.length);
  const bytes = new Uint8Array(buffer);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

function hashClipboardData(d: TypesClipboardData | null | undefined): string {
  if (!d || !d.type || !d.data) return "";
  // type + length + first 64 chars is unique enough for "did the clipboard
  // change since I last polled it" purposes without copying megabytes.
  return `${d.type}:${d.data.length}:${d.data.substring(0, 64)}`;
}

// Returns a stable UUID for a given sessionId in this browser tab.
// Stored in sessionStorage so it survives component remounts but differs across tabs.
function getOrCreateStreamUUID(sessionId: string): string {
  const storageKey = `helix-stream-uuid-${sessionId}`;
  let id = sessionStorage.getItem(storageKey);
  if (!id) {
    id = uuidv4();
    sessionStorage.setItem(storageKey, id);
  }
  return id;
}

/**
 * DesktopStreamViewer - Native React component for desktop streaming
 *
 * This component provides video streaming from remote desktop sandboxes.
 *
 * Architecture:
 * - Uses WebSocket for video streaming and input
 * - WebSocketStream class manages the connection
 * - StreamInput handles mouse/keyboard/gamepad/touch
 * - Screenshot mode available as low-bandwidth fallback
 */
const DesktopStreamViewer: React.FC<DesktopStreamViewerProps> = ({
  sessionId,
  sandboxId,
  hostId = 0,
  appId = 1,
  onConnectionChange,
  onError,
  onClientIdCalculated,
  width = 1920,
  height = 1080,
  fps = 60,
  className = "",
  suppressOverlay = false,
  wakeSignal = 0,
}) => {
  const lightTheme = useLightTheme();
  const canvasRef = useRef<HTMLCanvasElement | null>(null); // Canvas for WebSocket video mode
  // Bumped to swap in a fresh <canvas> when its GPU context is unrecoverable.
  const [canvasGeneration, setCanvasGeneration] = useState(0);
  const containerRef = useRef<HTMLDivElement>(null);
  const hiddenInputRef = useRef<HTMLInputElement>(null); // Hidden input for iOS/iPad virtual keyboard
  const streamRef = useRef<WebSocketStream | null>(null); // WebSocket stream instance
  const connectGenerationRef = useRef(0); // Invalidates async setup when disconnecting or reconnecting
  const retryAttemptRef = useRef(0); // Use ref to avoid closure issues
  const retryTimeoutRef = useRef<NodeJS.Timeout | null>(null); // AlreadyStreaming retry timeout
  const retryIntervalRef = useRef<ReturnType<typeof setInterval> | null>(null); // AlreadyStreaming countdown interval
  const previousLobbyIdRef = useRef<string | undefined>(undefined); // Track lobby changes
  const isExplicitlyClosingRef = useRef(false); // Track explicit close to prevent spurious "Reconnecting..." state
  const pendingReconnectTimeoutRef = useRef<NodeJS.Timeout | null>(null); // Cancel pending reconnects to prevent duplicate streams
  const manualReconnectAttemptsRef = useRef(0); // Track manual reconnect attempts to prevent infinite loops

  // Stable UUID for this browser tab + session combination.
  // Survives component remounts (stored in sessionStorage) but differs across tabs.
  // The backend uses this to deduplicate clients on reconnect — same UUID = same viewer tab.
  const componentInstanceIdRef = useRef<string>(getOrCreateStreamUUID(sessionId));
  const sessionIdRef = useRef<string>(sessionId);
  useEffect(() => {
    sessionIdRef.current = sessionId;
  }, [sessionId]);

  const [isConnecting, setIsConnecting] = useState(false);
  const [isConnected, setIsConnected] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState("Initializing...");
  const [reconnectClicked, setReconnectClicked] = useState(false); // Immediate feedback when button clicked
  const [isVisible, setIsVisible] = useState(false); // Track if component is visible (for deferred connection)
  const [isFullscreen, setIsFullscreen] = useState(false);
  const [cursorPosition, setCursorPosition] = useState({ x: 0, y: 0 });
  // Ref for direct DOM cursor updates (bypasses React for smooth 60fps cursor movement)
  const cursorPositionRef = useRef({ x: 0, y: 0 });
  const trackpadCursorRef = useRef<HTMLDivElement>(null);
  const [hasMouseMoved, setHasMouseMoved] = useState(false);
  const [isMouseOverCanvas, setIsMouseOverCanvas] = useState(false); // Track if mouse is over canvas for cursor visibility
  // Client-side cursor rendering state
  // Initialize with null/default to show native system pointer until server sends cursor
  const [cursorImage, setCursorImage] = useState<CursorImageData | null>(null);
  const [cursorCssName, setCursorCssName] = useState<string | null>("default"); // CSS cursor name fallback (GNOME headless)
  // Refs for cursor type (avoids stale closures in setTimeout callbacks)
  const cursorCssNameRef = useRef<string | null>("default");
  const cursorImageRef = useRef<CursorImageData | null>(null);
  const [cursorVisible, setCursorVisible] = useState(true);
  // Multi-player cursor state
  const [selfUser, setSelfUser] = useState<RemoteUserInfo | null>(null);
  const [selfClientId, setSelfClientId] = useState<number | null>(null);
  // Ref to track selfClientId synchronously (avoids stale closure in event handlers)
  const selfClientIdRef = useRef<number | null>(null);
  const [remoteUsers, setRemoteUsers] = useState<Map<number, RemoteUserInfo>>(
    new Map(),
  );
  const [remoteCursors, setRemoteCursors] = useState<
    Map<number, RemoteCursorPosition>
  >(new Map());
  const [agentCursor, setAgentCursor] = useState<AgentCursorInfo | null>(null);
  const [remoteTouches, setRemoteTouches] = useState<
    Map<string, RemoteTouchInfo>
  >(new Map());
  const [retryCountdown, setRetryCountdown] = useState<number | null>(null);
  const [retryAttemptDisplay, setRetryAttemptDisplay] = useState(0);
  const [showStats, setShowStats] = useState(false);
  const [requestedBitrate, setRequestedBitrate] = useState<number>(10); // Mbps (from backend config)
  const [userBitrate, setUserBitrate] = useState<number | null>(null); // User-selected bitrate (overrides backend)
  const [bitrateMenuAnchor, setBitrateMenuAnchor] =
    useState<null | HTMLElement>(null);
  const manualBitrateSelectionTimeRef = useRef<number>(0); // Track when user manually selected bitrate (20s cooldown before auto-reduce)
  // Bandwidth recommendation state - instead of auto-switching, we show a recommendation popup
  const [bitrateRecommendation, setBitrateRecommendation] = useState<{
    type: "decrease" | "increase" | "screenshot";
    targetBitrate: number;
    reason: string;
    frameDrift?: number; // Current frame drift for decrease recommendations
    measuredThroughput?: number; // Measured throughput for increase recommendations
  } | null>(null);
  const [canvasDisplaySize, setCanvasDisplaySize] = useState<{
    width: number;
    height: number;
  } | null>(null);
  const [containerSize, setContainerSize] = useState<{
    width: number;
    height: number;
  } | null>(null);
  const [isHighLatency, setIsHighLatency] = useState(false); // Show warning when RTT > 150ms
  const [isThrottled, setIsThrottled] = useState(false); // Show warning when input throttling is active
  const [debugKeyEvent, setDebugKeyEvent] = useState<string | null>(null); // Debug: show last key event for iPad troubleshooting
  const [debugThrottleRatio, setDebugThrottleRatio] = useState<number | null>(
    null,
  ); // Debug override for throttle ratio
  // Two-finger gesture debug info for trackpad mode (updated during gestures)
  const [twoFingerDebug, setTwoFingerDebug] = useState<{
    gestureType: "undecided" | "pinch" | "scroll";
    distanceChange: number;
    centerMovement: number;
    lastScrollDelta: { dx: number; dy: number };
  } | null>(null);
  // Connection debug log for iPad (no devtools) - shows recent connection events
  const [connectionLog, setConnectionLog] = useState<
    Array<{ time: string; msg: string }>
  >([]);
  const addConnectionLog = useCallback((msg: string) => {
    const time = new Date().toLocaleTimeString();
    console.log(`[DesktopStreamViewer] ${msg}`);
    // Keep last 49 entries so the user can grab Stats-for-Nerds → Log and have
    // ~5+ reconnect cycles of context for debugging. Display caps height + scrolls.
    setConnectionLog((prev) => [...prev.slice(-49), { time, msg }]);
  }, []);

  // Shared retry logic for AlreadyStreaming errors.
  // Both the stream event handler and catch handler use identical backoff.
  const scheduleAlreadyStreamingRetry = useCallback((logPrefix: string, onRetry: () => void) => {
    setIsConnecting(false);
    retryAttemptRef.current += 1;
    const nextAttempt = retryAttemptRef.current;
    const baseDelay = Math.min(Math.pow(2, nextAttempt), 30);
    const retryDelaySeconds = baseDelay * (0.5 + Math.random() * 0.5);

    console.warn(
      `[DesktopStreamViewer] ${logPrefix} (attempt ${nextAttempt}), will retry in ${retryDelaySeconds.toFixed(1)} seconds...`,
    );

    setRetryAttemptDisplay(nextAttempt);
    setRetryCountdown(retryDelaySeconds);

    if (retryIntervalRef.current) clearInterval(retryIntervalRef.current);
    if (retryTimeoutRef.current) clearTimeout(retryTimeoutRef.current);

    retryIntervalRef.current = setInterval(() => {
      setRetryCountdown((prev) => {
        if (prev === null || prev <= 1) {
          if (retryIntervalRef.current) clearInterval(retryIntervalRef.current);
          retryIntervalRef.current = null;
          return null;
        }
        return prev - 1;
      });
    }, 1000);

    retryTimeoutRef.current = setTimeout(() => {
      retryTimeoutRef.current = null;
      console.log(`[DesktopStreamViewer] ${logPrefix} - retrying now (attempt ${nextAttempt})`);
      setRetryCountdown(null);
      onRetry();
    }, retryDelaySeconds * 1000);
  }, []);

  // Reset all reconnect retry bookkeeping to a clean slate.
  // Shared by the successful-connection path and the session-wake path so both
  // give subsequent reconnects a full retry budget.
  const resetRetryState = useCallback(() => {
    retryAttemptRef.current = 0;
    manualReconnectAttemptsRef.current = 0;
    setRetryAttemptDisplay(0);
    setRetryCountdown(null);
    if (retryIntervalRef.current) {
      clearInterval(retryIntervalRef.current);
      retryIntervalRef.current = null;
    }
    if (retryTimeoutRef.current) {
      clearTimeout(retryTimeoutRef.current);
      retryTimeoutRef.current = null;
    }
  }, []);

  // Quality mode: video or screenshot-based fallback
  // - 'video': 60fps video over WebSocket (default)
  // - 'screenshot': Screenshot-based polling (for low bandwidth)
  const [qualityMode, setQualityMode] = useState<QualityMode>("video"); // Default to WebSocket video
  const [isOnFallback, setIsOnFallback] = useState(false); // True when in screenshot mode
  const [modeSwitchCooldown, setModeSwitchCooldown] = useState(false); // Prevent rapid mode switching

  // Touch input mode: 'direct' (touch-to-click) or 'trackpad' (relative movement like a laptop trackpad)
  // - 'direct': Touch position = cursor position (default for desktop UIs)
  // - 'trackpad': Drag finger = move cursor relatively, tap = click, double-tap-drag = drag (better for mobile)
  const [touchMode, setTouchMode] = useState<"direct" | "trackpad">("direct");
  // Virtual keyboard height - used to shrink content when iOS/Android keyboard is open
  const [keyboardHeight, setKeyboardHeight] = useState(0);
  // Track if device has touch capability (only show touch mode toggle on touch devices)
  const [hasTouchCapability, setHasTouchCapability] = useState(false);
  // Touch tracking refs for trackpad mode gestures
  const lastTouchPosRef = useRef<{ x: number; y: number } | null>(null);
  const twoFingerStartYRef = useRef<number | null>(null);
  // Double-tap-and-drag gesture detection
  const lastTapTimeRef = useRef<number>(0);
  const touchStartTimeRef = useRef<number>(0); // Track when touch started (for tap vs drag detection)
  const touchMovedRef = useRef<boolean>(false); // Track if finger moved significantly during touch
  const lastTouchEndTimeRef = useRef<number>(0); // Track when last touch ended (to suppress synthetic mouse events)
  const [isDragging, setIsDragging] = useState(false); // True when in double-tap-drag mode (mouse button held)
  const pendingClickTimeoutRef = useRef<NodeJS.Timeout | null>(null); // Pending single-tap click (for double-tap detection)
  // Trackpad mode constants
  // Sensitivity: lower = more precise, less sensitive. 1.0 = 1:1 movement.
  // Mac trackpads typically use ~0.5-0.8 base sensitivity with acceleration.
  const TRACKPAD_CURSOR_SENSITIVITY = 0.8; // Base multiplier for cursor movement (reduced from 1.5)
  const DOUBLE_TAP_THRESHOLD_MS = 300; // Max time between taps for double-tap
  const TAP_MAX_DURATION_MS = 400; // Max touch duration to be considered a tap (increased from 200 for mobile)
  const TAP_MAX_MOVEMENT_PX = 15; // Max finger movement to be considered a tap (increased for touch screens)

  // Mouse button constants (X11/evdev standard: 1=left, 2=middle, 3=right)
  const MOUSE_BUTTON_LEFT = 1;
  const MOUSE_BUTTON_MIDDLE = 2;
  const MOUSE_BUTTON_RIGHT = 3;

  // Pinch-to-zoom state for mobile/tablet
  const [zoomLevel, setZoomLevel] = useState(1); // 1 = no zoom, 2 = 2x zoom, etc.
  const [panOffset, setPanOffset] = useState({ x: 0, y: 0 }); // Pan offset when zoomed
  const pinchStartDistanceRef = useRef<number | null>(null); // Distance between fingers at pinch start
  const pinchStartZoomRef = useRef<number>(1); // Zoom level at pinch start
  const pinchCenterRef = useRef<{ x: number; y: number } | null>(null); // Center point of pinch
  const lastPinchCenterRef = useRef<{ x: number; y: number } | null>(null); // For panning while zoomed
  const twoFingerGestureTypeRef = useRef<"undecided" | "pinch" | "scroll">(
    "undecided",
  ); // Track gesture type
  // Debug info for two-finger gestures (displayed in stats panel)
  const twoFingerDebugRef = useRef<{
    gestureType: "undecided" | "pinch" | "scroll";
    distanceChange: number;
    centerMovement: number;
    lastScrollDelta: { dx: number; dy: number };
  }>({
    gestureType: "undecided",
    distanceChange: 0,
    centerMovement: 0,
    lastScrollDelta: { dx: 0, dy: 0 },
  });
  const PINCH_VS_SCROLL_THRESHOLD = 50; // Pixels of distance change to classify as pinch vs scroll (increased for better scroll detection)
  const SCROLL_SENSITIVITY = 2.0; // Multiplier for scroll speed
  const MIN_ZOOM = 1; // Minimum zoom (no zoom out beyond 1:1)
  const MAX_ZOOM = 5; // Maximum zoom level

  // Edge-pan constants for auto-panning when cursor reaches viewport edge while zoomed
  const EDGE_PAN_ZONE_PX = 20; // Distance from edge to trigger panning
  const EDGE_PAN_SPEED = 8; // Max pixels per frame to pan
  const edgePanAnimationRef = useRef<number | null>(null); // Track edge-pan animation frame

  // iOS detection for video element fullscreen (iOS Safari doesn't support requestFullscreen on divs)
  const [isIOS, setIsIOS] = useState(false);
  // iOS custom fullscreen mode (not native video fullscreen - our custom overlay with full interaction)
  const [isIOSFullscreen, setIsIOSFullscreen] = useState(false);

  // Insecure context detection - WebCodecs requires HTTPS or localhost
  // When user sets chrome://flags/#unsafely-treat-insecure-origin-as-secure,
  // window.isSecureContext returns true even on HTTP - trust it!
  const isInsecureContext = React.useMemo(() => {
    // If browser supports isSecureContext, trust it completely
    // This correctly detects when the chrome flag is set
    if (typeof window.isSecureContext !== "undefined") {
      return !window.isSecureContext;
    }
    // Fallback for very old browsers: check protocol and hostname
    const protocol = window.location.protocol;
    const hostname = window.location.hostname;
    const isHttps = protocol === "https:";
    const isLocalhost =
      hostname === "localhost" ||
      hostname === "127.0.0.1" ||
      hostname === "::1";
    return !isHttps && !isLocalhost;
  }, []);

  // Toolbar icon sizes - larger on touch devices for easier tapping
  const toolbarIconSize = hasTouchCapability ? "medium" : "small";
  const toolbarFontSize = hasTouchCapability ? "medium" : "small";

  // Screenshot-based low-quality mode state
  const [screenshotUrl, setScreenshotUrl] = useState<string | null>(null);
  const screenshotIntervalRef = useRef<NodeJS.Timeout | null>(null);
  // Track whether we're waiting for first screenshot after entering screenshot mode
  // This is used to hide the loading overlay - using a ref instead of checking screenshotUrl
  // to avoid race conditions when switching modes rapidly
  const waitingForFirstScreenshotRef = useRef(false);
  // Adaptive JPEG quality control - targets 2 FPS (500ms max per frame)
  const [screenshotQuality, setScreenshotQuality] = useState(70); // JPEG quality 10-90
  const [screenshotFps, setScreenshotFps] = useState(0); // Current FPS for display
  const screenshotQualityRef = useRef(70); // Ref for use in async callback

  const [stats, setStats] = useState<StreamStats | null>(null);

  // Chart history for visualizing adaptive bitrate behavior (60 seconds of data)
  // Uses refs to persist across reconnects - only reset when component unmounts
  const CHART_HISTORY_LENGTH = 60;
  const throughputHistoryRef = useRef<number[]>([]);
  const rttHistoryRef = useRef<number[]>([]);
  const bitrateHistoryRef = useRef<number[]>([]);
  const frameDriftHistoryRef = useRef<number[]>([]);
  // Events: track when and why bitrate changed (for chart annotations)
  const chartEventsRef = useRef<
    Array<{
      index: number;
      type: "reduce" | "increase" | "reconnect" | "rtt_spike" | "saturation";
      reason: string;
    }>
  >([]);
  const [chartUpdateTrigger, setChartUpdateTrigger] = useState(0); // Force re-render when refs change
  const [showCharts, setShowCharts] = useState(false);

  // Register video stream with global context when connected in video mode
  // This allows other components (like screenshot thumbnails) to slow their polling
  const { registerStream } = useVideoStream();
  useEffect(() => {
    if (isConnected && qualityMode === "video") {
      const unregister = registerStream();
      return unregister;
    }
  }, [isConnected, qualityMode, registerStream]);

  // Helper to add chart event
  const addChartEvent = useCallback(
    (
      type: "reduce" | "increase" | "reconnect" | "rtt_spike" | "saturation",
      reason: string,
    ) => {
      const index = throughputHistoryRef.current.length;
      chartEventsRef.current.push({ index, type, reason });
      // Keep only events within the visible window
      const minIndex = Math.max(0, index - CHART_HISTORY_LENGTH);
      chartEventsRef.current = chartEventsRef.current.filter(
        (e) => e.index >= minIndex,
      );
    },
    [],
  );

  // Clipboard toast state
  const [clipboardToast, setClipboardToast] = useState<{
    message: string;
    type: "success" | "error";
    visible: boolean;
    action?: ClipboardToastAction;
  }>({ message: "", type: "success", visible: false });

  // Video start timeout - detect GStreamer pipeline failures that cause hangs
  const videoStartTimeoutRef = useRef<NodeJS.Timeout | null>(null);
  const VIDEO_START_TIMEOUT_MS = 15000; // 15 seconds to start video after connection
  const clipboardToastTimeoutRef = useRef<NodeJS.Timeout | null>(null);
  // Auto-dismiss timeout for bitrate recommendation banner
  const bitrateRecommendationTimeoutRef = useRef<NodeJS.Timeout | null>(null);
  const BITRATE_RECOMMENDATION_DISMISS_MS = 15000; // 15 seconds before auto-dismiss

  // STREAM REGISTRY: Track all active streaming connections for debugging
  // This helps catch bugs where we accidentally have multiple streams active
  //
  // The streaming architecture has these connection types:
  // - 'websocket-stream': WebSocketStream instance (provides input)
  // - 'websocket-video-enabled': WS video is enabled on the WebSocket stream
  // - 'screenshot-polling': Screenshot HTTP polling for video (used with websocket-stream for input)
  //
  // Valid combinations:
  // - [websocket-stream, websocket-video-enabled] - WebSocket video mode
  // - [websocket-stream, screenshot-polling] - WebSocket + screenshots mode
  //
  const activeConnectionsRef = useRef<ActiveConnection[]>([]);
  const [activeConnectionsDisplay, setActiveConnectionsDisplay] = useState<
    ActiveConnection[]
  >([]);

  // Helper to generate unique stream ID
  const generateStreamId = useCallback(() => {
    return `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
  }, []);

  // Validate that current connections are in a valid state
  const validateConnectionState = useCallback(() => {
    const connections = activeConnectionsRef.current;
    const types = connections.map((c) => c.type);

    // Check for invalid combinations
    const hasWebSocket = types.includes("websocket-stream");
    const hasWsVideo = types.includes("websocket-video-enabled");
    const hasScreenshot = types.includes("screenshot-polling");

    const videoSourceCount = [hasWsVideo, hasScreenshot].filter(Boolean).length;

    // Invalid: multiple video sources
    if (videoSourceCount > 1) {
      console.error(
        "[StreamRegistry] INVALID: Multiple video sources active!",
        types,
      );
      return false;
    }

    // Invalid: video source without transport
    if ((hasWsVideo || hasScreenshot) && !hasWebSocket) {
      console.error(
        "[StreamRegistry] INVALID: Video source without WebSocket transport!",
        types,
      );
      return false;
    }

    return true;
  }, []);

  // Register a new connection
  const registerConnection = useCallback(
    (type: ActiveConnection["type"]): string => {
      const id = generateStreamId();
      const connection: ActiveConnection = { id, type, createdAt: Date.now() };
      activeConnectionsRef.current.push(connection);
      setActiveConnectionsDisplay([...activeConnectionsRef.current]);

      console.log(`[StreamRegistry] Registered: ${type}:${id}`);
      validateConnectionState();
      return id;
    },
    [generateStreamId, validateConnectionState],
  );

  // Unregister a connection
  const unregisterConnection = useCallback((id: string) => {
    const before = activeConnectionsRef.current.length;
    const removed = activeConnectionsRef.current.find((c) => c.id === id);
    activeConnectionsRef.current = activeConnectionsRef.current.filter(
      (c) => c.id !== id,
    );
    setActiveConnectionsDisplay([...activeConnectionsRef.current]);
    const after = activeConnectionsRef.current.length;
    if (before !== after && removed) {
      console.log(
        `[StreamRegistry] Unregistered: ${removed.type}:${id} (${before} → ${after} active)`,
      );
    }
  }, []);

  // Clear all connections (used on disconnect)
  const clearAllConnections = useCallback(() => {
    if (activeConnectionsRef.current.length > 0) {
      console.log(
        `[StreamRegistry] Clearing all: ${activeConnectionsRef.current.map((c) => c.type).join(", ")}`,
      );
      activeConnectionsRef.current = [];
      setActiveConnectionsDisplay([]);
    }
  }, []);

  // Track IDs of current connections for cleanup
  const currentWebSocketStreamIdRef = useRef<string | null>(null);
  const currentWebSocketVideoIdRef = useRef<string | null>(null);
  const currentScreenshotVideoIdRef = useRef<string | null>(null);

  // Show clipboard toast notification
  const showClipboardToast = useCallback(
    (
      message: string,
      type: "success" | "error",
      action?: ClipboardToastAction,
    ) => {
      // Clear any existing timeout
      if (clipboardToastTimeoutRef.current) {
        clearTimeout(clipboardToastTimeoutRef.current);
      }

      setClipboardToast({ message, type, visible: true, action });

      // Auto-hide after delay (longer for errors so user can read the reason,
      // and for actions so there is time to click)
      const hideDelay = action ? 10000 : type === "error" ? 4000 : 2000;
      clipboardToastTimeoutRef.current = setTimeout(() => {
        setClipboardToast((prev) => ({ ...prev, visible: false }));
      }, hideDelay);
    },
    [],
  );
  const lastBytesRef = useRef<{ bytes: number; timestamp: number } | null>(
    null,
  );

  const helixApi = useApi();

  // Copies made inside the desktop with a button or menu (not Ctrl+C in the
  // viewer, which the key handler below fetches itself) are announced by the
  // bridge as clipboardChanged events and copied to the local clipboard here.
  const lastViewerInputRef = useRef(0);
  const copyInFlightRef = useRef(false);
  const lastSyncedClipboardHashRef = useRef("");
  const clipboardSyncRunningRef = useRef(false);
  const clipboardResyncRef = useRef(false);

  const syncDesktopClipboardOnce = async () => {
    const sessionId = sessionIdRef.current;
    if (!sessionId || copyInFlightRef.current || !document.hasFocus()) return;
    if (Date.now() - lastViewerInputRef.current > DESKTOP_COPY_INPUT_WINDOW_MS) {
      return;
    }
    const { data } = await helixApi
      .getApiClient()
      .v1ExternalAgentsClipboardDetail(sessionId);
    const hash = hashClipboardData(data);
    if (!hash || hash === lastSyncedClipboardHashRef.current) return;
    const kind = data.type === "image" ? "image" : "text";
    const payload: ClipboardWritePayload =
      data.type === "image"
        ? { mime: "image/png", base64: data.data! }
        : { mime: "text/plain", text: data.data! };
    try {
      await clipboardWrite(payload);
      lastSyncedClipboardHashRef.current = hash;
      showClipboardToast(`Copied ${kind} from desktop`, "success");
    } catch (err) {
      // Safari, and Firefox outside its user-activation window, only write
      // the clipboard from a click.
      console.warn("[Clipboard] desktop copy needs a click to sync:", err);
      showClipboardToast(`Desktop copied ${kind}`, "success", {
        label: "Copy",
        onClick: () => {
          clipboardWrite(payload)
            .then(() => {
              lastSyncedClipboardHashRef.current = hash;
              showClipboardToast(`Copied ${kind}`, "success");
            })
            .catch(() =>
              showClipboardToast("Local clipboard blocked", "error"),
            );
        },
      });
    }
  };

  // Mutter announces one copy as several owner changes in a burst; run one
  // sync at a time and repeat once if more arrived meanwhile.
  const syncDesktopClipboard = async () => {
    if (clipboardSyncRunningRef.current) {
      clipboardResyncRef.current = true;
      return;
    }
    clipboardSyncRunningRef.current = true;
    try {
      do {
        clipboardResyncRef.current = false;
        await syncDesktopClipboardOnce();
      } while (clipboardResyncRef.current);
    } catch (err) {
      console.warn("[Clipboard] desktop clipboard sync failed:", err);
    } finally {
      clipboardSyncRunningRef.current = false;
    }
  };
  const syncDesktopClipboardRef = useRef(syncDesktopClipboard);
  syncDesktopClipboardRef.current = syncDesktopClipboard;
  const account = useAccount();

  // Connect to stream
  const connect = useCallback(async () => {
    const connectGeneration = ++connectGenerationRef.current;
    const isCurrentConnect = () =>
      connectGenerationRef.current === connectGeneration;

    // CRITICAL: Close any existing stream FIRST to prevent duplicate streams
    // This is a belt-and-suspenders check - reconnect() should have called disconnect(),
    // but this ensures we never have two streams active at once even if connect() is
    // called directly or there's a race condition
    if (streamRef.current) {
      addConnectionLog("connect() called while stream still alive — closing it first");
      console.log(
        "[DesktopStreamViewer] Closing existing stream before creating new one",
      );
      try {
        if (streamRef.current instanceof WebSocketStream) {
          streamRef.current.close();
        } else {
          // Fallback: close WebSocket directly
          if ((streamRef.current as any).ws) {
            (streamRef.current as any).ws.close();
          }
          if ((streamRef.current as any).peer) {
            (streamRef.current as any).peer.close();
          }
        }
      } catch (err) {
        console.warn(
          "[DesktopStreamViewer] Error closing existing stream:",
          err,
        );
      }
      streamRef.current = null;
    }

    // Clear all connection registrations from previous connection
    clearAllConnections();
    currentWebSocketStreamIdRef.current = null;
    currentWebSocketVideoIdRef.current = null;
    currentScreenshotVideoIdRef.current = null;

    // Reset explicit close flag - we're starting a new connection
    isExplicitlyClosingRef.current = false;

    // componentInstanceIdRef is generated once per component instance (in useRef initializer).
    // It must NOT be regenerated on reconnect — the backend uses it to deduplicate clients
    // and evict stale connections from the same viewer tab.

    setIsConnecting(true);
    setError(null);
    setStatus("Connecting to streaming server...");

    try {
      const apiClient = helixApi.getApiClient();

      // App ID is not used for WebSocket mode - we connect directly to the container
      let actualAppId = appId;

      // API object for WebSocketStream
      // Note: With BFF pattern, auth is handled via HttpOnly session cookies
      // WebSocket connections automatically include cookies for same-origin requests
      const api = {
        host_url: `/api/v1`,
        credentials: "", // Not used - auth via cookies
      };

      // Get streaming bitrate: user-selected > backend config > resolution-based default
      // Default: 10 Mbps for 4K, 5 Mbps for 1080p and below
      const defaultBitrateKbps = getDefaultBitrateForResolution(width, height);
      let streamingBitrateMbps = defaultBitrateKbps / 1000;

      if (userBitrate !== null) {
        // User explicitly selected a bitrate - use it
        streamingBitrateMbps = userBitrate;
        console.log(
          `[DesktopStreamViewer] Using user-selected bitrate: ${streamingBitrateMbps} Mbps`,
        );
      } else {
        // Try to get from backend config
        try {
          const configResponse = await apiClient.v1ConfigList();
          if (!isCurrentConnect()) return;
          const configData = configResponse.data as typeof configResponse.data & { streaming_bitrate_mbps?: number };
          if (configData.streaming_bitrate_mbps) {
            streamingBitrateMbps = configData.streaming_bitrate_mbps;
            console.log(
              `[DesktopStreamViewer] Using configured bitrate: ${streamingBitrateMbps} Mbps`,
            );
          }
        } catch (err) {
          if (!isCurrentConnect()) return;
          console.warn(
            "[DesktopStreamViewer] Failed to fetch streaming bitrate config, using default:",
            err,
          );
        }
      }

      // Store for stats display
      setRequestedBitrate(streamingBitrateMbps);

      // Get default stream settings and customize
      const settings = defaultStreamSettings();
      settings.videoSize = "custom";
      settings.videoSizeCustom = { width, height }; // Use configured resolution from props
      settings.bitrate = streamingBitrateMbps * 1000; // Convert to kbps - Configured bitrate (P-frames more efficient than all I-frames)
      settings.packetSize = 1024;
      settings.fps = fps; // Use configured fps from props
      settings.videoSampleQueueSize = 50; // Queue size for 1080p60 streaming
      settings.audioSampleQueueSize = 20;
      settings.playAudioLocal = false; // Audio is controlled via setAudioEnabled control message

      // Check for videoMode URL param to switch between capture pipelines
      // Usage: ?videoMode=native or ?videoMode=zerocopy
      const urlParams = new URLSearchParams(window.location.search);
      const videoModeParam = urlParams.get("videoMode");
      if (
        videoModeParam === "native" ||
        videoModeParam === "zerocopy" ||
        videoModeParam === "shm"
      ) {
        settings.videoMode = videoModeParam;
        console.log(
          "[DesktopStreamViewer] Using videoMode from URL param:",
          videoModeParam,
        );
      }

      // Detect browser codec support using WebCodecs
      console.log(
        "[DesktopStreamViewer] Detecting WebCodecs supported codecs...",
      );
      const supportedFormats = await getWebCodecsSupportedVideoFormats();
      if (!isCurrentConnect()) return;
      console.log(
        "[DesktopStreamViewer] WebCodecs supported formats:",
        supportedFormats,
      );

      // Create WebSocketStream instance
      console.log("[DesktopStreamViewer] Creating WebSocketStream", {
        hostId,
        actualAppId,
        sessionId,
        qualityMode,
      });

      const streamSettings = { ...settings };

      if (qualityMode === "screenshot") {
        console.log(
          "[DesktopStreamViewer] Screenshot mode: WebSocket for input + screenshot overlay",
        );
      } else {
        console.log(
          "[DesktopStreamViewer] Video mode: WebSocket for video and input",
        );
      }

      const stream = new WebSocketStream(
        api,
        hostId,
        actualAppId,
        streamSettings,
        supportedFormats,
        [width, height],
        sessionId,
        componentInstanceIdRef.current, // clientUniqueId — enables server-side deduplication on reconnect
        account.user?.name, // userName for multi-player presence
        undefined, // avatarUrl
      );

      // Set canvas for WebSocket stream rendering
      if (canvasRef.current) {
        if (qualityMode !== "screenshot") {
          // Video mode: stream renders frames to canvas
          stream.setCanvas(canvasRef.current);
        } else {
          // Screenshot mode: stream is only used for input, not video rendering
          // But we still need to set canvas dimensions for proper mouse coordinate mapping
          canvasRef.current.width = 1920;
          canvasRef.current.height = 1080;
        }
      }

      streamRef.current = stream;

      // Video start timeout - if video doesn't start within 15 seconds of the
      // last sign of progress, the GStreamer pipeline likely failed. This catches
      // GStreamer errors like resolution mismatches that cause silent hangs.
      // The server's "videoStarting" status re-arms it: a slow start that is
      // still reporting progress is not a failure.
      const armVideoStartTimeout = () => {
        if (videoStartTimeoutRef.current) {
          clearTimeout(videoStartTimeoutRef.current);
        }
        videoStartTimeoutRef.current = setTimeout(() => {
          console.error(
            "[DesktopStreamViewer] Video start timeout - GStreamer pipeline may have failed",
          );
          setError(
            "Video stream failed to start. This can happen if the server is overloaded, or if your browser suspended the connection (common on mobile devices to save power). Try refreshing the page or clicking the Restart button.",
          );
          setIsConnecting(false);
          setIsConnected(false);
          onConnectionChange?.(false);
        }, VIDEO_START_TIMEOUT_MS);
      };

      // Listen for stream events
      stream.addInfoListener((event: any) => {
        if (stream !== streamRef.current) return;
        const data = event.detail;

        if (data.type === "connected") {
          // A reconnect gets a new server-side client ID and cannot receive the
          // old connection's leave event while it is offline.
          setRemoteUsers(new Map());
          setRemoteCursors(new Map());
          setRemoteTouches(new Map());
          setSelfUser(null);
          setSelfClientId(null);
          selfClientIdRef.current = null;
          // WebSocket opened - show initializing status (still waiting for connectionComplete)
          addConnectionLog("WebSocket opened");
          setStatus("Initializing stream...");
        } else if (data.type === "streamInit") {
          // Stream parameters received - decoding about to start
          setStatus("Starting video decoder...");
        } else if (data.type === "connectionComplete") {
          addConnectionLog("Connection complete");
          setIsConnected(true);
          hasEverConnectedRef.current = true; // Mark first successful connection
          setError(null); // Clear any previous errors on successful connection
          // NOTE: retry counters are deliberately NOT reset here. A completed
          // handshake is not a working stream — the 45-hour reconnect storm ran
          // entirely on connections that reached this point and then delivered no
          // video. resetRetryState() now happens on "videoStarted" below.
          onConnectionChange?.(true);

          // Register WebSocket stream connection
          if (currentWebSocketStreamIdRef.current) {
            unregisterConnection(currentWebSocketStreamIdRef.current);
          }
          currentWebSocketStreamIdRef.current =
            registerConnection("websocket-stream");

          armVideoStartTimeout();

          // Keep overlay visible until video/screenshot actually arrives
          // - 'video' mode: wait for videoStarted event (first WS keyframe)
          // - 'screenshot' mode: wait for first screenshot (handled in screenshot polling)
          if (qualityMode === "screenshot") {
            setStatus("Waiting for screenshot...");
            // Mark that we're waiting for first screenshot - this is checked by the
            // screenshot polling effect to know when to hide the loading overlay
            waitingForFirstScreenshotRef.current = true;
            // CRITICAL: Disable video on server when starting in screenshot mode
            // This prevents the server from sending video frames we can't render
            console.log(
              "[DesktopStreamViewer] Starting in screenshot mode - disabling WS video",
            );
            stream.setVideoEnabled(false);
          } else {
            setStatus("Waiting for video...");
          }
          // isConnecting stays true until video/screenshot arrives
        } else if (data.type === "videoStarting") {
          // The desktop is up and its video pipeline is still being built —
          // over a minute on a loaded host. Say so instead of an error.
          if (stream !== streamRef.current) return;
          if (qualityMode !== "screenshot") {
            setStatus(
              `Starting video… (${Math.round(data.elapsedMs / 1000)}s)`,
            );
          }
          if (videoStartTimeoutRef.current) {
            armVideoStartTimeout();
          }
        } else if (data.type === "videoStarted") {
          // First keyframe received and being decoded - video is now visible.
          // This — frames actually arriving — is the only evidence the stream
          // works, so this is where the retry budget is refunded.
          console.log(
            "[DesktopStreamViewer] Video started - hiding connecting overlay",
          );
          resetRetryState();
          // Clear video start timeout - video arrived successfully
          if (videoStartTimeoutRef.current) {
            clearTimeout(videoStartTimeoutRef.current);
            videoStartTimeoutRef.current = null;
          }
          // Register WebSocket video enabled (unregister any previous)
          if (currentWebSocketVideoIdRef.current) {
            unregisterConnection(currentWebSocketVideoIdRef.current);
          }
          currentWebSocketVideoIdRef.current = registerConnection(
            "websocket-video-enabled",
          );
          setIsConnecting(false);
          setStatus("Streaming active");
        } else if (data.type === "gaveUp") {
          // Terminal: the stream client has stopped connecting. Show a real error
          // with the Retry affordance instead of an endless "Reconnecting…".
          addConnectionLog(`Gave up after ${data.attempts} attempts`);
          console.error(
            `[DesktopStreamViewer] Stream gave up after ${data.attempts} attempts`,
          );
          setError(
            "Could not start the video stream. The desktop may be out of GPU capacity, or still starting up. Click Restart to try again.",
          );
          setIsConnecting(false);
          setIsConnected(false);
          setStatus("Connection failed");
          onConnectionChange?.(false);
        } else if (data.type === "renderStalled") {
          // Frames are arriving and decoding but nothing is reaching the canvas.
          // Nothing else watches this window, so without it the user just sees a
          // black rectangle indefinitely. Reuses the gaveUp error surface.
          addConnectionLog(
            `Render stalled ${Math.round(data.stalledMs / 1000)}s (${data.reason})`,
          );
          console.error(
            `[DesktopStreamViewer] Render stalled (${data.reason}) after ${data.stalledMs}ms`,
          );
          if (data.reason === "contextLost") {
            // The renderer already asked the browser to restore and got nowhere,
            // so this context is not coming back. Swap in a fresh canvas element —
            // the only way to obtain a working context again.
            setCanvasGeneration((g) => g + 1);
          }
          setError(
            data.reason === "contextLost"
              ? "The browser dropped the graphics context. Recovering the video stream…"
              : "The video stream is connected but no picture is being drawn. Reconnect to restore the video stream.",
          );
          setIsConnecting(false);
          setStatus("Video stalled");
        } else if (data.type === "renderRecovered") {
          addConnectionLog("Render recovered");
          setError(null);
          setStatus("Streaming active");
        } else if (data.type === "reconnectDeferred") {
          addConnectionLog(`Reconnect deferred (${data.reason})`);
          setStatus("Paused (tab in background)");
        } else if (data.type === "error") {
          // Ignore errors during explicit close (e.g., bitrate change, mode switch)
          // These are expected and should not show error UI
          if (isExplicitlyClosingRef.current) {
            console.log(
              "[DesktopStreamViewer] Ignoring error during explicit close:",
              data.message,
            );
            return;
          }

          const errorMsg = data.message || "Stream error";
          addConnectionLog(`Error: ${errorMsg}`);

          // Check if error is AlreadyStreaming - retry instead of permanent failure
          if (
            errorMsg.includes("AlreadyStreaming") ||
            errorMsg.includes("already streaming")
          ) {
            scheduleAlreadyStreamingRetry(
              "AlreadyStreaming error from stream",
              () => reconnectRef.current(1000, "Reconnecting..."),
            );
            return;
          }

          // Permanent error - not AlreadyStreaming
          setError(errorMsg);
          setIsConnected(false); // Important: mark as disconnected on error
          setIsConnecting(false);
          retryAttemptRef.current = 0; // Reset retry counter on different error
          setRetryAttemptDisplay(0);
          onError?.(errorMsg);
        } else if (data.type === "connectionStatus") {
          setIsConnected(data.status === "Connected");
        } else if (data.type === "connectionTerminated") {
          setError(`Stream terminated (code: ${data.errorCode})`);
          setIsConnected(false);
        } else if (data.type === "stageStarting") {
          setStatus(data.stage);
        } else if (data.type === "disconnected") {
          // WebSocket disconnected
          // IMPORTANT: Only handle if this event is from the CURRENT stream.
          // The OLD stream's close event fires asynchronously and may arrive after
          // a NEW stream has been created. Ignore events from old streams.
          if (stream !== streamRef.current) {
            console.log(
              "[DesktopStreamViewer] Ignoring disconnected from old stream",
            );
            return;
          }

          console.log("[DesktopStreamViewer] Stream disconnected");
          setIsConnected(false);
          onConnectionChange?.(false);

          // Server-initiated supersede: a newer connection from this same tab is
          // already taking over. Don't flash "Reconnecting…" — the new stream
          // will drive isConnected back to true momentarily.
          if (data.superseded) {
            addConnectionLog("Disconnected (superseded by server)");
            console.log(
              "[DesktopStreamViewer] Disconnected because superseded by server",
            );
            return;
          }

          // If explicitly closed (unmount, HMR, user-initiated disconnect), show Disconnected overlay
          // Otherwise, WebSocketStream will auto-reconnect, so show "Reconnecting..." state
          if (isExplicitlyClosingRef.current) {
            addConnectionLog("Disconnected (explicit)");
            console.log(
              "[DesktopStreamViewer] Explicit close - showing Disconnected overlay",
            );
            setIsConnecting(false);
            setStatus("Disconnected");
          } else {
            addConnectionLog(
              `Disconnected unexpectedly (code: ${data.code || "unknown"}${data.reason ? `, ${data.reason}` : ""})`,
            );
            console.log(
              "[DesktopStreamViewer] Unexpected disconnect - will auto-reconnect",
            );
            setIsConnecting(true);
            setStatus("Reconnecting...");
          }
        } else if (data.type === "reconnecting") {
          // Show reconnection attempt in status
          console.log(
            `[DesktopStreamViewer] Reconnecting attempt ${data.attempt}`,
          );
          setIsConnecting(true);
          setStatus(`Reconnecting (attempt ${data.attempt})...`);
        } else if (data.type === "reconnectScheduled") {
          addConnectionLog(
            `WS backoff reconnect in ${data.delayMs}ms (attempt ${data.attempt}/${data.maxAttempts})`,
          );
        } else if (data.type === "heartbeatStale") {
          addConnectionLog(
            `WS heartbeat stale (${data.elapsedMs}ms since last msg)`,
          );
        } else if (data.type === "connectionTimeout") {
          addConnectionLog(`WS open timed out after ${data.timeoutMs}ms`);
        } else if (data.type === "visibility") {
          addConnectionLog(`Page ${data.visible ? "visible" : "hidden"}`);
        } else if (data.type === "reconnectAborted") {
          // WebSocketStream refused to reconnect (this.closed was true unexpectedly)
          // IMPORTANT: Only handle if this event is from the CURRENT stream.
          // The OLD stream's close event fires asynchronously and may arrive after
          // a NEW stream has been created. Ignore events from old streams.
          if (stream !== streamRef.current) {
            console.log(
              "[DesktopStreamViewer] Ignoring reconnectAborted from old stream",
            );
            return;
          }

          console.warn(
            "[DesktopStreamViewer] Reconnect aborted by stream:",
            data.reason,
          );

          // Server-initiated supersede: a newer connection from this same tab has
          // already taken over. Do NOT manually reconnect — that just supersedes
          // the new stream and triggers the storm again. The new connection's
          // events will drive the UI from here.
          // See design/2026-05-21-stream-reconnect-storm-root-cause.md.
          if (data.superseded) {
            addConnectionLog("Superseded by server (no reconnect)");
            console.log(
              "[DesktopStreamViewer] Superseded by server — letting newer connection take over, suppressing reconnect",
            );
            return;
          }

          // If we weren't explicitly closing, this is unexpected - try to reconnect ourselves
          // But limit to 3 attempts to prevent infinite loops
          const MAX_MANUAL_RECONNECT_ATTEMPTS = 3;
          if (
            !isExplicitlyClosingRef.current &&
            manualReconnectAttemptsRef.current < MAX_MANUAL_RECONNECT_ATTEMPTS
          ) {
            manualReconnectAttemptsRef.current++;
            console.log(
              `[DesktopStreamViewer] Unexpected reconnect abort - will manually reconnect (attempt ${manualReconnectAttemptsRef.current}/${MAX_MANUAL_RECONNECT_ATTEMPTS})`,
            );
            reconnectRef.current(1000, "Reconnecting...");
          } else if (
            manualReconnectAttemptsRef.current >= MAX_MANUAL_RECONNECT_ATTEMPTS
          ) {
            // Too many manual reconnect attempts - give up and show error
            console.error(
              "[DesktopStreamViewer] Max manual reconnect attempts reached, giving up",
            );
            setError(
              "Connection failed repeatedly. Please refresh the page to try again.",
            );
            setIsConnecting(false);
            setStatus("Connection failed");
            manualReconnectAttemptsRef.current = 0; // Reset for next user-initiated reconnect
          } else {
            // We were explicitly closing, show disconnected state
            console.log(
              "[DesktopStreamViewer] Reconnect aborted during explicit close",
            );
            setIsConnecting(false);
            setStatus("Disconnected");
          }
        }
        // Cursor events
        else if (data.type === "cursorImage") {
          // Attribute cursor shape to the user who caused it
          // Use ref to avoid stale closure issues
          const currentSelfId = selfClientIdRef.current;
          const lastMover = data.lastMoverID;

          // If lastMover is set and it's NOT us, update the remote user's cursor
          if (lastMover && lastMover !== currentSelfId) {
            // Another user caused the cursor shape change - update their remote cursor
            setRemoteCursors((prev) => {
              const existing = prev.get(lastMover);
              if (existing) {
                return new Map(prev).set(lastMover, {
                  ...existing,
                  cursorImage: data.cursor,
                });
              }
              return prev;
            });
          } else {
            // It's our movement, or no tracking info (single-user mode) - update local cursor
            setCursorImage(data.cursor);
            cursorImageRef.current = data.cursor;
          }
        } else if (data.type === "cursorPosition") {
          // DON'T update cursor position from server - use locally tracked position only
          // Server position creates feedback loop + lag. Local mouse tracking is authoritative.
          // DON'T update hotspot from cursorPosition events - this can cause mismatches
          // when the server sends a hotspot for a cached cursor we don't have.
          // The hotspot should only be updated via cursorImage events which include
          // both the cursor image AND the correct hotspot together.
        } else if (data.type === "cursorName") {
          // CSS cursor name fallback when pixel capture fails (GNOME headless mode)
          // Attribute cursor shape to the user who caused it (like cursorImage)
          const currentSelfId = selfClientIdRef.current;
          const lastMover = data.lastMoverID;

          if (lastMover && lastMover !== currentSelfId) {
            // Another user caused the cursor shape change - update their remote cursor
            setRemoteCursors((prev) => {
              const existing = prev.get(lastMover);
              if (existing) {
                // Create a cursorImage-like object with just the cursorName for rendering
                return new Map(prev).set(lastMover, {
                  ...existing,
                  cursorImage: {
                    cursorId: 0,
                    hotspotX: data.hotspotX,
                    hotspotY: data.hotspotY,
                    width: 24,
                    height: 24,
                    imageUrl: "",
                    cursorName: data.cursorName,
                  },
                });
              }
              return prev;
            });
          } else {
            // It's our movement - update local cursor
            setCursorImage(null);
            setCursorCssName(data.cursorName);
            cursorImageRef.current = null;
            cursorCssNameRef.current = data.cursorName;
          }
        }
        // Multi-player cursor events
        else if (data.type === "remoteCursor") {
          setRemoteCursors((prev) => {
            const existing = prev.get(data.cursor.userId);
            // Merge with existing to preserve cursorImage (set by CursorImage events)
            const updated = {
              ...existing, // Preserve cursorImage if it exists
              ...data.cursor, // Update position, color, lastSeen
            };
            return new Map(prev).set(data.cursor.userId, updated);
          });
        } else if (data.type === "remoteUserJoined") {
          // Use ref to check selfClientId (avoids stale closure - ref was set synchronously by selfId event)
          const currentSelfClientId = selfClientIdRef.current;
          const isThisMe = data.user.userId === currentSelfClientId;
          console.log(
            "[MULTIPLAYER_DEBUG] DesktopStreamViewer remoteUserJoined:",
            {
              userId: data.user.userId,
              userName: data.user.userName,
              selfClientIdRef: currentSelfClientId,
              isThisMe,
            },
          );
          // Check if this is ourselves using the clientId from SelfId message (reliable)
          if (isThisMe) {
            console.log(
              "[MULTIPLAYER_DEBUG] This is our own user info, setting selfUser",
            );
            setSelfUser(data.user);
          }
          setRemoteUsers((prev) =>
            new Map(prev).set(data.user.userId, data.user),
          );
        } else if (data.type === "remoteUserLeft") {
          setRemoteUsers((prev) => {
            const next = new Map(prev);
            next.delete(data.userId);
            return next;
          });
          setRemoteCursors((prev) => {
            const next = new Map(prev);
            next.delete(data.userId);
            return next;
          });
        } else if (data.type === "clipboardChanged") {
          void syncDesktopClipboardRef.current();
        } else if (data.type === "agentCursor") {
          // Always update agent cursor state (visibility handled in render based on lastSeen)
          setAgentCursor(data.agent);
        } else if (data.type === "remoteTouch") {
          const touchKey = `${data.touch.userId}-${data.touch.touchId}`;
          if (
            data.touch.eventType === "end" ||
            data.touch.eventType === "cancel"
          ) {
            setRemoteTouches((prev) => {
              const next = new Map(prev);
              next.delete(touchKey);
              return next;
            });
          } else {
            setRemoteTouches((prev) => new Map(prev).set(touchKey, data.touch));
          }
        } else if (data.type === "selfId") {
          // Server tells us our assigned clientId
          // Update ref synchronously to avoid stale closure issues in subsequent event handlers
          selfClientIdRef.current = data.clientId;
          console.log(
            "[MULTIPLAYER_DEBUG] DesktopStreamViewer received selfId:",
            data.clientId,
            "ref updated synchronously",
          );
          setSelfClientId(data.clientId);
        }
      });

      setStatus("Stream connected");
    } catch (err: any) {
      if (!isCurrentConnect()) return;
      const errorMsg = err.message || "Failed to initialize stream";
      console.error("Stream connection error:", errorMsg);

      // Check if error is AlreadyStreaming - retry instead of permanent failure
      if (
        errorMsg.includes("AlreadyStreaming") ||
        errorMsg.includes("already streaming")
      ) {
        scheduleAlreadyStreamingRetry(
          "AlreadyStreaming error detected",
          () => {
            setStatus("Reconnecting...");
            setIsConnecting(true);
            connectRef.current();
          },
        );
        return;
      }

      // Permanent error - not AlreadyStreaming
      setError(errorMsg);
      setIsConnected(false); // Important: mark as disconnected on error
      setIsConnecting(false);
      retryAttemptRef.current = 0; // Reset retry counter on different error
      setRetryAttemptDisplay(0);
      onError?.(errorMsg);
    }
  }, [
    sessionId,
    hostId,
    appId,
    width,
    height,
    onConnectionChange,
    onError,
    helixApi,
    account,
    sandboxId,
    onClientIdCalculated,
    qualityMode,
    userBitrate,
  ]);

  // Disconnect
  // preserveState: if true, don't reset status/isConnecting (used during planned reconnects)
  const disconnect = useCallback(
    (preserveState = false) => {
      connectGenerationRef.current += 1;
      console.log(
        "[DesktopStreamViewer] disconnect() called, cleaning up stream resources, preserveState:",
        preserveState,
      );

      // Mark as explicitly closing to prevent 'disconnected' event from showing "Reconnecting..." UI
      isExplicitlyClosingRef.current = true;

      // Clear any pending bandwidth recommendation (stale recommendations shouldn't persist across sessions)
      setBitrateRecommendation(null);

      // Cancel any pending reconnect timeout
      if (pendingReconnectTimeoutRef.current) {
        console.log(
          "[DesktopStreamViewer] Cancelling pending reconnect timeout in disconnect",
        );
        clearTimeout(pendingReconnectTimeoutRef.current);
        pendingReconnectTimeoutRef.current = null;
      }

      // Cancel video start timeout to prevent false errors during intentional disconnect
      if (videoStartTimeoutRef.current) {
        clearTimeout(videoStartTimeoutRef.current);
        videoStartTimeoutRef.current = null;
      }

      if (streamRef.current) {
        // Properly close the stream to prevent "AlreadyStreaming" errors
        try {
          console.log("[DesktopStreamViewer] Closing WebSocketStream...");
          streamRef.current.close();
        } catch (err) {
          console.warn(
            "[DesktopStreamViewer] Error during stream cleanup:",
            err,
          );
        }

        streamRef.current = null;
        console.log("[DesktopStreamViewer] Stream reference cleared");
      } else {
        console.log("[DesktopStreamViewer] No active stream to disconnect");
      }

      setIsConnected(false);
      // Only reset status/isConnecting if not preserving state (i.e., not a planned reconnect)
      if (!preserveState) {
        setIsConnecting(false);
        setStatus("Disconnected");
      }
      setIsHighLatency(false); // Reset latency warning on disconnect
      setIsOnFallback(false); // Reset fallback state on disconnect
      setStats(null); // Clear stale stats on disconnect

      // Clear presence state - other users are no longer visible when disconnected
      setRemoteUsers(new Map());
      setRemoteCursors(new Map());
      setRemoteTouches(new Map());
      setAgentCursor(null);
      setSelfUser(null);
      setSelfClientId(null);
      selfClientIdRef.current = null;

      // Clear all connection registrations
      clearAllConnections();
      currentWebSocketStreamIdRef.current = null;
      currentWebSocketVideoIdRef.current = null;
      currentScreenshotVideoIdRef.current = null;

      console.log("[DesktopStreamViewer] disconnect() completed");
    },
    [clearAllConnections],
  );

  // Ref to connect function for use in setTimeout (avoids stale closure issues)
  const connectRef = useRef(connect);
  useEffect(() => {
    connectRef.current = connect;
  }, [connect]);

  // Reconnect with configurable delay and optional reason message
  // Default 1 second delay for fast reconnects - infrastructure is reliable now
  const reconnect = useCallback(
    (delayMs = 1000, reason?: string) => {
      addConnectionLog(
        `Component reconnect requested in ${delayMs}ms${reason ? ` (${reason})` : ""}`,
      );
      // CRITICAL: Cancel any pending reconnect to prevent duplicate streams
      // This happens when user rapidly changes bitrate or mode
      if (pendingReconnectTimeoutRef.current) {
        addConnectionLog("Cancelling previous pending reconnect");
        console.log("[DesktopStreamViewer] Cancelling pending reconnect");
        clearTimeout(pendingReconnectTimeoutRef.current);
        pendingReconnectTimeoutRef.current = null;
      }

      // Show reason IMMEDIATELY (before disconnect) to avoid flashing 'Disconnected'
      if (reason) {
        setStatus(reason);
        setIsConnecting(true);
      }

      // Disconnect but preserve our status/isConnecting state
      disconnect(true);

      // Use ref to get latest connect function when timeout fires
      // This avoids stale closure issues when state changes during the delay
      pendingReconnectTimeoutRef.current = setTimeout(() => {
        pendingReconnectTimeoutRef.current = null;
        connectRef.current();
      }, delayMs);
    },
    [disconnect, addConnectionLog],
  );

  // Ref to reconnect function for use in closures (avoids stale closure issues)
  const reconnectRef = useRef(reconnect);
  useEffect(() => {
    reconnectRef.current = reconnect;
  }, [reconnect]);

  // Session wake handling.
  // When a slept task is woken (user sends a message or clicks "Start Desktop"),
  // the reconnect retry counters may already be exhausted from earlier failed
  // attempts, so the next reconnect would hit the give-up branch and show a stale
  // error instead of connecting. The parent bumps `wakeSignal` on each wake; when it
  // changes we clear that state and kick off a fresh reconnect: resetRetryState()
  // zeroes the component counters/timers and a fresh stream (created by reconnect)
  // resets the transport reconnectAttempts to 0. `wakeSignal` starts at 0, so the
  // first render never triggers a spurious reconnect.
  const prevWakeSignalRef = useRef(wakeSignal);
  useEffect(() => {
    if (wakeSignal !== prevWakeSignalRef.current) {
      prevWakeSignalRef.current = wakeSignal;
      addConnectionLog("Session waking - resetting reconnect retry state");
      resetRetryState();
      setError(null);
      setReconnectClicked(false);
      reconnectRef.current(500, "Reconnecting...");
    }
  }, [wakeSignal, resetRetryState, addConnectionLog]);

  // Toggle fullscreen - with cross-browser support (Chrome, Safari, Firefox)
  // On iOS, uses custom CSS fullscreen since native video fullscreen doesn't support interaction
  const toggleFullscreen = useCallback(() => {
    if (!containerRef.current) return;

    const elem = containerRef.current as any;
    const doc = document as any;

    // Check current fullscreen state (including iOS custom fullscreen)
    const currentlyFullscreen = isFullscreen || isIOSFullscreen;

    // When this component is rendered inside a cross-origin iframe (e.g.
    // the Gatewaze admin embedding /embed/task/:id), the fullscreen API
    // behaves differently than in a standalone tab. Calling
    // requestFullscreen() on a deeply-nested `position: relative` div
    // makes Chrome on macOS try to enter window-level fullscreen and
    // immediately bounce back — leaving the iframe's content thinking
    // it's fullscreen but the iframe element still constrained to its
    // original rect. The reliable pattern (used by YouTube, Vimeo) is
    // to call requestFullscreen on the iframe document's ROOT element
    // (the iframe's <html>): the browser then fullscreens the iframe
    // element itself, the iframe expands to viewport size, and the
    // root element fills the iframe. The :fullscreen pseudo-class on
    // the body (added below) makes our content fill the new viewport.
    const inIframe = window.self !== window.top;
    const fullscreenTarget = inIframe ? document.documentElement : elem;

    if (!currentlyFullscreen) {
      // On iOS, use custom CSS-based fullscreen that maintains full interactivity
      // Native video fullscreen (webkitEnterFullscreen) doesn't allow touch/keyboard input
      if (isIOS) {
        console.log(
          "[Fullscreen] Using iOS custom CSS fullscreen for full interactivity",
        );
        setIsIOSFullscreen(true);
        setIsFullscreen(true);
        // Focus container for keyboard input
        containerRef.current?.focus();
        return;
      }

      // Try all fullscreen APIs in order of preference
      // Standard API (Chrome, Firefox, Edge, Safari 16.4+)
      if (fullscreenTarget.requestFullscreen) {
        fullscreenTarget.requestFullscreen().catch(() => {
          // Fallback to iOS-style CSS fullscreen if native fails
          console.log(
            "[Fullscreen] Native fullscreen failed, using CSS fallback",
          );
          setIsIOSFullscreen(true);
          setIsFullscreen(true);
        });
      }
      // Webkit (Safari, iOS Safari, iOS Chrome - all use WebKit)
      else if ((fullscreenTarget as any).webkitRequestFullscreen) {
        (fullscreenTarget as any).webkitRequestFullscreen();
      }
      // Webkit with capital S (older Android Chrome)
      else if ((fullscreenTarget as any).webkitRequestFullScreen) {
        (fullscreenTarget as any).webkitRequestFullScreen();
      }
      // Mozilla (older Firefox)
      else if ((fullscreenTarget as any).mozRequestFullScreen) {
        (fullscreenTarget as any).mozRequestFullScreen();
      }
      // MS (old IE/Edge)
      else if ((fullscreenTarget as any).msRequestFullscreen) {
        (fullscreenTarget as any).msRequestFullscreen();
      }
      // Last resort: CSS fullscreen
      else {
        console.log("[Fullscreen] No native API available, using CSS fallback");
        setIsIOSFullscreen(true);
        setIsFullscreen(true);
      }
    } else {
      // Exit fullscreen
      // If using iOS custom fullscreen, just toggle the state
      if (isIOSFullscreen) {
        setIsIOSFullscreen(false);
        setIsFullscreen(false);
        return;
      }

      // Exit native fullscreen
      if (doc.exitFullscreen) {
        doc.exitFullscreen().catch(() => {});
      } else if (doc.webkitExitFullscreen) {
        doc.webkitExitFullscreen();
      } else if (doc.webkitCancelFullScreen) {
        doc.webkitCancelFullScreen();
      } else if (doc.mozCancelFullScreen) {
        doc.mozCancelFullScreen();
      } else if (doc.msExitFullscreen) {
        doc.msExitFullscreen();
      }
    }
  }, [isFullscreen, isIOSFullscreen, isIOS]);

  // Handle fullscreen events (cross-browser support)
  useEffect(() => {
    const doc = document as any;
    const handleFullscreenChange = () => {
      const fullscreenElement =
        doc.fullscreenElement ||
        doc.webkitFullscreenElement ||
        doc.webkitCurrentFullScreenElement ||
        doc.mozFullScreenElement ||
        doc.msFullscreenElement;
      setIsFullscreen(!!fullscreenElement);
    };

    // Listen for all vendor-prefixed fullscreen change events
    document.addEventListener("fullscreenchange", handleFullscreenChange);
    document.addEventListener("webkitfullscreenchange", handleFullscreenChange);
    document.addEventListener("mozfullscreenchange", handleFullscreenChange);
    document.addEventListener("MSFullscreenChange", handleFullscreenChange);
    return () => {
      document.removeEventListener("fullscreenchange", handleFullscreenChange);
      document.removeEventListener(
        "webkitfullscreenchange",
        handleFullscreenChange,
      );
      document.removeEventListener(
        "mozfullscreenchange",
        handleFullscreenChange,
      );
      document.removeEventListener(
        "MSFullscreenChange",
        handleFullscreenChange,
      );
    };
  }, []);

  // Detect touch capability, iOS, and phone vs tablet on mount
  const [isPhone, setIsPhone] = useState(false);
  useEffect(() => {
    // Check for touch support: touchscreen or coarse pointer (touch/stylus)
    const hasTouch =
      "ontouchstart" in window ||
      navigator.maxTouchPoints > 0 ||
      window.matchMedia("(pointer: coarse)").matches;
    setHasTouchCapability(hasTouch);

    // Detect iOS (iPhone, iPad, iPod) - needed for video element fullscreen
    const iOS =
      /iPad|iPhone|iPod/.test(navigator.userAgent) ||
      (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
    setIsIOS(iOS);

    // Detect phones (iPhone or Android phone) - for virtual keyboard handling
    // Phones have narrow screens, tablets are wider
    const isIPhone = /iPhone/.test(navigator.userAgent);
    const isAndroidPhone =
      /Android/.test(navigator.userAgent) && /Mobile/.test(navigator.userAgent);
    setIsPhone(isIPhone || isAndroidPhone);
  }, []);

  // Track virtual keyboard height via visualViewport API (phones only)
  // When keyboard opens on iOS/Android phones, visualViewport.height shrinks
  // Also track viewport offset to handle zoom scenarios
  const [viewportOffset, setViewportOffset] = useState(0);
  useEffect(() => {
    if (!window.visualViewport || !isPhone) return;

    const handleResize = () => {
      const viewport = window.visualViewport;
      if (!viewport) return;

      // Calculate keyboard height accounting for zoom
      // visualViewport.height is the visible height after keyboard opens
      // We need to use scale to handle pinch-zoom scenarios
      const scale = viewport.scale || 1;
      const visibleHeight = viewport.height;

      // Keyboard height = difference between layout height and visible height
      // Account for zoom by using the scaled visible height
      const layoutHeight = window.innerHeight;
      const kbHeight = Math.max(
        0,
        Math.round((layoutHeight - visibleHeight) * scale),
      );

      // Track viewport offset (how much the viewport has scrolled due to zoom/keyboard)
      const offset = viewport.offsetTop || 0;

      setKeyboardHeight(kbHeight);
      setViewportOffset(offset);
    };

    window.visualViewport.addEventListener("resize", handleResize);
    window.visualViewport.addEventListener("scroll", handleResize);
    // Initial check
    handleResize();

    return () => {
      window.visualViewport?.removeEventListener("resize", handleResize);
      window.visualViewport?.removeEventListener("scroll", handleResize);
    };
  }, [isPhone]);

  // Auto-fullscreen on landscape rotation for actual mobile devices (phone/tablet)
  // Only triggers on real orientation change events, not window resize
  useEffect(() => {
    // Only enable for actual mobile devices, not touch-capable laptops/desktops
    // Check for mobile user agent patterns (phones and tablets)
    const isMobileDevice =
      /Android|iPhone|iPad|iPod|webOS|BlackBerry|IEMobile|Opera Mini/i.test(
        navigator.userAgent,
      ) ||
      (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1); // iPad on iOS 13+

    if (!isMobileDevice) return;

    // Only use screen.orientation API - no resize fallback (resize causes false positives)
    if (!screen.orientation) return;

    const handleOrientationChange = () => {
      const doc = document as any;
      const elem = containerRef.current as any;

      // Use screen.orientation.type for accurate detection
      const isLandscape = screen.orientation.type.startsWith("landscape");
      const fullscreenElement =
        doc.fullscreenElement ||
        doc.webkitFullscreenElement ||
        doc.webkitCurrentFullScreenElement ||
        doc.mozFullScreenElement ||
        doc.msFullscreenElement;

      if (isLandscape && !fullscreenElement && elem) {
        // Auto-enter fullscreen when rotated to landscape
        console.log(
          "[DesktopStreamViewer] Orientation changed to landscape, entering fullscreen",
        );
        // Try all fullscreen APIs
        if (elem.requestFullscreen) {
          elem.requestFullscreen().catch(() => {
            console.log(
              "[DesktopStreamViewer] Fullscreen request failed (requires user gesture)",
            );
          });
        } else if (elem.webkitRequestFullscreen) {
          elem.webkitRequestFullscreen();
        } else if (elem.webkitRequestFullScreen) {
          elem.webkitRequestFullScreen();
        } else if (elem.mozRequestFullScreen) {
          elem.mozRequestFullScreen();
        } else if (elem.msRequestFullscreen) {
          elem.msRequestFullscreen();
        }
      } else if (!isLandscape && fullscreenElement) {
        // Exit fullscreen when rotated back to portrait
        console.log(
          "[DesktopStreamViewer] Orientation changed to portrait, exiting fullscreen",
        );
        if (doc.exitFullscreen) {
          doc.exitFullscreen().catch(() => {});
        } else if (doc.webkitExitFullscreen) {
          doc.webkitExitFullscreen();
        } else if (doc.webkitCancelFullScreen) {
          doc.webkitCancelFullScreen();
        } else if (doc.mozCancelFullScreen) {
          doc.mozCancelFullScreen();
        } else if (doc.msExitFullscreen) {
          doc.msExitFullscreen();
        }
      }
    };

    screen.orientation.addEventListener("change", handleOrientationChange);

    return () => {
      screen.orientation.removeEventListener("change", handleOrientationChange);
    };
  }, []);

  // Load touch mode preference from localStorage on mount
  useEffect(() => {
    const savedTouchMode = localStorage.getItem("desktopStreamTouchMode");
    if (savedTouchMode === "trackpad" || savedTouchMode === "direct") {
      setTouchMode(savedTouchMode);
    }
  }, []);

  // Save touch mode preference to localStorage when it changes
  useEffect(() => {
    localStorage.setItem("desktopStreamTouchMode", touchMode);
  }, [touchMode]);

  // Update input config when touch mode changes
  useEffect(() => {
    const input = streamRef.current?.getInput();
    if (input) {
      // Map UI touch mode to StreamInput touchMode
      // 'direct' → 'touch' (sends direct touch events to server)
      // 'trackpad' → 'mouseRelative' (relative mouse movement, tap=click, two-finger=scroll)
      // Note: We handle double-tap-drag ourselves in the touch handlers
      const streamTouchMode =
        touchMode === "trackpad" ? "mouseRelative" : "touch";
      input.setConfig({ touchMode: streamTouchMode } as any);
      console.log(
        `[DesktopStreamViewer] Touch mode changed to ${touchMode} (stream: ${streamTouchMode})`,
      );
    }
  }, [touchMode]);

  // Initialize cursor position at center of stream when entering trackpad mode on touch devices
  // Also re-initialize when stream connects (canvas may not exist until connected)
  useEffect(() => {
    if (
      touchMode === "trackpad" &&
      hasTouchCapability &&
      isConnected &&
      containerRef.current
    ) {
      const containerRect = containerRef.current.getBoundingClientRect();
      // Get stream rect from the canvas or video element
      const streamRect = containerRef.current
        .querySelector("canvas, video")
        ?.getBoundingClientRect();
      if (streamRect && streamRect.width > 0 && streamRect.height > 0) {
        // Position cursor at center of stream
        const centerX = streamRect.x - containerRect.x + streamRect.width / 2;
        const centerY = streamRect.y - containerRect.y + streamRect.height / 2;
        setCursorPosition({ x: centerX, y: centerY });
        cursorPositionRef.current = { x: centerX, y: centerY };
        // Update DOM directly for immediate visual feedback
        if (trackpadCursorRef.current) {
          trackpadCursorRef.current.style.transform = `translate(${centerX}px, ${centerY}px)`;
        }
        // Mark as moved so cursor is visible
        setHasMouseMoved(true);
        console.log(
          `[DesktopStreamViewer] Initialized trackpad cursor at center: (${centerX.toFixed(0)}, ${centerY.toFixed(0)})`,
        );
      }
    }
  }, [touchMode, hasTouchCapability, isConnected]);

  // Track previous quality mode for hot-switching
  const previousQualityModeRef = useRef<"video" | "screenshot">(qualityMode);

  // Hot-switch between quality modes without reconnecting
  // - 'video': Video over WebSocket
  // - 'screenshot': Screenshot polling (separate HTTP requests)
  useEffect(() => {
    if (previousQualityModeRef.current === qualityMode) return;

    const prevMode = previousQualityModeRef.current;
    const newMode = qualityMode;
    console.log(
      "[DesktopStreamViewer] Quality mode changed from",
      prevMode,
      "to",
      newMode,
    );
    previousQualityModeRef.current = newMode;

    // Update fallback state immediately for UI feedback
    setIsOnFallback(newMode === "screenshot");

    // Only hot-switch if connected with WebSocket stream
    if (!isConnected || !streamRef.current) {
      console.log("[DesktopStreamViewer] Not connected, skipping hot-switch");
      return;
    }

    const wsStream = streamRef.current;

    // Teardown previous mode
    if (prevMode === "video") {
      // Disable WS video when switching to screenshot mode
      console.log(
        "[DesktopStreamViewer] Disabling WS video for quality mode switch",
      );
      wsStream.setVideoEnabled(false);
      // Unregister WebSocket video connection
      if (currentWebSocketVideoIdRef.current) {
        unregisterConnection(currentWebSocketVideoIdRef.current);
        currentWebSocketVideoIdRef.current = null;
      }
    }
    // 'screenshot' mode: screenshot polling will auto-stop via shouldPollScreenshots becoming false

    // Setup new mode
    if (newMode === "video") {
      // Enable WS video
      console.log("[DesktopStreamViewer] Enabling WS video for video mode");
      // Show loading overlay while waiting for first video frame
      // The videoStarted event will hide it (handler already exists for initial connection)
      setIsConnecting(true);
      setStatus("Switching to video stream...");
      wsStream.setVideoEnabled(true);
      if (canvasRef.current) {
        wsStream.setCanvas(canvasRef.current);
      }
    } else if (newMode === "screenshot") {
      // Disable WS video for screenshot mode
      console.log(
        "[DesktopStreamViewer] Disabling WS video for screenshot mode",
      );
      setIsConnecting(true);
      setStatus("Switching to screenshots...");
      waitingForFirstScreenshotRef.current = true;
      wsStream.setVideoEnabled(false);
    }
  }, [qualityMode, isConnected, sessionId]);

  // NOTE: We only support WebSocket video + screenshots (no alternative transport modes)

  // Track previous user bitrate for reconnection
  // Initialize to a sentinel value (-1) to distinguish "not yet set" from "set to null"
  const previousUserBitrateRef = useRef<number | null | undefined>(undefined);

  // Reconnect when user bitrate changes (user selected new bitrate or adaptive reduction)
  // IMPORTANT: Skip reconnect during INITIAL connection only (before first successful connection)
  // The initial bandwidth probe sets userBitrate BEFORE calling connect(), so we must not
  // trigger a reconnect on that first bitrate change or we'll get double-connections
  // NOTE: No function dependencies to avoid re-running when connect/reconnect identities change
  useEffect(() => {
    // Skip on first render (previousUserBitrateRef is undefined)
    if (previousUserBitrateRef.current === undefined) {
      previousUserBitrateRef.current = userBitrate;
      return;
    }
    // Skip if we're in the INITIAL connection (started connecting but never connected yet)
    // hasConnectedRef = true means we've started connecting
    // hasEverConnectedRef = false means we've never successfully connected
    // This distinguishes initial connection from reconnection after a drop
    if (hasConnectedRef.current && !hasEverConnectedRef.current) {
      // Only log once per bitrate change, not on every re-render
      if (previousUserBitrateRef.current !== userBitrate) {
        console.log(
          "[DesktopStreamViewer] Skipping bitrate-change reconnect (initial connection in progress)",
        );
      }
      previousUserBitrateRef.current = userBitrate;
      return;
    }
    // Reconnect if bitrate actually changed (including from null to a value)
    if (previousUserBitrateRef.current !== userBitrate) {
      const prevBitrate = previousUserBitrateRef.current;
      console.log(
        "[DesktopStreamViewer] Bitrate changed from",
        prevBitrate,
        "to",
        userBitrate,
      );

      // Build informative status so user knows WHY we're reconnecting
      const reason =
        userBitrate !== null
          ? `Connecting at ${userBitrate} Mbps...`
          : "Reconnecting...";

      // Use reconnectRef to get the latest reconnect function (avoids stale closure)
      reconnectRef.current(1000, reason);
    }
    previousUserBitrateRef.current = userBitrate;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [userBitrate]); // Only trigger on bitrate changes, not on reconnect/isConnected changes

  // Detect lobby changes and reconnect (for test script restart scenarios)
  useEffect(() => {
    if (
      sandboxId &&
      previousLobbyIdRef.current &&
      previousLobbyIdRef.current !== sandboxId
    ) {
      console.log(
        "[DesktopStreamViewer] Lobby changed from",
        previousLobbyIdRef.current,
        "to",
        sandboxId,
      );
      console.log(
        "[DesktopStreamViewer] Disconnecting old stream and reconnecting to new lobby",
      );
      // Use reconnectRef to get the latest reconnect function (avoids stale closure)
      reconnectRef.current(1000, "Reconnecting to new lobby...");
    }
    previousLobbyIdRef.current = sandboxId;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sandboxId]); // Only trigger on lobby changes

  // Initial bandwidth probe - runs BEFORE session exists to determine optimal starting bitrate
  // Uses /api/v1/bandwidth-probe which only requires auth (no session ownership)
  // Returns measured throughput in Mbps (0 on failure)
  const runInitialBandwidthProbe = useCallback(async (): Promise<number> => {
    console.log(
      `[AdaptiveBitrate] Running INITIAL bandwidth probe (before session creation)...`,
    );

    try {
      // Fire parallel requests to fill the TCP pipe (same logic as session probe)
      const probeCount = 5;
      const probeSize = 524288; // 512KB per request (max 2MB for initial probe on server)
      const startTime = performance.now();

      const probePromises = Array.from({ length: probeCount }, (_, i) =>
        fetch(`/api/v1/bandwidth-probe?size=${probeSize}`)
          .then((response) => {
            if (!response.ok) {
              console.warn(
                `[AdaptiveBitrate] Initial probe request ${i + 1} failed: ${response.status}`,
              );
              return 0;
            }
            return response.arrayBuffer().then((buf) => buf.byteLength);
          })
          .catch((err) => {
            console.warn(
              `[AdaptiveBitrate] Initial probe request ${i + 1} error:`,
              err,
            );
            return 0;
          }),
      );

      const sizes = await Promise.all(probePromises);
      const totalBytes = sizes.reduce((a, b) => a + b, 0);

      const elapsedMs = performance.now() - startTime;
      const elapsedSec = elapsedMs / 1000;
      const throughputMbps = (totalBytes * 8) / (1000000 * elapsedSec);

      console.log(
        `[AdaptiveBitrate] Initial probe complete: ${(totalBytes / 1024).toFixed(0)} KB in ${elapsedMs.toFixed(0)}ms = ${throughputMbps.toFixed(1)} Mbps`,
      );

      return throughputMbps;
    } catch (err) {
      console.warn("[AdaptiveBitrate] Initial probe failed:", err);
      return 0;
    }
  }, []);

  // Calculate optimal bitrate from measured throughput (with 25% headroom + extra pessimism)
  // We go down one notch from what we could theoretically support to be conservative
  const calculateOptimalBitrate = useCallback(
    (throughputMbps: number): number => {
      const BITRATE_OPTIONS = [5, 10, 20, 40, 80];
      const maxSustainableBitrate = throughputMbps / 1.25;

      // Find highest bitrate option that fits
      let optimalIndex = 0;
      for (let i = BITRATE_OPTIONS.length - 1; i >= 0; i--) {
        if (BITRATE_OPTIONS[i] <= maxSustainableBitrate) {
          optimalIndex = i;
          break;
        }
      }

      // Be more pessimistic: go down one notch since quality difference is minimal
      // and we'd rather start low and recommend increasing than start high and have stuttering
      const pessimisticIndex = Math.max(0, optimalIndex - 1);
      return BITRATE_OPTIONS[pessimisticIndex];
    },
    [],
  );

  // Auto-connect when sandboxId becomes available AND component is visible
  // sandboxId is fetched asynchronously from session data, so it's undefined on initial render
  // If we connect before it's available, we use the wrong app_id (apps mode instead of lobbies mode)
  // NEW: Wait for visibility before connecting (saves bandwidth when component not in view)
  // NEW: Probe bandwidth FIRST, then connect at optimal bitrate (avoids reconnect on startup)
  const hasConnectedRef = useRef(false);
  const hasEverConnectedRef = useRef(false); // True after first successful connection (distinguishes initial vs reconnect)
  useEffect(() => {
    // Only auto-connect once
    if (hasConnectedRef.current) return;

    // Wait for auth context to initialize before attempting connection
    // This prevents "Not authenticated" errors during hot reload when auth state isn't loaded yet
    if (!account.initialized) {
      console.log(
        "[DesktopStreamViewer] Waiting for auth context to initialize...",
      );
      return;
    }

    // Wait for component to become visible before connecting
    // This prevents wasting bandwidth on hidden tabs/components
    if (!isVisible) {
      console.log(
        "[DesktopStreamViewer] Waiting for component to become visible before connecting...",
      );
      return;
    }

    // WebSocketStream connects directly via /api/v1/external-agents/{sessionId}/ws/stream
    // Lower encoder latency and more consistent frame pacing outweigh quality benefits
    hasConnectedRef.current = true;
    setIsConnecting(true);
    // Use resolution-based default: 10 Mbps for 4K, 5 Mbps for 1080p and below
    const defaultBitrate = getDefaultBitrateForResolution(width, height) / 1000;
    console.log(
      `[DesktopStreamViewer] Auto-connecting at ${defaultBitrate} Mbps for ${width}x${height}`,
    );
    setUserBitrate(defaultBitrate);
    setRequestedBitrate(defaultBitrate);
    addConnectionLog(
      `Auto-connecting at ${defaultBitrate} Mbps for ${width}x${height}`,
    );
    connect();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sandboxId, sessionId, isVisible, width, height, account.initialized]); // Only trigger on props and visibility, not on function identity changes

  // Cleanup on unmount
  useEffect(() => {
    addConnectionLog("Component mounted");
    console.log(
      "[DesktopStreamViewer] Component mounted, setting up cleanup handler",
    );
    return () => {
      // No addConnectionLog here — the component is unmounting so the log
      // state will be discarded immediately. Console only.
      console.log(
        "[DesktopStreamViewer] Component unmounting, calling disconnect()",
      );
      // Clean up retry timers to prevent state updates on unmounted component
      if (retryTimeoutRef.current) clearTimeout(retryTimeoutRef.current);
      if (retryIntervalRef.current) clearInterval(retryIntervalRef.current);
      disconnect();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []); // Only run on mount/unmount

  // iOS Safari fix: Force reconnect when page becomes visible
  // iOS Safari can suspend WebSockets without properly closing them, leaving the stream black
  // NOTE: Uses reconnectRef to avoid re-registering this listener every time the reconnect
  // function changes (which happens on bitrate/connect changes). Without this, each
  // reconnect function change would remove+add the listener, and on iPad the rapid
  // re-registration caused reconnect storms.
  // NOTE: We previously had a visibility change handler here that checked
  // ws.readyState === CLOSED when the page became visible and forced a reconnect.
  // This was REMOVED because it caused reconnect loops:
  //
  // WebSocketStream already handles page visibility changes internally:
  //   1. Its heartbeat resets lastMessageTime on visibility change (line 2119)
  //   2. Its onClose handler auto-reconnects with exponential backoff
  //   3. iOS Safari JS suspension is handled by skipping stale detection when hidden
  //
  // The component-level visibility check would see a CLOSED WebSocket during
  // WebSocketStream's internal reconnect backoff, create a brand new stream,
  // and cancel the pending backoff — causing a reconnect loop.

  // iOS Safari frame stall detection
  // iOS Safari can silently break the VideoDecoder without triggering error callbacks,
  // leaving the canvas black while React still thinks we're connected.
  // This health check monitors decoder state and forces reconnection if decoder crashes.
  const FRAME_STALL_THRESHOLD_MS = 5000; // 5 seconds without WS data = stall, trigger reconnect
  const FRAME_STALL_CHECK_INTERVAL_MS = 3000; // Check every 3 seconds
  const DECODER_CRASH_RECONNECT_COOLDOWN_MS = 10000; // Don't reconnect more than once per 10 seconds
  const lastDecoderCrashReconnectRef = useRef<number>(0);
  // Frame health check: monitors WebSocket data flow and decoder state.
  // Uses reconnectRef to avoid restarting the interval every time the reconnect
  // function changes. Without this, bitrate changes would clear+restart the interval,
  // creating parallel health check timers that all trigger reconnects independently.
  useEffect(() => {
    // Only run health check in video mode when connected
    if (!isConnected || qualityMode === "screenshot" || isConnecting) {
      return;
    }

    const checkFrameHealth = () => {
      const stream = streamRef.current;
      if (!stream || !(stream instanceof WebSocketStream)) return;

      // NOTE: We intentionally do NOT check ws.readyState === CLOSED here.
      // WebSocketStream has its own onClose handler with exponential backoff
      // reconnection (1s, 2s, 4s, 8s... up to 30s, max 10 attempts).
      // If we detect CLOSED here and call reconnect(), we create a BRAND NEW
      // WebSocketStream, which:
      //   1. Kills the pending internal reconnect (stream.close() cancels it)
      //   2. Resets the backoff counter to 0
      //   3. Creates a new pipeline on the backend
      // This causes the reconnect loop: health check fires every 3s, sees CLOSED
      // during backoff wait, creates new stream, repeat. Each cycle leaks GPU memory.
      //
      // Instead, this health check ONLY detects:
      //   - Decoder crash (state=closed) — needs full reconnect
      //   - Stale connection (WS appears OPEN but no data) — WebSocketStream's
      //     10s heartbeat might be too slow, so we catch it at 5s

      // Check decoder health
      const stats = stream.getStats();

      // Check decoder state - if closed, decoder crashed and we need to reconnect
      const decoderState = (stats as any).decoderState;
      if (decoderState === "closed") {
        const now = Date.now();
        const timeSinceLastCrashReconnect =
          now - lastDecoderCrashReconnectRef.current;

        if (timeSinceLastCrashReconnect < DECODER_CRASH_RECONNECT_COOLDOWN_MS) {
          // Still in cooldown, don't spam reconnects
          console.log(
            `[DesktopStreamViewer] Decoder closed but in cooldown (${Math.round(timeSinceLastCrashReconnect / 1000)}s ago)`,
          );
          return;
        }

        const crashMsg = `Decoder crashed (state=closed)`;
        console.log(`[DesktopStreamViewer] ${crashMsg}, forcing reconnect`);
        addConnectionLog(crashMsg);
        lastDecoderCrashReconnectRef.current = now;
        reconnectRef.current(500, "Reconnecting (decoder crashed)...");
        return;
      }

      // Check WebSocket data flow instead of frame renders - static screens have no frame output but connection is fine
      const lastWsMessageTime = (stats as any).lastWsMessageTime || 0;
      const timeSinceWsData =
        lastWsMessageTime > 0 ? Date.now() - lastWsMessageTime : 0;

      // Reconnect if WebSocket data has stopped flowing (real connection issue)
      // With keepalive enabled (500ms), we should always receive messages on static screens
      if (lastWsMessageTime > 0 && timeSinceWsData > FRAME_STALL_THRESHOLD_MS) {
        const now = Date.now();
        const timeSinceLastCrashReconnect =
          now - lastDecoderCrashReconnectRef.current;

        if (timeSinceLastCrashReconnect < DECODER_CRASH_RECONNECT_COOLDOWN_MS) {
          // Still in cooldown, don't spam reconnects
          console.log(
            `[DesktopStreamViewer] WS data stall but in cooldown (${Math.round(timeSinceLastCrashReconnect / 1000)}s ago)`,
          );
          return;
        }

        const stallMsg = `WS data stall: ${Math.round(timeSinceWsData)}ms since last message`;
        console.log(`[DesktopStreamViewer] ${stallMsg}, forcing reconnect`);
        addConnectionLog(stallMsg);
        lastDecoderCrashReconnectRef.current = now;
        reconnectRef.current(500, "Reconnecting (connection stalled)...");
        return;
      }
    };

    const intervalId = setInterval(
      checkFrameHealth,
      FRAME_STALL_CHECK_INTERVAL_MS,
    );
    return () => clearInterval(intervalId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isConnected, qualityMode, isConnecting]);

  // NOTE: We intentionally do NOT auto-focus the container when stream connects.
  // Auto-focusing steals focus from wherever the user was (e.g., typing in a text field)
  // and causes keyboard shortcuts like Cmd+C to be intercepted by the viewer.
  // The user must explicitly click on the viewer to focus it for keyboard input.

  // Reset reconnectClicked when isConnecting becomes true (connection attempt has started)
  // This provides immediate button feedback: click → disable → wait for isConnecting
  useEffect(() => {
    if (isConnecting) {
      setReconnectClicked(false);
    }
  }, [isConnecting]);

  // Screenshot polling for screenshot mode (low-bandwidth fallback)
  // Targets 2 FPS minimum (500ms max per frame)
  // Dynamically adjusts JPEG quality based on fetch time
  const shouldPollScreenshots = qualityMode === "screenshot";

  // Notify server to pause/resume video based on quality mode
  // - 'video': WS video enabled (main video source)
  // - 'screenshot': WS video disabled (screenshots are the video source)
  useEffect(() => {
    const stream = streamRef.current;
    if (!stream || !(stream instanceof WebSocketStream) || !isConnected) {
      return;
    }

    // Control video streaming based on quality mode
    if (qualityMode === "screenshot") {
      console.log("[DesktopStreamViewer] Screenshot mode - disabling WS video");
      stream.setVideoEnabled(false);
    } else if (qualityMode === "video") {
      console.log("[DesktopStreamViewer] Video mode - enabling WS video");
      stream.setVideoEnabled(true);
    }
  }, [qualityMode, isConnected]);

  // Auto-dismiss bitrate recommendation after a fixed duration
  useEffect(() => {
    if (!bitrateRecommendation) {
      // Clear any pending timeout when recommendation is dismissed
      if (bitrateRecommendationTimeoutRef.current) {
        clearTimeout(bitrateRecommendationTimeoutRef.current);
        bitrateRecommendationTimeoutRef.current = null;
      }
      return;
    }

    // Set up auto-dismiss timeout
    bitrateRecommendationTimeoutRef.current = setTimeout(() => {
      console.log(
        "[DesktopStreamViewer] Auto-dismissing bitrate recommendation after timeout",
      );
      setBitrateRecommendation(null);
      bitrateRecommendationTimeoutRef.current = null;
    }, BITRATE_RECOMMENDATION_DISMISS_MS);

    return () => {
      if (bitrateRecommendationTimeoutRef.current) {
        clearTimeout(bitrateRecommendationTimeoutRef.current);
        bitrateRecommendationTimeoutRef.current = null;
      }
    };
  }, [bitrateRecommendation]);

  useEffect(() => {
    // Only poll screenshots when needed
    if (!shouldPollScreenshots || !isConnected || !sessionId) {
      // Clean up old screenshot URL when exiting screenshot mode
      if (screenshotUrl) {
        URL.revokeObjectURL(screenshotUrl);
        setScreenshotUrl(null);
      }
      // Reset quality to default when exiting
      screenshotQualityRef.current = 70;
      setScreenshotQuality(70);
      setScreenshotFps(0);
      return;
    }

    console.log("[DesktopStreamViewer] Starting screenshot polling (low mode)");

    // Register screenshot polling connection
    if (currentScreenshotVideoIdRef.current) {
      unregisterConnection(currentScreenshotVideoIdRef.current);
    }
    const screenshotId = registerConnection("screenshot-polling");
    currentScreenshotVideoIdRef.current = screenshotId;

    let isPolling = true;
    let lastFrameTime = Date.now();
    let frameCount = 0;
    let fpsStartTime = Date.now();

    const fetchScreenshot = async () => {
      if (!isPolling) return;

      const startTime = Date.now();
      const currentQuality = screenshotQualityRef.current;

      try {
        // Pass quality parameter to screenshot endpoint
        // include_cursor=false because the frontend renders its own cursor overlay
        // based on cursor metadata from the video stream
        const endpoint = `/api/v1/external-agents/${sessionId}/screenshot?format=jpeg&quality=${currentQuality}&include_cursor=false`;
        const response = await fetch(endpoint);

        if (!response.ok) {
          console.warn(
            "[DesktopStreamViewer] Screenshot fetch failed:",
            response.status,
          );
          // Schedule next fetch after a short delay on error
          if (isPolling) setTimeout(fetchScreenshot, 200);
          return;
        }

        const blob = await response.blob();
        const fetchTime = Date.now() - startTime;
        const newUrl = URL.createObjectURL(blob);

        // Update FPS counter
        frameCount++;
        const elapsedSinceStart = Date.now() - fpsStartTime;
        if (elapsedSinceStart >= 1000) {
          const fps = frameCount / (elapsedSinceStart / 1000);
          setScreenshotFps(Math.round(fps * 10) / 10);
          frameCount = 0;
          fpsStartTime = Date.now();
        }

        // Adaptive quality control: target 500ms max per frame (2 FPS minimum)
        // - If fetch took > 500ms: decrease quality to speed up (min 10)
        // - If fetch took < 300ms: increase quality for better image (max 90)
        // - Between 300-500ms: keep current quality (sweet spot)
        let newQuality = currentQuality;
        if (fetchTime > 500) {
          // Too slow - decrease quality aggressively
          newQuality = Math.max(10, currentQuality - 10);
          console.log(
            `[Screenshot] Slow fetch (${fetchTime}ms), decreasing quality: ${currentQuality} → ${newQuality}`,
          );
        } else if (fetchTime < 300 && currentQuality < 90) {
          // Fast enough - increase quality slightly
          newQuality = Math.min(90, currentQuality + 5);
          // Only log quality increases occasionally to reduce spam
          if (newQuality % 10 === 0) {
            console.log(
              `[Screenshot] Fast fetch (${fetchTime}ms), increasing quality: ${currentQuality} → ${newQuality}`,
            );
          }
        }

        if (newQuality !== currentQuality) {
          screenshotQualityRef.current = newQuality;
          setScreenshotQuality(newQuality);
        }

        // Preload image before displaying
        const img = new Image();
        img.onload = () => {
          // Hide connecting overlay on first screenshot after entering screenshot mode
          // IMPORTANT: Do this OUTSIDE setScreenshotUrl callback to avoid nested state update issues
          if (waitingForFirstScreenshotRef.current) {
            console.log(
              "[Screenshot] First screenshot received - hiding connecting overlay",
            );
            // Clear video start timeout - screenshot arrived successfully
            if (videoStartTimeoutRef.current) {
              clearTimeout(videoStartTimeoutRef.current);
              videoStartTimeoutRef.current = null;
            }
            waitingForFirstScreenshotRef.current = false;
            setIsConnecting(false);
            setStatus("Streaming active");
          }

          setScreenshotUrl((oldUrl) => {
            if (oldUrl) URL.revokeObjectURL(oldUrl);
            return newUrl;
          });
          // Schedule next frame with rate limiting
          if (isPolling) {
            // Cap at 10 FPS max (100ms minimum interval) to prevent CPU hammering from forking grim
            // If fetch took less than 100ms, wait the remainder; otherwise fetch immediately
            const minInterval = 100; // 10 FPS max
            const delay = Math.max(0, minInterval - fetchTime);
            setTimeout(fetchScreenshot, delay);
          }
        };
        img.onerror = () => {
          URL.revokeObjectURL(newUrl);
          // Retry on error
          if (isPolling) setTimeout(fetchScreenshot, 200);
        };
        img.src = newUrl;
      } catch (err) {
        console.warn("[DesktopStreamViewer] Screenshot fetch error:", err);
        // Schedule next fetch after a short delay on error
        if (isPolling) setTimeout(fetchScreenshot, 200);
      }
    };

    // Start continuous polling
    fetchScreenshot();

    return () => {
      isPolling = false;
      // Unregister screenshot polling connection
      if (screenshotId) {
        unregisterConnection(screenshotId);
        if (currentScreenshotVideoIdRef.current === screenshotId) {
          currentScreenshotVideoIdRef.current = null;
        }
      }
    };
  }, [
    shouldPollScreenshots,
    isConnected,
    sessionId,
    registerConnection,
    unregisterConnection,
  ]);

  // Cleanup screenshot URL on unmount
  useEffect(() => {
    return () => {
      if (screenshotUrl) {
        URL.revokeObjectURL(screenshotUrl);
      }
    };
  }, [screenshotUrl]);

  // Note: Users manually switch between video and screenshot modes via toolbar toggle

  // Adaptive bitrate: reduce based on RTT, increase based on bandwidth probe
  // RTT = ping/pong round-trip time - simple and reliable indicator of network latency
  // Bandwidth probe = active test before increasing to verify headroom exists
  const stableCheckCountRef = useRef(0); // Count of checks with low RTT
  const congestionCheckCountRef = useRef(0); // Count of consecutive checks with high RTT (dampening)
  const lastBitrateChangeRef = useRef(0);
  const bandwidthProbeInProgressRef = useRef(false); // Prevent concurrent probes

  // Bandwidth probe: actively test available bandwidth before increasing bitrate
  // Fetches random data and measures throughput to verify headroom exists
  // Uses PARALLEL requests to fill high-BDP pipes (critical for high-latency links like satellite/VPN)
  // NOTE: Uses dedicated bandwidth-probe endpoint that returns random bytes immediately,
  // unlike screenshot which has capture latency before bytes start flowing
  // Returns measured throughput in Mbps (0 on failure)
  const runBandwidthProbe = useCallback(async (): Promise<number> => {
    if (bandwidthProbeInProgressRef.current) {
      return 0;
    }

    bandwidthProbeInProgressRef.current = true;
    console.log(`[AdaptiveBitrate] Running bandwidth probe...`);

    try {
      // Fetch random data IN PARALLEL to fill the TCP pipe faster
      // Sequential requests on high-RTT links never reach steady-state throughput
      // Each request fetches 512KB of random incompressible data
      const probeCount = 5; // 5 parallel requests = 2.5MB total
      const probeSize = 524288; // 512KB per request
      const startTime = performance.now();

      // Fire all requests simultaneously (uses generic endpoint, no session required)
      const probePromises = Array.from({ length: probeCount }, (_, i) =>
        fetch(`/api/v1/bandwidth-probe?size=${probeSize}`)
          .then((response) => {
            if (!response.ok) {
              console.warn(
                `[AdaptiveBitrate] Probe request ${i + 1} failed: ${response.status}`,
              );
              return 0;
            }
            return response.arrayBuffer().then((buf) => buf.byteLength);
          })
          .catch((err) => {
            console.warn(
              `[AdaptiveBitrate] Probe request ${i + 1} error:`,
              err,
            );
            return 0;
          }),
      );

      const sizes = await Promise.all(probePromises);
      const totalBytes = sizes.reduce((a, b) => a + b, 0);

      const elapsedMs = performance.now() - startTime;
      const elapsedSec = elapsedMs / 1000;
      const throughputMbps = (totalBytes * 8) / (1000000 * elapsedSec);

      console.log(
        `[AdaptiveBitrate] Probe complete: ${(totalBytes / 1024).toFixed(0)} KB in ${elapsedMs.toFixed(0)}ms = ${throughputMbps.toFixed(1)} Mbps`,
      );

      return throughputMbps;
    } catch (err) {
      console.warn("[AdaptiveBitrate] Probe failed:", err);
      return 0;
    } finally {
      bandwidthProbeInProgressRef.current = false;
    }
  }, []);

  useEffect(() => {
    if (!isConnected || !streamRef.current) {
      stableCheckCountRef.current = 0;
      return;
    }

    // Screenshot mode doesn't have frame latency metrics
    if (qualityMode === "screenshot") {
      return;
    }

    const CHECK_INTERVAL_MS = 1000; // Check every second (for congestion detection)
    const CONNECTION_GRACE_PERIOD_MS = 60000; // Wait 60s after connection before showing recommendations
    // Long grace period because stream startup often has transient issues (buffering, pipeline init)
    // that look like congestion but resolve quickly. Avoid false positives that annoy users.
    const REDUCE_COOLDOWN_MS = 300000; // Don't show another recommendation within 5 minutes
    const INCREASE_COOLDOWN_MS = 300000; // Don't show another recommendation within 5 minutes
    const MANUAL_SELECTION_COOLDOWN_MS = 60000; // Don't auto-reduce within 60s of user manually selecting bitrate
    const BITRATE_OPTIONS = [5, 10, 20, 40, 80]; // Available bitrates in ascending order
    const MIN_BITRATE = 5;
    const STABLE_CHECKS_FOR_INCREASE = 300; // Need 5 minutes of low RTT before running bandwidth probe
    const CONGESTION_CHECKS_FOR_REDUCE = 30; // Need 30 consecutive high RTT samples (30s) before reducing
    const RTT_THRESHOLD = 500; // Reduce if RTT exceeds 500ms (severe latency)
    // Using RTT (ping/pong) instead of frame drift - simpler and more reliable

    // Track when connection started for grace period
    const connectionStartTime = Date.now();

    const checkBandwidth = () => {
      const stream = streamRef.current;
      if (!stream) return;

      // Skip recommendations during initial connection grace period
      // This prevents false positives during WebSocket handshake and initial buffering
      if (Date.now() - connectionStartTime < CONNECTION_GRACE_PERIOD_MS) {
        return;
      }

      // Get RTT from stream stats (simple ping/pong measurement)
      const stats = stream.getStats();
      const rtt = stats.rttMs;

      const currentBitrate = userBitrate || requestedBitrate;
      const now = Date.now();

      // Skip auto-changes if user manually selected bitrate within cooldown period
      // This lets the stream settle after user explicitly chooses a bitrate
      const timeSinceManualSelection =
        now - manualBitrateSelectionTimeRef.current;
      if (timeSinceManualSelection < MANUAL_SELECTION_COOLDOWN_MS) {
        return; // Don't make any bitrate changes during cooldown
      }

      // RTT-based congestion detection:
      // - High RTT indicates network latency/congestion
      // - Simple and reliable - just measures ping/pong round-trip time
      // - No complicated PTS calculations that can have edge cases
      const congestionDetected = rtt > RTT_THRESHOLD;

      // Reduce bitrate on sustained high RTT (dampening prevents single-spike reductions)
      if (congestionDetected && currentBitrate > MIN_BITRATE) {
        // Increment congestion counter - require multiple consecutive high RTT samples
        congestionCheckCountRef.current++;
        stableCheckCountRef.current = 0; // Reset stable counter on any congestion

        // Only reduce if we've seen sustained congestion
        if (congestionCheckCountRef.current >= CONGESTION_CHECKS_FOR_REDUCE) {
          const timeSinceLastChange = now - lastBitrateChangeRef.current;

          if (timeSinceLastChange > REDUCE_COOLDOWN_MS) {
            // Step down one tier - but show recommendation instead of auto-switching
            const currentIndex = BITRATE_OPTIONS.indexOf(currentBitrate);
            if (currentIndex > 0) {
              const newBitrate = BITRATE_OPTIONS[currentIndex - 1];
              console.log(
                `[AdaptiveBitrate] Sustained high RTT (${congestionCheckCountRef.current} samples, ${rtt.toFixed(0)}ms), recommending: ${currentBitrate} -> ${newBitrate} Mbps`,
              );

              // Show recommendation popup instead of auto-switching
              setBitrateRecommendation({
                type: "decrease",
                targetBitrate: newBitrate,
                reason: `Your connection is experiencing delays (${rtt.toFixed(0)}ms RTT)`,
                frameDrift: rtt, // Keep field name for backwards compat, but using RTT value
              });

              // Reset counters so we don't keep re-recommending
              lastBitrateChangeRef.current = now;
              stableCheckCountRef.current = 0;
              congestionCheckCountRef.current = 0;
              return;
            }
          }
        }
      } else if (congestionDetected && currentBitrate === MIN_BITRATE) {
        // Already at minimum bitrate but still experiencing congestion
        // Recommend switching to screenshot mode for better reliability
        congestionCheckCountRef.current++;
        stableCheckCountRef.current = 0;

        if (congestionCheckCountRef.current >= CONGESTION_CHECKS_FOR_REDUCE) {
          const timeSinceLastChange = now - lastBitrateChangeRef.current;

          if (timeSinceLastChange > REDUCE_COOLDOWN_MS) {
            console.log(
              `[AdaptiveBitrate] At minimum bitrate (${MIN_BITRATE}Mbps) but still experiencing congestion (${rtt.toFixed(0)}ms RTT), recommending screenshot mode`,
            );

            setBitrateRecommendation({
              type: "screenshot",
              targetBitrate: MIN_BITRATE, // Keep same bitrate, just switch mode
              reason: `Video streaming is struggling even at ${MIN_BITRATE}Mbps`,
              frameDrift: rtt, // Keep field name for backwards compat, but using RTT value
            });

            lastBitrateChangeRef.current = now;
            stableCheckCountRef.current = 0;
            congestionCheckCountRef.current = 0;
            return;
          }
        }
      } else {
        // Low RTT - connection is stable at current bitrate
        congestionCheckCountRef.current = 0; // Reset congestion counter on good sample
        // DISABLED: We no longer recommend increasing bitrate even when stable.
        // Lower bitrates (5 Mbps) provide smoother streaming than higher bitrates -
        // lower encoder latency and more consistent frame pacing outweigh quality benefits.
        // Users can manually increase bitrate via the menu if they want higher quality.
        // stableCheckCountRef.current++;
        //
        // // Try to increase if stable for a while
        // if (stableCheckCountRef.current >= STABLE_CHECKS_FOR_INCREASE) {
        //   const timeSinceLastChange = now - lastBitrateChangeRef.current;
        //
        //   if (timeSinceLastChange > INCREASE_COOLDOWN_MS) {
        //     const currentIndex = BITRATE_OPTIONS.indexOf(currentBitrate);
        //
        //     if (currentIndex !== -1 && currentIndex < BITRATE_OPTIONS.length - 1) {
        //       // Run bandwidth probe to measure actual throughput
        //       // Then jump directly to the highest sustainable bitrate (not just +1 tier)
        //       console.log(`[AdaptiveBitrate] Stable for ${stableCheckCountRef.current}s, probing to find optimal bitrate...`);
        //
        //       // Mark that we're attempting an increase (prevent re-triggering during probe)
        //       stableCheckCountRef.current = 0;
        //
        //       runBandwidthProbe().then((measuredThroughputMbps) => {
        //         if (measuredThroughputMbps <= 0) {
        //           console.log(`[AdaptiveBitrate] Probe failed, staying at ${currentBitrate} Mbps`);
        //           lastBitrateChangeRef.current = Date.now();
        //           return;
        //         }
        //
        //         // Calculate max sustainable bitrate with 25% headroom
        //         // If we measure 100 Mbps, we can sustain 100/1.25 = 80 Mbps
        //         const maxSustainableBitrate = measuredThroughputMbps / 1.25;
        //
        //         // Find the highest BITRATE_OPTIONS that fits
        //         let targetBitrate = currentBitrate;
        //         for (let i = BITRATE_OPTIONS.length - 1; i >= 0; i--) {
        //           if (BITRATE_OPTIONS[i] <= maxSustainableBitrate && BITRATE_OPTIONS[i] > currentBitrate) {
        //             targetBitrate = BITRATE_OPTIONS[i];
        //             break;
        //           }
        //         }
        //
        //         if (targetBitrate > currentBitrate) {
        //           console.log(`[AdaptiveBitrate] Probe measured ${measuredThroughputMbps.toFixed(1)} Mbps → max sustainable ${maxSustainableBitrate.toFixed(1)} Mbps`);
        //           console.log(`[AdaptiveBitrate] Recommending upgrade: ${currentBitrate} → ${targetBitrate} Mbps`);
        //
        //           // Show recommendation popup instead of auto-switching
        //           setBitrateRecommendation({
        //             type: 'increase',
        //             targetBitrate: targetBitrate,
        //             reason: `Your connection has improved (measured ${measuredThroughputMbps.toFixed(0)} Mbps)`,
        //             measuredThroughput: measuredThroughputMbps,
        //           });
        //
        //           lastBitrateChangeRef.current = Date.now();
        //         } else {
        //           console.log(`[AdaptiveBitrate] Probe measured ${measuredThroughputMbps.toFixed(1)} Mbps → max sustainable ${maxSustainableBitrate.toFixed(1)} Mbps (not enough for next tier)`);
        //           lastBitrateChangeRef.current = Date.now();
        //         }
        //       });
        //     }
        //   }
        // }
      }
    };

    const intervalId = setInterval(checkBandwidth, CHECK_INTERVAL_MS);

    return () => clearInterval(intervalId);
  }, [
    isConnected,
    qualityMode,
    userBitrate,
    requestedBitrate,
    runBandwidthProbe,
    addChartEvent,
  ]);

  // Track container size for canvas aspect ratio calculation
  useEffect(() => {
    const container = containerRef.current;
    if (!container) return;

    const resizeObserver = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const { width, height } = entry.contentRect;
        setContainerSize({ width, height });
      }
    });

    resizeObserver.observe(container);
    return () => resizeObserver.disconnect();
  }, []);

  // Track visibility for deferred connection - only connect when component is visible
  // This saves bandwidth and avoids connection issues on high-latency networks
  useEffect(() => {
    const container = containerRef.current;
    if (!container) return;

    const observer = new IntersectionObserver(
      (entries) => {
        const entry = entries[0];
        if (entry.isIntersecting && !isVisible) {
          console.log(
            "[DesktopStreamViewer] Component became visible - will trigger connection",
          );
          setIsVisible(true);
        }
        // Note: we don't set isVisible=false when hidden - once connected, stay connected
      },
      { threshold: 0.1 }, // Trigger when 10% visible
    );

    observer.observe(container);
    return () => observer.disconnect();
  }, [isVisible]);

  // Calculate proper canvas display size to maintain aspect ratio
  useEffect(() => {
    if (!containerSize || !canvasRef.current) return;

    // Get the actual canvas internal dimensions (set by WebCodecs when frames are rendered)
    // NOTE: HTML canvas elements default to 300x150, NOT 0! We must detect this and use
    // the intended resolution (width/height props) as fallback, otherwise the aspect ratio
    // calculation will be wrong (300/150 = 2.0 instead of 16:9 = 1.777).
    const canvas = canvasRef.current;
    const isDefaultDimensions = canvas.width === 300 && canvas.height === 150;
    const canvasWidth = isDefaultDimensions ? width : canvas.width;
    const canvasHeight = isDefaultDimensions ? height : canvas.height;

    if (canvasWidth === 0 || canvasHeight === 0) return;

    const containerWidth = containerSize.width;
    const containerHeight = containerSize.height;

    const canvasAspect = canvasWidth / canvasHeight;
    const containerAspect = containerWidth / containerHeight;

    let displayWidth: number;
    let displayHeight: number;

    if (containerAspect > canvasAspect) {
      // Container is wider than canvas aspect - height is the limiting factor
      displayHeight = containerHeight;
      displayWidth = displayHeight * canvasAspect;
    } else {
      // Container is taller than canvas aspect - width is the limiting factor
      displayWidth = containerWidth;
      displayHeight = displayWidth / canvasAspect;
    }

    setCanvasDisplaySize({ width: displayWidth, height: displayHeight });
  }, [containerSize, width, height]);

  // Update canvas display size when canvas dimensions change (after first frame is rendered)
  useEffect(() => {
    if (!containerSize || !canvasRef.current || false /* WebSocket only */)
      return;

    const checkCanvasDimensions = () => {
      const canvas = canvasRef.current;
      if (!canvas || canvas.width === 0 || canvas.height === 0) return;

      // Skip if canvas still has HTML default dimensions (300x150)
      // Wait for actual video dimensions to be set by WebCodecs
      const isDefaultDimensions = canvas.width === 300 && canvas.height === 150;
      if (isDefaultDimensions) return;

      const containerWidth = containerSize.width;
      const containerHeight = containerSize.height;
      const canvasAspect = canvas.width / canvas.height;
      const containerAspect = containerWidth / containerHeight;

      let displayWidth: number;
      let displayHeight: number;

      if (containerAspect > canvasAspect) {
        displayHeight = containerHeight;
        displayWidth = displayHeight * canvasAspect;
      } else {
        displayWidth = containerWidth;
        displayHeight = displayWidth / canvasAspect;
      }

      setCanvasDisplaySize({ width: displayWidth, height: displayHeight });
    };

    // Check periodically until canvas has dimensions
    const interval = setInterval(checkCanvasDimensions, 100);
    checkCanvasDimensions();

    return () => clearInterval(interval);
  }, [containerSize, isConnected]);

  // Forward wheel events after the user has focused the remote desktop. Until
  // then, leave trackpad gestures to the browser so Back/Forward still works
  // when the pointer happens to be over the viewer.
  useEffect(() => {
    const container = containerRef.current;
    if (!container) return;

    const wheelHandler = (event: WheelEvent) => {
      if (!container.contains(document.activeElement)) return;

      const input =
        streamRef.current && "getInput" in streamRef.current
          ? (streamRef.current as WebSocketStream).getInput()
          : null;
      if (!input) return;

      input.onMouseWheel(event);
      event.preventDefault();
    };

    container.addEventListener("wheel", wheelHandler, { passive: false });

    return () => {
      container.removeEventListener("wheel", wheelHandler);
    };
  }, []);

  // Apply debug throttle ratio override to WebSocketStream
  useEffect(() => {
    if (streamRef.current instanceof WebSocketStream) {
      (streamRef.current as WebSocketStream).setThrottleRatio(
        debugThrottleRatio,
      );
    }
  }, [debugThrottleRatio]);

  // Poll stream stats when stats overlay or charts are visible
  useEffect(() => {
    if ((!showStats && !showCharts) || !streamRef.current) {
      return;
    }

    // Poll stats from WebSocketStream
    const pollWsStats = () => {
      const currentStream = streamRef.current;
      if (!currentStream) return;

      const wsStream = currentStream as WebSocketStream;
      const wsStats = wsStream.getStats();
      const isScreenshotMode = qualityMode === "screenshot";

      // Determine codec string based on quality mode
      const codecDisplay = isScreenshotMode
        ? "JPEG (Screenshot)"
        : `${wsStats.codecString} (WebSocket)`;

      setStats({
        video: {
          codec: codecDisplay,
          width: isScreenshotMode ? width || 1920 : wsStats.width,
          height: isScreenshotMode ? height || 1080 : wsStats.height,
          fps: isScreenshotMode ? screenshotFps : wsStats.fps,
          fpsUpdatedAt: isScreenshotMode
            ? Date.now()
            : (wsStats as any).fpsUpdatedAt,
          receiveFps: isScreenshotMode ? 0 : wsStats.receiveFps,
          videoPayloadBitrate: isScreenshotMode
            ? "N/A"
            : wsStats.videoPayloadBitrateMbps.toFixed(2),
          totalBitrate: isScreenshotMode
            ? "N/A"
            : wsStats.totalBitrateMbps.toFixed(2),
          framesDecoded: isScreenshotMode ? 0 : wsStats.framesDecoded,
          framesReceived: isScreenshotMode ? 0 : wsStats.framesReceived,
          framesDropped: isScreenshotMode ? 0 : wsStats.framesDropped,
          rttMs: wsStats.rttMs,
          encoderLatencyMs: wsStats.encoderLatencyMs,
          schedulerJitterP50Ms: wsStats.schedulerJitterP50Ms,
          schedulerJitterP99Ms: wsStats.schedulerJitterP99Ms,
          schedulerJitterMaxMs: wsStats.schedulerJitterMaxMs,
          isHighLatency: wsStats.isHighLatency,
          batchingRatio: 0,
          avgBatchSize: 0,
          batchesReceived: 0,
          frameLatencyMs: wsStats.frameLatencyMs,
          adaptiveThrottleRatio: wsStats.adaptiveThrottleRatio,
          effectiveInputFps: wsStats.effectiveInputFps,
          isThrottled: wsStats.isThrottled,
          decodeQueueSize: wsStats.decodeQueueSize,
          maxDecodeQueueSize: wsStats.maxDecodeQueueSize,
          framesSkippedToKeyframe: wsStats.framesSkippedToKeyframe,
          // Jitter stats
          receiveJitterMs: wsStats.receiveJitterMs,
          renderJitterMs: wsStats.renderJitterMs,
          avgReceiveIntervalMs: wsStats.avgReceiveIntervalMs,
          avgRenderIntervalMs: wsStats.avgRenderIntervalMs,
          receiveIntervalSamples: wsStats.receiveIntervalSamples,
          renderIntervalSamples: wsStats.renderIntervalSamples,
          playoutBufferMs: wsStats.playoutBufferMs,
          playoutState: wsStats.playoutState,
          // Debug flags
          usingSoftwareDecoder: wsStats.usingSoftwareDecoder,
          // Decoder health
          decoderState: (wsStats as any).decoderState,
        },
        // Input buffer stats (detects TCP send buffer congestion)
        input: {
          bufferBytes: wsStats.inputBufferBytes,
          maxBufferBytes: wsStats.maxInputBufferBytes,
          avgBufferBytes: wsStats.avgInputBufferBytes,
          inputsSent: wsStats.inputsSent,
          inputsDropped: wsStats.inputsDroppedDueToCongestion,
          congested: wsStats.inputCongested,
          // Send latency (should be ~0 if ws.send is truly non-blocking)
          lastSendMs: wsStats.lastSendDurationMs,
          maxSendMs: wsStats.maxSendDurationMs,
          avgSendMs: wsStats.avgSendDurationMs,
          bufferBeforeSend: wsStats.bufferedAmountBeforeSend,
          bufferAfterSend: wsStats.bufferedAmountAfterSend,
          bufferStaleMs: wsStats.bufferStaleMs,
          // Event loop latency (detects main thread blocking)
          eventLoopLatencyMs: wsStats.eventLoopLatencyMs,
          maxEventLoopLatencyMs: wsStats.maxEventLoopLatencyMs,
          avgEventLoopLatencyMs: wsStats.avgEventLoopLatencyMs,
        },
        connection: {
          transport: isScreenshotMode
            ? "Screenshot + WebSocket Input"
            : "WebSocket Video + Input",
        },
        timestamp: new Date().toISOString(),
      });
      // Update high latency state for warning banner
      setIsHighLatency(wsStats.isHighLatency);
      // Update throttle state for warning banner
      setIsThrottled(wsStats.isThrottled);
      // Show orange border for screenshot mode
      setIsOnFallback(isScreenshotMode);

      // Update chart history (60 seconds of data) - use refs to persist across reconnects
      throughputHistoryRef.current = [
        ...throughputHistoryRef.current,
        wsStats.totalBitrateMbps,
      ].slice(-CHART_HISTORY_LENGTH);
      rttHistoryRef.current = [...rttHistoryRef.current, wsStats.rttMs].slice(
        -CHART_HISTORY_LENGTH,
      );
      bitrateHistoryRef.current = [
        ...bitrateHistoryRef.current,
        requestedBitrate,
      ].slice(-CHART_HISTORY_LENGTH);
      // Frame drift for charts
      frameDriftHistoryRef.current = [
        ...frameDriftHistoryRef.current,
        wsStats.frameLatencyMs,
      ].slice(-CHART_HISTORY_LENGTH);
      // Trigger re-render for charts
      if (showCharts) {
        setChartUpdateTrigger((prev) => prev + 1);
      }
    };

    // Poll every second
    const interval = setInterval(pollWsStats, 1000);
    pollWsStats(); // Initial call

    return () => clearInterval(interval);
  }, [showStats, showCharts, width, height, qualityMode, requestedBitrate]);

  // Calculate stream rectangle for mouse coordinate mapping
  const getStreamRect = useCallback((): DOMRect => {
    // Check if we're in screenshot mode (screenshot overlay is visible)
    const inScreenshotMode = shouldPollScreenshots && screenshotUrl;

    // In screenshot mode, the img uses containerRef with objectFit: contain
    // In video mode, use canvas for rendering
    if (inScreenshotMode) {
      // Screenshot mode: calculate letterboxed content rect within container
      if (!containerRef.current) {
        return new DOMRect(0, 0, width, height);
      }

      const containerRect = containerRef.current.getBoundingClientRect();
      const contentAspect = width / height; // Remote desktop aspect ratio
      const containerAspect = containerRect.width / containerRect.height;

      let contentX = containerRect.x;
      let contentY = containerRect.y;
      let contentWidth: number;
      let contentHeight: number;

      if (containerAspect > contentAspect) {
        // Container is wider than content - letterbox on sides
        contentHeight = containerRect.height;
        contentWidth = contentHeight * contentAspect;
        contentX += (containerRect.width - contentWidth) / 2;
      } else {
        // Container is taller than content - letterbox on top/bottom
        contentWidth = containerRect.width;
        contentHeight = contentWidth / contentAspect;
        contentY += (containerRect.height - contentHeight) / 2;
      }

      return new DOMRect(contentX, contentY, contentWidth, contentHeight);
    }

    // Use canvas for input and rendering
    const element = canvasRef.current;
    if (!element) {
      return new DOMRect(0, 0, width, height);
    }

    // Canvas is already sized to maintain aspect ratio,
    // so bounding rect IS the video content area
    const boundingRect = element.getBoundingClientRect();
    return new DOMRect(
      boundingRect.x,
      boundingRect.y,
      boundingRect.width,
      boundingRect.height,
    );
  }, [width, height, shouldPollScreenshots, screenshotUrl]);

  // Get input handler from the WebSocket stream
  const getInputHandler = useCallback(() => {
    // For all modes, get input from the main stream
    if (streamRef.current && "getInput" in streamRef.current) {
      return (streamRef.current as WebSocketStream).getInput();
    }
    return null;
  }, []);

  // "Type clipboard": types the clipboard text into the remote as keysym taps
  // instead of pasting. For fields that block paste (some login forms).
  // Keysyms make it independent of the remote keymap. Never logs the text:
  // it is often a password.
  const typeClipboard = useCallback(() => {
    clipboardReadAny()
      .then((result) => {
        if (result.mime !== "text/plain" || !result.text) {
          showClipboardToast("No text on clipboard to type", "error");
          return;
        }
        // One keystroke per character can't be cancelled; a large clipboard
        // (a copied log) would flood the remote. Passwords are short.
        if (result.text.length > TYPE_CLIPBOARD_MAX_CHARS) {
          showClipboardToast(
            `Clipboard is too long to type (over ${TYPE_CLIPBOARD_MAX_CHARS} characters) - paste with Cmd/Ctrl+V instead`,
            "error",
          );
          return;
        }
        // Characters outside printable ASCII may have no key on the remote
        // keymap and would be dropped silently - a wrong password, unnoticed.
        if (/[^\x20-\x7e]/.test(result.text)) {
          showClipboardToast(
            "Clipboard has characters that can't be typed - paste with Cmd/Ctrl+V instead",
            "error",
          );
          return;
        }
        const input = getInputHandler();
        if (!input) {
          showClipboardToast("Not connected", "error");
          return;
        }
        // The shortcut's Ctrl/Alt were already forwarded as held; release
        // them or every typed character arrives as Ctrl+Alt+<char>.
        input.releaseAllKeys();
        input.sendTextAsKeysyms(result.text);
        showClipboardToast("Typed clipboard", "success");
      })
      .catch((err) => {
        const errMsg = err instanceof Error ? err.message : String(err);
        showClipboardToast(`Type failed: ${errMsg}`, "error");
      });
  }, [getInputHandler, showClipboardToast]);
  // Ref so the keyboard effect can call it without re-subscribing listeners.
  const typeClipboardRef = useRef(typeClipboard);
  typeClipboardRef.current = typeClipboard;

  // Helix for Mac hosts this UI in an iframe and can open a native
  // "Fill from Passwords" panel (macOS AutoFill: Apple Passwords, 1Password…).
  // Ask the host whether it can; only then show the padlock button.
  const [hostHasPasswordPanel, setHostHasPasswordPanel] = useState(false);
  useEffect(() => {
    if (!isInIframe) return;
    const handler = (event: MessageEvent) => {
      if (event.source !== window.parent) return;
      if (event.data?.type === "helix-host-capabilities") {
        setHostHasPasswordPanel(event.data.passwordPanel === true);
      }
    };
    window.addEventListener("message", handler);
    window.parent.postMessage({ type: "helix-host-capabilities-request" }, "*");
    return () => window.removeEventListener("message", handler);
  }, []);

  // Input event handlers
  const handleMouseDown = useCallback(
    (event: React.MouseEvent) => {
      event.preventDefault();
      // In trackpad mode, ignore synthetic mouse events generated by the browser
      // from touch input. Without this, a tap fires both the trackpad tap handler
      // (which sends a click at the virtual cursor) AND a synthetic mousedown/up
      // pair (which sends a second click), resulting in a double-click.
      // See handleMouseMove for the same guard.
      if (touchMode === "trackpad" && Date.now() - lastTouchEndTimeRef.current < 500) return;
      getInputHandler()?.onMouseDown(event.nativeEvent, getStreamRect());
    },
    [getStreamRect, getInputHandler, touchMode],
  );

  const handleMouseUp = useCallback(
    (event: React.MouseEvent) => {
      event.preventDefault();
      if (touchMode === "trackpad" && Date.now() - lastTouchEndTimeRef.current < 500) return;
      getInputHandler()?.onMouseUp(event.nativeEvent);
    },
    [getInputHandler, touchMode],
  );

  const handleMouseMove = useCallback(
    (event: React.MouseEvent) => {
      event.preventDefault();

      // In trackpad mode, ignore synthetic mouse events generated by the browser
      // from touch input. Touch taps fire a mousemove at the tap coordinates,
      // which would jump the virtual cursor to the physical tap position.
      // Only suppress events arriving shortly after a touch ended — real mouse
      // events from an external trackpad (e.g. Magic Keyboard) must still work.
      if (touchMode === "trackpad" && Date.now() - lastTouchEndTimeRef.current < 500) return;

      // Update custom cursor position - must match input coordinate space
      // Input uses getStreamRect() which accounts for letterboxing, so custom cursor
      // must also be positioned relative to stream rect, not container
      if (containerRef.current) {
        const containerRect = containerRef.current.getBoundingClientRect();
        const streamRect = getStreamRect();

        // Calculate position relative to stream rect (video content area)
        const relX = event.clientX - streamRect.x;
        const relY = event.clientY - streamRect.y;

        // Clamp to stream bounds so cursor stays within video content
        const clampedX = Math.max(0, Math.min(relX, streamRect.width));
        const clampedY = Math.max(0, Math.min(relY, streamRect.height));

        // Convert back to container-relative coords for CSS positioning
        setCursorPosition({
          x: streamRect.x - containerRect.x + clampedX,
          y: streamRect.y - containerRect.y + clampedY,
        });

        // Mark that mouse has moved at least once
        if (!hasMouseMoved) {
          setHasMouseMoved(true);
        }
      }

      getInputHandler()?.onMouseMove(event.nativeEvent, getStreamRect());
    },
    [getStreamRect, hasMouseMoved, getInputHandler, touchMode],
  );

  const handleContextMenu = useCallback((event: React.MouseEvent) => {
    event.preventDefault();
  }, []);

  // Touch event handlers - delegates to StreamInput which handles different touch modes
  // In trackpad mode, we handle gestures:
  // - One finger drag: move cursor
  // - One finger tap: left click
  // - Double-tap-drag: click and drag
  // - Two finger tap: right click
  // - Three finger tap: middle click
  // - Two finger scroll: scroll
  const handleTouchStart = useCallback(
    (event: React.TouchEvent) => {
      const handler = getInputHandler();
      const rect = getStreamRect();
      if (!handler) return;

      // Track touch start time and reset movement tracking
      touchStartTimeRef.current = Date.now();
      touchMovedRef.current = false;

      // In trackpad mode, handle gestures
      if (touchMode === "trackpad") {
        if (event.touches.length === 1) {
          const touch = event.touches[0];
          const now = Date.now();
          lastTouchPosRef.current = { x: touch.clientX, y: touch.clientY };

          // Initialize cursor at center of stream if this is first touch
          if (!hasMouseMoved && containerRef.current) {
            const containerRect = containerRef.current.getBoundingClientRect();
            const centerX = rect.x - containerRect.x + rect.width / 2;
            const centerY = rect.y - containerRect.y + rect.height / 2;
            setCursorPosition({ x: centerX, y: centerY });
            // Also sync the ref so sendCursorPositionToRemote() uses the correct
            // position on first tap (before any drag has updated the ref)
            cursorPositionRef.current = { x: centerX, y: centerY };
            if (trackpadCursorRef.current) {
              trackpadCursorRef.current.style.transform = `translate(${centerX}px, ${centerY}px)`;
            }
            setHasMouseMoved(true);
          }

          // Check for double-tap: if second tap within threshold, start drag mode
          // Only triggers if the previous touch was a real tap (short, no movement)
          if (
            now - lastTapTimeRef.current < DOUBLE_TAP_THRESHOLD_MS &&
            !isDragging
          ) {
            console.log(
              "[DesktopStreamViewer] Double-tap detected, starting drag mode",
            );

            // Cancel the pending single-tap click (if any) - we're starting a drag, not a second click
            if (pendingClickTimeoutRef.current) {
              clearTimeout(pendingClickTimeoutRef.current);
              pendingClickTimeoutRef.current = null;
              console.log(
                "[DesktopStreamViewer] Cancelled pending click for double-tap-drag",
              );
            }

            setIsDragging(true);
            // Send cursor position to remote before starting drag
            if (containerRef.current) {
              const containerRect =
                containerRef.current.getBoundingClientRect();
              const streamOffsetX = rect.x - containerRect.x;
              const streamOffsetY = rect.y - containerRect.y;
              const streamRelativeX = cursorPosition.x - streamOffsetX;
              const streamRelativeY = cursorPosition.y - streamOffsetY;
              const streamX = (streamRelativeX / rect.width) * width;
              const streamY = (streamRelativeY / rect.height) * height;
              handler.sendMousePosition?.(streamX, streamY, width, height);
            }
            // Send mouse button down to start drag
            handler.sendMouseButton?.(true, MOUSE_BUTTON_LEFT);
          }
        }

        // Two-finger gesture: could be pinch-to-zoom or scroll
        if (event.touches.length === 2) {
          const touch1 = event.touches[0];
          const touch2 = event.touches[1];
          // Calculate initial distance between fingers
          const dx = touch2.clientX - touch1.clientX;
          const dy = touch2.clientY - touch1.clientY;
          const distance = Math.sqrt(dx * dx + dy * dy);
          pinchStartDistanceRef.current = distance;
          pinchStartZoomRef.current = zoomLevel;
          // Calculate center point of pinch
          const centerX = (touch1.clientX + touch2.clientX) / 2;
          const centerY = (touch1.clientY + touch2.clientY) / 2;
          pinchCenterRef.current = { x: centerX, y: centerY };
          lastPinchCenterRef.current = { x: centerX, y: centerY };
          // Reset gesture type - will be determined on first move
          twoFingerGestureTypeRef.current = "undecided";
          // Also keep scroll tracking for fallback
          twoFingerStartYRef.current = (touch1.clientY + touch2.clientY) / 2;
        }
      }

      // Delegate to StreamInput for actual input handling.
      // In trackpad mode we handle gestures locally and never call handler.onTouchEnd,
      // so we must skip onTouchStart too — otherwise StreamInput accumulates stale
      // primaryTouch and touchTracker entries that are never cleared.
      if (touchMode !== "trackpad") {
        handler.onTouchStart(event.nativeEvent, rect);
      }
    },
    [
      getStreamRect,
      getInputHandler,
      touchMode,
      hasMouseMoved,
      isDragging,
      DOUBLE_TAP_THRESHOLD_MS,
      cursorPosition,
      width,
      height,
      zoomLevel,
    ],
  );

  // Start edge-pan animation in a given direction
  // Uses requestAnimationFrame for smooth 60fps panning
  const startEdgePan = useCallback(
    (direction: { x: number; y: number }, intensity: number) => {
      // Cancel any existing animation
      if (edgePanAnimationRef.current !== null) {
        cancelAnimationFrame(edgePanAnimationRef.current);
      }

      const animate = () => {
        if (!containerRef.current || !canvasDisplaySize) return;

        const containerRect = containerRef.current.getBoundingClientRect();
        // With CSS-based zoom, max pan = (scaled canvas size - container size) / 2
        const scaledCanvasWidth = canvasDisplaySize.width * zoomLevel;
        const scaledCanvasHeight = canvasDisplaySize.height * zoomLevel;
        const maxPanX = Math.max(
          0,
          (scaledCanvasWidth - containerRect.width) / 2,
        );
        const maxPanY = Math.max(
          0,
          (scaledCanvasHeight - containerRect.height) / 2,
        );

        // Apply quadratic easing - intensity is 0-1, squared for smooth acceleration
        const easedIntensity = intensity * intensity;
        const panDx = direction.x * EDGE_PAN_SPEED * easedIntensity;
        const panDy = direction.y * EDGE_PAN_SPEED * easedIntensity;

        setPanOffset((prev) => {
          const newX = Math.max(-maxPanX, Math.min(maxPanX, prev.x + panDx));
          const newY = Math.max(-maxPanY, Math.min(maxPanY, prev.y + panDy));
          return { x: newX, y: newY };
        });

        // Continue animation
        edgePanAnimationRef.current = requestAnimationFrame(animate);
      };

      edgePanAnimationRef.current = requestAnimationFrame(animate);
    },
    [zoomLevel, EDGE_PAN_SPEED, canvasDisplaySize],
  );

  // Stop any active edge-pan animation
  const stopEdgePan = useCallback(() => {
    if (edgePanAnimationRef.current !== null) {
      cancelAnimationFrame(edgePanAnimationRef.current);
      edgePanAnimationRef.current = null;
    }
  }, []);

  const handleTouchMove = useCallback(
    (event: React.TouchEvent) => {
      const handler = getInputHandler();
      const rect = getStreamRect();
      if (!handler) return;

      // In trackpad mode, update cursor position based on touch movement delta
      if (
        touchMode === "trackpad" &&
        event.touches.length === 1 &&
        lastTouchPosRef.current &&
        containerRef.current
      ) {
        const touch = event.touches[0];
        const dx = touch.clientX - lastTouchPosRef.current.x;
        const dy = touch.clientY - lastTouchPosRef.current.y;

        // Mark as moved if finger moved significantly (not a tap)
        if (
          Math.abs(dx) > TAP_MAX_MOVEMENT_PX ||
          Math.abs(dy) > TAP_MAX_MOVEMENT_PX
        ) {
          touchMovedRef.current = true;
        }

        // Apply pointer acceleration curve (like macOS trackpad)
        // Small/slow movements: reduced for precision
        // Fast/large movements: amplified for quick navigation
        const applyAcceleration = (delta: number): number => {
          const speed = Math.abs(delta);
          // Below threshold: precision mode (dampen small movements)
          if (speed < 2) {
            return delta * 0.5 * TRACKPAD_CURSOR_SENSITIVITY;
          }
          // Acceleration curve: starts at base sensitivity, ramps up for fast movement
          // Factor of 0.03 means at 30px movement, we get 1.9x base sensitivity
          const accelerationFactor = 1 + speed * 0.03;
          return delta * accelerationFactor * TRACKPAD_CURSOR_SENSITIVITY;
        };

        const scaledDx = applyAcceleration(dx);
        const scaledDy = applyAcceleration(dy);

        const containerRect = containerRef.current.getBoundingClientRect();
        const streamOffsetX = rect.x - containerRect.x;
        const streamOffsetY = rect.y - containerRect.y;

        // Calculate new cursor position, clamped to stream bounds
        // Use ref for current position (not stale React state)
        const currentPos = cursorPositionRef.current;
        const newX = Math.max(
          streamOffsetX,
          Math.min(streamOffsetX + rect.width, currentPos.x + scaledDx),
        );
        const newY = Math.max(
          streamOffsetY,
          Math.min(streamOffsetY + rect.height, currentPos.y + scaledDy),
        );

        // Update ref immediately (synchronous, for next frame calculation)
        cursorPositionRef.current = { x: newX, y: newY };

        // Update DOM directly for smooth 60fps cursor movement (bypasses React render cycle)
        if (trackpadCursorRef.current) {
          trackpadCursorRef.current.style.transform = `translate(${newX}px, ${newY}px)`;
        }

        // Also update React state (debounced - React will batch these)
        // This is needed for click coordinate calculations
        setCursorPosition({ x: newX, y: newY });

        // Convert to stream coordinates and send to remote
        // cursorPosition is container-relative, need to convert to stream-relative
        const streamRelativeX = newX - streamOffsetX;
        const streamRelativeY = newY - streamOffsetY;
        const streamX = (streamRelativeX / rect.width) * width;
        const streamY = (streamRelativeY / rect.height) * height;
        handler.sendMousePosition?.(streamX, streamY, width, height);

        lastTouchPosRef.current = { x: touch.clientX, y: touch.clientY };

        // Edge-pan: when zoomed in and cursor reaches edge of container, auto-pan
        // Use container edges directly since cursor position (newX/newY) is in
        // container-relative coordinates
        if (zoomLevel > 1) {
          const containerRect = containerRef.current.getBoundingClientRect();

          // Distance from container edges (cursor is container-relative)
          const distFromLeft = newX;
          const distFromRight = containerRect.width - newX;
          const distFromTop = newY;
          const distFromBottom = containerRect.height - newY;

          let panDirection = { x: 0, y: 0 };
          let maxIntensity = 0;

          // Check each edge and calculate pan direction/intensity
          if (distFromLeft < EDGE_PAN_ZONE_PX && distFromLeft >= 0) {
            panDirection.x = 1; // Pan right (reveal content on left)
            maxIntensity = Math.max(
              maxIntensity,
              1 - distFromLeft / EDGE_PAN_ZONE_PX,
            );
          } else if (distFromRight < EDGE_PAN_ZONE_PX && distFromRight >= 0) {
            panDirection.x = -1; // Pan left (reveal content on right)
            maxIntensity = Math.max(
              maxIntensity,
              1 - distFromRight / EDGE_PAN_ZONE_PX,
            );
          }

          if (distFromTop < EDGE_PAN_ZONE_PX && distFromTop >= 0) {
            panDirection.y = 1; // Pan down (reveal content on top)
            maxIntensity = Math.max(
              maxIntensity,
              1 - distFromTop / EDGE_PAN_ZONE_PX,
            );
          } else if (distFromBottom < EDGE_PAN_ZONE_PX && distFromBottom >= 0) {
            panDirection.y = -1; // Pan up (reveal content on bottom)
            maxIntensity = Math.max(
              maxIntensity,
              1 - distFromBottom / EDGE_PAN_ZONE_PX,
            );
          }

          // Start or stop edge pan based on whether cursor is in edge zone
          if (panDirection.x !== 0 || panDirection.y !== 0) {
            startEdgePan(panDirection, maxIntensity);
          } else {
            stopEdgePan();
          }
        } else {
          // Not zoomed - ensure edge pan is stopped
          stopEdgePan();
        }

        // Don't delegate single-finger trackpad movement to StreamInput - we handle it ourselves
        return;
      }

      // Two-finger gesture: could be pinch-to-zoom OR scroll
      if (
        event.touches.length === 2 &&
        pinchStartDistanceRef.current !== null
      ) {
        const touch1 = event.touches[0];
        const touch2 = event.touches[1];

        // Calculate current distance between fingers
        const fingerDx = touch2.clientX - touch1.clientX;
        const fingerDy = touch2.clientY - touch1.clientY;
        const currentDistance = Math.sqrt(
          fingerDx * fingerDx + fingerDy * fingerDy,
        );
        const distanceChange = Math.abs(
          currentDistance - pinchStartDistanceRef.current,
        );

        // Calculate current center point
        const centerX = (touch1.clientX + touch2.clientX) / 2;
        const centerY = (touch1.clientY + touch2.clientY) / 2;

        // Calculate center movement (for scroll detection)
        const centerDx = lastPinchCenterRef.current
          ? centerX - lastPinchCenterRef.current.x
          : 0;
        const centerDy = lastPinchCenterRef.current
          ? centerY - lastPinchCenterRef.current.y
          : 0;
        const centerMovement = Math.sqrt(
          centerDx * centerDx + centerDy * centerDy,
        );

        // Update debug info for stats panel (both ref and state)
        twoFingerDebugRef.current.distanceChange = Math.round(distanceChange);
        twoFingerDebugRef.current.centerMovement = Math.round(centerMovement);

        // Determine gesture type on first significant move
        if (twoFingerGestureTypeRef.current === "undecided") {
          // If distance between fingers changes significantly, it's a pinch
          // If center moves but distance stays same, it's a scroll
          if (distanceChange > PINCH_VS_SCROLL_THRESHOLD) {
            twoFingerGestureTypeRef.current = "pinch";
          } else if (centerMovement > 10) {
            // Center moved but fingers didn't spread/pinch - it's a scroll
            twoFingerGestureTypeRef.current = "scroll";
          }
        }

        // Update debug gesture type
        twoFingerDebugRef.current.gestureType =
          twoFingerGestureTypeRef.current;

        // Update state for stats panel display
        setTwoFingerDebug({ ...twoFingerDebugRef.current });

        // Handle scroll gesture - send scroll events to remote
        if (twoFingerGestureTypeRef.current === "scroll") {
          const scrollDx = -centerDx * SCROLL_SENSITIVITY;
          const scrollDy = centerDy * SCROLL_SENSITIVITY;
          // Update debug scroll delta
          twoFingerDebugRef.current.lastScrollDelta = {
            dx: Math.round(scrollDx),
            dy: Math.round(scrollDy),
          };
          // Update state for stats panel
          setTwoFingerDebug({ ...twoFingerDebugRef.current });
          // Send scroll wheel events to remote desktop
          handler.sendMouseWheel?.(scrollDx, scrollDy);
          lastPinchCenterRef.current = { x: centerX, y: centerY };
          return;
        }

        // Handle pinch gesture - local zoom
        if (
          twoFingerGestureTypeRef.current === "pinch" ||
          twoFingerGestureTypeRef.current === "undecided"
        ) {
          // Calculate zoom change
          const scale = currentDistance / pinchStartDistanceRef.current;
          const newZoom = Math.min(
            MAX_ZOOM,
            Math.max(MIN_ZOOM, pinchStartZoomRef.current * scale),
          );
          setZoomLevel(newZoom);

          // Pan while pinching (move the view with the gesture)
          if (
            lastPinchCenterRef.current &&
            containerRef.current &&
            canvasDisplaySize
          ) {
            const panDx = centerX - lastPinchCenterRef.current.x;
            const panDy = centerY - lastPinchCenterRef.current.y;

            // Update pan offset, clamping to bounds
            // With CSS-based zoom, max pan = (scaled canvas size - container size) / 2
            const containerRect = containerRef.current.getBoundingClientRect();
            const scaledCanvasWidth = canvasDisplaySize.width * newZoom;
            const scaledCanvasHeight = canvasDisplaySize.height * newZoom;
            const maxPanX = Math.max(
              0,
              (scaledCanvasWidth - containerRect.width) / 2,
            );
            const maxPanY = Math.max(
              0,
              (scaledCanvasHeight - containerRect.height) / 2,
            );

            setPanOffset((prev) => ({
              x: Math.max(-maxPanX, Math.min(maxPanX, prev.x + panDx)),
              y: Math.max(-maxPanY, Math.min(maxPanY, prev.y + panDy)),
            }));
          }

          lastPinchCenterRef.current = { x: centerX, y: centerY };
          return;
        }
      }

      // Delegate to StreamInput for other touch handling
      handler.onTouchMove(event.nativeEvent, rect);
    },
    [
      getStreamRect,
      getInputHandler,
      touchMode,
      TRACKPAD_CURSOR_SENSITIVITY,
      TAP_MAX_MOVEMENT_PX,
      cursorPosition,
      width,
      height,
      zoomLevel,
      MIN_ZOOM,
      MAX_ZOOM,
      startEdgePan,
      stopEdgePan,
      EDGE_PAN_ZONE_PX,
      canvasDisplaySize,
    ],
  );

  const handleTouchEnd = useCallback(
    (event: React.TouchEvent) => {
      const handler = getInputHandler();
      const rect = getStreamRect();
      if (!handler) return;

      // Record when touch ended so handleMouseMove can suppress synthetic
      // mouse events that the browser fires after touch interactions
      lastTouchEndTimeRef.current = Date.now();

      const now = Date.now();
      const touchDuration = now - touchStartTimeRef.current;
      const wasTap =
        touchDuration < TAP_MAX_DURATION_MS && !touchMovedRef.current;

      // In trackpad mode, handle gestures
      if (touchMode === "trackpad") {
        // Helper to send current cursor position to remote before clicks
        // Uses cursorPositionRef (not state) to get the latest position synchronously
        const sendCursorPositionToRemote = () => {
          if (!containerRef.current) return;
          const containerRect = containerRef.current.getBoundingClientRect();
          const streamOffsetX = rect.x - containerRect.x;
          const streamOffsetY = rect.y - containerRect.y;
          const currentPos = cursorPositionRef.current;
          const streamRelativeX = currentPos.x - streamOffsetX;
          const streamRelativeY = currentPos.y - streamOffsetY;
          const streamX = (streamRelativeX / rect.width) * width;
          const streamY = (streamRelativeY / rect.height) * height;
          handler.sendMousePosition?.(streamX, streamY, width, height);
        };

        // End drag mode if active
        if (isDragging) {
          console.log("[DesktopStreamViewer] Ending drag mode");
          handler.sendMouseButton?.(false, MOUSE_BUTTON_LEFT);
          setIsDragging(false);
        }

        // Handle multi-finger taps (check changedTouches for the fingers that just lifted)
        // Note: event.touches shows remaining fingers, changedTouches shows lifted fingers
        const liftedFingers = event.changedTouches.length;
        const remainingFingers = event.touches.length;
        const totalFingers = liftedFingers + remainingFingers;

        if (wasTap && remainingFingers === 0) {
          // Send cursor position before any click so remote knows where to click
          sendCursorPositionToRemote();

          // All fingers lifted - check how many were in the tap
          if (totalFingers === 2) {
            // Two-finger tap = right click
            console.log("[DesktopStreamViewer] Two-finger tap = right click");
            handler.sendMouseButton?.(true, MOUSE_BUTTON_RIGHT);
            handler.sendMouseButton?.(false, MOUSE_BUTTON_RIGHT);
          } else if (totalFingers >= 3) {
            // Three-finger tap = middle click
            console.log(
              "[DesktopStreamViewer] Three-finger tap = middle click",
            );
            handler.sendMouseButton?.(true, MOUSE_BUTTON_MIDDLE);
            handler.sendMouseButton?.(false, MOUSE_BUTTON_MIDDLE);
          } else if (totalFingers === 1 && !isDragging) {
            // Single tap = left click (but not if we just ended a drag)
            // Check if cursor ALREADY indicates a text field (from hover position)
            // Only focus hidden input if we're tapping on a text field to avoid keyboard flash
            const cssName = cursorCssNameRef.current;
            const imgCursor = cursorImageRef.current;
            const isAlreadyTextCursor =
              cssName === "text" ||
              cssName === "vertical-text" ||
              imgCursor?.cursorName === "text" ||
              imgCursor?.cursorName === "vertical-text" ||
              imgCursor?.cursorName?.includes("xterm") ||
              imgCursor?.cursorName?.includes("ibeam");

            // IMPORTANT: Focus hidden input IMMEDIATELY (within user gesture) for iOS keyboard
            // iOS only shows keyboard if focus happens directly from user gesture, not in setTimeout
            // But ONLY focus if cursor indicates text field to avoid keyboard flash on every tap
            // Only do this on phones (iPhone/Android), not tablets or desktops
            if (hiddenInputRef.current && isPhone && isAlreadyTextCursor) {
              hiddenInputRef.current.focus();
              console.log(
                "[DesktopStreamViewer] Focused hidden input on tap (text cursor detected, phone)",
              );
            }

            // Delay the click to allow for double-tap-drag detection
            // If a second tap comes before the timeout, this click is cancelled in handleTouchStart
            pendingClickTimeoutRef.current = setTimeout(() => {
              pendingClickTimeoutRef.current = null;
              console.log(
                "[DesktopStreamViewer] Single tap = left click (delayed)",
              );
              handler.sendMouseButton?.(true, MOUSE_BUTTON_LEFT);
              handler.sendMouseButton?.(false, MOUSE_BUTTON_LEFT);

              // After click is sent, check cursor type after delay (wait for remote to update cursor)
              // If cursor changed to text, focus to show keyboard. If not text, ensure blurred.
              setTimeout(() => {
                if (hiddenInputRef.current) {
                  // Use refs to avoid stale closure values
                  const cssNameNow = cursorCssNameRef.current;
                  const imgCursorNow = cursorImageRef.current;
                  const isTextCursor =
                    cssNameNow === "text" ||
                    cssNameNow === "vertical-text" ||
                    imgCursorNow?.cursorName === "text" ||
                    imgCursorNow?.cursorName === "vertical-text" ||
                    imgCursorNow?.cursorName?.includes("xterm") ||
                    imgCursorNow?.cursorName?.includes("ibeam");

                  if (isTextCursor) {
                    console.log(
                      "[DesktopStreamViewer] Text cursor confirmed - keeping virtual keyboard",
                    );
                  } else {
                    // Not a text cursor - dismiss keyboard
                    console.log(
                      "[DesktopStreamViewer] Non-text cursor - dismissing virtual keyboard",
                    );
                    hiddenInputRef.current.blur();
                    containerRef.current?.focus();
                  }
                }
              }, 300); // Wait for remote cursor update
            }, DOUBLE_TAP_THRESHOLD_MS);
          }
        }

        // Only record tap time for double-tap detection if it was a real tap
        if (wasTap && totalFingers === 1) {
          lastTapTimeRef.current = now;
        }

        // Stop any active edge-pan animation when touch ends
        stopEdgePan();

        // Don't delegate single-finger taps to StreamInput in trackpad mode
        // Clean up and return
        lastTouchPosRef.current = null;
        twoFingerStartYRef.current = null;
        pinchStartDistanceRef.current = null;
        pinchCenterRef.current = null;
        lastPinchCenterRef.current = null;
        return;
      }

      // Delegate to StreamInput for actual input handling (non-trackpad mode)
      handler.onTouchEnd(event.nativeEvent, rect);

      // Clean up touch tracking
      lastTouchPosRef.current = null;
      twoFingerStartYRef.current = null;
      pinchStartDistanceRef.current = null;
      pinchCenterRef.current = null;
      lastPinchCenterRef.current = null;
    },
    [
      getStreamRect,
      getInputHandler,
      touchMode,
      isDragging,
      width,
      height,
      stopEdgePan,
    ],
  );

  const handleTouchCancel = useCallback(
    (event: React.TouchEvent) => {
      const handler = getInputHandler();
      const rect = getStreamRect();
      if (!handler) return;

      lastTouchEndTimeRef.current = Date.now();

      // Cancel any pending click
      if (pendingClickTimeoutRef.current) {
        clearTimeout(pendingClickTimeoutRef.current);
        pendingClickTimeoutRef.current = null;
      }

      // Cancel any ongoing drag
      if (touchMode === "trackpad" && isDragging) {
        handler.sendMouseButton?.(false, MOUSE_BUTTON_LEFT);
        setIsDragging(false);
      }

      // Stop any active edge-pan animation
      stopEdgePan();

      handler.onTouchCancel?.(event.nativeEvent, rect);

      // Clean up touch tracking
      lastTouchPosRef.current = null;
      twoFingerStartYRef.current = null;
      pinchStartDistanceRef.current = null;
      pinchCenterRef.current = null;
      lastPinchCenterRef.current = null;
    },
    [getStreamRect, getInputHandler, touchMode, isDragging, stopEdgePan],
  );

  // Release mouse buttons that may be stuck after a drag ended outside the canvas
  const releaseMouseButtons = useCallback(() => {
    const input = getInputHandler();
    if (!input) return;
    for (let button = 0; button < 5; button++) {
      const fakeMouseEvent = new MouseEvent("mouseup", {
        button,
        bubbles: true,
        cancelable: true,
      });
      input.onMouseUp(fakeMouseEvent);
    }
  }, []);

  // Reset all input state - releases held keys and mouse buttons
  const resetInputState = useCallback(() => {
    const input = getInputHandler();
    if (!input) return;

    console.log(
      "[DesktopStreamViewer] Resetting input state (held keys + mouse buttons)",
    );

    // Release exactly the keys this viewer has sent as down. A blind keyup
    // for every modifier would release keys other viewers are holding.
    input.releaseAllKeys();
    releaseMouseButtons();
  }, []);

  // Attach native keyboard event listeners when connected
  useEffect(() => {
    if (!isConnected || !containerRef.current) return;

    const container = containerRef.current;

    // Helper to get input handler (WebSocketStream handles input for all quality modes)
    const getInput = () => {
      return streamRef.current && "getInput" in streamRef.current
        ? (streamRef.current as WebSocketStream).getInput()
        : null;
    };

    // Track last Escape press for double-Escape reset
    let lastEscapeTime = 0;

    // Track when a native paste event was handled so we can suppress the subsequent
    // bare 'v' keydown that macOS WKWebView fires after consuming the Cmd modifier.
    let pasteJustHandled = false;

    // WebKit (Safari, macOS app) shows a native "Paste" confirmation button when
    // the clipboard is read. While the user clicks it, the Cmd keyup never reaches
    // the stream, so the remote keeps Cmd (Super) held. Release every key this
    // viewer still holds whenever a paste finishes, however it finishes. The late
    // real keyup is then ignored because the key is no longer held.
    // After a paste releases held keys, the user may still be physically holding
    // a modifier (e.g. Cmd for a following Cmd+Z in Chrome). On the next forwarded
    // keydown, re-press any modifier the browser reports as held. In WebKit the
    // user has let go of Cmd to click the Paste button, so nothing is re-pressed.
    let resyncModifiersAfterPaste = false;
    const releaseAfterPaste = () => {
      getInput()?.releaseAllKeys();
      resyncModifiersAfterPaste = true;
    };

    // Sync clipboard content to remote and forward Ctrl+V keystroke.
    // Defined at useEffect scope so both handleKeyDown and handlePaste can use it.
    const syncAndPaste = (payload: TypesClipboardData, useShift: boolean) => {
      const sessionId = sessionIdRef.current;
      console.log(
        `[Paste DEBUG] syncAndPaste start: sessionId="${sessionId}" payload.type="${payload.type}" payload.length=${(payload.data || "").length}`,
      );
      const apiClient = helixApi.getApiClient();
      apiClient
        .v1ExternalAgentsClipboardCreate(sessionId, payload)
        .then(() => {
          console.log(
            `[Paste DEBUG] syncAndPaste API success — sending Ctrl+${useShift ? "Shift+" : ""}V to remote`,
          );
          showClipboardToast("Pasted", "success");

          // Forward Ctrl+V to remote (translate Cmd to Ctrl for Linux)
          // - User pressed Ctrl/Cmd+V → send Ctrl+V (for Zed, most GUI apps)
          // - User pressed Ctrl/Cmd+Shift+V → send Ctrl+Shift+V (for terminals)
          //
          // Send the full key sequence: LeftCtrl↓ [LeftShift↓] V↓ V↑ [LeftShift↑] LeftCtrl↑.
          // Sending only a synthetic event with ctrlKey:true is not sufficient — the
          // remote backend requires the modifier key to be pressed as a real key event.
          const input = getInput();
          if (input) {
            // Clear the held Cmd first so the remote sees Ctrl+V, not Super+Ctrl+V.
            // This also releases the user's real Shift, so shift-paste sends its
            // own Shift edges below: the backend ignores modifier bits and only
            // honours real key edges.
            input.releaseAllKeys();
            const key = (type: "keydown" | "keyup", code: string, k: string) =>
              new KeyboardEvent(type, {
                code,
                key: k,
                ctrlKey: type === "keydown" || code !== "ControlLeft",
                shiftKey: useShift,
                altKey: false,
                metaKey: false,
                bubbles: true,
                cancelable: true,
              });
            const v = useShift ? "V" : "v";
            input.onKeyDown(key("keydown", "ControlLeft", "Control"));
            if (useShift) input.onKeyDown(key("keydown", "ShiftLeft", "Shift"));
            input.onKeyDown(key("keydown", "KeyV", v));
            input.onKeyUp(key("keyup", "KeyV", v));
            if (useShift) input.onKeyUp(key("keyup", "ShiftLeft", "Shift"));
            input.onKeyUp(key("keyup", "ControlLeft", "Control"));
            // Modifiers the user is still physically holding are re-pressed
            // on their next keystroke (see pressMissingModifiers).
            resyncModifiersAfterPaste = true;

            console.log(
              `[Paste DEBUG] Ctrl+${useShift ? "Shift+" : ""}V key sequence sent to remote desktop`,
            );
          } else {
            console.warn(
              "[Clipboard] Paste keystroke detected but no input handler available",
            );
          }
        })
        .catch((err) => {
          releaseAfterPaste();
          console.error("[Clipboard] Failed to sync clipboard:", err);
          const errMsg = err instanceof Error ? err.message : String(err);
          showClipboardToast(`Paste failed: ${errMsg}`, "error");
        });
    };

    const handleKeyDown = (event: KeyboardEvent) => {
      // Debug: Update visual debug indicator for iPad troubleshooting
      setDebugKeyEvent(
        `↓ key="${event.key}" code="${event.code}" keyCode=${event.keyCode}`,
      );

      // Only process if container is focused
      if (document.activeElement !== container) {
        console.log(
          "[DesktopStreamViewer] KeyDown ignored - container not focused. Active element:",
          document.activeElement?.tagName,
        );
        return;
      }

      // CRITICAL: Filter out browser auto-repeat events!
      // When you hold a key, the browser fires repeated keydown events with event.repeat=true.
      // We must NOT forward these to the remote - the remote handles repeat via its own mechanisms.
      // Forwarding browser repeats causes key flooding and stuck key issues.
      if (event.repeat) {
        event.preventDefault();
        event.stopPropagation();
        return;
      }

      // On macOS, after a native paste event is handled, WKWebView fires a bare 'v' keydown
      // without metaKey (the Cmd modifier was consumed by the native responder chain).
      // Suppress it so we don't send a stray 'v' to the remote.
      if (event.code === "KeyV") {
        console.log(
          `[Paste DEBUG] KeyV keydown: metaKey=${event.metaKey} ctrlKey=${event.ctrlKey} shiftKey=${event.shiftKey} altKey=${event.altKey} pasteJustHandled=${pasteJustHandled} key="${event.key}"`,
        );
      }
      if (pasteJustHandled && event.code === "KeyV" && !event.metaKey && !event.ctrlKey) {
        console.log("[Paste DEBUG] Suppressing bare 'v' keydown after native paste");
        event.preventDefault();
        event.stopPropagation();
        return;
      }

      // Double-Escape to reset stuck modifiers
      if (event.code === "Escape") {
        const now = Date.now();
        if (now - lastEscapeTime < 500) {
          // 500ms window for double-press
          console.log(
            "[DesktopStreamViewer] Double-Escape detected - resetting input state",
          );
          resetInputState();
          event.preventDefault();
          event.stopPropagation();
          return;
        }
        lastEscapeTime = now;
      }

      // Intercept copy keystrokes for clipboard sync (cross-platform)
      const isCtrlC = event.ctrlKey && !event.shiftKey && event.code === "KeyC";
      const isCmdC = event.metaKey && !event.shiftKey && event.code === "KeyC";
      const isCtrlShiftC =
        event.ctrlKey && event.shiftKey && event.code === "KeyC";
      const isCmdShiftC =
        event.metaKey && event.shiftKey && event.code === "KeyC";
      const isCopyKeystroke = isCtrlC || isCmdC || isCtrlShiftC || isCmdShiftC;

      // Check if user has selected text outside the container - if so, let browser handle copy
      const selection = window.getSelection();
      const hasExternalSelection =
        selection &&
        selection.toString().length > 0 &&
        selection.anchorNode &&
        !container.contains(selection.anchorNode);
      if (hasExternalSelection && isCopyKeystroke) {
        console.log(
          "[DesktopStreamViewer] Text selected outside container - letting browser handle copy",
        );
        return; // Don't preventDefault, let browser copy the selected text
      }

      if (isCopyKeystroke && sessionIdRef.current) {
        event.preventDefault();
        event.stopPropagation();
        const sessionId = sessionIdRef.current;
        // This copy writes the local clipboard itself; ignore the bridge's
        // clipboardChanged announcements for it.
        copyInFlightRef.current = true;
        const apiClient = helixApi.getApiClient();

        // Snapshot the pre-copy clipboard hash in parallel with forwarding
        // the keystroke. Used by the poll loop below to detect "the
        // clipboard just changed". If the snapshot fetch itself fails we
        // fall back to "first non-empty response wins".
        const beforeHashPromise: Promise<string> = apiClient
          .v1ExternalAgentsClipboardDetail(sessionId)
          .then((r) => hashClipboardData(r.data))
          .catch(() => "");

        // Forward Ctrl+C to remote (Linux uses Ctrl, not Cmd).
        // Send the full sequence: LeftCtrl down → C down → C up → LeftCtrl up.
        const input = getInput();
        if (input) {
          console.log(
            "[Clipboard] Copy keystroke detected, forwarding Ctrl+C to remote",
          );
          const ctrlDownForCopy = new KeyboardEvent("keydown", {
            code: "ControlLeft",
            key: "Control",
            ctrlKey: true,
            shiftKey: event.shiftKey,
            altKey: false,
            metaKey: false,
            bubbles: true,
            cancelable: true,
          });
          input.onKeyDown(ctrlDownForCopy);

          const ctrlCDown = new KeyboardEvent("keydown", {
            code: "KeyC",
            key: "c",
            ctrlKey: true,
            shiftKey: event.shiftKey,
            altKey: false,
            metaKey: false,
            bubbles: true,
            cancelable: true,
          });
          input.onKeyDown(ctrlCDown);

          const ctrlCUp = new KeyboardEvent("keyup", {
            code: "KeyC",
            key: "c",
            ctrlKey: true,
            shiftKey: event.shiftKey,
            altKey: false,
            metaKey: false,
            bubbles: true,
            cancelable: true,
          });
          input.onKeyUp(ctrlCUp);

          const ctrlUpForCopy = new KeyboardEvent("keyup", {
            code: "ControlLeft",
            key: "Control",
            ctrlKey: false,
            shiftKey: event.shiftKey,
            altKey: false,
            metaKey: false,
            bubbles: true,
            cancelable: true,
          });
          input.onKeyUp(ctrlUpForCopy);
          console.log("[Clipboard] Ctrl+C key sequence sent to remote desktop");
        } else {
          console.warn(
            "[Clipboard] Copy keystroke detected but no input handler available",
          );
        }

        // Bounded poll: ask the API every ~30ms for up to ~500ms, resolve
        // as soon as the clipboard hash differs from the pre-copy snapshot.
        // Replaces the previous unconditional setTimeout(300ms). On WebKit
        // the result is consumed by deferred-resolution ClipboardItem
        // promises, which keep the local write anchored to the user gesture
        // (required by Safari's stricter Async Clipboard API enforcement —
        // see https://webkit.org/blog/10855/async-clipboard-api/).
        const POLL_INTERVAL_MS = 30;
        const POLL_DEADLINE_MS = 500;
        const fetchPromise: Promise<TypesClipboardData> = (async () => {
          const beforeHash = await beforeHashPromise;
          const pollStart = performance.now();
          const deadline = pollStart + POLL_DEADLINE_MS;
          let lastData: TypesClipboardData = { type: "text", data: "" };
          while (performance.now() < deadline) {
            try {
              const r =
                await apiClient.v1ExternalAgentsClipboardDetail(sessionId);
              lastData = r.data;
              if (hashClipboardData(lastData) !== beforeHash) {
                console.log(
                  `[Clipboard] poll resolved in ${Math.round(performance.now() - pollStart)}ms (type=${lastData?.type})`,
                );
                return lastData;
              }
            } catch {
              // Transient — keep polling until deadline.
            }
            await new Promise((res) => setTimeout(res, POLL_INTERVAL_MS));
          }
          console.log(
            `[Clipboard] poll hit ${POLL_DEADLINE_MS}ms deadline without change (type=${lastData?.type})`,
          );
          return lastData;
        })();

        // WebKit, plain browser (not iframe) with ClipboardItem support:
        // synchronously start the gesture-anchored write. The promises are
        // resolved later but the call itself happens inside the user gesture
        // task, satisfying WebKit's strict "must be triggered during a user
        // gesture" rule. The cost is the placeholder PNG alongside text
        // copies, which image-preferring paste targets (WhatsApp, our own
        // composer before it learned to ignore it) pick over the text.
        if (
          isWebKit &&
          !isInIframe &&
          typeof ClipboardItem !== "undefined" &&
          navigator.clipboard?.write
        ) {
          // Per-MIME Blob promises. Each resolves with the real Blob if the
          // fetched type matches, or a stand-in of that type if not.
          const textBlobPromise: Promise<Blob> = fetchPromise.then((d) => {
            if (d?.type === "text" && d.data) {
              return new Blob([d.data], { type: "text/plain" });
            }
            return new Blob([], { type: "text/plain" });
          });
          const imageBlobPromise: Promise<Blob> = fetchPromise.then((d) => {
            if (d?.type === "image" && d.data) {
              return new Blob([base64ToBytes(d.data)], { type: "image/png" });
            }
            // Not an image copy: a valid 1x1 transparent PNG, NOT a zero-byte
            // Blob — a write whose image/png representation can't be decoded
            // is rejected outright, discarding the valid text/plain with it.
            return new Blob([base64ToBytes(PLACEHOLDER_PNG_BASE64)], {
              type: "image/png",
            });
          });

          const supportsImage =
            typeof (
              ClipboardItem as unknown as {
                supports?: (mime: string) => boolean;
              }
            ).supports === "function"
              ? (
                  ClipboardItem as unknown as {
                    supports: (mime: string) => boolean;
                  }
                ).supports("image/png")
              : true;

          const clipboardItem = supportsImage
            ? new ClipboardItem({
                "text/plain": textBlobPromise,
                "image/png": imageBlobPromise,
              })
            : new ClipboardItem({ "text/plain": textBlobPromise });

          navigator.clipboard
            .write([clipboardItem])
            .then(() =>
              fetchPromise.then((d) => {
                lastSyncedClipboardHashRef.current = hashClipboardData(d);
                const kind = d?.type === "image" ? "image" : "text";
                showClipboardToast(`Copied ${kind}`, "success");
              }),
            )
            .catch((err) => {
              console.warn("[Clipboard] local write blocked:", err);
              showClipboardToast(
                "Copied on remote — local clipboard blocked",
                "error",
              );
            })
            .finally(() => {
              copyInFlightRef.current = false;
            });
        } else {
          // Chromium/Firefox, iframes (postMessage bridge) and browsers
          // without ClipboardItem: resolve the fetch first, then write only
          // the representation the remote actually produced — no
          // placeholder. The ≤500ms poll stays well inside the transient
          // user-activation window. The iframe path routes through the
          // parent's NSPasteboard bridge for both text and image (App.tsx
          // handles the mime discriminator).
          fetchPromise
            .then(async (d) => {
              if (d?.type === "text" && d.data) {
                await clipboardWrite({ mime: "text/plain", text: d.data });
                lastSyncedClipboardHashRef.current = hashClipboardData(d);
                showClipboardToast("Copied text", "success");
              } else if (d?.type === "image" && d.data) {
                await clipboardWrite({ mime: "image/png", base64: d.data });
                lastSyncedClipboardHashRef.current = hashClipboardData(d);
                showClipboardToast("Copied image", "success");
              } else {
                showClipboardToast("Clipboard empty", "error");
              }
            })
            .catch((err) => {
              console.error("[Clipboard] local write failed:", err);
              const msg = err instanceof Error ? err.message : String(err);
              showClipboardToast(
                `Copied on remote — local sync failed: ${msg}`,
                "error",
              );
            })
            .finally(() => {
              copyInFlightRef.current = false;
            });
        }

        return;
      }

      // "Type clipboard": Ctrl/Cmd+Alt+V (see typeClipboard).
      if (
        (event.ctrlKey || event.metaKey) &&
        event.altKey &&
        !event.shiftKey &&
        event.code === "KeyV"
      ) {
        event.preventDefault();
        event.stopPropagation();
        typeClipboardRef.current();
        return;
      }

      // Intercept paste keystrokes for clipboard sync (cross-platform)
      const isCtrlV =
        event.ctrlKey && !event.shiftKey && !event.altKey && event.code === "KeyV";
      const isCmdV =
        event.metaKey && !event.shiftKey && !event.altKey && event.code === "KeyV";
      const isCtrlShiftV =
        event.ctrlKey && event.shiftKey && event.code === "KeyV";
      const isCmdShiftV =
        event.metaKey && event.shiftKey && event.code === "KeyV";
      const isPasteKeystroke = isCtrlV || isCmdV || isCtrlShiftV || isCmdShiftV;

      if (isPasteKeystroke && sessionIdRef.current) {
        event.preventDefault();
        event.stopPropagation();

        // Remember which keystroke the user pressed so we can forward the same one
        const userPressedShift = event.shiftKey;
        console.log(
          `[Paste DEBUG] Paste keystroke detected: shift=${userPressedShift} isInIframe=${isInIframe}`,
        );

        // Skip if clipboard API is not available and not in iframe.
        // (Iframe path routes through the parent's NSPasteboard bridge,
        // which works even when navigator.clipboard is blocked.)
        if (!navigator.clipboard && !isInIframe) {
          console.warn("[Clipboard] Clipboard API not available");
          showClipboardToast("Clipboard not available", "error");
          releaseAfterPaste();
          return;
        }

        clipboardReadAny()
          .then((result) => {
            console.log(
              `[Paste DEBUG] clipboardReadAny returned mime=${result.mime}`,
            );
            if (result.mime === "empty") {
              console.warn("[Clipboard] Empty clipboard, ignoring paste");
              showClipboardToast("Clipboard is empty", "error");
              releaseAfterPaste();
              return;
            }
            if (result.mime === "image/png") {
              console.log(
                `[Clipboard] Pasting image (${result.base64.length} base64 chars)`,
              );
              syncAndPaste(
                { type: "image", data: result.base64 },
                userPressedShift,
              );
              return;
            }
            console.log(
              `[Paste DEBUG] text (length=${result.text?.length})`,
            );
            syncAndPaste(
              { type: "text", data: result.text },
              userPressedShift,
            );
          })
          .catch((err) => {
            releaseAfterPaste();
            console.error("[Clipboard] Failed to read clipboard:", err);
            const errMsg = err instanceof Error ? err.message : String(err);
            showClipboardToast(`Paste failed: ${errMsg}`, "error");
          });

        return; // Don't fall through to default handler
      }

      if (event.code === "KeyV") {
        console.log(
          `[Paste DEBUG] KeyV FALLING THROUGH TO REMOTE — pasteJustHandled=${pasteJustHandled} metaKey=${event.metaKey} ctrlKey=${event.ctrlKey}`,
        );
      }
      const forwardInput = getInput();
      if (forwardInput && resyncModifiersAfterPaste) {
        resyncModifiersAfterPaste = false;
        forwardInput.pressMissingModifiers(event);
      }
      forwardInput?.onKeyDown(event);
      // Prevent browser default behavior (e.g., Tab moving focus, Ctrl+W closing tab)
      // This ensures all keys are passed through to the remote desktop
      event.preventDefault();
      event.stopPropagation();
    };

    const handleKeyUp = (event: KeyboardEvent) => {
      // Only process if container is focused
      if (document.activeElement !== container) {
        console.log(
          "[DesktopStreamViewer] KeyUp ignored - container not focused. Active element:",
          document.activeElement?.tagName,
        );
        return;
      }

      // Suppress keyup for copy keystrokes (we synthesize complete keydown+keyup in handleKeyDown)
      const isCtrlC = event.ctrlKey && !event.shiftKey && event.code === "KeyC";
      const isCmdC = event.metaKey && !event.shiftKey && event.code === "KeyC";
      const isCtrlShiftC =
        event.ctrlKey && event.shiftKey && event.code === "KeyC";
      const isCmdShiftC =
        event.metaKey && event.shiftKey && event.code === "KeyC";
      const isCopyKeystroke = isCtrlC || isCmdC || isCtrlShiftC || isCmdShiftC;

      if (isCopyKeystroke) {
        // Suppress keyup for copy - we already sent complete keydown+keyup in clipboard handler
        event.preventDefault();
        event.stopPropagation();
        return;
      }

      // Suppress keyup for paste keystrokes (we synthesize complete keydown+keyup in handleKeyDown)
      const isCtrlV = event.ctrlKey && !event.shiftKey && event.code === "KeyV";
      const isCmdV = event.metaKey && !event.shiftKey && event.code === "KeyV";
      const isCtrlShiftV =
        event.ctrlKey && event.shiftKey && event.code === "KeyV";
      const isCmdShiftV =
        event.metaKey && event.shiftKey && event.code === "KeyV";
      const isPasteKeystroke = isCtrlV || isCmdV || isCtrlShiftV || isCmdShiftV;

      if (isPasteKeystroke) {
        // Suppress keyup for paste - we already sent complete keydown+keyup in clipboard handler
        event.preventDefault();
        event.stopPropagation();
        return;
      }

      // Also suppress the bare 'v' keyup that follows a native paste on macOS
      if (pasteJustHandled && event.code === "KeyV" && !event.metaKey && !event.ctrlKey) {
        event.preventDefault();
        event.stopPropagation();
        return;
      }

      getInput()?.onKeyUp(event);
      // Prevent browser default behavior to ensure all keys are passed through
      event.preventDefault();
      event.stopPropagation();
    };

    // Handle beforeinput for Android virtual keyboards and swipe typing
    // Android sends key="Unidentified" for virtual keyboard presses, but beforeinput
    // gives us the actual text being inserted. This also handles swipe/gesture typing.
    const handleBeforeInput = (event: Event) => {
      // Only process if container is focused
      if (document.activeElement !== container) {
        return;
      }

      const inputEvent = event as InputEvent;
      console.log(
        `[Paste DEBUG] beforeinput on container: inputType="${inputEvent.inputType}" dataLength=${inputEvent.data?.length ?? 0} isComposing=${inputEvent.isComposing}`,
      );

      const input = getInput();
      if (input && input.onBeforeInput(inputEvent)) {
        // Handler consumed the event - prevent default to avoid duplicate input
        event.preventDefault();
      }
    };

    // Handle native paste events (macOS Edit Menu → Cmd+V fires a 'paste' DOM event,
    // not a keydown with metaKey=true). This is the primary cause of the "first paste
    // sends bare 'v'" bug: the OS consumes the Cmd modifier, fires a paste event, then
    // fires a keydown for 'v' without metaKey. We intercept the paste event here and
    // set pasteJustHandled so the subsequent bare 'v' keydown/keyup are suppressed.
    const handlePaste = (event: ClipboardEvent) => {
      const activeEl = document.activeElement;
      console.log(
        `[Paste DEBUG] paste event fired. activeElement=${activeEl?.tagName}#${activeEl?.id}.${activeEl?.className} isContainer=${activeEl === container} hasSession=${!!sessionIdRef.current} clipboardDataTypes=${event.clipboardData ? Array.from(event.clipboardData.types).join(",") : "null"}`,
      );

      // Only handle when our container is focused
      if (document.activeElement !== container) {
        console.log("[Paste DEBUG] Ignoring paste — container not focused");
        return;
      }
      if (!sessionIdRef.current) {
        console.log("[Paste DEBUG] Ignoring paste — no sessionId");
        return;
      }

      event.preventDefault();
      event.stopPropagation();

      // Mark that we handled a paste so the subsequent bare 'v' keydown can be suppressed
      pasteJustHandled = true;
      setTimeout(() => {
        pasteJustHandled = false;
      }, 200);

      console.log(
        "[Clipboard] Native paste event intercepted, syncing local → remote",
      );

      // event.clipboardData is available synchronously for trusted paste events.
      // Prefer image when present (matches paste behaviour in image-aware apps);
      // fall back to text; final fallback is an async read through our bridge.
      const imageFile = Array.from(event.clipboardData?.files || []).find(
        (f) => f.type === "image/png" || f.type === "image/jpeg",
      );
      if (imageFile) {
        imageFile.arrayBuffer().then((buf) => {
          const base64 = btoa(
            String.fromCharCode(...new Uint8Array(buf)),
          );
          syncAndPaste({ type: "image", data: base64 }, false);
        });
        return;
      }

      const text = event.clipboardData?.getData("text/plain");
      if (text) {
        syncAndPaste({ type: "text", data: text }, false);
        return;
      }

      // No data in clipboardData — fall back to async read (handles iframe
      // case where the parent's NSPasteboard has data we can pull over).
      clipboardReadAny().then((result) => {
        if (result.mime === "empty") {
          showClipboardToast("Clipboard is empty", "error");
          releaseAfterPaste();
          return;
        }
        if (result.mime === "image/png") {
          syncAndPaste({ type: "image", data: result.base64 }, false);
          return;
        }
        syncAndPaste({ type: "text", data: result.text }, false);
      });
    };

    const markViewerInput = () => {
      lastViewerInputRef.current = Date.now();
    };

    // Reset input state when window regains focus (prevents stuck modifiers after Alt+Tab)
    const handleWindowFocus = () => {
      console.log(
        "[DesktopStreamViewer] Window regained focus - resetting input state to prevent desync",
      );
      resetInputState();
    };

    // Once focus leaves the stream (Cmd/Ctrl+Tab, clicking the chat box, an OS
    // shortcut) or the page is hidden, keyups go elsewhere and are never
    // forwarded. Release held keys now so none stays down on the shared desktop.
    const releaseHeldKeys = () => {
      getInput()?.releaseAllKeys();
    };
    const handleVisibilityChange = () => {
      if (document.visibilityState === "hidden") {
        releaseHeldKeys();
      }
    };

    // Attach to container, not document (so we only capture when focused)
    container.addEventListener("focusout", releaseHeldKeys);
    document.addEventListener("visibilitychange", handleVisibilityChange);
    window.addEventListener("pagehide", releaseHeldKeys);
    container.addEventListener("pointerdown", markViewerInput, true);
    container.addEventListener("keydown", markViewerInput, true);
    container.addEventListener("keydown", handleKeyDown);
    container.addEventListener("keyup", handleKeyUp);
    container.addEventListener("beforeinput", handleBeforeInput);
    window.addEventListener("focus", handleWindowFocus);
    // Listen on document to catch native paste events (macOS Edit Menu Cmd+V fires
    // a 'paste' DOM event rather than a keydown with metaKey=true)
    document.addEventListener("paste", handlePaste);

    return () => {
      container.removeEventListener("focusout", releaseHeldKeys);
      document.removeEventListener("visibilitychange", handleVisibilityChange);
      window.removeEventListener("pagehide", releaseHeldKeys);
      container.removeEventListener("pointerdown", markViewerInput, true);
      container.removeEventListener("keydown", markViewerInput, true);
      container.removeEventListener("keydown", handleKeyDown);
      container.removeEventListener("keyup", handleKeyUp);
      container.removeEventListener("beforeinput", handleBeforeInput);
      window.removeEventListener("focus", handleWindowFocus);
      document.removeEventListener("paste", handlePaste);
    };
  }, [isConnected, resetInputState]);

  // Focus container when clicking anywhere in the viewer
  // On phones (iPhone/Android), show/hide virtual keyboard based on cursor type
  // This is disabled on tablets since they often have hardware keyboards
  const handleContainerClick = useCallback(() => {
    if (isPhone && hiddenInputRef.current) {
      // Check if cursor is a text cursor (indicates text field is focused in remote desktop)
      // Text cursors: 'text', 'vertical-text', or cursorName containing 'text' or 'xterm'
      const isTextCursor =
        cursorCssName === "text" ||
        cursorCssName === "vertical-text" ||
        cursorImage?.cursorName === "text" ||
        cursorImage?.cursorName === "vertical-text" ||
        cursorImage?.cursorName?.includes("xterm") ||
        cursorImage?.cursorName?.includes("ibeam");

      if (isTextCursor) {
        // Focus hidden input to trigger virtual keyboard
        hiddenInputRef.current.focus();
        console.log(
          "[DesktopStreamViewer] Text cursor detected - showing virtual keyboard (phone)",
        );
      } else {
        // Blur hidden input to dismiss virtual keyboard
        hiddenInputRef.current.blur();
        // Focus container for keyboard events (hardware keyboard still works)
        containerRef.current?.focus();
        console.log(
          "[DesktopStreamViewer] Non-text cursor - dismissing virtual keyboard (phone)",
        );
      }
    } else if (containerRef.current) {
      containerRef.current.focus();
    }
  }, [cursorCssName, cursorImage, isPhone]);

  // Compute native CSS cursor style from cursor image or CSS name
  // Local user sees native cursor (no glowing overlay), remote users see glowing cursors
  const nativeCursorStyle = (() => {
    if (!isConnected) return "default";
    if (!cursorVisible) return "none";

    // If we have a cursor image with URL, use it as a custom cursor
    if (cursorImage?.imageUrl) {
      // CSS cursor: url(image) hotspotX hotspotY, fallback
      return `url(${cursorImage.imageUrl}) ${cursorImage.hotspotX} ${cursorImage.hotspotY}, auto`;
    }

    // If we have a CSS cursor name (from GNOME headless), use it directly
    if (cursorCssName) {
      return cursorCssName;
    }

    // Default fallback
    return "default";
  })();

  return (
    <Box
      ref={containerRef}
      className={`${className} desktop-stream-viewer`}
      data-video-container="true"
      tabIndex={0}
      onClick={handleContainerClick}
      sx={{
        // Normal mode: relative positioning within parent
        // iOS fullscreen mode: fixed positioning covering entire viewport
        // When keyboard is open on phones, use fixed positioning to stay above keyboard
        position: isIOSFullscreen
          ? "fixed"
          : keyboardHeight > 0
            ? "fixed"
            : "relative",
        top: isIOSFullscreen
          ? 0
          : keyboardHeight > 0
            ? Math.max(0, viewportOffset)
            : undefined,
        left: isIOSFullscreen ? 0 : keyboardHeight > 0 ? 0 : undefined,
        right: isIOSFullscreen ? 0 : keyboardHeight > 0 ? 0 : undefined,
        bottom: isIOSFullscreen ? 0 : undefined,
        width: isIOSFullscreen
          ? "100vw"
          : keyboardHeight > 0
            ? "100vw"
            : "100%",
        // Use dvh (dynamic viewport height) for iOS Safari toolbar handling
        // Falls back to vh for older browsers
        // When virtual keyboard is open, use the visible viewport height
        height: isIOSFullscreen
          ? "100dvh"
          : keyboardHeight > 0
            ? `calc(100vh - ${keyboardHeight}px - ${viewportOffset}px)`
            : "100%",
        // Ensure content doesn't overflow above the visible area
        maxHeight:
          keyboardHeight > 0 ? `calc(100vh - ${keyboardHeight}px)` : undefined,
        minHeight: isIOSFullscreen ? undefined : keyboardHeight > 0 ? 150 : 400,
        // High z-index for iOS fullscreen to cover everything, or keyboard open
        zIndex: isIOSFullscreen ? 9999 : keyboardHeight > 0 ? 1000 : undefined,
        // Letterbox/pillarbox bars around the streamed video. Match the page
        // background so a light-mode desktop reads as fully light, not "light
        // desktop in a black frame".
        backgroundColor: lightTheme.isLight ? "#f4f4f4" : "#000",
        display: "flex",
        flexDirection: "column",
        outline: "none",
        // Prevent iOS tap highlight (blue rectangle on touch)
        WebkitTapHighlightColor: "transparent",
        WebkitTouchCallout: "none",
        WebkitUserSelect: "none",
        userSelect: "none",
        // Clip zoomed content that extends beyond container bounds
        overflow: "hidden",
        // Prevent Safari bounce/rubber-band scrolling on this container only
        // This allows Chrome swipe navigation to work on other pages
        overscrollBehavior: "none",
        // Cursor is hidden only on the canvas element, not the container
        // This ensures the cursor is visible in the black letterbox/pillarbox bars
        // Fallback height for iOS when dvh isn't supported
        "@supports not (height: 100dvh)": isIOSFullscreen
          ? {
              height: "-webkit-fill-available",
            }
          : {},
      }}
    >
      {/* Hidden input for iOS/iPad virtual keyboard support */}
      {/* iOS only shows keyboard when focus() is called directly within a user gesture */}
      {/* (not in setTimeout or Promise.then - those lose the gesture context) */}
      <input
        ref={hiddenInputRef}
        type="text"
        inputMode="text"
        autoComplete="off"
        autoCorrect="off"
        autoCapitalize="off"
        spellCheck={false}
        style={{
          position: "absolute",
          top: 0,
          left: 0,
          width: 1,
          height: 1,
          opacity: 0,
          pointerEvents: "none",
          fontSize: 16, // Prevents iOS auto-zoom on focus
        }}
        onKeyDown={(e) => {
          // Forward keyboard events to the stream input handler
          console.log(
            "[DesktopStreamViewer] Hidden input keydown:",
            e.key,
            e.code,
          );
          const input = streamRef.current?.getInput();
          if (input) {
            input.onKeyDown(e.nativeEvent);
          }
          e.preventDefault();
        }}
        onKeyUp={(e) => {
          console.log(
            "[DesktopStreamViewer] Hidden input keyup:",
            e.key,
            e.code,
          );
          const input = streamRef.current?.getInput();
          if (input) {
            input.onKeyUp(e.nativeEvent);
          }
          e.preventDefault();
        }}
        onBeforeInput={(e) => {
          // Handle beforeinput for swipe/gesture typing (Gboard, SwiftKey, etc.)
          // This fires before input, giving us access to the full text being inserted
          const inputEvent = e.nativeEvent as InputEvent;
          const inputType = inputEvent.inputType;
          const data = inputEvent.data;

          // insertText is used for swipe typing and autocomplete
          if (
            data &&
            (inputType === "insertText" ||
              inputType === "insertCompositionText")
          ) {
            console.log(
              "[DesktopStreamViewer] Hidden input beforeinput:",
              inputType,
              data,
            );
            const input = streamRef.current?.getInput();
            if (input) {
              // Send the complete text (handles multi-character swipe results)
              input.sendTextAsKeysyms(data);
            }
            e.preventDefault();
          }
        }}
        onInput={(e) => {
          // Fallback: Handle text input from virtual keyboard (iOS sends input events, not keydown)
          // This may fire after beforeinput, but we prevent default in beforeinput to avoid duplicates
          const inputEvent = e.nativeEvent as InputEvent;
          const data = inputEvent.data;
          if (data && !e.defaultPrevented) {
            console.log(
              "[DesktopStreamViewer] Hidden input text (fallback):",
              data,
            );
            const input = streamRef.current?.getInput();
            if (input) {
              input.sendTextAsKeysyms(data);
            }
          }
          // Clear the input to prevent accumulation
          (e.target as HTMLInputElement).value = "";
        }}
        onCompositionEnd={(e) => {
          // Handle composition end for IME and some swipe keyboards
          // This fires when the user completes a composition (e.g., selects from IME suggestions)
          const data = e.data;
          if (data) {
            console.log(
              "[DesktopStreamViewer] Hidden input compositionEnd:",
              data,
            );
            const input = streamRef.current?.getInput();
            if (input) {
              // Send the complete composed text
              input.sendTextAsKeysyms(data);
            }
          }
          // Clear the input
          (e.target as HTMLInputElement).value = "";
        }}
      />

      {/* Toolbar - always visible so user can reconnect/access controls */}
      {/* z-index 1100 ensures toolbar is above connection overlay (z-index 1000) */}
      <Box
        sx={{
          position: "absolute",
          top: 8,
          left: "50%",
          transform: "translateX(-50%)",
          zIndex: 1100,
          backgroundColor: "rgba(0,0,0,0.7)",
          borderRadius: 1,
          display: "flex",
          flexWrap: "wrap",
          justifyContent: "center",
          gap: 0.5,
          px: 0.5,
          py: 0.5,
          maxWidth: "calc(100vw - 16px)",
          cursor: "default", // Show normal cursor in toolbar for usability
          pointerEvents: "auto", // Ensure toolbar captures pointer events on iPad
        }}
        onClick={(e) => e.stopPropagation()} // Prevent clicks from reaching canvas
        onPointerDown={(e) => e.stopPropagation()} // Prevent pointer events from reaching canvas
      >
        {/* Control icons group - stays together, doesn't wrap internally */}
        <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
          <Tooltip
            title="Reconnect to streaming server"
            arrow
            slotProps={{
              popper: { disablePortal: true, sx: { zIndex: 10000 } },
            }}
          >
            <span>
              <IconButton
                size={toolbarIconSize as "small" | "medium"}
                onClick={() => {
                  setReconnectClicked(true);
                  reconnect(1000, "Reconnecting...");
                }}
                sx={{ color: "white" }}
                disabled={reconnectClicked || isConnecting}
              >
                {reconnectClicked || isConnecting ? (
                  <CircularProgress size={16} sx={{ color: "white" }} />
                ) : (
                  <Refresh fontSize={toolbarFontSize as "small" | "medium"} />
                )}
              </IconButton>
            </span>
          </Tooltip>
          <Tooltip
            title="Stats for nerds - show streaming statistics"
            arrow
            slotProps={{
              popper: { disablePortal: true, sx: { zIndex: 10000 } },
            }}
          >
            <IconButton
              size={toolbarIconSize as "small" | "medium"}
              onClick={() => setShowStats(!showStats)}
              sx={{ color: showStats ? "primary.main" : "white" }}
            >
              <BarChart fontSize={toolbarFontSize as "small" | "medium"} />
            </IconButton>
          </Tooltip>
          <Tooltip
            title="Charts - visualize throughput, RTT, and bitrate over time"
            arrow
            slotProps={{
              popper: { disablePortal: true, sx: { zIndex: 10000 } },
            }}
          >
            <IconButton
              size={toolbarIconSize as "small" | "medium"}
              onClick={() => setShowCharts(!showCharts)}
              sx={{ color: showCharts ? "primary.main" : "white" }}
            >
              <Timeline fontSize={toolbarFontSize as "small" | "medium"} />
            </IconButton>
          </Tooltip>
          <Tooltip
            title="Type clipboard into the desktop as keystrokes (Ctrl/Cmd+Alt+V) - for fields that block paste"
            arrow
            slotProps={{
              popper: { disablePortal: true, sx: { zIndex: 10000 } },
            }}
          >
            <IconButton
              size={toolbarIconSize as "small" | "medium"}
              onClick={typeClipboard}
              sx={{ color: "white" }}
            >
              <KeyboardIcon fontSize={toolbarFontSize as "small" | "medium"} />
            </IconButton>
          </Tooltip>
          {hostHasPasswordPanel && (
            <Tooltip
              title="Fill from Passwords - pick a login from your password manager, then paste it with Cmd+V"
              arrow
              slotProps={{
                popper: { disablePortal: true, sx: { zIndex: 10000 } },
              }}
            >
              <IconButton
                aria-label="Fill from Passwords"
                size={toolbarIconSize as "small" | "medium"}
                onClick={() =>
                  window.parent.postMessage(
                    { type: "helix-open-password-panel" },
                    "*",
                  )
                }
                sx={{ color: "white" }}
              >
                <LockIcon fontSize={toolbarFontSize as "small" | "medium"} />
              </IconButton>
            </Tooltip>
          )}
          {/* Quality mode toggle: Video → Screenshots */}
          <Tooltip
            title={
              modeSwitchCooldown
                ? "Please wait..."
                : qualityMode === "video"
                  ? "Video streaming (60fps) — Click for Screenshot mode"
                  : "Screenshot mode — Click for Video streaming"
            }
            arrow
            slotProps={{
              popper: { disablePortal: true, sx: { zIndex: 10000 } },
            }}
          >
            <span>
              <IconButton
                size={toolbarIconSize as "small" | "medium"}
                disabled={modeSwitchCooldown}
                onClick={() => {
                  // Toggle: video ↔ screenshot
                  setModeSwitchCooldown(true);
                  setQualityMode((prev) =>
                    prev === "video" ? "screenshot" : "video",
                  );
                  setTimeout(() => setModeSwitchCooldown(false), 3000); // 3 second cooldown
                }}
                sx={{
                  color:
                    qualityMode === "video"
                      ? "#4caf50" // Green for video streaming
                      : "#ff9800", // Orange for screenshot mode
                }}
              >
                {qualityMode === "video" ? (
                  <Speed fontSize={toolbarFontSize as "small" | "medium"} />
                ) : (
                  <CameraAlt fontSize={toolbarFontSize as "small" | "medium"} />
                )}
              </IconButton>
            </span>
          </Tooltip>
          {/* Touch mode toggle: Direct touch ↔ Trackpad mode (only on touch devices) */}
          {hasTouchCapability && (
            <Tooltip
              title={
                touchMode === "direct"
                  ? "Direct touch — Tap on screen position. Click for Trackpad mode"
                  : "Trackpad mode — Drag to move cursor, tap to click. Click for Direct touch"
              }
              arrow
              slotProps={{
                popper: { disablePortal: true, sx: { zIndex: 10000 } },
              }}
            >
              <IconButton
                size={toolbarIconSize as "small" | "medium"}
                onClick={() =>
                  setTouchMode((prev) =>
                    prev === "direct" ? "trackpad" : "direct",
                  )
                }
                sx={{
                  color: touchMode === "trackpad" ? "#2196f3" : "white", // Blue when trackpad mode active
                }}
              >
                {touchMode === "direct" ? (
                  <TouchApp fontSize={toolbarFontSize as "small" | "medium"} />
                ) : (
                  <PanTool fontSize={toolbarFontSize as "small" | "medium"} />
                )}
              </IconButton>
            </Tooltip>
          )}
          {/* Zoom indicator (on touch devices) - shows when zoomed, tap to reset */}
          {hasTouchCapability && zoomLevel > 1 && (
            <Tooltip
              title="Tap to reset zoom"
              arrow
              slotProps={{
                popper: { disablePortal: true, sx: { zIndex: 10000 } },
              }}
            >
              <Button
                size={toolbarIconSize as "small" | "medium"}
                onClick={() => {
                  setZoomLevel(1);
                  setPanOffset({ x: 0, y: 0 });
                }}
                sx={{
                  color: "white",
                  backgroundColor: "rgba(33, 150, 243, 0.8)",
                  minWidth: "auto",
                  px: 1,
                  py: 0.25,
                  fontSize: "0.75rem",
                  fontWeight: "bold",
                  "&:hover": {
                    backgroundColor: "rgba(33, 150, 243, 1)",
                  },
                }}
              >
                {zoomLevel.toFixed(1)}x
              </Button>
            </Tooltip>
          )}
          {/* Bitrate selector - hidden in screenshot mode (has its own adaptive quality) */}
          {qualityMode !== "screenshot" && (
            <Tooltip
              title="Select streaming bitrate"
              arrow
              slotProps={{
                popper: { disablePortal: true, sx: { zIndex: 10000 } },
              }}
            >
              <Button
                size={toolbarIconSize as "small" | "medium"}
                onClick={(e) => setBitrateMenuAnchor(e.currentTarget)}
                sx={{
                  color: "white",
                  minWidth: "auto",
                  px: 1,
                  fontSize: "0.7rem",
                  textTransform: "none",
                }}
              >
                {userBitrate ?? requestedBitrate}M
              </Button>
            </Tooltip>
          )}
          <Menu
            anchorEl={bitrateMenuAnchor}
            open={Boolean(bitrateMenuAnchor)}
            onClose={() => setBitrateMenuAnchor(null)}
            container={containerRef.current} // Render in main container (not transformed toolbar) for correct positioning + fullscreen support
            slotProps={{
              paper: { sx: { bgcolor: "rgba(0,0,0,0.9)", color: "white" } },
            }}
          >
            {[5, 10, 20, 40, 80].map((bitrate) => (
              <MenuItem
                key={bitrate}
                selected={(userBitrate ?? requestedBitrate) === bitrate}
                onClick={() => {
                  setUserBitrate(bitrate);
                  setBitrateMenuAnchor(null);
                  // Clear any pending recommendation since user made an explicit choice
                  setBitrateRecommendation(null);
                  // Record manual selection time - adaptive algorithm will wait 20s before auto-reducing
                  manualBitrateSelectionTimeRef.current = Date.now();
                  // The userBitrate change effect will handle reconnecting with proper status message
                  // Don't call reconnect here to avoid duplicate reconnects
                }}
                sx={{ fontSize: "0.8rem" }}
              >
                {bitrate} Mbps{" "}
                {bitrate ===
                  getDefaultBitrateForResolution(width, height) / 1000 &&
                  "(default)"}
              </MenuItem>
            ))}
          </Menu>
          <Tooltip
            title={isFullscreen ? "Exit fullscreen" : "Enter fullscreen"}
            arrow
            slotProps={{
              popper: { disablePortal: true, sx: { zIndex: 10000 } },
            }}
          >
            <IconButton
              size={toolbarIconSize as "small" | "medium"}
              onClick={toggleFullscreen}
              sx={{ color: "white" }}
            >
              {isFullscreen ? (
                <FullscreenExit
                  fontSize={toolbarFontSize as "small" | "medium"}
                />
              ) : (
                <Fullscreen fontSize={toolbarFontSize as "small" | "medium"} />
              )}
            </IconButton>
          </Tooltip>
          {/* Discreet bandwidth recommendation indicator */}
          {bitrateRecommendation && isConnected && (
            <Tooltip
              title={`${bitrateRecommendation.reason}. Click to switch.`}
              arrow
              slotProps={{
                popper: { disablePortal: true, sx: { zIndex: 10000 } },
              }}
            >
              <Button
                size={toolbarIconSize as "small" | "medium"}
                onClick={() => {
                  if (bitrateRecommendation.type === "screenshot") {
                    // Switch to screenshot mode
                    setQualityMode("screenshot");
                    addChartEvent("reduce", "User switched to screenshot mode");
                  } else {
                    // Change bitrate
                    setUserBitrate(bitrateRecommendation.targetBitrate);
                    addChartEvent(
                      bitrateRecommendation.type === "decrease"
                        ? "reduce"
                        : "increase",
                      `User accepted: ${userBitrate ?? requestedBitrate}→${bitrateRecommendation.targetBitrate} Mbps`,
                    );
                  }
                  manualBitrateSelectionTimeRef.current = Date.now();
                  setBitrateRecommendation(null);
                }}
                sx={{
                  backgroundColor:
                    bitrateRecommendation.type === "screenshot"
                      ? "rgba(244, 67, 54, 0.9)" // Red for screenshot recommendation
                      : bitrateRecommendation.type === "decrease"
                        ? "rgba(255, 152, 0, 0.9)"
                        : "rgba(76, 175, 80, 0.9)",
                  color: "white",
                  fontSize: "0.65rem",
                  px: 1,
                  py: 0.25,
                  minWidth: "auto",
                  textTransform: "none",
                  borderRadius: 1,
                  "&:hover": {
                    backgroundColor:
                      bitrateRecommendation.type === "screenshot"
                        ? "rgba(244, 67, 54, 1)"
                        : bitrateRecommendation.type === "decrease"
                          ? "rgba(255, 152, 0, 1)"
                          : "rgba(76, 175, 80, 1)",
                  },
                }}
              >
                {bitrateRecommendation.type === "screenshot"
                  ? "Struggling · Try screenshots"
                  : bitrateRecommendation.type === "decrease"
                    ? `Slow connection · Try ${bitrateRecommendation.targetBitrate}M`
                    : `Improved · Try ${bitrateRecommendation.targetBitrate}M`}
              </Button>
            </Tooltip>
          )}
        </Box>
        {/* End control icons group */}

        {/* Presence indicators - connected users + agent */}
        {/* This group can wrap to a new line on narrow screens */}
        {isConnected && remoteUsers.size > 0 && (
          <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
            {Array.from(remoteUsers.values()).map((user) => (
              <Tooltip
                key={user.userId}
                title={user.userName}
                arrow
                slotProps={{
                  popper: { disablePortal: true, sx: { zIndex: 10000 } },
                }}
              >
                <Box
                  sx={{
                    width: 22,
                    height: 22,
                    minWidth: 22,
                    minHeight: 22,
                    borderRadius: "50%",
                    backgroundColor: user.color,
                    border:
                      user.userId === selfClientId ? "2px solid white" : "none",
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "center",
                    fontSize: 10,
                    fontWeight: "bold",
                    color: "white",
                    cursor: "default",
                    flexShrink: 0,
                  }}
                >
                  {user.avatarUrl ? (
                    <Box
                      component="img"
                      src={user.avatarUrl}
                      sx={{
                        width: "100%",
                        height: "100%",
                        borderRadius: "50%",
                      }}
                    />
                  ) : (
                    user.userName.charAt(0).toUpperCase()
                  )}
                </Box>
              </Tooltip>
            ))}
            {/* Agent indicator */}
            <Tooltip
              title="AI Agent"
              arrow
              slotProps={{
                popper: { disablePortal: true, sx: { zIndex: 10000 } },
              }}
            >
              <Box
                sx={{
                  width: 22,
                  height: 22,
                  minWidth: 22,
                  minHeight: 22,
                  borderRadius: "50%",
                  backgroundColor: "#00D4FF",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  fontSize: 11,
                  cursor: "default",
                  flexShrink: 0,
                  opacity: agentCursor ? 1 : 0.5,
                }}
              >
                🤖
              </Box>
            </Tooltip>
          </Box>
        )}
      </Box>

      {/* Screenshot Mode / High Latency Warning Banner */}
      {shouldPollScreenshots && isConnected && (
        <Box
          sx={{
            position: "absolute",
            top: 50,
            left: "50%",
            transform: "translateX(-50%)",
            zIndex: 999,
            backgroundColor: "rgba(255, 152, 0, 0.95)",
            color: "black",
            padding: "4px 16px",
            borderRadius: 1,
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            gap: 0.5,
            fontFamily: "monospace",
            fontSize: "0.75rem",
          }}
        >
          <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
            <Wifi sx={{ fontSize: 16 }} />
            <Typography variant="caption" sx={{ fontWeight: "bold" }}>
              Screenshot mode ({screenshotFps} FPS @ {screenshotQuality}%
              quality)
            </Typography>
          </Box>
        </Box>
      )}

      {/* Adaptive Throttle Warning Banner - shown when input rate is reduced due to high latency */}
      {isThrottled && isConnected && !shouldPollScreenshots && (
        <Box
          sx={{
            position: "absolute",
            top: 50,
            left: "50%",
            transform: "translateX(-50%)",
            zIndex: 999,
            backgroundColor: "rgba(255, 152, 0, 0.9)",
            color: "black",
            padding: "4px 16px",
            borderRadius: 1,
            display: "flex",
            alignItems: "center",
            gap: 1,
            fontFamily: "monospace",
            fontSize: "0.75rem",
          }}
        >
          <Wifi sx={{ fontSize: 16 }} />
          <Typography variant="caption" sx={{ fontWeight: "bold" }}>
            High latency detected - input rate reduced to{" "}
            {stats?.video?.effectiveInputFps?.toFixed(0) || "?"} Hz
          </Typography>
        </Box>
      )}

      {/* Insecure Context Warning - WebCodecs requires HTTPS or localhost */}
      {isInsecureContext && !suppressOverlay && <InsecureContextWarning />}

      {/* Connection Status Overlay */}
      {!suppressOverlay && !isInsecureContext && (
        <ConnectionOverlay
          isConnected={isConnected}
          isConnecting={isConnecting}
          error={error}
          status={status}
          retryCountdown={retryCountdown}
          retryAttemptDisplay={retryAttemptDisplay}
          reconnectClicked={reconnectClicked}
          onReconnect={() => {
            setReconnectClicked(true);
            reconnect(500, "Reconnecting...");
          }}
          onClearError={() => setError(null)}
        />
      )}

      {/* Canvas Element - centered with proper aspect ratio.
          `key` is bumped to force a BRAND NEW element when the GPU context dies:
          a canvas is bound to one context per type for its lifetime, so a lost
          and unrestorable context can only be escaped by replacing the element. */}
      <canvas
        key={canvasGeneration}
        ref={(node) => {
          canvasRef.current = node;
          // Re-attach on remount, otherwise the stream keeps drawing into the
          // detached old element and the new one stays blank.
          if (node && streamRef.current && qualityMode !== "screenshot") {
            streamRef.current.setCanvas(node);
          }
        }}
        onMouseDown={handleMouseDown}
        onMouseUp={handleMouseUp}
        onMouseMove={handleMouseMove}
        onMouseEnter={() => {
          // Keys are not reset here: a key held while the pointer enters (Ctrl+click)
          // is still physically down. Lost keyups are handled on focusout.
          releaseMouseButtons();
          setIsMouseOverCanvas(true);
        }}
        onMouseLeave={() => {
          setIsMouseOverCanvas(false);
        }}
        onContextMenu={handleContextMenu}
        onTouchStart={handleTouchStart}
        onTouchMove={handleTouchMove}
        onTouchEnd={handleTouchEnd}
        onTouchCancel={handleTouchCancel}
        onDragStart={(e) => e.preventDefault()}
        style={{
          userSelect: "none",
          // Use calculated dimensions to maintain aspect ratio, scaled by zoom level
          // By scaling CSS dimensions (not CSS transform), the browser renders more pixels
          // from the canvas's internal buffer, giving access to native resolution detail
          width: canvasDisplaySize
            ? `${canvasDisplaySize.width * zoomLevel}px`
            : "100%",
          height: canvasDisplaySize
            ? `${canvasDisplaySize.height * zoomLevel}px`
            : "100%",
          // Center the canvas within the container, with pan offset for navigation
          position: "absolute",
          left: "50%",
          top: "50%",
          // Only centering and pan - no scale transform (zoom is via CSS dimensions)
          transform: `translate(calc(-50% + ${panOffset.x}px), calc(-50% + ${panOffset.y}px))`,
          transformOrigin: "center center",
          backgroundColor: "#000",
          cursor: nativeCursorStyle, // Use native cursor (custom image or CSS name from server)
          // Always visible for input capture
          // In video mode: renders video AND handles input
          // In screenshot mode: transparent but handles input (screenshot overlays on top)
          display: "block",
          // Transparent in screenshot mode so overlays are visible, but still captures input
          // On mobile, use visibility instead of opacity:0 to avoid allocating
          // a GPU compositing layer for a fully transparent canvas
          ...(qualityMode === "video"
            ? { opacity: 1, visibility: "visible" as const }
            : isMobileOrTablet()
              ? { visibility: "hidden" as const }
              : { opacity: 0 }),
          zIndex: 20,
          // Prevent browser from handling touch gestures (no scroll, pan, zoom)
          // This ensures all touch events go to our handlers
          touchAction: "none",
          // Prevent text selection on double-click in Safari iPad
          WebkitUserSelect: "none",
          WebkitTouchCallout: "none",
        }}
        onClick={() => {
          // Focus container for keyboard input
          if (containerRef.current) {
            containerRef.current.focus();
          }
        }}
      />

      {/* Screenshot overlay for screenshot mode */}
      {/* Shows rapidly-updated screenshots instead of video stream while keeping input working */}
      {shouldPollScreenshots && screenshotUrl && (
        <img
          src={screenshotUrl}
          alt="Remote Desktop Screenshot"
          style={{
            // Scale dimensions by zoom level for sharper rendering (same as canvas)
            width: canvasDisplaySize
              ? `${canvasDisplaySize.width * zoomLevel}px`
              : "100%",
            height: canvasDisplaySize
              ? `${canvasDisplaySize.height * zoomLevel}px`
              : "100%",
            position: "absolute",
            left: "50%",
            top: "50%",
            objectFit: "contain",
            pointerEvents: "none", // Allow clicks to pass through to canvas for input
            zIndex: 10, // Above canvas but below UI elements
            // Only centering and pan - no scale transform (zoom is via CSS dimensions)
            transform: `translate(calc(-50% + ${panOffset.x}px), calc(-50% + ${panOffset.y}px))`,
            transformOrigin: "center center",
          }}
        />
      )}

      {/* Remote user cursors (Figma-style multi-player) - uses glowing CursorRenderer */}
      <RemoteCursorsOverlay
        cursors={remoteCursors}
        users={remoteUsers}
        selfClientId={selfClientId}
        selfClientIdRef={selfClientIdRef}
        canvasDisplaySize={canvasDisplaySize}
        containerSize={containerSize}
        streamWidth={width}
        streamHeight={height}
      />

      {/* Local cursor for trackpad mode on touch devices (iPad) */}
      {/* Native CSS cursor doesn't work well on iPad, so we render an overlay cursor */}
      {/* Only show after cursor position is initialized (hasMouseMoved) to avoid flash at (0,0) */}
      {/* Uses transform + ref for smooth 60fps updates (bypasses React render cycle) */}
      {isConnected &&
        touchMode === "trackpad" &&
        hasTouchCapability &&
        cursorVisible &&
        hasMouseMoved && (
          <div
            ref={trackpadCursorRef}
            style={{
              position: "absolute",
              left: 0,
              top: 0,
              transform: `translate(${cursorPosition.x}px, ${cursorPosition.y}px)`,
              // willChange creates a GPU compositing layer — skip on mobile to reduce memory
              ...(isMobileOrTablet() ? {} : { willChange: "transform" as const }),
              pointerEvents: "none",
              zIndex: 1000,
            }}
          >
            <CursorRenderer
              x={0}
              y={0}
              cursorImage={cursorImage}
              cursorCssName={cursorCssName}
              showDebugDot={false}
            />
          </div>
        )}

      {/* AI Agent cursor */}
      <AgentCursorOverlay
        agentCursor={agentCursor}
        canvasDisplaySize={canvasDisplaySize}
        containerSize={containerSize}
        streamWidth={width}
        streamHeight={height}
      />

      {/* Remote touch events */}
      {Array.from(remoteTouches.values()).map((touch) => {
        const user = remoteUsers.get(touch.userId);
        // Prefer color from touch event, fall back to user color, then default
        const color = touch.color || user?.color || "#888888";
        const size = 32 + touch.pressure * 16;

        // Scale remote touch from screen coordinates to container-relative coordinates
        // Use configured stream resolution (width/height props), not canvas dimensions
        if (!canvasDisplaySize || !containerSize) return null;

        const streamWidth = width;
        const streamHeight = height;

        const scaleX = canvasDisplaySize.width / streamWidth;
        const scaleY = canvasDisplaySize.height / streamHeight;
        const offsetX = (containerSize.width - canvasDisplaySize.width) / 2;
        const offsetY = (containerSize.height - canvasDisplaySize.height) / 2;
        const displayX = offsetX + touch.x * scaleX;
        const displayY = offsetY + touch.y * scaleY;

        return (
          <Box
            key={`touch-${touch.userId}-${touch.touchId}`}
            sx={{
              position: "absolute",
              left: displayX - size / 2,
              top: displayY - size / 2,
              width: size,
              height: size,
              borderRadius: "50%",
              border: `3px solid ${color}`,
              backgroundColor: `${color}40`,
              pointerEvents: "none",
              zIndex: 1001,
              animation:
                touch.eventType === "start" ? "touchStart 0.3s" : "none",
            }}
          />
        );
      })}

      {/* Input Hint - removed since auto-focus handles keyboard input */}
      {/* Presence Indicator - moved to toolbar above */}

      {/* Stats for Nerds Overlay */}
      {showStats && (stats || qualityMode === "screenshot") && (
        <StatsOverlay
          stats={stats}
          qualityMode={qualityMode}
          activeConnections={activeConnectionsDisplay}
          requestedBitrate={requestedBitrate}
          debugThrottleRatio={debugThrottleRatio}
          onDebugThrottleRatioChange={setDebugThrottleRatio}
          shouldPollScreenshots={shouldPollScreenshots}
          screenshotFps={screenshotFps}
          screenshotQuality={screenshotQuality}
          debugKeyEvent={debugKeyEvent}
          connectionLog={connectionLog}
          isConnected={isConnected}
          isConnecting={isConnecting}
          twoFingerDebug={twoFingerDebug}
        />
      )}

      {/* Adaptive Bitrate Charts Panel */}
      {showCharts && (
        <ChartsPanel
          throughputHistory={throughputHistoryRef.current}
          rttHistory={rttHistoryRef.current}
          bitrateHistory={bitrateHistoryRef.current}
          frameDriftHistory={frameDriftHistoryRef.current}
        />
      )}

      {/* Clipboard Toast Notification */}
      <Box
        sx={{
          position: "absolute",
          bottom: 40,
          left: "50%",
          transform: `translateX(-50%) translateY(${clipboardToast.visible ? "0" : "20px"})`,
          zIndex: 2500,
          backgroundColor:
            clipboardToast.type === "success"
              ? "rgba(46, 125, 50, 0.95)"
              : "rgba(211, 47, 47, 0.95)",
          color: "white",
          padding: "8px 20px",
          borderRadius: 2,
          boxShadow: "0 4px 12px rgba(0, 0, 0, 0.4)",
          opacity: clipboardToast.visible ? 1 : 0,
          transition: "opacity 0.2s ease, transform 0.2s ease",
          pointerEvents:
            clipboardToast.visible && clipboardToast.action ? "auto" : "none",
          display: "flex",
          alignItems: "center",
          gap: 1,
          fontFamily: "system-ui, -apple-system, sans-serif",
          fontSize: "0.875rem",
          fontWeight: 500,
          whiteSpace: "nowrap",
          maxWidth: "80%",
          overflow: "hidden",
          textOverflow: "ellipsis",
        }}
      >
        {clipboardToast.type === "success" ? "✓" : "✕"} {clipboardToast.message}
        {clipboardToast.action && (
          <Button
            size="small"
            variant="contained"
            onClick={clipboardToast.action.onClick}
            sx={{ ml: 1, py: 0, minWidth: 0, textTransform: "none" }}
          >
            {clipboardToast.action.label}
          </Button>
        )}
      </Box>
    </Box>
  );
};

export default DesktopStreamViewer;
